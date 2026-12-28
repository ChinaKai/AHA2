package agyaccount

import (
	"context"
	"errors"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

var ErrProfileIdentityMismatch = errors.New("agy profile token identity does not match the selected account")

// PrepareProfile and SyncProfile are called while the Turn owns the account
// lock. A profile belongs to one backend session, which can resume only with
// the account that created it.
func (m *Manager) PrepareProfile(ctx context.Context, accountID string, runner workspace.Runner, sessionID string) (workspace.AgyProfile, error) {
	item, credential, err := m.accountCredential(ctx, accountID)
	if err != nil {
		return workspace.AgyProfile{}, err
	}
	identity, err := parseToken([]byte(credential))
	if err != nil {
		return workspace.AgyProfile{}, err
	}
	if identity.email != item.Email {
		return workspace.AgyProfile{}, ErrProfileIdentityMismatch
	}
	return workspace.PrepareAgyProfile(ctx, runner, sessionID, credential)
}

func (m *Manager) SyncProfile(ctx context.Context, accountID string, profile workspace.AgyProfile) error {
	current, err := profile.ReadToken(ctx, MaxTokenBytes)
	if err != nil {
		return errors.Join(err, profile.RemoveToken(ctx))
	}
	identity, err := parseToken([]byte(current))
	if err != nil {
		return errors.Join(err, profile.RemoveToken(ctx))
	}

	m.mu.Lock()
	item, previous, err := m.accountCredential(ctx, accountID)
	if err == nil && identity.email != item.Email {
		err = ErrProfileIdentityMismatch
	}
	if err != nil {
		m.mu.Unlock()
		return errors.Join(err, profile.RemoveToken(ctx))
	}
	if current != previous {
		if err := m.secrets.PutAgyCredential(item.CredentialRef, current); err != nil {
			m.mu.Unlock()
			// Preserve the host's refreshed copy if encrypted storage failed.
			return ErrAccountStore
		}
		if err := m.noteProfileRefresh(ctx, item, previous, current); err != nil {
			m.mu.Unlock()
			return errors.Join(err, profile.RemoveToken(ctx))
		}
	}
	err = m.store.TouchAgyAccount(ctx, item.ID, time.Now().UTC())
	m.mu.Unlock()
	if err != nil {
		err = ErrAccountStore
	}
	return errors.Join(err, profile.RemoveToken(ctx))
}

// Reformatting or changing a device-only field is not a token rotation.
func (m *Manager) noteProfileRefresh(ctx context.Context, item domain.AgyAccount, previous, current string) error {
	before, _, _, _ := PortableCredential(previous, item.Email, "")
	after, _, _, _ := PortableCredential(current, item.Email, "")
	if before != after {
		if err := m.store.NoteNativeRefresh(ctx, "agy", item.ID, item.CredentialRef, time.Now().UTC()); err != nil {
			return ErrAccountStore
		}
	}
	return nil
}
