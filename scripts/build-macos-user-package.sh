#!/usr/bin/env bash
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
version="0.0.0"
input_exe=""
feishu_plugin="${FeishuPlugin:-${InputFeishuPlugin:-}}"
feishu_manifest="${FeishuManifest:-${InputFeishuManifest:-}}"
feishu_explicit=false
if [[ -n "$feishu_plugin" || -n "$feishu_manifest" ]]; then
  feishu_explicit=true
fi
arch=""
output_dir="$repo/dist"
validate_only=false

usage() {
  cat <<'EOF'
Usage: build-macos-user-package.sh --version VERSION --input-exe PATH --arch amd64|arm64 [options]

Builds a user-level macOS tar.gz archive containing aha2, the bundled Feishu
channel plugin + manifest, install.sh, uninstall.sh, and a LaunchAgent template.

Options:
  --feishu-plugin PATH    Feishu plugin binary (default: dist/plugins/feishu/darwin-<arch>/aha2-channel-feishu)
  --feishu-manifest PATH  Feishu plugin manifest (default: dist/plugins/feishu/darwin-<arch>/plugin.json)
  --output-dir PATH       Output directory (default: dist)
  --validate-only         Validate contracts without creating an archive
EOF
}

while (($#)); do
  case "$1" in
    --version|-Version) version="${2:?missing Version}"; shift 2 ;;
    --input-exe|-InputExe) input_exe="${2:?missing InputExe}"; shift 2 ;;
    --feishu-plugin|-FeishuPlugin|--input-feishu-plugin|-InputFeishuPlugin)
      feishu_plugin="${2:?missing FeishuPlugin}"
      feishu_explicit=true
      shift 2
      ;;
    --feishu-manifest|-FeishuManifest|--input-feishu-manifest|-InputFeishuManifest)
      feishu_manifest="${2:?missing FeishuManifest}"
      feishu_explicit=true
      shift 2
      ;;
    --arch|-Arch) arch="${2:?missing Arch}"; shift 2 ;;
    --output-dir|-OutputDir) output_dir="${2:?missing OutputDir}"; shift 2 ;;
    --validate-only|-ValidateOnly) validate_only=true; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

case "$arch" in
  amd64|arm64) ;;
  *) echo "Unsupported macOS arch: ${arch:-<empty>} (expected amd64 or arm64)" >&2; exit 2 ;;
esac

package_version="${version#v}"
if [[ ! "$package_version" =~ ^[0-9]+([.][0-9]+){0,3}([._-][0-9A-Za-z]+)?$ ]]; then
  echo "Invalid package version: $version" >&2
  exit 2
fi

default_feishu_dir="$repo/dist/plugins/feishu/darwin-${arch}"
if [[ -z "$feishu_plugin" ]]; then
  feishu_plugin="${default_feishu_dir}/aha2-channel-feishu"
fi
if [[ -z "$feishu_manifest" ]]; then
  feishu_manifest="${default_feishu_dir}/plugin.json"
fi

packaging="$repo/packaging/macos-user"
plist_tpl="$packaging/com.aha2.controlplane.plist.in"
installer="$packaging/install.sh"
uninstaller="$packaging/uninstall.sh"
for required in "$plist_tpl" "$installer" "$uninstaller"; do
  [[ -f "$required" ]] || { echo "Missing macOS user packaging file: $required" >&2; exit 1; }
done

bash -n "$installer" "$uninstaller"
grep -Fq '<string>com.aha2.controlplane</string>' "$plist_tpl"
grep -Fq '<key>RunAtLoad</key>' "$plist_tpl"
grep -Fq '<key>KeepAlive</key>' "$plist_tpl"
grep -Fq '<key>StandardOutPath</key>' "$plist_tpl"
grep -Fq '<key>StandardErrorPath</key>' "$plist_tpl"
grep -Fq 'plugins/channels/feishu' "$installer"
grep -Fq 'Library/LaunchAgents' "$installer"
grep -Fq 'launchctl bootstrap' "$installer"
grep -Fq 'launchctl bootout' "$uninstaller"
if grep -Eq '(^|[^[:alnum:]_])sudo([^[:alnum:]_]|$)|/usr/local|/Library/LaunchDaemons|"/Library/Application Support/AHA2"' "$installer" "$uninstaller" "$plist_tpl"; then
  echo "macOS user packaging must not reference sudo, /usr/local, or system /Library paths." >&2
  exit 1
fi

sha256_file() {
  local target="$1"
  if command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$target" | awk '{print $1}'
  elif command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$target" | awk '{print $1}'
  else
    echo "Neither shasum nor sha256sum was found." >&2
    exit 1
  fi
}

validate_macho_arch() {
  local binary_path="$1"
  local label="$2"
  local file_description
  file_description="$(file -b "$binary_path")"
  case "$arch" in
    amd64) [[ "$file_description" == *Mach-O* && ( "$file_description" == *x86_64* || "$file_description" == *x86-64* ) ]] || { echo "${label} is not macOS amd64: ${file_description}" >&2; exit 1; } ;;
    arm64) [[ "$file_description" == *Mach-O* && ( "$file_description" == *arm64* || "$file_description" == *aarch64* ) ]] || { echo "${label} is not macOS arm64: ${file_description}" >&2; exit 1; } ;;
  esac
}

validate_feishu_bundle() {
  local plugin_path="$1"
  local manifest_path="$2"
  [[ -f "$plugin_path" ]] || { echo "Feishu plugin binary not found: $plugin_path" >&2; exit 1; }
  [[ -f "$manifest_path" ]] || { echo "Feishu plugin manifest not found: $manifest_path" >&2; exit 1; }
  if grep -Fq "SET_BY_PACKAGING" "$manifest_path"; then
    echo "Feishu plugin manifest still contains packaging placeholders: $manifest_path" >&2
    exit 1
  fi
  local actual_sha256
  actual_sha256="$(sha256_file "$plugin_path")"
  if command -v python3 >/dev/null 2>&1; then
    python3 - "$manifest_path" "$actual_sha256" <<'PY'
import json
import sys

manifest_path, actual_sha256 = sys.argv[1], sys.argv[2].lower()
with open(manifest_path, "r", encoding="utf-8") as fh:
    manifest = json.load(fh)
if manifest.get("plugin_id") != "feishu" or manifest.get("provider_key") != "feishu":
    raise SystemExit(f"unexpected feishu plugin identity in {manifest_path}")
if manifest.get("executable") != "aha2-channel-feishu":
    raise SystemExit(f"feishu manifest executable must be aha2-channel-feishu, got {manifest.get('executable')!r}")
manifest_sha = str(manifest.get("sha256", "")).strip().lower()
if manifest_sha != actual_sha256:
    raise SystemExit(f"feishu manifest sha256 mismatch: manifest={manifest_sha} binary={actual_sha256}")
PY
  elif command -v node >/dev/null 2>&1; then
    node - "$manifest_path" "$actual_sha256" <<'JS'
const fs = require("node:fs");
const [manifestPath, actualSha] = process.argv.slice(2);
const manifest = JSON.parse(fs.readFileSync(manifestPath, "utf8"));
if (manifest.plugin_id !== "feishu" || manifest.provider_key !== "feishu") {
  console.error(`unexpected feishu plugin identity in ${manifestPath}`);
  process.exit(1);
}
if (manifest.executable !== "aha2-channel-feishu") {
  console.error(`feishu manifest executable must be aha2-channel-feishu, got ${JSON.stringify(manifest.executable)}`);
  process.exit(1);
}
if (String(manifest.sha256 || "").trim().toLowerCase() !== actualSha.toLowerCase()) {
  console.error(`feishu manifest sha256 mismatch: manifest=${manifest.sha256} binary=${actualSha}`);
  process.exit(1);
}
JS
  else
    grep -Eq '"executable"[[:space:]]*:[[:space:]]*"aha2-channel-feishu"' "$manifest_path" || {
      echo "feishu manifest executable must be aha2-channel-feishu: $manifest_path" >&2
      exit 1
    }
    grep -Eiq "\"sha256\"[[:space:]]*:[[:space:]]*\"${actual_sha256}\"" "$manifest_path" || {
      echo "feishu manifest sha256 mismatch for $plugin_path" >&2
      exit 1
    }
  fi
}

bundle_name="AHA2-macos-${arch}"

if $validate_only; then
  if $feishu_explicit; then
    validate_feishu_bundle "$feishu_plugin" "$feishu_manifest"
  fi
  echo "macOS user archive output: ${output_dir}/${bundle_name}.tar.gz"
  if [[ -n "$input_exe" && -f "$input_exe" ]]; then
    echo "macOS user package contracts valid; input executable found for $arch."
  else
    echo "macOS user package contracts valid for $arch (executable build skipped in --validate-only mode)."
  fi
  exit 0
fi

[[ -n "$input_exe" && -f "$input_exe" ]] || { echo "Input executable not found: ${input_exe:-<empty>}" >&2; exit 1; }
command -v file >/dev/null || { echo "file was not found." >&2; exit 1; }
command -v tar >/dev/null || { echo "tar was not found." >&2; exit 1; }

validate_macho_arch "$input_exe" "Input executable"
validate_feishu_bundle "$feishu_plugin" "$feishu_manifest"
validate_macho_arch "$feishu_plugin" "Feishu plugin"

mkdir -p "$output_dir"
output_dir="$(cd "$output_dir" && pwd -P)"
output="${output_dir}/${bundle_name}.tar.gz"

stage="$(mktemp -d "${TMPDIR:-/tmp}/aha2-macos-user-pkg.XXXXXX")"
trap 'rm -rf -- "$stage"' EXIT

stage_root="${stage}/${bundle_name}"
mkdir -p \
  "${stage_root}/bin" \
  "${stage_root}/plugins/channels/feishu" \
  "${stage_root}/launchd"
chmod 0755 \
  "${stage_root}" \
  "${stage_root}/bin" \
  "${stage_root}/plugins" \
  "${stage_root}/plugins/channels" \
  "${stage_root}/plugins/channels/feishu" \
  "${stage_root}/launchd"

bash "$repo/scripts/stage-unix-browser-runtime.sh" darwin "$arch" "$stage_root"

printf '%s\n' "$package_version" > "${stage_root}/VERSION"
chmod 0644 "${stage_root}/VERSION"
cp "$installer" "${stage_root}/install.sh"
cp "$uninstaller" "${stage_root}/uninstall.sh"
cp "$input_exe" "${stage_root}/bin/aha2"
cp "$feishu_plugin" "${stage_root}/plugins/channels/feishu/aha2-channel-feishu"
cp "$feishu_manifest" "${stage_root}/plugins/channels/feishu/plugin.json"
cp "$plist_tpl" "${stage_root}/launchd/com.aha2.controlplane.plist.in"

chmod 0755 \
  "${stage_root}/install.sh" \
  "${stage_root}/uninstall.sh" \
  "${stage_root}/bin/aha2" \
  "${stage_root}/plugins/channels/feishu/aha2-channel-feishu"
chmod 0644 \
  "${stage_root}/plugins/channels/feishu/plugin.json" \
  "${stage_root}/launchd/com.aha2.controlplane.plist.in"

rm -f -- "$output"
tar -C "$stage" -czf "$output" "$bundle_name"
echo "Built $output"
