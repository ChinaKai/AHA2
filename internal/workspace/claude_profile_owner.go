package workspace

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/ChinaKai/AHA2/internal/domain"
)

var ErrClaudeProfileOwnership = errors.New("Claude task profile ownership could not be confirmed")

// Copies of a profile handle share a single cleanup decision. A path by
// itself is never authority to read or remove a login.
type claudeOwner struct {
	mu        sync.Mutex
	done      bool
	directory string
	local     os.FileInfo
	remoteID  string
}

func hostClaudeDir(dir string) bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || !filepath.IsAbs(dir) {
		return true
	}
	info, err := os.Stat(dir)
	if err != nil && !os.IsNotExist(err) {
		return true
	}
	for _, candidate := range []string{filepath.Join(home, ".claude"), os.Getenv("CLAUDE_CONFIG_DIR")} {
		if candidate == "" {
			continue
		}
		abs, err := filepath.Abs(candidate)
		if err != nil || strings.EqualFold(filepath.Clean(dir), abs) {
			return true
		}
		if other, err := os.Stat(abs); err == nil && info != nil && os.SameFile(info, other) {
			return true
		}
	}
	return false
}

func prepareLocalClaude(ctx context.Context, runner Runner, dir, content string) (ClaudeProfile, error) {
	if ctx.Err() != nil {
		return ClaudeProfile{}, ctx.Err()
	}
	file := filepath.Join(dir, ".credentials.json")
	if _, err := os.Lstat(file); !os.IsNotExist(err) || hostClaudeDir(dir) {
		return ClaudeProfile{}, ErrClaudeProfileOwnership
	}
	if err := EnsurePrivateClaudeDir(ctx, runner, dir); err != nil {
		return ClaudeProfile{}, err
	}
	if hostClaudeDir(dir) {
		return ClaudeProfile{}, ErrClaudeProfileOwnership
	}
	out, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return ClaudeProfile{}, ErrClaudeProfilePrepare
	}
	info, err := out.Stat()
	if err != nil {
		_ = out.Close()
		return ClaudeProfile{}, ErrClaudeProfilePrepare
	}
	p := ClaudeProfile{file: file, runner: runner, owner: &claudeOwner{directory: dir, local: info}}
	_, err = io.WriteString(out, content)
	if errors.Join(err, out.Close()) != nil {
		return p, ErrClaudeProfilePrepare
	}
	if ctx.Err() != nil {
		return p, ctx.Err()
	}
	return p, nil
}

func (p ClaudeProfile) ownsLocal() bool {
	if hostClaudeDir(p.owner.directory) {
		return false
	}
	current, err := os.Lstat(p.file)
	return err == nil && current.Mode().IsRegular() && os.SameFile(p.owner.local, current)
}

func (p ClaudeProfile) readLocal(maxBytes int) (string, error) {
	if !p.ownsLocal() {
		return "", ErrClaudeProfileOwnership
	}
	f, err := os.Open(p.file)
	if err != nil {
		return "", ErrClaudeProfileRead
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(info, p.owner.local) {
		return "", ErrClaudeProfileOwnership
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	if err != nil || len(data) > maxBytes || !p.ownsLocal() {
		return "", ErrClaudeProfileRead
	}
	return strings.TrimSpace(string(data)), nil
}

// Remote commands check the target on the execution host. Use exclusive
// creation and a file identity receipt. Never replace an existing file or
// clean a shared ".tmp" name. Recheck immediately before removal.
const remoteClaudeGuard = `set -eu
dir=$(dirname "$1")
[ ! -L "$dir" ] && [ ! -L "$1" ] || exit 1
for host in "$HOME/.claude" "${CLAUDE_CONFIG_DIR:-}"; do
 [ "$dir" != "$host" ] && ! [ "$dir" -ef "$host" ] || exit 1
done
stamp() { stat -c '%d-%i' "$1" 2>/dev/null || stat -f '%d-%i' "$1"; }
`
const remoteClaudeWindowsGuard = `
$ErrorActionPreference = 'Stop'
$file = __AHA2_TARGET__
$dir = [IO.Path]::GetDirectoryName($file)
foreach ($homeDir in @("$env:USERPROFILE\.claude", $env:CLAUDE_CONFIG_DIR)) {
 if ($homeDir -and [IO.Path]::GetFullPath($dir).TrimEnd('\') -eq [IO.Path]::GetFullPath($homeDir).TrimEnd('\')) { exit 1 }
}
foreach ($path in @($dir,$file)) {
 if ((Test-Path -LiteralPath $path) -and ([IO.File]::GetAttributes($path) -band [IO.FileAttributes]::ReparsePoint)) { exit 1 }
}
`

func (p ClaudeProfile) remoteCommand(posix, win string) Command {
	if IsWindowsRunner(p.runner) {
		cmd := agyProfileWindowsCommand(windowsScript(remoteClaudeWindowsGuard+win, p.file))
		cmd.Env = map[string]string{"AHA2_CLAUDE_FILE_ID": p.owner.remoteID}
		return cmd
	}
	return agyProfilePOSIXCommand(remoteClaudeGuard+posix, p.file, p.owner.remoteID)
}

func prepareRemoteClaude(ctx context.Context, item domain.Workspace, runner Runner, dir, content string) (ClaudeProfile, error) {
	if !StreamsInput(runner) {
		return ClaudeProfile{}, ErrClaudeProfilePrepare
	}
	p := ClaudeProfile{runner: runner, file: JoinRemotePath(item, dir, ".credentials.json"), owner: &claudeOwner{directory: dir}}
	ensure := p.remoteCommand(`[ ! -e "$1" ] || exit 1
set -- "$dir"
`+agyProfileEnsurePOSIX, `if (Test-Path -LiteralPath $file) { exit 1 }
`+agyProfileEnsureWindows)
	if IsWindowsRunner(runner) {
		for _, k := range []string{"AHA2_AGY_PROFILE_PARENT", "AHA2_AGY_PROFILE_DIR", "AHA2_AGY_PROFILE_DATA"} {
			ensure.Env[k] = dir
		}
	}
	ensure.HiddenConsole = true
	if result, err := runner.Run(ctx, ensure, nil); err != nil || result.ExitCode != 0 {
		return ClaudeProfile{}, ErrClaudeProfilePrepare
	}
	write := p.remoteCommand(`umask 077
set -C
[ ! -e "$1" ] || exit 1
exec 3>"$1"
chmod 600 "$1"
cat >&3
exec 3>&-
stamp "$1"`, `
$out = [IO.File]::Open($file,'CreateNew','Write','None')
try { [Console]::OpenStandardInput().CopyTo($out) } finally { $out.Dispose() }
[Console]::Write([IO.File]::GetCreationTimeUtc($file).Ticks)`)
	done := make(chan string)
	close(done)
	write.Input, write.Stdin, write.HiddenConsole = done, content, true
	result, err := runner.Run(ctx, write, nil)
	stamp := strings.TrimSpace(result.Stdout)
	if err != nil || result.ExitCode != 0 || stamp == "" || len(stamp) > 64 || strings.Trim(stamp, "0123456789-") != "" {
		return ClaudeProfile{}, ErrClaudeProfilePrepare
	}
	p.owner.remoteID = stamp
	return p, nil
}

const ownedRemote = `[ -f "$1" ] && [ "$(stamp "$1")" = "$2" ] || exit 1
`
const ownedRemoteWindows = `
if (![IO.File]::Exists($file) -or [IO.File]::GetCreationTimeUtc($file).Ticks.ToString() -ne $env:AHA2_CLAUDE_FILE_ID) { exit 1 }
`

func (p ClaudeProfile) readRemote(ctx context.Context, limit int) (string, error) {
	count := strconv.Itoa(limit + 1)
	cmd := p.remoteCommand(ownedRemote+`head -c `+count+` -- "$1"`, ownedRemoteWindows+`
$stream = [IO.File]::OpenRead($file)
try {
 $reader = [IO.BinaryReader]::new($stream)
 [Console]::Write([Text.Encoding]::UTF8.GetString($reader.ReadBytes(`+count+`)))
} finally { $stream.Dispose() }`)
	cmd.OutputLimit = limit + 2
	result, err := p.runner.Run(ctx, cmd, nil)
	if err != nil || result.ExitCode != 0 || len(result.Stdout) > limit {
		return "", ErrClaudeProfileRead
	}
	return strings.TrimSpace(result.Stdout), nil
}

func (p ClaudeProfile) removeRemote(ctx context.Context) error {
	for _, cmd := range []Command{
		p.remoteCommand(ownedRemote, ownedRemoteWindows),
		p.remoteCommand(ownedRemote+`rm -- "$1"`, ownedRemoteWindows+`[IO.File]::Delete($file)`),
	} {
		if result, err := p.runner.Run(ctx, cmd, nil); err != nil || result.ExitCode != 0 {
			return ErrClaudeProfileRemove
		}
	}
	return nil
}
