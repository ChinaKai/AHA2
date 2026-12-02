$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$utf8 = New-Object Text.UTF8Encoding($false, $true)
[Console]::OutputEncoding = $utf8

function Get-FullPath([string]$value, [string]$base = '') {
    $value = $value.Replace('/', '\')
    if ($value -notmatch '^(?:[a-z]:\\|\\\\[^?.\\][^\\]*\\[^\\]+(?:\\|$))') {
        if (!$base -or !$value -or [IO.Path]::IsPathRooted($value)) { throw 'Expected an absolute path' }
        $value = [IO.Path]::Combine($base, $value)
    }
    $path = [IO.Path]::GetFullPath($value).TrimEnd('\')
    $volume = [IO.Path]::GetPathRoot($path)
    if ($path -eq $volume.TrimEnd('\') -or $path.Substring($volume.Length) -match '[\x00-\x1f:<>|?*"]') {
        throw 'Invalid metadata path'
    }
    if ($path[1] -eq ':') { $path = $path.Substring(0, 1).ToUpperInvariant() + $path.Substring(1) }
    return $path
}

function Get-Attributes([string]$path) {
    $current = [IO.Path]::GetPathRoot($path)
    foreach ($part in ($path.Substring($current.Length) -split '\\')) {
        $current = [IO.Path]::Combine($current, $part)
        $attributes = [IO.File]::GetAttributes($current)
        if ($attributes -band [IO.FileAttributes]::ReparsePoint) { throw 'Reparse point in metadata path' }
    }
    return $attributes
}

function Read-PathFile([string]$path) {
    $attributes = Get-Attributes $path
    if ($attributes -band ([IO.FileAttributes]::Directory -bor [IO.FileAttributes]::Device)) { throw 'Expected a metadata file' }
    if ((Get-Item -LiteralPath $path -Force).Length -gt 4096) { throw 'Metadata file is too large' }
    $bytes = [IO.File]::ReadAllBytes($path)
    $text = $utf8.GetString($bytes) -creplace '\r?\n\z', ''
    if (!$text -or $text -match '[\x00\r\n]') { throw 'Invalid metadata file' }
    return @{ Text = $text; Bytes = $bytes }
}

function Read-LinkedMetadata([string]$directory) {
    $markerPath = [IO.Path]::Combine($directory, '.git')
    $marker = Read-PathFile $markerPath
    if (!$marker.Text.StartsWith('gitdir: ', [StringComparison]::Ordinal)) { throw 'Invalid worktree pointer' }
    $admin = Get-FullPath ($marker.Text.Substring(8)) $directory
    if (!((Get-Attributes $admin) -band [IO.FileAttributes]::Directory)) { throw 'Expected a worktree administration directory' }
    $parent = [IO.Path]::GetDirectoryName($admin)
    $common = [IO.Path]::GetDirectoryName($parent)
    if ($parent -cne [IO.Path]::Combine($common, 'worktrees')) { throw 'Unexpected worktree administration directory' }
    $commonFile = Read-PathFile ([IO.Path]::Combine($admin, 'commondir'))
    $backlink = Read-PathFile ([IO.Path]::Combine($admin, 'gitdir'))
    if ((Get-FullPath $commonFile.Text $admin) -cne $common -or (Get-FullPath $backlink.Text $admin) -cne $markerPath) {
        throw 'Worktree administration files do not match'
    }
    return @{ Admin = $admin; Common = $common; Marker = [Convert]::ToBase64String($marker.Bytes) }
}

try {
    $root = Get-FullPath $env:AHA2_GIT_METADATA_ROOT
    $directory = Get-FullPath $env:AHA2_GIT_METADATA_DIR
    $mainGit = [IO.Path]::Combine($root, '.git')
    if ((Get-Attributes $mainGit) -band [IO.FileAttributes]::Directory) {
        $metadata = @{ Admin = $mainGit; Common = $mainGit; Marker = '-' }
    } else {
        $metadata = Read-LinkedMetadata $root
    }
    if ($directory -cne $root) {
        $workspaceCommon = $metadata.Common
        $metadata = Read-LinkedMetadata $directory
        if ($metadata.Common -cne $workspaceCommon) { throw 'Worktree belongs to a different Workspace' }
    }
    if ($metadata.Marker -ne '-' -and ($metadata.Common -ceq $directory -or
        $metadata.Common.StartsWith($directory + '\', [StringComparison]::Ordinal))) {
        throw 'Worktree administration directory is inside the checkout'
    }
    [Console]::Out.WriteLine($directory)
    [Console]::Out.WriteLine($metadata.Admin)
    [Console]::Out.WriteLine($metadata.Common)
    [Console]::Out.WriteLine($metadata.Marker)
} catch {
    exit 1
}
