package claudeaccount

import (
	"context"
	"errors"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

// The Turn holds the account lock through preparation, execution and sync.
func (m *Manager) PrepareProfile(ctx context.Context, id string, item domain.Workspace, runner workspace.Runner, directory string) (workspace.ClaudeProfile, error) {
	account, raw, err := m.credential(ctx, id)
	if err != nil {
		return workspace.ClaudeProfile{}, err
	}
	if account.Status != "ready" {
		return workspace.ClaudeProfile{}, ErrUnavailable
	}
	if _, err := parseCredential(raw); err != nil {
		return workspace.ClaudeProfile{}, err
	}
	return workspace.PrepareClaudeProfile(ctx, item, runner, directory, raw)
}

func (m *Manager) SyncProfile(ctx context.Context, id string, profile workspace.ClaudeProfile) (err error) {
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer cancel()
		err = errors.Join(err, profile.RemoveCredential(cleanup))
	}()
	current, err := profile.ReadCredential(ctx, MaxCredentialBytes)
	if err != nil {
		return err
	}
	refreshed, err := parseCredential(current)
	if err != nil {
		return err
	}
	item, raw, err := m.credential(ctx, id)
	if err != nil {
		return err
	}
	original, err := parseCredential(raw)
	if err != nil {
		return err
	}
	if refreshed.AccessToken != original.AccessToken || refreshed.RefreshToken != original.RefreshToken {
		if refreshed.ExpiresAt <= time.Now().UnixMilli() || refreshed.ExpiresAt < original.ExpiresAt {
			return ErrInvalidCredential
		}
		if m.secrets.PutClaudeCredential(item.CredentialRef, current) != nil {
			return ErrStorage
		}
	}
	if m.store.TouchClaudeAccount(ctx, id, time.Now().UTC()) != nil {
		return ErrStorage
	}
	return nil
}
