package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

func newChannelFallbackAPIFixture(t *testing.T) (*store.Store, *http.Client, *httptest.Server, string) {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := currentSchemaStoreTemplate.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	secretStore, err := secrets.Open(filepath.Join(dataDir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	pluginDir := filepath.Join(dataDir, "plugins", "channels", "feishu")
	if err := os.MkdirAll(pluginDir, 0o700); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(pluginDir, "plugin.exe")
	content := []byte("plugin")
	if err := os.WriteFile(executable, content, 0o700); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(content)
	manifest := map[string]any{
		"manifest_version": 1, "plugin_id": "feishu", "provider_key": "feishu", "display_name": "飞书",
		"package_version": "1", "protocol_versions": []string{"channel-runtime/v1"},
		"endpoints": []string{"assistant_dm", "group_digital_human"}, "executable": "plugin.exe",
		"sha256": hex.EncodeToString(digest[:]),
	}
	rawManifest, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), rawManifest, 0o600); err != nil {
		t.Fatal(err)
	}
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	channels := channel.New(channel.Config{Store: database, App: appService, Secrets: secretStore, DataDir: dataDir})
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService, Secrets: secretStore, Channels: channels}).Handler())
	t.Cleanup(server.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	return database, client, server, registerOwner(t, client, server.URL)
}

func createFallbackChannelInstance(t *testing.T, database *store.Store, client *http.Client, server *httptest.Server, csrf string) (domain.ChannelInstance, string) {
	t.Helper()
	// Provider listing refreshes the plugin manifest cache; instance creation
	// only uses an already discovered provider.
	requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/channel-providers", nil, "")
	response := channelJSON(t, client, http.MethodPost, server.URL+"/api/v1/channel-instances",
		map[string]any{"plugin_id": "feishu", "name": "Fallback Team"},
		map[string]string{"X-CSRF-Token": csrf, "Idempotency-Key": "create-fallback-team"})
	var created struct {
		Instance domain.ChannelInstance `json:"instance"`
		Error    string                 `json:"error"`
		Message  string                 `json:"message"`
	}
	decodeResponse(t, response, &created)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("create instance status=%d body=%#v", response.StatusCode, created)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	provider := domain.Provider{
		ID: "provider-channel-fallback-api", Name: "Channel Fallback", BaseURL: "https://example.test/v1",
		AuthStyle: "bearer", CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-channel-fallback-api", Name: "Channel Fallback", ProviderID: provider.ID, Backend: "codex", Revision: 1,
		Environment: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertProvider(ctx, provider); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertEnvGroup(ctx, envGroup); err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 4; index++ {
		model := domain.Model{
			ID: "model-channel-fallback-api-" + string(rune('a'+index)), DisplayName: "Fallback",
			ProviderID: provider.ID, Source: domain.ModelSourceProvider, Backend: "codex",
			WireModel: "channel-fb-" + string(rune('a'+index)), WireAPI: "chat",
			DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
		}
		if err := database.UpsertModel(ctx, model); err != nil {
			t.Fatal(err)
		}
	}
	workspace, err := database.Workspace(ctx, created.Instance.HostWorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	if workspace.Capabilities == nil {
		workspace.Capabilities = map[string]any{}
	}
	workspace.Capabilities["codex"] = map[string]any{"status": "ready"}
	if err := database.UpdateWorkspaceDetection(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	return created.Instance, csrf
}

func channelRuntimeFallbackPayload(modelIDs ...string) map[string]any {
	fallbacks := make([]any, 0, len(modelIDs))
	for _, id := range modelIDs {
		fallbacks = append(fallbacks, map[string]any{"model_source": "provider", "model_id": id})
	}
	return map[string]any{"runtime_default": map[string]any{
		"model_source": "provider", "model_id": "model-channel-fallback-api-a",
		"fallback_models": fallbacks,
	}}
}

func TestChannelSettingsAPIFallbackModelsRoundTripAndLimit(t *testing.T) {
	database, client, server, csrf := newChannelFallbackAPIFixture(t)
	instance, _ := createFallbackChannelInstance(t, database, client, server, csrf)
	url := server.URL + "/api/v1/channel-instances/" + instance.ID
	valid := channelRuntimeFallbackPayload("model-channel-fallback-api-b", "model-channel-fallback-api-c", "model-channel-fallback-api-d")
	response := channelJSON(t, client, http.MethodPatch, url, map[string]any{"config": valid},
		map[string]string{"X-CSRF-Token": csrf, "If-Match": `"1"`})
	var saved struct {
		Instance domain.ChannelInstance `json:"instance"`
		Error    string                 `json:"error"`
		Message  string                 `json:"message"`
	}
	decodeResponse(t, response, &saved)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("valid save status=%d body=%#v", response.StatusCode, saved)
	}
	runtimeConfig, _ := saved.Instance.Config["runtime_default"].(map[string]any)
	items, present, err := channelFallbackItemsForTest(runtimeConfig)
	if err != nil || !present || len(items) != 3 {
		t.Fatalf("stored fallbacks=%#v present=%t err=%v", items, present, err)
	}
	tooMany := channelRuntimeFallbackPayload(
		"model-channel-fallback-api-a", "model-channel-fallback-api-b",
		"model-channel-fallback-api-c", "model-channel-fallback-api-d",
	)
	response = channelJSON(t, client, http.MethodPatch, url, map[string]any{"config": tooMany},
		map[string]string{"X-CSRF-Token": csrf, "If-Match": `"2"`})
	var rejected struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	decodeResponse(t, response, &rejected)
	if response.StatusCode != http.StatusBadRequest || rejected.Error != "update_channel_instance_failed" {
		t.Fatalf("four fallbacks status=%d body=%#v", response.StatusCode, rejected)
	}
}

// channelFallbackItemsForTest keeps this HTTP test independent of the channel
// package's unexported decoder while checking the persisted shape.
func channelFallbackItemsForTest(runtimeConfig map[string]any) ([]any, bool, error) {
	raw, ok := runtimeConfig["fallback_models"]
	if !ok {
		return nil, false, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, true, nil
	}
	return items, true, nil
}
