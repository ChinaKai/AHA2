#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo_dir="$(cd "${script_dir}/.." && pwd)"
package_dir="${repo_dir}/packaging/linux"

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
Usage: scripts/build-linux-packages.sh --version VERSION --arch amd64|arm64|armv7 \
       --input-exe PATH [--feishu-plugin PATH] [--feishu-manifest PATH] \
       [--output-dir PATH] [--validate-only]

PowerShell-style names (-Version, -Arch, -InputExe, -FeishuPlugin,
-FeishuManifest, -InputFeishuPlugin, -InputFeishuManifest, -OutputDir,
-ValidateOnly) and matching environment variables are also accepted.

When --feishu-plugin / --feishu-manifest are omitted during a real build, the
script defaults to dist/plugins/feishu/linux-<arch>/{aha2-channel-feishu,plugin.json}
and fails if either file is missing.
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
        --help|-h)
            usage
            exit 0
            ;;
        *)
            echo "unknown argument: $1" >&2
            usage >&2
            exit 2
            ;;
    esac
done

if [[ "$version" =~ ^[vV][0-9] ]]; then
    version="${version:1}"
fi
if [[ ! "$version" =~ ^[0-9][0-9A-Za-z._+]*$ ]]; then
    echo "Version must start with a digit and contain only letters, digits, dot, underscore, or plus." >&2
    exit 2
fi

case "$arch" in
    amd64|x86_64)
        deb_arch=amd64
        rpm_arch=x86_64
        plugin_arch=amd64
        ;;
    arm64|aarch64)
        deb_arch=arm64
        rpm_arch=aarch64
        plugin_arch=arm64
        ;;
    armv7|armhf|armv7l|armv7hl)
        deb_arch=armhf
        rpm_arch=armv7hl
        plugin_arch=armv7
        ;;
    *)
        echo "Arch must be amd64, arm64, armv7, x86_64, aarch64, armhf, armv7l, or armv7hl." >&2
        exit 2
        ;;
esac

if [[ -z "$input_exe" || ! -f "$input_exe" ]]; then
    echo "InputExe must name an existing AHA2 Linux binary." >&2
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
    "${package_dir}/aha2.service"
    "${package_dir}/aha2.env"
    "${package_dir}/debian/control.in"
    "${package_dir}/debian/conffiles"
    "${package_dir}/debian/postinst"
    "${package_dir}/debian/prerm"
    "${package_dir}/debian/postrm"
    "${package_dir}/rpm/aha2.spec.in"
)
for required in "${required_files[@]}"; do
    if [[ ! -f "$required" ]]; then
        echo "missing packaging file: $required" >&2
        exit 1
    fi
done

grep -Fq 'User=aha2' "${package_dir}/aha2.service"
grep -Fq 'Group=aha2' "${package_dir}/aha2.service"
grep -Fq 'EnvironmentFile=/etc/aha2/aha2.env' "${package_dir}/aha2.service"
grep -Fq 'ExecStart=/usr/bin/aha2 serve' "${package_dir}/aha2.service"
grep -Fq 'Restart=on-failure' "${package_dir}/aha2.service"
grep -Fxq 'AHA2_LISTEN=127.0.0.1:8766' "${package_dir}/aha2.env"
grep -Fxq 'AHA2_DATA_DIR=/var/lib/aha2' "${package_dir}/aha2.env"
grep -Fxq '/etc/aha2/aha2.env' "${package_dir}/debian/conffiles"
grep -Fq '%config(noreplace) /etc/aha2/aha2.env' "${package_dir}/rpm/aha2.spec.in"
grep -Fq '/var/lib/aha2/plugins/channels/feishu/aha2-channel-feishu' "${package_dir}/debian/postinst"
grep -Fq '/var/lib/aha2/plugins/channels/feishu/plugin.json' "${package_dir}/debian/postinst"
grep -Fq '/var/lib/aha2/plugins/channels/feishu/aha2-channel-feishu' "${package_dir}/rpm/aha2.spec.in"
grep -Fq '/var/lib/aha2/plugins/channels/feishu/plugin.json' "${package_dir}/rpm/aha2.spec.in"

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
output_dir="$(cd "$output_dir" && pwd)"
input_exe="$(cd "$(dirname "$input_exe")" && pwd)/$(basename "$input_exe")"
deb_output="${output_dir}/aha2_${version}_${deb_arch}.deb"
rpm_output="${output_dir}/aha2-${version}-1.${rpm_arch}.rpm"

echo "validated AHA2 Linux package inputs: version=${version} deb_arch=${deb_arch} rpm_arch=${rpm_arch}"
echo "DEB output: ${deb_output}"
echo "RPM output: ${rpm_output}"

if [[ "$validate_only" == "true" || "$validate_only" == "1" ]]; then
    if [[ "$feishu_explicit" == "true" ]]; then
        validate_feishu_bundle "$feishu_plugin" "$feishu_manifest"
        echo "Feishu plugin bundle validated: ${feishu_plugin}"
    fi
    if ! command -v rpmbuild >/dev/null 2>&1; then
        echo "RPM template validated; rpmbuild is not installed, so no RPM will be produced." >&2
    fi
    exit 0
fi

validate_elf_arch "$input_exe" "InputExe"
validate_feishu_bundle "$feishu_plugin" "$feishu_manifest"
feishu_plugin="$(cd "$(dirname "$feishu_plugin")" && pwd)/$(basename "$feishu_plugin")"
feishu_manifest="$(cd "$(dirname "$feishu_manifest")" && pwd)/$(basename "$feishu_manifest")"
validate_elf_arch "$feishu_plugin" "FeishuPlugin"

if ! command -v dpkg-deb >/dev/null 2>&1; then
    echo "dpkg-deb is required to build the Debian package." >&2
    exit 1
fi

work_dir="$(mktemp -d)"
cleanup() {
    rm -rf -- "$work_dir"
}
trap cleanup EXIT
rm -f -- "$deb_output" "$rpm_output"

deb_root="${work_dir}/deb"
install -d -m 0755 "${deb_root}/DEBIAN" "${deb_root}/usr" "${deb_root}/usr/bin" \
    "${deb_root}/etc" "${deb_root}/etc/aha2" \
    "${deb_root}/lib" "${deb_root}/lib/systemd" "${deb_root}/lib/systemd/system" \
    "${deb_root}/var" "${deb_root}/var/lib" "${deb_root}/var/lib/aha2" \
    "${deb_root}/var/lib/aha2/plugins" "${deb_root}/var/lib/aha2/plugins/channels" \
    "${deb_root}/var/lib/aha2/plugins/channels/feishu"
install -m 0755 "$input_exe" "${deb_root}/usr/bin/aha2"
install -m 0644 "${package_dir}/aha2.env" "${deb_root}/etc/aha2/aha2.env"
install -m 0644 "${package_dir}/aha2.service" "${deb_root}/lib/systemd/system/aha2.service"
install -m 0755 "$feishu_plugin" "${deb_root}/var/lib/aha2/plugins/channels/feishu/aha2-channel-feishu"
install -m 0644 "$feishu_manifest" "${deb_root}/var/lib/aha2/plugins/channels/feishu/plugin.json"
sed -e "s/@VERSION@/${version}/g" -e "s/@ARCH@/${deb_arch}/g" "${package_dir}/debian/control.in" > "${deb_root}/DEBIAN/control"
install -m 0644 "${package_dir}/debian/conffiles" "${deb_root}/DEBIAN/conffiles"
for maintainer_script in postinst prerm postrm; do
    install -m 0755 "${package_dir}/debian/${maintainer_script}" "${deb_root}/DEBIAN/${maintainer_script}"
done
dpkg-deb --root-owner-group --build "$deb_root" "$deb_output"

if command -v rpmbuild >/dev/null 2>&1; then
    rpm_root="${work_dir}/rpm"
    install -d "${rpm_root}/BUILD" "${rpm_root}/BUILDROOT" "${rpm_root}/RPMS" "${rpm_root}/SOURCES" "${rpm_root}/SPECS" "${rpm_root}/SRPMS"
    install -m 0755 "$input_exe" "${rpm_root}/SOURCES/aha2"
    install -m 0644 "${package_dir}/aha2.service" "${rpm_root}/SOURCES/aha2.service"
    install -m 0644 "${package_dir}/aha2.env" "${rpm_root}/SOURCES/aha2.env"
    install -m 0755 "$feishu_plugin" "${rpm_root}/SOURCES/aha2-channel-feishu"
    install -m 0644 "$feishu_manifest" "${rpm_root}/SOURCES/plugin.json"
    sed -e "s/@VERSION@/${version}/g" -e "s/@RPM_ARCH@/${rpm_arch}/g" "${package_dir}/rpm/aha2.spec.in" > "${rpm_root}/SPECS/aha2.spec"
    rpmbuild -bb --target "$rpm_arch" --define "_topdir ${rpm_root}" "${rpm_root}/SPECS/aha2.spec"
    built_rpm="${rpm_root}/RPMS/${rpm_arch}/aha2-${version}-1.${rpm_arch}.rpm"
    if [[ ! -f "$built_rpm" ]]; then
        echo "rpmbuild completed without the expected artifact: $built_rpm" >&2
        exit 1
    fi
    install -m 0644 "$built_rpm" "$rpm_output"
else
    echo "RPM build skipped: install rpmbuild and rerun; --validate-only already covers template validation." >&2
fi

sha256sum "$deb_output"
if [[ -f "$rpm_output" ]]; then
    sha256sum "$rpm_output"
fi
