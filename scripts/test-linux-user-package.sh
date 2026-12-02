#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
repo_dir="$(cd "${script_dir}/.." && pwd -P)"
package_dir="${repo_dir}/packaging/linux-user"

assert_contains() {
    local file="$1"
    local expected="$2"
    if ! grep -Fq -- "$expected" "$file"; then
        echo "Expected '${expected}' in ${file}" >&2
        exit 1
    fi
}

bash -n "${script_dir}/build-linux-user-package.sh"
bash -n "${script_dir}/build-feishu-plugin.sh"
bash -n "${package_dir}/install.sh"
bash -n "${package_dir}/uninstall.sh"

if grep -Fq '.exe' "${repo_dir}/plugins/feishu/plugin.json"; then
    echo "plugins/feishu/plugin.json must not hardcode .exe" >&2
    exit 1
fi
assert_contains "${repo_dir}/plugins/feishu/plugin.json" '"executable": "SET_BY_PACKAGING_EXECUTABLE"'
assert_contains "${repo_dir}/plugins/feishu/plugin.json" '"sha256": "SET_BY_PACKAGING"'

if grep -R -Eq '(^|[^[:alnum:]_])sudo([^[:alnum:]_]|$)|/var/lib/aha2|/usr/local' "${package_dir}"; then
    echo "Linux user packaging must not reference sudo, /var/lib/aha2, or /usr/local" >&2
    exit 1
fi

assert_contains "${package_dir}/aha2.service.in" "WantedBy=default.target"
assert_contains "${package_dir}/aha2.service.in" 'EnvironmentFile=-@CONFIG_DIR_UNQUOTED@/aha2.env'
assert_contains "${package_dir}/aha2.env.in" "AHA2_LISTEN=@LISTEN_ADDR@"
assert_contains "${package_dir}/aha2.env.in" "AHA2_DATA_DIR=@DATA_DIR@"
assert_contains "${package_dir}/install.sh" "systemctl --user daemon-reload"
assert_contains "${package_dir}/install.sh" "systemctl --user enable --now aha2.service"
assert_contains "${package_dir}/install.sh" "plugins/channels/feishu"
assert_contains "${package_dir}/uninstall.sh" "Persistent data was retained at:"

if grep -Eq 'rm[[:space:]]+-rf?.*data_dir' "${package_dir}/uninstall.sh"; then
    echo "uninstall.sh must not remove persistent user data directory" >&2
    exit 1
fi

work_dir="$(mktemp -d "${TMPDIR:-/tmp}/aha2-linux-user-test.XXXXXX")"
cleanup() {
    rm -rf -- "$work_dir"
}
trap cleanup EXIT

printf '#!/bin/sh\nexit 0\n' > "${work_dir}/aha2"
chmod 0755 "${work_dir}/aha2"
printf '#!/bin/sh\nexit 0\n' > "${work_dir}/aha2-channel-feishu"
chmod 0755 "${work_dir}/aha2-channel-feishu"
feishu_sha="$(sha256sum "${work_dir}/aha2-channel-feishu" | awk '{print $1}')"
sed \
    -e 's/SET_BY_PACKAGING_EXECUTABLE/aha2-channel-feishu/g' \
    -e "s/SET_BY_PACKAGING/${feishu_sha}/g" \
    "${repo_dir}/plugins/feishu/plugin.json" > "${work_dir}/plugin.json"

amd64_output="$(bash "${script_dir}/build-linux-user-package.sh" --version 1.2.3 --arch amd64 --input-exe "${work_dir}/aha2" --feishu-plugin "${work_dir}/aha2-channel-feishu" --feishu-manifest "${work_dir}/plugin.json" --output-dir "${work_dir}/out-amd64" --validate-only 2>&1)"
grep -Fq "AHA2-linux-amd64.tar.gz" <<<"$amd64_output"
grep -Fq "Feishu plugin bundle validated" <<<"$amd64_output"

arm64_output="$(bash "${script_dir}/build-linux-user-package.sh" -Version v1.2.3 -Arch arm64 -InputExe "${work_dir}/aha2" -FeishuPlugin "${work_dir}/aha2-channel-feishu" -FeishuManifest "${work_dir}/plugin.json" -OutputDir "${work_dir}/out-arm64" -ValidateOnly 2>&1)"
grep -Fq "AHA2-linux-arm64.tar.gz" <<<"$arm64_output"

armv7_output="$(bash "${script_dir}/build-linux-user-package.sh" --version 1.2.3 --arch armv7 --input-exe "${work_dir}/aha2" --feishu-plugin "${work_dir}/aha2-channel-feishu" --feishu-manifest "${work_dir}/plugin.json" --output-dir "${work_dir}/out-armv7" --validate-only 2>&1)"
grep -Fq "AHA2-linux-armv7.tar.gz" <<<"$armv7_output"

sed 's/"aha2-channel-feishu"/"aha2-channel-feishu.exe"/' "${work_dir}/plugin.json" > "${work_dir}/bad-exe-plugin.json"
if bash "${script_dir}/build-linux-user-package.sh" --version 1.2.3 --arch amd64 --input-exe "${work_dir}/aha2" --feishu-plugin "${work_dir}/aha2-channel-feishu" --feishu-manifest "${work_dir}/bad-exe-plugin.json" --output-dir "${work_dir}/out-bad" --validate-only >/dev/null 2>&1; then
    echo "build-linux-user-package.sh must reject .exe in Linux plugin manifest" >&2
    exit 1
fi

sed "s/${feishu_sha}/0000000000000000000000000000000000000000000000000000000000000000/" "${work_dir}/plugin.json" > "${work_dir}/bad-sha-plugin.json"
if bash "${script_dir}/build-linux-user-package.sh" --version 1.2.3 --arch amd64 --input-exe "${work_dir}/aha2" --feishu-plugin "${work_dir}/aha2-channel-feishu" --feishu-manifest "${work_dir}/bad-sha-plugin.json" --output-dir "${work_dir}/out-bad" --validate-only >/dev/null 2>&1; then
    echo "build-linux-user-package.sh must reject mismatched Feishu plugin SHA-256" >&2
    exit 1
fi

# Exercise install.sh, upgrade preservation, and uninstall.sh inside a clean temporary HOME.
bundle_dir="${work_dir}/bundle"
mkdir -p "${bundle_dir}/bin" "${bundle_dir}/plugins/channels/feishu" "${bundle_dir}/systemd"
cp "${work_dir}/aha2" "${bundle_dir}/bin/aha2"
cp "${work_dir}/aha2-channel-feishu" "${bundle_dir}/plugins/channels/feishu/aha2-channel-feishu"
cp "${work_dir}/plugin.json" "${bundle_dir}/plugins/channels/feishu/plugin.json"
cp "${package_dir}/install.sh" "${bundle_dir}/install.sh"
cp "${package_dir}/uninstall.sh" "${bundle_dir}/uninstall.sh"
cp "${package_dir}/aha2.service.in" "${bundle_dir}/systemd/aha2.service.in"
cp "${package_dir}/aha2.env.in" "${bundle_dir}/systemd/aha2.env.in"

runtime="$bundle_dir/aha2-browser-runtime"
mkdir -p "$runtime/browser-host/node_modules/"{playwright,playwright-core}
cp "$bundle_dir/bin/aha2" "$runtime/node"
printf '// fixture\n' > "$runtime/browser-host/host.mjs"
for pkg in playwright playwright-core; do printf '{}\n' > "$runtime/browser-host/node_modules/$pkg/package.json"; done
cp "$(dirname "$0")/../packaging/browser-runtime.sh" "$bundle_dir/browser-runtime.sh"
fake_home="${work_dir}/home"
mkdir -p "${fake_home}"
env -u XDG_BIN_HOME -u XDG_DATA_HOME -u XDG_CONFIG_HOME -u AHA2_DATA_DIR -u AHA2_LISTEN \
    HOME="${fake_home}" bash "${bundle_dir}/install.sh" --no-systemd >/dev/null

test -x "${fake_home}/.local/bin/aha2"
test -x "${fake_home}/.local/share/aha2/plugins/channels/feishu/aha2-channel-feishu"
test -f "${fake_home}/.local/share/aha2/plugins/channels/feishu/plugin.json"
test -f "${fake_home}/.config/aha2/aha2.env"
test -f "${fake_home}/.config/systemd/user/aha2.service"
grep -Fq "ExecStart=\"${fake_home}/.local/bin/aha2\" serve" "${fake_home}/.config/systemd/user/aha2.service"
grep -Fq "AHA2_DATA_DIR=${fake_home}/.local/share/aha2" "${fake_home}/.config/aha2/aha2.env"

# Upgrade must preserve existing data and customized aha2.env.
printf 'keep-db\n' > "${fake_home}/.local/share/aha2/aha2.db"
printf 'AHA2_LISTEN=0.0.0.0:9999\nAHA2_DATA_DIR=%s\n' "${fake_home}/.local/share/aha2" > "${fake_home}/.config/aha2/aha2.env"
env -u XDG_BIN_HOME -u XDG_DATA_HOME -u XDG_CONFIG_HOME -u AHA2_DATA_DIR -u AHA2_LISTEN \
    HOME="${fake_home}" bash "${bundle_dir}/install.sh" --no-systemd >/dev/null
grep -Fq 'keep-db' "${fake_home}/.local/share/aha2/aha2.db"
grep -Fq 'AHA2_LISTEN=0.0.0.0:9999' "${fake_home}/.config/aha2/aha2.env"

# Uninstall must remove binaries and service unit while keeping persistent data and config.
env -u XDG_BIN_HOME -u XDG_DATA_HOME -u XDG_CONFIG_HOME -u AHA2_DATA_DIR -u AHA2_LISTEN \
    HOME="${fake_home}" bash "${fake_home}/.local/share/aha2/uninstall.sh" >/dev/null
test ! -e "${fake_home}/.local/bin/aha2"
test ! -e "${fake_home}/.config/systemd/user/aha2.service"
test ! -e "${fake_home}/.local/share/aha2/plugins/channels/feishu/aha2-channel-feishu"
grep -Fq 'keep-db' "${fake_home}/.local/share/aha2/aha2.db"
grep -Fq 'AHA2_LISTEN=0.0.0.0:9999' "${fake_home}/.config/aha2/aha2.env"

# Verify XDG_DATA_HOME and XDG_BIN_HOME overrides.
xdg_bin="${work_dir}/xdg-bin"
xdg_data="${work_dir}/xdg-data"
xdg_cfg="${work_dir}/xdg-cfg"
env -u AHA2_DATA_DIR -u AHA2_LISTEN \
    HOME="${fake_home}" XDG_BIN_HOME="${xdg_bin}" XDG_DATA_HOME="${xdg_data}" XDG_CONFIG_HOME="${xdg_cfg}" \
    bash "${bundle_dir}/install.sh" --no-systemd >/dev/null
test -x "${xdg_bin}/aha2"
test -x "${xdg_data}/aha2/plugins/channels/feishu/aha2-channel-feishu"
test -f "${xdg_cfg}/systemd/user/aha2.service"

# S2 + N2: custom --data-dir / --listen / --bin-dir install -> argument-less upgrade preserves paths & updates plugin -> argument-less uninstall removes custom paths while retaining data.
s2_home="${work_dir}/s2-home"
custom_bin="${work_dir}/custom-bin"
custom_data="${work_dir}/custom-data"
mkdir -p "${s2_home}"
env -u XDG_BIN_HOME -u XDG_DATA_HOME -u XDG_CONFIG_HOME -u AHA2_DATA_DIR -u AHA2_LISTEN \
    HOME="${s2_home}" bash "${bundle_dir}/install.sh" --bin-dir "${custom_bin}" --data-dir "${custom_data}" --listen "127.0.0.1:9876" --no-systemd >/dev/null
printf 's2-db\n' > "${custom_data}/aha2.db"

# Build an updated mock plugin in bundle_dir and run argument-less upgrade.
printf '#!/bin/sh\necho v2\n' > "${bundle_dir}/plugins/channels/feishu/aha2-channel-feishu"
chmod 0755 "${bundle_dir}/plugins/channels/feishu/aha2-channel-feishu"
feishu_sha_v2="$(sha256sum "${bundle_dir}/plugins/channels/feishu/aha2-channel-feishu" | awk '{print $1}')"
sed \
    -e 's/SET_BY_PACKAGING_EXECUTABLE/aha2-channel-feishu/g' \
    -e "s/SET_BY_PACKAGING/${feishu_sha_v2}/g" \
    "${repo_dir}/plugins/feishu/plugin.json" > "${bundle_dir}/plugins/channels/feishu/plugin.json"

env -u XDG_BIN_HOME -u XDG_DATA_HOME -u XDG_CONFIG_HOME -u AHA2_DATA_DIR -u AHA2_LISTEN \
    HOME="${s2_home}" bash "${bundle_dir}/install.sh" --no-systemd >/dev/null
grep -Fq 'echo v2' "${custom_data}/plugins/channels/feishu/aha2-channel-feishu"
grep -Fq "${feishu_sha_v2}" "${custom_data}/plugins/channels/feishu/plugin.json"
grep -Fq 's2-db' "${custom_data}/aha2.db"
grep -Fq "AHA2_LISTEN=127.0.0.1:9876" "${s2_home}/.config/aha2/aha2.env"
grep -Fq "Environment=\"AHA2_DATA_DIR=${custom_data}\"" "${s2_home}/.config/systemd/user/aha2.service"
grep -Fq "Environment=\"AHA2_LISTEN=127.0.0.1:9876\"" "${s2_home}/.config/systemd/user/aha2.service"
test ! -e "${s2_home}/.local/share/aha2/plugins/channels/feishu/aha2-channel-feishu"

env -u XDG_BIN_HOME -u XDG_DATA_HOME -u XDG_CONFIG_HOME -u AHA2_DATA_DIR -u AHA2_LISTEN \
    HOME="${s2_home}" bash "${custom_data}/uninstall.sh" >/dev/null
test ! -e "${custom_bin}/aha2"
test ! -e "${s2_home}/.config/systemd/user/aha2.service"
test ! -e "${custom_data}/plugins/channels/feishu/aha2-channel-feishu"
grep -Fq 's2-db' "${custom_data}/aha2.db"

# S1 + N3: special characters (%, space, backslash) in paths are escaped for systemd unit & aha2.env.
special_home="${work_dir}/home 100% pct"
special_data="${work_dir}/data 100%\\slash"
special_cfg="${work_dir}/cfg 100%\\slash"
mkdir -p "${special_home}"
env -u XDG_BIN_HOME -u XDG_DATA_HOME -u XDG_CONFIG_HOME -u AHA2_DATA_DIR -u AHA2_LISTEN \
    HOME="${special_home}" bash "${bundle_dir}/install.sh" --data-dir "${special_data}" --config-dir "${special_cfg}" --no-systemd >/dev/null
unit_file="${special_home}/.config/systemd/user/aha2.service"
grep -Fq '100%%' "${unit_file}"
grep -Fq '100%%\\slash' "${unit_file}"
grep -Fq 'AHA2_DATA_DIR="' "${special_cfg}/aha2.env"
if command -v systemd-analyze >/dev/null 2>&1; then
    systemd-analyze --user verify "${unit_file}"
fi
# Argument-less upgrade with quoted/escaped aha2.env must round-trip the exact special_data path.
env -u XDG_BIN_HOME -u XDG_DATA_HOME -u XDG_CONFIG_HOME -u AHA2_DATA_DIR -u AHA2_LISTEN \
    HOME="${special_home}" bash "${bundle_dir}/install.sh" --config-dir "${special_cfg}" --no-systemd >/dev/null
test -f "${special_data}/plugins/channels/feishu/plugin.json"

echo "Linux user package templates, builder arguments, and install/upgrade/uninstall contracts are valid."
