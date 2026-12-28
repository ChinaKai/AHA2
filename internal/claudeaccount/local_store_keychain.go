package claudeaccount

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

// HasReadError returns true if any existing credential store failed to read
// (e.g., oversized > MaxCredentialBytes, symlink, permission error, IO error).
// Unavailability of Keychain itself when no Keychain entry was observed is
// allowed to fall back to the file store.
func (s localCredSnapshot) HasReadError() bool {
	if s.PrimaryExists && s.PrimaryErr != nil {
		return true
	}
	if s.KeychainExists && s.KeychainErr != nil {
		return true
	}
	if s.FileExists && s.FileErr != nil {
		return true
	}
	return false
}

// claudeWritePlan holds independently merged JSON payloads and preserved keys
// for each target store so Keychain and .credentials.json each keep their own
// distinct unrelated fields (e.g. mcpOAuth).
type claudeWritePlan struct {
	WriteKeychain     bool
	KeychainData      []byte
	KeychainPreserved map[string]json.RawMessage

	WriteFile     bool
	FileData      []byte
	FilePreserved map[string]json.RawMessage
}

type localCredentialStore interface {
	StoreKind() string
	SnapshotCredentials() localCredSnapshot
	WriteCredentials(snap localCredSnapshot, plan claudeWritePlan) error
	VerifyCredentialsWritten(snap localCredSnapshot, plan claudeWritePlan, check func(raw []byte, preserved map[string]json.RawMessage) bool) bool
	RollbackCredentials(snap localCredSnapshot, plan claudeWritePlan, allowExternalGuard func(current []byte) bool) (restored bool, externalChanged bool)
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

func (s *fileLocalStore) WriteCredentials(_ localCredSnapshot, plan claudeWritePlan) error {
	if !plan.WriteFile {
		return nil
	}
	return s.writeFileCredentials(plan.FileData)
}

func (s *fileLocalStore) VerifyCredentialsWritten(_ localCredSnapshot, plan claudeWritePlan, check func([]byte, map[string]json.RawMessage) bool) bool {
	if !plan.WriteFile {
		return true
	}
	data, exists, err := s.readFileCredentials()
	return err == nil && exists && check(data, plan.FilePreserved)
}

func (s *fileLocalStore) RollbackCredentials(snap localCredSnapshot, plan claudeWritePlan, isExternalSwitch func([]byte) bool) (bool, bool) {
	if !plan.WriteFile {
		return true, false
	}
	// Never overwrite a file whose original bytes were not safely backed up.
	if snap.FileExists && (snap.FileErr != nil || len(snap.FileData) == 0) {
		return false, false
	}
	cur, curExists, curErr := s.readFileCredentials()
	if curErr == nil {
		if snap.FileExists && curExists && bytes.Equal(cur, snap.FileData) {
			return true, false
		}
		if !snap.FileExists && !curExists {
			return true, false
		}
		if curExists && !bytes.Equal(cur, plan.FileData) && isExternalSwitch != nil && isExternalSwitch(cur) {
			return false, true
		}
	}
	if snap.FileExists {
		_ = s.writeFileCredentials(snap.FileData)
	} else {
		_ = s.removeFileCredentials()
	}
	got, exists, err := s.readFileCredentials()
	if err != nil {
		return false, false
	}
	if snap.FileExists {
		return exists && bytes.Equal(got, snap.FileData), false
	}
	return !exists, false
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
// independent merge, error propagation, and independent rollback logic can be
// unit-tested across all platforms without touching a real OS keychain.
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
// independently so differing contents can be validated, merged, and rolled
// back separately without losing either store's unrelated fields.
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

// WriteCredentials updates Keychain (when planned) and synchronizes any
// existing fallback .credentials.json with its own independently merged payload
// without swallowing errors.
func (s *keychainDualStore) WriteCredentials(_ localCredSnapshot, plan claudeWritePlan) error {
	if plan.WriteKeychain {
		if err := s.keychain.Write(plan.KeychainData); err != nil {
			return err
		}
	}
	if plan.WriteFile {
		if err := s.file.writeFileCredentials(plan.FileData); err != nil {
			return err
		}
	}
	return nil
}

func (s *keychainDualStore) VerifyCredentialsWritten(_ localCredSnapshot, plan claudeWritePlan, check func([]byte, map[string]json.RawMessage) bool) bool {
	if plan.WriteKeychain {
		kcData, kcExists, kcAvail, kcErr := s.keychain.Read()
		if !kcAvail || kcErr != nil || !kcExists || !check(kcData, plan.KeychainPreserved) {
			return false
		}
	}
	if plan.WriteFile {
		fData, fExists, fErr := s.file.readFileCredentials()
		if fErr != nil || !fExists || !check(fData, plan.FilePreserved) {
			return false
		}
	}
	return true
}

// RollbackCredentials restores Keychain and .credentials.json independently to
// their exact pre-switch existence and byte contents, refusing to overwrite
// unread/unbacked-up files or externally switched logins.
func (s *keychainDualStore) RollbackCredentials(snap localCredSnapshot, plan claudeWritePlan, isExternalSwitch func([]byte) bool) (bool, bool) {
	kcOK := true
	kcExternal := false
	if plan.WriteKeychain && snap.KeychainAvailable {
		if snap.KeychainExists && (snap.KeychainErr != nil || len(snap.KeychainData) == 0) {
			kcOK = false
		} else {
			curKC, curKCExists, curKCAvail, curKCErr := s.keychain.Read()
			skipKC := false
			if curKCAvail && curKCErr == nil {
				if snap.KeychainExists && curKCExists && bytes.Equal(curKC, snap.KeychainData) {
					skipKC = true
				} else if !snap.KeychainExists && !curKCExists {
					skipKC = true
				} else if curKCExists && !bytes.Equal(curKC, plan.KeychainData) && isExternalSwitch != nil && isExternalSwitch(curKC) {
					kcOK = false
					kcExternal = true
					skipKC = true
				}
			}
			if !skipKC {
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
		}
	}
	if kcExternal {
		return false, true
	}
	fileOK, fileExternal := s.file.RollbackCredentials(snap, plan, isExternalSwitch)
	if fileExternal {
		return false, true
	}
	return kcOK && fileOK, false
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
