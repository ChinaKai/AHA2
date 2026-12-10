package channel

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func markClaudeProbeReady(t *testing.T, fixture *channelFallbackFixture, authStatus string) {
	t.Helper()
	ctx := context.Background()
	workspace, err := fixture.database.Workspace(ctx, fallbackOwnerWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	workspace.Capabilities["claude"] = map[string]any{"status": "ready", "auth_status": authStatus}
	workspace.Capabilities["codex"] = map[string]any{"status": "ready"}
	if err := fixture.database.UpdateWorkspaceDetection(ctx, workspace); err != nil {
		t.Fatal(err)
	}
}

func TestNormalizeChannelRuntimeConfigFallbackChain(t *testing.T) {
	ctx := context.Background()
	_, service, model, account := newChannelRuntimeStore(t)
	fallbackModel := domain.Model{
		ID: "model-channel-fallback", DisplayName: "Fallback", ProviderID: model.ProviderID,
		Source: domain.ModelSourceProvider, Backend: "codex", WireModel: "fallback", WireAPI: "chat",
		DefaultEnvGroupID: model.DefaultEnvGroupID, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := service.store.UpsertModel(ctx, fallbackModel); err != nil {
		t.Fatal(err)
	}
	entry := map[string]any{"model_source": "provider", "model_id": fallbackModel.ID}
	normalized, err := service.normalizeChannelRuntimeConfig(ctx, "", map[string]any{
		"model_source": "provider", "model_id": model.ID,
		"fallback_models": []any{entry},
	})
	if err != nil {
		t.Fatal(err)
	}
	items, present, err := fallbackModelsField(normalized)
	if err != nil || !present || len(items) != 1 || items[0].ModelID != fallbackModel.ID {
		t.Fatalf("fallback chain=%#v present=%t err=%v", items, present, err)
	}
	// Zero is legal; more than three is a 400-class validation failure.
	if _, err := service.normalizeChannelRuntimeConfig(ctx, "", map[string]any{
		"model_source": "provider", "model_id": model.ID, "fallback_models": []any{},
	}); err != nil {
		t.Fatalf("empty chain rejected: %v", err)
	}
	tooMany := []any{entry, entry, entry, entry}
	if _, err := service.normalizeChannelRuntimeConfig(ctx, "", map[string]any{
		"model_source": "provider", "model_id": model.ID, "fallback_models": tooMany,
	}); err == nil || !strings.Contains(err.Error(), "最多 3 个") {
		t.Fatalf("four fallbacks accepted: %v", err)
	}
	// An unchanged historical entry survives even if its account/model is gone.
	stored := map[string]any{
		"model_source": "provider", "model_id": model.ID,
		"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": "deleted-model"}},
	}
	unchanged, err := service.normalizeChannelRuntimeConfig(ctx, "", map[string]any{
		"model_source": "provider", "model_id": model.ID,
		"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": "deleted-model"}},
	}, stored)
	if err != nil {
		t.Fatalf("unchanged deleted fallback blocked the save: %v", err)
	}
	if items, _, _ := fallbackModelsField(unchanged); len(items) != 1 || items[0].ModelID != "deleted-model" {
		t.Fatalf("unchanged chain=%#v", items)
	}
	// A changed entry is validated.
	if _, err := service.normalizeChannelRuntimeConfig(ctx, "", map[string]any{
		"model_source": "provider", "model_id": model.ID,
		"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": "missing-model"}},
	}, stored); err == nil {
		t.Fatal("changed invalid fallback was accepted")
	}
	_ = account
}

func TestSameChannelRuntimeSelectionComparesFallbackChain(t *testing.T) {
	stored := map[string]any{
		"model_source": "provider", "model_id": "m1",
		"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": "m2"}},
	}
	same := map[string]any{
		"model_source": "provider", "model_id": "m1",
		"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": "m2"}},
	}
	if !sameChannelRuntimeSelection(same, stored) {
		t.Fatal("identical fallback chain treated as a change")
	}
	// Omitting the key is how older clients save; it must keep the stored chain.
	if !sameChannelRuntimeSelection(map[string]any{"model_source": "provider", "model_id": "m1"}, stored) {
		t.Fatal("missing fallback key treated as a change")
	}
	changed := map[string]any{
		"model_source": "provider", "model_id": "m1",
		"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": "m3"}},
	}
	if sameChannelRuntimeSelection(changed, stored) {
		t.Fatal("changed fallback chain treated as unchanged")
	}
	removed := map[string]any{"model_source": "provider", "model_id": "m1", "fallback_models": []any{}}
	if sameChannelRuntimeSelection(removed, stored) {
		t.Fatal("cleared fallback chain treated as unchanged")
	}
}

func TestChannelPreparationUsesFallbackWhenNativeLoginUnavailable(t *testing.T) {
	ctx := context.Background()
	fixture := newChannelFallbackFixture(t, func(context.Context, string) (bool, string) {
		return false, "not logged in"
	})
	markClaudeProbeReady(t, fixture, "not_logged_in")
	if err := fixture.database.CreateOwner(ctx, domain.Owner{ID: "owner-prep", Username: "owner-prep", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{
		ID: "plugin-prep", ProviderKey: "feishu", DisplayName: "Feishu", ManifestVersion: 1,
		PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed",
		Enabled: true, Revision: 1, DiscoveredAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := fixture.database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	instance := domain.ChannelInstance{
		ID: "instance-prep", PluginID: plugin.ID, OwnerID: "owner-prep", RuntimeDeviceID: "device",
		Name: "prep", Status: "ready", Revision: 1, HostProjectID: fallbackOwnerProject,
		HostWorkspaceID: fallbackOwnerWorkspace, OwnerBound: true, CredentialConfigured: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	// The native primary exists in the catalog but the execution host is not
	// logged in. The configured provider fallback must be selected instead of
	// failing channel task creation.
	fixture.addProviderRuntime(t, "model-prep-fallback", "prep-fallback")
	instance.Config = map[string]any{"runtime_default": map[string]any{
		"model_source": "claude_native", "wire_model": "opus",
		"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": "model-prep-fallback"}},
	}}
	choice, err := fixture.service.resolveChannelRuntime(ctx, instance)
	if err != nil {
		t.Fatalf("preparation did not fall back: %v", err)
	}
	if choice.Model.ID != "model-prep-fallback" || choice.ModelSource != domain.ModelSourceProvider {
		t.Fatalf("choice=%#v", choice)
	}
	// No fallback keeps the existing explicit native-unavailable error.
	instance.Config = map[string]any{"runtime_default": map[string]any{
		"model_source": "claude_native", "wire_model": "opus",
	}}
	if _, err := fixture.service.resolveChannelRuntime(ctx, instance); err == nil || !strings.Contains(err.Error(), "登录 Claude Code") {
		t.Fatalf("missing fallback did not preserve the explicit error: %v", err)
	}
}

func TestChannelPreparationReadsLatestFallbackChain(t *testing.T) {
	ctx := context.Background()
	fixture := newChannelFallbackFixture(t, func(context.Context, string) (bool, string) {
		return false, "not logged in"
	})
	markClaudeProbeReady(t, fixture, "not_logged_in")
	if err := fixture.database.CreateOwner(ctx, domain.Owner{ID: "owner-latest", Username: "owner-latest", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{
		ID: "plugin-latest", ProviderKey: "feishu", DisplayName: "Feishu", ManifestVersion: 1,
		PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed",
		Enabled: true, Revision: 1, DiscoveredAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := fixture.database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	instance := domain.ChannelInstance{
		ID: "instance-latest", PluginID: plugin.ID, OwnerID: "owner-latest", RuntimeDeviceID: "device",
		Name: "latest", Status: "ready", Revision: 1, HostProjectID: fallbackOwnerProject,
		HostWorkspaceID: fallbackOwnerWorkspace, OwnerBound: true, CredentialConfigured: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	fixture.addProviderRuntime(t, "model-latest-old", "latest-old")
	fixture.addProviderRuntime(t, "model-latest-new", "latest-new")
	instance.Config = map[string]any{"runtime_default": map[string]any{
		"model_source": "claude_native", "wire_model": "opus",
		"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": "model-latest-old"}},
	}}
	first, err := fixture.service.resolveChannelRuntime(ctx, instance)
	if err != nil || first.Model.ID != "model-latest-old" {
		t.Fatalf("first choice=%#v err=%v", first, err)
	}
	instance.Config = map[string]any{"runtime_default": map[string]any{
		"model_source": "claude_native", "wire_model": "opus",
		"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": "model-latest-new"}},
	}}
	second, err := fixture.service.resolveChannelRuntime(ctx, instance)
	if err != nil || second.Model.ID != "model-latest-new" {
		t.Fatalf("second choice=%#v err=%v", second, err)
	}
}
