package agyaccount

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

var (
	ErrAccountUnavailable = errors.New("agy account is missing or its credential is unavailable")
	ErrAccountStore       = errors.New("agy account storage operation failed")
)

type Manager struct {
	store     *store.Store
	secrets   *secrets.FileStore
	bootstrap func(context.Context, string) (string, error)
	mu        sync.Mutex // serializes changes to the catalog and their associated secret writes

	lockMu sync.Mutex
	locks  map[string]*accountLock

	loginMu         sync.Mutex
	logins          map[string]*loginSession
	agyBinary       string
	loginTTL        time.Duration
	maxActiveLogins int
	loginRetention  time.Duration
	localReader     func() ([]byte, error)
	localWriter     func([]byte) error
	now             func() time.Time

	usageMu          sync.Mutex // serializes host credential switches and quota checks
	lastUsageStarted time.Time
}

type accountLock struct {
	slot chan struct{}
	refs int
}

func New(database *store.Store, secrets *secrets.FileStore, bootstrap func(context.Context, string) (string, error)) *Manager {
	return &Manager{
		store: database, secrets: secrets, bootstrap: bootstrap, locks: make(map[string]*accountLock),
		logins: make(map[string]*loginSession), agyBinary: "agy", loginTTL: DefaultLoginTTL,
		maxActiveLogins: defaultActiveLogins, loginRetention: defaultLoginRetention,
		localReader: readLocalToken, now: time.Now,
	}
}

// SetAgyBinary configures the CLI used for login and quota checks on the AHA server host.
func (m *Manager) SetAgyBinary(binary string) { m.agyBinary = binary }

// SetLoginTTL shortens the login lifetime; production keeps the default.
func (m *Manager) SetLoginTTL(ttl time.Duration) {
	if ttl > 0 {
		m.loginTTL = ttl
	}
}

// SetMaxActiveLogins bounds simultaneous interactive logins; tests use it to
// exercise the cap without starting the production number of CLI processes.
func (m *Manager) SetMaxActiveLogins(limit int) {
	if limit > 0 {
		m.maxActiveLogins = limit
	}
}

// SetLoginRetention controls how long terminal login records stay readable
// before a new start prunes them.
func (m *Manager) SetLoginRetention(retention time.Duration) {
	if retention >= 0 {
		m.loginRetention = retention
	}
}

// SetLocalTokenReader replaces the platform credential reader in tests.
func (m *Manager) SetLocalTokenReader(reader func() ([]byte, error)) {
	if reader != nil {
		m.localReader = reader
	}
}

// SetLocalTokenWriter replaces the platform credential writer in tests.
func (m *Manager) SetLocalTokenWriter(writer func([]byte) error) {
	m.localWriter = writer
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
	m.mu.Lock()
	defer m.mu.Unlock()
	_, _, err := m.accountCredential(ctx, id)
	return err
}

func (m *Manager) accountCredential(ctx context.Context, id string) (domain.AgyAccount, string, error) {
	return readAccountCredential(ctx, id, m.store, m.secrets)
}

func readAccountCredential(ctx context.Context, id string, accounts agyAccountReader, credentials agyCredentialReader) (domain.AgyAccount, string, error) {
	item, err := readAvailableAccount(ctx, id, accounts)
	if err != nil {
		return domain.AgyAccount{}, "", err
	}
	credential, ok := credentials.AgyCredential(item.CredentialRef)
	if !ok {
		return domain.AgyAccount{}, "", ErrAccountUnavailable
	}
	return item, credential, nil
}

func readAvailableAccount(ctx context.Context, id string, accounts agyAccountReader) (domain.AgyAccount, error) {
	item, err := accounts.AgyAccount(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || item.DeletionPending || item.Status == domain.AgyAccountDeleted {
		return domain.AgyAccount{}, ErrAccountUnavailable
	}
	if err != nil {
		return domain.AgyAccount{}, ErrAccountStore
	}
	return item, nil
}

func (m *Manager) Delete(ctx context.Context, id string) error {
	// A running Turn owns the lock until synchronization finishes. Historical
	// Task, Agent, Turn and session references do not block deletion.
	unlock, err := m.lockAccount(ctx, id, false)
	if err != nil {
		return err
	}
	defer unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	item, err := m.store.MarkAgyAccountForDeletion(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return err
		}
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
	items, err := m.store.ListAgyAccountsIncludingDeleted(ctx)
	if err != nil {
		return ErrAccountStore
	}
	referenced := make(map[string]bool, len(items))
	var reconcileErr error
	for _, item := range items {
		referenced[item.CredentialRef] = true
		if item.Status == domain.AgyAccountDeleted || !item.DeletionPending {
			continue
		}
		if err := m.finishDeletion(ctx, item); err != nil {
			reconcileErr = err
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
