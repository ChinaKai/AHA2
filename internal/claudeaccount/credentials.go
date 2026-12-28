package claudeaccount

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

const MaxCredentialBytes = 128 << 10
const credentialName = ".credentials.json"

var (
	ErrInvalidCredential = errors.New("invalid Claude Code subscription credential")
	ErrLocalUnavailable  = errors.New("the AHA server user's Claude Code credentials file is unavailable")
	ErrProxy             = errors.New("could not apply the AHA proxy to Claude login")
	ErrCleanup           = errors.New("could not remove the temporary Claude login profile")
	errClaudeLoggedOut   = fmt.Errorf("%w: Claude Code is logged out", ErrInvalidCredential)
)

type oauthCredential struct {
	AccessToken      string   `json:"accessToken"`
	RefreshToken     string   `json:"refreshToken"`
	ExpiresAt        int64    `json:"expiresAt"`
	Scopes           []string `json:"scopes,omitempty"`
	SubscriptionType string   `json:"subscriptionType,omitempty"`
	RateLimitTier    string   `json:"rateLimitTier,omitempty"`
}

type authStatus struct {
	ConfigDirectory  string `json:"configDirectory"`
	LoggedIn         *bool  `json:"loggedIn"`
	AuthMethod       string `json:"authMethod"`
	Email            string `json:"email"`
	OrgName          string `json:"orgName"`
	SubscriptionType string `json:"subscriptionType"`
}

func parseCredential(raw string) (oauthCredential, error) {
	var payload struct {
		OAuth oauthCredential `json:"claudeAiOauth"`
	}
	if len(raw) > MaxCredentialBytes || json.Unmarshal([]byte(raw), &payload) != nil {
		return oauthCredential{}, ErrInvalidCredential
	}
	item := payload.OAuth
	for _, value := range []string{item.AccessToken, item.RefreshToken} {
		if len(value) > 8192 || strings.ContainsAny(value, " \t\r\n\x00") {
			return oauthCredential{}, ErrInvalidCredential
		}
	}
	if item.AccessToken == "" || item.ExpiresAt <= 0 {
		return oauthCredential{}, ErrInvalidCredential
	}
	return item, nil
}

func (item oauthCredential) containsToken(value string) bool {
	return strings.Contains(value, item.AccessToken) || (item.RefreshToken != "" && strings.Contains(value, item.RefreshToken))
}

func readCredential(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxCredentialBytes {
		return "", ErrInvalidCredential
	}
	file, err := os.Open(path)
	if err != nil {
		return "", ErrInvalidCredential
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, MaxCredentialBytes+1))
	if err != nil || len(data) > MaxCredentialBytes {
		return "", ErrInvalidCredential
	}
	return string(data), nil
}

func (m *Manager) authEnvironment(ctx context.Context, dir string, proxy bool) (map[string]string, error) {
	env := map[string]string{"CLAUDE_CONFIG_DIR": dir}
	workspace.ManagedClaudeEnvironment(env)
	if proxy && (m.proxy == nil || m.proxy.ApplyEnvironment(ctx, env) != nil) {
		return nil, ErrProxy
	}
	// Clear inherited proxy settings when the login is direct. If a proxy is
	// selected, keep both spellings consistent for CLI HTTP clients.
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY"} {
		value := env[key]
		env[key], env[strings.ToLower(key)] = value, value
	}
	return env, nil
}

func (m *Manager) newProfile(ctx context.Context) (string, error) {
	dir, err := os.MkdirTemp("", "aha-claude-login-")
	if err != nil {
		return "", ErrStorage
	}
	if err := workspace.EnsurePrivateClaudeDir(ctx, m.runner, dir); err != nil {
		_ = os.RemoveAll(dir)
		return "", ErrStorage
	}
	return dir, nil
}

func (m *Manager) verifyProfile(ctx context.Context, binary, dir string, env map[string]string) (authStatus, string, error) {
	file := filepath.Join(dir, credentialName)
	raw, err := readCredential(file)
	if err != nil {
		return authStatus{}, "", err
	}
	if _, err := parseCredential(raw); err != nil {
		return authStatus{}, "", err
	}
	status, err := m.verifyStatus(ctx, binary, dir, env)
	if err != nil {
		return authStatus{}, "", err
	}
	raw, err = readCredential(file)
	if err != nil {
		return authStatus{}, "", err
	}
	oauth, err := parseCredential(raw)
	if err != nil {
		return authStatus{}, "", err
	}
	encoded, err := json.Marshal(struct {
		OAuth oauthCredential `json:"claudeAiOauth"`
	}{OAuth: oauth})
	if err != nil {
		return authStatus{}, "", ErrInvalidCredential
	}
	for _, value := range []*string{&status.Email, &status.OrgName, &status.SubscriptionType} {
		*value = strings.TrimSpace(*value)
		if !validLabel(*value) || oauth.containsToken(*value) {
			*value = ""
		}
	}
	if address, err := mail.ParseAddress(status.Email); err != nil || address.Address != status.Email {
		status.Email = ""
	}
	if status.SubscriptionType == "" && validLabel(oauth.SubscriptionType) && !oauth.containsToken(oauth.SubscriptionType) {
		status.SubscriptionType = oauth.SubscriptionType
	}
	return status, string(encoded), nil
}

func (m *Manager) verifyStatus(ctx context.Context, binary, dir string, env map[string]string) (authStatus, error) {
	return verifyStatusOn(ctx, m.runner, binary, dir, env)
}

func verifyStatusOn(ctx context.Context, runner workspace.Runner, binary, dir string, env map[string]string) (authStatus, error) {
	result, err := runner.Run(ctx, workspace.Command{
		Executable: binary, Args: []string{"auth", "status", "--json"}, Dir: dir, Env: env,
		Timeout: 20 * time.Second, OutputLimit: 32 << 10, KillTree: true, HiddenConsole: true,
	}, nil)
	var status authStatus
	if ctx.Err() != nil {
		return authStatus{}, ctx.Err()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return authStatus{}, err
	}
	if err != nil || json.Unmarshal([]byte(result.Stdout), &status) != nil || status.LoggedIn == nil {
		return authStatus{}, ErrInvalidCredential
	}
	// Claude can exit nonzero when it explicitly reports a logged-out account.
	if !*status.LoggedIn {
		return authStatus{}, errClaudeLoggedOut
	}
	if expected := env["CLAUDE_CONFIG_DIR"]; expected != "" && status.ConfigDirectory != "" && !sameProfileDirectory(expected, status.ConfigDirectory, workspace.IsWindowsRunner(runner)) {
		return authStatus{}, ErrProfileConflict
	}
	if result.ExitCode != 0 || (status.AuthMethod != "" && status.AuthMethod != "claude.ai") {
		return authStatus{}, ErrInvalidCredential
	}
	return status, nil
}

func sameProfileDirectory(want, got string, windows bool) bool {
	if windows {
		normalize := func(v string) string { return strings.TrimRight(strings.ReplaceAll(v, "\\", "/"), "/") }
		return strings.EqualFold(normalize(want), normalize(got))
	}
	return strings.TrimRight(want, "/") == strings.TrimRight(got, "/")
}

func (m *Manager) ImportLocal(ctx context.Context) (domain.ClaudeAccount, error) {
	home, err := m.home()
	if err != nil {
		return domain.ClaudeAccount{}, ErrLocalUnavailable
	}
	dir := filepath.Join(home, ".claude")
	raw, err := readCredential(filepath.Join(dir, credentialName))
	if err != nil {
		return domain.ClaudeAccount{}, ErrLocalUnavailable
	}
	// Read only the native CLI's account identity from the default config.
	// The status check runs against a private copy and cannot modify the host login.
	var config struct {
		OAuthAccount json.RawMessage `json:"oauthAccount"`
	}
	if data, err := readCredential(filepath.Join(home, ".claude.json")); err == nil {
		_ = json.Unmarshal([]byte(data), &config)
	}
	return m.importCredential(ctx, raw, "", config.OAuthAccount)
}

func (m *Manager) ImportJSON(ctx context.Context, raw, label string) (domain.ClaudeAccount, error) {
	return m.importCredential(ctx, raw, label, nil)
}

func (m *Manager) importCredential(ctx context.Context, raw, label string, identity json.RawMessage) (item domain.ClaudeAccount, err error) {
	if _, err := parseCredential(raw); err != nil {
		return item, err
	}
	label = strings.TrimSpace(label)
	if !validLabel(label) {
		return item, ErrInvalidLabel
	}
	binary, err := workspace.ResolveNativeClaude(ctx, m.runner, m.binary, "")
	if err != nil {
		return item, err
	}
	dir, err := m.newProfile(ctx)
	if err != nil {
		return item, err
	}
	defer func() {
		if os.RemoveAll(dir) != nil {
			err = errors.Join(err, ErrCleanup)
		}
	}()
	status, verified, err := m.checkCredential(ctx, binary, dir, raw, identity)
	if err != nil {
		return item, err
	}
	if os.RemoveAll(dir) != nil {
		return item, ErrCleanup
	}
	return m.save(ctx, status, verified, label)
}

func (m *Manager) checkCredential(ctx context.Context, binary, dir, raw string, identity json.RawMessage) (authStatus, string, error) {
	if err := os.WriteFile(filepath.Join(dir, credentialName), []byte(raw), 0600); err != nil {
		return authStatus{}, "", ErrStorage
	}
	if len(identity) != 0 {
		data, err := json.Marshal(map[string]json.RawMessage{"oauthAccount": identity})
		if err != nil || os.WriteFile(filepath.Join(dir, ".claude.json"), data, 0600) != nil {
			return authStatus{}, "", ErrStorage
		}
	}
	env, err := m.authEnvironment(ctx, dir, false)
	if err != nil {
		return authStatus{}, "", err
	}
	return m.verifyProfile(ctx, binary, dir, env)
}

// A unique native subscription email is required on both refresh paths.
// Never drop a known organization or infer one from a label. If neither
// side knows the organization, require continuity with this exact revision
// as additional evidence. Two unrelated replacements cannot establish it.
func (m *Manager) verifyRenewalIdentity(ctx context.Context, item domain.ClaudeAccount, status authStatus, before, after oauthCredential) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if status.LoggedIn == nil || !*status.LoggedIn ||
		!strings.EqualFold(item.Email, strings.TrimSpace(status.Email)) ||
		!strings.EqualFold(strings.TrimSpace(item.OrgName), strings.TrimSpace(status.OrgName)) {
		return ErrProfileConflict
	}
	items, err := m.List(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || matchHostAccount(items, status) != item.ID {
		return ErrProfileConflict
	}
	if strings.TrimSpace(item.OrgName) == "" && !renewalContinuity(before, after) {
		return ErrProfileConflict
	}
	return nil
}

func renewalContinuity(before, after oauthCredential) bool {
	return before.AccessToken != "" && before.AccessToken == after.AccessToken ||
		before.RefreshToken != "" && before.RefreshToken == after.RefreshToken
}

func (m *Manager) recheckCredential(ctx context.Context, item domain.ClaudeAccount, raw string) (verified string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	binary, err := workspace.ResolveNativeClaude(ctx, m.runner, m.binary, "")
	if err != nil {
		return "", err
	}
	dir, err := m.newProfile(ctx)
	if err != nil {
		return "", err
	}
	defer func() {
		if os.RemoveAll(dir) != nil {
			err = errors.Join(err, ErrCleanup)
		}
	}()
	status, verified, err := m.checkCredential(ctx, binary, dir, raw, nil)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err == nil && verified != raw {
		before, parseErr := parseCredential(raw)
		if parseErr != nil {
			return "", parseErr
		}
		after, parseErr := parseCredential(verified)
		if parseErr != nil {
			return "", parseErr
		}
		if before.AccessToken == after.AccessToken && before.RefreshToken == after.RefreshToken && before.ExpiresAt == after.ExpiresAt {
			return raw, nil
		}
		if err := m.verifyRenewalIdentity(ctx, item, status, before, after); err != nil {
			return "", err
		}
	}
	return verified, err
}

func (m *Manager) save(ctx context.Context, status authStatus, raw, label string) (domain.ClaudeAccount, error) {
	item, err := m.saveCredential(ctx, status, raw, label)
	if err != nil {
		return item, err
	}
	// Saving the login is complete even if the first quota query fails.
	if refreshed, err := m.refreshUsage(ctx, item.ID, false); err == nil {
		item = refreshed
	}
	return item, nil
}

func (m *Manager) saveCredential(ctx context.Context, status authStatus, raw, label string) (domain.ClaudeAccount, error) {
	select {
	case m.importGate <- struct{}{}:
		defer func() { <-m.importGate }()
	case <-ctx.Done():
		return domain.ClaudeAccount{}, ctx.Err()
	}
	existing, err := m.findImportAccount(ctx, status.Email, raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.ClaudeAccount{}, ErrStorage
	}
	now := time.Now().UTC()
	wasExisting := err == nil
	item := existing
	if wasExisting {
		if item.DeletionPending {
			return domain.ClaudeAccount{}, ErrDeletionPending
		}
		// Never wait for a Turn while holding the gate shared with other
		// imports and credential reconciliation.
		unlock, err := m.lockAccount(ctx, item.ID, false)
		if err != nil {
			if errors.Is(err, ErrInUse) {
				if current, lookupErr := m.store.ClaudeAccount(ctx, item.ID); lookupErr == nil && current.DeletionPending {
					return domain.ClaudeAccount{}, ErrDeletionPending
				}
			}
			return domain.ClaudeAccount{}, err
		}
		defer unlock()
		item, err = m.store.ClaudeAccount(ctx, item.ID)
		if err != nil {
			return domain.ClaudeAccount{}, ErrUnavailable
		}
		if item.DeletionPending {
			return domain.ClaudeAccount{}, ErrDeletionPending
		}
		// Deletion may have completed between lookup and lock acquisition.
		wasExisting = item.Status != domain.ClaudeAccountDeleted
		existing = item
	}
	if !wasExisting {
		if label == "" {
			label = status.Email
		}
		if label == "" {
			label = "Claude Code"
		}
		item = domain.ClaudeAccount{ID: domain.NewID("claude"), Email: status.Email, Label: label, CreatedAt: now}
	}
	if err := ctx.Err(); err != nil {
		return domain.ClaudeAccount{}, err
	}
	if item.OrgName != status.OrgName {
		item.Usage, item.UsageUpdatedAt, item.UsageError = nil, "", ""
	}
	item.OrgName, item.SubscriptionType, item.Status = status.OrgName, status.SubscriptionType, "ready"
	item.CredentialRef = "claude-account/" + item.ID + "/" + domain.NewID("credential")
	item.CredentialConfigured, item.UpdatedAt = true, now
	if err := m.secrets.PutClaudeCredential(item.CredentialRef, raw); err != nil {
		return domain.ClaudeAccount{}, ErrStorage
	}
	if wasExisting {
		err = m.store.ReplaceClaudeAccountCredential(ctx, item)
	} else {
		err = m.store.InsertClaudeAccount(ctx, item)
	}
	if err != nil {
		_ = m.secrets.DeleteClaudeCredential(item.CredentialRef)
		// Deletion can mark the row even while the import holds its lock.
		if wasExisting && errors.Is(err, sql.ErrNoRows) {
			return domain.ClaudeAccount{}, ErrDeletionPending
		}
		return domain.ClaudeAccount{}, ErrStorage
	}
	if wasExisting {
		_ = m.secrets.DeleteClaudeCredential(existing.CredentialRef)
		// A replaced credential may lift an auth or quota failure: the shared
		// model cooldown of this account starts over.
		_, _ = m.store.ClearModelCooldownsForClaudeAccount(ctx, item.ID)
	}
	return item, nil
}

func (m *Manager) findImportAccount(ctx context.Context, email, raw string) (domain.ClaudeAccount, error) {
	if email != "" {
		return m.store.ClaudeAccountByEmail(ctx, email)
	}
	// A standalone credentials file may have no account email. A repeated
	// import of the same refresh token still identifies that credential,
	// including while its account is pending deletion.
	incoming, err := parseCredential(raw)
	if err != nil {
		return domain.ClaudeAccount{}, err
	}
	if incoming.RefreshToken == "" {
		return domain.ClaudeAccount{}, sql.ErrNoRows
	}
	items, err := m.store.ListClaudeAccountsIncludingPending(ctx)
	if err != nil {
		return domain.ClaudeAccount{}, err
	}
	for _, item := range items {
		previous, _ := m.secrets.ClaudeCredential(item.CredentialRef)
		if token, err := parseCredential(previous); err == nil && token.RefreshToken == incoming.RefreshToken {
			return item, nil
		}
	}
	return domain.ClaudeAccount{}, sql.ErrNoRows
}
