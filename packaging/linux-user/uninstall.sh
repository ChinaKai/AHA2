#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"

bin_dir="${XDG_BIN_HOME:-${HOME}/.local/bin}"
data_dir="${AHA2_DATA_DIR:-${XDG_DATA_HOME:-${HOME}/.local/share}/aha2}"
config_dir="${XDG_CONFIG_HOME:-${HOME}/.config}/aha2"
systemd_user_dir="${XDG_CONFIG_HOME:-${HOME}/.config}/systemd/user"

bin_dir_explicit=false
data_dir_explicit=false
config_dir_explicit=false
systemd_dir_explicit=false

usage() {
    cat <<'EOF'
Usage: ./uninstall.sh [options]

Uninstall AHA2 for the current Linux user without removing persistent data.

Options:
  --bin-dir PATH       Binary install directory (default: recorded install path or ${XDG_BIN_HOME:-$HOME/.local/bin})
  --data-dir PATH      Persistent data directory (default: recorded install path or ${XDG_DATA_HOME:-$HOME/.local/share}/aha2)
  --config-dir PATH    User config directory (default: recorded install path or ${XDG_CONFIG_HOME:-$HOME/.config}/aha2)
  --systemd-dir PATH   systemd --user unit directory (default: recorded install path or ${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user)
  -h, --help           Show this help
EOF
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --bin-dir)
            bin_dir="${2:?missing value for --bin-dir}"
            bin_dir_explicit=true
            shift 2
            ;;
        --data-dir)
            data_dir="${2:?missing value for --data-dir}"
            data_dir_explicit=true
            shift 2
            ;;
        --config-dir)
            config_dir="${2:?missing value for --config-dir}"
            config_dir_explicit=true
            shift 2
            ;;
        --systemd-dir)
            systemd_user_dir="${2:?missing value for --systemd-dir}"
            systemd_dir_explicit=true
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

read_env_value() {
    local file="$1"
    local key="$2"
    [[ -f "$file" ]] || return 1
    local line="" val="" found=false
    while IFS= read -r line || [[ -n "$line" ]]; do
        line="${line%$'\r'}"
        case "$line" in
            "${key}="*)
                val="${line#"${key}="}"
                found=true
                ;;
        esac
    done < "$file"
    [[ "$found" == "true" ]] || return 1
    if [[ ${#val} -ge 2 && "${val:0:1}" == '"' && "${val: -1}" == '"' ]]; then
        val="${val:1:${#val}-2}"
        local out="" i=0 ch="" next=""
        while (( i < ${#val} )); do
            ch="${val:i:1}"
            if [[ "$ch" == '\' && $((i + 1)) -lt ${#val} ]]; then
                next="${val:i+1:1}"
                if [[ "$next" == '\' || "$next" == '"' ]]; then
                    out+="$next"
                    i=$((i + 2))
                    continue
                fi
            fi
            out+="$ch"
            i=$((i + 1))
        done
        val="$out"
    fi
    printf '%s' "$val"
}

paths_file=""
if [[ "$data_dir_explicit" == "true" && -f "${data_dir}/.install-paths" ]]; then
    paths_file="${data_dir}/.install-paths"
elif [[ -f "${script_dir}/.install-paths" ]]; then
    paths_file="${script_dir}/.install-paths"
elif [[ -f "${data_dir}/.install-paths" ]]; then
    paths_file="${data_dir}/.install-paths"
fi

if [[ -n "$paths_file" ]]; then
    if [[ "$bin_dir_explicit" != "true" ]] && v="$(read_env_value "$paths_file" "BIN_DIR")" && [[ -n "$v" ]]; then
        bin_dir="$v"
    fi
    if [[ "$data_dir_explicit" != "true" ]] && v="$(read_env_value "$paths_file" "DATA_DIR")" && [[ -n "$v" ]]; then
        data_dir="$v"
    fi
    if [[ "$config_dir_explicit" != "true" ]] && v="$(read_env_value "$paths_file" "CONFIG_DIR")" && [[ -n "$v" ]]; then
        config_dir="$v"
    fi
    if [[ "$systemd_dir_explicit" != "true" ]] && v="$(read_env_value "$paths_file" "SYSTEMD_USER_DIR")" && [[ -n "$v" ]]; then
        systemd_user_dir="$v"
    fi
fi

service_file="${systemd_user_dir}/aha2.service"
if command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; then
    systemctl --user disable --now aha2.service >/dev/null 2>&1 || true
fi

if [[ -f "${data_dir}/browser-runtime.sh" ]]; then
  bash "${data_dir}/browser-runtime.sh" uninstall "$bin_dir"
  rm -f -- "${data_dir}/browser-runtime.sh"
fi
rm -f -- "${service_file}" "${bin_dir}/aha2" \
    "${data_dir}/plugins/channels/feishu/aha2-channel-feishu" \
    "${data_dir}/plugins/channels/feishu/plugin.json" \
    "${data_dir}/.install-paths" \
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
