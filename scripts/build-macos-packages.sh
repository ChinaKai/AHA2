#!/usr/bin/env bash
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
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
signing_identity=""
validate_only=false

usage() {
  cat <<'EOF'
Usage: build-macos-packages.sh --version VERSION --input-exe PATH --arch amd64|arm64 [options]

Options:
  --feishu-plugin PATH              Feishu plugin binary (default: dist/plugins/feishu/darwin-<arch>/aha2-channel-feishu)
  --feishu-manifest PATH            Feishu plugin manifest (default: dist/plugins/feishu/darwin-<arch>/plugin.json)
  --output-dir PATH                 Output directory (default: dist)
  --signing-identity NAME           Optional Developer ID Installer identity
  --validate-only                   Validate contracts without running macOS package tools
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
    --signing-identity|--developer-id-installer|-SigningIdentity|-DeveloperIDInstaller) signing_identity="${2:?missing signing identity}"; shift 2 ;;
    --validate-only|-ValidateOnly) validate_only=true; shift ;;
    --help|-h) usage; exit 0 ;;
    *) echo "Unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

case "$arch" in
  amd64|x86_64) arch="amd64" ;;
  arm64|aarch64) arch="arm64" ;;
  *) echo "Arch must be amd64 or arm64." >&2; exit 2 ;;
esac

package_version="${version#v}"
if [[ ! "$package_version" =~ ^[0-9]+([.][0-9]+){0,3}([._-][0-9A-Za-z]+)?$ ]]; then
  echo "Version is not valid for a macOS package: $version" >&2
  exit 2
fi

default_feishu_dir="$repo/dist/plugins/feishu/darwin-${arch}"
if [[ -z "$feishu_plugin" ]]; then
  feishu_plugin="${default_feishu_dir}/aha2-channel-feishu"
fi
if [[ -z "$feishu_manifest" ]]; then
  feishu_manifest="${default_feishu_dir}/plugin.json"
fi

packaging="$repo/packaging/macos"
plist="$packaging/com.aha2.controlplane.plist"
preinstall="$packaging/scripts/preinstall"
postinstall="$packaging/scripts/postinstall"
uninstaller="$packaging/uninstall-aha2.sh"
for required in "$plist" "$preinstall" "$postinstall" "$uninstaller"; do
  [[ -f "$required" ]] || { echo "Missing packaging file: $required" >&2; exit 1; }
done

grep -Fq '<string>/usr/local/bin/aha2</string>' "$plist"
grep -Fq '<string>serve</string>' "$plist"
grep -Fq '<string>127.0.0.1:8766</string>' "$plist"
grep -Fq '<string>/Library/Application Support/AHA2</string>' "$plist"
grep -Fq '<key>RunAtLoad</key>' "$plist"
grep -Fq '<key>KeepAlive</key>' "$plist"
grep -Fq '<key>StandardErrorPath</key>' "$plist"
grep -Fq 'launchctl bootout' "$preinstall"
grep -Fq 'launchctl bootstrap' "$postinstall"
grep -Fq 'launchctl kickstart' "$postinstall"
grep -Fq 'plugins/channels/feishu' "$postinstall"
grep -Fq 'aha2-channel-feishu' "$postinstall"
grep -Fq 'plugin.json' "$postinstall"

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
    amd64) [[ "$file_description" == *x86_64* || "$file_description" == *x86-64* ]] || { echo "${label} is not macOS amd64: ${file_description}" >&2; exit 1; } ;;
    arm64) [[ "$file_description" == *arm64* || "$file_description" == *aarch64* ]] || { echo "${label} is not macOS arm64: ${file_description}" >&2; exit 1; } ;;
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

if $validate_only; then
  if $feishu_explicit; then
    validate_feishu_bundle "$feishu_plugin" "$feishu_manifest"
  fi
  if [[ -n "$input_exe" && -f "$input_exe" ]]; then
    echo "macOS package contracts valid; input executable found for $arch."
  else
    echo "macOS package contracts valid; input executable is not present, so pkgbuild was not run."
  fi
  exit 0
fi

[[ "$(uname -s)" == "Darwin" ]] || { echo "pkgbuild requires macOS. Use --validate-only on other systems." >&2; exit 1; }
[[ -n "$input_exe" && -f "$input_exe" ]] || { echo "Input executable not found: $input_exe" >&2; exit 1; }
command -v pkgbuild >/dev/null || { echo "pkgbuild was not found." >&2; exit 1; }
command -v plutil >/dev/null || { echo "plutil was not found." >&2; exit 1; }
command -v file >/dev/null || { echo "file was not found." >&2; exit 1; }

validate_macho_arch "$input_exe" "Input executable"
validate_feishu_bundle "$feishu_plugin" "$feishu_manifest"
validate_macho_arch "$feishu_plugin" "Feishu plugin"

stage="$(mktemp -d "${TMPDIR:-/tmp}/aha2-pkg.XXXXXX")"
trap 'rm -rf -- "$stage"' EXIT
root="$stage/root"
package_scripts="$stage/scripts"
feishu_stage_dir="$root/Library/Application Support/AHA2/plugins/channels/feishu"
/bin/mkdir -p "$root/usr/local/bin" "$root/usr/local/share/aha2" \
  "$root/Library/LaunchDaemons" "$feishu_stage_dir" "$package_scripts" "$output_dir"
/bin/cp "$input_exe" "$root/usr/local/bin/aha2"
/bin/cp "$plist" "$root/Library/LaunchDaemons/com.aha2.controlplane.plist"
/bin/cp "$uninstaller" "$root/usr/local/share/aha2/uninstall.sh"
/bin/cp "$feishu_plugin" "$feishu_stage_dir/aha2-channel-feishu"
/bin/cp "$feishu_manifest" "$feishu_stage_dir/plugin.json"
/bin/cp "$preinstall" "$postinstall" "$package_scripts/"
/bin/chmod 0755 "$root/usr/local/bin/aha2" "$root/usr/local/share/aha2/uninstall.sh" \
  "$feishu_stage_dir/aha2-channel-feishu" "$package_scripts/preinstall" "$package_scripts/postinstall"
/bin/chmod 0644 "$root/Library/LaunchDaemons/com.aha2.controlplane.plist" "$feishu_stage_dir/plugin.json"
plutil -lint "$root/Library/LaunchDaemons/com.aha2.controlplane.plist" >/dev/null

output="$output_dir/AHA2-macos-${arch}.pkg"
pkg_args=(--root "$root" --scripts "$package_scripts" --identifier com.aha2.controlplane \
  --version "$package_version" --install-location / --ownership recommended)
if [[ -n "$signing_identity" ]]; then
  pkg_args+=(--sign "$signing_identity")
fi
pkgbuild "${pkg_args[@]}" "$output"
echo "macOS package: $output"
