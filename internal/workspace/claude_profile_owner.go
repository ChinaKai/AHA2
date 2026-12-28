package workspace

import (
	"context"
	"crypto/sha256"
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
	parent    os.FileInfo
	local     os.FileInfo
	remoteID  string
	issued    [sha256.Size]byte
}

func prepareLocalClaude(ctx context.Context, runner Runner, dir, content string) (ClaudeProfile, error) {
	if ctx.Err() != nil {
		return ClaudeProfile{}, ctx.Err()
	}
	file := filepath.Join(dir, ".credentials.json")
	if _, err := os.Lstat(file); !os.IsNotExist(err) || HostCLIHome(dir, "claude") {
		return ClaudeProfile{}, ErrClaudeProfileOwnership
	}
	if err := EnsurePrivateClaudeDir(ctx, runner, dir); err != nil {
		return ClaudeProfile{}, err
	}
	if HostCLIHome(dir, "claude") {
		return ClaudeProfile{}, ErrClaudeProfileOwnership
	}
	parent, err := os.Lstat(dir)
	if err != nil || !parent.IsDir() {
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
	p := ClaudeProfile{file: file, runner: runner, owner: &claudeOwner{directory: dir, parent: parent, local: info, issued: sha256.Sum256([]byte(strings.TrimSpace(content)))}}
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
	if HostCLIHome(p.owner.directory, "claude") {
		return false
	}
	parent, err := os.Lstat(p.owner.directory)
	if err != nil || !os.SameFile(p.owner.parent, parent) {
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

// An editor-style atomic save changes the file ID. Inspect the new object
// only inside the original private directory. Never grant a cleanup receipt
// merely because the name or a timestamp matches.
func (p ClaudeProfile) VerifyOutput(ctx context.Context, limit int, verify func(string, bool) error) error {
	if p.owner == nil || verify == nil {
		return ErrClaudeProfileOwnership
	}
	o := p.owner
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.done {
		return ErrClaudeProfileOwnership
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	candidate := p
	next := &claudeOwner{directory: o.directory, parent: o.parent}
	candidate.owner = next
	var replaced bool
	if o.local != nil {
		info, err := os.Lstat(p.file)
		if err != nil || !info.Mode().IsRegular() {
			return ErrClaudeProfileOwnership
		}
		next.local = info
		replaced = !os.SameFile(o.local, info)
	} else {
		cmd := p.remoteCommand(`stamp "$1"`, `[Console]::Write((Read-AhaClaudeStamp))`)
		result, err := p.runner.Run(ctx, cmd, nil)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		next.remoteID = strings.TrimSpace(result.Stdout)
		if err != nil || result.ExitCode != 0 || !validClaudeStamp(next.remoteID) || strings.SplitN(next.remoteID, ":", 2)[0] != strings.SplitN(o.remoteID, ":", 2)[0] {
			return ErrClaudeProfileOwnership
		}
		replaced = next.remoteID != o.remoteID
	}
	first, err := candidate.ReadCredential(ctx, limit)
	if err != nil {
		return err
	}
	if err := verify(first, replaced); err != nil {
		return err
	}
	again, err := candidate.ReadCredential(ctx, limit)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || first != again {
		// An in-place writer can keep the same file ID. Never remove its
		// unverified update. A return to our original bytes is safe to clean.
		if err != nil || sha256.Sum256([]byte(again)) != o.issued {
			o.done = true
		}
		return ErrClaudeProfileOwnership
	}
	o.local, o.remoteID = next.local, next.remoteID
	return nil
}

func validClaudeStamp(s string) bool {
	parent, file, ok := strings.Cut(s, ":")
	return ok && parent != "" && file != "" && len(s) <= 128 && strings.Trim(parent+file, "0123456789abcdefABCDEF-") == ""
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
file_id() { stat -c '%d-%i' "$1" 2>/dev/null || stat -f '%d-%i' "$1"; }
stamp() { parent_id=$(file_id "$dir") && file_id_value=$(file_id "$1") && printf '%s:%s' "$parent_id" "$file_id_value"; }
`
const remoteClaudeWindowsGuard = `
function Read-AhaFileIdentity([string]$path) {
 $line = & "$([Environment]::SystemDirectory)\fsutil.exe" file queryfileid $path 2>$null
 if ($LASTEXITCODE -ne 0 -or ($line -join '') -notmatch '0x([a-fA-F0-9]+)') { throw 'File identity unavailable' }
 return $Matches[1]
}
function Read-AhaClaudeStamp {
 return (Read-AhaFileIdentity $dir) + ':' + (Read-AhaFileIdentity $file)
}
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
	ensure := p.remoteCommand(`[ ! -e "$1" ] || exit 73
set -- "$dir"
`+agyProfileEnsurePOSIX, `if (Test-Path -LiteralPath $file) { exit 73 }
`+agyProfileEnsureWindows)
	if IsWindowsRunner(runner) {
		for _, k := range []string{"AHA2_AGY_PROFILE_PARENT", "AHA2_AGY_PROFILE_DIR", "AHA2_AGY_PROFILE_DATA"} {
			ensure.Env[k] = dir
		}
	}
	ensure.HiddenConsole = true
	if result, err := runner.Run(ctx, ensure, nil); err != nil || result.ExitCode != 0 {
		if ctx.Err() != nil {
			return ClaudeProfile{}, ctx.Err()
		}
		if result.ExitCode == 73 {
			return ClaudeProfile{}, ErrClaudeProfileOwnership
		}
		return ClaudeProfile{}, ErrClaudeProfilePrepare
	}
	write := p.remoteCommand(`umask 077
set -C
[ ! -e "$1" ] || exit 1
file_id "$dir" >/dev/null
exec 3>"$1"
created=$(stamp "$1")
trap '[ "$(stamp "$1")" != "$created" ] || rm -- "$1"' EXIT
chmod 600 "$1"
cat >&3
exec 3>&-
[ "$(stamp "$1")" = "$created" ]
trap - EXIT
printf '%s' "$created"`, `
$null = Read-AhaFileIdentity $dir
$out = [IO.File]::Open($file,'CreateNew','Write','Read')
try {
 try {
  $created = Read-AhaClaudeStamp
  [Console]::OpenStandardInput().CopyTo($out)
 } finally { $out.Dispose() }
 if ((Read-AhaClaudeStamp) -ne $created) { exit 1 }
 [Console]::Write($created)
} catch {
 if ($created -and (Read-AhaClaudeStamp) -eq $created) { [IO.File]::Delete($file) }
 exit 1
}`)
	done := make(chan string)
	close(done)
	write.Input, write.Stdin, write.HiddenConsole = done, content, true
	result, err := runner.Run(ctx, write, nil)
	stamp := strings.TrimSpace(result.Stdout)
	if err != nil || result.ExitCode != 0 || !validClaudeStamp(stamp) {
		return ClaudeProfile{}, ErrClaudeProfilePrepare
	}
	p.owner.remoteID = stamp
	p.owner.issued = sha256.Sum256([]byte(strings.TrimSpace(content)))
	return p, nil
}

const ownedRemote = `[ -f "$1" ] && [ "$(stamp "$1")" = "$2" ] || exit 1
`
const ownedRemoteWindows = `
if (![IO.File]::Exists($file) -or (Read-AhaClaudeStamp) -ne $env:AHA2_CLAUDE_FILE_ID) { exit 1 }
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
