#!/usr/bin/env bash
set -euo pipefail

caller_pwd="$(pwd -P)"
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
# GO_BIN may be an absolute path or a bare command name (release CI passes
# GO_BIN=go); resolve bare names through PATH.
if [[ -n "${GO_BIN:-}" ]]; then
  if [[ "$GO_BIN" == */* ]]; then
    go_bin="$GO_BIN"
  else
    go_bin="$(command -v "$GO_BIN" 2>/dev/null || true)"
  fi
elif [[ -x "$repo/.tools/go/bin/go" ]]; then
  go_bin="$repo/.tools/go/bin/go"
else
  go_bin="$(command -v go || true)"
fi
[[ -n "$go_bin" && -x "$go_bin" ]] || { echo "Go toolchain was not found: GO_BIN=${GO_BIN:-}" >&2; exit 1; }

target="${1:-windows/amd64}"
case "$target" in
  linux/arm/v7)
    os="linux"
    arch="armv7"
    goarch="arm"
    goarm="7"
    ;;
  linux/armv7)
    os="linux"
    arch="armv7"
    goarch="arm"
    goarm="7"
    ;;
  */*)
    os="${target%/*}"
    arch="${target#*/}"
    goarch="$arch"
    goarm=""
    ;;
  *)
    echo "Target must use <os>/<arch> format (e.g. windows/amd64, linux/amd64, linux/arm64, linux/armv7, darwin/amd64, darwin/arm64): $target" >&2
    exit 2
    ;;
esac

if [[ -z "$os" || -z "$arch" || "$arch" == */* ]]; then
  echo "Unsupported plugin target: $target" >&2
  exit 2
fi

suffix=""
[[ "$os" == "windows" ]] && suffix=".exe"
exe_name="aha2-channel-feishu$suffix"

# AHA2_PLUGIN_OUTPUT_DIR lets a package build place the plugin inside its own
# output directory instead of the repository dist/ tree. Resolve relative paths
# against the caller's working directory without GNU-only realpath -m so macOS
# and Linux behave identically.
raw_output_dir="${AHA2_PLUGIN_OUTPUT_DIR:-$repo/dist/plugins/feishu/$os-$arch}"
case "$raw_output_dir" in
  /*|[A-Za-z]:/*|[A-Za-z]:\\*)
    resolved_output_dir="$raw_output_dir"
    ;;
  *)
    resolved_output_dir="$caller_pwd/$raw_output_dir"
    ;;
esac
mkdir -p "$resolved_output_dir"
output_dir="$(cd "$resolved_output_dir" && pwd -P)"
output="$output_dir/$exe_name"

stage_dir=""
cleanup() {
  if [[ -n "$stage_dir" ]]; then
    rm -rf -- "$stage_dir"
  fi
}
trap cleanup EXIT

link_or_copy() {
  local src="$1"
  local dst="$2"
  ln -s "$src" "$dst" 2>/dev/null || cp -R "$src" "$dst"
}

build_args=(-buildvcs=false -trimpath "-ldflags=-s -w")

# Upstream github.com/larksuite/oapi-sdk-go/v3 (verified through v3.14.0)
# assigns math.MaxInt64 to an int field in service/drive/v1/api_ext.go, which
# overflows on 32-bit architectures such as linux/armv7. Stage a temporary
# module replacement with only that line changed to math.MaxInt so GOMODCACHE
# stays untouched and 64-bit builds use the stock module directly.
case "$goarch" in
  arm|386|mips|mipsle)
    (cd "$repo/plugins/feishu" && "$go_bin" mod download github.com/larksuite/oapi-sdk-go/v3)
    sdk_dir="$(cd "$repo/plugins/feishu" && "$go_bin" list -m -f '{{.Dir}}' github.com/larksuite/oapi-sdk-go/v3)"
    api_ext="$sdk_dir/service/drive/v1/api_ext.go"
    if [[ -f "$api_ext" ]] && grep -Fq "math.MaxInt64" "$api_ext"; then
      stage_dir="$(mktemp -d "${TMPDIR:-/tmp}/aha2-feishu-32bit.XXXXXX")"
      sdk_stage="$stage_dir/oapi-sdk-go"
      mkdir -p "$sdk_stage/service/drive/v1"
      for entry in "$sdk_dir"/*; do
        base="$(basename "$entry")"
        [[ "$base" == "service" ]] && continue
        link_or_copy "$entry" "$sdk_stage/$base"
      done
      for entry in "$sdk_dir"/service/*; do
        base="$(basename "$entry")"
        [[ "$base" == "drive" ]] && continue
        link_or_copy "$entry" "$sdk_stage/service/$base"
      done
      for entry in "$sdk_dir"/service/drive/*; do
        base="$(basename "$entry")"
        [[ "$base" == "v1" ]] && continue
        link_or_copy "$entry" "$sdk_stage/service/drive/$base"
      done
      for entry in "$sdk_dir"/service/drive/v1/*; do
        base="$(basename "$entry")"
        [[ "$base" == "api_ext.go" ]] && continue
        link_or_copy "$entry" "$sdk_stage/service/drive/v1/$base"
      done
      sed 's/math\.MaxInt64/math.MaxInt/g' "$api_ext" > "$sdk_stage/service/drive/v1/api_ext.go"
      if grep -Fq "math.MaxInt64" "$sdk_stage/service/drive/v1/api_ext.go" || ! grep -Fq "math.MaxInt" "$sdk_stage/service/drive/v1/api_ext.go"; then
        echo "Failed to apply 32-bit compatibility patch to $api_ext" >&2
        exit 1
      fi
      cp "$repo/plugins/feishu/go.mod" "$stage_dir/go.mod"
      cp "$repo/plugins/feishu/go.sum" "$stage_dir/go.sum"
      printf '\nreplace github.com/larksuite/oapi-sdk-go/v3 => "%s"\n' "$sdk_stage" >> "$stage_dir/go.mod"
      build_args=(-modfile="$stage_dir/go.mod" "${build_args[@]}")
    fi
    ;;
esac

(
  cd "$repo/plugins/feishu"
  if [[ -n "$goarm" ]]; then
    CGO_ENABLED=0 GOOS="$os" GOARCH="$goarch" GOARM="$goarm" "$go_bin" build "${build_args[@]}" -o "$output" .
  else
    unset GOARM
    CGO_ENABLED=0 GOOS="$os" GOARCH="$goarch" "$go_bin" build "${build_args[@]}" -o "$output" .
  fi
)

if [[ "$os" != "windows" ]]; then
  chmod 0755 "$output"
fi

if command -v sha256sum >/dev/null 2>&1; then
  digest="$(sha256sum "$output" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
  digest="$(shasum -a 256 "$output" | awk '{print $1}')"
else
  echo "Neither sha256sum nor shasum was found." >&2
  exit 1
fi
if [[ ! "$digest" =~ ^[0-9a-f]{64}$ ]]; then
  echo "Unexpected SHA-256 digest for $output: $digest" >&2
  exit 1
fi

manifest_tmp="$output_dir/plugin.json.tmp.$$"
sed \
  -e "s/SET_BY_PACKAGING_EXECUTABLE/$exe_name/g" \
  -e "s/SET_BY_PACKAGING/$digest/g" \
  "$repo/plugins/feishu/plugin.json" > "$manifest_tmp"
if grep -Fq "SET_BY_PACKAGING" "$manifest_tmp"; then
  rm -f "$manifest_tmp"
  echo "Generated plugin manifest still contains packaging placeholders." >&2
  exit 1
fi
mv "$manifest_tmp" "$output_dir/plugin.json"
chmod 0644 "$output_dir/plugin.json"

echo "Built $output"
