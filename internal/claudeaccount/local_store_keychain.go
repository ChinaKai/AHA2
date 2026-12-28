package claudeaccount

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

const macKeychainServiceBase = "Claude Code-credentials"

type localCredSnapshot struct {
	PrimaryData   []byte
	PrimaryExists bool
	PrimaryErr    error

	HasKeychain       bool
	KeychainData      []byte
	KeychainExists    bool
	KeychainAvailable bool
	KeychainErr       error

	FileData   []byte
	FileExists bool
	FileErr    error
}

type localCredentialStore interface {
	StoreKind() string
	SnapshotCredentials() localCredSnapshot
	WriteCredentials(snap localCredSnapshot, nextData []byte) error
	VerifyCredentialsWritten(snap localCredSnapshot, check func([]byte) bool) bool
	RollbackCredentials(snap localCredSnapshot) bool
	ReadConfig() ([]byte, bool, error)
	WriteConfig([]byte) error
	RemoveConfig() error
}

type fileLocalStore struct {
	home func() (string, error)
}

func newFileLocalStore(home func() (string, error)) *fileLocalStore {
	return &fileLocalStore{home: home}
}

func (s *fileLocalStore) StoreKind() string { return "file" }

func (s *fileLocalStore) paths() (credPath, configPath string, err error) {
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

func (s *fileLocalStore) readFileCredentials() ([]byte, bool, error) {
	credPath, _, err := s.paths()
	if err != nil {
		return nil, false, err
	}
	return readBoundedRegularFile(credPath, MaxCredentialBytes)
}

func (s *fileLocalStore) writeFileCredentials(data []byte) error {
	credPath, _, err := s.paths()
	if err != nil {
		return err
	}
	return workspace.WriteFileAtomic(credPath, data, 0o600)
}

func (s *fileLocalStore) removeFileCredentials() error {
	credPath, _, err := s.paths()
	if err != nil {
		return err
	}
	return workspace.RemoveFileIfRegular(credPath)
}

func (s *fileLocalStore) SnapshotCredentials() localCredSnapshot {
	data, exists, err := s.readFileCredentials()
	return localCredSnapshot{
		PrimaryData:   bytes.Clone(data),
		PrimaryExists: exists,
		PrimaryErr:    err,
		FileData:      bytes.Clone(data),
		FileExists:    exists,
		FileErr:       err,
	}
}

func (s *fileLocalStore) WriteCredentials(_ localCredSnapshot, nextData []byte) error {
	return s.writeFileCredentials(nextData)
}

func (s *fileLocalStore) VerifyCredentialsWritten(_ localCredSnapshot, check func([]byte) bool) bool {
	data, exists, err := s.readFileCredentials()
	return err == nil && exists && check(data)
}

func (s *fileLocalStore) RollbackCredentials(snap localCredSnapshot) bool {
	if snap.FileExists {
		_ = s.writeFileCredentials(snap.FileData)
	} else {
		_ = s.removeFileCredentials()
	}
	got, exists, err := s.readFileCredentials()
	if err != nil {
		return false
	}
	if snap.FileExists {
		return exists && bytes.Equal(got, snap.FileData)
	}
	return !exists
}

func (s *fileLocalStore) ReadConfig() ([]byte, bool, error) {
	_, configPath, err := s.paths()
	if err != nil {
		return nil, false, err
	}
	return readBoundedRegularFile(configPath, maxClaudeConfigBytes)
}

func (s *fileLocalStore) WriteConfig(data []byte) error {
	_, configPath, err := s.paths()
	if err != nil {
		return err
	}
	return workspace.WriteFileAtomic(configPath, data, 0o600)
}

func (s *fileLocalStore) RemoveConfig() error {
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

// keychainClient abstracts macOS Keychain operations so the dual-store snapshot,
// error propagation, and independent rollback logic can be unit-tested across
// all platforms without touching a real OS keychain.
type keychainClient interface {
	Read() (data []byte, exists bool, available bool, err error)
	Write(data []byte) error
	Delete() error
}

type keychainDualStore struct {
	keychain keychainClient
	file     *fileLocalStore
}

func (s *keychainDualStore) StoreKind() string { return "keychain" }

// SnapshotCredentials captures Keychain and fallback .credentials.json
// independently so differing contents can be preserved and rolled back
// separately.
func (s *keychainDualStore) SnapshotCredentials() localCredSnapshot {
	kcData, kcExists, kcAvail, kcErr := s.keychain.Read()
	fData, fExists, fErr := s.file.readFileCredentials()
	snap := localCredSnapshot{
		HasKeychain:       true,
		KeychainData:      bytes.Clone(kcData),
		KeychainExists:    kcExists,
		KeychainAvailable: kcAvail,
		KeychainErr:       kcErr,
		FileData:          bytes.Clone(fData),
		FileExists:        fExists,
		FileErr:           fErr,
	}
	switch {
	case kcExists:
		snap.PrimaryData = bytes.Clone(kcData)
		snap.PrimaryExists = true
		snap.PrimaryErr = kcErr
	case kcAvail && kcErr != nil:
		snap.PrimaryExists = true
		snap.PrimaryErr = kcErr
	default:
		snap.PrimaryData = bytes.Clone(fData)
		snap.PrimaryExists = fExists
		snap.PrimaryErr = fErr
	}
	return snap
}

// WriteCredentials updates Keychain (when available) and also synchronizes any
// existing fallback .credentials.json file without swallowing file write errors.
func (s *keychainDualStore) WriteCredentials(snap localCredSnapshot, nextData []byte) error {
	if snap.KeychainAvailable {
		if err := s.keychain.Write(nextData); err != nil {
			return err
		}
		if snap.FileExists {
			if err := s.file.writeFileCredentials(nextData); err != nil {
				return err
			}
		}
		return nil
	}
	// Keychain unavailable (e.g. headless SSH): fall back to .credentials.json.
	return s.file.writeFileCredentials(nextData)
}

func (s *keychainDualStore) VerifyCredentialsWritten(snap localCredSnapshot, check func([]byte) bool) bool {
	if snap.KeychainAvailable {
		kcData, kcExists, kcAvail, kcErr := s.keychain.Read()
		if !kcAvail || kcErr != nil || !kcExists || !check(kcData) {
			return false
		}
		if snap.FileExists {
			fData, fExists, fErr := s.file.readFileCredentials()
			if fErr != nil || !fExists || !check(fData) {
				return false
			}
		}
		return true
	}
	fData, fExists, fErr := s.file.readFileCredentials()
	return fErr == nil && fExists && check(fData)
}

// RollbackCredentials restores Keychain and .credentials.json independently to
// their exact pre-switch existence and byte contents and verifies both.
func (s *keychainDualStore) RollbackCredentials(snap localCredSnapshot) bool {
	kcOK := true
	if snap.KeychainAvailable {
		if snap.KeychainExists {
			_ = s.keychain.Write(snap.KeychainData)
			got, exists, avail, err := s.keychain.Read()
			kcOK = avail && err == nil && exists && bytes.Equal(got, snap.KeychainData)
		} else {
			_ = s.keychain.Delete()
			_, exists, avail, err := s.keychain.Read()
			kcOK = avail && err == nil && !exists
		}
	}
	fileOK := s.file.RollbackCredentials(snap)
	return kcOK && fileOK
}

func (s *keychainDualStore) ReadConfig() ([]byte, bool, error) { return s.file.ReadConfig() }
func (s *keychainDualStore) WriteConfig(data []byte) error      { return s.file.WriteConfig(data) }
func (s *keychainDualStore) RemoveConfig() error                { return s.file.RemoveConfig() }

func macKeychainServiceName(configDir string) string {
	if custom := strings.TrimSpace(configDir); custom != "" {
		sum := sha256.Sum256([]byte(filepath.Clean(custom)))
		return macKeychainServiceBase + "-" + hex.EncodeToString(sum[:])[:8]
	}
	return macKeychainServiceBase
}

func formatSecurityKeychainWriteCommand(service, account string, data []byte) string {
	cleanService := strings.ReplaceAll(strings.ReplaceAll(service, `"`, ""), "\n", "")
	cleanAccount := strings.ReplaceAll(strings.ReplaceAll(account, `"`, ""), "\n", "")
	return fmt.Sprintf("add-generic-password -U -s \"%s\" -a \"%s\" -X %s\n", cleanService, cleanAccount, hex.EncodeToString(data))
}
