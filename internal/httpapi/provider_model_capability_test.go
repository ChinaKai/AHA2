package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// The model editor toggles image input through this handler, so the capability
// must survive the real request path. Absence means enabled, which makes the
// explicit false the value that has to be stored rather than deleted.
func TestAddModelsDefaultsMaxOutputTokensAndAutoCompact(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	provider := domain.Provider{
		ID: "provider-add-default", Name: "Default Provider", BaseURL: "https://api.example.com/v1",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertProvider(ctx, provider); err != nil {
		t.Fatal(err)
	}
	server := &Server{store: database}
	body := `{"provider_id":"provider-add-default","backend":"claude","models":[{"id":"claude-kimi-k3","backend":"claude","wire_apis":["anthropic_messages"],"max_input_tokens":1048576,"max_output_tokens":1048576}]}`
	request := httptest.NewRequest(http.MethodPost, "/api/v1/providers/add-models", strings.NewReader(body))
	recorder := httptest.NewRecorder()
	server.addModelsHandler(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("add models failed: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Models []domain.Model `json:"models"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Models) != 1 {
		t.Fatalf("models=%#v", payload.Models)
	}
	model := payload.Models[0]
	if model.MaxOutputTokens != 128_000 {
		t.Fatalf("max output=%d, want 128000", model.MaxOutputTokens)
	}
	if model.AutoCompactWindow != 838_860 {
		t.Fatalf("auto compact=%d, want 838860", model.AutoCompactWindow)
	}
}

func TestAddModelsSameWireModelAcrossBackends(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	provider := domain.Provider{
		ID: "multi-backend-provider", Name: "Multi-backend Provider", BaseURL: "https://example.test/v1",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertProvider(ctx, provider); err != nil {
		t.Fatal(err)
	}
	server := &Server{store: database}
	body := `{"provider_id":"multi-backend-provider","models":[
		{"id":"model[1m]","backend":"codex","wire_api":"chat_completions"},
		{"id":"model[1m]","backend":"claude","wire_api":"anthropic_messages"},
		{"id":"model[1m]","backend":"dsh","wire_api":"responses"}
	]}`
	for attempt := range 2 {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/providers/add-models", strings.NewReader(body))
		recorder := httptest.NewRecorder()
		server.addModelsHandler(recorder, request)
		if recorder.Code != http.StatusCreated {
			t.Fatalf("add models failed: status=%d body=%s", recorder.Code, recorder.Body.String())
		}
		var payload struct {
			Models  []domain.Model `json:"models"`
			Skipped int            `json:"skipped"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Models) != 3*(1-attempt) || payload.Skipped != 3*attempt {
			t.Fatalf("attempt %d: models=%d skipped=%d", attempt+1, len(payload.Models), payload.Skipped)
		}
	}
	models, err := database.ListModels(ctx)
	if err != nil || len(models) != 3 {
		t.Fatalf("stored models=%v err=%v", models, err)
	}
	wantWires := map[string]string{"codex": "chat", "claude": "anthropic_messages", "dsh": "responses"}
	envIDs := map[string]bool{}
	for _, model := range models {
		if model.WireModel != "model[1m]" || model.WireAPI != wantWires[model.Backend] || model.ProviderID != provider.ID {
			t.Fatalf("unexpected model: %+v", model)
		}
		group, err := database.EnvGroup(ctx, model.DefaultEnvGroupID)
		if err != nil || group.Backend != model.Backend || envIDs[group.ID] {
			t.Fatalf("model %s has an invalid or shared env group: %+v, %v", model.ID, group, err)
		}
		envIDs[group.ID] = true
		delete(wantWires, model.Backend)
	}
}

func TestUpdateModelHandlerStoresAutoCompactWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	model := domain.Model{
		ID: "model-auto-compact", DisplayName: "Compact", ProviderID: "p", Backend: "claude",
		WireModel: "compact-model", WireAPI: "anthropic_messages", ContextWindow: 200_000, MaxOutputTokens: 32_000,
		AutoCompactWindow: 152_000, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	server := &Server{store: database}
	update := func(body string) {
		t.Helper()
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPut, "/api/v1/models/"+model.ID, strings.NewReader(body))
		request.SetPathValue("id", model.ID)
		server.updateModel(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("update failed: status=%d body=%s", recorder.Code, recorder.Body.String())
		}
	}
	update(`{"context_window":200000,"max_output_tokens":32000,"auto_compact_window":180000}`)
	stored, err := database.Model(ctx, model.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.AutoCompactWindow != 180_000 {
		t.Fatalf("auto compact window was not stored: %d", stored.AutoCompactWindow)
	}
	// A rename that omits the field must keep the configured threshold.
	update(`{"display_name":"Compact Renamed"}`)
	stored, err = database.Model(ctx, model.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.AutoCompactWindow != 180_000 {
		t.Fatalf("rename cleared the auto compact window: %d", stored.AutoCompactWindow)
	}
	// Explicit 0 means the CLI should choose; it must not be replaced.
	update(`{"context_window":200000,"max_output_tokens":32000,"auto_compact_window":0}`)
	stored, err = database.Model(ctx, model.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.AutoCompactWindow != 0 {
		t.Fatalf("explicit zero was not preserved: %d", stored.AutoCompactWindow)
	}
	// A value above the window is capped to the window.
	update(`{"context_window":200000,"max_output_tokens":32000,"auto_compact_window":250000}`)
	stored, err = database.Model(ctx, model.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.AutoCompactWindow != 200_000 {
		t.Fatalf("auto compact window was not capped: %d", stored.AutoCompactWindow)
	}
}

func TestUpdateModelHandlerStoresImageInputCapability(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	now := time.Now().UTC()
	model := domain.Model{
		ID: "model-image-capability", DisplayName: "Vision", ProviderID: "p", Backend: "dsh",
		WireModel: "vision-model", WireAPI: "anthropic_messages",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}

	server := &Server{store: database}
	update := func(body string) {
		t.Helper()
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPut, "/api/v1/models/"+model.ID, strings.NewReader(body))
		request.SetPathValue("id", model.ID)
		server.updateModel(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("update failed: status=%d body=%s", recorder.Code, recorder.Body.String())
		}
	}

	update(`{"supports_image_input":true}`)
	stored, err := database.Model(ctx, model.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Capabilities["supports_image_input"] != true {
		t.Fatalf("image capability was not stored: %#v", stored.Capabilities)
	}

	// A rename that does not mention the capability must not clear it.
	update(`{"display_name":"Vision Renamed"}`)
	stored, err = database.Model(ctx, model.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Capabilities["supports_image_input"] != true {
		t.Fatalf("rename cleared the image capability: %#v", stored.Capabilities)
	}

	update(`{"supports_image_input":false}`)
	stored, err = database.Model(ctx, model.ID)
	if err != nil {
		t.Fatal(err)
	}
	if value, exists := stored.Capabilities["supports_image_input"]; !exists || value != false {
		t.Fatalf("disabling image input must store an explicit false: %#v", stored.Capabilities)
	}
}
