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

function Inspect-Path([string]$full) {
    $current = [IO.Path]::GetPathRoot($full)
    $parts = $full.Substring($current.Length) -split '\\'
    for ($i = 0; $i -lt $parts.Length; $i++) {
        $current = [IO.Path]::Combine($current, $parts[$i])
        $last = $i -eq ($parts.Length - 1)
        $attributes = [IO.File]::GetAttributes($current)
        if ($attributes -band [IO.FileAttributes]::ReparsePoint) { throw 'Reparse point in path' }
        if (!$last -and !($attributes -band [IO.FileAttributes]::Directory)) { throw 'Expected a directory' }
    }
    return $attributes
}

function Read-Git([string]$arguments, [switch]$Digest) {
    $info = New-Object Diagnostics.ProcessStartInfo
    $info.FileName = $git
    $info.Arguments = '-c core.fsmonitor=false -c core.hooksPath=NUL -c diff.autoRefreshIndex=false ' + $arguments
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

try {
    $mode = $env:AHA2_AGY_CHECK
    $directory = Normalize-Path $env:AHA2_AGY_CHECK_DIR ''
    if (!(Test-Path -LiteralPath $directory -PathType Container)) { throw 'Working directory is missing' }
    $null = Inspect-Path $directory
    if ($mode -eq 'root') {
        [Console]::Out.WriteLine($directory)
        exit 0
    }
    if ($mode -eq 'kind') {
        # Enumeration lists a .git entry even when it is a dangling reparse
        # point, so only a Workspace with no .git entry at all is a folder.
        $entries = @([IO.Directory]::EnumerateFileSystemEntries($directory, '.git'))
        if ($entries.Length -gt 0) { [Console]::Out.WriteLine('git') } else { [Console]::Out.WriteLine('folder') }
        exit 0
    }

    if ($mode -eq 'admin') {
        # Inplace writes reach the main checkout's .git. Digest the files Git
        # executes or obeys (config and hooks) so a Turn that edits them fails.
        $sha = [Security.Cryptography.SHA256]::Create()
        $manifest = New-Object IO.MemoryStream
        try {
            $addText = {
                param([string]$text)
                $bytes = $utf8.GetBytes($text + [char]0)
                $manifest.Write($bytes, 0, $bytes.Length)
            }
            $addEntry = {
                param([string]$label, [string]$entryPath)
                & $addText $label
                if (!(Test-Path -LiteralPath $entryPath)) {
                    & $addText 'none'
                    return
                }
                $attributes = [IO.File]::GetAttributes($entryPath)
                if ($attributes -band [IO.FileAttributes]::ReparsePoint) { throw 'Reparse point in Git metadata' }
                if ($attributes -band [IO.FileAttributes]::Directory) {
                    & $addText 'dir'
                } else {
                    & $addText 'file'
                    $file = [IO.File]::OpenRead($entryPath)
                    try { $digest = $sha.ComputeHash($file) } finally { $file.Dispose() }
                    $manifest.Write($digest, 0, $digest.Length)
                }
            }
            # These come from the Git metadata check. Normalize-Path rejects a
            # .git component, so resolve them directly and refuse reparse points.
            $common = [IO.Path]::GetFullPath($env:AHA2_AGY_COMMON_DIR).TrimEnd('\')
            $gitDir = [IO.Path]::GetFullPath($env:AHA2_AGY_GIT_DIR).TrimEnd('\')
            $null = Inspect-Path $common
            $null = Inspect-Path $gitDir
            & $addEntry 'common/config' ([IO.Path]::Combine($common, 'config'))
            & $addEntry 'gitdir/config.worktree' ([IO.Path]::Combine($gitDir, 'config.worktree'))
            $hooks = [IO.Path]::Combine($common, 'hooks')
            & $addEntry 'common/hooks' $hooks
            if (Test-Path -LiteralPath $hooks -PathType Container) {
                $names = @([IO.Directory]::EnumerateFileSystemEntries($hooks, '*', [IO.SearchOption]::AllDirectories) |
                    ForEach-Object { $_.Substring($hooks.Length + 1) })
                [Array]::Sort($names, [StringComparer]::Ordinal)
                foreach ($name in $names) {
                    & $addEntry ('common/hooks/' + $name.Replace('\', '/')) ([IO.Path]::Combine($hooks, $name))
                }
            }
            $manifest.Position = 0
            [Console]::Out.WriteLine([BitConverter]::ToString($sha.ComputeHash($manifest)).Replace('-', '').ToLowerInvariant())
        } finally { $manifest.Dispose(); $sha.Dispose() }
        exit 0
    }

    if ($mode -ne 'read') { throw 'Unknown workspace check' }
    [Environment]::SetEnvironmentVariable('GIT_INDEX_FILE', $null, 'Process')
    $env:GIT_OPTIONAL_LOCKS = '0'
    $git = (Get-Command git.exe -CommandType Application | Select-Object -First 1).Source
    if ($utf8.GetString((Read-Git 'rev-parse --is-inside-work-tree')).Trim() -ne 'true' -or
        $utf8.GetString((Read-Git 'rev-parse --show-prefix')).TrimEnd("`r", "`n") -ne '') { throw 'Expected a Git worktree root' }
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
            $attributes = Inspect-Path $filePath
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
