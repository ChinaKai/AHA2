#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"

bin_dir="${XDG_BIN_HOME:-${HOME}/.local/bin}"
data_dir="${AHA2_DATA_DIR:-${XDG_DATA_HOME:-${HOME}/.local/share}/aha2}"
config_dir="${XDG_CONFIG_HOME:-${HOME}/.config}/aha2"
systemd_user_dir="${XDG_CONFIG_HOME:-${HOME}/.config}/systemd/user"
listen_addr="${AHA2_LISTEN:-127.0.0.1:8766}"
enable_systemd=true

bin_dir_explicit=false
data_dir_explicit=false
listen_explicit=false
if [[ -n "${XDG_BIN_HOME:-}" ]]; then bin_dir_explicit=true; fi
if [[ -n "${AHA2_DATA_DIR:-}" ]]; then data_dir_explicit=true; fi
if [[ -n "${AHA2_LISTEN:-}" ]]; then listen_explicit=true; fi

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
            shift 2
            ;;
        --systemd-dir)
            systemd_user_dir="${2:?missing value for --systemd-dir}"
            shift 2
            ;;
        --listen)
            listen_addr="${2:?missing value for --listen}"
            listen_explicit=true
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
    elif [[ ${#val} -ge 2 && "${val:0:1}" == "'" && "${val: -1}" == "'" ]]; then
        val="${val:1:${#val}-2}"
    fi
    printf '%s' "$val"
}

format_env_value() {
    local val="$1"
    if [[ "$val" =~ ^[A-Za-z0-9_./:@+-]+$ ]]; then
        printf '%s' "$val"
    else
        local escaped="${val//\\/\\\\}"
        escaped="${escaped//\"/\\\"}"
        printf '"%s"' "$escaped"
    fi
}

update_env_key() {
    local file="$1"
    local key="$2"
    local formatted_val="$3"
    local tmp="${file}.tmp.$$"
    local updated=false line=""
    while IFS= read -r line || [[ -n "$line" ]]; do
        case "$line" in
            "${key}="*)
                printf '%s=%s\n' "$key" "$formatted_val"
                updated=true
                ;;
            *)
                printf '%s\n' "$line"
                ;;
        esac
    done < "$file" > "$tmp"
    if [[ "$updated" != "true" ]]; then
        printf '%s=%s\n' "$key" "$formatted_val" >> "$tmp"
    fi
    chmod 0600 "$tmp"
    mv -f "$tmp" "$file"
}

escape_sed() {
    printf '%s' "$1" | sed -e 's/[\\&|]/\\&/g'
}

escape_systemd_quoted() {
    local val="$1"
    val="${val//\\/\\\\}"
    val="${val//\"/\\\"}"
    val="${val//%/%%}"
    escape_sed "$val"
}

escape_systemd_unquoted() {
    local val="$1"
    val="${val//%/%%}"
    escape_sed "$val"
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

# Preserve existing installation settings when upgrading without explicit flags.
existing_env_file="${config_dir}/aha2.env"
if [[ -f "$existing_env_file" ]]; then
    if [[ "$data_dir_explicit" != "true" ]]; then
        if prev_data="$(read_env_value "$existing_env_file" "AHA2_DATA_DIR")" && [[ -n "$prev_data" ]]; then
            data_dir="$prev_data"
        fi
    fi
    if [[ "$listen_explicit" != "true" ]]; then
        if prev_listen="$(read_env_value "$existing_env_file" "AHA2_LISTEN")" && [[ -n "$prev_listen" ]]; then
            listen_addr="$prev_listen"
        fi
    fi
fi
if [[ "$bin_dir_explicit" != "true" && -f "${data_dir}/.install-paths" ]]; then
    if prev_bin="$(read_env_value "${data_dir}/.install-paths" "BIN_DIR")" && [[ -n "$prev_bin" ]]; then
        bin_dir="$prev_bin"
    fi
fi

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
paths_file="${data_dir}/.install-paths"

bash "$script_dir/browser-runtime.sh" install "$bin_dir" "$script_dir/aha2-browser-runtime"
atomic_install 0755 "$script_dir/browser-runtime.sh" "${data_dir}/browser-runtime.sh"
atomic_install 0755 "$src_bin" "$bin_path"
atomic_install 0755 "$src_feishu_bin" "${feishu_dir}/aha2-channel-feishu"
atomic_install 0644 "$src_feishu_manifest" "${feishu_dir}/plugin.json"
atomic_install 0755 "$src_uninstall" "${data_dir}/uninstall.sh"

paths_tmp="${paths_file}.tmp.$$"
{
    printf 'BIN_DIR=%s\n' "$(format_env_value "$bin_dir")"
    printf 'DATA_DIR=%s\n' "$(format_env_value "$data_dir")"
    printf 'CONFIG_DIR=%s\n' "$(format_env_value "$config_dir")"
    printf 'SYSTEMD_USER_DIR=%s\n' "$(format_env_value "$systemd_user_dir")"
} > "$paths_tmp"
chmod 0600 "$paths_tmp"
mv -f "$paths_tmp" "$paths_file"

fmt_listen="$(format_env_value "$listen_addr")"
fmt_data="$(format_env_value "$data_dir")"

if [[ ! -f "$env_file" ]]; then
    env_tmp="${env_file}.tmp.$$"
    esc_env_listen="$(escape_sed "$fmt_listen")"
    esc_env_data="$(escape_sed "$fmt_data")"
    sed \
        -e "s|@LISTEN_ADDR@|${esc_env_listen}|g" \
        -e "s|@DATA_DIR@|${esc_env_data}|g" \
        "$src_env_tpl" > "$env_tmp"
    chmod 0600 "$env_tmp"
    mv -f "$env_tmp" "$env_file"
else
    if [[ "$listen_explicit" == "true" ]]; then
        update_env_key "$env_file" "AHA2_LISTEN" "$fmt_listen"
    fi
    if [[ "$data_dir_explicit" == "true" ]]; then
        update_env_key "$env_file" "AHA2_DATA_DIR" "$fmt_data"
    fi
fi

esc_bin_q="$(escape_systemd_quoted "$bin_path")"
esc_data_q="$(escape_systemd_quoted "$data_dir")"
esc_listen_q="$(escape_systemd_quoted "$listen_addr")"
esc_data_u="$(escape_systemd_unquoted "$data_dir")"
esc_config_u="$(escape_systemd_unquoted "$config_dir")"

service_tmp="${service_file}.tmp.$$"
sed \
    -e "s|@BIN_PATH_QUOTED@|${esc_bin_q}|g" \
    -e "s|@DATA_DIR_QUOTED@|${esc_data_q}|g" \
    -e "s|@LISTEN_ADDR_QUOTED@|${esc_listen_q}|g" \
    -e "s|@DATA_DIR_UNQUOTED@|${esc_data_u}|g" \
    -e "s|@CONFIG_DIR_UNQUOTED@|${esc_config_u}|g" \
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
