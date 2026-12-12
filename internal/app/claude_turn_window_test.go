package app

import (
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// R2-M1: a Turn records the window its run was launched with, resolved the
// way execution resolves it. After the model is renamed, the next Turn runs
// with the new name and records its window, while the earlier Turn keeps the
// window it actually had.
func TestClaudeTurnRecordsLaunchWindowAcrossModelRename(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "")
	t.Setenv("ANTHROPIC_MODEL", "")
	ctx := t.Context()
	proceed := make(chan struct{})
	close(proceed)
	executor := agyTurnExecutor{started: make(chan ExecutionRequest, 4), proceed: map[string]chan struct{}{"rename": proceed}}
	fixture := newAgyTurnFixture(t, executor)
	service, database := fixture.service, fixture.database
	now := time.Now().UTC()
	group := domain.EnvGroup{
		ID: "env-rename", Name: "Gateway", ProviderID: "provider-rename", Backend: "claude", Revision: 1,
		Environment: map[string]string{"ANTHROPIC_BASE_URL": "https://gateway.example", "ANTHROPIC_MODEL": "glm-old"},
		SecretRefs:  map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-rename", DisplayName: "GLM", ProviderID: "provider-rename", Source: domain.ModelSourceProvider,
		Backend: "claude", WireModel: "glm-old", WireAPI: "anthropic_messages", DefaultEnvGroupID: group.ID,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertEnvGroup(ctx, group); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: "project-agy", WorkspaceID: "workspace-agy", Title: "rename", Request: "test",
		Isolation: "inplace", Backend: "claude", ModelID: model.ID, WireModel: model.WireModel,
		Filesystem: "workspace-write", Approval: "never", CollaborationMode: "single",
	})
	if err != nil {
		t.Fatal(err)
	}
	settle := func(turn domain.Turn) domain.Turn {
		t.Helper()
		waitForTurn(t, database, turn.ID, domain.TurnSucceeded)
		for until := time.Now().Add(10 * time.Second); time.Now().Before(until); {
			service.mu.Lock()
			_, running := service.cancels[turn.ID]
			service.mu.Unlock()
			if !running {
				stored, err := database.Turn(ctx, turn.ID)
				if err != nil {
					t.Fatal(err)
				}
				return stored
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("Turn bookkeeping did not finish")
		return domain.Turn{}
	}

	first := fixture.submit(t, task)
	request := executor.awaitStart(t, "rename")
	if run := ResolveClaudeRun(request.Snapshot, request.Model, request.Workspace, request.Environment); run.Model != "glm-old" {
		t.Fatalf("first run --model = %q, want glm-old", run.Model)
	}
	first = settle(first)
	if first.ContextWindow != 200_000 {
		t.Fatalf("first Turn window = %d, want the 200000 gateway fallback it ran with", first.ContextWindow)
	}

	// Rename the model and keep its env group in step, as the model editor does.
	model.WireModel = "glm-new[1m]"
	group.Environment["ANTHROPIC_MODEL"] = "glm-new[1m]"
	if err := database.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertEnvGroup(ctx, group); err != nil {
		t.Fatal(err)
	}
	second := fixture.submit(t, task)
	request = executor.awaitStart(t, "rename")
	run := ResolveClaudeRun(request.Snapshot, request.Model, request.Workspace, request.Environment)
	if run.Model != "glm-new[1m]" {
		t.Fatalf("second run --model = %q, want glm-new[1m]", run.Model)
	}
	second = settle(second)
	if second.ContextWindow != 1_000_000 {
		t.Fatalf("second Turn window = %d, want the 1000000 its run had", second.ContextWindow)
	}
	if stored, err := database.Turn(ctx, first.ID); err != nil || stored.ContextWindow != 200_000 {
		t.Fatalf("first Turn window was rewritten: %d (%v)", stored.ContextWindow, err)
	}
}
