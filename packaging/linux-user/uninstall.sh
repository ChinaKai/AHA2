#!/usr/bin/env bash
set -euo pipefail

bin_dir="${XDG_BIN_HOME:-${HOME}/.local/bin}"
data_dir="${AHA2_DATA_DIR:-${XDG_DATA_HOME:-${HOME}/.local/share}/aha2}"
config_dir="${XDG_CONFIG_HOME:-${HOME}/.config}/aha2"
systemd_user_dir="${XDG_CONFIG_HOME:-${HOME}/.config}/systemd/user"

usage() {
    cat <<'EOF'
Usage: ./uninstall.sh [options]

Uninstall AHA2 for the current Linux user without removing persistent data.

Options:
  --bin-dir PATH       Binary install directory (default: ${XDG_BIN_HOME:-$HOME/.local/bin})
  --data-dir PATH      Persistent data directory (default: ${XDG_DATA_HOME:-$HOME/.local/share}/aha2)
  --config-dir PATH    User config directory (default: ${XDG_CONFIG_HOME:-$HOME/.config}/aha2)
  --systemd-dir PATH   systemd --user unit directory (default: ${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user)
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

service_file="${systemd_user_dir}/aha2.service"
if command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; then
    systemctl --user disable --now aha2.service >/dev/null 2>&1 || true
fi

rm -f -- "${service_file}" "${bin_dir}/aha2" \
    "${data_dir}/plugins/channels/feishu/aha2-channel-feishu" \
    "${data_dir}/plugins/channels/feishu/plugin.json" \
    "${data_dir}/uninstall.sh"

rmdir "${data_dir}/plugins/channels/feishu" 2>/dev/null || true
rmdir "${data_dir}/plugins/channels" 2>/dev/null || true
rmdir "${data_dir}/plugins" 2>/dev/null || true

if command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; then
    systemctl --user daemon-reload >/dev/null 2>&1 || true
fi

echo "AHA2 was uninstalled."
echo "Persistent data was retained at: ${data_dir}"
echo "User configuration was retained at: ${config_dir}/aha2.env"
