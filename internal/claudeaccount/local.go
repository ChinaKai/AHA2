package claudeaccount

import (
	"context"
	"net/mail"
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
	begin := m.BeginHostLogin
	if authorize {
		begin = m.BeginOwnerSwitch
	}
	release, err := begin()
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
		if err := workspace.RunHostLogin(ctx, m.runner, binary, dir, target.Email); err != nil {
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
