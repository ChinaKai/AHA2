#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"

bin_dir="${XDG_BIN_HOME:-${HOME}/.local/bin}"
data_dir="${AHA2_DATA_DIR:-${HOME}/Library/Application Support/AHA2}"
launch_agents_dir="${HOME}/Library/LaunchAgents"
label="com.aha2.controlplane"

bin_dir_explicit=false
data_dir_explicit=false
launch_agents_dir_explicit=false

usage() {
  cat <<'EOF'
Usage: ./uninstall.sh [options]

Uninstall AHA2 for the current macOS user without removing persistent data.

Options:
  --bin-dir PATH            Binary install directory (default: recorded install path or ~/.local/bin)
  --data-dir PATH           Persistent data directory (default: recorded install path or ~/Library/Application Support/AHA2)
  --launch-agents-dir PATH  LaunchAgents directory (default: recorded install path or ~/Library/LaunchAgents)
  -h, --help                Show this help
EOF
}

while (($#)); do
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
    --launch-agents-dir)
      launch_agents_dir="${2:?missing value for --launch-agents-dir}"
      launch_agents_dir_explicit=true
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
  case "$val" in
    \"*\")
      val="${val#\"}"
      val="${val%\"}"
      local out="" i=0 ch="" next=""
      while (( i < ${#val} )); do
        ch="${val:i:1}"
        if [[ "$ch" == '\' && $((i + 1)) -lt ${#val} ]]; then
          next="${val:i+1:1}"
          if [[ "$next" == '\' || "$next" == '"' ]]; then
            out="${out}${next}"
            i=$((i + 2))
            continue
          fi
        fi
        out="${out}${ch}"
        i=$((i + 1))
      done
      val="$out"
      ;;
  esac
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
  if [[ "$launch_agents_dir_explicit" != "true" ]] && v="$(read_env_value "$paths_file" "LAUNCH_AGENTS_DIR")" && [[ -n "$v" ]]; then
    launch_agents_dir="$v"
  fi
fi

plist_path="${launch_agents_dir}/${label}.plist"
uid="$(id -u)"
domain="gui/${uid}"

if command -v launchctl >/dev/null 2>&1; then
  launchctl bootout "${domain}/${label}" >/dev/null 2>&1 || \
    launchctl bootout "${domain}" "${plist_path}" >/dev/null 2>&1 || true
fi

if [[ -f "${data_dir}/browser-runtime.sh" ]]; then
  bash "${data_dir}/browser-runtime.sh" uninstall "$bin_dir"
  rm -f -- "${data_dir}/browser-runtime.sh"
fi
rm -f -- "${bin_dir}/aha2" "${plist_path}" \
  "${data_dir}/plugins/channels/feishu/aha2-channel-feishu" \
  "${data_dir}/plugins/channels/feishu/plugin.json" \
  "${data_dir}/.install-paths" \
  "${data_dir}/uninstall.sh"

rmdir "${data_dir}/plugins/channels/feishu" 2>/dev/null || true
rmdir "${data_dir}/plugins/channels" 2>/dev/null || true
rmdir "${data_dir}/plugins" 2>/dev/null || true

echo "AHA2 was uninstalled."
echo "Persistent data was retained at: ${data_dir}"
