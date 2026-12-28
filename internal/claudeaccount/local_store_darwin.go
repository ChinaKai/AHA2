//go:build darwin

package claudeaccount

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"time"
)

func newDefaultLocalStore(home func() (string, error)) localCredentialStore {
	return &keychainDualStore{
		keychain: &securityKeychain{},
		file:     newFileLocalStore(home),
	}
}

type securityKeychain struct{}

func (s *securityKeychain) serviceName() string {
	return macKeychainServiceName(os.Getenv("CLAUDE_CONFIG_DIR"))
}

func (s *securityKeychain) accountName() string {
	if current, err := user.Current(); err == nil && strings.TrimSpace(current.Username) != "" {
		return strings.TrimSpace(current.Username)
	}
	if u := strings.TrimSpace(os.Getenv("USER")); u != "" {
		return u
	}
	return "claude"
}

func (s *securityKeychain) Read() (data []byte, exists bool, available bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-s", s.serviceName(), "-w")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if runErr := cmd.Run(); runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) && exitErr.ExitCode() == 44 {
			// Item does not exist, but Keychain itself is reachable.
			return nil, false, true, nil
		}
		// Locked or inaccessible Keychain.
		return nil, false, false, runErr
	}
	out := bytes.TrimRight(stdout.Bytes(), "\r\n")
	if len(out) == 0 {
		return nil, false, true, nil
	}
	if len(out) > MaxCredentialBytes {
		return nil, true, true, ErrLocalWrite
	}
	return out, true, true, nil
}

// Write uses `security -i` over stdin with hex encoding (-X) so the secret
// never appears in argv / ps output and never trips shell escaping.
func (s *securityKeychain) Write(data []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/security", "-i")
	cmd.Stdin = strings.NewReader(formatSecurityKeychainWriteCommand(s.serviceName(), s.accountName(), data))
	return cmd.Run()
}

func (s *securityKeychain) Delete() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/security", "delete-generic-password", "-s", s.serviceName())
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 44 {
			return nil
		}
		return err
	}
	return nil
}
