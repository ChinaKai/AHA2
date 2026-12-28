package claudeaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/mail"
	"reflect"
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
	ErrLocalConfigCorrupt              = errors.New("an existing local Claude configuration or credentials file is not a valid JSON object; repair or back it up before switching")
	ErrLocalWrite                      = errors.New("could not write the local Claude login; the original login was verified")
	ErrLocalVerify                     = errors.New("the new local Claude login could not be verified; the original login was restored")
	ErrLocalRollback                   = errors.New("critical: could not verify restoration of the original local Claude login; check Claude Code login on the AHA host")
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

// claudeLocalSnapshot holds the exact per-backend credential snapshot,
// .claude.json bytes, and verified status from a single observation so
// SwitchLocal never suffers check-to-backup drift or cross-account pollution.
type claudeLocalSnapshot struct {
	status      LocalLoginStatus
	cred        localCredSnapshot
	cfgBytes    []byte
	cfgExists   bool
	cfgErr      error
	cliVerified bool
	drifted     bool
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

func claudeConfigAuthSummary(cfgBytes []byte, exists bool, readErr error) []byte {
	if !exists {
		return []byte("absent")
	}
	if readErr != nil {
		return []byte("unreadable")
	}
	parsed, err := parseJSONObjectStrict(cfgBytes)
	if err != nil {
		return []byte("corrupt")
	}
	if raw, ok := parsed["oauthAccount"]; ok {
		return append([]byte("ok:"), bytes.TrimSpace(raw)...)
	}
	return []byte("ok:none")
}

func claudeSnapshotFingerprint(storeKind, state, accountID string, cred localCredSnapshot, cfgBytes []byte, cfgExists bool, cfgErr error) string {
	kcTag := "kc:0"
	if cred.KeychainExists {
		if cred.KeychainErr != nil {
			kcTag = "kc:err"
		} else {
			kcTag = "kc:1"
		}
	}
	fileTag := "f:0"
	if cred.FileExists {
		if cred.FileErr != nil {
			fileTag = "f:err"
		} else {
			fileTag = "f:1"
		}
	}
	return workspace.LocalStateFingerprint(
		[]byte(storeKind),
		[]byte(state),
		[]byte(accountID),
		[]byte(kcTag),
		cred.KeychainData,
		[]byte(fileTag),
		cred.FileData,
		claudeConfigAuthSummary(cfgBytes, cfgExists, cfgErr),
	)
}

func sameLocalCredSnapshot(a, b localCredSnapshot) bool {
	return a.PrimaryExists == b.PrimaryExists &&
		a.KeychainExists == b.KeychainExists &&
		a.FileExists == b.FileExists &&
		(a.PrimaryErr == nil) == (b.PrimaryErr == nil) &&
		(a.KeychainErr == nil) == (b.KeychainErr == nil) &&
		(a.FileErr == nil) == (b.FileErr == nil) &&
		bytes.Equal(a.PrimaryData, b.PrimaryData) &&
		bytes.Equal(a.KeychainData, b.KeychainData) &&
		bytes.Equal(a.FileData, b.FileData)
}

func (m *Manager) snapshotLocal(ctx context.Context, items []domain.ClaudeAccount, checkCLI bool) claudeLocalSnapshot {
	store := m.credStore()
	cred := store.SnapshotCredentials()
	cfgBytes, cfgExists, cfgErr := store.ReadConfig()
	snap := claudeLocalSnapshot{
		cred:      cred,
		cfgBytes:  bytes.Clone(cfgBytes),
		cfgExists: cfgExists,
		cfgErr:    cfgErr,
		status: LocalLoginStatus{
			Store:      store.StoreKind(),
			Switchable: true,
		},
	}

	// Any existing store with a read error (oversized, symlink, permissions)
	// or invalid JSON object blocks switching immediately.
	if cred.HasReadError() || (cfgExists && cfgErr != nil) {
		snap.status.Switchable = false
		snap.status.Reason = "claude_local_unreadable"
	} else if (cred.KeychainExists && !isValidJSONObject(cred.KeychainData)) ||
		(cred.FileExists && !isValidJSONObject(cred.FileData)) ||
		(cfgExists && !isValidJSONObject(cfgBytes)) {
		snap.status.Switchable = false
		snap.status.Reason = "claude_local_config_corrupt"
	}

	if !cred.PrimaryExists {
		snap.status.State = "none"
		snap.status.Fingerprint = claudeSnapshotFingerprint(snap.status.Store, "none", "", cred, cfgBytes, cfgExists, cfgErr)
		return snap
	}
	if cred.PrimaryErr != nil {
		snap.status.State = "unknown"
		snap.status.Switchable = false
		snap.status.Reason = "claude_local_unreadable"
		snap.status.Fingerprint = claudeSnapshotFingerprint(snap.status.Store, "unreadable", "", cred, cfgBytes, cfgExists, cfgErr)
		return snap
	}
	if checkCLI {
		cliCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		dir, homeErr := m.home()
		if homeErr == nil {
			if binary, binErr := workspace.ResolveNativeClaude(cliCtx, m.runner, m.binary, dir); binErr == nil {
				authSt, statusErr := m.hostStatus(cliCtx, binary, dir)
				// Confirm credentials and oauthAccount identity did not mutate while the
				// CLI probe ran so CLI identity and snapshot bytes are guaranteed consistent.
				afterCred := store.SnapshotCredentials()
				afterCfg, afterCfgExists, afterCfgErr := store.ReadConfig()
				beforeCfgSummary := claudeConfigAuthSummary(cfgBytes, cfgExists, cfgErr)
				afterCfgSummary := claudeConfigAuthSummary(afterCfg, afterCfgExists, afterCfgErr)
				if !sameLocalCredSnapshot(cred, afterCred) || !bytes.Equal(beforeCfgSummary, afterCfgSummary) {
					snap.drifted = true
					snap.status.State = "unknown"
					snap.status.Fingerprint = claudeSnapshotFingerprint(snap.status.Store, "drifted", "", afterCred, afterCfg, afterCfgExists, afterCfgErr)
					return snap
				}
				// Keep the latest .claude.json bytes in case the CLI refreshed non-auth metadata.
				snap.cfgBytes, snap.cfgExists, snap.cfgErr = bytes.Clone(afterCfg), afterCfgExists, afterCfgErr
				if statusErr != nil || authSt.AuthMethod != "claude.ai" {
					snap.status.State = "unknown"
					snap.status.Fingerprint = claudeSnapshotFingerprint(snap.status.Store, "unknown", "", cred, snap.cfgBytes, snap.cfgExists, snap.cfgErr)
					return snap
				}
				snap.cliVerified = true
				email := strings.TrimSpace(authSt.Email)
				org := strings.TrimSpace(authSt.OrgName)
				if id := matchHostAccount(items, authSt); id != "" {
					snap.status.State = "matched"
					snap.status.AccountID = id
					snap.status.Email = email
					snap.status.Scope = org
				} else if email != "" {
					if addr, err := mail.ParseAddress(email); err == nil && addr.Address == email {
						snap.status.State = "unmanaged"
						snap.status.Email = email
						snap.status.Scope = org
					} else {
						snap.status.State = "unknown"
					}
				} else {
					snap.status.State = "unknown"
				}
				snap.status.Fingerprint = claudeSnapshotFingerprint(snap.status.Store, snap.status.State, snap.status.AccountID, cred, snap.cfgBytes, snap.cfgExists, snap.cfgErr)
				return snap
			}
		}
	}
	// Fallback when native CLI is not installed or CLI probe was skipped.
	if _, err := parseCredential(string(cred.PrimaryData)); err != nil {
		snap.status.State = "unknown"
		snap.status.Fingerprint = claudeSnapshotFingerprint(snap.status.Store, "unknown", "", cred, cfgBytes, cfgExists, cfgErr)
		return snap
	}
	email, org := parseClaudeConfigIdentity(cfgBytes, cfgExists)
	if email != "" {
		synthetic := authStatus{AuthMethod: "claude.ai", Email: email, OrgName: org}
		if id := matchHostAccount(items, synthetic); id != "" {
			snap.status.State = "matched"
			snap.status.AccountID = id
			snap.status.Email = email
			snap.status.Scope = org
		} else {
			snap.status.State = "unmanaged"
			snap.status.Email = email
			snap.status.Scope = org
		}
	} else {
		snap.status.State = "unknown"
	}
	snap.status.Fingerprint = claudeSnapshotFingerprint(snap.status.Store, snap.status.State, snap.status.AccountID, cred, cfgBytes, cfgExists, cfgErr)
	return snap
}

func (m *Manager) LocalStatus(ctx context.Context, items []domain.ClaudeAccount, checkCLI bool) LocalLoginStatus {
	return m.snapshotLocal(ctx, items, checkCLI).status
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
// ImportLocal), independently preserving unrelated fields in every active store
// (Keychain, .credentials.json, .claude.json).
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

	verified, err := m.switchTokenSigner().VerifyHeader(confirmed.SwitchToken, "claude", info, m.switchNow())
	if err != nil {
		return LocalSwitchResult{}, err
	}

	items, err := m.List(ctx)
	if err != nil {
		return LocalSwitchResult{}, err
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

	// Single authoritative snapshot used for confirmation fingerprint verification,
	// optional source sync, independent per-store JSON merging, and rollback backup.
	snap := m.snapshotLocal(ctx, items, true)
	if snap.drifted {
		return LocalSwitchResult{}, workspace.ErrSwitchLocalStateChanged
	}
	if err := verified.MatchesState(snap.status.State, snap.status.Fingerprint); err != nil {
		return LocalSwitchResult{}, err
	}
	if confirmed.LocalState != "" && confirmed.LocalState != snap.status.State {
		return LocalSwitchResult{}, workspace.ErrSwitchLocalStateChanged
	}
	if snap.cred.HasReadError() || (snap.cfgExists && snap.cfgErr != nil) {
		return LocalSwitchResult{}, ErrLocalWrite
	}

	plan, err := buildClaudeWritePlan(snap.cred, targetOAuthRaw)
	if err != nil {
		return LocalSwitchResult{}, err
	}
	nextCfg, preservedCfgKeys, updateCfg, err := mergeClaudeConfig(snap.cfgBytes, snap.cfgExists, target)
	if err != nil {
		return LocalSwitchResult{}, err
	}

	if err := m.switchTokenSigner().Consume(verified.Nonce, verified.ExpiresAt, m.switchNow()); err != nil {
		return LocalSwitchResult{}, err
	}

	// Best-effort non-blocking sync of current local A back to AHA using the
	// exact verified snapshot only when identity is firmly verified.
	if snap.status.State == "matched" && snap.status.AccountID != "" && snap.status.AccountID != target.ID && snap.cred.PrimaryExists {
		m.trySyncLocalSourceBack(ctx, snap, snap.status.AccountID)
	}

	if err := ctx.Err(); err != nil {
		return LocalSwitchResult{}, err
	}

	if m.beforeWriteHook != nil {
		m.beforeWriteHook()
	}

	// Pre-write recheck: abort without touching host storage if an external
	// process modified credentials or .claude.json after snapshot/consumption.
	store := m.credStore()
	if !m.preWriteMatchesSnapshot(store, snap) {
		return LocalSwitchResult{}, workspace.ErrSwitchLocalStateChanged
	}

	if err := m.replaceLocalClaude(
		ctx, store,
		snap.cred, plan,
		bytes.Clone(snap.cfgBytes), snap.cfgExists, nextCfg, preservedCfgKeys, updateCfg,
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

func (m *Manager) preWriteMatchesSnapshot(store localCredentialStore, snap claudeLocalSnapshot) bool {
	curCred := store.SnapshotCredentials()
	if !sameLocalCredSnapshot(snap.cred, curCred) {
		return false
	}
	curCfg, curCfgExists, curCfgErr := store.ReadConfig()
	if curCfgExists != snap.cfgExists || (curCfgErr == nil) != (snap.cfgErr == nil) {
		return false
	}
	return bytes.Equal(curCfg, snap.cfgBytes)
}

// buildClaudeWritePlan validates every existing store independently and builds
// separate merged payloads so Keychain and .credentials.json each retain their
// own unrelated keys (such as distinct mcpOAuth entries).
func buildClaudeWritePlan(cred localCredSnapshot, targetOAuth json.RawMessage) (claudeWritePlan, error) {
	if cred.HasReadError() {
		return claudeWritePlan{}, ErrLocalWrite
	}
	var plan claudeWritePlan
	if cred.HasKeychain && cred.KeychainAvailable {
		kcData, kcPreserved, err := mergeClaudeCredentials(cred.KeychainData, cred.KeychainExists, targetOAuth)
		if err != nil {
			return claudeWritePlan{}, err
		}
		plan.WriteKeychain = true
		plan.KeychainData = kcData
		plan.KeychainPreserved = kcPreserved
		if cred.FileExists {
			fData, fPreserved, err := mergeClaudeCredentials(cred.FileData, true, targetOAuth)
			if err != nil {
				return claudeWritePlan{}, err
			}
			plan.WriteFile = true
			plan.FileData = fData
			plan.FilePreserved = fPreserved
		}
		return plan, nil
	}
	fData, fPreserved, err := mergeClaudeCredentials(cred.FileData, cred.FileExists, targetOAuth)
	if err != nil {
		return claudeWritePlan{}, err
	}
	plan.WriteFile = true
	plan.FileData = fData
	plan.FilePreserved = fPreserved
	return plan, nil
}

// extractReversibleClaudeOAuth validates that a managed credential has a
// complete Claude OAuth token pair (accessToken + refreshToken + expiresAt)
// suitable for writing back to the host CLI's default credential store.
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

func parseJSONObjectStrict(raw []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var parsed map[string]json.RawMessage
	if err := dec.Decode(&parsed); err != nil || parsed == nil {
		return nil, ErrLocalConfigCorrupt
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return nil, ErrLocalConfigCorrupt
	}
	return parsed, nil
}

func isValidJSONObject(raw []byte) bool {
	_, err := parseJSONObjectStrict(raw)
	return err == nil
}

// mergeClaudeCredentials updates only "claudeAiOauth" while preserving all
// unrelated top-level keys (such as mcpOAuth). If an existing credentials file
// is corrupt or not a JSON object, it refuses to overwrite it.
func mergeClaudeCredentials(existing []byte, hadExisting bool, targetOAuth json.RawMessage) ([]byte, map[string]json.RawMessage, error) {
	doc := map[string]json.RawMessage{}
	preserved := map[string]json.RawMessage{}
	if hadExisting {
		parsed, err := parseJSONObjectStrict(existing)
		if err != nil {
			return nil, nil, ErrLocalConfigCorrupt
		}
		for k, v := range parsed {
			if k == "claudeAiOauth" {
				continue
			}
			doc[k] = v
			preserved[k] = bytes.Clone(v)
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
// preserving all unrelated top-level fields. If an existing .claude.json file
// is corrupt or not a JSON object, it refuses to overwrite it.
func mergeClaudeConfig(existing []byte, hadExisting bool, target domain.ClaudeAccount) ([]byte, map[string]json.RawMessage, bool, error) {
	doc := map[string]json.RawMessage{}
	preserved := map[string]json.RawMessage{}
	if hadExisting {
		parsed, err := parseJSONObjectStrict(existing)
		if err != nil {
			return nil, nil, false, ErrLocalConfigCorrupt
		}
		for k, v := range parsed {
			if k == "oauthAccount" {
				continue
			}
			doc[k] = v
			preserved[k] = bytes.Clone(v)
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

// trySyncLocalSourceBack only syncs when the exact snapshot bytes were
// verified by native CLI as belonging to sourceID, config metadata (if present)
// does not conflict, and token continuity holds when OrgName is absent.
func (m *Manager) trySyncLocalSourceBack(ctx context.Context, snap claudeLocalSnapshot, sourceID string) {
	if !snap.cliVerified || snap.drifted || snap.status.State != "matched" || snap.status.AccountID != sourceID {
		return
	}
	unlock, err := m.lockAccount(ctx, sourceID, false)
	if err != nil {
		return
	}
	defer unlock()
	source, err := m.activeAccount(ctx, sourceID)
	if err != nil || strings.TrimSpace(source.Email) == "" {
		return
	}
	if !strings.EqualFold(strings.TrimSpace(snap.status.Email), strings.TrimSpace(source.Email)) ||
		!strings.EqualFold(strings.TrimSpace(snap.status.Scope), strings.TrimSpace(source.OrgName)) {
		return
	}
	if cfgEmail, cfgOrg := parseClaudeConfigIdentity(snap.cfgBytes, snap.cfgExists); cfgEmail != "" {
		if !strings.EqualFold(cfgEmail, strings.TrimSpace(source.Email)) {
			return
		}
		if cfgOrg != "" && strings.TrimSpace(source.OrgName) != "" && !strings.EqualFold(cfgOrg, strings.TrimSpace(source.OrgName)) {
			return
		}
	}
	localOAuth, err := parseCredential(string(snap.cred.PrimaryData))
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
	if strings.TrimSpace(source.OrgName) == "" && !renewalContinuity(storedOAuth, localOAuth) {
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

// matchesOrigOrTarget checks whether a single store's current state equals
// either its pre-switch snapshot or the exact bytes we planned to write.
func matchesOrigOrTarget(curData []byte, curExists bool, curErr error, origData []byte, origExists bool, targetData []byte, wroteTarget bool) (matches bool, readFailed bool) {
	if curErr != nil {
		return false, true
	}
	isOrig := (!origExists && !curExists) || (origExists && curExists && bytes.Equal(curData, origData))
	isTarget := wroteTarget && curExists && bytes.Equal(curData, targetData)
	return isOrig || isTarget, false
}

// inspectPreRollbackState reads every relevant store (Keychain,
// .credentials.json, .claude.json) BEFORE any rollback write is performed.
// If any store holds content that is neither our pre-switch snapshot nor our
// planned target payload, an external change occurred (regardless of whether
// the external account is managed or rotated its tokens) and rollback MUST be
// skipped across ALL stores to avoid partial/mixed-account corruption.
func inspectPreRollbackState(
	origCred localCredSnapshot, plan claudeWritePlan, curCred localCredSnapshot,
	origCfg []byte, hadOrigCfg bool, nextCfg []byte, updateCfg bool,
	curCfg []byte, curCfgExists bool, curCfgErr error,
) (externalChanged bool, readFailed bool) {
	if origCred.HasKeychain && origCred.KeychainAvailable {
		if !curCred.KeychainAvailable {
			readFailed = true
		} else {
			ok, failed := matchesOrigOrTarget(
				curCred.KeychainData, curCred.KeychainExists, curCred.KeychainErr,
				origCred.KeychainData, origCred.KeychainExists,
				plan.KeychainData, plan.WriteKeychain,
			)
			if failed {
				readFailed = true
			} else if !ok {
				return true, false
			}
		}
	}
	if ok, failed := matchesOrigOrTarget(
		curCred.FileData, curCred.FileExists, curCred.FileErr,
		origCred.FileData, origCred.FileExists,
		plan.FileData, plan.WriteFile,
	); failed {
		readFailed = true
	} else if !ok {
		return true, false
	}
	if ok, failed := matchesOrigOrTarget(
		curCfg, curCfgExists, curCfgErr,
		origCfg, hadOrigCfg,
		nextCfg, updateCfg,
	); failed {
		readFailed = true
	} else if !ok {
		return true, false
	}
	return false, readFailed
}

func (m *Manager) replaceLocalClaude(
	ctx context.Context,
	store localCredentialStore,
	origCred localCredSnapshot, plan claudeWritePlan,
	origCfg []byte, hadOrigCfg bool, nextCfg []byte, preservedCfg map[string]json.RawMessage, updateCfg bool,
	targetOAuth oauthCredential, target domain.ClaudeAccount, items []domain.ClaudeAccount,
) error {
	writeErr := store.WriteCredentials(origCred, plan)
	if writeErr == nil && updateCfg {
		writeErr = store.WriteConfig(nextCfg)
	}
	verified := false
	if writeErr == nil {
		verified = m.verifyLocalClaudeReadback(ctx, store, origCred, plan, targetOAuth, preservedCfg, updateCfg, target, items)
	}
	if writeErr == nil && verified {
		return nil
	}

	failure := ErrLocalVerify
	if writeErr != nil {
		failure = ErrLocalWrite
	}

	// Unified pre-rollback check across ALL relevant stores (Keychain,
	// .credentials.json, .claude.json) BEFORE touching any of them.
	curCred := store.SnapshotCredentials()
	curCfg, curCfgExists, curCfgErr := store.ReadConfig()
	externalChanged, readFailed := inspectPreRollbackState(
		origCred, plan, curCred,
		origCfg, hadOrigCfg, nextCfg, updateCfg,
		curCfg, curCfgExists, curCfgErr,
	)
	if externalChanged {
		return workspace.ErrSwitchLocalStateChanged
	}
	if readFailed {
		return ErrLocalRollback
	}

	// All stores still contain only our pre-switch snapshot or our planned
	// write; complete rollback even when the HTTP request was cancelled.
	// Abort immediately before touching .claude.json if credential rollback
	// fails or aborts on a re-read error.
	if !store.RollbackCredentials(origCred, plan) {
		return ErrLocalRollback
	}
	cfgRestored := true
	if updateCfg {
		cfgAlreadyOrig := (hadOrigCfg && curCfgExists && bytes.Equal(curCfg, origCfg)) || (!hadOrigCfg && !curCfgExists)
		if !cfgAlreadyOrig {
			if hadOrigCfg {
				_ = store.WriteConfig(origCfg)
			} else {
				_ = store.RemoveConfig()
			}
			cfgRestored = verifyClaudeConfigRollback(store, origCfg, hadOrigCfg)
		}
	}
	if !cfgRestored {
		return ErrLocalRollback
	}
	return failure
}

func (m *Manager) verifyLocalClaudeReadback(
	ctx context.Context,
	store localCredentialStore,
	origCred localCredSnapshot,
	plan claudeWritePlan,
	targetOAuth oauthCredential,
	preservedCfg map[string]json.RawMessage,
	updateCfg bool,
	target domain.ClaudeAccount,
	items []domain.ClaudeAccount,
) bool {
	credOK := store.VerifyCredentialsWritten(origCred, plan, func(credBytes []byte, preserved map[string]json.RawMessage) bool {
		gotOAuth, err := parseCredential(string(credBytes))
		if err != nil || gotOAuth.AccessToken != targetOAuth.AccessToken ||
			gotOAuth.RefreshToken != targetOAuth.RefreshToken || gotOAuth.ExpiresAt != targetOAuth.ExpiresAt {
			return false
		}
		return containsPreservedKeys(credBytes, preserved)
	})
	if !credOK {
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
	parsed, err := parseJSONObjectStrict(raw)
	if err != nil {
		return false
	}
	for k, want := range preserved {
		got, ok := parsed[k]
		if !ok || !sameJSONValue(got, want) {
			return false
		}
	}
	return true
}

func sameJSONValue(a, b []byte) bool {
	if bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b)) {
		return true
	}
	var left, right any
	ld, rd := json.NewDecoder(bytes.NewReader(a)), json.NewDecoder(bytes.NewReader(b))
	ld.UseNumber()
	rd.UseNumber()
	if ld.Decode(&left) != nil || rd.Decode(&right) != nil {
		return false
	}
	if ld.Decode(&struct{}{}) != io.EOF || rd.Decode(&struct{}{}) != io.EOF {
		return false
	}
	return reflect.DeepEqual(left, right)
}

func verifyClaudeConfigRollback(store localCredentialStore, origCfg []byte, hadOrigCfg bool) bool {
	gotCfg, cfgExists, cfgErr := store.ReadConfig()
	if cfgErr != nil {
		return false
	}
	if hadOrigCfg {
		return cfgExists && bytes.Equal(gotCfg, origCfg)
	}
	return !cfgExists
}
