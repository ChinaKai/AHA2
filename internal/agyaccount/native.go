package agyaccount

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

var (
	ErrLocalUnavailable = errors.New("local agy login is not available")
	ErrLocalRead        = errors.New("could not read the local agy login")
)

// ImportLocal reads the agy login of the user running the AHA server and adds
// it to the encrypted catalog. It never reads the token of the user that
// starts a Turn on a remote Workspace.
func (m *Manager) ImportLocal(ctx context.Context) (domain.AgyAccount, bool, error) {
	data, err := m.localToken()
	if err != nil {
		return domain.AgyAccount{}, false, err
	}
	return m.ImportNative(ctx, data, "")
}

func (m *Manager) localToken() ([]byte, error) {
	reader := m.localReader
	if reader == nil {
		reader = readLocalToken
	}
	return reader()
}

// ImportNative saves a native agy token that was produced either by OAuth
// login or by reading the local login. The token identity must contain a
// usable email; an existing account with the same email is updated instead of
// duplicated, and a failed save leaves the previous credential in place.
func (m *Manager) ImportNative(ctx context.Context, data []byte, label string) (domain.AgyAccount, bool, error) {
	result, err := m.importNative(ctx, data, label)
	if err != nil {
		return domain.AgyAccount{}, false, err
	}
	return result.account, result.created, nil
}

type nativeImportResult struct {
	account domain.AgyAccount
	created bool
	// undo restores the catalog and credential that existed before the import.
	// OAuth login uses it when a cancel or timeout races the final commit.
	undo func()
}

func (m *Manager) importNative(ctx context.Context, data []byte, label string) (nativeImportResult, error) {
	identity, err := parseToken(data)
	if err != nil {
		return nativeImportResult{}, err
	}
	releaseEmail, err := m.lockAccount(ctx, "import:"+identity.email, true)
	if err != nil {
		return nativeImportResult{}, err
	}
	defer releaseEmail()

	item, releaseAccount, err := m.accountForImport(ctx, identity.email)
	if err != nil {
		return nativeImportResult{}, err
	}
	defer releaseAccount()

	created := item.ID == ""
	previous, hadPrevious := "", false
	if !created {
		previous, hadPrevious = m.secrets.AgyCredential(item.CredentialRef)
	}
	account, err := m.saveImportedCredential(ctx, item, identity.email, string(data), strings.TrimSpace(label))
	if err != nil {
		return nativeImportResult{}, err
	}
	result := nativeImportResult{account: account, created: created}
	result.undo = func() {
		m.restoreNativeImport(item, account, identity.email, previous, hadPrevious)
	}
	// A cancellation that arrived while the save was waiting for a lock must
	// not leave the new credential behind. The caller also checks the login
	// state under the commit gate for a cancel that lands just after this.
	if ctx.Err() != nil {
		m.restoreNativeImportLocked(item, account, identity.email, previous, hadPrevious)
		return nativeImportResult{}, ctx.Err()
	}
	return result, nil
}

// restoreNativeImport reacquires the per-email import lock and only undoes the
// import if it is still the latest credential for that email.
func (m *Manager) restoreNativeImport(previous, imported domain.AgyAccount, email, previousCredential string, hadPrevious bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	releaseEmail, err := m.lockAccount(ctx, "import:"+email, true)
	if err != nil {
		return
	}
	defer releaseEmail()
	item, releaseAccount, err := m.accountForImport(ctx, email)
	if err != nil {
		return
	}
	defer releaseAccount()
	if item.ID == "" || item.CredentialRef != imported.CredentialRef {
		return
	}
	m.restoreNativeImportLocked(previous, imported, email, previousCredential, hadPrevious)
}

// restoreNativeImportLocked must run while the per-email import lock is held.
func (m *Manager) restoreNativeImportLocked(previous, imported domain.AgyAccount, email, previousCredential string, hadPrevious bool) {
	ctx := context.Background()
	if previous.ID == "" {
		// The account never became visible: remove the row instead of leaving
		// a soft-deleted tombstone from a canceled login.
		m.mu.Lock()
		err := m.store.DiscardAgyAccountImport(ctx, imported.ID, imported.CredentialRef)
		m.mu.Unlock()
		if err == nil {
			_ = m.secrets.DeleteAgyCredential(imported.CredentialRef)
		}
		return
	}
	if hadPrevious {
		_, _ = m.saveImportedCredential(ctx, previous, email, previousCredential, "")
		_ = m.secrets.DeleteAgyCredential(imported.CredentialRef)
		return
	}
	// The pre-import account had no usable credential; keep the card but clear
	// the credential pointer again instead of deleting the account.
	ref := "agy-account/" + previous.ID + "/" + domain.NewID("token")
	m.mu.Lock()
	err := m.store.ResetAgyAccountCredential(ctx, previous.ID, ref)
	m.mu.Unlock()
	if err == nil {
		_ = m.secrets.DeleteAgyCredential(imported.CredentialRef)
	}
}

// readTokenFile reads a token written by agy. Only a regular file within the
// token size limit is accepted; errors never include file contents.
func readTokenFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > int64(MaxTokenBytes) {
		return nil, ErrLocalRead
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, ErrLocalRead
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, int64(MaxTokenBytes)+1))
	if err != nil || len(data) > MaxTokenBytes {
		return nil, ErrLocalRead
	}
	return data, nil
}
