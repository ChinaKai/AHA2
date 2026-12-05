package agyaccount

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

const syntheticToken = `{"token":{"access_token":"synthetic-access","refresh_token":"synthetic-refresh","token_type":"Bearer","expiry":"2026-12-04T10:00:00Z","expires_in":0},"auth_method":"oauth-personal","id_token_email":"owner@example.test"}`

func testManager(t *testing.T) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	database, err := store.Open(t.Context(), filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	path := filepath.Join(dir, "secrets.json")
	secretStore, err := secrets.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return New(database, secretStore), path
}

func TestImportValidationAndEncryptedDeduplication(t *testing.T) {
	manager, path := testManager(t)
	for _, test := range []struct{ raw, field string }{
		{`["synthetic-refresh"]`, "object"},
		{strings.Replace(syntheticToken, `"refresh_token":"synthetic-refresh",`, "", 1), "token.refresh_token"},
		{strings.Replace(syntheticToken, `"synthetic-refresh"`, `""`, 1), "token.refresh_token"},
		{strings.Replace(syntheticToken, `"synthetic-access"`, `123`, 1), "token.access_token"},
		{strings.Replace(syntheticToken, `"Bearer"`, `null`, 1), "token.token_type"},
		{strings.Replace(syntheticToken, "2026-12-04T10:00:00Z", "synthetic-invalid-expiry", 1), "token.expiry"},
		{strings.Replace(syntheticToken, `"oauth-personal"`, `{}`, 1), "auth_method"},
		{strings.Replace(syntheticToken, "owner@example.test", "synthetic-invalid-email", 1), "id_token_email"},
	} {
		_, err := manager.Import(t.Context(), []byte(test.raw), "")
		if !errors.Is(err, ErrInvalidToken) || !strings.Contains(err.Error(), test.field) || strings.Contains(err.Error(), "synthetic-") {
			t.Fatalf("unexpected validation result for %s", test.field)
		}
	}
	items, err := manager.List(t.Context())
	if err != nil || len(items) != 0 {
		t.Fatal("malformed imports created account rows")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("malformed imports created a secret file")
	}
	first, err := manager.Import(t.Context(), []byte(syntheticToken), "Test")
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.ReplaceAll(strings.ReplaceAll(syntheticToken, "synthetic-access", "other-access"), "owner@example.test", "Owner@example.test")
	second, err := manager.Import(t.Context(), []byte(changed), "Duplicate")
	if err != nil || second.ID != first.ID || second.Label != first.Label {
		t.Fatal("duplicate import created or replaced an account")
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "synthetic-") || !strings.Contains(string(data), "agy-aes-gcm-v1:") {
		t.Fatal("expected only encrypted credential bytes on disk")
	}
	if runtime.GOOS != "windows" {
		for _, name := range []string{path, path + ".key"} {
			info, err := os.Stat(name)
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("secret file permission check failed: %v", err)
			}
		}
	}
	reopened, err := secrets.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if value, ok := reopened.AgyCredential(first.CredentialRef); !ok || value != syntheticToken {
		t.Fatal("reopened secret did not preserve the original credential")
	}
	if _, ok := reopened.Get(first.CredentialRef); ok || len(reopened.Resolve([]string{first.CredentialRef})) != 0 {
		t.Fatal("account credentials are available through generic secret lookups")
	}
	if err := manager.Delete(t.Context(), first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.store.AgyAccount(t.Context(), first.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("deleted account is still in the catalog")
	}
	if len(manager.secrets.AgyCredentialRefs()) != 0 {
		t.Fatal("deleted account secret remains")
	}
}

func TestImportLocalUsesAhaHostHome(t *testing.T) {
	if !LocalImportSupported() {
		t.Skip("the server's local file import is POSIX only")
	}
	manager, _ := testManager(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".gemini", tokenDirectory, tokenFilename)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(syntheticToken), 0o600); err != nil {
		t.Fatal(err)
	}
	item, err := manager.ImportLocal(t.Context())
	if err != nil || item.Email != "owner@example.test" {
		t.Fatalf("could not import the synthetic host file: %v", err)
	}
}

func TestReconcileInterruptedAccountChanges(t *testing.T) {
	manager, _ := testManager(t)
	item, err := manager.Import(t.Context(), []byte(syntheticToken), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.store.MarkAgyAccountForDeletion(t.Context(), item.ID); err != nil {
		t.Fatal(err)
	}
	if err := manager.secrets.PutAgyCredential("agy-account/orphan/token", syntheticToken); err != nil {
		t.Fatal(err)
	}
	if err := manager.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if items, err := manager.List(t.Context()); err != nil || len(items) != 0 || len(manager.secrets.AgyCredentialRefs()) != 0 {
		t.Fatal("interrupted changes were not cleaned up")
	}
}

func TestAccountLockCancellationAndIsolation(t *testing.T) {
	manager := New(nil, nil)
	release, err := manager.LockAccount(t.Context(), "shared")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	waitCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := manager.LockAccount(waitCtx, "shared"); !errors.Is(err, context.Canceled) {
		t.Fatal("lock did not cancel while another Turn held it")
	}
	releaseOther, err := manager.LockAccount(t.Context(), "other")
	if err != nil {
		t.Fatal(err)
	}
	releaseOther()
}
