package agyaccount

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

type ImportResult struct {
	Created []domain.AgyAccount `json:"created"`
	Updated []domain.AgyAccount `json:"updated"`
	Failed  []ImportFailure     `json:"failed"`
}

type ImportFailure struct {
	Index  int    `json:"index"`
	Email  string `json:"email,omitempty"`
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

func (m *Manager) Import(ctx context.Context, data []byte) (ImportResult, error) {
	entries, err := parseCockpit(data)
	if err != nil {
		return ImportResult{}, err
	}
	result := ImportResult{Created: []domain.AgyAccount{}, Updated: []domain.AgyAccount{}, Failed: []ImportFailure{}}
	for i, entry := range entries {
		failure := ImportFailure{Index: i + 1, Email: entry.email}
		if entry.detail != "" {
			failure.Reason, failure.Detail = "invalid", entry.detail
			result.Failed = append(result.Failed, failure)
			continue
		}
		account, updated, reason := m.importCockpitEntry(ctx, entry)
		switch {
		case reason != "":
			failure.Reason = reason
			result.Failed = append(result.Failed, failure)
		case updated:
			result.Updated = append(result.Updated, account)
		default:
			result.Created = append(result.Created, account)
		}
	}
	return result, nil
}

func (m *Manager) importCockpitEntry(ctx context.Context, entry cockpitEntry) (domain.AgyAccount, bool, string) {
	if m.bootstrap == nil {
		return domain.AgyAccount{}, false, "agy_unavailable"
	}
	// Two imports of the same email and Turns using its current account must
	// not race a token rotation. Do not hold the catalog lock during refresh.
	releaseEmail, err := m.lockAccount(ctx, "import:"+entry.email, true)
	if err != nil {
		return domain.AgyAccount{}, false, "import_cancelled"
	}
	defer releaseEmail()

	item, releaseAccount, err := m.accountForImport(ctx, entry.email)
	if errors.Is(err, store.ErrAgyAccountInUse) {
		return domain.AgyAccount{}, false, "account_busy"
	}
	if err != nil {
		return domain.AgyAccount{}, false, "storage_failed"
	}
	defer releaseAccount()

	credential, reason := m.refreshCredential(ctx, entry.email, entry.refresh)
	if reason != "" {
		return domain.AgyAccount{}, false, reason
	}
	updated := item.ID != ""
	item, err = m.saveImportedCredential(ctx, item, entry.email, credential, "")
	if err != nil {
		return domain.AgyAccount{}, false, "storage_failed"
	}
	return item, updated, ""
}

func (m *Manager) refreshCredential(ctx context.Context, email, refresh string) (string, string) {
	// An empty access token forces refresh. Leave out the claimed email so
	// the saved identity must come from the refreshed ID token.
	seed, _ := json.Marshal(map[string]any{
		"auth_method": "consumer",
		"token": map[string]string{
			"access_token": "", "refresh_token": refresh,
			"token_type": "Bearer", "expiry": "2000-01-01T00:00:00Z",
		},
	})
	credential, err := m.bootstrap(ctx, string(seed))
	if errors.Is(err, workspace.ErrAgyBootstrapUnavailable) {
		return "", "agy_unavailable"
	}
	if errors.Is(err, workspace.ErrAgyBootstrapProfile) {
		return "", "profile_failed"
	}
	if ctx.Err() != nil {
		return "", "import_cancelled"
	}
	if err != nil {
		return "", "refresh_failed"
	}
	identity, err := parseToken([]byte(credential))
	switch {
	case errors.Is(err, errTokenIdentity):
		return "", "identity_unverified"
	case err != nil || !identity.expiry.After(time.Now()):
		return "", "refresh_failed"
	case identity.email != email:
		return "", "identity_mismatch"
	}
	return credential, ""
}

func (m *Manager) accountForImport(ctx context.Context, email string) (domain.AgyAccount, func(), error) {
	return m.lockAccountByEmail(ctx, email, m.store)
}

func (m *Manager) lockAccountByEmail(ctx context.Context, email string, accounts agyAccountReader) (domain.AgyAccount, func(), error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	items, err := accounts.ListAgyAccounts(ctx)
	if err != nil {
		return domain.AgyAccount{}, nil, ErrAccountStore
	}
	for _, item := range items {
		if !item.DeletionPending && strings.EqualFold(item.Email, email) {
			// Acquiring the Turn lock while holding mu must never block.
			unlock, err := m.lockAccount(ctx, item.ID, false)
			return item, unlock, err
		}
	}
	return domain.AgyAccount{}, func() {}, nil
}

func (m *Manager) saveImportedCredential(ctx context.Context, item domain.AgyAccount, email, credential, label string) (domain.AgyAccount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return domain.AgyAccount{}, err
	}

	previous := item.CredentialRef
	now := time.Now().UTC()
	if item.ID == "" {
		if label == "" {
			label = email
		}
		item = domain.AgyAccount{ID: domain.NewID("agy-account"), Label: label, Email: email, CreatedAt: now}
	}
	item.UpdatedAt = now
	item.CredentialConfigured = true
	item.CredentialRef = "agy-account/" + item.ID + "/" + domain.NewID("token")
	if err := m.secrets.PutAgyCredential(item.CredentialRef, credential); err != nil {
		return domain.AgyAccount{}, ErrAccountStore
	}

	// Point the catalog at the new encrypted secret only after it is stored.
	// Reconcile removes unreferenced secrets after an interrupted write.
	ctx = context.WithoutCancel(ctx)
	var err error
	if previous == "" {
		err = m.store.InsertAgyAccount(ctx, item)
	} else {
		err = m.store.ReplaceAgyAccountCredential(ctx, item)
	}
	if err != nil {
		_ = m.secrets.DeleteAgyCredential(item.CredentialRef)
		return domain.AgyAccount{}, ErrAccountStore
	}
	if previous != "" {
		_ = m.secrets.DeleteAgyCredential(previous)
		// A replaced credential may lift an auth or quota failure: the shared
		// model cooldown of this account starts over.
		_, _ = m.store.ClearModelCooldownsForAgyAccount(ctx, item.ID)
	}
	return item, nil
}
