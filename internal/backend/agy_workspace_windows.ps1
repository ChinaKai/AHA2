$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$utf8 = New-Object Text.UTF8Encoding($false, $true)
[Console]::OutputEncoding = $utf8

function Normalize-Path([string]$value, [string]$base) {
    $value = $value.Replace('/', '\')
    if ($value -notmatch '^(?:[a-z]:\\|\\\\[^\\]+\\[^\\]+(?:\\|$))') {
        if (!$base -or !$value -or [IO.Path]::IsPathRooted($value)) { throw 'Expected an absolute path' }
        $value = [IO.Path]::Combine($base, $value)
    }
    $volume = [IO.Path]::GetPathRoot($value)
    if ($volume.StartsWith('\\') -and $volume -notmatch '^\\\\[^?.\\][^\\]*\\[^\\]+\\?$') { throw 'Invalid UNC path' }
    foreach ($part in ($value.Substring($volume.Length) -split '\\')) {
        if ($part -eq '' -or $part -eq '.') { continue }
        if ($part -eq '.git' -or $part -match '[\x00-\x1f<>:"|?*]|[ .]$' -or
            $part -match '^(CON|PRN|AUX|NUL|COM[0-9¹²³]|LPT[0-9¹²³]|CONIN\$|CONOUT\$)([ .]|$)') {
            throw 'Unsafe path component'
        }
    }
    $full = [IO.Path]::GetFullPath($value).TrimEnd('\')
    if ($full -eq $volume.TrimEnd('\')) { throw 'Volume root is not a Workspace' }
    if ($full[1] -eq ':') { $full = $full.Substring(0, 1).ToUpperInvariant() + $full.Substring(1) }
    return $full
}

# Compare components ordinally after separator and drive normalization. NTFS
# can enable case sensitivity per directory, so a case-folded prefix is unsafe.
function Assert-Within([string]$target, [string]$root) {
    if (![string]::Equals($target, $root, [StringComparison]::Ordinal) -and
        !$target.StartsWith($root + '\', [StringComparison]::Ordinal)) { throw 'Path is outside the Workspace root' }
}

function Inspect-Path([string]$full, [bool]$allowMissing, [string]$writeRoot = '') {
    $current = [IO.Path]::GetPathRoot($full)
    $parts = $full.Substring($current.Length) -split '\\'
    for ($i = 0; $i -lt $parts.Length; $i++) {
        $parent = $current
        $current = [IO.Path]::Combine($parent, $parts[$i])
        $last = $i -eq ($parts.Length - 1)
        try { $attributes = [IO.File]::GetAttributes($current) }
        catch [IO.FileNotFoundException], [IO.DirectoryNotFoundException] {
            if ($allowMissing) {
                Assert-LongPath $parent $writeRoot
                return $null
            }
            throw
        }
        if ($attributes -band [IO.FileAttributes]::ReparsePoint) { throw 'Reparse point in path' }
        if (!$last -and !($attributes -band [IO.FileAttributes]::Directory)) { throw 'Expected a directory' }
    }
    if ($writeRoot) { Assert-LongPath $current $writeRoot }
    return $attributes
}

function Read-Git([string]$arguments, [switch]$Digest) {
    $info = New-Object Diagnostics.ProcessStartInfo
    $info.FileName = $git
    $info.Arguments = '-c core.fsmonitor=false ' + $arguments
    $info.WorkingDirectory = $directory
    $info.UseShellExecute = $false
    $info.RedirectStandardOutput = $true
    $process = [Diagnostics.Process]::Start($info)
    try {
        if ($Digest) {
            $data = $sha.ComputeHash($process.StandardOutput.BaseStream)
        } else {
            $buffer = New-Object IO.MemoryStream
            try {
                $process.StandardOutput.BaseStream.CopyTo($buffer)
                $data = $buffer.ToArray()
            } finally { $buffer.Dispose() }
        }
        $process.WaitForExit()
        if ($process.ExitCode -ne 0) { throw 'Git workspace check failed' }
        return ,$data
    } finally { $process.Dispose() }
}

function Import-FileIdentity {
    Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
using System.Text;
using Microsoft.Win32.SafeHandles;

public static class AhaAgyFileLinks {
    [StructLayout(LayoutKind.Sequential)]
    public struct FileInformation {
        public uint Attributes;
        public System.Runtime.InteropServices.ComTypes.FILETIME Created, Accessed, Written;
        public uint Volume, SizeHigh, SizeLow, NumberOfLinks, IndexHigh, IndexLow;
    }

    [DllImport("kernel32.dll", SetLastError = true)]
    public static extern bool GetFileInformationByHandle(SafeFileHandle file, out FileInformation info);

    [DllImport("kernel32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    public static extern uint GetLongPathName(string path, StringBuilder buffer, uint size);
}
'@
}

function Expand-LongPath([string]$target) {
    $buffer = New-Object Text.StringBuilder(32768)
    $length = [AhaAgyFileLinks]::GetLongPathName($target, $buffer, $buffer.Capacity)
    if ($length -eq 0 -or $length -ge $buffer.Capacity) { throw 'Could not resolve the long path' }
    return $buffer.ToString()
}

function Assert-LongPath([string]$target, [string]$root) {
    # Expanding a DOS short name can reveal a protected .git component.
    Assert-Within (Normalize-Path (Expand-LongPath $target) '') $root
}

function Assert-SingleLink([string]$target) {
    $share = [IO.FileShare]::ReadWrite -bor [IO.FileShare]::Delete
    $file = [IO.File]::Open($target, [IO.FileMode]::Open, [IO.FileAccess]::Read, $share)
    try {
        $info = New-Object AhaAgyFileLinks+FileInformation
        if (![AhaAgyFileLinks]::GetFileInformationByHandle($file.SafeFileHandle, [ref]$info) -or
            $info.NumberOfLinks -ne 1 -or ($info.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw 'Unsafe file identity' }
    } finally { $file.Dispose() }
}

try {
    $mode = $env:AHA2_AGY_CHECK
    $directory = Normalize-Path $env:AHA2_AGY_CHECK_DIR ''
    $root = Normalize-Path $env:AHA2_AGY_CHECK_ROOT ''
    if (!(Test-Path -LiteralPath $directory -PathType Container)) { throw 'Working directory is missing' }
    if (!(Test-Path -LiteralPath $root -PathType Container)) { throw 'Workspace is missing' }
    $null = Inspect-Path $directory $false
    $null = Inspect-Path $root $false
    Assert-Within $directory $root
    switch ($mode) {
        'root' {
            if (![string]::Equals($directory, $root, [StringComparison]::Ordinal)) { throw 'Expected the Workspace root' }
            [Console]::Out.WriteLine($root)
            exit 0
        }
        'target' {
            $target = Normalize-Path $env:AHA2_AGY_CHECK_TARGET $directory
            if ($env:AHA2_AGY_CHECK_TARGET -match '[/\\]$' -or $env:AHA2_AGY_CHECK_TARGET -match '(^|[/\\])\.$') { throw 'Expected a file path' }
            Assert-Within $target $root
            Import-FileIdentity
            $longRoot = Normalize-Path (Expand-LongPath $root) ''
            $attributes = Inspect-Path $target $true $longRoot
            if ($null -ne $attributes) {
                if ($attributes -band ([IO.FileAttributes]::Directory -bor [IO.FileAttributes]::Device)) { throw 'Expected a regular file' }
                Assert-SingleLink $target
            }
            [Console]::Out.WriteLine('allowed')
            exit 0
        }
    }

    foreach ($name in @('GIT_DIR', 'GIT_WORK_TREE', 'GIT_COMMON_DIR', 'GIT_INDEX_FILE')) {
        [Environment]::SetEnvironmentVariable($name, $null, 'Process')
    }
    $env:GIT_OPTIONAL_LOCKS = '0'
    $git = (Get-Command git.exe -CommandType Application | Select-Object -First 1).Source
    if ($utf8.GetString((Read-Git 'rev-parse --is-inside-work-tree')).Trim() -ne 'true' -or
        $utf8.GetString((Read-Git 'rev-parse --show-prefix')).TrimEnd("`r", "`n") -ne '') { throw 'Expected a Git worktree root' }
    if ($mode -eq 'write') {
        $gitDir = $utf8.GetString((Read-Git 'rev-parse --absolute-git-dir')).TrimEnd("`r", "`n")
        $commonDir = $utf8.GetString((Read-Git 'rev-parse --path-format=absolute --git-common-dir')).TrimEnd("`r", "`n")
        if ($gitDir.Replace('/', '\') -eq $commonDir.Replace('/', '\')) { throw 'Expected a linked worktree' }
        [Console]::Out.WriteLine($directory)
        exit 0
    }
    if ($mode -ne 'read') { throw 'Unknown workspace check' }

    $sha = [Security.Cryptography.SHA256]::Create()
    $manifest = New-Object IO.MemoryStream
    try {
        foreach ($argsText in @('rev-parse HEAD', 'ls-files --stage -z', 'status --porcelain=v1 -z --untracked-files=all', 'diff --no-ext-diff --no-textconv --binary HEAD')) {
            $digest = Read-Git $argsText -Digest
            $manifest.Write($digest, 0, $digest.Length)
        }
        # Decode the NUL-delimited Git paths using strict UTF-8. Reparse points
        # can represent junctions and other providers as well as symlinks. An
        # untracked reparse point makes the fingerprint fail closed.
        $names = Read-Git 'ls-files --others --exclude-standard -z'
        $digest = $sha.ComputeHash($names)
        $manifest.Write($digest, 0, $digest.Length)
        foreach ($name in ($utf8.GetString($names).Split([char]0))) {
            if ($name -eq '') { continue }
            $filePath = Normalize-Path $name $directory
            Assert-Within $filePath $directory
            $attributes = Inspect-Path $filePath $false
            if ($attributes -band ([IO.FileAttributes]::Directory -bor [IO.FileAttributes]::Device)) { throw 'Expected an untracked regular file' }
            $file = [IO.File]::OpenRead($filePath)
            try { $digest = $sha.ComputeHash($file) } finally { $file.Dispose() }
            $manifest.Write($digest, 0, $digest.Length)
        }
        $manifest.Position = 0
        [Console]::Out.WriteLine([BitConverter]::ToString($sha.ComputeHash($manifest)).Replace('-', '').ToLowerInvariant())
    } finally { $manifest.Dispose(); $sha.Dispose() }
    exit 0
} catch {
    [Console]::Error.WriteLine($_.Exception.Message)
    exit 1
}
