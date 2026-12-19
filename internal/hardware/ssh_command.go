package hardware

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/ChinaKai/AHA2/internal/domain"
)

var (
	// ErrSSHCommandUnavailable means the target is not an SSH network device.
	ErrSSHCommandUnavailable = errors.New("hardware target is not an SSH device")
	// ErrSSHExitStatusMissing means the remote side closed the channel
	// without reporting an exit status.
	ErrSSHExitStatusMissing = errors.New("SSH command ended without an exit status")
)

// sshCommandRunner runs one non-interactive command on its own SSH channel.
// It never touches the interactive PTY session of the terminal.
type sshCommandRunner interface {
	RunCommand(ctx context.Context, command string, stdout, stderr io.Writer) (int, error)
}

type sshStdinCommandRunner interface {
	RunCommandWithStdin(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
}

type sshCommandClient struct {
	client *ssh.Client
}

func (runner sshCommandClient) RunCommand(ctx context.Context, command string, stdout, stderr io.Writer) (int, error) {
	return runSSHCommandWithStdin(ctx, runner.client, command, nil, stdout, stderr)
}

func (runner sshCommandClient) RunCommandWithStdin(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	return runSSHCommandWithStdin(ctx, runner.client, command, stdin, stdout, stderr)
}

func (runner sshCommandClient) Close() error { return runner.client.Close() }

func (terminal *sshTerminal) RunCommand(ctx context.Context, command string, stdout, stderr io.Writer) (int, error) {
	return runSSHCommandWithStdin(ctx, terminal.client, command, nil, stdout, stderr)
}

func (terminal *sshTerminal) RunCommandWithStdin(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	return runSSHCommandWithStdin(ctx, terminal.client, command, stdin, stdout, stderr)
}

// runSSHCommand opens a separate exec channel on an authenticated client and
// returns the exact exit status. Cancelling ctx signals and closes only that
// channel; the client and any interactive shell stay open.
func runSSHCommand(ctx context.Context, client *ssh.Client, command string, stdout, stderr io.Writer) (int, error) {
	return runSSHCommandWithStdin(ctx, client, command, nil, stdout, stderr)
}

func runSSHCommandWithStdin(ctx context.Context, client *ssh.Client, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	session, err := client.NewSession()
	if err != nil {
		return -1, fmt.Errorf("open SSH exec channel: %w", err)
	}
	defer session.Close()
	if stdin != nil {
		session.Stdin = stdin
	}
	session.Stdout = stdout
	session.Stderr = stderr
	if err := session.Start(command); err != nil {
		return -1, fmt.Errorf("start SSH command: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- session.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = session.Signal(ssh.SIGKILL)
		_ = session.Close()
		<-done
		return -1, ctx.Err()
	}
	if err == nil {
		return 0, nil
	}
	var exitErr *ssh.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitStatus(), nil
	}
	var missing *ssh.ExitMissingError
	if errors.As(err, &missing) {
		return -1, ErrSSHExitStatusMissing
	}
	if ctx.Err() != nil {
		return -1, ctx.Err()
	}
	return -1, err
}

func dialSSHCommandClient(ctx context.Context, endpoint, username, password, authMode string) (sshCommandRunner, io.Closer, error) {
	if username == "" {
		return nil, nil, fmt.Errorf("SSH username is required")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil, fmt.Errorf("resolve SSH home: %w", err)
	}
	client, err := dialSSHClient(ctx, endpoint, username, password, authMode,
		[]string{filepath.Join(home, ".ssh", "known_hosts")},
		[]string{
			filepath.Join(home, ".ssh", "id_ed25519"),
			filepath.Join(home, ".ssh", "id_ecdsa"),
			filepath.Join(home, ".ssh", "id_rsa"),
		})
	if err != nil {
		return nil, nil, err
	}
	runner := sshCommandClient{client: client}
	return runner, runner, nil
}

// RunSSHCommand runs one non-interactive command on a bound SSH device over a
// separate exec channel. A connected terminal's authenticated client is reused
// so no second login happens; otherwise a short-lived client is dialed with
// the stored credential and the same known_hosts check, then closed. Errors
// never carry the password.
func (manager *Manager) RunSSHCommand(ctx context.Context, request ConnectRequest, command string, stdout, stderr io.Writer) (int, error) {
	return manager.RunSSHCommandWithStdin(ctx, request, command, nil, stdout, stderr)
}

// RunSSHCommandWithStdin runs one non-interactive command on a bound SSH device
// with optional streaming stdin over a separate exec channel. A connected
// terminal's authenticated client is reused; otherwise a short-lived client is
// dialed with the stored credential and the same known_hosts check, then closed.
func (manager *Manager) RunSSHCommandWithStdin(ctx context.Context, request ConnectRequest, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if request.Transport != domain.HardwareTransportNetwork || request.Group.Network.Protocol != domain.HardwareProtocolSSH {
		return -1, ErrSSHCommandUnavailable
	}
	_, endpoint, _, _, err := sessionTarget(request.Group, request.Transport)
	if err != nil {
		return -1, err
	}
	runOn := func(runner sshCommandRunner) (int, error) {
		if stdin != nil {
			if withStdin, ok := runner.(sshStdinCommandRunner); ok {
				return withStdin.RunCommandWithStdin(ctx, command, stdin, stdout, stderr)
			}
			return -1, ErrSSHCommandUnavailable
		}
		return runner.RunCommand(ctx, command, stdout, stderr)
	}
	key := attachmentKey(request.TaskID, request.HardwareID, request.Transport)
	manager.mu.Lock()
	session := manager.attachments[key]
	manager.mu.Unlock()
	if session != nil && session.isConnected() {
		if runner, ok := session.conn.(sshCommandRunner); ok {
			exitCode, err := runOn(runner)
			return exitCode, redactHardwareError(err, request.Password)
		}
	}
	dial := manager.dialSSHCommand
	if dial == nil {
		dial = dialSSHCommandClient
	}
	runner, closer, err := dial(ctx, endpoint, request.Group.Username, request.Password, normalizeSSHAuth(request.Group.Network.SSHAuth))
	if err != nil {
		return -1, fmt.Errorf("connect %s: %w", endpoint, redactHardwareError(err, request.Password))
	}
	defer closer.Close()
	exitCode, err := runOn(runner)
	return exitCode, redactHardwareError(err, request.Password)
}

// RedactSecretText masks every occurrence of secret in value.
func RedactSecretText(value, secret string) string {
	return redactSecretText(value, secret)
}

// ShellQuote quotes one argument for a POSIX-style remote shell.
func ShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
