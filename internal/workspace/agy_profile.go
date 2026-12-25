package workspace

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const agyProfileParent = ".aha2-agy-profiles"
const agyTokenName = "antigravity-oauth-token"

var (
	ErrAgyProfilePrepare = errors.New("could not prepare the private agy profile")
	ErrAgyProfileRead    = errors.New("could not read the agy profile token file")
	ErrAgyProfileRemove  = errors.New("could not remove the agy profile token file")
)

type AgyProfile struct {
	Dir    string
	token  string
	runner Runner
}

// Runner errors can contain stderr, paths or command input. Include only
// the failed step and a recognized context error in a persisted Turn failure.
func agyPreparationError(stage string, start time.Time, cause error) error {
	for _, kind := range []error{context.DeadlineExceeded, context.Canceled} {
		if errors.Is(cause, kind) {
			return fmt.Errorf("%w (%s, %s): %w", ErrAgyProfilePrepare, stage, time.Since(start).Round(time.Millisecond), kind)
		}
	}
	return fmt.Errorf("%w (%s, %s)", ErrAgyProfilePrepare, stage, time.Since(start).Round(time.Millisecond))
}

func agyProfileHome(ctx context.Context, runner Runner, windows bool) (string, error) {
	// Never resolve a remote or WSL home on the control-plane host.
	switch runner.(type) {
	case LocalRunner, *LocalRunner:
		return localAgyHome()
	}
	command := agyProfilePOSIXCommand(`printf '%s' "$HOME"`)
	if windows {
		command = agyProfileWindowsCommand(`[Console]::Write([Environment]::GetFolderPath('UserProfile'))`)
	}
	result, err := runner.Run(ctx, command, nil)
	if err != nil || result.ExitCode != 0 {
		return "", err
	}
	return strings.TrimRight(result.Stdout, "\r\n"), nil
}

// PrepareAgyProfile creates session state outside the checkout. This keeps
// agent Git operations and read-only workspace fingerprints away from it.
func PrepareAgyProfile(ctx context.Context, runner Runner, sessionID string, credential string) (AgyProfile, error) {
	start := time.Now()
	if !safeSessionID.MatchString(sessionID) {
		return AgyProfile{}, agyPreparationError("session ID", start, nil)
	}
	if err := ctx.Err(); err != nil {
		return AgyProfile{}, agyPreparationError("before setup", start, err)
	}
	if ssh, ok := runner.(*SSHRunner); ok {
		if _, err := ssh.ResolvePlatform(ctx); err != nil {
			return AgyProfile{}, agyPreparationError("platform", start, err)
		}
	}
	windows := IsWindowsRunner(runner)
	start = time.Now()
	home, err := agyProfileHome(ctx, runner, windows)
	if err != nil || home == "" || strings.ContainsAny(home, "\r\n\x00") {
		return AgyProfile{}, agyPreparationError("home lookup", start, err)
	}
	join := func(root string, parts ...string) string { return path.Join(append([]string{root}, parts...)...) }
	if windows {
		join = func(root string, parts ...string) string {
			for _, part := range parts {
				root = windowsRemotePathJoin(root, part)
			}
			return root
		}
	}
	normalizedHome := strings.ReplaceAll(home, `\`, "/")
	if windows {
		if !remotePathIsAbs(domain.Workspace{Transport: "ssh", Platform: "windows"}, normalizedHome) {
			return AgyProfile{}, agyPreparationError("home path", start, nil)
		}
	} else if !path.IsAbs(home) || path.Clean(home) == "/" {
		return AgyProfile{}, agyPreparationError("home path", start, nil)
	}
	parent := join(home, agyProfileParent)
	dir := join(parent, sessionID)
	dataDir := join(dir, "antigravity-cli")
	profile := AgyProfile{Dir: dir, token: join(dataDir, agyTokenName), runner: runner}
	command := agyProfilePOSIXCommand(agyProfileEnsurePOSIX, parent, dir, dataDir)
	if windows {
		command = agyProfileWindowsCommand(agyProfileEnsureWindows)
		command.Env = map[string]string{"AHA2_AGY_PROFILE_PARENT": parent, "AHA2_AGY_PROFILE_DIR": dir, "AHA2_AGY_PROFILE_DATA": dataDir}
	}
	start = time.Now()
	if result, err := runner.Run(ctx, command, nil); err != nil || result.ExitCode != 0 {
		return AgyProfile{}, agyPreparationError("directory setup", start, err)
	}
	start = time.Now()
	if err := writeRemoteTextFileAtomic(ctx, runner, profile.token, credential, true); err != nil {
		// A disconnected writer may have renamed the file before the runner
		// reported failure. Return its handle so the caller can try cleanup.
		return profile, agyPreparationError("atomic write", start, err)
	}
	return profile, nil
}

const agyProfileEnsurePOSIX = `set -eu
umask 077
for dir do
  [ ! -L "$dir" ] || exit 1
  mkdir -p -- "$dir"
  chmod 700 -- "$dir"
done`

const agyProfileEnsureWindows = `
$ErrorActionPreference = 'Stop'
$user = [Security.Principal.WindowsIdentity]::GetCurrent().User
$rule = [Security.AccessControl.FileSystemAccessRule]::new(
    $user, 'FullControl', 'ContainerInherit,ObjectInherit', 'None', 'Allow')
foreach ($dir in @($env:AHA2_AGY_PROFILE_PARENT, $env:AHA2_AGY_PROFILE_DIR, $env:AHA2_AGY_PROFILE_DATA)) {
    [IO.Directory]::CreateDirectory($dir) | Out-Null
    if ([IO.File]::GetAttributes($dir) -band [IO.FileAttributes]::ReparsePoint) { throw 'Unexpected reparse point' }
    # Directory.SetAccessControl persists only modified sections. Build a fresh
    # descriptor for each path and change only the DACL to avoid SeSecurityPrivilege.
    $acl = [Security.AccessControl.DirectorySecurity]::new()
    $acl.SetAccessRuleProtection($true, $false)
    $acl.SetAccessRule($rule)
    [IO.Directory]::SetAccessControl($dir, $acl)
}`

func agyProfilePOSIXCommand(script string, args ...string) Command {
	return Command{Executable: "sh", Args: append([]string{"-c", script, "aha-agy-profile"}, args...),
		Timeout: 20 * time.Second, OutputLimit: 4096}
}

func agyProfileWindowsCommand(script string) Command {
	return Command{Executable: "powershell.exe",
		Args: []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command",
			"[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)\n" + script},
		Timeout: 20 * time.Second, OutputLimit: 4096}
}

func (p AgyProfile) ReadToken(ctx context.Context, maxBytes int) (string, error) {
	// Runner output is line-oriented. Base64 preserves the exact bytes and
	// lets the decoder distinguish an oversized file from a truncated line.
	command := agyProfilePOSIXCommand(`set -o pipefail
[ -f "$1" ] && [ ! -L "$1" ] && head -c "$2" -- "$1" | base64`, p.token, strconv.Itoa(maxBytes+1))
	command.Executable = "bash"
	if IsWindowsRunner(p.runner) {
		command = agyProfileWindowsCommand(windowsScript(`
$ErrorActionPreference = 'Stop'
$file = __AHA2_TARGET__
if ([IO.File]::GetAttributes($file) -band [IO.FileAttributes]::ReparsePoint) { throw 'Unexpected reparse point' }
$stream = [IO.File]::OpenRead($file)
try {
    $reader = [IO.BinaryReader]::new($stream)
    $buffer = $reader.ReadBytes([int]$env:AHA2_AGY_READ_LIMIT)
    [Console]::Write([Convert]::ToBase64String($buffer))
} finally { $stream.Dispose() }
`, p.token))
		command.Env = map[string]string{"AHA2_AGY_READ_LIMIT": strconv.Itoa(maxBytes + 1)}
	}
	command.OutputLimit = 2 * (maxBytes + 1)
	result, err := p.runner.Run(ctx, command, nil)
	if err != nil || result.ExitCode != 0 {
		return "", ErrAgyProfileRead
	}
	data, err := base64.StdEncoding.DecodeString(result.Stdout)
	if err != nil {
		return "", ErrAgyProfileRead
	}
	return string(data), nil
}

func (p AgyProfile) RemoveToken(ctx context.Context) error {
	if p.token == "" {
		return nil
	}
	if err := errors.Join(RemoveRemoteFile(ctx, p.runner, p.token), RemoveRemoteFile(ctx, p.runner, p.token+".tmp")); err != nil {
		return ErrAgyProfileRemove
	}
	return nil
}
