package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
)

func TestReconcileCodexCredentialAvailabilityAfterKeyLossAndRecovery(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	database, err := Open(ctx, filepath.Join(dir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	path := filepath.Join(dir, "secrets.json")
	secretStore, err := secrets.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	account := domain.CodexAccount{
		ID: "test-account", CredentialRef: "codex-account/test-account/auth",
		Status: "ready", CredentialConfigured: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertCodexAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	if err := secretStore.PutMany(map[string]string{account.CredentialRef: "fake-codex-secret"}); err != nil {
		t.Fatal(err)
	}
	keyPath, backupPath := path+".key", path+".key.backup"
	if err := os.Rename(keyPath, backupPath); err != nil {
		t.Fatal(err)
	}
	assertConfigured := func(want bool) {
		t.Helper()
		reopened, err := secrets.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := database.ReconcileCodexCredentialAvailability(ctx, reopened.Get); err != nil {
			t.Fatal(err)
		}
		got, err := database.CodexAccount(ctx, account.ID)
		if err != nil || got.CredentialConfigured != want || !got.UpdatedAt.Equal(now) {
			t.Fatalf("unexpected account state: configured=%v, updated_at=%v, err=%v", got.CredentialConfigured, got.UpdatedAt, err)
		}
	}
	assertConfigured(false)
	if err := os.Rename(backupPath, keyPath); err != nil {
		t.Fatal(err)
	}
	assertConfigured(true)
}
