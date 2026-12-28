package claudeaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/mail"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

const maxClaudeConfigBytes = 2 << 20

var (
	ErrLocalSwitchBusy                 = errors.New("a local Claude login switch is already in progress")
	ErrLocalSwitchTarget               = errors.New("the selected Claude account or its credential is unavailable")
	ErrLocalSwitchIncompleteCredential = errors.New("the selected Claude account does not contain a complete OAuth refresh credential for local CLI writeback")
	ErrLocalWrite                      = errors.New("could not write the local Claude login; the original login was verified")
	ErrLocalVerify                     = errors.New("the new local Claude login could not be verified; the original login was restored")
	ErrLocalRollback                   = errors.New("critical: could not verify restoration of the original local Claude login; check Claude Code login on the AHA host")
)

type localCredentialStore interface {
	StoreKind() string
	ReadCredentials() ([]byte, bool, error)
	WriteCredentials([]byte) error
	RemoveCredentials() error
	ReadConfig() ([]byte, bool, error)
	WriteConfig([]byte) error
	RemoveConfig() error
}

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
	m.locksMu.Lock()
	defer m.locksMu.Unlock()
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

func (m *Manager) credStore() localCredentialStore {
	if m.localStore != nil {
		return m.localStore
	}
	return newDefaultLocalStore(m.home)
}

func (m *Manager) LocalStatus(ctx context.Context, items []domain.ClaudeAccount, checkCLI bool) LocalLoginStatus {
	store := m.credStore()
	credBytes, credExists, credErr := store.ReadCredentials()
	cfgBytes, cfgExists, _ := store.ReadConfig()
	status := LocalLoginStatus{
		Store:      store.StoreKind(),
		Switchable: true,
	}
	if !credExists {
		status.State = "none"
		status.Fingerprint = workspace.LocalStateFingerprint([]byte(status.Store), []byte("none"), cfgBytes)
		return status
	}
	if credErr != nil {
		status.State = "unknown"
		status.Fingerprint = workspace.LocalStateFingerprint([]byte(status.Store), []byte("unreadable"), cfgBytes)
		return status
	}
	if checkCLI {
		cliCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		dir, homeErr := m.home()
		if homeErr == nil {
			if binary, binErr := workspace.ResolveNativeClaude(cliCtx, m.runner, m.binary, dir); binErr == nil {
				authSt, statusErr := m.hostStatus(cliCtx, binary, dir)
				if statusErr != nil || authSt.AuthMethod != "claude.ai" {
					status.State = "unknown"
					status.Fingerprint = workspace.LocalStateFingerprint([]byte(status.Store), []byte("unknown"), credBytes, cfgBytes)
					return status
				}
				email := strings.TrimSpace(authSt.Email)
				org := strings.TrimSpace(authSt.OrgName)
				if id := matchHostAccount(items, authSt); id != "" {
					status.State = "matched"
					status.AccountID = id
					status.Email = email
					status.Scope = org
				} else if email != "" {
					if addr, err := mail.ParseAddress(email); err == nil && addr.Address == email {
						status.State = "unmanaged"
						status.Email = email
						status.Scope = org
					} else {
						status.State = "unknown"
					}
				} else {
					status.State = "unknown"
				}
				status.Fingerprint = workspace.LocalStateFingerprint([]byte(status.Store), []byte(status.State), []byte(status.AccountID), credBytes, cfgBytes)
				return status
			}
		}
	}
	// Fallback when native CLI is not installed or CLI probe was skipped:
	// parse local credentials + .claude.json oauthAccount metadata.
	if _, err := parseCredential(string(credBytes)); err != nil {
		status.State = "unknown"
		status.Fingerprint = workspace.LocalStateFingerprint([]byte(status.Store), []byte("unknown"), credBytes, cfgBytes)
		return status
	}
	email, org := parseClaudeConfigIdentity(cfgBytes, cfgExists)
	if email != "" {
		synthetic := authStatus{AuthMethod: "claude.ai", Email: email, OrgName: org}
		if id := matchHostAccount(items, synthetic); id != "" {
			status.State = "matched"
			status.AccountID = id
			status.Email = email
			status.Scope = org
		} else {
			status.State = "unmanaged"
			status.Email = email
			status.Scope = org
		}
	} else {
		status.State = "unknown"
	}
	status.Fingerprint = workspace.LocalStateFingerprint([]byte(status.Store), []byte(status.State), []byte(status.AccountID), credBytes, cfgBytes)
	return status
}

func parseClaudeConfigIdentity(cfgBytes []byte, exists bool) (email, org string) {
	if !exists || len(cfgBytes) == 0 {
		return "", ""
	}
	var doc struct {
		OAuthAccount struct {
			EmailAddress     string `json:"emailAddress"`
			OrganizationName string `json:"organizationName"`
		} `json:"oauthAccount"`
	}
	if json.Unmarshal(cfgBytes, &doc) != nil {
		return "", ""
	}
	email = strings.TrimSpace(doc.OAuthAccount.EmailAddress)
	org = strings.TrimSpace(doc.OAuthAccount.OrganizationName)
	if addr, err := mail.ParseAddress(email); err != nil || addr.Address != email {
		return "", ""
	}
	return email, org
}

func (m *Manager) IssueSwitchConfirmation(ctx context.Context, items []domain.ClaudeAccount, checkCLI bool) (LocalLoginStatus, workspace.HostRuntimeInfo, string, time.Time) {
	status := m.LocalStatus(ctx, items, checkCLI)
	info := workspace.CurrentHostRuntimeInfo()
	token, expiresAt := m.switchTokenSigner().Issue("claude", info, status.State, status.AccountID, status.Fingerprint, m.switchNow(), m.switchTokenTTL())
	return status, info, token, expiresAt
}

// SwitchLocal writes the selected AHA managed Claude account's OAuth credential
// back to the AHA server user's default Claude Code location (reverse of
// ImportLocal), preserving all unrelated fields in .credentials.json and
// .claude.json. It never launches a browser, never requires re-login, and never
// terminates running tasks.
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
		strings.TrimSpace(confirmed.SwitchToken) == "" {
		return LocalSwitchResult{}, workspace.ErrSwitchConfirmationInvalid
	}

	items, err := m.List(ctx)
	if err != nil {
		return LocalSwitchResult{}, err
	}
	beforeStatus := m.LocalStatus(ctx, items, true)
	verified, err := m.switchTokenSigner().Verify(
		confirmed.SwitchToken, "claude", info, beforeStatus.State, beforeStatus.Fingerprint, m.switchNow(),
	)
	if err != nil {
		return LocalSwitchResult{}, err
	}
	if confirmed.LocalState != "" && confirmed.LocalState != beforeStatus.State {
		return LocalSwitchResult{}, workspace.ErrSwitchLocalStateChanged
	}

	target, err := m.activeAccount(ctx, targetID)
	if err != nil || target.Status != "ready" ||
		!strings.EqualFold(strings.TrimSpace(target.Email), strings.TrimSpace(confirmed.Email)) ||
		!strings.EqualFold(strings.TrimSpace(target.OrgName), strings.TrimSpace(confirmed.Scope)) {
		return LocalSwitchResult{}, ErrLocalSwitchTarget
	}

	version := m.secrets.Revision(target.CredentialRef)
	raw, ok := m.secrets.ClaudeCredential(target.CredentialRef)
	if !ok || m.secrets.Revision(target.CredentialRef) != version {
		return LocalSwitchResult{}, ErrLocalSwitchTarget
	}
	targetOAuth, targetOAuthRaw, err := extractReversibleClaudeOAuth(raw)
	if err != nil {
		return LocalSwitchResult{}, err
	}

	if !m.switchTokenSigner().Consume(verified.Nonce, verified.ExpiresAt, m.switchNow()) {
		return LocalSwitchResult{}, workspace.ErrSwitchConfirmationExpired
	}

	store := m.credStore()
	origCred, hadOrigCred, credReadErr := store.ReadCredentials()
	if hadOrigCred && credReadErr != nil {
		return LocalSwitchResult{}, ErrLocalWrite
	}
	origCfg, hadOrigCfg, cfgReadErr := store.ReadConfig()
	if hadOrigCfg && cfgReadErr != nil {
		return LocalSwitchResult{}, ErrLocalWrite
	}

	// Best-effort non-blocking sync of current local A back to AHA if A is a
	// different managed account and local has a strictly newer OAuth token.
	if beforeStatus.State == "matched" && beforeStatus.AccountID != "" && beforeStatus.AccountID != target.ID && hadOrigCred {
		m.trySyncLocalSourceBack(ctx, beforeStatus.AccountID, origCred)
	}

	nextCred, preservedCredKeys, err := mergeClaudeCredentials(origCred, hadOrigCred, targetOAuthRaw)
	if err != nil {
		return LocalSwitchResult{}, ErrLocalWrite
	}
	nextCfg, preservedCfgKeys, updateCfg, err := mergeClaudeConfig(origCfg, hadOrigCfg, target)
	if err != nil {
		return LocalSwitchResult{}, ErrLocalWrite
	}

	if err := ctx.Err(); err != nil {
		return LocalSwitchResult{}, err
	}

	if err := m.replaceLocalClaude(
		ctx, store,
		bytes.Clone(origCred), hadOrigCred, nextCred, preservedCredKeys,
		bytes.Clone(origCfg), hadOrigCfg, nextCfg, preservedCfgKeys, updateCfg,
		targetOAuth, target, items,
	); err != nil {
		return LocalSwitchResult{}, err
	}

	afterStatus := m.LocalStatus(ctx, items, true)
	now := m.switchNow()
	return LocalSwitchResult{
		AccountID:  target.ID,
		LocalLogin: afterStatus,
		SwitchedAt: &now,
	}, nil
}

// extractReversibleClaudeOAuth validates that a managed credential has a
// complete Claude OAuth token pair (accessToken + refreshToken + expiresAt)
// suitable for writing back to the host CLI's default credential store.
// setup-token / access-only credentials cannot be relied upon as a full native
// login and are explicitly rejected.
func extractReversibleClaudeOAuth(raw string) (oauthCredential, json.RawMessage, error) {
	oauth, err := parseCredential(raw)
	if err != nil {
		return oauthCredential{}, nil, ErrLocalSwitchIncompleteCredential
	}
	if strings.TrimSpace(oauth.RefreshToken) == "" {
		return oauthCredential{}, nil, ErrLocalSwitchIncompleteCredential
	}
	encoded, err := json.Marshal(oauth)
	if err != nil {
		return oauthCredential{}, nil, ErrLocalSwitchIncompleteCredential
	}
	return oauth, json.RawMessage(encoded), nil
}

// mergeClaudeCredentials updates only "claudeAiOauth" while preserving all
// unrelated top-level keys (such as mcpOAuth) byte-for-byte. If the existing
// file is absent or corrupt JSON, it starts from a fresh object while the
// caller retains the exact raw original bytes in memory for rollback.
func mergeClaudeCredentials(existing []byte, hadExisting bool, targetOAuth json.RawMessage) ([]byte, map[string]json.RawMessage, error) {
	doc := map[string]json.RawMessage{}
	preserved := map[string]json.RawMessage{}
	if hadExisting && len(bytes.TrimSpace(existing)) > 0 {
		var parsed map[string]json.RawMessage
		if json.Unmarshal(existing, &parsed) == nil && parsed != nil {
			for k, v := range parsed {
				if k == "claudeAiOauth" {
					continue
				}
				doc[k] = v
				preserved[k] = bytes.Clone(v)
			}
		}
	}
	doc["claudeAiOauth"] = targetOAuth
	out, err := json.Marshal(doc)
	if err != nil || len(out) > MaxCredentialBytes {
		return nil, nil, ErrLocalWrite
	}
	return out, preserved, nil
}

// mergeClaudeConfig updates only "oauthAccount" in .claude.json while
// preserving all unrelated top-level fields (onboarding state, projects, MCP
// config, etc.).
func mergeClaudeConfig(existing []byte, hadExisting bool, target domain.ClaudeAccount) ([]byte, map[string]json.RawMessage, bool, error) {
	doc := map[string]json.RawMessage{}
	preserved := map[string]json.RawMessage{}
	if hadExisting && len(bytes.TrimSpace(existing)) > 0 {
		var parsed map[string]json.RawMessage
		if json.Unmarshal(existing, &parsed) == nil && parsed != nil {
			for k, v := range parsed {
				if k == "oauthAccount" {
					continue
				}
				doc[k] = v
				preserved[k] = bytes.Clone(v)
			}
		}
	}
	accountMeta := map[string]any{}
	if email := strings.TrimSpace(target.Email); email != "" {
		accountMeta["emailAddress"] = email
	}
	if org := strings.TrimSpace(target.OrgName); org != "" {
		accountMeta["organizationName"] = org
	}
	if len(accountMeta) > 0 {
		rawMeta, err := json.Marshal(accountMeta)
		if err != nil {
			return nil, nil, false, ErrLocalWrite
		}
		doc["oauthAccount"] = rawMeta
	} else if !hadExisting {
		return nil, nil, false, nil
	}
	out, err := json.Marshal(doc)
	if err != nil || len(out) > maxClaudeConfigBytes {
		return nil, nil, false, ErrLocalWrite
	}
	return out, preserved, true, nil
}

func (m *Manager) trySyncLocalSourceBack(ctx context.Context, sourceID string, localBytes []byte) {
	unlock, err := m.lockAccount(ctx, sourceID, false)
	if err != nil {
		return
	}
	defer unlock()
	source, err := m.activeAccount(ctx, sourceID)
	if err != nil {
		return
	}
	localOAuth, err := parseCredential(string(localBytes))
	if err != nil || strings.TrimSpace(localOAuth.RefreshToken) == "" {
		return
	}
	version := m.secrets.Revision(source.CredentialRef)
	storedRaw, ok := m.secrets.ClaudeCredential(source.CredentialRef)
	if !ok || m.secrets.Revision(source.CredentialRef) != version {
		return
	}
	storedOAuth, err := parseCredential(storedRaw)
	if err != nil {
		return
	}
	if localOAuth.ExpiresAt <= storedOAuth.ExpiresAt {
		return
	}
	encoded, err := json.Marshal(struct {
		OAuth oauthCredential `json:"claudeAiOauth"`
	}{OAuth: localOAuth})
	if err != nil {
		return
	}
	if m.secrets.ReplaceClaudeCredential(source.CredentialRef, version, string(encoded)) == nil {
		_ = m.store.NoteNativeRefresh(ctx, "claude", source.ID, source.CredentialRef, m.switchNow())
	}
}

func (m *Manager) replaceLocalClaude(
	ctx context.Context,
	store localCredentialStore,
	origCred []byte, hadOrigCred bool, nextCred []byte, preservedCred map[string]json.RawMessage,
	origCfg []byte, hadOrigCfg bool, nextCfg []byte, preservedCfg map[string]json.RawMessage, updateCfg bool,
	targetOAuth oauthCredential, target domain.ClaudeAccount, items []domain.ClaudeAccount,
) error {
	writeErr := store.WriteCredentials(nextCred)
	if writeErr == nil && updateCfg {
		writeErr = store.WriteConfig(nextCfg)
	}
	verified := false
	if writeErr == nil {
		verified = m.verifyLocalClaudeReadback(ctx, store, targetOAuth, preservedCred, preservedCfg, updateCfg, target, items)
	}
	if writeErr == nil && verified {
		return nil
	}

	failure := ErrLocalVerify
	if writeErr != nil {
		failure = ErrLocalWrite
	}

	// Complete rollback even when the HTTP request was cancelled.
	if hadOrigCred {
		_ = store.WriteCredentials(origCred)
	} else {
		_ = store.RemoveCredentials()
	}
	if updateCfg {
		if hadOrigCfg {
			_ = store.WriteConfig(origCfg)
		} else {
			_ = store.RemoveConfig()
		}
	}
	if !verifyClaudeRollback(store, origCred, hadOrigCred, origCfg, hadOrigCfg, updateCfg) {
		return ErrLocalRollback
	}
	return failure
}

func (m *Manager) verifyLocalClaudeReadback(
	ctx context.Context,
	store localCredentialStore,
	targetOAuth oauthCredential,
	preservedCred, preservedCfg map[string]json.RawMessage,
	updateCfg bool,
	target domain.ClaudeAccount,
	items []domain.ClaudeAccount,
) bool {
	credBytes, credExists, credErr := store.ReadCredentials()
	if credErr != nil || !credExists {
		return false
	}
	gotOAuth, err := parseCredential(string(credBytes))
	if err != nil || gotOAuth.AccessToken != targetOAuth.AccessToken ||
		gotOAuth.RefreshToken != targetOAuth.RefreshToken || gotOAuth.ExpiresAt != targetOAuth.ExpiresAt {
		return false
	}
	if !containsPreservedKeys(credBytes, preservedCred) {
		return false
	}
	if updateCfg {
		cfgBytes, cfgExists, cfgErr := store.ReadConfig()
		if cfgErr != nil || !cfgExists || !containsPreservedKeys(cfgBytes, preservedCfg) {
			return false
		}
		email, org := parseClaudeConfigIdentity(cfgBytes, cfgExists)
		if strings.TrimSpace(target.Email) != "" && !strings.EqualFold(email, strings.TrimSpace(target.Email)) {
			return false
		}
		if strings.TrimSpace(target.OrgName) != "" && !strings.EqualFold(org, strings.TrimSpace(target.OrgName)) {
			return false
		}
	}
	// When a native claude CLI is available on the host, also confirm the CLI
	// itself recognizes target B without triggering any interactive login.
	verifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if dir, homeErr := m.home(); homeErr == nil {
		if binary, binErr := workspace.ResolveNativeClaude(verifyCtx, m.runner, m.binary, dir); binErr == nil {
			status, statusErr := m.hostStatus(verifyCtx, binary, dir)
			if statusErr != nil || status.AuthMethod != "claude.ai" {
				return false
			}
			if strings.TrimSpace(target.Email) != "" {
				if !strings.EqualFold(strings.TrimSpace(status.Email), strings.TrimSpace(target.Email)) {
					return false
				}
				if matchHostAccount(items, status) != target.ID {
					return false
				}
			}
		}
	}
	return true
}

func containsPreservedKeys(raw []byte, preserved map[string]json.RawMessage) bool {
	if len(preserved) == 0 {
		return true
	}
	var parsed map[string]json.RawMessage
	if json.Unmarshal(raw, &parsed) != nil || parsed == nil {
		return false
	}
	for k, want := range preserved {
		got, ok := parsed[k]
		if !ok || !bytes.Equal(bytes.TrimSpace(got), bytes.TrimSpace(want)) {
			return false
		}
	}
	return true
}

func verifyClaudeRollback(store localCredentialStore, origCred []byte, hadOrigCred bool, origCfg []byte, hadOrigCfg, updatedCfg bool) bool {
	gotCred, credExists, credErr := store.ReadCredentials()
	if credErr != nil {
		return false
	}
	if hadOrigCred {
		if !credExists || !bytes.Equal(gotCred, origCred) {
			return false
		}
	} else if credExists {
		return false
	}
	if updatedCfg {
		gotCfg, cfgExists, cfgErr := store.ReadConfig()
		if cfgErr != nil {
			return false
		}
		if hadOrigCfg {
			if !cfgExists || !bytes.Equal(gotCfg, origCfg) {
				return false
			}
		} else if cfgExists {
			return false
		}
	}
	return true
}
