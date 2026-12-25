#!/usr/bin/env bash
# Called only in the package builder's temporary source copy. The DLL is a
# build input embedded in the server, never a separately installed file.
set -euo pipefail
cd internal/desktop
out=native_readonly.dll
[[ ! -e "$out" && ! -L "$out" ]] || { echo "Unexpected desktop build input" >&2; exit 1; }
source_file="$(mktemp ./desktop.XXXXXX)"
trap 'rm -f -- "$source_file"' EXIT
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
    # Optional cross-build with an installed SDK and framework references.
    args=()
    for name in mscorlib System System.Core Accessibility UIAutomationClient UIAutomationTypes WindowsBase System.Drawing System.Web.Extensions; do
      args+=("-reference:$AHA2_NET48_REFS/$name.dll")
    done
    dotnet "$AHA2_ROSLYN_CSC" -nologo -noconfig -nostdlib -target:library -langversion:5 \
      -deterministic -out:"$out" "${args[@]}" "$source_file"
    ;;
esac
[[ "$(head -c 2 "$out")" == MZ && $(wc -c <"$out") -le 196602 ]] || {
  echo "Invalid desktop assembly or setup exceeds pipe limit" >&2
  exit 1
}
