package app

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// Completing and reopening a Task are status changes the server performs, so
// the goal timeline must show them without waiting for an Agent to declare
// them. Before this, "complete" and "reopen" appeared only when an Agent
// remembered to write the event itself.
func TestTaskCompletionAndReopenAreRecordedOnTheGoalTimeline(t *testing.T) {
	fixture := newPetTaskFixture(t)
	project := domain.Project{ID: "project-memory-lifecycle", Name: "Lifecycle", CreatedAt: fixture.createdAt, UpdatedAt: fixture.createdAt}
	workspace := domain.Workspace{
		ID: "workspace-memory-lifecycle", ProjectID: project.ID, Name: "lifecycle", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: fixture.createdAt, UpdatedAt: fixture.createdAt,
	}
	if err := fixture.database.CreateProject(fixture.ctx, project); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.CreateWorkspace(fixture.ctx, workspace); err != nil {
		t.Fatal(err)
	}
	task, err := fixture.service.CreateTask(fixture.ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "lifecycle", Request: "fix the login timeout",
		ModelID: fixture.model.ID, Isolation: "inplace", Filesystem: "workspace-write", Approval: "never",
		CollaborationMode: "single", MaxAgents: 1, StartMode: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.StartTask(fixture.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.CompleteTask(fixture.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.ReopenTask(fixture.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	memory, err := fixture.database.TaskMemory(fixture.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	kinds := make([]string, 0, len(memory.GoalHistory))
	for _, event := range memory.GoalHistory {
		kinds = append(kinds, event.ChangeType)
		if event.GoalAfter != "fix the login timeout" || event.Reason == "" {
			t.Fatalf("lifecycle event changed the goal or has no reason: %#v", event)
		}
	}
	if len(kinds) != 3 || kinds[0] != "set" || kinds[1] != "complete" || kinds[2] != "reopen" {
		t.Fatalf("goal timeline=%v, want set, complete, reopen", kinds)
	}
	if memory.CurrentGoal != "fix the login timeout" {
		t.Fatalf("a lifecycle event rewrote the goal: %q", memory.CurrentGoal)
	}
}

func TestTaskMemoryCarriesPersistedLinesIntoNextTurnPrompt(t *testing.T) {
	fixture := newPetDeskFixture(t)
	// The fixture starts a Pet introduction on the same executor. Let it
	// finish before recording the prompts for this Task.
	waitForTask(t, fixture.database, petTaskID, domain.TaskWaitingUser)
	executor := fixture.service.executor.(*stubExecutor)
	initialPrompts, _ := executor.requestHistory()
	task, err := fixture.service.CreateTask(fixture.ctx, CreateTaskInput{
		ProjectID: fixture.project.ID, WorkspaceID: fixture.workspace.ID, Title: "Parallel work",
		Request: "Verify release", ModelID: fixture.model.ID, Isolation: "inplace", Filesystem: "workspace-write",
		Approval: "never", CollaborationMode: "single", MaxAgents: 1, StartMode: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.StartTask(fixture.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	submitAndWait := func(content string) domain.Turn {
		t.Helper()
		if _, err := fixture.service.SubmitAgentMessage(fixture.ctx, task.ID, "main", content); err != nil {
			t.Fatal(err)
		}
		// The Turn is terminal before afterTurnTerminal sweeps the inbox and
		// settles the Round. Wait for settlement before reading the result or
		// submitting the next message.
		waitForTask(t, fixture.database, task.ID, domain.TaskWaitingUser)
		// A scheduler other than SubmitAgentMessage can claim the message.
		// Read its persisted Turn link to identify the actual execution.
		messages, err := fixture.database.ListMessages(fixture.ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, message := range messages {
			if message.Role != "user" || message.Content != content {
				continue
			}
			if message.TurnID == "" {
				t.Fatalf("message %q has no Turn after the Round settled", content)
			}
			turn, err := fixture.database.Turn(fixture.ctx, message.TurnID)
			if err != nil {
				t.Fatal(err)
			}
			if turn.Status != domain.TurnSucceeded {
				t.Fatalf("Turn %s for %q ended as %s: %s", turn.ID, content, turn.Status, turn.Error)
			}
			return turn
		}
		t.Fatalf("message %q was not persisted", content)
		return domain.Turn{}
	}
	first := submitAndWait("Start verification")

	title, owner, state, step := "Verify on a device", "self", "open", "Build sent to the device"
	plan := "Ask QA for a loaner"
	patches := []domain.TaskLinePatch{{ID: "device", Title: &title, Owner: &owner, State: &state, Step: &step, Plan: &plan}}
	if err := fixture.database.UpdateTaskMemory(fixture.ctx, task.ID, first, fixture.now, patches,
		func(memory *domain.TaskMemory) (*domain.TaskGoalChange, error) {
			return applyMemoryUpdate(memory, first, fixture.now, MemoryUpdate{Lines: patches})
		}); err != nil {
		t.Fatal(err)
	}
	submitAndWait("Continue")
	prompts, _ := executor.requestHistory()
	prompts = prompts[len(initialPrompts):]
	if len(prompts) != 2 {
		t.Fatalf("received %d executor prompts for two Turns", len(prompts))
	}
	patch := "device: Verify on a device (owner: self, state: open) | step: Build sent to the device | plan: Ask QA for a loaner"
	last := prompts[len(prompts)-1]
	if strings.Contains(prompts[0], patch) || !strings.Contains(last, patch) {
		t.Fatalf("expected the persisted line in the second prompt: %q", last)
	}
	if strings.Contains(last, "ended without updating this card") {
		t.Fatal("a state card with only a line update was flagged as stale")
	}
}

// Exercise the write API inside a running Turn, then inspect exactly what
// the scheduler packed for the two Turns following a real reopen.
func TestMemoryExecutorAcrossReopenAndPartialWrite(t *testing.T) {
	f, project, workspace, _ := petGitFixture(t)
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	task, err := f.service.CreateTask(f.ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "Memory handoff",
		Request: "Check a simulated release", ModelID: f.model.ID, Isolation: "inplace",
		CollaborationMode: "single", MaxAgents: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	const old = "pre-close-step"
	const waiting = "old-question"
	const limit = "standing-fixture-limit"
	const plan = "old-qa-plan"
	const next = "new-scope-check"
	f.service.executor = workspaceLoginTestExecutor(func(ctx context.Context, request ExecutionRequest) (ExecutionResult, error) {
		if request.Turn.TaskID != task.ID {
			return ExecutionResult{Reply: "unrelated"}, nil
		}
		var u MemoryUpdate
		switch request.Turn.Sequence {
		case 1:
			title, owner, state, action := "original-qa", "self", "open", plan
			u = MemoryUpdate{NextSteps: &[]string{old}, OpenQuestions: &[]string{waiting}, AddConstraints: []string{limit},
				Lines: []domain.TaskLinePatch{{ID: "qa", Title: &title, Owner: &owner, State: &state, Plan: &action}}}
		case 2:
			u = MemoryUpdate{NextSteps: &[]string{next}}
		default:
			return ExecutionResult{Reply: "read"}, nil
		}
		claims := agentapi.Claims{TaskID: task.ID, AgentID: "main", TurnID: request.Turn.ID}
		m, err := f.service.UpdateAgentMemory(ctx, claims, u)
		if err != nil {
			return ExecutionResult{}, err
		}
		if m.View == nil || m.View.Stale || m.View.NextSteps != domain.MemoryCurrent {
			return ExecutionResult{}, fmt.Errorf("current turn did not see its own write: %+v", m.View)
		}
		return ExecutionResult{Reply: "saved"}, nil
	})
	for i := 1; i <= 3; i++ {
		turn, err := f.service.SubmitMessage(f.ctx, task.ID, fmt.Sprintf("step %d", i))
		if err != nil {
			t.Fatal(err)
		}
		waitForTurn(t, f.database, turn.ID, domain.TurnSucceeded)
		waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
		saved, err := f.database.Turn(f.ctx, turn.ID)
		if err != nil {
			t.Fatal(err)
		}
		prompt := saved.PromptSnapshot
		if i == 1 {
			if err := f.service.CompleteTask(f.ctx, task.ID); err != nil {
				t.Fatal(err)
			}
			if err := f.service.ReopenTask(f.ctx, task.ID); err != nil {
				t.Fatal(err)
			}
			continue
		}
		for _, s := range []string{old, waiting, plan, "original-qa"} {
			if strings.Contains(prompt, s) {
				t.Fatalf("turn %d restored %q", i, s)
			}
		}
		if !strings.Contains(prompt, limit) || strings.Contains(prompt, next) != (i == 3) {
			t.Fatalf("turn %d lost the limit or supplied the wrong step", i)
		}
	}
}
