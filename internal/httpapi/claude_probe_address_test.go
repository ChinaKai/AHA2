package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/gateway"
)

// A provider's configured Anthropic address serves only "vendor-model[1m]"
// while its default base serves only "vendor-model". DSH sends the id as
// given, so the configured address is the one that works for it. Probing the
// marked id must not hand back the default base just because the bare id the
// Claude probe sends is served there: adding only DSH would then save that
// base on the provider and in the new env group, and the model would fail its
// own health check.
func TestProbeProviderModelThenAddDSHKeepsConfiguredAnthropicAddress(t *testing.T) {
	t.Parallel()
	served := map[string]string{
		"/configured/v1/messages": "vendor-model[1m]",
		"/default/v1/messages":    "vendor-model",
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(request.Body).Decode(&payload)
		if want, ok := served[request.URL.Path]; ok && payload.Model == want {
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(`{}`))
			return
		}
		http.NotFound(writer, request)
	}))
	t.Cleanup(upstream.Close)
	configured := upstream.URL + "/configured"

	database, err := currentSchemaStoreTemplate.Open(context.Background(), filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	now := time.Now().UTC()
	provider := domain.Provider{
		ID: "provider-two-addresses", Name: "Two Addresses", BaseURL: upstream.URL + "/default",
		AnthropicBaseURL: configured, AuthStyle: "bearer",
		CredentialRef: "provider/provider-two-addresses/credential", CredentialConfigured: true,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertProvider(context.Background(), provider); err != nil {
		t.Fatal(err)
	}
	apiServer := New(Config{Store: database, Auth: auth.NewService(database, "setup-test", time.Hour),
		Secrets: &fakeSecretStore{values: map[string]string{provider.CredentialRef: "probe-secret"}}})
	server := httptest.NewServer(apiServer.Handler())
	t.Cleanup(server.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	var probe struct {
		Model            gateway.DetectedModel `json:"model"`
		AnthropicBaseURL string                `json:"anthropic_base_url"`
	}
	decodeStatusJSON(t, requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/providers/"+provider.ID+"/model-probes",
		map[string]any{"model_id": "vendor-model[1m]"}, csrf), http.StatusOK, &probe)
	if probe.AnthropicBaseURL != "" || probe.Model.Capabilities["anthropic_messages"] != "supported" ||
		probe.Model.Capabilities[gateway.ClaudeAnthropicMessagesCapability] == "supported" {
		t.Fatalf("probe = %+v, want the configured address kept with only DSH supported there", probe)
	}

	var added struct {
		Models []domain.Model `json:"models"`
	}
	decodeStatusJSON(t, requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/providers/add-models", map[string]any{
		"provider_id": provider.ID, "anthropic_base_url": probe.AnthropicBaseURL,
		"models": []map[string]any{{"id": "vendor-model[1m]", "backend": "dsh", "wire_api": "anthropic_messages"}},
	}, csrf), http.StatusCreated, &added)
	if len(added.Models) != 1 {
		t.Fatalf("added models = %+v, want one DSH model", added.Models)
	}
	stored, err := database.Provider(context.Background(), provider.ID)
	if err != nil || stored.AnthropicBaseURL != configured {
		t.Fatalf("provider anthropic_base_url = %q (%v), want %q", stored.AnthropicBaseURL, err, configured)
	}
	model, err := database.Model(context.Background(), added.Models[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	group, err := database.EnvGroup(context.Background(), model.DefaultEnvGroupID)
	if err != nil || group.Environment["ANTHROPIC_BASE_URL"] != configured {
		t.Fatalf("env group = %+v (%v), want ANTHROPIC_BASE_URL %q", group.Environment, err, configured)
	}

	var health struct {
		Health struct {
			Status   string `json:"status"`
			Endpoint string `json:"endpoint"`
			Detail   string `json:"detail"`
		} `json:"health"`
	}
	decodeStatusJSON(t, requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/models/"+added.Models[0].ID+"/health-check", nil, csrf),
		http.StatusOK, &health)
	if health.Health.Status != "ok" {
		t.Fatalf("DSH health = %+v, want ok on %s", health.Health, configured)
	}
}

func decodeStatusJSON(t *testing.T, response *http.Response, wantStatus int, target any) {
	t.Helper()
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	if response.StatusCode != wantStatus {
		t.Fatalf("status = %d, want %d: %s", response.StatusCode, wantStatus, raw)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
}
