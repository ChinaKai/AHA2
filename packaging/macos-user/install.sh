#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"

bin_dir="${XDG_BIN_HOME:-${HOME}/.local/bin}"
data_dir="${AHA2_DATA_DIR:-${HOME}/Library/Application Support/AHA2}"
launch_agents_dir="${HOME}/Library/LaunchAgents"
listen_addr="${AHA2_LISTEN:-127.0.0.1:8766}"
label="com.aha2.controlplane"
enable_launchctl=true

bin_dir_explicit=false
data_dir_explicit=false
listen_explicit=false
if [[ -n "${XDG_BIN_HOME:-}" ]]; then bin_dir_explicit=true; fi
if [[ -n "${AHA2_DATA_DIR:-}" ]]; then data_dir_explicit=true; fi
if [[ -n "${AHA2_LISTEN:-}" ]]; then listen_explicit=true; fi

usage() {
  cat <<'EOF'
Usage: ./install.sh [options]

Install or upgrade AHA2 for the current macOS user (no administrator rights required).

Options:
  --bin-dir PATH            Binary install directory (default: ~/.local/bin)
  --data-dir PATH           Persistent data directory (default: ~/Library/Application Support/AHA2)
  --launch-agents-dir PATH  LaunchAgents directory (default: ~/Library/LaunchAgents)
  --listen ADDR             Listen address for LaunchAgent (default: 127.0.0.1:8766)
  --no-launchctl            Install files and LaunchAgent plist without invoking launchctl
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
      shift 2
      ;;
    --listen)
      listen_addr="${2:?missing value for --listen}"
      listen_explicit=true
      shift 2
      ;;
    --no-launchctl)
      enable_launchctl=false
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
src_plist_tpl="${script_dir}/launchd/com.aha2.controlplane.plist.in"
src_uninstall="${script_dir}/uninstall.sh"

for required in "$src_bin" "$src_feishu_bin" "$src_feishu_manifest" "$src_plist_tpl" "$src_uninstall"; do
  if [[ ! -f "$required" ]]; then
    echo "Missing package file: ${required}" >&2
    exit 1
  fi
done

if grep -Fq "SET_BY_PACKAGING" "$src_feishu_manifest"; then
  echo "Feishu plugin manifest still contains packaging placeholders: ${src_feishu_manifest}" >&2
  exit 1
fi

if command -v shasum >/dev/null 2>&1; then
  actual_sha="$(shasum -a 256 "$src_feishu_bin" | awk '{print $1}')"
elif command -v sha256sum >/dev/null 2>&1; then
  actual_sha="$(sha256sum "$src_feishu_bin" | awk '{print $1}')"
else
  echo "Neither shasum nor sha256sum was found." >&2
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

read_existing_plist_field() {
  local plist="$1"
  local field="$2"
  [[ -f "$plist" ]] || return 1
  if command -v python3 >/dev/null 2>&1; then
    python3 - "$plist" "$field" <<'PY'
import os
import plistlib
import sys

plist_path, field = sys.argv[1], sys.argv[2]
try:
    with open(plist_path, "rb") as fh:
        data = plistlib.load(fh)
except Exception:
    sys.exit(1)

args = data.get("ProgramArguments") or []
val = ""
if field == "bin_dir" and args:
    val = os.path.dirname(str(args[0]))
elif field == "listen":
    for idx, arg in enumerate(args):
        if arg == "--listen" and idx + 1 < len(args):
            val = str(args[idx + 1])
            break
elif field == "data_dir":
    for idx, arg in enumerate(args):
        if arg == "--data-dir" and idx + 1 < len(args):
            val = str(args[idx + 1])
            break
    if not val:
        val = str(data.get("WorkingDirectory") or "")
if not val:
    sys.exit(1)
sys.stdout.write(val)
PY
    return $?
  fi
  if [[ -x /usr/libexec/PlistBuddy ]]; then
    local val=""
    case "$field" in
      bin_dir)
        val="$(/usr/libexec/PlistBuddy -c "Print :ProgramArguments:0" "$plist" 2>/dev/null || true)"
        [[ -n "$val" ]] && val="$(dirname "$val")"
        ;;
      listen)
        local i=0 arg=""
        while arg="$(/usr/libexec/PlistBuddy -c "Print :ProgramArguments:${i}" "$plist" 2>/dev/null)"; do
          if [[ "$arg" == "--listen" ]]; then
            val="$(/usr/libexec/PlistBuddy -c "Print :ProgramArguments:$((i + 1))" "$plist" 2>/dev/null || true)"
            break
          fi
          i=$((i + 1))
        done
        ;;
      data_dir)
        local i=0 arg=""
        while arg="$(/usr/libexec/PlistBuddy -c "Print :ProgramArguments:${i}" "$plist" 2>/dev/null)"; do
          if [[ "$arg" == "--data-dir" ]]; then
            val="$(/usr/libexec/PlistBuddy -c "Print :ProgramArguments:$((i + 1))" "$plist" 2>/dev/null || true)"
            break
          fi
          i=$((i + 1))
        done
        if [[ -z "$val" ]]; then
          val="$(/usr/libexec/PlistBuddy -c "Print :WorkingDirectory" "$plist" 2>/dev/null || true)"
        fi
        ;;
    esac
    [[ -n "$val" ]] || return 1
    printf '%s' "$val"
    return 0
  fi
  return 1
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

escape_xml_and_sed() {
  printf '%s' "$1" | sed \
    -e 's/&/\&amp;/g' \
    -e 's/</\&lt;/g' \
    -e 's/>/\&gt;/g' \
    -e 's/[\\&|]/\\&/g'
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

# Preserve existing installation paths and listen address on argument-less upgrade.
existing_plist="${launch_agents_dir}/${label}.plist"
if [[ -f "$existing_plist" ]]; then
  if [[ "$bin_dir_explicit" != "true" ]]; then
    if prev_bin="$(read_existing_plist_field "$existing_plist" bin_dir)" && [[ -n "$prev_bin" ]]; then
      bin_dir="$prev_bin"
    fi
  fi
  if [[ "$data_dir_explicit" != "true" ]]; then
    if prev_data="$(read_existing_plist_field "$existing_plist" data_dir)" && [[ -n "$prev_data" ]]; then
      data_dir="$prev_data"
    fi
  fi
  if [[ "$listen_explicit" != "true" ]]; then
    if prev_listen="$(read_existing_plist_field "$existing_plist" listen)" && [[ -n "$prev_listen" ]]; then
      listen_addr="$prev_listen"
    fi
  fi
fi

mkdir -p "$bin_dir" "$launch_agents_dir"
if [[ ! -d "$data_dir" ]]; then
  mkdir -p "$data_dir"
  chmod 0700 "$data_dir"
fi
mkdir -p "${data_dir}/plugins/channels/feishu"

bin_dir="$(cd "$bin_dir" && pwd -P)"
data_dir="$(cd "$data_dir" && pwd -P)"
launch_agents_dir="$(cd "$launch_agents_dir" && pwd -P)"

bin_path="${bin_dir}/aha2"
feishu_dir="${data_dir}/plugins/channels/feishu"
plist_path="${launch_agents_dir}/${label}.plist"
paths_file="${data_dir}/.install-paths"

uid="$(id -u)"
domain="gui/${uid}"

if [[ "$enable_launchctl" == "true" ]] && command -v launchctl >/dev/null 2>&1; then
  launchctl bootout "${domain}/${label}" >/dev/null 2>&1 || \
    launchctl bootout "${domain}" "${plist_path}" >/dev/null 2>&1 || true
fi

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
  printf 'LAUNCH_AGENTS_DIR=%s\n' "$(format_env_value "$launch_agents_dir")"
} > "$paths_tmp"
chmod 0600 "$paths_tmp"
mv -f "$paths_tmp" "$paths_file"

esc_bin="$(escape_xml_and_sed "$bin_path")"
esc_data="$(escape_xml_and_sed "$data_dir")"
esc_listen="$(escape_xml_and_sed "$listen_addr")"

plist_tmp="${plist_path}.tmp.$$"
sed \
  -e "s|@BIN_PATH@|${esc_bin}|g" \
  -e "s|@DATA_DIR@|${esc_data}|g" \
  -e "s|@LISTEN_ADDR@|${esc_listen}|g" \
  "$src_plist_tpl" > "$plist_tmp"
chmod 0644 "$plist_tmp"
mv -f "$plist_tmp" "$plist_path"

if command -v plutil >/dev/null 2>&1; then
  plutil -lint "$plist_path" >/dev/null
fi

launchd_status="skipped (--no-launchctl)"
if [[ "$enable_launchctl" == "true" ]]; then
  if command -v launchctl >/dev/null 2>&1; then
    if launchctl bootstrap "${domain}" "${plist_path}"; then
      launchctl kickstart -k "${domain}/${label}" >/dev/null 2>&1 || true
      launchd_status="loaded in ${domain}"
    else
      launchd_status="plist written, but launchctl bootstrap ${domain} failed"
      echo "Warning: launchctl bootstrap ${domain} failed (for example in a non-GUI SSH session)." >&2
      echo "Run inside a logged-in macOS GUI session: launchctl bootstrap ${domain} \"${plist_path}\"" >&2
      echo "Or run directly: \"${bin_path}\" serve --listen \"${listen_addr}\" --data-dir \"${data_dir}\"" >&2
    fi
  else
    launchd_status="plist written, launchctl not found"
    echo "Warning: launchctl was not found; LaunchAgent was not loaded automatically." >&2
  fi
fi

echo "AHA2 installed for user $(id -un):"
echo "  Binary:        ${bin_path}"
echo "  Data dir:      ${data_dir}"
echo "  Feishu plugin: ${feishu_dir}/aha2-channel-feishu"
echo "  LaunchAgent:   ${plist_path} (${launchd_status})"
echo "  Uninstaller:   ${data_dir}/uninstall.sh"
echo "  Setup token:   ${data_dir}/setup-token (created on first startup)"

case ":${PATH:-}:" in
  *":${bin_dir}:"*) ;;
  *)
    echo "Note: ${bin_dir} is not currently on PATH. Add it to your shell profile if you want to invoke 'aha2' directly."
    ;;
esac
