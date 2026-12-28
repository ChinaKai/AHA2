package codexaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

var ErrProfileConflict = errors.New("Codex account or profile changed")

type profileKey struct{ workspace, transport, dir string }

// Only the handle returned to this run can finish it. A path can be reused
// by another Turn after completion, including the one-shot assistant chat.
type Profile struct {
	key     profileKey
	source  domain.CodexAccount
	version uint64
}

func (p *Profile) Dir() string { return p.key.dir }

func (m *Manager) releaseProfile(p *Profile) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.profiles[p.key] == p {
		delete(m.profiles, p.key)
	}
}

func (m *Manager) PrepareProfile(
	ctx context.Context,
	accountID string,
	item domain.Workspace,
	workDir string,
	sessionID string,
) (*Profile, error) {
	unlock := m.LockAccount(accountID)
	defer unlock()
	account, err := m.store.CodexAccount(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("Codex 账号不存在: %w", err)
	}
	version := m.secrets.Revision(account.CredentialRef)
	authJSON, ok := m.secrets.Get(account.CredentialRef)
	if !ok || strings.TrimSpace(authJSON) == "" || version != m.secrets.Revision(account.CredentialRef) {
		return nil, fmt.Errorf("Codex 账号凭据未配置")
	}
	profileDir := runtimeProfileDir(item, workDir, sessionID)
	key := profileKey{item.ID, item.Transport, profileDir}
	profile := &Profile{key: key, source: account, version: version}
	m.mu.Lock()
	if m.profiles == nil {
		m.profiles = make(map[profileKey]*Profile)
	}
	if m.profiles[key] != nil {
		m.mu.Unlock()
		return nil, ErrProfileConflict
	}
	m.profiles[key] = profile
	m.mu.Unlock()
	prepared := false
	defer func() {
		if !prepared {
			m.releaseProfile(profile)
		}
	}()
	config := "cli_auth_credentials_store = \"file\"\n"
	if item.Transport == "native" {
		if workspace.HostCLIHome(profileDir, "codex") {
			return nil, ErrProfileConflict
		}
		if err := os.MkdirAll(profileDir, 0o700); err != nil {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if workspace.HostCLIHome(profileDir, "codex") {
			return nil, ErrProfileConflict
		}
		for _, name := range []string{"config.toml", "auth.json"} {
			info, statErr := os.Lstat(filepath.Join(profileDir, name))
			if !os.IsNotExist(statErr) && (statErr != nil || !info.Mode().IsRegular()) {
				return nil, ErrProfileConflict
			}
		}
		configFile := filepath.Join(profileDir, "config.toml")
		existing, err := os.ReadFile(configFile)
		switch {
		case os.IsNotExist(err):
			out, err := os.OpenFile(configFile, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
			if err != nil {
				return nil, ErrProfileConflict
			}
			_, writeErr := out.WriteString(config)
			if err := errors.Join(writeErr, out.Close()); err != nil {
				return nil, err
			}
		case err != nil || !bytes.Equal(existing, []byte(config)):
			return nil, ErrProfileConflict
		}
		if err := os.WriteFile(filepath.Join(profileDir, "auth.json"), []byte(authJSON), 0600); err != nil {
			return nil, err
		}
		prepared = true
		return profile, nil
	}
	runner := workspace.RunnerFor(item)
	for name, content := range map[string]string{"auth.json": authJSON, "config.toml": config} {
		target := workspace.JoinRemotePath(item, profileDir, name)
		if err := workspace.WriteRemoteTextFile(ctx, runner, target, content); err != nil {
			return nil, fmt.Errorf("写入 Codex 账号失败: %w", err)
		}
	}
	prepared = true
	return profile, nil
}

func (m *Manager) SyncProfile(ctx context.Context, id string, item domain.Workspace, p *Profile) error {
	if p == nil || id != p.source.ID || item.ID != p.key.workspace || item.Transport != p.key.transport {
		return ErrProfileConflict
	}
	unlock := m.LockAccount(id)
	defer unlock()
	m.mu.Lock()
	active := m.profiles[p.key] == p
	m.mu.Unlock()
	if !active {
		return ErrProfileConflict
	}
	defer m.releaseProfile(p)
	if err := ctx.Err(); err != nil {
		return err
	}
	var data []byte
	var err error
	if item.Transport == "native" {
		if workspace.HostCLIHome(p.Dir(), "codex") {
			return ErrProfileConflict
		}
		path := filepath.Join(p.Dir(), "auth.json")
		info, statErr := os.Lstat(path)
		if statErr != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return ErrProfileConflict
		}
		data, err = os.ReadFile(path)
	} else {
		var content string
		content, err = workspace.ReadRemoteTextFile(ctx, workspace.RunnerFor(item), workspace.JoinRemotePath(item, p.Dir(), "auth.json"))
		data = []byte(content)
	}
	if err != nil || len(data) > 1<<20 || ctx.Err() != nil {
		return ErrProfileConflict
	}
	a, err := m.store.CodexAccount(ctx, id)
	if err != nil || a.CredentialRef != p.source.CredentialRef || a.AccountID != p.source.AccountID || !strings.EqualFold(a.Email, p.source.Email) || !a.CreatedAt.Equal(p.source.CreatedAt) || !a.CredentialConfigured {
		return ErrProfileConflict
	}
	current, ok := m.secrets.Get(a.CredentialRef)
	if !ok || m.secrets.Revision(a.CredentialRef) != p.version {
		return ErrProfileConflict
	}
	// An unchanged profile must not invalidate a concurrent, genuine renewal.
	if !bytes.Equal(bytes.TrimSpace(data), bytes.TrimSpace([]byte(current))) {
		metadata, err := parseAuth(data)
		if err != nil || !matchesProfile(a, metadata) {
			return ErrProfileConflict
		}
		original, err := parseAuth([]byte(current))
		if err != nil || !matchesProfile(a, original) {
			return ErrProfileConflict
		}
		normalized, _ := json.Marshal(metadata.Raw)
		previous, _ := json.Marshal(original.Raw)
		if !bytes.Equal(previous, normalized) {
			if ctx.Err() != nil || m.secrets.ReplaceIfVersion(a.CredentialRef, p.version, string(normalized)) != nil {
				return ErrProfileConflict
			}
		}
	}
	return m.store.TouchCodexAccount(ctx, a, time.Now().UTC())
}

func matchesProfile(a domain.CodexAccount, meta parsedAuth) bool {
	if a.AccountID == "" || a.AccountID != meta.AccountID || a.Email == "" || !strings.EqualFold(a.Email, meta.Email) {
		return false
	}
	if mode := stringClaim(meta.Raw, "auth_mode"); mode != "" && mode != "chatgpt" {
		return false
	}
	if stringClaim(meta.Raw, "OPENAI_API_KEY", "personal_access_token") != "" {
		return false
	}
	tokens, _ := meta.Raw["tokens"].(map[string]any)
	if stringClaim(tokens, "account_id") != a.AccountID || stringClaim(tokens, "access_token") == "" {
		return false
	}
	claims := jwtClaims(stringClaim(tokens, "access_token"))
	auth, _ := claims["https://api.openai.com/auth"].(map[string]any)
	if scope := stringClaim(auth, "chatgpt_account_id", "account_id"); scope != "" && scope != a.AccountID {
		return false
	}
	if email := stringClaim(claims, "email"); email != "" && !strings.EqualFold(email, meta.Email) {
		return false
	}
	return true
}
