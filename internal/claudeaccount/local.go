package claudeaccount

import (
	"context"
	"encoding/json"
	"errors"
	"net/mail"
	"path/filepath"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

// Labels and OAuth token equality do not identify a Claude subscription.
// A fresh native status must report exactly one matching catalog identity.
func matchHostAccount(items []domain.ClaudeAccount, status authStatus) string {
	email := strings.TrimSpace(status.Email)
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email || status.AuthMethod != "claude.ai" {
		return ""
	}
	var id string
	for _, item := range items {
		if item.DeletionPending || item.Status == domain.ClaudeAccountDeleted || !strings.EqualFold(item.Email, email) {
			continue
		}
		if id != "" || (item.OrgName != "" && !strings.EqualFold(item.OrgName, strings.TrimSpace(status.OrgName))) {
			return ""
		}
		id = item.ID
	}
	return id
}

func (m *Manager) hostStatus(ctx context.Context, binary, dir string) (authStatus, error) {
	env := workspace.HostLoginEnvironment()
	workspace.ManagedClaudeEnvironment(env)
	// Leave CLAUDE_CONFIG_DIR untouched. This is the CLI's own native
	// status, not an import or a check against a copied managed profile.
	return m.verifyStatus(ctx, binary, dir, env)
}

func (m *Manager) LocalAccountID(ctx context.Context, items []domain.ClaudeAccount) string {
	if len(items) == 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	dir, err := m.home()
	if err != nil {
		return ""
	}
	binary, err := workspace.ResolveNativeClaude(ctx, m.runner, m.binary, dir)
	if err != nil {
		return ""
	}
	status, err := m.hostStatus(ctx, binary, dir)
	if err != nil {
		return ""
	}
	return matchHostAccount(items, status)
}

func (m *Manager) CheckHostLogin(ctx context.Context, id, email, org string, authorize bool) error {
	release, err := m.BeginHostLogin()
	if err != nil {
		return err
	}
	defer release()
	unlock, err := m.lockAccount(ctx, id, false)
	if err != nil {
		return workspace.ErrHostLoginBusy
	}
	defer unlock()
	target, err := m.activeAccount(ctx, id)
	if err != nil || target.Email != email || target.OrgName != org {
		return workspace.ErrHostLoginTarget
	}
	items, err := m.List(ctx)
	if err != nil || matchHostAccount(items, authStatus{Email: email, OrgName: org, AuthMethod: "claude.ai"}) != id {
		return workspace.ErrHostLoginUnknown
	}
	dir, err := m.home()
	if err != nil {
		return workspace.ErrHostLoginUnavailable
	}
	binary, err := workspace.ResolveNativeClaude(ctx, m.runner, m.binary, dir)
	if err != nil {
		return workspace.ErrHostLoginUnavailable
	}
	if authorize {
		if err := workspace.RunHostLogin(ctx, m.runner, binary, dir, true); err != nil {
			return err
		}
	}
	status, err := m.hostStatus(ctx, binary, dir)
	if err != nil || status.AuthMethod != "claude.ai" || strings.TrimSpace(status.Email) == "" {
		return workspace.ErrHostLoginUnknown
	}
	if !strings.EqualFold(email, strings.TrimSpace(status.Email)) {
		return workspace.ErrHostLoginMismatch
	}
	items, err = m.List(ctx)
	if err != nil || matchHostAccount(items, status) != id {
		return workspace.ErrHostLoginUnknown
	}
	return ctx.Err()
}

func (m *Manager) SwitchHostProfile(ctx context.Context, r workspace.ProfileRequest, selection workspace.ProfileSelection) (workspace.ProfilePreview, error) {
	var empty workspace.ProfilePreview
	release, err := m.BeginHostLogin()
	if err != nil {
		return empty, err
	}
	defer release()
	unlock, err := m.lockAccount(ctx, r.ID, false)
	if err != nil {
		return empty, workspace.ErrHostLoginBusy
	}
	defer unlock()
	home, err := m.home()
	if err != nil {
		return empty, workspace.ErrHostLoginUnavailable
	}
	binary, err := workspace.ResolveNativeClaude(ctx, m.runner, m.binary, home)
	if err != nil {
		return empty, workspace.ErrHostLoginUnavailable
	}
	profiles := workspace.HostProfiles{Home: home, Provider: "claude", Selection: selection}
	profiles.Validate = func(ctx context.Context) error {
		target, err := m.activeAccount(ctx, r.ID)
		if err != nil || target.Email != r.Email || target.OrgName != r.Scope || target.Status != "ready" || !target.CredentialConfigured {
			return workspace.ErrHostLoginTarget
		}
		items, err := m.List(ctx)
		if err != nil || matchHostAccount(items, authStatus{Email: r.Email, OrgName: r.Scope, AuthMethod: "claude.ai"}) != r.ID {
			return workspace.ErrHostLoginUnknown
		}
		return nil
	}
	profiles.Login = func(ctx context.Context, dir string) error {
		return workspace.RunProfileLogin(ctx, m.runner, binary, home, true, dir)
	}
	profiles.Probe = func(ctx context.Context, dir string, native bool) (workspace.ProfileIdentity, error) {
		var identity workspace.ProfileIdentity
		env := workspace.HostLoginEnvironment()
		if !native {
			env["CLAUDE_CONFIG_DIR"] = dir
			if dir == filepath.Join(home, ".claude") {
				env["CLAUDE_CONFIG_DIR"] = ""
			}
		}
		status, err := m.verifyStatus(ctx, binary, home, env)
		if status.ConfigDirectory == "" || !strings.EqualFold(filepath.Clean(status.ConfigDirectory), dir) {
			return identity, workspace.ErrProfileUnsupported
		}
		if errors.Is(err, errClaudeLoggedOut) {
			return identity, nil
		}
		if err != nil {
			return identity, workspace.ErrHostLoginUnknown
		}
		items, err := m.List(ctx)
		if err != nil {
			return identity, workspace.ErrHostLoginUnknown
		}
		id := matchHostAccount(items, status)
		for _, item := range items {
			if item.ID != id {
				continue
			}
			if item.OrgName == "" || strings.TrimSpace(status.OrgID) == "" {
				return identity, workspace.ErrProfileUnsupported
			}
			identity = workspace.ProfileIdentity{ID: id, Display: item.Email + " · " + item.OrgName, Organization: status.OrgID}
			if len(status.LoginExpiresAt) > 0 && string(status.LoginExpiresAt) != "null" {
				var expiry time.Time
				if json.Unmarshal(status.LoginExpiresAt, &expiry) != nil {
					return identity, workspace.ErrHostLoginUnknown
				}
				identity.Expired = !expiry.After(time.Now())
			}
			return identity, nil
		}
		return identity, workspace.ErrHostLoginUnknown
	}
	return m.SelectProfile(ctx, profiles, r)
}
