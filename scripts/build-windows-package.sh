#!/usr/bin/env bash
set -euo pipefail

# Builds the Windows release package consumed by the installer on the target
# machine. The repository only compiles and packages here: this script never
# stops a service, copies installed files, touches a data directory or restarts
# anything. Installing, backing up, replacing, rolling back and health checks
# belong to the host installer.
#
# The build runs in a temporary copy of the source tree because the Web build
# writes web/dist and the embedded-asset directory. Copying keeps the source
# checkout untouched; only --output-dir is written in place.
#
# Output (under --output-dir, default dist/):
#   aha2-windows-amd64.exe
#   aha2-tray-windows-amd64.exe
#   plugins/feishu/windows-amd64/aha2-channel-feishu.exe
#   plugins/feishu/windows-amd64/plugin.json
#   browser-host/ (host sources + Playwright Node package)
#   node/node.exe + node/LICENSE (bundled Node.js LTS runtime)
#   release-manifest.json

usage() {
  cat <<'EOF'
Usage: bash scripts/build-windows-package.sh [options]

Build the Windows release package and its release-manifest.json in a temporary
copy of the source tree. This script only builds; deployment belongs to the host
installer, which needs no Go or Node toolchain.

Options:
  --version VERSION    Override the package version (default: VERSION env,
                       then the nearest git tag, then 0.0.0)
  --output-dir DIR     Package directory (default: <repo>/dist)
  --commit SHA         Commit recorded in the manifest (default: git rev-parse HEAD;
                       also supplies the 12-character build hash outside a git checkout)
  --skip-web-test      Do not run web/tests/build.test.mjs
  -h, --help           Show this help

Environment overrides:
  VERSION, GO_BIN, AHA2_BUILD_DATE, AHA2_GIT_HASH
  AHA2_NODE_RUNTIME_VERSION  bundled Node.js LTS version (default 22.23.5)
  AHA2_NODE_RUNTIME_CACHE    directory for the official archive (SHA-256 checked)
  AHA2_NODE_EXE              cached node.exe; must match the pinned version hash
  AHA2_NODE_LICENSE          license file to pair with AHA2_NODE_EXE
  AHA2_ROSLYN_CSC, AHA2_NET48_REFS  optional absolute paths to SDK csc.dll and
                  .NET Framework 4.8 references for non-Windows cross-builds
  AHA2_OSSLSIGNCODE          osslsigncode binary for real signature verification
  AHA2_NODE_SIGNATURE_POLICY warn (default) or require when no verifier exists

Linux x86_64 desktop precompilation without dotnet on PATH:
  Put both official archives below in $HOME/.cache/aha2-desktop-helper/
  (requires sha512sum, tar and unzip). The builder checks pinned hashes offline.
  https://dotnetcli.blob.core.windows.net/dotnet/Sdk/8.0.408/dotnet-sdk-8.0.408-linux-x64.tar.gz
  https://api.nuget.org/v3-flatcontainer/microsoft.netframework.referenceassemblies.net48/1.0.3/microsoft.netframework.referenceassemblies.net48.1.0.3.nupkg
  Explicit paths override the cache. Incomplete configuration fails the build.
  With neither paths nor cache directory, the helper compiles at runtime.
EOF
}

repo_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"
version="${VERSION:-}"
output_dir="$repo_dir/dist"
commit=""
commit_given=0
run_web_test=1

while (($# > 0)); do
  case "$1" in
    --version)
      [[ $# -ge 2 ]] || { printf 'Missing value for --version\n' >&2; exit 2; }
      version="$2"
      shift 2
      ;;
    --output-dir)
      [[ $# -ge 2 ]] || { printf 'Missing value for --output-dir\n' >&2; exit 2; }
      output_dir="$2"
      shift 2
      ;;
    --commit)
      [[ $# -ge 2 ]] || { printf 'Missing value for --commit\n' >&2; exit 2; }
      commit="$2"
      commit_given=1
      shift 2
      ;;
    --skip-web-test)
      run_web_test=0
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      printf 'Unknown option: %s\n' "$1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [[ -z "$version" ]]; then
  version="$(git -C "$repo_dir" describe --tags --abbrev=0 2>/dev/null || true)"
fi
version="${version#v}"
[[ -n "$version" ]] || version="0.0.0"
if [[ ! "$version" =~ ^[0-9]+([.][0-9]+){2}$ ]]; then
  printf 'Version must use x.y.z format: %s\n' "$version" >&2
  exit 2
fi

if ((commit_given)); then
  [[ "$commit" =~ ^[0-9a-fA-F]{12,40}$ ]] || {
    printf 'Commit must be 12 to 40 hexadecimal characters: %s\n' "$commit" >&2
    exit 2
  }
else
  commit="$(git -C "$repo_dir" rev-parse HEAD 2>/dev/null || true)"
  [[ -n "$commit" ]] || { printf 'Commit is required outside a git checkout; pass --commit.\n' >&2; exit 2; }
fi
commit_hash="$(printf '%s' "${commit:0:12}" | tr '[:upper:]' '[:lower:]')"

# The Web build calls module.stripTypeScriptTypes, which Node added in 22.13.0 and
# 23.2.0 and removed again in 26. Check the capability instead of the version so
# an interpreter that only looks new enough fails at the check, not deep inside
# build-web.mjs.
node_can_build_web() {
  "$1" -e 'const m = require("node:module"); process.exit(typeof m.stripTypeScriptTypes === "function" ? 0 : 1);' >/dev/null 2>&1
}

node_bin=""
if candidate="$(command -v node 2>/dev/null)" && node_can_build_web "$candidate"; then
  node_bin="$candidate"
else
  while IFS= read -r candidate; do
    [[ -x "$candidate" ]] || continue
    if node_can_build_web "$candidate"; then
      node_bin="$candidate"
      break
    fi
  done < <(ls -1d "$HOME"/.nvm/versions/node/*/bin/node /usr/local/bin/node 2>/dev/null | sort -Vr)
fi
[[ -n "$node_bin" ]] || {
  printf 'No Node.js interpreter able to run the Web build was found.\n' >&2
  printf 'It needs module.stripTypeScriptTypes with {mode:"transform"}, which is\n' >&2
  printf 'present in Node 22.13+/23.2+ and removed again in Node 26.\n' >&2
  printf 'On PATH: %s\n' "$(node --version 2>/dev/null || printf 'no node')" >&2
  exit 1
}

# GO_BIN may be an absolute path or a bare command name (release CI passes
# GO_BIN=go). Resolve bare names through PATH instead of testing the literal
# string as a file.
if [[ -n "${GO_BIN:-}" ]]; then
  if [[ "$GO_BIN" == */* ]]; then
    go_bin="$GO_BIN"
  else
    go_bin="$(command -v "$GO_BIN" 2>/dev/null || true)"
  fi
elif [[ -x "$repo_dir/.tools/go/bin/go" ]]; then
  go_bin="$repo_dir/.tools/go/bin/go"
else
  go_bin="$(command -v go || true)"
fi
[[ -n "$go_bin" && -x "$go_bin" ]] || {
  printf 'Go toolchain was not found: GO_BIN=%s\n' "${GO_BIN:-}" >&2
  exit 1
}
command -v sha256sum >/dev/null 2>&1 || { printf 'sha256sum was not found.\n' >&2; exit 1; }
command -v tar >/dev/null 2>&1 || { printf 'tar was not found.\n' >&2; exit 1; }

output_dir="$(realpath -m "$output_dir")"
mkdir -p -- "$output_dir"

# Copy the source tree instead of building in place. web/dist and
# internal/webassets/dist are generated directories; writing them inside the
# checkout would leave build output behind and make the "only the output
# directory is written" promise false.
build_dir="$(mktemp -d "${TMPDIR:-/tmp}/aha2-build.XXXXXX")"
cleanup() {
  rm -rf -- "$build_dir"
}
trap cleanup EXIT

printf '==> Copy sources to a build directory\n'
tar -C "$repo_dir" -cf - \
  --exclude=.git \
  --exclude=.aha2-context \
  --exclude=.tools \
  --exclude=tmp \
  --exclude=dist \
  --exclude=node_modules \
  --exclude=web/build \
  . | tar -C "$build_dir" -xf -

built_at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
if ((commit_given)); then
  web_version="$(AHA2_GIT_HASH="$commit_hash" bash "$repo_dir/scripts/web-version.sh" "$version")"
else
  web_version="$(bash "$repo_dir/scripts/web-version.sh" "$version")"
fi
go_version="$("$go_bin" version | awk '{print $3}')"
node_version="$("$node_bin" --version)"
server_exe="$output_dir/aha2-windows-amd64.exe"
tray_exe="$output_dir/aha2-tray-windows-amd64.exe"
feishu_dir="$output_dir/plugins/feishu/windows-amd64"
feishu_exe="$feishu_dir/aha2-channel-feishu.exe"
feishu_manifest="$feishu_dir/plugin.json"
manifest_path="$output_dir/release-manifest.json"

printf 'Repository: %s\n' "$repo_dir"
printf 'Build dir: %s\n' "$build_dir"
printf 'Version: %s\n' "$version"
printf 'Web version: %s\n' "$web_version"
printf 'Commit: %s (%s)\n' "$commit" "$commit_hash"
printf 'Output: %s\n' "$output_dir"
printf 'Node: %s (%s)\n' "$node_bin" "$node_version"
printf 'Go: %s (%s)\n' "$go_bin" "$go_version"

rm -f -- "$server_exe" "$tray_exe" "$feishu_exe" "$manifest_path"

desktop_flags=()
(cd "$build_dir" && bash scripts/build-desktop-helper.sh --if-available)
if [[ -f "$build_dir/internal/desktop/native_readonly.dll" ]]; then
  printf '==> Embedding precompiled Windows desktop helper\n'
  desktop_flags=(-tags=desktop_precompiled)
fi

assert_pe() {
  local file="$1"
  [[ -f "$file" ]] || { printf 'Package artifact is missing: %s\n' "$file" >&2; exit 1; }
  [[ "$(LC_ALL=C head -c 2 "$file")" == "MZ" ]] || {
    printf 'Package artifact is not a Windows PE executable: %s\n' "$file" >&2
    exit 1
  }
}

# A clean Windows machine must not need a system Node/npm install. The
# staging lives in scripts/stage-windows-runtime.sh so Release CI, which calls
# the installer directly, stages the same browser-host/ and node/ tree with the
# same pinned hashes.
printf '==> Stage bundled Node runtime and browser host\n'
bash "$build_dir/scripts/stage-windows-runtime.sh" --repo-dir "$build_dir" --output-dir "$output_dir"

printf '==> Build Web assets\n'
# The staged tree omits node_modules, and the Web build needs the esbuild
# version pinned in web/package-lock.json. Install it on the build host first.
if ! command -v npm >/dev/null 2>&1; then
  printf 'npm was not found; install it next to Node and run `npm ci --prefix web`.\n' >&2
  exit 1
fi
(cd "$build_dir/web" && npm ci --no-audit --no-fund)
"$node_bin" "$build_dir/scripts/build-web.mjs"
if ((run_web_test)); then
  printf '==> Test Web build\n'
  # NODE_OPTIONS can carry --test-name-pattern or --test-skip-pattern, which
  # would run fewer tests and still report success; NODE_TEST_CONTEXT changes
  # how the runner reports. Neither belongs to the package build.
  (cd "$build_dir" && env -u NODE_OPTIONS -u NODE_TEST_CONTEXT \
    "$node_bin" --test "$build_dir/web/tests/build.test.mjs")
fi

printf '==> Sync embedded Web assets\n'
mkdir -p -- "$build_dir/internal/webassets/dist"
find "$build_dir/internal/webassets/dist" -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +
cp -a -- "$build_dir/web/dist/." "$build_dir/internal/webassets/dist/"

printf '==> Build Windows server\n'
(
  cd "$build_dir"
  CGO_ENABLED=0 GOOS=windows GOARCH=amd64 "$go_bin" build "${desktop_flags[@]}" -buildvcs=false -trimpath \
    -ldflags="-s -w -X main.version=$version -X main.webVersion=$web_version" \
    -o "$server_exe" ./cmd/aha
)
printf '==> Build Windows tray\n'
(
  cd "$build_dir"
  CGO_ENABLED=0 GOOS=windows GOARCH=amd64 "$go_bin" build -buildvcs=false -trimpath \
    -ldflags="-s -w -H windowsgui -X main.version=$version" \
    -o "$tray_exe" ./cmd/aha-tray
)

# The Feishu plugin is a nested Go module; neither the root `go test ./...` nor
# the plugin compile reaches its tests, so the package build runs them itself.
# They run in Go's default scope: GOFLAGS from the environment or saved with
# `go env -w` (for example -run=^$ or -short) would narrow or skip them, and a
# whitespace value overrides both without touching the machine's settings.
# "ok" alone is no evidence that anything ran (`[no tests to run]` is also ok),
# so every package with test files must run exactly the top-level tests that
# `go test -list` finds in it. The success marker is printed only after that
# check, so deleting the execution line fails the build instead of leaving a
# green banner behind.
printf '==> Test Feishu plugin\n'
plugin_dir="$build_dir/plugins/feishu"
plugin_packages="$build_dir/feishu-test-packages.txt"
plugin_list="$build_dir/feishu-test-list.txt"
plugin_json="$build_dir/feishu-test.json"
(cd "$plugin_dir" && GOFLAGS=" " "$go_bin" list \
  -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' ./...) > "$plugin_packages"
if ! (cd "$plugin_dir" && GOFLAGS=" " "$go_bin" test ./... -list '^(Test|Example|Fuzz)') > "$plugin_list" 2>&1; then
  cat "$plugin_list" >&2
  printf 'Feishu plugin tests could not be listed.\n' >&2
  exit 1
fi
plugin_test_status=0
(cd "$plugin_dir" && GOFLAGS=" " "$go_bin" test ./... -count=1 -json) > "$plugin_json" 2>&1 || plugin_test_status=$?
"$node_bin" --input-type=module - "$plugin_packages" "$plugin_list" "$plugin_json" "$plugin_test_status" <<'NODE' || exit 1
import fs from "node:fs";

const [packagesPath, listPath, jsonPath, status] = process.argv.slice(2);
const lines = (path) => fs.readFileSync(path, "utf8").split("\n");
const withTests = lines(packagesPath).map((line) => line.trim()).filter(Boolean);

// `go test -list` prints one package's names, then "ok <package> <time>".
const listed = new Map();
let names = [];
for (const line of lines(listPath)) {
  const result = /^(ok|\?)\s+(\S+)/.exec(line);
  if (result) {
    if (result[1] === "ok") listed.set(result[2], names);
    names = [];
  } else if (/^(Test|Example|Fuzz)\w*$/.test(line.trim())) {
    names.push(line.trim());
  }
}

const ran = new Map();
const problems = [];
for (const line of lines(jsonPath)) {
  if (!line.trim()) continue;
  let event;
  try {
    event = JSON.parse(line);
  } catch {
    console.log(line); // build errors and other non-JSON output
    continue;
  }
  if (event.Action === "output" && (!event.Test || status !== "0")) {
    process.stdout.write(event.Output);
  }
  if (!event.Test) {
    if (event.Action === "fail") problems.push(`${event.Package} failed`);
    continue;
  }
  if (event.Test.includes("/") || !["pass", "fail", "skip"].includes(event.Action)) continue;
  const results = ran.get(event.Package) ?? [];
  results.push([event.Test, event.Action]);
  ran.set(event.Package, results);
  if (event.Action === "fail") problems.push(`${event.Package}: ${event.Test} failed`);
}

if (withTests.length === 0) problems.push("no Feishu plugin package has test files");
for (const pkg of withTests) {
  const expected = listed.get(pkg) ?? [];
  const results = ran.get(pkg) ?? [];
  const actual = results.map(([name]) => name);
  const missing = expected.filter((name) => !actual.includes(name));
  const extra = actual.filter((name) => !expected.includes(name));
  const repeated = actual.filter((name, index) => actual.indexOf(name) !== index);
  if (expected.length === 0) problems.push(`${pkg} has test files but lists no tests`);
  const some = (list) => list.slice(0, 5).join(", ") + (list.length > 5 ? ", ..." : "");
  if (missing.length) problems.push(`${pkg} did not run ${missing.length} listed tests: ${some(missing)}`);
  if (extra.length || repeated.length) problems.push(`${pkg} ran unexpected tests: ${some([...extra, ...repeated])}`);
  const skipped = results.filter(([, action]) => action === "skip").length;
  console.log(`${pkg}: ran ${actual.length} of ${expected.length} listed tests, ${skipped} skipped`);
}
if (status !== "0") problems.push(`go test exited ${status}`);
if (problems.length) {
  console.error(`Feishu plugin tests failed:\n  ${problems.join("\n  ")}`);
  process.exit(1);
}
NODE
printf '==> Vet Feishu plugin\n'
(cd "$plugin_dir" && GOFLAGS=" " "$go_bin" vet ./...)
printf '==> Feishu plugin tests passed\n'
printf '==> Build Feishu plugin\n'
GO_BIN="$go_bin" AHA2_PLUGIN_OUTPUT_DIR="$feishu_dir" \
  bash "$build_dir/scripts/build-feishu-plugin.sh" windows/amd64

assert_pe "$server_exe"
assert_pe "$tray_exe"
assert_pe "$feishu_exe"
[[ -f "$feishu_manifest" ]] || { printf 'Feishu plugin manifest is missing: %s\n' "$feishu_manifest" >&2; exit 1; }
if grep -q "SET_BY_PACKAGING" "$feishu_manifest"; then
  printf 'Feishu plugin manifest still contains the packaging placeholder: %s\n' "$feishu_manifest" >&2
  exit 1
fi

printf '==> Write release manifest\n'
# Record the full invocation so replaying from a source snapshot (no .git) can
# reproduce the same package: the commit and test options are part of the
# generator description, and the output path is shell-quoted.
generator_command="bash scripts/build-windows-package.sh --version $version --commit $commit --output-dir $(printf '%q' "$output_dir")"
if ((run_web_test == 0)); then
  generator_command+=" --skip-web-test"
fi
package_files=(
  aha2-windows-amd64.exe
  aha2-tray-windows-amd64.exe
  plugins/feishu/windows-amd64/aha2-channel-feishu.exe
  plugins/feishu/windows-amd64/plugin.json
)
while IFS= read -r rel; do
  package_files+=("$rel")
done < <(cd "$output_dir" && find browser-host node -type f | LC_ALL=C sort)

"$node_bin" "$build_dir/scripts/release-manifest.mjs" \
  --root "$output_dir" \
  --version "$version" \
  --commit "$commit" \
  --built-at "$built_at" \
  --output "$manifest_path" \
  --generator-script "scripts/build-windows-package.sh" \
  --generator-command "$generator_command" \
  --web-version "$web_version" \
  --go-version "$go_version" \
  --node-version "$node_version" \
  "${package_files[@]}"

printf '==> Verify release manifest\n'
# Validate the generated manifest with the same release-side gate the tests use:
# identity, path safety, required install scope and no entries the installer
# would not copy.
"$node_bin" --input-type=module - "$manifest_path" "$version" "$commit" "$web_version" "$build_dir/scripts/release-manifest.mjs" <<'NODE'
import fs from "node:fs";
import path from "node:path";
import {pathToFileURL} from "node:url";

const [manifestPath, version, commit, webVersion, modulePath] = process.argv.slice(2);
const {assertPackageManifest} = await import(pathToFileURL(modulePath).href);
const manifest = JSON.parse(fs.readFileSync(manifestPath, "utf8"));
assertPackageManifest(manifest, {
  version,
  commit,
  webVersion,
  generatorScript: "scripts/build-windows-package.sh",
});
// Every packaged browser-host and Node runtime file must be covered by the
// manifest so the installer can verify the exact install tree. Walk with the
// Node API instead of spawning `find`: on Windows, PATH may resolve `find` to
// the System32 text-search tool, not the POSIX file finder.
const packageRoot = path.dirname(manifestPath);
const paths = new Set(manifest.files.map((file) => file.path));
function walk(relativeDir) {
  for (const entry of fs.readdirSync(path.join(packageRoot, relativeDir), {withFileTypes: true})) {
    const relative = `${relativeDir}/${entry.name}`;
    if (entry.isDirectory()) walk(relative);
    else if (entry.isFile() && !paths.has(relative)) throw new Error(`manifest is missing ${relative}`);
  }
}
for (const root of ["browser-host", "node"]) walk(root);
NODE

printf 'Package ready: %s\n' "$output_dir"
printf '  %s\n' "$server_exe" "$tray_exe" "$feishu_exe" "$feishu_manifest" "$manifest_path"
