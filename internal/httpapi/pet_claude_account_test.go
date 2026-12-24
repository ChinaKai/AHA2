package httpapi

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

// The pet settings API carries the managed Claude account both ways: the Web
// sends pet_claude_account_id with a claude_native selection and every later
// read (settings response and GET /assistant) returns it for the picker.
func TestOwnerPetSettingsAPIRoundTripsManagedClaudeAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	account := domain.ClaudeAccount{
		ID: "claude-api-pet", Label: "Max API", Email: "max-api@example.test", Status: "ready",
		CredentialConfigured: true, CredentialRef: "claude-account/claude-api-pet/test", CreatedAt: now, UpdatedAt: now,
	}
	if err := secretStore.PutClaudeCredential(account.CredentialRef, `{"claudeAiOauth":{"accessToken":"fixture-access","refreshToken":"fixture-refresh","expiresAt":4102444800000}}`); err != nil {
		t.Fatal(err)
	}
	if err := database.InsertClaudeAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	// Enabling the pet starts its introduction Turn, which writes the workspace.
	defer shutdownServiceTurns(t, appService)
	appService.SetClaudeAccountManager(claudeaccount.New(ctx, database, secretStore, "", nil))
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	type readback struct {
		PetModelSource     string `json:"pet_model_source"`
		PetWireModel       string `json:"pet_wire_model"`
		PetClaudeAccountID string `json:"pet_claude_account_id"`
		PetAccountName     string `json:"pet_account_name"`
		PetModelAvailable  bool   `json:"pet_model_available"`
	}
	response := requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/pet/settings", map[string]any{
		"enabled": true, "character": "gugugaga", "actions": []string{"walk"},
		"idle_minutes": 5, "hourly_limit": 6, "quiet_start": 23, "quiet_end": 8,
		"pet_model_source": "claude_native", "pet_model_id": "", "pet_wire_model": "sonnet",
		"pet_codex_account_id": "", "pet_claude_account_id": account.ID,
	}, csrf)
	var saved readback
	decodeResponse(t, response, &saved)
	if response.StatusCode != http.StatusOK || saved.PetModelSource != "claude_native" || saved.PetWireModel != "sonnet" ||
		saved.PetClaudeAccountID != account.ID || saved.PetAccountName != "Max API" {
		t.Fatalf("save=%d %#v", response.StatusCode, saved)
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/assistant", nil, "")
	var read readback
	decodeResponse(t, response, &read)
	if response.StatusCode != http.StatusOK || read != saved {
		t.Fatalf("GET /assistant=%d %#v, want %#v", response.StatusCode, read, saved)
	}
}
