#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
repo_dir="$(cd "${script_dir}/.." && pwd -P)"
package_dir="${repo_dir}/packaging/linux-user"

version="${Version:-}"
arch="${Arch:-}"
input_exe="${InputExe:-}"
feishu_plugin="${FeishuPlugin:-${InputFeishuPlugin:-}}"
feishu_manifest="${FeishuManifest:-${InputFeishuManifest:-}}"
feishu_explicit=false
if [[ -n "$feishu_plugin" || -n "$feishu_manifest" ]]; then
    feishu_explicit=true
fi
output_dir="${OutputDir:-${repo_dir}/dist/linux}"
validate_only="${ValidateOnly:-false}"

usage() {
    cat <<'EOF'
Usage: scripts/build-linux-user-package.sh --version VERSION --arch amd64|arm64|armv7 \
       --input-exe PATH [--feishu-plugin PATH] [--feishu-manifest PATH] \
       [--output-dir PATH] [--validate-only]

Builds a user-level Linux tar.gz archive containing aha2, the bundled Feishu
channel plugin + manifest, install.sh, uninstall.sh, and systemd --user templates.

When --feishu-plugin / --feishu-manifest are omitted during a real build, the
script defaults to dist/plugins/feishu/linux-<arch>/{aha2-channel-feishu,plugin.json}
and fails if either file is missing or its SHA-256 does not match.
EOF
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --version|-Version)
            version="${2:-}"
            shift 2
            ;;
        --arch|-Arch)
            arch="${2:-}"
            shift 2
            ;;
        --input-exe|-InputExe)
            input_exe="${2:-}"
            shift 2
            ;;
        --feishu-plugin|-FeishuPlugin|--input-feishu-plugin|-InputFeishuPlugin)
            feishu_plugin="${2:-}"
            feishu_explicit=true
            shift 2
            ;;
        --feishu-manifest|-FeishuManifest|--input-feishu-manifest|-InputFeishuManifest)
            feishu_manifest="${2:-}"
            feishu_explicit=true
            shift 2
            ;;
        --output-dir|-OutputDir)
            output_dir="${2:-}"
            shift 2
            ;;
        --validate-only|-ValidateOnly)
            validate_only=true
            shift
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            echo "Unknown argument: $1" >&2
            usage >&2
            exit 2
            ;;
    esac
done

version="${version#v}"
if [[ -z "$version" || ! "$version" =~ ^[0-9]+(\.[0-9]+)*([~+-][0-9A-Za-z.+-]+)?$ ]]; then
    echo "Version must start with digits (for example 0.2.1): ${version}" >&2
    exit 2
fi

case "$arch" in
    amd64|x86_64)
        plugin_arch=amd64
        ;;
    arm64|aarch64)
        plugin_arch=arm64
        ;;
    armv7|armhf|armv7l|armv7hl)
        plugin_arch=armv7
        ;;
    *)
        echo "Arch must be amd64, arm64, armv7, x86_64, aarch64, armhf, armv7l, or armv7hl." >&2
        exit 2
        ;;
esac

if [[ -z "$input_exe" || ! -f "$input_exe" ]]; then
    echo "InputExe was not found: ${input_exe}" >&2
    exit 2
fi

default_feishu_dir="${repo_dir}/dist/plugins/feishu/linux-${plugin_arch}"
if [[ -z "$feishu_plugin" ]]; then
    feishu_plugin="${default_feishu_dir}/aha2-channel-feishu"
fi
if [[ -z "$feishu_manifest" ]]; then
    feishu_manifest="${default_feishu_dir}/plugin.json"
fi

required_files=(
    "${package_dir}/install.sh"
    "${package_dir}/uninstall.sh"
    "${package_dir}/aha2.service.in"
    "${package_dir}/aha2.env.in"
)
for file in "${required_files[@]}"; do
    if [[ ! -f "$file" ]]; then
        echo "Missing Linux user packaging file: ${file}" >&2
        exit 1
    fi
done

bash -n "${package_dir}/install.sh" "${package_dir}/uninstall.sh"
grep -Fq 'AHA2_LISTEN=@LISTEN_ADDR@' "${package_dir}/aha2.env.in"
grep -Fq 'AHA2_DATA_DIR=@DATA_DIR@' "${package_dir}/aha2.env.in"
grep -Fq 'WantedBy=default.target' "${package_dir}/aha2.service.in"
grep -Fq 'plugins/channels/feishu' "${package_dir}/install.sh"
grep -Fq 'systemctl --user' "${package_dir}/install.sh"
if grep -Eq '(^|[^[:alnum:]_])sudo([^[:alnum:]_]|$)|/var/lib/aha2|/usr/local' "${package_dir}/install.sh" "${package_dir}/uninstall.sh" "${package_dir}/aha2.service.in" "${package_dir}/aha2.env.in"; then
    echo "Linux user packaging files must not reference sudo, /var/lib/aha2, or /usr/local." >&2
    exit 1
fi

validate_elf_arch() {
    local binary_path="$1"
    local label="$2"
    if ! command -v file >/dev/null 2>&1; then
        return 0
    fi
    local binary_info
    binary_info="$(file -b "$binary_path")"
    case "$plugin_arch" in
        amd64)
            if [[ "$binary_info" != *"ELF 64-bit"* || "$binary_info" != *"x86-64"* ]]; then
                echo "${label} is not an amd64 ELF binary: $binary_info" >&2
                exit 2
            fi
            ;;
        arm64)
            if [[ "$binary_info" != *"ELF 64-bit"* || "$binary_info" != *"ARM aarch64"* ]]; then
                echo "${label} is not an arm64 ELF binary: $binary_info" >&2
                exit 2
            fi
            ;;
        armv7)
            if [[ "$binary_info" != *"ELF 32-bit"* || "$binary_info" != *"ARM"* ]]; then
                echo "${label} is not an armv7 ELF binary: $binary_info" >&2
                exit 2
            fi
            ;;
    esac
}

validate_feishu_bundle() {
    local plugin_path="$1"
    local manifest_path="$2"
    if [[ ! -f "$plugin_path" ]]; then
        echo "Feishu plugin binary not found: ${plugin_path}. Run scripts/build-feishu-plugin.sh linux/${plugin_arch} or pass --feishu-plugin." >&2
        exit 2
    fi
    if [[ ! -f "$manifest_path" ]]; then
        echo "Feishu plugin manifest not found: ${manifest_path}. Run scripts/build-feishu-plugin.sh linux/${plugin_arch} or pass --feishu-manifest." >&2
        exit 2
    fi
    if grep -Fq "SET_BY_PACKAGING" "$manifest_path"; then
        echo "Feishu plugin manifest still contains packaging placeholders: ${manifest_path}" >&2
        exit 2
    fi

    local actual_sha256
    actual_sha256="$(sha256sum "$plugin_path" | awk '{print $1}')"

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
            echo "feishu manifest executable must be aha2-channel-feishu: ${manifest_path}" >&2
            exit 2
        }
        grep -Eiq "\"sha256\"[[:space:]]*:[[:space:]]*\"${actual_sha256}\"" "$manifest_path" || {
            echo "feishu manifest sha256 mismatch for ${plugin_path}" >&2
            exit 2
        }
    fi
}

mkdir -p "$output_dir"
output_dir="$(cd "$output_dir" && pwd -P)"
input_exe="$(cd "$(dirname "$input_exe")" && pwd -P)/$(basename "$input_exe")"

bundle_name="AHA2-linux-${plugin_arch}"
archive_output="${output_dir}/${bundle_name}.tar.gz"

echo "Linux user archive output: ${archive_output}"

if [[ "$validate_only" == "true" || "$validate_only" == "1" ]]; then
    if [[ "$feishu_explicit" == "true" ]]; then
        validate_feishu_bundle "$feishu_plugin" "$feishu_manifest"
        echo "Feishu plugin bundle validated: ${feishu_plugin}"
    fi
    exit 0
fi

validate_elf_arch "$input_exe" "InputExe"
validate_feishu_bundle "$feishu_plugin" "$feishu_manifest"
feishu_plugin="$(cd "$(dirname "$feishu_plugin")" && pwd -P)/$(basename "$feishu_plugin")"
feishu_manifest="$(cd "$(dirname "$feishu_manifest")" && pwd -P)/$(basename "$feishu_manifest")"
validate_elf_arch "$feishu_plugin" "FeishuPlugin"

work_dir="$(mktemp -d "${TMPDIR:-/tmp}/aha2-linux-user-pkg.XXXXXX")"
cleanup() {
    rm -rf -- "$work_dir"
}
trap cleanup EXIT

stage_root="${work_dir}/${bundle_name}"
install -d -m 0755 \
    "${stage_root}" \
    "${stage_root}/bin" \
    "${stage_root}/plugins" \
    "${stage_root}/plugins/channels" \
    "${stage_root}/plugins/channels/feishu" \
    "${stage_root}/systemd"

bash "$repo_dir/scripts/stage-unix-browser-runtime.sh" linux "$plugin_arch" "$stage_root"

printf '%s\n' "$version" > "${stage_root}/VERSION"
chmod 0644 "${stage_root}/VERSION"
install -m 0755 "${package_dir}/install.sh" "${stage_root}/install.sh"
install -m 0755 "${package_dir}/uninstall.sh" "${stage_root}/uninstall.sh"
install -m 0755 "$input_exe" "${stage_root}/bin/aha2"
install -m 0755 "$feishu_plugin" "${stage_root}/plugins/channels/feishu/aha2-channel-feishu"
install -m 0644 "$feishu_manifest" "${stage_root}/plugins/channels/feishu/plugin.json"
install -m 0644 "${package_dir}/aha2.service.in" "${stage_root}/systemd/aha2.service.in"
install -m 0644 "${package_dir}/aha2.env.in" "${stage_root}/systemd/aha2.env.in"

rm -f -- "$archive_output"
tar -C "$work_dir" -czf "$archive_output" "$bundle_name"
echo "Built ${archive_output}"
