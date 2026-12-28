//go:build darwin

package claudeaccount

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

const macKeychainServiceBase = "Claude Code-credentials"

type darwinLocalStore struct {
	home func() (string, error)
}

func newDefaultLocalStore(home func() (string, error)) localCredentialStore {
	return &darwinLocalStore{home: home}
}

func (s *darwinLocalStore) StoreKind() string { return "keychain" }

func (s *darwinLocalStore) serviceName() string {
	if custom := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); custom != "" {
		sum := sha256.Sum256([]byte(filepath.Clean(custom)))
		return macKeychainServiceBase + "-" + hex.EncodeToString(sum[:])[:8]
	}
	return macKeychainServiceBase
}

func (s *darwinLocalStore) accountName() string {
	if current, err := user.Current(); err == nil && strings.TrimSpace(current.Username) != "" {
		return strings.TrimSpace(current.Username)
	}
	if u := strings.TrimSpace(os.Getenv("USER")); u != "" {
		return u
	}
	return "claude"
}

func (s *darwinLocalStore) paths() (credPath, configPath string, err error) {
	if custom := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); custom != "" {
		dir := filepath.Clean(custom)
		return filepath.Join(dir, credentialName), filepath.Join(dir, ".claude.json"), nil
	}
	homeFn := s.home
	if homeFn == nil {
		homeFn = os.UserHomeDir
	}
	home, err := homeFn()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", "", ErrLocalUnavailable
	}
	return filepath.Join(home, ".claude", credentialName), filepath.Join(home, ".claude.json"), nil
}

func (s *darwinLocalStore) ReadCredentials() ([]byte, bool, error) {
	if data, exists, err := s.readKeychain(); err == nil && exists {
		return data, true, nil
	}
	credPath, _, err := s.paths()
	if err != nil {
		return nil, false, err
	}
	return readBoundedRegularFile(credPath, MaxCredentialBytes)
}

func (s *darwinLocalStore) WriteCredentials(data []byte) error {
	if err := s.writeKeychain(data); err == nil {
		// If a fallback credentials file also exists, update it so no stale
		// copy lingers if Keychain is later unavailable.
		if credPath, _, pathErr := s.paths(); pathErr == nil {
			if info, statErr := os.Lstat(credPath); statErr == nil && info.Mode().IsRegular() {
				_ = workspace.WriteFileAtomic(credPath, data, 0o600)
			}
		}
		return nil
	}
	// Fallback to .credentials.json when Keychain is unavailable (e.g. headless SSH).
	credPath, _, err := s.paths()
	if err != nil {
		return err
	}
	return workspace.WriteFileAtomic(credPath, data, 0o600)
}

func (s *darwinLocalStore) RemoveCredentials() error {
	_ = s.deleteKeychain()
	credPath, _, err := s.paths()
	if err != nil {
		return err
	}
	return workspace.RemoveFileIfRegular(credPath)
}

func (s *darwinLocalStore) readKeychain() ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-s", s.serviceName(), "-w")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 44 {
			return nil, false, nil
		}
		return nil, false, err
	}
	out := bytes.TrimRight(stdout.Bytes(), "\r\n")
	if len(out) == 0 {
		return nil, false, nil
	}
	if len(out) > MaxCredentialBytes {
		return nil, true, ErrLocalWrite
	}
	return out, true, nil
}

// writeKeychain uses `security -i` over stdin with hex encoding (-X) so the
// secret never appears in argv / ps output and never trips shell escaping.
func (s *darwinLocalStore) writeKeychain(data []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	service := strings.ReplaceAll(s.serviceName(), `"`, "")
	account := strings.ReplaceAll(s.accountName(), `"`, "")
	hexPayload := hex.EncodeToString(data)
	cmd := exec.CommandContext(ctx, "/usr/bin/security", "-i")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -U -s \"%s\" -a \"%s\" -X %s\n", service, account, hexPayload))
	return cmd.Run()
}

func (s *darwinLocalStore) deleteKeychain() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/security", "delete-generic-password", "-s", s.serviceName())
	return cmd.Run()
}

func (s *darwinLocalStore) ReadConfig() ([]byte, bool, error) {
	_, configPath, err := s.paths()
	if err != nil {
		return nil, false, err
	}
	return readBoundedRegularFile(configPath, maxClaudeConfigBytes)
}

func (s *darwinLocalStore) WriteConfig(data []byte) error {
	_, configPath, err := s.paths()
	if err != nil {
		return err
	}
	return workspace.WriteFileAtomic(configPath, data, 0o600)
}

func (s *darwinLocalStore) RemoveConfig() error {
	_, configPath, err := s.paths()
	if err != nil {
		return err
	}
	return workspace.RemoveFileIfRegular(configPath)
}

func readBoundedRegularFile(path string, limit int64) ([]byte, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, true, ErrLocalWrite
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, true, err
	}
	if int64(len(data)) > limit {
		return nil, true, ErrLocalWrite
	}
	return data, true, nil
}
