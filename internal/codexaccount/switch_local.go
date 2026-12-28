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
	ErrLocalStoreUnsupported           = errors.New("Codex config.toml uses a non-file credential store or cannot be parsed; set cli_auth_credentials_store = \"file\" to switch the local login")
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

// codexLocalSnapshot captures the exact config.toml decision, auth.json bytes,
// existence, and computed status from a single read so SwitchLocal never
// suffers TOCTOU drift between confirmation verification, source sync and
// rollback backup.
type codexLocalSnapshot struct {
	status   LocalLoginStatus
	authPath string
	raw      []byte
	exists   bool
	readErr  error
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

// parseCodexCredentialsStore parses config.toml as a complete TOML document and
// checks top-level cli_auth_credentials_store. Absent or "file" means Codex CLI
// reads auth.json directly. Any parse error, non-string value, or non-file mode
// ("keyring", "auto", "ephemeral", etc.) fails closed.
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
	val, found, parseErr := parseTOMLTopLevelKey(string(data), "cli_auth_credentials_store")
	if parseErr != nil {
		return "unknown", false, "codex_local_config_unreadable"
	}
	if !found {
		return "file", true, ""
	}
	mode, ok := val.(string)
	if !ok {
		return "unknown", false, "codex_local_config_unreadable"
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "file" {
		return "file", true, ""
	}
	if mode == "" {
		return "empty", false, "codex_local_store_unsupported"
	}
	return mode, false, "codex_local_store_unsupported"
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

func (m *Manager) snapshotLocal(items []domain.CodexAccount) codexLocalSnapshot {
	dir, err := m.localDir()
	if err != nil {
		return codexLocalSnapshot{
			status: LocalLoginStatus{
				State:       "unsupported",
				Store:       "unknown",
				Switchable:  false,
				Reason:      "codex_local_home_unavailable",
				Fingerprint: workspace.LocalStateFingerprint([]byte("unsupported")),
			},
			readErr: ErrLocalWrite,
		}
	}
	storeMode, supported, reason := parseCodexCredentialsStore(dir)
	authPath := filepath.Join(dir, "auth.json")
	raw, exists, readErr := m.readLocalAuthFile(authPath)
	snap := codexLocalSnapshot{
		authPath: authPath,
		raw:      bytes.Clone(raw),
		exists:   exists,
		readErr:  readErr,
		status: LocalLoginStatus{
			Store:      storeMode,
			Switchable: supported,
			Reason:     reason,
		},
	}
	if !supported {
		snap.status.State = "unsupported"
		snap.status.Fingerprint = workspace.LocalStateFingerprint([]byte(storeMode), []byte(snap.status.State), raw)
		return snap
	}
	if !exists {
		snap.status.State = "none"
		snap.status.Fingerprint = workspace.LocalStateFingerprint([]byte(storeMode), []byte("none"))
		return snap
	}
	if readErr != nil {
		snap.status.State = "unknown"
		snap.status.Fingerprint = workspace.LocalStateFingerprint([]byte(storeMode), []byte("unreadable"))
		return snap
	}
	creds, email, ok := parseLocalAuthBytes(raw)
	if !ok {
		snap.status.State = "unknown"
		snap.status.Fingerprint = workspace.LocalStateFingerprint([]byte(storeMode), []byte("unknown"), raw)
		return snap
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
		snap.status.State = "unknown"
	case matchedID != "":
		snap.status.State = "matched"
		snap.status.AccountID = matchedID
		snap.status.Email = email
		snap.status.Scope = creds.AccountID
	default:
		snap.status.State = "unmanaged"
		snap.status.Email = email
		snap.status.Scope = creds.AccountID
	}
	snap.status.Fingerprint = workspace.LocalStateFingerprint([]byte(storeMode), []byte(snap.status.State), []byte(snap.status.AccountID), raw)
	return snap
}

func (m *Manager) LocalStatus(items []domain.CodexAccount) LocalLoginStatus {
	return m.snapshotLocal(items).status
}

func (m *Manager) IssueSwitchConfirmation(items []domain.CodexAccount) (LocalLoginStatus, workspace.HostRuntimeInfo, string, time.Time) {
	status := m.LocalStatus(items)
	info := workspace.CurrentHostRuntimeInfo()
	token, expiresAt := m.switchTokenSigner().Issue("codex", info, status.State, status.AccountID, status.Fingerprint, m.switchNow(), m.switchTokenTTL())
	return status, info, token, expiresAt
}

// SwitchLocal writes the selected AHA managed Codex account's credential back
// to the AHA server user's default Codex CLI location (reverse of ImportLocal).
// All verification, optional source sync, and rollback backup operate on a
// single snapshot read under localSwitchMu to prevent check-to-backup drift.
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

	verified, err := m.switchTokenSigner().VerifyHeader(confirmed.SwitchToken, "codex", info, m.switchNow())
	if err != nil {
		return LocalSwitchResult{}, err
	}

	items, err := m.List(ctx)
	if err != nil {
		return LocalSwitchResult{}, err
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

	// Single authoritative snapshot used for token fingerprint verification,
	// optional source sync, and in-memory rollback backup.
	snap := m.snapshotLocal(items)
	if !snap.status.Switchable {
		return LocalSwitchResult{}, ErrLocalStoreUnsupported
	}
	if err := verified.MatchesState(snap.status.State, snap.status.Fingerprint); err != nil {
		return LocalSwitchResult{}, err
	}
	if confirmed.LocalState != "" && confirmed.LocalState != snap.status.State {
		return LocalSwitchResult{}, workspace.ErrSwitchLocalStateChanged
	}
	if snap.exists && snap.readErr != nil {
		return LocalSwitchResult{}, ErrLocalWrite
	}

	if err := m.switchTokenSigner().Consume(verified.Nonce, verified.ExpiresAt, m.switchNow()); err != nil {
		return LocalSwitchResult{}, err
	}

	// Best-effort non-blocking sync of current local A back to AHA using the
	// exact verified snapshot bytes. Never blocks or fails switching to B.
	if snap.status.State == "matched" && snap.status.AccountID != "" && snap.status.AccountID != target.ID && snap.exists {
		m.trySyncLocalSourceBack(ctx, snap.status.AccountID, snap.raw)
	}

	// If local is already exact target B, return idempotently.
	if snap.status.State == "matched" && snap.status.AccountID == target.ID && bytes.Equal(bytes.TrimSpace(snap.raw), bytes.TrimSpace(targetBytes)) {
		return LocalSwitchResult{
			AccountID:  target.ID,
			LocalLogin: snap.status,
			SwitchedAt: nil,
		}, nil
	}

	if err := ctx.Err(); err != nil {
		return LocalSwitchResult{}, err
	}

	if m.beforeWriteHook != nil {
		m.beforeWriteHook()
	}

	// Pre-write recheck: abort without touching auth.json if an external
	// process modified config.toml or auth.json after snapshot/consumption.
	if !m.preWriteMatchesSnapshot(snap) {
		return LocalSwitchResult{}, workspace.ErrSwitchLocalStateChanged
	}

	if err := m.replaceLocalAuth(snap.authPath, bytes.Clone(snap.raw), snap.exists, targetBytes, target, items); err != nil {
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

func (m *Manager) preWriteMatchesSnapshot(snap codexLocalSnapshot) bool {
	storeMode, supported, _ := parseCodexCredentialsStore(filepath.Dir(snap.authPath))
	if !supported || storeMode != snap.status.Store {
		return false
	}
	raw, exists, err := m.readLocalAuthFile(snap.authPath)
	if err != nil {
		return false
	}
	if !snap.exists {
		return !exists
	}
	return exists && bytes.Equal(raw, snap.raw)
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
	localCreds, localEmail, ok := parseLocalAuthBytes(localBytes)
	if !ok || !matchesLocal(source, localCreds, localEmail) || strings.TrimSpace(localCreds.RefreshToken) == "" {
		return
	}
	localMeta, err := parseAuth(localBytes)
	if err != nil || !matchesProfile(source, localMeta) {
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
	if readErr == nil && exists && isExternalCodexSwitch(readback, original, hadOriginal, targetBytes, target) {
		// Another process switched the local login concurrently; do not clobber it.
		return workspace.ErrSwitchLocalStateChanged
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

func isExternalCodexSwitch(readback, original []byte, hadOriginal bool, targetBytes []byte, target domain.CodexAccount) bool {
	if bytes.Equal(readback, targetBytes) {
		return false
	}
	if hadOriginal && bytes.Equal(readback, original) {
		return false
	}
	creds, email, ok := parseLocalAuthBytes(readback)
	if !ok {
		return false
	}
	return !matchesLocal(target, creds, email)
}
