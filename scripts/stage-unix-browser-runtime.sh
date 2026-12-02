#!/usr/bin/env bash
# Stage the target architecture, including when the package is cross-built.
set -euo pipefail
repo=$(cd "$(dirname "$0")/.." && pwd -P)
platform=${1:?platform}
arch=${2:?architecture}
bundle=${3:?package directory}
case "$platform-$arch" in
  linux-amd64) target=linux-x64; pin=c54118104acc524633b5abe106bbf44a53126ec8b4e5fa105cb92b5d7de8a1a1 ;;
  linux-arm64) target=linux-arm64; pin=8bd3dc69eee8f3f226315a80d7d1d4faccf217a4c8fae500168ac2e38f3bdba3 ;;
  linux-armv7) target=linux-armv7l; pin=02cd221808721481ba3edd8b51624a391b45357543b8144e6ff7aac35e1500ac ;;
  darwin-amd64) target=darwin-x64; pin=c53383238206b9ae4db23c5d8a63645e2e753bec8ab51a49cc81939aa64e9422 ;;
  darwin-arm64) target=darwin-arm64; pin=e7131995759b61a0170b646010d2ad35a5d37b4cb0d471f3e8317eac6f742f3d ;;
  *) echo "Unsupported browser runtime target: $platform-$arch" >&2; exit 1 ;;
esac
runtime="$bundle/aha2-browser-runtime"
mkdir -p "$runtime/browser-host/node_modules"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/aha2-browser-stage.XXXXXX")
trap 'rm -rf -- "$tmp"' EXIT

fetch() {
  local url=$1 expected=$2 file="$tmp/${1##*/}" actual
  if [[ -n "${AHA2_NODE_RUNTIME_CACHE:-}" && -f "$AHA2_NODE_RUNTIME_CACHE/${url##*/}" ]]; then
    cp "$AHA2_NODE_RUNTIME_CACHE/${url##*/}" "$file"
  else
    curl -fsSL --retry 3 "$url" -o "$file"
  fi
  if command -v sha256sum >/dev/null; then
    actual=$(sha256sum "$file")
  else
    actual=$(shasum -a 256 "$file")
  fi
  [[ ${actual%% *} == "$expected" ]] || { echo "Checksum mismatch for ${url##*/}" >&2; exit 1; }
}
node_name="node-v22.23.5-$target"
fetch "https://nodejs.org/dist/v22.23.5/$node_name.tar.gz" "$pin"
tar -xzOf "$tmp/$node_name.tar.gz" "$node_name/bin/node" > "$runtime/node"
tar -xzOf "$tmp/$node_name.tar.gz" "$node_name/LICENSE" > "$runtime/node.LICENSE"
chmod 0755 "$runtime/node"
for pkg in playwright playwright-core; do
  pin=543fd5dd219044ebdc1623a3070b5d58e7aa13d8167e929f5c5b312f988c0c96
  if [[ $pkg == playwright-core ]]; then pin=b8cac82bf638c5457c834c89bf0a9a0f287e4dd510a164755fb58b88f06d1f6c; fi
  fetch "https://registry.npmjs.org/$pkg/-/$pkg-1.49.0.tgz" "$pin"
  dest="$runtime/browser-host/node_modules/$pkg"
  mkdir -p "$dest"
  tar -xzf "$tmp/$pkg-1.49.0.tgz" -C "$dest" --strip-components=1
done
while IFS= read -r file; do
  file="${file%$'\r'}"
  install -m 0644 "$repo/browser-host/$file" "$runtime/browser-host/$file"
done < "$repo/browser-host/runtime-files.txt"
install -m 0755 "$repo/packaging/browser-runtime.sh" "$bundle/browser-runtime.sh"
