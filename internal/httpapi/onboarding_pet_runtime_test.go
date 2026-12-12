package httpapi

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

// onboardingAgyExecutor reports an installed agy (the test binary stands in
// for it); every other CLI is missing.
type onboardingAgyExecutor struct {
	app.StubExecutor
	agy, missing string
}

func (e onboardingAgyExecutor) BackendBinary(name string) string {
	if name == "agy" {
		return e.agy
	}
	return e.missing
}

// The guide offers agy to the pet only if the workspace the pet really runs
// in has agy: after the owner moves the pet to an SSH host without agy, GET
// marks both agy sources unsupported, matching the POST that would fail.
func TestOnboardingHTTPAgyPetSupportFollowsPetRuntimeWorkspace(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	service := app.NewService(database, nil, onboardingAgyExecutor{agy: executable, missing: filepath.Join(dataDir, "missing-cli")})
	server := httptest.NewServer(New(Config{Store: database, App: service, Auth: auth.NewService(database, "setup-test", time.Hour)}).Handler())
	t.Cleanup(func() { server.Close(); _ = service.Shutdown(ctx); _ = database.Close() })
	secretStore, err := secrets.Open(filepath.Join(dataDir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	const token = `{"token":{"access_token":"test-access","refresh_token":"test-refresh","token_type":"Bearer","expiry":"2026-12-04T10:00:00Z"},"auth_method":"oauth-personal","id_token_email":"agy@example.test"}`
	if err := secretStore.PutAgyCredential("agy-account/agy-managed/token", token); err != nil {
		t.Fatal(err)
	}
	service.SetAgyAccountManager(agyaccount.New(database, secretStore, nil))
	now := time.Now().UTC()
	if err := database.InsertAgyAccount(ctx, domain.AgyAccount{
		ID: "agy-managed", Label: "Managed agy", Email: "agy@example.test", Status: domain.AgyAccountActive,
		CredentialRef: "agy-account/agy-managed/token", CredentialConfigured: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	// The built-in pet workspace on the AHA host has agy with its model list.
	if err := service.EnsurePetProject(ctx); err != nil {
		t.Fatal(err)
	}
	pet, err := database.Workspace(ctx, "workspace_pet")
	if err != nil {
		t.Fatal(err)
	}
	pet.Capabilities = map[string]any{"agy": map[string]any{"status": "ready", "auth_status": "logged_in", "model_ids": []string{"default"}, "current_model_id": "default"}}
	pet.LastDetectedAt = now
	if err := database.UpdateWorkspaceDetection(ctx, pet); err != nil {
		t.Fatal(err)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	type source struct {
		Key          string `json:"key"`
		Backend      string `json:"backend"`
		Ready        bool   `json:"ready"`
		PetSupported bool   `json:"pet_supported"`
		PetReason    string `json:"pet_reason"`
	}
	agySources := func() (map[string]source, *source) {
		t.Helper()
		var view struct {
			Backends []struct {
				Sources []source `json:"sources"`
			} `json:"backends"`
			RecommendedPet *source `json:"recommended_pet"`
		}
		response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/onboarding", nil, "")
		decodeResponse(t, response, &view)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET onboarding: %d", response.StatusCode)
		}
		found := map[string]source{}
		for _, backend := range view.Backends {
			for _, item := range backend.Sources {
				if item.Backend == "agy" {
					found[item.Key] = item
				}
			}
		}
		if len(found) != 2 {
			t.Fatalf("agy sources = %+v", found)
		}
		return found, view.RecommendedPet
	}
	sources, recommended := agySources()
	for key, item := range sources {
		if !item.Ready || !item.PetSupported {
			t.Fatalf("%s on the built-in pet workspace: %+v", key, item)
		}
	}
	if recommended == nil || recommended.Backend != "agy" {
		t.Fatalf("recommended pet = %+v", recommended)
	}

	// The owner moves the pet to an SSH host that has no agy.
	remote := domain.Workspace{ID: "workspace-pet-ssh", ProjectID: "project_pet", Name: "Pet on SSH",
		Locality: "remote", Transport: "ssh", RootPath: "/home/owner/pet", SSHHost: "example.invalid", SSHUser: "owner", SSHPort: 22,
		AgentAPIMode: "manual", AgentAPIURL: "https://aha.example.test", Health: "ready",
		Capabilities:   map[string]any{"codex": map[string]any{"status": "ready"}, "agy": map[string]any{"status": "not_installed"}},
		LastDetectedAt: now, CreatedAt: now, UpdatedAt: now}
	if err := database.CreateWorkspace(ctx, remote); err != nil {
		t.Fatal(err)
	}
	response := requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/pet/settings", map[string]any{"enabled": false, "actions": []string{"walk"}, "pet_workspace_id": remote.ID}, csrf)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("move the pet workspace: %d", response.StatusCode)
	}
	sources, recommended = agySources()
	for key, item := range sources {
		if !item.Ready || item.PetSupported || item.PetReason != "pet_agy_model_unavailable" {
			t.Fatalf("%s with the pet on an SSH host without agy: %+v", key, item)
		}
	}
	if recommended != nil && recommended.Backend == "agy" {
		t.Fatalf("recommended an agy source the pet cannot run: %+v", recommended)
	}
	// The POST agrees: waking the pet with either agy source fails.
	for _, payload := range []map[string]any{
		{"model_source": "agy_native", "wire_model": "default"},
		{"model_source": "agy_native", "wire_model": "default", "agy_account_id": "agy-managed"},
	} {
		response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/onboarding/pet", payload, csrf)
		response.Body.Close()
		if response.StatusCode != http.StatusConflict {
			t.Fatalf("waking the pet with %v: %d, want 409", payload, response.StatusCode)
		}
	}
}
