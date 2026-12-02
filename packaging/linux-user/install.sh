#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"

bin_dir="${XDG_BIN_HOME:-${HOME}/.local/bin}"
data_dir="${AHA2_DATA_DIR:-${XDG_DATA_HOME:-${HOME}/.local/share}/aha2}"
config_dir="${XDG_CONFIG_HOME:-${HOME}/.config}/aha2"
systemd_user_dir="${XDG_CONFIG_HOME:-${HOME}/.config}/systemd/user"
listen_addr="${AHA2_LISTEN:-127.0.0.1:8766}"
enable_systemd=true

usage() {
    cat <<'EOF'
Usage: ./install.sh [options]

Install or upgrade AHA2 for the current Linux user (no root privileges required).

Options:
  --bin-dir PATH       Binary install directory (default: ${XDG_BIN_HOME:-$HOME/.local/bin})
  --data-dir PATH      Persistent data directory (default: ${XDG_DATA_HOME:-$HOME/.local/share}/aha2)
  --config-dir PATH    User config directory (default: ${XDG_CONFIG_HOME:-$HOME/.config}/aha2)
  --systemd-dir PATH   systemd --user unit directory (default: ${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user)
  --listen ADDR        Default listen address written on first install (default: 127.0.0.1:8766)
  --no-systemd         Install files and unit template without calling systemctl --user
  -h, --help           Show this help
EOF
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --bin-dir)
            bin_dir="${2:?missing value for --bin-dir}"
            shift 2
            ;;
        --data-dir)
            data_dir="${2:?missing value for --data-dir}"
            shift 2
            ;;
        --config-dir)
            config_dir="${2:?missing value for --config-dir}"
            shift 2
            ;;
        --systemd-dir)
            systemd_user_dir="${2:?missing value for --systemd-dir}"
            shift 2
            ;;
        --listen)
            listen_addr="${2:?missing value for --listen}"
            shift 2
            ;;
        --no-systemd)
            enable_systemd=false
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

src_bin="${script_dir}/bin/aha2"
src_feishu_bin="${script_dir}/plugins/channels/feishu/aha2-channel-feishu"
src_feishu_manifest="${script_dir}/plugins/channels/feishu/plugin.json"
src_service_tpl="${script_dir}/systemd/aha2.service.in"
src_env_tpl="${script_dir}/systemd/aha2.env.in"
src_uninstall="${script_dir}/uninstall.sh"

for required in "$src_bin" "$src_feishu_bin" "$src_feishu_manifest" "$src_service_tpl" "$src_env_tpl" "$src_uninstall"; do
    if [[ ! -f "$required" ]]; then
        echo "Missing package file: ${required}" >&2
        exit 1
    fi
done

if grep -Fq "SET_BY_PACKAGING" "$src_feishu_manifest"; then
    echo "Feishu plugin manifest still contains packaging placeholders: ${src_feishu_manifest}" >&2
    exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
    actual_sha="$(sha256sum "$src_feishu_bin" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
    actual_sha="$(shasum -a 256 "$src_feishu_bin" | awk '{print $1}')"
else
    echo "Neither sha256sum nor shasum was found." >&2
    exit 1
fi

if ! grep -Eq '"executable"[[:space:]]*:[[:space:]]*"aha2-channel-feishu"' "$src_feishu_manifest"; then
    echo "Feishu plugin manifest executable must be aha2-channel-feishu." >&2
    exit 1
fi
if ! grep -Eiq "\"sha256\"[[:space:]]*:[[:space:]]*\"${actual_sha}\"" "$src_feishu_manifest"; then
    echo "Feishu plugin SHA-256 does not match manifest: ${src_feishu_bin}" >&2
    exit 1
fi

escape_sed() {
    printf '%s' "$1" | sed -e 's/[\\&|]/\\&/g'
}

atomic_install() {
    local mode="$1"
    local src="$2"
    local dst="$3"
    local tmp="${dst}.tmp.$$"
    cp "$src" "$tmp"
    chmod "$mode" "$tmp"
    mv -f "$tmp" "$dst"
}

systemd_user_available() {
    command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1
}

if [[ "$enable_systemd" == "true" ]] && systemd_user_available; then
    if systemctl --user is-active --quiet aha2.service 2>/dev/null; then
        systemctl --user stop aha2.service || true
    fi
fi

mkdir -p "$bin_dir" "$config_dir" "$systemd_user_dir"
if [[ ! -d "$data_dir" ]]; then
    mkdir -p "$data_dir"
    chmod 0700 "$data_dir"
fi
mkdir -p "${data_dir}/plugins/channels/feishu"

bin_dir="$(cd "$bin_dir" && pwd -P)"
data_dir="$(cd "$data_dir" && pwd -P)"
config_dir="$(cd "$config_dir" && pwd -P)"
systemd_user_dir="$(cd "$systemd_user_dir" && pwd -P)"

bin_path="${bin_dir}/aha2"
feishu_dir="${data_dir}/plugins/channels/feishu"
env_file="${config_dir}/aha2.env"
service_file="${systemd_user_dir}/aha2.service"

atomic_install 0755 "$src_bin" "$bin_path"
atomic_install 0755 "$src_feishu_bin" "${feishu_dir}/aha2-channel-feishu"
atomic_install 0644 "$src_feishu_manifest" "${feishu_dir}/plugin.json"
atomic_install 0755 "$src_uninstall" "${data_dir}/uninstall.sh"

esc_bin="$(escape_sed "$bin_path")"
esc_data="$(escape_sed "$data_dir")"
esc_config="$(escape_sed "$config_dir")"
esc_listen="$(escape_sed "$listen_addr")"

if [[ ! -f "$env_file" ]]; then
    env_tmp="${env_file}.tmp.$$"
    sed \
        -e "s|@LISTEN_ADDR@|${esc_listen}|g" \
        -e "s|@DATA_DIR@|${esc_data}|g" \
        "$src_env_tpl" > "$env_tmp"
    chmod 0600 "$env_tmp"
    mv -f "$env_tmp" "$env_file"
fi

service_tmp="${service_file}.tmp.$$"
sed \
    -e "s|@BIN_PATH@|${esc_bin}|g" \
    -e "s|@DATA_DIR@|${esc_data}|g" \
    -e "s|@CONFIG_DIR@|${esc_config}|g" \
    -e "s|@LISTEN_ADDR@|${esc_listen}|g" \
    "$src_service_tpl" > "$service_tmp"
chmod 0644 "$service_tmp"
mv -f "$service_tmp" "$service_file"

systemd_status="skipped (--no-systemd)"
if [[ "$enable_systemd" == "true" ]]; then
    if systemd_user_available; then
        systemctl --user daemon-reload
        systemctl --user enable --now aha2.service
        systemd_status="enabled and started (systemctl --user status aha2.service)"
    else
        systemd_status="unit written, but systemd --user bus is unavailable in this environment"
        echo "Warning: systemd --user is not reachable; service was not started automatically." >&2
        echo "Run in a systemd user session: systemctl --user daemon-reload && systemctl --user enable --now aha2.service" >&2
        echo "Or run directly: AHA2_DATA_DIR=\"${data_dir}\" \"${bin_path}\" serve --listen \"${listen_addr}\"" >&2
    fi
fi

echo "AHA2 installed for user $(id -un):"
echo "  Binary:        ${bin_path}"
echo "  Data dir:      ${data_dir}"
echo "  Feishu plugin: ${feishu_dir}/aha2-channel-feishu"
echo "  Config file:   ${env_file}"
echo "  systemd unit:  ${service_file} (${systemd_status})"
echo "  Uninstaller:   ${data_dir}/uninstall.sh"
echo "  Setup token:   ${data_dir}/setup-token (created on first startup)"

case ":${PATH:-}:" in
    *":${bin_dir}:"*) ;;
    *)
        echo "Note: ${bin_dir} is not currently on PATH. Add it to your shell profile if you want to invoke 'aha2' directly."
        ;;
esac
