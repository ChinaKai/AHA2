package claudeaccount

import (
	"context"
	"database/sql"
	"errors"
	"log"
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
	ErrUnavailable     = errors.New("selected Claude account is unavailable")
	ErrInUse           = errors.New("Claude account is running a Turn or refreshing usage")
	ErrDeletionPending = errors.New("Claude account deletion is in progress. Try again after it finishes.")
	ErrStorage         = errors.New("could not update Claude account storage")
	ErrInvalidLabel    = errors.New("Claude account label must contain 1 to 120 characters")
)

const (
	CodeAccountInUse           = "claude_account_in_use"
	CodeAccountDeletionPending = "claude_account_deletion_pending"
)

const (
	deletionCleanupTimeout = 5 * time.Second
	deletionRetryInterval  = time.Second
)

type Proxy interface {
	ApplyEnvironment(context.Context, map[string]string) error
}

type Manager struct {
	workspace.HostLoginGate
	ctx           context.Context
	store         *store.Store
	secrets       *secrets.FileStore
	binary        string
	proxy         Proxy
	runner        workspace.Runner
	home          func() (string, error)
	usageEndpoint string

	locksMu       sync.Mutex
	locks         map[string]*accountLock
	deletions     map[string]bool
	importGate    chan struct{}
	localSwitchMu   sync.Mutex
	switchSigner    *workspace.SwitchTokenSigner
	switchTTL       time.Duration
	clock           func() time.Time
	localStore      localCredentialStore
	beforeWriteHook func()
	loginMu       sync.Mutex
	logins        map[string]*loginSession
	loginTTL      time.Duration
}

type accountLock struct {
	slot  chan struct{}
	users int
}

type Option func(*Manager)

func WithUsageEndpoint(endpoint string) Option {
	return func(m *Manager) { m.usageEndpoint = endpoint }
}

// WithFileLocalStore forces file-backed local credential storage inside the
// configured home directory instead of any platform keychain. Intended for
// isolated tests so macOS test runs never touch the real system Keychain.
func WithFileLocalStore() Option {
	return func(m *Manager) { m.localStore = newFileLocalStore(func() (string, error) { return m.home() }) }
}

func New(ctx context.Context, database *store.Store, secretStore *secrets.FileStore, binary string, proxy Proxy, options ...Option) *Manager {
	m := &Manager{
		ctx: ctx, store: database, secrets: secretStore, binary: binary, proxy: proxy,
		runner: workspace.LocalRunner{}, home: os.UserHomeDir, importGate: make(chan struct{}, 1),
		locks: map[string]*accountLock{}, deletions: map[string]bool{}, logins: map[string]*loginSession{}, loginTTL: 5 * time.Minute,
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

func (m *Manager) activeAccount(ctx context.Context, id string) (domain.ClaudeAccount, error) {
	item, err := m.store.ClaudeAccount(ctx, id)
	if err != nil || item.DeletionPending || item.Status == domain.ClaudeAccountDeleted || !item.CredentialConfigured {
		return domain.ClaudeAccount{}, ErrUnavailable
	}
	return item, nil
}

func (m *Manager) credential(ctx context.Context, id string) (domain.ClaudeAccount, string, error) {
	item, err := m.activeAccount(ctx, id)
	if err != nil {
		return item, "", err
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
	// Commit the account's unavailability without waiting for the current user
	// of its credential. The marker survives an interrupted cleanup.
	item, err := m.store.MarkClaudeAccountForDeletion(ctx, id)
	if err != nil {
		if requestErr := ctx.Err(); requestErr != nil {
			return requestErr
		}
		if errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return ErrStorage
	}
	if item.DeletionPending {
		// Cleanup can outlive this request once the deletion is committed.
		_ = m.tryFinishDeletion(ctx, item)
	}
	return nil
}

func (m *Manager) tryFinishDeletion(ctx context.Context, item domain.ClaudeAccount) error {
	err := m.finishDeletion(ctx, item, false)
	if err != nil {
		m.scheduleDeletion(item)
	}
	if errors.Is(err, ErrInUse) {
		return nil
	}
	return err
}

func (m *Manager) finishDeletion(ctx context.Context, item domain.ClaudeAccount, wait bool) error {
	unlock, err := m.lockAccount(ctx, item.ID, wait)
	if err != nil {
		return err
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(ctx, deletionCleanupTimeout)
	defer cancel()
	if err := m.secrets.DeleteClaudeCredential(item.CredentialRef); err != nil {
		return ErrStorage
	}
	if err := m.store.FinishClaudeAccountDeletion(ctx, item.ID); err != nil {
		return ErrStorage
	}
	return nil
}

func (m *Manager) scheduleDeletion(item domain.ClaudeAccount) {
	m.locksMu.Lock()
	if m.deletions[item.ID] {
		m.locksMu.Unlock()
		return
	}
	m.deletions[item.ID] = true
	m.locksMu.Unlock()

	go func() {
		defer func() {
			m.locksMu.Lock()
			delete(m.deletions, item.ID)
			m.locksMu.Unlock()
		}()
		reportedFailure := false
		for {
			err := m.finishDeletion(m.ctx, item, true)
			if err == nil || m.ctx.Err() != nil {
				return
			}
			if !reportedFailure {
				log.Printf("could not finish Claude account deletion for %s; will retry: %v", item.ID, err)
				reportedFailure = true
			}
			select {
			case <-m.ctx.Done():
				return
			case <-time.After(deletionRetryInterval):
			}
		}
	}()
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
	items, err := m.store.ListClaudeAccountsIncludingPending(ctx)
	if err != nil {
		return ErrStorage
	}
	refs := make(map[string]bool, len(items))
	var reconcileErr error
	for _, item := range items {
		refs[item.CredentialRef] = true
		if item.DeletionPending && m.tryFinishDeletion(ctx, item) != nil {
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
