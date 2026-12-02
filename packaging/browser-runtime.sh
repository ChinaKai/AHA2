#!/usr/bin/env bash
# Install a complete runtime before atomically publishing its symlink. Only
# delete directories created by this installer, never a profile or data root.
set -euo pipefail
mode=${1:?action}
bin_dir=${2:?bin directory}
link="$bin_dir/aha2-browser-runtime"
old=""
if [[ -L "$link" ]]; then
  old=$(readlink "$link")
  if [[ ! $old =~ ^\.aha2-browser-runtime\.[a-zA-Z0-9]+$ || ! -f "$bin_dir/$old/.aha2-owned" ]]; then
    echo "Unrecognized browser runtime at $link" >&2; exit 1
  fi
elif [[ -e "$link" ]]; then
  echo "Browser runtime path is already occupied: $link" >&2; exit 1
fi
case "$mode" in
 install)
  source_dir=${3:?runtime source}
  for required in node browser-host/host.mjs browser-host/node_modules/playwright/package.json browser-host/node_modules/playwright-core/package.json; do
    [[ -s "$source_dir/$required" ]] || { echo "Missing browser runtime file: $required" >&2; exit 1; }
  done
  next=$(mktemp -d "$bin_dir/.aha2-browser-runtime.XXXXXXXX")
  trap 'rm -rf -- "$next"' EXIT
  cp -R "$source_dir/." "$next/"
  touch "$next/.aha2-owned"
  ln -s "${next##*/}" "$next/.link"
  if [[ $(uname -s) == Darwin ]]; then mv -fh "$next/.link" "$link"; else mv -Tf "$next/.link" "$link"; fi
  trap - EXIT
  ;;
 uninstall) [[ ! -L "$link" ]] || rm -- "$link" ;;
 *) exit 2 ;;
esac
if [[ -n "$old" ]]; then rm -rf -- "$bin_dir/$old"; fi
