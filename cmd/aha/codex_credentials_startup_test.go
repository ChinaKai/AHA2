package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestCodexCredentialDamageDoesNotBlockStartup(t *testing.T) {
	dataDir := t.TempDir()
	ctx := t.Context()
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	refs := map[string]string{}
	for _, id := range []string{"healthy", "damaged"} {
		ref := "codex-account/" + id + "/auth"
		now := time.Now().UTC()
		account := domain.CodexAccount{
			ID: id, Label: id, Status: "ready", CredentialRef: ref, CredentialConfigured: true,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := database.UpsertCodexAccount(ctx, account); err != nil {
			_ = database.Close()
			t.Fatal(err)
		}
		refs[ref] = "fake-codex-credential"
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dataDir, "secrets.json")
	secretStore, err := secrets.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := secretStore.PutMany(refs); err != nil {
		t.Fatal(err)
	}
	disk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var entries map[string]string
	if err := json.Unmarshal(disk, &entries); err != nil {
		t.Fatal(err)
	}
	entries["codex-account/damaged/auth"] = entries["codex-account/healthy/auth"]
	disk, err = json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, disk, 0o600); err != nil {
		t.Fatal(err)
	}
	baseURL, _ := startVaultTestControlPlane(t, dataDir, "test-claude-binary-unavailable")
	request := newVaultStartupTestClient(t, &baseURL)
	var response struct{ Accounts []domain.CodexAccount }
	request(http.MethodGet, "codex-accounts", nil, http.StatusOK, &response)
	if len(response.Accounts) != 2 {
		t.Fatalf("expected both Codex accounts, got %d", len(response.Accounts))
	}
	for _, account := range response.Accounts {
		if account.CredentialConfigured != (account.ID == "healthy") {
			t.Errorf("account %s has unexpected credential availability", account.ID)
		}
	}
}
