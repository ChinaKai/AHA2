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
	agy, codex, missing string
}

func (e onboardingAgyExecutor) BackendBinary(name string) string {
	if name == "agy" {
		return e.agy
	}
	if name == "codex" && e.codex != "" {
		return e.codex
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
	return newOnboardingPetFixture(t, localAgy, false)
}

// newOnboardingPetFixture is newOnboardingAgyPetFixture with an optional
// local codex CLI, so Codex Provider models are ready for the pet too.
func newOnboardingPetFixture(t *testing.T, localAgy, localCodex bool) onboardingAgyPetFixture {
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
	database, err := currentSchemaStoreTemplate.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	codex := ""
	if localCodex {
		codex = executable
	}
	service := app.NewService(database, nil, onboardingAgyExecutor{agy: agy, codex: codex, missing: missing})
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
	if localCodex {
		pet.Capabilities["codex"] = map[string]any{"status": "ready", "auth_status": "logged_in"}
	}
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

// switchOff turns the pet off through the normal settings API. A wake only
// applies its selection to a sleeping pet (an awake one is returned as it is),
// so a test that wakes with one selection after another switches off first.
func (f onboardingAgyPetFixture) switchOff(t *testing.T) {
	t.Helper()
	response := requestJSON(t, f.client, http.MethodPut, f.base+"/api/v1/pet/settings", map[string]any{"enabled": false, "actions": []string{"walk"}}, f.csrf)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("switch the pet off: %d", response.StatusCode)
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
		f.switchOff(t)
	}
}

// onboardingGuideSource is one source of GET /api/v1/onboarding with every
// field the guide's selectionPayload() reads.
type onboardingGuideSource struct {
	Key             string `json:"key"`
	Kind            string `json:"kind"`
	Backend         string `json:"backend"`
	ModelSource     string `json:"model_source"`
	ModelID         string `json:"model_id"`
	WireModel       string `json:"wire_model"`
	AccountMode     string `json:"account_mode"`
	CodexAccountID  string `json:"codex_account_id"`
	ClaudeAccountID string `json:"claude_account_id"`
	AgyAccountID    string `json:"agy_account_id"`
	PetSupported    bool   `json:"pet_supported"`
}

// guidePetPayload is exactly what web/src/onboarding.ts wakePet() posts:
// selectionPayload(source) (every field as a string, "" when unset) plus the
// name and personality inputs. Keep the two in step.
func guidePetPayload(source onboardingGuideSource, name, personality string) map[string]any {
	return map[string]any{
		"model_source": source.ModelSource, "model_id": source.ModelID, "wire_model": source.WireModel,
		"codex_account_id": source.CodexAccountID, "claude_account_id": source.ClaudeAccountID,
		"agy_account_id": source.AgyAccountID, "account_mode": source.AccountMode, "backend": source.Backend,
		"name": name, "personality": personality,
	}
}

func (f onboardingAgyPetFixture) guideSources(t *testing.T) []onboardingGuideSource {
	t.Helper()
	var view struct {
		Backends []struct {
			Sources []onboardingGuideSource `json:"sources"`
		} `json:"backends"`
	}
	response := requestJSON(t, f.client, http.MethodGet, f.base+"/api/v1/onboarding", nil, "")
	decodeResponse(t, response, &view)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET onboarding: %d", response.StatusCode)
	}
	var sources []onboardingGuideSource
	for _, backend := range view.Backends {
		sources = append(sources, backend.Sources...)
	}
	return sources
}

func (f onboardingAgyPetFixture) wakeBody(t *testing.T, payload map[string]any) (int, map[string]any) {
	t.Helper()
	response := requestJSON(t, f.client, http.MethodPost, f.base+"/api/v1/onboarding/pet", payload, f.csrf)
	var body map[string]any
	decodeResponse(t, response, &body)
	return response.StatusCode, body
}

// The regression behind "宠物唤醒失败：invalid_json": the guide posts backend
// and account_mode with every selection and the handler refuses unknown
// fields. Every pet-supported source the guide lists (a Codex Provider model,
// the agy host login, a managed agy account) must wake the pet through the
// real HTTP handler with the guide's full payload.
func TestOnboardingHTTPPetAcceptsGuideWakePayload(t *testing.T) {
	f := newOnboardingPetFixture(t, true, true)
	now := time.Now().UTC()
	ctx := context.Background()
	if err := f.database.UpsertProvider(ctx, domain.Provider{ID: "provider-hl", Name: "HL", BaseURL: "http://127.0.0.1:1", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpsertModel(ctx, domain.Model{ID: "model-codex-provider", DisplayName: "codex-deepseek-v4.1-flash", ProviderID: "provider-hl",
		Source: domain.ModelSourceProvider, Backend: "codex", WireAPI: "responses", WireModel: "deepseek-v4.1-flash", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"provider:model-codex-provider": false, "workspace:agy": false, "agy_account:agy-managed": false}
	for _, source := range f.guideSources(t) {
		if _, ok := want[source.Key]; !ok {
			continue
		}
		if !source.PetSupported {
			t.Fatalf("%s should be offered to the pet: %+v", source.Key, source)
		}
		want[source.Key] = true
		payload := guidePetPayload(source, "Mochi", "calm")
		status, body := f.wakeBody(t, payload)
		if status != http.StatusOK || body["ok"] != true {
			t.Fatalf("waking the pet with the guide payload %v: %d %v", payload, status, body)
		}
		assistant, err := f.database.EnsureOwnerAssistant(ctx, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		if !assistant.PetEnabled || assistant.PetAgyAccountID != source.AgyAccountID {
			t.Fatalf("%s: pet enabled=%v agy account=%q", source.Key, assistant.PetEnabled, assistant.PetAgyAccountID)
		}
		if source.ModelSource == domain.ModelSourceProvider && assistant.BrainModelID != source.ModelID {
			t.Fatalf("%s: pet model = %q", source.Key, assistant.BrainModelID)
		}
		f.switchOff(t)
	}
	for key, seen := range want {
		if !seen {
			t.Fatalf("GET onboarding did not list %s", key)
		}
	}
}

// backend and account_mode are checked, not just tolerated: a backend that
// does not match the source is refused as an unavailable model, and a host
// login selection ("workspace") drops a managed account ID that came along
// instead of quietly switching the pet onto that account.
func TestOnboardingHTTPPetChecksBackendAndAccountMode(t *testing.T) {
	f := newOnboardingPetFixture(t, true, false)
	ctx := context.Background()
	for _, payload := range []map[string]any{
		{"model_source": "agy_native", "wire_model": "default", "backend": "codex", "account_mode": ""},
		{"model_source": "agy_native", "wire_model": "default", "backend": "agy", "account_mode": "shared"},
	} {
		status, body := f.wakeBody(t, payload)
		if status != http.StatusConflict || body["error"] != app.ErrOnboardingModel.Error() {
			t.Fatalf("waking the pet with %v: %d %v", payload, status, body)
		}
	}
	status, body := f.wakeBody(t, map[string]any{"model_source": "agy_native", "wire_model": "default", "backend": "agy",
		"account_mode": "workspace", "agy_account_id": "agy-managed", "model_id": "", "codex_account_id": "", "claude_account_id": "", "name": "", "personality": ""})
	if status != http.StatusOK {
		t.Fatalf("host login selection: %d %v", status, body)
	}
	assistant, err := f.database.EnsureOwnerAssistant(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if assistant.PetAgyAccountID != "" {
		t.Fatalf("account_mode=workspace kept the managed account %q", assistant.PetAgyAccountID)
	}
	f.switchOff(t)
	status, body = f.wakeBody(t, map[string]any{"model_source": "agy_native", "wire_model": "default", "backend": "agy",
		"account_mode": "managed", "agy_account_id": "agy-managed"})
	if status != http.StatusOK {
		t.Fatalf("managed selection: %d %v", status, body)
	}
	if assistant, err = f.database.EnsureOwnerAssistant(ctx, time.Now().UTC()); err != nil || assistant.PetAgyAccountID != "agy-managed" {
		t.Fatalf("managed selection stored %q %v", assistant.PetAgyAccountID, err)
	}
}

// An explicit account_mode is held to what the pet runtime supports for the
// source; leaving it out keeps the old behavior. Found by review: official +
// "workspace" used to bind the one managed Codex account offering the model,
// and "managed" without an account ID fell back to the host login.
func TestOnboardingHTTPPetAccountModeBoundaries(t *testing.T) {
	f := newOnboardingPetFixture(t, true, true)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := f.database.UpsertCodexAccount(ctx, domain.CodexAccount{ID: "codex-managed", Label: "Work", Status: "ready", CredentialConfigured: true,
		CredentialRef: "codex-account/codex-managed/auth", AvailableModels: []domain.CodexModelOption{{WireModel: "gpt-5", DisplayName: "GPT-5"}},
		CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpsertProvider(ctx, domain.Provider{ID: "provider-hl", Name: "HL", BaseURL: "http://127.0.0.1:1", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpsertModel(ctx, domain.Model{ID: "model-codex-provider", DisplayName: "flash", ProviderID: "provider-hl",
		Source: domain.ModelSourceProvider, Backend: "codex", WireAPI: "responses", WireModel: "flash", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	stored := func() domain.OwnerAssistant {
		t.Helper()
		assistant, err := f.database.EnsureOwnerAssistant(ctx, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		return assistant
	}
	before := stored()
	for _, payload := range []map[string]any{
		{"model_source": "official", "wire_model": "gpt-5", "backend": "codex", "account_mode": "workspace"},
		{"model_source": "official", "wire_model": "gpt-5", "backend": "codex", "account_mode": "workspace", "codex_account_id": "codex-managed"},
		{"model_source": "official", "wire_model": "gpt-5", "backend": "codex", "account_mode": "managed", "codex_account_id": ""},
		{"model_source": "agy_native", "wire_model": "default", "backend": "agy", "account_mode": "managed", "agy_account_id": ""},
		{"model_source": "claude_native", "wire_model": "default", "backend": "claude", "account_mode": "managed", "claude_account_id": ""},
		{"model_source": "provider", "model_id": "model-codex-provider", "backend": "codex", "account_mode": "managed"},
		{"model_source": "provider", "model_id": "model-codex-provider", "backend": "codex", "account_mode": "workspace"},
	} {
		status, body := f.wakeBody(t, payload)
		if status != http.StatusConflict || body["error"] != app.ErrOnboardingModel.Error() {
			t.Fatalf("waking the pet with %v: %d %v", payload, status, body)
		}
		if after := stored(); after.PetEnabled || after.BrainModelID != before.BrainModelID {
			t.Fatalf("a refused selection %v changed the pet: enabled=%v model=%q", payload, after.PetEnabled, after.BrainModelID)
		}
	}
	// What the guide really sends still works, and so does an old caller
	// without account_mode (agy on the host login).
	for _, payload := range []map[string]any{
		{"model_source": "official", "wire_model": "gpt-5", "backend": "codex", "account_mode": "managed", "codex_account_id": "codex-managed"},
		{"model_source": "agy_native", "wire_model": "default"},
	} {
		f.switchOff(t)
		if status, body := f.wakeBody(t, payload); status != http.StatusOK {
			t.Fatalf("waking the pet with %v: %d %v", payload, status, body)
		}
	}
	if after := stored(); !after.PetEnabled || after.PetAgyAccountID != "" {
		t.Fatalf("legacy agy wake: enabled=%v agy account=%q", after.PetEnabled, after.PetAgyAccountID)
	}
}

// GET /api/v1/onboarding/pet is the pet part of the guide without the CLI
// probes: the pet settings page polls it after the first wake (task-1106). It
// needs a signed-in owner and reports the self-introduction's status.
func TestOnboardingHTTPPetStatusReportsIntroduction(t *testing.T) {
	f := newOnboardingAgyPetFixture(t, true)
	anonymous := requestJSON(t, http.DefaultClient, http.MethodGet, f.base+"/api/v1/onboarding/pet", nil, "")
	anonymous.Body.Close()
	if anonymous.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous GET onboarding/pet: %d", anonymous.StatusCode)
	}
	read := func() (pet struct {
		Enabled     bool   `json:"enabled"`
		Activated   bool   `json:"activated"`
		IntroStatus string `json:"intro_status"`
		IntroTurnID string `json:"intro_turn_id"`
	}) {
		var body struct {
			OK  bool `json:"ok"`
			Pet *struct {
				Enabled     bool   `json:"enabled"`
				Activated   bool   `json:"activated"`
				IntroStatus string `json:"intro_status"`
				IntroTurnID string `json:"intro_turn_id"`
			} `json:"pet"`
		}
		response := requestJSON(t, f.client, http.MethodGet, f.base+"/api/v1/onboarding/pet", nil, "")
		decodeResponse(t, response, &body)
		if response.StatusCode != http.StatusOK || !body.OK || body.Pet == nil {
			t.Fatalf("GET onboarding/pet: %d %+v", response.StatusCode, body)
		}
		pet.Enabled, pet.Activated, pet.IntroStatus, pet.IntroTurnID = body.Pet.Enabled, body.Pet.Activated, body.Pet.IntroStatus, body.Pet.IntroTurnID
		return pet
	}
	if pet := read(); pet.Enabled || pet.Activated || pet.IntroStatus != "" || pet.IntroTurnID != "" {
		t.Fatalf("before the first wake: %+v", pet)
	}
	if status := f.wake(t, onboardingAgyPetPayloads[0]); status != http.StatusOK {
		t.Fatalf("wake: %d", status)
	}
	deadline := time.Now().Add(15 * time.Second)
	pet := read()
	for pet.IntroTurnID == "" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		pet = read()
	}
	if !pet.Enabled || pet.IntroTurnID == "" || pet.IntroStatus == "" {
		t.Fatalf("after the first wake: %+v", pet)
	}
}
