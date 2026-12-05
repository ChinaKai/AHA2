package agyaccount

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

var (
	ErrAccountUnavailable = errors.New("agy account is missing or its credential is unavailable")
	ErrAccountStore       = errors.New("agy account storage operation failed")
	ErrLocalUnsupported   = errors.New("local agy login import requires an AHA server on Linux or macOS")
	ErrLocalRead          = errors.New("could not read the AHA server's local agy token file")
)

type Manager struct {
	store   *store.Store
	secrets *secrets.FileStore
	mu      sync.Mutex // serializes changes to the catalog and their associated secret writes

	lockMu sync.Mutex
	locks  map[string]*accountLock
}

type accountLock struct {
	slot chan struct{}
	refs int
}

func New(database *store.Store, secrets *secrets.FileStore) *Manager {
	return &Manager{store: database, secrets: secrets, locks: make(map[string]*accountLock)}
}

// LockAccount holds exclusive access through profile preparation, execution and
// synchronization. Waiting for another Turn is interruptible.
func (m *Manager) LockAccount(ctx context.Context, id string) (func(), error) {
	return m.lockAccount(ctx, id, true)
}

func (m *Manager) lockAccount(ctx context.Context, id string, wait bool) (func(), error) {
	m.lockMu.Lock()
	lock := m.locks[id]
	if lock == nil {
		lock = &accountLock{slot: make(chan struct{}, 1)}
		m.locks[id] = lock
	}
	lock.refs++
	m.lockMu.Unlock()
	releaseRef := func() {
		m.lockMu.Lock()
		defer m.lockMu.Unlock()
		lock.refs--
		if lock.refs == 0 {
			delete(m.locks, id)
		}
	}
	select {
	case lock.slot <- struct{}{}:
	default:
		if !wait {
			releaseRef()
			return nil, store.ErrAgyAccountInUse
		}
		select {
		case lock.slot <- struct{}{}:
		case <-ctx.Done():
			releaseRef()
			return nil, ctx.Err()
		}
	}
	unlock := func() {
		<-lock.slot
		releaseRef()
	}
	if err := ctx.Err(); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

func (m *Manager) List(ctx context.Context) ([]domain.AgyAccount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	items, err := m.store.ListAgyAccounts(ctx)
	if err != nil {
		return nil, ErrAccountStore
	}
	result := make([]domain.AgyAccount, 0, len(items))
	for _, item := range items {
		if !item.DeletionPending {
			_, item.CredentialConfigured = m.secrets.AgyCredential(item.CredentialRef)
			result = append(result, item)
		}
	}
	return result, nil
}

func (m *Manager) Select(ctx context.Context, id string) error {
	_, _, err := m.accountCredential(ctx, id)
	return err
}

func (m *Manager) accountCredential(ctx context.Context, id string) (domain.AgyAccount, string, error) {
	item, err := m.store.AgyAccount(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || item.DeletionPending {
		return domain.AgyAccount{}, "", ErrAccountUnavailable
	}
	if err != nil {
		return domain.AgyAccount{}, "", ErrAccountStore
	}
	credential, ok := m.secrets.AgyCredential(item.CredentialRef)
	if !ok {
		return domain.AgyAccount{}, "", ErrAccountUnavailable
	}
	return item, credential, nil
}

func LocalImportSupported() bool {
	return runtime.GOOS == "linux" || runtime.GOOS == "darwin"
}

func (m *Manager) ImportLocal(ctx context.Context) (domain.AgyAccount, error) {
	if !LocalImportSupported() {
		return domain.AgyAccount{}, ErrLocalUnsupported
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return domain.AgyAccount{}, ErrLocalRead
	}
	data, err := readTokenFile(filepath.Join(home, ".gemini", tokenDirectory, tokenFilename))
	if err != nil {
		return domain.AgyAccount{}, err
	}
	return m.Import(ctx, data, "")
}

func readTokenFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, ErrLocalRead
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, ErrLocalRead
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, MaxTokenBytes+1))
	if err != nil {
		return nil, ErrLocalRead
	}
	return data, nil
}

func (m *Manager) Import(ctx context.Context, data []byte, label string) (domain.AgyAccount, error) {
	identity, err := parseToken(data)
	if err != nil {
		return domain.AgyAccount{}, err
	}
	label = strings.TrimSpace(label)
	if label == "" {
		label = identity.email
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	items, err := m.store.ListAgyAccounts(ctx)
	if err != nil {
		return domain.AgyAccount{}, ErrAccountStore
	}
	for _, item := range items {
		if item.Email != identity.email || item.DeletionPending {
			continue
		}
		value, ok := m.secrets.AgyCredential(item.CredentialRef)
		if !ok {
			continue
		}
		if existing, err := parseToken([]byte(value)); err == nil && existing == identity {
			// Re-importing an older export must preserve the working credential.
			item.CredentialConfigured = true
			return item, nil
		}
	}
	now := time.Now().UTC()
	item := domain.AgyAccount{
		ID: domain.NewID("agy-account"), Label: label, Email: identity.email,
		CredentialConfigured: true, CreatedAt: now, UpdatedAt: now,
	}
	item.CredentialRef = "agy-account/" + item.ID + "/token"
	if err := m.secrets.PutAgyCredential(item.CredentialRef, string(data)); err != nil {
		return domain.AgyAccount{}, ErrAccountStore
	}
	if err := m.store.InsertAgyAccount(context.WithoutCancel(ctx), item); err != nil {
		// Reconcile also removes orphaned secrets if the process was interrupted.
		_ = m.secrets.DeleteAgyCredential(item.CredentialRef)
		return domain.AgyAccount{}, ErrAccountStore
	}
	return item, nil
}

func (m *Manager) Delete(ctx context.Context, id string) error {
	// A running Turn owns the lock until synchronization finishes. Return a
	// conflict right away, then use the store's reference check when idle.
	unlock, err := m.lockAccount(ctx, id, false)
	if err != nil {
		return err
	}
	defer unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	item, err := m.store.MarkAgyAccountForDeletion(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, store.ErrAgyAccountInUse) {
		return err
	}
	if err != nil {
		return ErrAccountStore
	}
	return m.finishDeletion(context.WithoutCancel(ctx), item)
}

func (m *Manager) finishDeletion(ctx context.Context, item domain.AgyAccount) error {
	if err := m.secrets.DeleteAgyCredential(item.CredentialRef); err != nil {
		return ErrAccountStore
	}
	if err := m.store.FinishAgyAccountDeletion(ctx, item.ID); err != nil {
		return ErrAccountStore
	}
	return nil
}

// Reconcile finishes interrupted deletes and removes credentials left by an
// interrupted import. Run at startup before the manager is exposed.
func (m *Manager) Reconcile(ctx context.Context) error {
	items, err := m.store.ListAgyAccounts(ctx)
	if err != nil {
		return ErrAccountStore
	}
	referenced := make(map[string]bool, len(items))
	var reconcileErr error
	for _, item := range items {
		referenced[item.CredentialRef] = true
		if item.DeletionPending {
			if err := m.finishDeletion(ctx, item); err != nil {
				reconcileErr = err
			}
		}
	}
	for _, ref := range m.secrets.AgyCredentialRefs() {
		if !referenced[ref] {
			if err := m.secrets.DeleteAgyCredential(ref); err != nil {
				reconcileErr = ErrAccountStore
			}
		}
	}
	return reconcileErr
}
