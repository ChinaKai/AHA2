#!/usr/bin/env bash
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
build="$repo/scripts/build-macos-user-package.sh"
feishu_build="$repo/scripts/build-feishu-plugin.sh"
web_version_script="$repo/scripts/web-version.sh"
package_dir="$repo/packaging/macos-user"

bash -n "$build" "$feishu_build" "$package_dir/install.sh" "$package_dir/uninstall.sh"
if grep -Eq '\$\{[^}]+,,\}' "$web_version_script" "$build" "$feishu_build" "$package_dir/install.sh" "$package_dir/uninstall.sh"; then
  echo "macOS packaging scripts must remain compatible with macOS Bash 3.2." >&2
  exit 1
fi

if grep -R -Eq '(^|[^[:alnum:]_])sudo([^[:alnum:]_]|$)|/usr/local|/Library/LaunchDaemons|"/Library/Application Support/AHA2"' "$package_dir"; then
  echo "macOS user packaging must not reference sudo, /usr/local, or system /Library paths." >&2
  exit 1
fi

work_dir="$(mktemp -d "${TMPDIR:-/tmp}/aha2-macos-user-test.XXXXXX")"
trap 'rm -rf -- "$work_dir"' EXIT
printf '#!/bin/sh\nexit 0\n' > "$work_dir/aha2"
chmod 0755 "$work_dir/aha2"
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
amd64_out="$(bash "$build" --version v1.2.3 --input-exe "$missing-amd64" \
  --feishu-plugin "$work_dir/aha2-channel-feishu" --feishu-manifest "$work_dir/plugin.json" \
  --arch amd64 --output-dir "$missing-output" --validate-only)"
grep -Fq 'AHA2-macos-amd64.tar.gz' <<<"$amd64_out"

arm64_out="$(bash "$build" --version v1.2.3 --input-exe "$missing-arm64" \
  --feishu-plugin "$work_dir/aha2-channel-feishu" --feishu-manifest "$work_dir/plugin.json" \
  --arch arm64 --output-dir "$missing-output" --validate-only)"
grep -Fq 'AHA2-macos-arm64.tar.gz' <<<"$arm64_out"

sed 's/"aha2-channel-feishu"/"aha2-channel-feishu.exe"/' "$work_dir/plugin.json" > "$work_dir/bad-exe-plugin.json"
if bash "$build" --version v1.2.3 --input-exe "$missing-amd64" \
  --feishu-plugin "$work_dir/aha2-channel-feishu" --feishu-manifest "$work_dir/bad-exe-plugin.json" \
  --arch amd64 --output-dir "$missing-output" --validate-only >/dev/null 2>&1; then
  echo "build-macos-user-package.sh must reject .exe in macOS plugin manifest." >&2
  exit 1
fi

sed "s/${feishu_sha}/0000000000000000000000000000000000000000000000000000000000000000/" "$work_dir/plugin.json" > "$work_dir/bad-sha-plugin.json"
if bash "$build" --version v1.2.3 --input-exe "$missing-amd64" \
  --feishu-plugin "$work_dir/aha2-channel-feishu" --feishu-manifest "$work_dir/bad-sha-plugin.json" \
  --arch amd64 --output-dir "$missing-output" --validate-only >/dev/null 2>&1; then
  echo "build-macos-user-package.sh must reject mismatched Feishu plugin SHA-256." >&2
  exit 1
fi

python3 - "$package_dir/com.aha2.controlplane.plist.in" <<'PY'
import plistlib
import sys

with open(sys.argv[1], "rb") as fh:
    plist = plistlib.load(fh)

assert plist["Label"] == "com.aha2.controlplane"
assert plist["ProgramArguments"] == [
    "@BIN_PATH@", "serve", "--listen", "@LISTEN_ADDR@",
    "--data-dir", "@DATA_DIR@",
]
assert plist["WorkingDirectory"] == "@DATA_DIR@"
assert plist["RunAtLoad"] is True
assert plist["KeepAlive"] is True
assert plist["StandardOutPath"] == "@DATA_DIR@/aha2.log"
assert plist["StandardErrorPath"] == "@DATA_DIR@/aha2-error.log"
PY

# Exercise install.sh (--no-launchctl), upgrade preservation, and uninstall.sh in a temporary HOME.
bundle_dir="$work_dir/bundle"
mkdir -p "$bundle_dir/bin" "$bundle_dir/plugins/channels/feishu" "$bundle_dir/launchd"
cp "$work_dir/aha2" "$bundle_dir/bin/aha2"
cp "$work_dir/aha2-channel-feishu" "$bundle_dir/plugins/channels/feishu/aha2-channel-feishu"
cp "$work_dir/plugin.json" "$bundle_dir/plugins/channels/feishu/plugin.json"
cp "$package_dir/install.sh" "$bundle_dir/install.sh"
cp "$package_dir/uninstall.sh" "$bundle_dir/uninstall.sh"
cp "$package_dir/com.aha2.controlplane.plist.in" "$bundle_dir/launchd/com.aha2.controlplane.plist.in"

fake_home="$work_dir/home"
mkdir -p "$fake_home"
env -u XDG_BIN_HOME -u AHA2_DATA_DIR -u AHA2_LISTEN \
  HOME="$fake_home" bash "$bundle_dir/install.sh" --no-launchctl >/dev/null

test -x "$fake_home/.local/bin/aha2"
test -x "$fake_home/Library/Application Support/AHA2/plugins/channels/feishu/aha2-channel-feishu"
test -f "$fake_home/Library/Application Support/AHA2/plugins/channels/feishu/plugin.json"
test -f "$fake_home/Library/LaunchAgents/com.aha2.controlplane.plist"

python3 - "$fake_home/Library/LaunchAgents/com.aha2.controlplane.plist" "$fake_home" <<'PY'
import plistlib
import sys

plist_path, fake_home = sys.argv[1], sys.argv[2]
with open(plist_path, "rb") as fh:
    plist = plistlib.load(fh)

want_bin = f"{fake_home}/.local/bin/aha2"
want_data = f"{fake_home}/Library/Application Support/AHA2"
assert plist["Label"] == "com.aha2.controlplane"
assert plist["ProgramArguments"] == [want_bin, "serve", "--listen", "127.0.0.1:8766", "--data-dir", want_data]
assert plist["WorkingDirectory"] == want_data
assert plist["StandardOutPath"] == f"{want_data}/aha2.log"
assert plist["StandardErrorPath"] == f"{want_data}/aha2-error.log"
PY

printf 'keep-db\n' > "$fake_home/Library/Application Support/AHA2/aha2.db"
env -u XDG_BIN_HOME -u AHA2_DATA_DIR -u AHA2_LISTEN \
  HOME="$fake_home" bash "$bundle_dir/install.sh" --no-launchctl >/dev/null
grep -Fq 'keep-db' "$fake_home/Library/Application Support/AHA2/aha2.db"

env -u XDG_BIN_HOME -u AHA2_DATA_DIR \
  HOME="$fake_home" bash "$fake_home/Library/Application Support/AHA2/uninstall.sh" >/dev/null
test ! -e "$fake_home/.local/bin/aha2"
test ! -e "$fake_home/Library/LaunchAgents/com.aha2.controlplane.plist"
test ! -e "$fake_home/Library/Application Support/AHA2/plugins/channels/feishu/aha2-channel-feishu"
grep -Fq 'keep-db' "$fake_home/Library/Application Support/AHA2/aha2.db"

if grep -Eq 'rm[[:space:]]+-rf?.*data_dir' "$package_dir/uninstall.sh"; then
  echo "macOS user uninstaller must not delete persistent user data." >&2
  exit 1
fi

echo "macOS user package contracts valid."
