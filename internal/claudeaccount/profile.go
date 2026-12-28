package claudeaccount

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

var ErrProfileConflict = errors.New("Claude account or task profile changed")

// The task handle belongs to the manager that prepared it. Copies share
// both the completion guard and the workspace cleanup receipt.
type Profile struct {
	output workspace.ClaudeProfile
	source *profileSource
}

func (p Profile) ReadCredential(ctx context.Context, maxBytes int) (string, error) {
	return p.output.ReadCredential(ctx, maxBytes)
}
func (p Profile) RemoveCredential(ctx context.Context) error {
	return p.output.RemoveCredential(ctx)
}

type profileSource struct {
	manager   *Manager
	account   domain.ClaudeAccount
	version   uint64
	runner    workspace.Runner
	directory string
	finished  atomic.Bool
}

// The Turn holds the account lock through preparation, execution and sync.
func (m *Manager) PrepareProfile(ctx context.Context, id string, item domain.Workspace, runner workspace.Runner, directory string) (Profile, error) {
	if err := ctx.Err(); err != nil {
		return Profile{}, err
	}
	account, err := m.activeAccount(ctx, id)
	if err != nil {
		return Profile{}, err
	}
	version := m.secrets.Revision(account.CredentialRef)
	raw, ok := m.secrets.ClaudeCredential(account.CredentialRef)
	if !ok || account.Status != "ready" || version != m.secrets.Revision(account.CredentialRef) {
		return Profile{}, ErrUnavailable
	}
	if _, err := parseCredential(raw); err != nil {
		return Profile{}, err
	}
	output, err := workspace.PrepareClaudeProfile(ctx, item, runner, directory, raw)
	return Profile{output, &profileSource{manager: m, account: account, version: version, runner: runner, directory: directory}}, err
}

func (m *Manager) verifyRotation(ctx context.Context, p Profile, current string) error {
	src := p.source
	item := src.account
	if strings.TrimSpace(item.OrgName) == "" || strings.TrimSpace(item.Email) == "" {
		return ErrProfileConflict
	}
	binary, err := workspace.ResolveNativeClaude(ctx, src.runner, m.binary, src.directory)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return ErrProfileConflict
	}
	env := workspace.HostLoginEnvironment()
	env["CLAUDE_CONFIG_DIR"] = src.directory
	workspace.ManagedClaudeEnvironment(env)
	status, err := verifyStatusOn(ctx, src.runner, binary, src.directory, env)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if err != nil || !strings.EqualFold(item.OrgName, strings.TrimSpace(status.OrgName)) {
		return ErrProfileConflict
	}
	items, err := m.List(ctx)
	if err != nil || matchHostAccount(items, status) != item.ID {
		return ErrProfileConflict
	}
	again, err := p.ReadCredential(ctx, MaxCredentialBytes)
	if err != nil || current != again {
		return ErrProfileConflict
	}
	return nil
}

func (m *Manager) SyncProfile(ctx context.Context, id string, profile Profile) (err error) {
	src := profile.source
	if src == nil || src.manager != m || src.account.ID != id || !src.finished.CompareAndSwap(false, true) {
		return ErrProfileConflict
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer cancel()
		err = errors.Join(err, profile.RemoveCredential(cleanup))
	}()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	item, err := m.store.ClaudeAccount(ctx, id)
	if err != nil {
		return ErrUnavailable
	}
	// A Turn that already used this profile still finishes normally. Its
	// local credential is removed even when account deletion skips the sync.
	if item.DeletionPending || item.Status == domain.ClaudeAccountDeleted {
		return nil
	}
	if item.CredentialRef != src.account.CredentialRef || item.Email != src.account.Email || item.OrgName != src.account.OrgName || !item.CreatedAt.Equal(src.account.CreatedAt) || m.secrets.Revision(item.CredentialRef) != src.version {
		return ErrProfileConflict
	}
	current, err := profile.ReadCredential(ctx, MaxCredentialBytes)
	if err != nil {
		return err
	}
	refreshed, err := parseCredential(current)
	if err != nil {
		return err
	}
	raw, ok := m.secrets.ClaudeCredential(item.CredentialRef)
	if !item.CredentialConfigured || !ok {
		return ErrUnavailable
	}
	original, err := parseCredential(raw)
	if err != nil {
		return err
	}
	if refreshed.AccessToken != original.AccessToken || refreshed.RefreshToken != original.RefreshToken || refreshed.ExpiresAt != original.ExpiresAt {
		if refreshed.ExpiresAt <= time.Now().UnixMilli() || refreshed.ExpiresAt < original.ExpiresAt {
			return ErrInvalidCredential
		}
		if err := m.verifyRotation(ctx, profile, current); err != nil {
			return err
		}
		active, err := m.activeAccount(ctx, id)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || active.CredentialRef != item.CredentialRef || active.Email != item.Email || active.OrgName != item.OrgName {
			return ErrProfileConflict
		}
		if err := m.secrets.ReplaceClaudeCredential(item.CredentialRef, src.version, current); err != nil {
			return ErrProfileConflict
		}
		if err := m.store.NoteNativeRefresh(ctx, "claude", item.ID, item.CredentialRef, time.Now().UTC()); err != nil {
			return ErrStorage
		}
	}
	// The marker may have committed while the local profile was being read.
	if err := m.store.TouchClaudeAccount(ctx, id, time.Now().UTC()); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ErrStorage
	}
	return nil
}
