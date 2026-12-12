package app

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ChinaKai/AHA2/internal/codexaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
)

// A Task saved with Fast while the model offered it keeps FastMode=true in its
// snapshot. When an account refresh later drops the priority tier, the next
// Turn must hand the executor a model that says "no Fast" (the executor then
// sends no service_tier=priority; see execution's fast_mode_test.go), without
// the owner re-editing the Agent.
func TestFastModeFollowsLiveCodexAccountCatalog(t *testing.T) {
	fixture := newAgentSourceFixture(t)
	ctx := fixture.ctx
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "codex-secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := secretStore.PutMany(map[string]string{"codex/source": `{"tokens":{"access_token":"synthetic"}}`}); err != nil {
		t.Fatal(err)
	}
	fixture.service.SetCodexAccountManager(codexaccount.New(ctx, fixture.store, secretStore, "", "codex"))
	setTiers := func(tiers []domain.CodexServiceTier) {
		t.Helper()
		account, err := fixture.store.CodexAccount(ctx, fixture.account)
		if err != nil {
			t.Fatal(err)
		}
		account.AvailableModels[0].ServiceTiers = tiers
		if err := fixture.store.UpsertCodexAccount(ctx, account); err != nil {
			t.Fatal(err)
		}
	}
	setTiers([]domain.CodexServiceTier{{ID: domain.CodexFastServiceTier, Name: "Fast"}})
	fast := true
	saved, err := fixture.service.ApplyAgentConfig(ctx, fixture.task.ID, "main", UpdateAgentConfigInput{
		ModelSource: domain.ModelSourceOfficial, AccountMode: domain.AccountModeManaged,
		WireModel: fixture.official, CodexAccountID: fixture.account, FastMode: &fast,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !saved.Agent.FastMode {
		t.Fatal("Fast was not saved for a model that offers it")
	}
	captured := make(chan ExecutionRequest, 4)
	fixture.service.executor = workspaceLoginTestExecutor(func(_ context.Context, request ExecutionRequest) (ExecutionResult, error) {
		captured <- request
		return ExecutionResult{Reply: "ok", ProviderSessionID: "thread"}, nil
	})
	run := func(text string) ExecutionRequest {
		t.Helper()
		turn, err := fixture.service.SubmitMessage(ctx, fixture.task.ID, text)
		if err != nil {
			t.Fatal(err)
		}
		request := awaitAccountExecution(t, captured)
		waitForTurn(t, fixture.store, turn.ID, domain.TurnSucceeded)
		return request
	}
	offers := func(request ExecutionRequest) (bool, bool) {
		value, known := request.Model.Capabilities["supports_fast_mode"].(bool)
		return value, known
	}

	// The account refresh drops priority after Fast was saved.
	setTiers([]domain.CodexServiceTier{})
	request := run("Fast withdrawn")
	if !request.Snapshot.FastMode {
		t.Fatal("the test needs the old snapshot to still ask for Fast")
	}
	if value, known := offers(request); !known || value {
		t.Fatalf("after the refresh dropped priority the model still offers Fast: %v (known %v)", value, known)
	}
	stored, err := fixture.store.Model(ctx, request.Model.ID)
	if err != nil {
		t.Fatal(err)
	}
	if value, _ := stored.Capabilities["supports_fast_mode"].(bool); !value {
		t.Fatal("the run-time overlay must not rewrite the stored model row")
	}

	// The overlay itself: Fast offered, tiers unknown, and Fast not requested.
	snapshot := request.Snapshot
	for _, tc := range []struct {
		name  string
		tiers []domain.CodexServiceTier
		fast  bool
		want  any
	}{
		{"offered", []domain.CodexServiceTier{{ID: domain.CodexFastServiceTier}}, true, true},
		{"withdrawn", []domain.CodexServiceTier{}, true, false},
		{"unknown keeps stored", nil, true, true},
		{"not requested keeps stored", []domain.CodexServiceTier{}, false, true},
	} {
		setTiers(tc.tiers)
		snapshot.FastMode = tc.fast
		got := fixture.service.withLiveCodexFastSupport(ctx, snapshot, stored).Capabilities["supports_fast_mode"]
		if got != tc.want {
			t.Errorf("%s: supports_fast_mode = %v, want %v", tc.name, got, tc.want)
		}
	}
}
