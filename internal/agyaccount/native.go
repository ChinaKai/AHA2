package agyaccount

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"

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
	reader := m.localReader
	if reader == nil {
		reader = readLocalToken
	}
	data, err := reader()
	if err != nil {
		return domain.AgyAccount{}, false, err
	}
	return m.ImportNative(ctx, data, "")
}

// ImportNative saves a native agy token that was produced either by OAuth
// login or by reading the local login. The token identity must contain a
// usable email; an existing account with the same email is updated instead of
// duplicated, and a failed save leaves the previous credential in place.
func (m *Manager) ImportNative(ctx context.Context, data []byte, label string) (domain.AgyAccount, bool, error) {
	identity, err := parseToken(data)
	if err != nil {
		return domain.AgyAccount{}, false, err
	}
	releaseEmail, err := m.lockAccount(ctx, "import:"+identity.email, true)
	if err != nil {
		return domain.AgyAccount{}, false, err
	}
	defer releaseEmail()

	item, releaseAccount, err := m.accountForImport(ctx, identity.email)
	if err != nil {
		return domain.AgyAccount{}, false, err
	}
	defer releaseAccount()

	created := item.ID == ""
	item, err = m.saveImportedCredential(ctx, item, identity.email, string(data), strings.TrimSpace(label))
	if err != nil {
		return domain.AgyAccount{}, false, err
	}
	return item, created, nil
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
