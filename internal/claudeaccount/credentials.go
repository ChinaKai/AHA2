package claudeaccount

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
	LoggedIn         bool   `json:"loggedIn"`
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
		if value == "" || len(value) > 8192 || strings.ContainsAny(value, " \t\r\n\x00") {
			return oauthCredential{}, ErrInvalidCredential
		}
	}
	if item.ExpiresAt <= 0 {
		return oauthCredential{}, ErrInvalidCredential
	}
	return item, nil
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
		if !validLabel(*value) || strings.Contains(*value, oauth.AccessToken) || strings.Contains(*value, oauth.RefreshToken) {
			*value = ""
		}
	}
	if address, err := mail.ParseAddress(status.Email); err != nil || address.Address != status.Email {
		status.Email = ""
	}
	if status.SubscriptionType == "" && validLabel(oauth.SubscriptionType) &&
		!strings.Contains(oauth.SubscriptionType, oauth.AccessToken) && !strings.Contains(oauth.SubscriptionType, oauth.RefreshToken) {
		status.SubscriptionType = oauth.SubscriptionType
	}
	return status, string(encoded), nil
}

func (m *Manager) verifyStatus(ctx context.Context, binary, dir string, env map[string]string) (authStatus, error) {
	result, err := m.runner.Run(ctx, workspace.Command{
		Executable: binary, Args: []string{"auth", "status", "--json"}, Dir: dir, Env: env,
		Timeout: 20 * time.Second, OutputLimit: 32 << 10, KillTree: true,
	}, nil)
	var status authStatus
	if err != nil || result.ExitCode != 0 || json.Unmarshal([]byte(result.Stdout), &status) != nil ||
		!status.LoggedIn || (status.AuthMethod != "" && status.AuthMethod != "claude.ai") {
		return authStatus{}, ErrInvalidCredential
	}
	return status, nil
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

func (m *Manager) save(ctx context.Context, status authStatus, raw, label string) (domain.ClaudeAccount, error) {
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
		unlock, err := m.LockAccount(ctx, item.ID)
		if err != nil {
			return domain.ClaudeAccount{}, err
		}
		defer unlock()
		item, err = m.store.ClaudeAccount(ctx, item.ID)
		if err != nil || item.DeletionPending {
			return domain.ClaudeAccount{}, ErrUnavailable
		}
		existing = item
	} else {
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
		return domain.ClaudeAccount{}, ErrStorage
	}
	if wasExisting {
		_ = m.secrets.DeleteClaudeCredential(existing.CredentialRef)
	}
	return item, nil
}

func (m *Manager) findImportAccount(ctx context.Context, email, raw string) (domain.ClaudeAccount, error) {
	if email != "" {
		return m.store.ClaudeAccountByEmail(ctx, email)
	}
	// A standalone credentials file may have no account email. A repeated
	// import of the same refresh token still identifies that credential.
	incoming, err := parseCredential(raw)
	if err != nil {
		return domain.ClaudeAccount{}, err
	}
	items, err := m.store.ListClaudeAccounts(ctx)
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

func (m *Manager) Refresh(ctx context.Context, id string) (item domain.ClaudeAccount, err error) {
	unlock, err := m.LockAccount(ctx, id)
	if err != nil {
		return item, err
	}
	defer unlock()
	item, raw, err := m.credential(ctx, id)
	if err != nil {
		return item, err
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
	_, verified, err := m.checkCredential(ctx, binary, dir, raw, nil)
	if ctx.Err() != nil {
		return item, ctx.Err()
	}
	status := "ready"
	if errors.Is(err, ErrInvalidCredential) {
		status = "invalid"
	} else if err != nil {
		return item, err
	}
	if status == "ready" && raw != verified && m.secrets.PutClaudeCredential(item.CredentialRef, verified) != nil {
		return item, ErrStorage
	}
	if m.store.UpdateClaudeAccountStatus(ctx, id, status, time.Now().UTC()) != nil {
		return item, ErrStorage
	}
	return m.store.ClaudeAccount(ctx, id)
}
