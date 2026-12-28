package codexaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

const maxCodexLocalBytes = 1 << 20

var (
	ErrLocalSwitchBusy                 = errors.New("a local Codex login switch is already in progress")
	ErrLocalStoreUnsupported           = errors.New("Codex config.toml uses a non-file credential store; set cli_auth_credentials_store = \"file\" to switch the local login")
	ErrLocalSwitchTarget               = errors.New("the selected Codex account or its credential is unavailable")
	ErrLocalSwitchIncompleteCredential = errors.New("the selected Codex account does not contain a complete ChatGPT OAuth credential for local CLI writeback")
	ErrLocalWrite                      = errors.New("could not write the local Codex login; the original login was verified")
	ErrLocalVerify                     = errors.New("the new local Codex login could not be verified; the original login was restored")
	ErrLocalRollback                   = errors.New("critical: could not verify restoration of the original local Codex login; check ~/.codex/auth.json on the AHA host")
)

type LocalLoginStatus struct {
	State       string `json:"state"`
	AccountID   string `json:"account_id,omitempty"`
	Email       string `json:"email,omitempty"`
	Scope       string `json:"scope,omitempty"`
	Store       string `json:"store"`
	Switchable  bool   `json:"switchable"`
	Reason      string `json:"reason,omitempty"`
	Fingerprint string `json:"fingerprint"`
}

type LocalSwitchResult struct {
	AccountID  string           `json:"account_id"`
	LocalLogin LocalLoginStatus `json:"local_login"`
	SwitchedAt *time.Time       `json:"switched_at"`
}

func (m *Manager) switchNow() time.Time {
	if m.clock != nil {
		return m.clock().UTC()
	}
	return time.Now().UTC()
}

func (m *Manager) switchTokenSigner() *workspace.SwitchTokenSigner {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.switchSigner == nil {
		m.switchSigner = workspace.NewSwitchTokenSigner()
	}
	return m.switchSigner
}

func (m *Manager) switchTokenTTL() time.Duration {
	if m.switchTTL > 0 {
		return m.switchTTL
	}
	return workspace.DefaultSwitchConfirmationTTL
}

func (m *Manager) localDir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("CODEX_HOME")); dir != "" {
		return filepath.Clean(dir), nil
	}
	homeFn := m.home
	if homeFn == nil {
		homeFn = os.UserHomeDir
	}
	home, err := homeFn()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", ErrLocalWrite
	}
	return filepath.Join(home, ".codex"), nil
}

// parseCodexCredentialsStore reads top-level cli_auth_credentials_store from
// config.toml. Absent or "file" means Codex CLI reads auth.json directly.
// Any other value ("keyring", "auto", "ephemeral", etc.) can shadow auth.json
// or ignore file writes, so AHA refuses rather than silently failing.
func parseCodexCredentialsStore(dir string) (store string, supported bool, reason string) {
	path := filepath.Join(dir, "config.toml")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "file", true, ""
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxCodexLocalBytes {
		return "unknown", false, "codex_local_config_unreadable"
	}
	data, err := readRegularBounded(path, maxCodexLocalBytes)
	if err != nil {
		return "unknown", false, "codex_local_config_unreadable"
	}
	mode := extractTOMLTopLevelString(string(data), "cli_auth_credentials_store")
	if mode == "" || mode == "file" {
		return "file", true, ""
	}
	return mode, false, "codex_local_store_unsupported"
}

func extractTOMLTopLevelString(content, targetKey string) string {
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			break
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		if key != targetKey {
			continue
		}
		val := strings.TrimSpace(line[eq+1:])
		if len(val) == 0 {
			return ""
		}
		if val[0] == '"' || val[0] == '\'' {
			quote := val[0]
			end := strings.IndexByte(val[1:], quote)
			if end >= 0 {
				return strings.ToLower(strings.TrimSpace(val[1 : 1+end]))
			}
			return "unknown"
		}
		if hash := strings.IndexByte(val, '#'); hash >= 0 {
			val = strings.TrimSpace(val[:hash])
		}
		return strings.ToLower(strings.TrimSpace(val))
	}
	return ""
}

func readRegularBounded(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, ErrLocalWrite
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, ErrLocalWrite
	}
	return data, nil
}

func (m *Manager) readLocalAuthFile(path string) (data []byte, exists bool, err error) {
	if m.localReadFile != nil {
		return m.localReadFile(path)
	}
	data, err = readRegularBounded(path, maxCodexLocalBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	return data, true, nil
}

func (m *Manager) writeLocalAuthFile(path string, data []byte) error {
	if m.localWriteFile != nil {
		return m.localWriteFile(path, data, 0o600)
	}
	return workspace.WriteFileAtomic(path, data, 0o600)
}

func (m *Manager) removeLocalAuthFile(path string) error {
	if m.localRemoveFile != nil {
		return m.localRemoveFile(path)
	}
	return workspace.RemoveFileIfRegular(path)
}

func parseLocalAuthBytes(data []byte) (accountCredentials, string, bool) {
	c, err := parseAccountCredentials(data)
	if err != nil || c.AccountID == "" {
		return accountCredentials{}, "", false
	}
	if mode := stringClaim(c.Raw, "auth_mode"); (mode != "" && mode != "chatgpt") || stringClaim(c.Raw, "OPENAI_API_KEY") != "" {
		return accountCredentials{}, "", false
	}
	meta, err := parseAuthObject(c.Raw)
	if err != nil || meta.AccountID != c.AccountID || meta.Email == "" {
		return accountCredentials{}, "", false
	}
	claims := jwtClaims(c.AccessToken)
	auth, _ := claims["https://api.openai.com/auth"].(map[string]any)
	if id := stringClaim(auth, "chatgpt_account_id", "account_id"); id != "" && id != c.AccountID {
		return accountCredentials{}, "", false
	}
	if email := stringClaim(claims, "email"); email != "" && !strings.EqualFold(email, meta.Email) {
		return accountCredentials{}, "", false
	}
	return c, meta.Email, true
}

func (m *Manager) LocalStatus(items []domain.CodexAccount) LocalLoginStatus {
	dir, err := m.localDir()
	if err != nil {
		return LocalLoginStatus{
			State:       "unsupported",
			Store:       "unknown",
			Switchable:  false,
			Reason:      "codex_local_home_unavailable",
			Fingerprint: workspace.LocalStateFingerprint([]byte("unsupported")),
		}
	}
	storeMode, supported, reason := parseCodexCredentialsStore(dir)
	authPath := filepath.Join(dir, "auth.json")
	raw, exists, readErr := m.readLocalAuthFile(authPath)
	status := LocalLoginStatus{
		Store:      storeMode,
		Switchable: supported,
		Reason:     reason,
	}
	if !supported {
		status.State = "unsupported"
		status.Fingerprint = workspace.LocalStateFingerprint([]byte(storeMode), []byte(status.State), raw)
		return status
	}
	if !exists {
		status.State = "none"
		status.Fingerprint = workspace.LocalStateFingerprint([]byte(storeMode), []byte("none"))
		return status
	}
	if readErr != nil {
		status.State = "unknown"
		status.Fingerprint = workspace.LocalStateFingerprint([]byte(storeMode), []byte("unreadable"))
		return status
	}
	creds, email, ok := parseLocalAuthBytes(raw)
	if !ok {
		status.State = "unknown"
		status.Fingerprint = workspace.LocalStateFingerprint([]byte(storeMode), []byte("unknown"), raw)
		return status
	}
	var matchedID string
	ambiguous := false
	for _, item := range items {
		if matchesLocal(item, creds, email) {
			if matchedID != "" {
				ambiguous = true
				break
			}
			matchedID = item.ID
		}
	}
	switch {
	case ambiguous:
		status.State = "unknown"
	case matchedID != "":
		status.State = "matched"
		status.AccountID = matchedID
		status.Email = email
		status.Scope = creds.AccountID
	default:
		status.State = "unmanaged"
		status.Email = email
		status.Scope = creds.AccountID
	}
	status.Fingerprint = workspace.LocalStateFingerprint([]byte(storeMode), []byte(status.State), []byte(status.AccountID), raw)
	return status
}

func (m *Manager) IssueSwitchConfirmation(items []domain.CodexAccount) (LocalLoginStatus, workspace.HostRuntimeInfo, string, time.Time) {
	status := m.LocalStatus(items)
	info := workspace.CurrentHostRuntimeInfo()
	token, expiresAt := m.switchTokenSigner().Issue("codex", info, status.State, status.AccountID, status.Fingerprint, m.switchNow(), m.switchTokenTTL())
	return status, info, token, expiresAt
}

// SwitchLocal writes the selected AHA managed Codex account's credential back
// to the AHA server user's default Codex CLI location (reverse of ImportLocal).
// It never launches a browser, never requires re-login, and never terminates
// running tasks.
func (m *Manager) SwitchLocal(ctx context.Context, targetID string, confirmed workspace.LocalSwitchConfirmation) (LocalSwitchResult, error) {
	if !m.localSwitchMu.TryLock() {
		return LocalSwitchResult{}, ErrLocalSwitchBusy
	}
	defer m.localSwitchMu.Unlock()

	if err := ctx.Err(); err != nil {
		return LocalSwitchResult{}, err
	}
	info := workspace.CurrentHostRuntimeInfo()
	if !confirmed.Confirmed || info.Host == "" || confirmed.Host != info.Host ||
		confirmed.HostOS != info.OS || confirmed.HostUser != info.User ||
		strings.TrimSpace(confirmed.Email) == "" || strings.TrimSpace(confirmed.Scope) == "" ||
		strings.TrimSpace(confirmed.SwitchToken) == "" {
		return LocalSwitchResult{}, workspace.ErrSwitchConfirmationInvalid
	}

	items, err := m.List(ctx)
	if err != nil {
		return LocalSwitchResult{}, err
	}
	beforeStatus := m.LocalStatus(items)
	if !beforeStatus.Switchable {
		return LocalSwitchResult{}, ErrLocalStoreUnsupported
	}
	verified, err := m.switchTokenSigner().Verify(
		confirmed.SwitchToken, "codex", info, beforeStatus.State, beforeStatus.Fingerprint, m.switchNow(),
	)
	if err != nil {
		return LocalSwitchResult{}, err
	}
	if confirmed.LocalState != "" && confirmed.LocalState != beforeStatus.State {
		return LocalSwitchResult{}, workspace.ErrSwitchLocalStateChanged
	}

	target, err := m.store.CodexAccount(ctx, targetID)
	if err != nil || !target.CredentialConfigured || target.AccountID == "" || target.Email == "" ||
		!strings.EqualFold(target.Email, confirmed.Email) || target.AccountID != confirmed.Scope {
		return LocalSwitchResult{}, ErrLocalSwitchTarget
	}
	targetBytes, err := m.prepareTargetAuthJSON(target)
	if err != nil {
		return LocalSwitchResult{}, err
	}

	if !m.switchTokenSigner().Consume(verified.Nonce, verified.ExpiresAt, m.switchNow()) {
		return LocalSwitchResult{}, workspace.ErrSwitchConfirmationExpired
	}

	dir, err := m.localDir()
	if err != nil {
		return LocalSwitchResult{}, ErrLocalWrite
	}
	authPath := filepath.Join(dir, "auth.json")
	originalBytes, hadOriginal, readErr := m.readLocalAuthFile(authPath)
	if hadOriginal && readErr != nil {
		// Reject symlinks or unreadable special files before touching anything.
		if info, statErr := os.Lstat(authPath); statErr == nil && !info.Mode().IsRegular() {
			return LocalSwitchResult{}, ErrLocalWrite
		}
		return LocalSwitchResult{}, ErrLocalWrite
	}

	// Best-effort non-blocking sync of current local A back to AHA if A is a
	// different managed account and local has a strictly newer token. Never
	// blocks or fails user-confirmed switching when A is absent, unknown or busy.
	if beforeStatus.State == "matched" && beforeStatus.AccountID != "" && beforeStatus.AccountID != target.ID && hadOriginal {
		m.trySyncLocalSourceBack(ctx, beforeStatus.AccountID, originalBytes)
	}

	// If local is already exact target B, verify and return idempotently.
	if beforeStatus.State == "matched" && beforeStatus.AccountID == target.ID && bytes.Equal(bytes.TrimSpace(originalBytes), bytes.TrimSpace(targetBytes)) {
		return LocalSwitchResult{
			AccountID:  target.ID,
			LocalLogin: beforeStatus,
			SwitchedAt: nil,
		}, nil
	}

	if err := ctx.Err(); err != nil {
		return LocalSwitchResult{}, err
	}

	if err := m.replaceLocalAuth(authPath, bytes.Clone(originalBytes), hadOriginal, targetBytes, target, items); err != nil {
		return LocalSwitchResult{}, err
	}

	afterStatus := m.LocalStatus(items)
	now := m.switchNow()
	return LocalSwitchResult{
		AccountID:  target.ID,
		LocalLogin: afterStatus,
		SwitchedAt: &now,
	}, nil
}

func (m *Manager) prepareTargetAuthJSON(target domain.CodexAccount) ([]byte, error) {
	version := m.secrets.Revision(target.CredentialRef)
	raw, ok := m.secrets.Get(target.CredentialRef)
	if !ok || strings.TrimSpace(raw) == "" || m.secrets.Revision(target.CredentialRef) != version {
		return nil, ErrLocalSwitchTarget
	}
	if len(raw) > maxCodexLocalBytes {
		return nil, ErrLocalSwitchIncompleteCredential
	}
	meta, err := parseAuth([]byte(raw))
	if err != nil || !matchesProfile(target, meta) {
		return nil, ErrLocalSwitchIncompleteCredential
	}
	// Ensure normalized ChatGPT OAuth fields so standalone codex CLI uses
	// ChatGPT login rather than an API key fallback.
	out := make(map[string]any, len(meta.Raw)+2)
	for k, v := range meta.Raw {
		out[k] = v
	}
	out["auth_mode"] = "chatgpt"
	out["OPENAI_API_KEY"] = nil
	encoded, err := json.Marshal(out)
	if err != nil || len(encoded) > maxCodexLocalBytes {
		return nil, ErrLocalSwitchIncompleteCredential
	}
	if _, email, ok := parseLocalAuthBytes(encoded); !ok || !strings.EqualFold(email, target.Email) {
		return nil, ErrLocalSwitchIncompleteCredential
	}
	return encoded, nil
}

func (m *Manager) trySyncLocalSourceBack(ctx context.Context, sourceID string, localBytes []byte) {
	lock := m.accountMutex(sourceID)
	if !lock.TryLock() {
		return
	}
	defer lock.Unlock()
	source, err := m.store.CodexAccount(ctx, sourceID)
	if err != nil || !source.CredentialConfigured {
		return
	}
	localMeta, err := parseAuth(localBytes)
	if err != nil || !matchesProfile(source, localMeta) {
		return
	}
	localCreds, err := parseAccountCredentials(localBytes)
	if err != nil || strings.TrimSpace(localCreds.RefreshToken) == "" {
		return
	}
	version := m.secrets.Revision(source.CredentialRef)
	storedRaw, ok := m.secrets.Get(source.CredentialRef)
	if !ok || m.secrets.Revision(source.CredentialRef) != version {
		return
	}
	storedMeta, err := parseAuth([]byte(storedRaw))
	if err != nil || !matchesProfile(source, storedMeta) {
		return
	}
	if !isCodexAuthStrictlyNewer(localMeta.Raw, storedMeta.Raw) {
		return
	}
	normalized, err := json.Marshal(localMeta.Raw)
	if err != nil {
		return
	}
	_ = m.secrets.ReplaceIfVersion(source.CredentialRef, version, string(normalized))
}

func isCodexAuthStrictlyNewer(candidate, stored map[string]any) bool {
	if cTime, ok := parseLastRefresh(candidate); ok {
		if sTime, ok := parseLastRefresh(stored); ok {
			if cTime.After(sTime) {
				return true
			}
			if cTime.Before(sTime) {
				return false
			}
		}
	}
	cExp := accessTokenExp(candidate)
	sExp := accessTokenExp(stored)
	return cExp > 0 && sExp > 0 && cExp > sExp
}

func parseLastRefresh(raw map[string]any) (time.Time, bool) {
	s := stringClaim(raw, "last_refresh")
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func accessTokenExp(raw map[string]any) int64 {
	tokens, _ := raw["tokens"].(map[string]any)
	claims := jwtClaims(stringClaim(tokens, "access_token"))
	if exp, ok := claims["exp"].(float64); ok {
		return int64(exp)
	}
	return 0
}

func (m *Manager) replaceLocalAuth(path string, original []byte, hadOriginal bool, targetBytes []byte, target domain.CodexAccount, items []domain.CodexAccount) error {
	writeErr := m.writeLocalAuthFile(path, targetBytes)
	readback, exists, readErr := m.readLocalAuthFile(path)
	if writeErr == nil && readErr == nil && exists && matchesTargetCodexBytes(readback, targetBytes, target, items) {
		return nil
	}

	failure := ErrLocalVerify
	if writeErr != nil {
		failure = ErrLocalWrite
		if matchesOriginalCodexState(readback, exists, readErr, original, hadOriginal) {
			return failure
		}
	}

	// Complete rollback regardless of request cancellation.
	if hadOriginal {
		_ = m.writeLocalAuthFile(path, original)
	} else {
		_ = m.removeLocalAuthFile(path)
	}
	restored, restoredExists, restoreReadErr := m.readLocalAuthFile(path)
	if !matchesOriginalCodexState(restored, restoredExists, restoreReadErr, original, hadOriginal) {
		return ErrLocalRollback
	}
	return failure
}

func matchesTargetCodexBytes(readback, expected []byte, target domain.CodexAccount, items []domain.CodexAccount) bool {
	if !bytes.Equal(readback, expected) {
		return false
	}
	creds, email, ok := parseLocalAuthBytes(readback)
	if !ok || !matchesLocal(target, creds, email) {
		return false
	}
	var matchedID string
	for _, item := range items {
		if matchesLocal(item, creds, email) {
			if matchedID != "" {
				return false
			}
			matchedID = item.ID
		}
	}
	return matchedID == target.ID
}

func matchesOriginalCodexState(readback []byte, exists bool, readErr error, original []byte, hadOriginal bool) bool {
	if !hadOriginal {
		return readErr == nil && !exists
	}
	return readErr == nil && exists && bytes.Equal(readback, original)
}
