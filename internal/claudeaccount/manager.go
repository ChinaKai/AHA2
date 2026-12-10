package claudeaccount

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

var (
	ErrUnavailable  = errors.New("selected Claude account is unavailable")
	ErrInUse        = errors.New("Claude account is running a Turn or refreshing usage")
	ErrStorage      = errors.New("could not update Claude account storage")
	ErrInvalidLabel = errors.New("Claude account label must contain 1 to 120 characters")
)

type Proxy interface {
	ApplyEnvironment(context.Context, map[string]string) error
}

type Manager struct {
	ctx           context.Context
	store         *store.Store
	secrets       *secrets.FileStore
	binary        string
	proxy         Proxy
	runner        workspace.Runner
	home          func() (string, error)
	usageEndpoint string

	locksMu    sync.Mutex
	locks      map[string]*accountLock
	importGate chan struct{}
	loginMu    sync.Mutex
	logins     map[string]*loginSession
	loginTTL   time.Duration
}

type accountLock struct {
	slot  chan struct{}
	users int
}

type Option func(*Manager)

func WithUsageEndpoint(endpoint string) Option {
	return func(m *Manager) { m.usageEndpoint = endpoint }
}

func New(ctx context.Context, database *store.Store, secretStore *secrets.FileStore, binary string, proxy Proxy, options ...Option) *Manager {
	m := &Manager{
		ctx: ctx, store: database, secrets: secretStore, binary: binary, proxy: proxy,
		runner: workspace.LocalRunner{}, home: os.UserHomeDir, importGate: make(chan struct{}, 1),
		locks: map[string]*accountLock{}, logins: map[string]*loginSession{}, loginTTL: 5 * time.Minute,
		usageEndpoint: defaultUsageEndpoint,
	}
	for _, option := range options {
		option(m)
	}
	return m
}

func (m *Manager) LockAccount(ctx context.Context, id string) (func(), error) {
	return m.lockAccount(ctx, id, true)
}

func (m *Manager) lockAccount(ctx context.Context, id string, wait bool) (func(), error) {
	m.locksMu.Lock()
	lock := m.locks[id]
	if lock == nil {
		lock = &accountLock{slot: make(chan struct{}, 1)}
		m.locks[id] = lock
	}
	lock.users++
	m.locksMu.Unlock()

	release := func() {
		m.locksMu.Lock()
		defer m.locksMu.Unlock()
		lock.users--
		if lock.users == 0 {
			delete(m.locks, id)
		}
	}
	if wait {
		select {
		case lock.slot <- struct{}{}:
		case <-ctx.Done():
			release()
			return nil, ctx.Err()
		}
	} else {
		select {
		case lock.slot <- struct{}{}:
		default:
			release()
			return nil, ErrInUse
		}
	}
	unlock := func() { <-lock.slot; release() }
	if err := ctx.Err(); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

func (m *Manager) List(ctx context.Context) ([]domain.ClaudeAccount, error) {
	items, err := m.store.ListClaudeAccounts(ctx)
	if err != nil {
		return nil, ErrStorage
	}
	result := make([]domain.ClaudeAccount, 0, len(items))
	for _, item := range items {
		_, item.CredentialConfigured = m.secrets.ClaudeCredential(item.CredentialRef)
		if !item.CredentialConfigured {
			item.Status = "unavailable"
		}
		result = append(result, item)
	}
	return result, nil
}

func (m *Manager) credential(ctx context.Context, id string) (domain.ClaudeAccount, string, error) {
	item, err := m.store.ClaudeAccount(ctx, id)
	if err != nil || item.DeletionPending || item.Status == domain.ClaudeAccountDeleted || !item.CredentialConfigured {
		return domain.ClaudeAccount{}, "", ErrUnavailable
	}
	raw, ok := m.secrets.ClaudeCredential(item.CredentialRef)
	if !ok {
		return domain.ClaudeAccount{}, "", ErrUnavailable
	}
	return item, raw, nil
}

func (m *Manager) Select(ctx context.Context, id string) error {
	item, _, err := m.credential(ctx, id)
	if err == nil && item.Status != "ready" {
		return ErrUnavailable
	}
	return err
}

func (m *Manager) Rename(ctx context.Context, id, label string) (domain.ClaudeAccount, error) {
	label = strings.TrimSpace(label)
	if !validLabel(label) || label == "" {
		return domain.ClaudeAccount{}, ErrInvalidLabel
	}
	if err := m.store.RenameClaudeAccount(ctx, id, label); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ClaudeAccount{}, ErrUnavailable
		}
		return domain.ClaudeAccount{}, ErrStorage
	}
	item, err := m.store.ClaudeAccount(ctx, id)
	if err != nil {
		return domain.ClaudeAccount{}, ErrUnavailable
	}
	_, item.CredentialConfigured = m.secrets.ClaudeCredential(item.CredentialRef)
	return item, nil
}

func (m *Manager) Delete(ctx context.Context, id string) error {
	// Let an in-flight Turn or quota query finish syncing its credentials
	// before removing them from storage.
	unlock, err := m.LockAccount(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	item, err := m.store.MarkClaudeAccountForDeletion(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return ErrStorage
	}
	if item.Status == domain.ClaudeAccountDeleted {
		return nil
	}
	return m.finishDeletion(ctx, item)
}

func (m *Manager) finishDeletion(ctx context.Context, item domain.ClaudeAccount) error {
	if err := m.secrets.DeleteClaudeCredential(item.CredentialRef); err != nil {
		return ErrStorage
	}
	if err := m.store.FinishClaudeAccountDeletion(ctx, item.ID); err != nil {
		return ErrStorage
	}
	return nil
}

func (m *Manager) Reconcile(ctx context.Context) error {
	// An import writes its secret before the account row. Wait for that write
	// to settle before looking for orphaned credentials.
	select {
	case m.importGate <- struct{}{}:
		defer func() { <-m.importGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	items, err := m.store.ListClaudeAccountsForReconcile(ctx)
	if err != nil {
		return ErrStorage
	}
	refs := make(map[string]bool, len(items))
	var reconcileErr error
	for _, item := range items {
		refs[item.CredentialRef] = true
		if item.DeletionPending && m.Delete(ctx, item.ID) != nil {
			reconcileErr = ErrStorage
		}
	}
	for _, ref := range m.secrets.ClaudeCredentialRefs() {
		if !refs[ref] && m.secrets.DeleteClaudeCredential(ref) != nil {
			reconcileErr = ErrStorage
		}
	}
	return reconcileErr
}

func validLabel(value string) bool {
	return len([]rune(value)) <= 120 && !strings.ContainsAny(value, "\x00\r\n")
}
