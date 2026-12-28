//go:build !darwin

package claudeaccount

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

type defaultLocalStore struct {
	home func() (string, error)
}

func newDefaultLocalStore(home func() (string, error)) localCredentialStore {
	return &defaultLocalStore{home: home}
}

func (s *defaultLocalStore) StoreKind() string { return "file" }

func (s *defaultLocalStore) paths() (credPath, configPath string, err error) {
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

func (s *defaultLocalStore) ReadCredentials() ([]byte, bool, error) {
	credPath, _, err := s.paths()
	if err != nil {
		return nil, false, err
	}
	return readBoundedRegularFile(credPath, MaxCredentialBytes)
}

func (s *defaultLocalStore) WriteCredentials(data []byte) error {
	credPath, _, err := s.paths()
	if err != nil {
		return err
	}
	return workspace.WriteFileAtomic(credPath, data, 0o600)
}

func (s *defaultLocalStore) RemoveCredentials() error {
	credPath, _, err := s.paths()
	if err != nil {
		return err
	}
	return workspace.RemoveFileIfRegular(credPath)
}

func (s *defaultLocalStore) ReadConfig() ([]byte, bool, error) {
	_, configPath, err := s.paths()
	if err != nil {
		return nil, false, err
	}
	return readBoundedRegularFile(configPath, maxClaudeConfigBytes)
}

func (s *defaultLocalStore) WriteConfig(data []byte) error {
	_, configPath, err := s.paths()
	if err != nil {
		return err
	}
	return workspace.WriteFileAtomic(configPath, data, 0o600)
}

func (s *defaultLocalStore) RemoveConfig() error {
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
