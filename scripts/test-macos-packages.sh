#!/usr/bin/env bash
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
build="$repo/scripts/build-macos-packages.sh"
feishu_build="$repo/scripts/build-feishu-plugin.sh"
web_version_script="$repo/scripts/web-version.sh"

bash -n "$build" "$feishu_build" "$repo/packaging/macos/scripts/preinstall" \
  "$repo/packaging/macos/scripts/postinstall" "$repo/packaging/macos/uninstall-aha2.sh"
if grep -Eq '\$\{[^}]+,,\}' "$web_version_script" "$build" "$feishu_build"; then
  echo "macOS packaging scripts must remain compatible with macOS Bash 3.2." >&2
  exit 1
fi

work_dir="$(mktemp -d "${TMPDIR:-/tmp}/aha2-macos-test.XXXXXX")"
trap 'rm -rf -- "$work_dir"' EXIT
printf '#!/bin/sh\nexit 0\n' > "$work_dir/aha2-channel-feishu"
chmod 0755 "$work_dir/aha2-channel-feishu"
if command -v shasum >/dev/null 2>&1; then
  feishu_sha="$(shasum -a 256 "$work_dir/aha2-channel-feishu" | awk '{print $1}')"
else
  feishu_sha="$(sha256sum "$work_dir/aha2-channel-feishu" | awk '{print $1}')"
fi
sed \
  -e 's/SET_BY_PACKAGING_EXECUTABLE/aha2-channel-feishu/g' \
  -e "s/SET_BY_PACKAGING/${feishu_sha}/g" \
  "$repo/plugins/feishu/plugin.json" > "$work_dir/plugin.json"

missing="${TMPDIR:-/tmp}/aha2-validation-$RANDOM-$RANDOM"
bash "$build" --version v1.2.3 --input-exe "$missing-amd64" \
  --feishu-plugin "$work_dir/aha2-channel-feishu" --feishu-manifest "$work_dir/plugin.json" \
  --arch amd64 --output-dir "$missing-output" --validate-only
bash "$build" --version v1.2.3 --input-exe "$missing-arm64" \
  --feishu-plugin "$work_dir/aha2-channel-feishu" --feishu-manifest "$work_dir/plugin.json" \
  --arch arm64 --output-dir "$missing-output" --validate-only

sed 's/"aha2-channel-feishu"/"aha2-channel-feishu.exe"/' "$work_dir/plugin.json" > "$work_dir/bad-exe-plugin.json"
if bash "$build" --version v1.2.3 --input-exe "$missing-amd64" \
  --feishu-plugin "$work_dir/aha2-channel-feishu" --feishu-manifest "$work_dir/bad-exe-plugin.json" \
  --arch amd64 --output-dir "$missing-output" --validate-only >/dev/null 2>&1; then
  echo "build-macos-packages.sh must reject .exe in macOS plugin manifest." >&2
  exit 1
fi

python3 - "$repo/packaging/macos/com.aha2.controlplane.plist" <<'PY'
import plistlib
import sys

with open(sys.argv[1], "rb") as source:
    plist = plistlib.load(source)
assert plist["Label"] == "com.aha2.controlplane"
assert plist["ProgramArguments"] == [
    "/usr/local/bin/aha2", "serve", "--listen", "127.0.0.1:8766",
    "--data-dir", "/Library/Application Support/AHA2",
]
assert plist["RunAtLoad"] is True
assert plist["KeepAlive"] is True
assert plist["StandardOutPath"].endswith("/aha2.log")
assert plist["StandardErrorPath"].endswith("/aha2-error.log")
PY

grep -Fq 'AHA2-macos-${arch}.pkg' "$build"
grep -Fq 'plugins/channels/feishu' "$build"
grep -Fq 'plugins/channels/feishu' "$repo/packaging/macos/scripts/postinstall"
grep -Fq -- '--sign "$signing_identity"' "$build"
grep -Fq 'launchctl bootout' "$repo/packaging/macos/uninstall-aha2.sh"
grep -Fq 'Persistent data was retained' "$repo/packaging/macos/uninstall-aha2.sh"
if grep -Eq 'rm .*Library/Application Support/AHA2' "$repo/packaging/macos/uninstall-aha2.sh"; then
  echo "Uninstaller must retain persistent data." >&2
  exit 1
fi

echo "macOS package contracts are valid."
