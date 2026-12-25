#!/usr/bin/env bash
# Called only in the package builder's temporary source copy. The DLL is a
# build input embedded in the server, never a separately installed file.
set -euo pipefail
cd internal/desktop
out=native_readonly.dll
[[ ! -e "$out" && ! -L "$out" ]] || { echo "Unexpected desktop build input" >&2; exit 1; }
source_file="$(mktemp ./desktop.XXXXXX)"
tools_dir=""
cleanup() {
  rm -f -- "$source_file"
  if [[ -n "$tools_dir" ]]; then rm -rf -- "$tools_dir"; fi
}
trap cleanup EXIT

# Copy before checking so concurrent cache replacement cannot change the
# archive between verification and extraction. Never execute a cached binary.
copy_verified() {
  local name="$1" digest="$2"
  [[ -f "$cache/$name" ]] || { echo "Missing desktop helper archive: $name" >&2; exit 1; }
  cp -- "$cache/$name" "$tools_dir/$name"
  (cd "$tools_dir" && printf '%s  %s\n' "$digest" "$name" | sha512sum -c -)
}

use_linux_cache() {
  local sdk=dotnet-sdk-8.0.408-linux-x64.tar.gz
  local refs=microsoft.netframework.referenceassemblies.net48.1.0.3.nupkg
  tools_dir="$(mktemp -d "${TMPDIR:-/tmp}/aha2-desktop.XXXXXX")"
  # SHA-512 from Microsoft 8.0 releases.json and the NuGet catalog packageHash.
  copy_verified "$sdk" a9a1e54d10a37f91e1bd9b2e9e8ce6ed31917559898e4d6d36296bd5324f67cc7a13a9106703003cbebc5a7ee50188747ba816f5d828c0cb3a4a9f9920ebac4a
  copy_verified "$refs" 5d62a0c9e35a74d71341a215bd007c06b74236b11aafa7e8fdd7b539d41167d1c5cb48dc05268cf08579abae196a6a6c4a70bc0254ec002686654ba8170e3544
  tar -xzf "$tools_dir/$sdk" -C "$tools_dir" ./dotnet ./host ./shared/Microsoft.NETCore.App ./sdk/8.0.408/Roslyn/bincore
  unzip -q "$tools_dir/$refs" 'build/.NETFramework/v4.8/*.dll' -d "$tools_dir"
  dotnet_bin="$tools_dir/dotnet"
  AHA2_ROSLYN_CSC="$tools_dir/sdk/8.0.408/Roslyn/bincore/csc.dll"
  AHA2_NET48_REFS="$tools_dir/build/.NETFramework/v4.8"
}

for part in native.cs foreground_native.cs native_targets.cs native_preview.cs native_worker.cs; do
  cat "$part"
  printf '\n'
done >"$source_file"

case "$OSTYPE" in
  msys*|cygwin*)
    # Release runs in Git Bash. Use the same .NET Framework compiler and
    # references as the on-demand Windows PowerShell bootstrap.
    AHA_SOURCE_FILE="${source_file##*/}" powershell.exe -NoProfile -NonInteractive -Command "$(cat <<'POWERSHELL'
      $ErrorActionPreference = 'Stop'
      $source = [IO.File]::ReadAllText((Join-Path $PWD $env:AHA_SOURCE_FILE))
      Add-Type -TypeDefinition $source -ReferencedAssemblies Accessibility,UIAutomationClient,UIAutomationTypes,WindowsBase,System.Drawing,System.Web.Extensions -OutputAssembly (Join-Path $PWD 'native_readonly.dll') -OutputType Library
POWERSHELL
)"
    ;;
  *)
    # An explicit configuration takes priority, even if incomplete.
    cache="${HOME:-}/.cache/aha2-desktop-helper"
    if [[ -n "${AHA2_ROSLYN_CSC+x}${AHA2_NET48_REFS+x}" ]]; then
      if [[ "${AHA2_ROSLYN_CSC:-}" != /* || "${AHA2_NET48_REFS:-}" != /* ||
            ! -f "$AHA2_ROSLYN_CSC" || ! -d "$AHA2_NET48_REFS" ]]; then
        echo "Set both AHA2_ROSLYN_CSC and AHA2_NET48_REFS to existing absolute paths" >&2
        exit 1
      fi
      dotnet_bin="$(command -v dotnet)" || { echo "Explicit desktop helper build requires dotnet on PATH" >&2; exit 1; }
    elif [[ "$OSTYPE" == linux* && "$HOSTTYPE" == x86_64 && "${HOME:-}" == /* && ( -e "$cache" || -L "$cache" ) ]]; then
      use_linux_cache
    elif [[ "${1:-}" == --if-available ]]; then
      echo "==> Cross-build without .NET references, using on-demand desktop compilation"
      exit 0
    else
      echo "No desktop helper toolchain configured" >&2
      exit 1
    fi
    args=()
    for name in mscorlib System System.Core Accessibility UIAutomationClient UIAutomationTypes WindowsBase System.Drawing System.Web.Extensions; do
      args+=("-reference:$AHA2_NET48_REFS/$name.dll")
    done
    "$dotnet_bin" "$AHA2_ROSLYN_CSC" -nologo -noconfig -nostdlib -target:library -langversion:5 \
      -deterministic -out:"$out" "${args[@]}" "$source_file"
    ;;
esac
[[ "$(head -c 2 "$out")" == MZ && $(wc -c <"$out") -le 196602 ]] || {
  echo "Invalid desktop assembly or setup exceeds pipe limit" >&2
  exit 1
}
