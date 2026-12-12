package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

// toolIdleExecutor replays what the agy adapter emits when a background
// command never exits after the model wrote its reply (task-1098).
type toolIdleExecutor struct {
	mu    sync.Mutex
	calls int
}

func (executor *toolIdleExecutor) Execute(_ context.Context, _ ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	executor.mu.Lock()
	executor.calls++
	executor.mu.Unlock()
	const reply = "结论：已经修好。"
	emit(ExecutionEvent{Type: "agent_command_started", Data: map[string]any{"item_id": "bg-1", "tool_name": "run_command", "status": "in_progress"}})
	// usage_update shows the text early as the Turn's stream placeholder.
	emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": "结论：", "final": false, "intermediate": false, "streaming": true}})
	emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": reply, "final": false, "intermediate": false, "streaming": true}})
	tools := map[string]any{"active_tool_count": 1, "active_tools": []string{"run_command"}, "tool_name": "run_command", "reply_produced": true}
	stalled := map[string]any{"message": "waiting", "idle_ms": int64(91_000)}
	timeout := map[string]any{"message": "tool idle", "idle_ms": int64(1_800_000), "timeout_reason": "active_tool_idle_timeout"}
	for key, value := range tools {
		stalled[key], timeout[key] = value, value
	}
	emit(ExecutionEvent{Type: "agent_stalled", Data: stalled})
	emit(ExecutionEvent{Type: "agent_idle_timeout", Data: timeout})
	// The cancelled Turn fails; the adapter keeps the reply as an update.
	emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": reply, "final": false, "intermediate": true}})
	return ExecutionResult{Reply: reply, ExitCode: 1}, fmt.Errorf("agy ACP session/prompt: %w", backend.ErrBackendToolIdleTimeout)
}

func TestToolIdleTimeoutKeepsOneReplyCopyAndDoesNotRetryMain(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-tool-idle", Name: "Tool idle", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{ID: "workspace-tool-idle", ProjectID: project.ID, Name: "local", Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now}
	env := domain.EnvGroup{ID: "env-tool-idle", Name: "Env", ProviderID: "test", Backend: "codex", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	model := domain.Model{ID: "model-tool-idle", DisplayName: "Model", ProviderID: "test", Backend: "codex", WireModel: "model", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertEnvGroup(ctx, env) },
		func() error { return database.UpsertModel(ctx, model) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	executor := &toolIdleExecutor{}
	service := NewService(database, secretStore, executor)
	task, err := service.CreateTask(ctx, CreateTaskInput{ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "tool idle", Request: "fix it", ModelID: model.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SubmitMessage(ctx, task.ID, task.OriginalRequest); err != nil {
		t.Fatal(err)
	}
	var turns []domain.Turn
	deadline := time.Now().Add(15 * time.Second)
	for {
		turns, err = database.ListTurns(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(turns) > 0 && turns[0].Status.Terminal() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("turn did not finish: %#v", turns)
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitForNoActiveTurn(t, database, task.ID)
	// A retry would only hang on the same stuck command for another 30 minutes.
	time.Sleep(200 * time.Millisecond)
	turns, _ = database.ListTurns(ctx, task.ID)
	executor.mu.Lock()
	calls := executor.calls
	executor.mu.Unlock()
	if len(turns) != 1 || calls != 1 || turns[0].Status != domain.TurnFailed || turns[0].WaitingReason == waitingReasonBackendIdleTimeout {
		t.Fatalf("tool idle timeout turns=%#v calls=%d", turns, calls)
	}
	page, err := database.ConversationPageForAgent(ctx, task.ID, "main", 0, 0, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	var replies, streams int
	var stalled, timeout string
	for _, item := range page.Items {
		if item.TurnID != turns[0].ID {
			continue
		}
		switch {
		case item.RouteKind == "backend_stream":
			streams++
		case item.Kind == "agent_message_update" && item.Summary == "结论：已经修好。":
			replies++
		case item.Kind == "agent_stalled":
			stalled = item.Summary
		case item.Kind == "agent_idle_timeout":
			timeout = item.Summary
		}
	}
	if streams != 0 || replies != 1 {
		t.Fatalf("reply shown %d times as update and %d as stream placeholder: %#v", replies, streams, page.Items)
	}
	if !strings.Contains(stalled, "run_command") || !strings.Contains(stalled, "1m31s") || !strings.Contains(stalled, "正文已输出") {
		t.Fatalf("stall summary = %q", stalled)
	}
	if !strings.Contains(timeout, "run_command") || !strings.Contains(timeout, "30m0s") || !strings.Contains(timeout, "工具静默上限") {
		t.Fatalf("tool idle summary = %q", timeout)
	}
}

func TestDeriveActivityNamesTheOpenToolDuringAStall(t *testing.T) {
	now := time.Now().UTC()
	turn := domain.Turn{ID: "turn", Status: domain.TurnRunning, StartedAt: now.Add(-time.Hour), StalledAt: now.Add(-time.Minute)}
	state := &domain.TurnActivityState{OpenTools: []domain.ActivityToolCall{{ID: "bg-1", Name: "run_command", Since: now.Add(-time.Hour)}}}
	if activity := domain.DeriveActivity(turn, state, now); activity.Phase != domain.ActivityWaitingBackend || activity.ToolName != "run_command" {
		t.Fatalf("stalled activity = %#v", activity)
	}
	if activity := domain.DeriveActivity(turn, nil, now); activity.Phase != domain.ActivityWaitingBackend || activity.ToolName != "" {
		t.Fatalf("stall without tools = %#v", activity)
	}
	// agy reports its ACP toolCallId as item_id; the tracker must close it.
	service := &Service{activities: map[string]*domain.TurnActivityState{}, now: time.Now}
	service.noteExecutionActivity(turn, ExecutionEvent{Type: "agent_command_started", Data: map[string]any{"item_id": "a", "tool_name": "run_command"}})
	service.noteExecutionActivity(turn, ExecutionEvent{Type: "agent_command_started", Data: map[string]any{"item_id": "b", "tool_name": "read_file"}})
	service.noteExecutionActivity(turn, ExecutionEvent{Type: "agent_command_finished", Data: map[string]any{"item_id": "a"}})
	if state := service.activityState(turn.ID); len(state.OpenTools) != 1 || state.OpenTools[0].Name != "read_file" {
		t.Fatalf("open tools after closing a = %#v", state.OpenTools)
	}
}
