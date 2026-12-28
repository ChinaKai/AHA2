package workspace

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

var ErrNativeClaudeRequired = errors.New("托管 Claude 账号需要原生 claude CLI，不能使用 claude-share")

// ManagedClaudeEnvironment overrides inherited credentials and provider
// switches, including those supplied by the service host or transport.
func ManagedClaudeEnvironment(env map[string]string) {
	for _, key := range []string{
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_MODEL",
		ClaudeCodeOAuthTokenEnv, "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY",
	} {
		for name := range env {
			if strings.EqualFold(name, key) {
				delete(env, name)
			}
		}
		env[key] = ""
	}
}

func ResolveNativeClaude(ctx context.Context, runner Runner, binary, dir string) (string, error) {
	if ssh, ok := runner.(*SSHRunner); ok {
		if _, err := ssh.ResolvePlatform(ctx); err != nil {
			return "", ErrNativeClaudeRequired
		}
	}
	binary = strings.TrimSpace(binary)
	if binary == "" {
		binary = "claude"
	}
	command := Command{Executable: "sh", Args: []string{"-c", nativeClaudePOSIX, "aha-native-claude", binary}, Dir: dir, Timeout: 12 * time.Second, OutputLimit: 16384, KillTree: true}
	if IsWindowsRunner(runner) {
		command = agyProfileWindowsCommand(windowsScript(nativeClaudeWindows, binary))
		command.Dir, command.Timeout, command.KillTree = dir, 12*time.Second, true
	}
	command.HiddenConsole = true
	result, err := runner.Run(ctx, command, nil)
	candidate := strings.TrimSpace(result.Stdout)
	if err != nil || result.ExitCode != 0 || candidate == "" || strings.ContainsAny(candidate, "\r\n\x00") {
		return "", ErrNativeClaudeRequired
	}
	return candidate, nil
}

// Inspect text launchers before executing --version. Resolving the symlink
// also prevents a PATH shim from hiding the real executable further down PATH.
const nativeClaudePOSIX = `
candidate() {
  [ -f "$1" ] && [ -x "$1" ] || return 1
  file="$1"
  while [ -L "$file" ]; do
    hops=$(($hops + 1))
    [ "$hops" -le 40 ] || return 1
    link=$(readlink "$file") || return 1
    case "$link" in /*) file="$link";; *) file="$(dirname "$file")/$link";; esac
    case "$file" in *claude-share*) return 1;; esac
  done
  case "$file" in /*);; *) file="$(pwd)/$file";; esac
  case "$file" in *claude-share*) return 1;; esac
  if head -c 262144 -- "$file" | LC_ALL=C grep -aiq 'claude-share'; then return 1; fi
  version=$("$file" --version 2>&1) || return 1
  case "$version" in *claude-share*|*Claude\ Share*) return 1;; *"(Claude Code)"*) ;; *) return 1;; esac
  printf '%s\n' "$file"
}
search() {
  case "$1" in
    */*) hops=0; candidate "$1";;
    *) dirs="$PATH"; while [ -n "$dirs" ]; do
      folder=${dirs%%:*}
      case "$dirs" in *:*) dirs=${dirs#*:};; *) dirs=;; esac
      [ -n "$folder" ] || continue
      hops=0; candidate "$folder/$1" && return 0
    done; return 1;;
  esac
}
search "$1" && exit 0
if [ "$1" != claude ]; then search claude && exit 0; fi
for executable in /usr/bin/claude /usr/local/bin/claude "$HOME/.local/bin/claude" /opt/homebrew/bin/claude; do
  hops=0; candidate "$executable" && exit 0
done
exit 1`

const nativeClaudeWindows = `
$preferred = __AHA2_TARGET__
$candidates = @()
foreach ($name in @($preferred, 'claude.exe', 'claude')) {
  $candidates += @(Get-Command $name -All -CommandType Application -ErrorAction SilentlyContinue | ForEach-Object Source)
}
$candidates += @("$env:LOCALAPPDATA\Microsoft\WinGet\Links\claude.exe", "$env:USERPROFILE\.local\bin\claude.exe")
foreach ($candidate in ($candidates | Select-Object -Unique)) {
  $item = Get-Item -LiteralPath $candidate -ErrorAction SilentlyContinue
  if (!$item -or $item.PSIsContainer) { continue }
  for ($i = 0; $item.LinkType -and $i -lt 40; $i++) {
    $target = @($item.Target)[0]
    if (!$target) { break }
    if (![IO.Path]::IsPathRooted($target)) { $target = Join-Path $item.DirectoryName $target }
    $item = Get-Item -LiteralPath $target -ErrorAction SilentlyContinue
    if (!$item -or $item.FullName -match 'claude-share') { break }
  }
  if (!$item -or $item.LinkType -or $item.FullName -match 'claude-share' -or $item.Extension -ne '.exe') { continue }
  try {
    $stream = [IO.File]::OpenRead($item.FullName)
    try {
      $reader = [IO.BinaryReader]::new($stream)
      if ([Text.Encoding]::ASCII.GetString($reader.ReadBytes(262144)) -match 'claude-share') { continue }
    } finally { $stream.Dispose() }
    $version = (& $item.FullName --version 2>&1 | Out-String)
    if ($LASTEXITCODE -eq 0 -and $version -match '\(Claude Code\)' -and $version -notmatch 'claude-share|Claude Share') {
      [Console]::Write($item.FullName)
      exit 0
    }
  } catch { continue }
}
exit 1`

type ClaudeProfile struct {
	file   string
	runner Runner
}

var (
	ErrClaudeProfilePrepare = errors.New("could not prepare the private Claude profile")
	ErrClaudeProfileRead    = errors.New("could not read the Claude profile credential")
	ErrClaudeProfileRemove  = errors.New("could not remove the Claude profile credential")
)

// Restrict the directory before passing any secret to the target. The shared
// Windows ACL script grants only the current user access, including new files.
func EnsurePrivateClaudeDir(ctx context.Context, runner Runner, directory string) error {
	command := agyProfilePOSIXCommand(agyProfileEnsurePOSIX, directory)
	if IsWindowsRunner(runner) {
		command = agyProfileWindowsCommand(agyProfileEnsureWindows)
		command.Env = map[string]string{"AHA2_AGY_PROFILE_PARENT": directory, "AHA2_AGY_PROFILE_DIR": directory, "AHA2_AGY_PROFILE_DATA": directory}
	}
	command.HiddenConsole = true
	result, err := runner.Run(ctx, command, nil)
	if err != nil || result.ExitCode != 0 {
		return ErrClaudeProfilePrepare
	}
	return nil
}

func PrepareClaudeProfile(ctx context.Context, item domain.Workspace, runner Runner, directory, credential string) (ClaudeProfile, error) {
	if ssh, ok := runner.(*SSHRunner); ok {
		platform, err := ssh.ResolvePlatform(ctx)
		if err != nil {
			return ClaudeProfile{}, ErrClaudeProfilePrepare
		}
		item.Platform = platform
	}
	if err := EnsurePrivateClaudeDir(ctx, runner, directory); err != nil {
		return ClaudeProfile{}, err
	}
	file := JoinRemotePath(item, directory, ".credentials.json")
	if item.Transport == "native" {
		file = filepath.Join(directory, ".credentials.json")
	}
	profile := ClaudeProfile{file: file, runner: runner}
	if err := writeRemoteTextFileAtomic(ctx, runner, file, credential, true); err != nil {
		return profile, ErrClaudeProfilePrepare
	}
	return profile, nil
}

func (p ClaudeProfile) ReadCredential(ctx context.Context, maxBytes int) (string, error) {
	command := agyProfilePOSIXCommand(`[ -f "$1" ] && [ ! -L "$1" ] && head -c "$2" -- "$1"`, p.file, strconv.Itoa(maxBytes+1))
	if IsWindowsRunner(p.runner) {
		command = agyProfileWindowsCommand(windowsScript(`
$ErrorActionPreference = 'Stop'
$file = __AHA2_TARGET__
if ([IO.File]::GetAttributes($file) -band [IO.FileAttributes]::ReparsePoint) { exit 1 }
$stream = [IO.File]::OpenRead($file)
try {
 $reader = [IO.BinaryReader]::new($stream)
 [Console]::Write([Text.Encoding]::UTF8.GetString($reader.ReadBytes([int]$env:AHA2_CLAUDE_READ_LIMIT)))
} finally { $stream.Dispose() }
`, p.file))
		command.Env = map[string]string{"AHA2_CLAUDE_READ_LIMIT": strconv.Itoa(maxBytes + 1)}
	}
	command.OutputLimit = maxBytes + 2
	result, err := p.runner.Run(ctx, command, nil)
	if err != nil || result.ExitCode != 0 || len(result.Stdout) > maxBytes {
		return "", ErrClaudeProfileRead
	}
	return strings.TrimSpace(result.Stdout), nil
}

func (p ClaudeProfile) RemoveCredential(ctx context.Context) error {
	if p.file == "" {
		return nil
	}
	if err := errors.Join(RemoveRemoteFile(ctx, p.runner, p.file), RemoveRemoteFile(ctx, p.runner, p.file+".tmp")); err != nil {
		return ErrClaudeProfileRemove
	}
	return nil
}
