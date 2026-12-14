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
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

type petFallbackAPIFixture struct {
	database *store.Store
	client   *http.Client
	server   *httptest.Server
	csrf     string
	models   []domain.Model
}

func newPetFallbackAPIFixture(t *testing.T) *petFallbackAPIFixture {
	t.Helper()
	ctx := context.Background()
	database, err := currentSchemaStoreTemplate.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	provider := domain.Provider{
		ID: "provider-pet-fallback", Name: "Fallback API", BaseURL: "https://example.test/v1",
		AuthStyle: "bearer", CredentialRef: "provider/pet-fallback/credential", CredentialConfigured: true,
		CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-pet-fallback", Name: "Fallback", ProviderID: provider.ID, Backend: "codex", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	models := make([]domain.Model, 0, 4)
	for index, id := range []string{"model-pet-primary", "model-pet-fb-1", "model-pet-fb-2", "model-pet-fb-3"} {
		model := domain.Model{
			ID: id, DisplayName: id, ProviderID: provider.ID, Source: domain.ModelSourceProvider,
			Backend: "codex", WireModel: "wire-" + string(rune('a'+index)), WireAPI: "chat",
			DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
		}
		models = append(models, model)
	}
	for _, operation := range []func() error{
		func() error { return database.UpsertProvider(ctx, provider) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, models[0]) },
		func() error { return database.UpsertModel(ctx, models[1]) },
		func() error { return database.UpsertModel(ctx, models[2]) },
		func() error { return database.UpsertModel(ctx, models[3]) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	stopServiceTurns(t, appService)
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService}).Handler())
	t.Cleanup(server.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	return &petFallbackAPIFixture{database: database, client: client, server: server, csrf: csrf, models: models}
}

func (fixture *petFallbackAPIFixture) settingsPayload(fallbacks []map[string]any) map[string]any {
	return map[string]any{
		"enabled": true, "character": "gugugaga", "actions": []string{"walk"},
		"idle_minutes": 5, "hourly_limit": 6, "quiet_start": 23, "quiet_end": 8,
		"pet_model_source": "provider", "pet_model_id": fixture.models[0].ID,
		"pet_fallback_models": fallbacks,
	}
}

func TestPetSettingsAPIFallbackModelsRoundTrip(t *testing.T) {
	fixture := newPetFallbackAPIFixture(t)
	for _, count := range []int{0, 1, 3} {
		fallbacks := make([]map[string]any, 0, count)
		for index := 0; index < count; index++ {
			fallbacks = append(fallbacks, map[string]any{
				"model_source": "provider", "model_id": fixture.models[index+1].ID,
			})
		}
		response := requestJSON(t, fixture.client, http.MethodPut, fixture.server.URL+"/api/v1/pet/settings", fixture.settingsPayload(fallbacks), fixture.csrf)
		var saved struct {
			Assistant struct {
				Fallbacks []domain.FallbackModel `json:"pet_fallback_models"`
			} `json:"assistant"`
			Fallbacks []domain.FallbackModel `json:"pet_fallback_models"`
		}
		decodeResponse(t, response, &saved)
		if response.StatusCode != http.StatusOK || len(saved.Assistant.Fallbacks) != count || len(saved.Fallbacks) != count {
			t.Fatalf("count=%d status=%d saved=%#v", count, response.StatusCode, saved)
		}
		for index := 0; index < count; index++ {
			if saved.Assistant.Fallbacks[index].ModelID != fixture.models[index+1].ID {
				t.Fatalf("count=%d chain=%#v", count, saved.Assistant.Fallbacks)
			}
		}
		response = requestJSON(t, fixture.client, http.MethodGet, fixture.server.URL+"/api/v1/pet/settings", nil, "")
		var view app.OwnerAssistantView
		decodeResponse(t, response, &view)
		if response.StatusCode != http.StatusOK || len(view.Assistant.PetFallbackModels) != count || len(view.PetFallbackModels) != count {
			t.Fatalf("readback count=%d status=%d chain=%#v flat=%#v", count, response.StatusCode, view.Assistant.PetFallbackModels, view.PetFallbackModels)
		}
	}
}

func TestPetSettingsAPIRejectsMoreThanThreeFallbacks(t *testing.T) {
	fixture := newPetFallbackAPIFixture(t)
	fallbacks := []map[string]any{
		{"model_source": "provider", "model_id": fixture.models[1].ID},
		{"model_source": "provider", "model_id": fixture.models[2].ID},
		{"model_source": "provider", "model_id": fixture.models[3].ID},
		{"model_source": "provider", "model_id": fixture.models[0].ID},
	}
	response := requestJSON(t, fixture.client, http.MethodPut, fixture.server.URL+"/api/v1/pet/settings", fixture.settingsPayload(fallbacks), fixture.csrf)
	var rejected struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	decodeResponse(t, response, &rejected)
	if response.StatusCode != http.StatusBadRequest || rejected.Error != "pet_settings_update_failed" {
		t.Fatalf("status=%d body=%#v", response.StatusCode, rejected)
	}
}

func TestPetSettingsAPIKeepsUnchangedDeletedFallback(t *testing.T) {
	fixture := newPetFallbackAPIFixture(t)
	fallbacks := []map[string]any{{"model_source": "provider", "model_id": fixture.models[1].ID}}
	response := requestJSON(t, fixture.client, http.MethodPut, fixture.server.URL+"/api/v1/pet/settings", fixture.settingsPayload(fallbacks), fixture.csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("initial save status=%d", response.StatusCode)
	}
	if err := fixture.database.DeleteModel(context.Background(), fixture.models[1].ID); err != nil {
		t.Fatal(err)
	}
	// The stored chain is unchanged; an unrelated save must not be blocked by
	// the now-deleted model.
	payload := fixture.settingsPayload(fallbacks)
	payload["enabled"] = false
	response = requestJSON(t, fixture.client, http.MethodPut, fixture.server.URL+"/api/v1/pet/settings", payload, fixture.csrf)
	var saved struct {
		Assistant struct {
			Fallbacks []domain.FallbackModel `json:"pet_fallback_models"`
		} `json:"assistant"`
	}
	decodeResponse(t, response, &saved)
	if response.StatusCode != http.StatusOK || len(saved.Assistant.Fallbacks) != 1 ||
		saved.Assistant.Fallbacks[0].ModelID != fixture.models[1].ID {
		t.Fatalf("unchanged deleted fallback blocked save: status=%d chain=%#v", response.StatusCode, saved.Assistant.Fallbacks)
	}
}
