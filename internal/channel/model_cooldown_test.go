package channel

import (
	"context"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// A new channel host Task does not start on a primary the shared cooldown
// table says is failing: it takes the first chain model that is not cooling.
// With every model cooling the primary is used as configured.
func TestResolveChannelRuntimeSkipsCoolingPrimary(t *testing.T) {
	ctx := context.Background()
	fixture := newChannelFallbackFixture(t, func(context.Context, string) (bool, string) { return true, "" })
	fixture.addProviderRuntime(t, "model-primary", "wire-primary")
	fixture.addProviderRuntime(t, "model-backup", "wire-backup")
	instance := fallbackChannelInstance()
	instance.Config = map[string]any{"runtime_default": map[string]any{
		"model_source": domain.ModelSourceProvider, "model_id": "model-primary",
		"fallback_models": []any{map[string]any{"model_source": domain.ModelSourceProvider, "model_id": "model-backup"}},
	}}
	resolve := func() channelRuntimeChoice {
		t.Helper()
		choice, err := fixture.service.resolveChannelRuntimeForWorkspace(ctx, instance, fallbackHostWorkspace)
		if err != nil {
			t.Fatal(err)
		}
		return choice
	}
	if choice := resolve(); choice.Model.ID != "model-primary" || choice.Fallback {
		t.Fatalf("no cooldown: choice=%#v", choice)
	}
	cool := func(modelID string, until time.Time) {
		t.Helper()
		if err := fixture.database.UpsertModelCooldown(ctx, domain.ModelCooldown{
			ModelIdentity: "provider|" + modelID, ModelID: modelID, CooldownUntil: until, UpdatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	cool("model-primary", time.Now().UTC().Add(-time.Minute))
	if choice := resolve(); choice.Model.ID != "model-primary" {
		t.Fatalf("expired cooldown still skipped the primary: %#v", choice)
	}
	cool("model-primary", time.Now().UTC().Add(10*time.Minute))
	if choice := resolve(); choice.Model.ID != "model-backup" || !choice.Fallback {
		t.Fatalf("cooling primary: choice=%#v", choice)
	}
	cool("model-backup", time.Now().UTC().Add(10*time.Minute))
	if choice := resolve(); choice.Model.ID != "model-primary" {
		t.Fatalf("everything cooling: choice=%#v, want the configured primary", choice)
	}
}

func TestChannelPrimaryIdentity(t *testing.T) {
	for _, test := range []struct {
		config map[string]any
		want   string
	}{
		{nil, ""},
		{map[string]any{"runtime_default": map[string]any{"inherit": true, "model_id": "m"}}, ""},
		{map[string]any{"runtime_default": map[string]any{"model_source": "provider"}}, ""},
		{map[string]any{"runtime_default": map[string]any{"model_source": "provider", "model_id": "m"}}, "provider|m"},
		{map[string]any{"runtime_default": map[string]any{"model_source": "official", "wire_model": "gpt", "codex_account_id": "a"}}, "official|gpt|a"},
	} {
		if got := channelPrimaryIdentity(test.config); got != test.want {
			t.Fatalf("channelPrimaryIdentity(%v)=%q, want %q", test.config, got, test.want)
		}
	}
}

// Primary 0 is compared with the chain by its full identity, Antigravity
// account included: the chain entry that repeats primary 0 on the same account
// is skipped, while the same wire model on the Workspace login is a different
// model and must stay reachable.
func TestResolveChannelFallbackComparesAgyAccountWithPrimary(t *testing.T) {
	ctx := context.Background()
	fixture := newChannelAgyFixture(t)
	normalized, err := fixture.service.normalizeChannelRuntimeConfig(ctx, fixture.workspace.ID, map[string]any{
		"model_source": "agy_native", "wire_model": "channel-agy-model", "agy_account_id": fixture.first.ID,
		"fallback_models": []any{
			map[string]any{"model_source": "agy_native", "wire_model": "channel-agy-model", "agy_account_id": fixture.first.ID},
			map[string]any{"model_source": "agy_native", "wire_model": "channel-agy-model", "agy_account_id": ""},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := channelFallbackIdentity(channelRuntimePrimaryItem(normalized)); got != "agy_native|channel-agy-model|"+fixture.first.ID {
		t.Fatalf("primary identity=%q", got)
	}
	choice, ok := fixture.service.resolveChannelFallbackRuntime(ctx, normalized, fixture.workspace.ID, nil, map[string]domain.ModelCooldown{})
	if !ok {
		t.Fatal("no fallback resolved; the Workspace-login entry was taken for primary 0")
	}
	if choice.ModelSource != domain.ModelSourceAgyNative || choice.AgyAccountID != "" || !choice.Fallback {
		t.Fatalf("fallback choice=%#v, want the Workspace-login entry rather than a repeat of primary 0", choice)
	}
}
