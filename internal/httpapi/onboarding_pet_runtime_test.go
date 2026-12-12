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

type onboardingAgyPetSource struct {
	Key          string `json:"key"`
	Backend      string `json:"backend"`
	Ready        bool   `json:"ready"`
	PetSupported bool   `json:"pet_supported"`
	PetReason    string `json:"pet_reason"`
}

type onboardingAgyPetFixture struct {
	database *store.Store
	client   *http.Client
	base     string
	csrf     string
}

// newOnboardingAgyPetFixture starts the API with a managed agy account and a
// built-in pet workspace whose probe lists agy's model. localAgy says whether
// the AHA host itself has the agy CLI.
func newOnboardingAgyPetFixture(t *testing.T, localAgy bool) onboardingAgyPetFixture {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dataDir, "missing-cli")
	agy := missing
	if localAgy {
		agy = executable
	}
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	service := app.NewService(database, nil, onboardingAgyExecutor{agy: agy, missing: missing})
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
	if err := service.EnsurePetProject(ctx); err != nil {
		t.Fatal(err)
	}
	pet, err := database.Workspace(ctx, "workspace_pet")
	if err != nil {
		t.Fatal(err)
	}
	pet.Capabilities = map[string]any{"agy": onboardingAgyReadyProbe()}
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
	return onboardingAgyPetFixture{database: database, client: client, base: server.URL, csrf: csrf}
}

func onboardingAgyReadyProbe() map[string]any {
	return map[string]any{"status": "ready", "auth_status": "logged_in", "model_ids": []string{"default"}, "current_model_id": "default"}
}

// agySources reads GET /api/v1/onboarding: both agy sources and recommended_pet.
func (f onboardingAgyPetFixture) agySources(t *testing.T) (map[string]onboardingAgyPetSource, *onboardingAgyPetSource) {
	t.Helper()
	var view struct {
		Backends []struct {
			Sources []onboardingAgyPetSource `json:"sources"`
		} `json:"backends"`
		RecommendedPet *onboardingAgyPetSource `json:"recommended_pet"`
	}
	response := requestJSON(t, f.client, http.MethodGet, f.base+"/api/v1/onboarding", nil, "")
	decodeResponse(t, response, &view)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET onboarding: %d", response.StatusCode)
	}
	found := map[string]onboardingAgyPetSource{}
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

// movePetTo creates an SSH workspace in the pet project with the given agy
// probe and makes it the pet's runtime workspace through the real settings API.
func (f onboardingAgyPetFixture) movePetTo(t *testing.T, agyProbe map[string]any) {
	t.Helper()
	now := time.Now().UTC()
	remote := domain.Workspace{ID: "workspace-pet-ssh", ProjectID: "project_pet", Name: "Pet on SSH",
		Locality: "remote", Transport: "ssh", RootPath: "/home/owner/pet", SSHHost: "example.invalid", SSHUser: "owner", SSHPort: 22,
		AgentAPIMode: "manual", AgentAPIURL: "https://aha.example.test", Health: "ready",
		Capabilities:   map[string]any{"codex": map[string]any{"status": "ready"}, "agy": agyProbe},
		LastDetectedAt: now, CreatedAt: now, UpdatedAt: now}
	if err := f.database.CreateWorkspace(context.Background(), remote); err != nil {
		t.Fatal(err)
	}
	response := requestJSON(t, f.client, http.MethodPut, f.base+"/api/v1/pet/settings", map[string]any{"enabled": false, "actions": []string{"walk"}, "pet_workspace_id": remote.ID}, f.csrf)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("move the pet workspace: %d", response.StatusCode)
	}
}

func (f onboardingAgyPetFixture) wake(t *testing.T, payload map[string]any) int {
	t.Helper()
	response := requestJSON(t, f.client, http.MethodPost, f.base+"/api/v1/onboarding/pet", payload, f.csrf)
	response.Body.Close()
	return response.StatusCode
}

var onboardingAgyPetPayloads = []map[string]any{
	{"model_source": "agy_native", "wire_model": "default"},
	{"model_source": "agy_native", "wire_model": "default", "agy_account_id": "agy-managed"},
}

// The guide offers agy to the pet only if the workspace the pet really runs
// in has agy: after the owner moves the pet to an SSH host without agy, GET
// marks both agy sources unsupported, matching the POST that would fail.
func TestOnboardingHTTPAgyPetSupportFollowsPetRuntimeWorkspace(t *testing.T) {
	f := newOnboardingAgyPetFixture(t, true)
	sources, recommended := f.agySources(t)
	for key, item := range sources {
		if !item.Ready || !item.PetSupported {
			t.Fatalf("%s on the built-in pet workspace: %+v", key, item)
		}
	}
	if recommended == nil || recommended.Backend != "agy" {
		t.Fatalf("recommended pet = %+v", recommended)
	}
	f.movePetTo(t, map[string]any{"status": "not_installed"})
	sources, recommended = f.agySources(t)
	for key, item := range sources {
		if !item.Ready || item.PetSupported || item.PetReason != "pet_cli_missing" {
			t.Fatalf("%s with the pet on an SSH host without agy: %+v", key, item)
		}
	}
	if recommended != nil && recommended.Backend == "agy" {
		t.Fatalf("recommended an agy source the pet cannot run: %+v", recommended)
	}
	for _, payload := range onboardingAgyPetPayloads {
		if status := f.wake(t, payload); status != http.StatusConflict {
			t.Fatalf("waking the pet with %v: %d, want 409", payload, status)
		}
	}
}

// The other way round: the AHA host has no agy, but the pet's SSH workspace
// does. Both agy sources are pet-supported and recommended although they are
// not ready for local tasks, and the real POST wakes the pet with either.
func TestOnboardingHTTPAgyPetOnSSHWithoutLocalCLI(t *testing.T) {
	f := newOnboardingAgyPetFixture(t, false)
	sources, recommended := f.agySources(t)
	for key, item := range sources {
		if item.Ready || item.PetSupported {
			t.Fatalf("%s without agy on the AHA host and a local pet: %+v", key, item)
		}
	}
	if recommended != nil {
		t.Fatalf("recommended pet without any usable source: %+v", recommended)
	}
	f.movePetTo(t, onboardingAgyReadyProbe())
	sources, recommended = f.agySources(t)
	for key, item := range sources {
		if item.Ready || !item.PetSupported || item.PetReason != "" {
			t.Fatalf("%s with agy only on the pet's SSH host: %+v", key, item)
		}
	}
	if recommended == nil || recommended.Backend != "agy" || !recommended.PetSupported {
		t.Fatalf("recommended pet = %+v", recommended)
	}
	for _, payload := range onboardingAgyPetPayloads {
		if status := f.wake(t, payload); status != http.StatusOK {
			t.Fatalf("waking the pet with %v: %d, want 200", payload, status)
		}
	}
}
