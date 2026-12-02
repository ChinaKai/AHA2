#!/usr/bin/env bash
set -euo pipefail

bin_dir="${XDG_BIN_HOME:-${HOME}/.local/bin}"
data_dir="${AHA2_DATA_DIR:-${HOME}/Library/Application Support/AHA2}"
launch_agents_dir="${HOME}/Library/LaunchAgents"
label="com.aha2.controlplane"

usage() {
  cat <<'EOF'
Usage: ./uninstall.sh [options]

Uninstall AHA2 for the current macOS user without removing persistent data.

Options:
  --bin-dir PATH            Binary install directory (default: ~/.local/bin)
  --data-dir PATH           Persistent data directory (default: ~/Library/Application Support/AHA2)
  --launch-agents-dir PATH  LaunchAgents directory (default: ~/Library/LaunchAgents)
  -h, --help                Show this help
EOF
}

while (($#)); do
  case "$1" in
    --bin-dir)
      bin_dir="${2:?missing value for --bin-dir}"
      shift 2
      ;;
    --data-dir)
      data_dir="${2:?missing value for --data-dir}"
      shift 2
      ;;
    --launch-agents-dir)
      launch_agents_dir="${2:?missing value for --launch-agents-dir}"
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

plist_path="${launch_agents_dir}/${label}.plist"
uid="$(id -u)"
domain="gui/${uid}"

if command -v launchctl >/dev/null 2>&1; then
  launchctl bootout "${domain}/${label}" >/dev/null 2>&1 || \
    launchctl bootout "${domain}" "${plist_path}" >/dev/null 2>&1 || true
fi

rm -f -- "${bin_dir}/aha2" "${plist_path}" \
  "${data_dir}/plugins/channels/feishu/aha2-channel-feishu" \
  "${data_dir}/plugins/channels/feishu/plugin.json" \
  "${data_dir}/uninstall.sh"

rmdir "${data_dir}/plugins/channels/feishu" 2>/dev/null || true
rmdir "${data_dir}/plugins/channels" 2>/dev/null || true
rmdir "${data_dir}/plugins" 2>/dev/null || true

echo "AHA2 was uninstalled."
echo "Persistent data was retained at: ${data_dir}"
