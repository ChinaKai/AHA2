package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
)

type blockedPetWorkspacePreparer struct{}

func (blockedPetWorkspacePreparer) Prepare(context.Context, domain.Workspace, string, string, string, string, string) (app.PreparedWorkspace, error) {
	return app.PreparedWorkspace{}, errors.New("fixture workspace preparation failed")
}

func TestPetMCPTaskStatusWatchSource(t *testing.T) {
	h := newCoreMCPHarness(t)
	t.Cleanup(func() { _ = h.service.Shutdown(h.ctx) })
	task := createHardwareAPITask(t, h.database)
	pet := createPetDomainHTTPTask(t, h, task)
	if _, err := h.service.StartTask(h.ctx, pet.ID); err != nil {
		t.Fatal(err)
	}
	petTurn := createCoreTurn(t, h.database, pet, "main", "")
	token := h.issue(pet.ID, "main", petTurn.ID)
	now := time.Now().UTC()
	assistant, err := h.database.EnsureOwnerAssistant(h.ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.database.UpdateOwnerPetSettings(h.ctx, assistant.ID, true, "", assistant.PetActions, now); err != nil {
		t.Fatal(err)
	}
	// This test checks status sources with immediate delivery. Quiet hours
	// would defer the completion notification based on the time of day.
	if err := h.database.UpdateOwnerPetBudget(h.ctx, assistant.ID, assistant.PetIdleMinutes, false,
		assistant.PetQuietStart, assistant.PetQuietEnd, assistant.PetHourlyLimit, now); err != nil {
		t.Fatal(err)
	}
	if err := h.database.UpdateOwnerPetPermissions(h.ctx, assistant.ID, true, true, false, true, false, false, false, false, now); err != nil {
		t.Fatal(err)
	}
	url := h.server.URL + "/api/v1/pet/mcp"
	status, toolNames, _ := coreMCPToolsList(t, url, token)
	if status != http.StatusOK {
		t.Fatalf("list pet MCP tools: HTTP %d", status)
	}
	t.Logf("pet MCP tools/list: %s", strings.Join(toolNames, ", "))
	h.service.StartPetTaskNotifications()
	t.Cleanup(h.service.StopPetTaskNotifications)
	if _, err := h.service.FollowPetTask(h.ctx, task.ID); err != nil {
		t.Fatal(err)
	}

	call := func(name string, args map[string]string, targetID string) string {
		t.Helper()
		args["task_id"] = targetID
		result := coreMCPCallTool(t, url, token, name, args)
		if result.Status != http.StatusOK || result.IsError || result.Code != 0 {
			t.Fatalf("%s: %+v", name, result)
		}
		return result.Text
	}
	updatesFor := func(taskID string) []string {
		t.Helper()
		messages, err := h.database.ListMessages(h.ctx, pet.ID)
		if err != nil {
			t.Fatal(err)
		}
		var updates []string
		for _, message := range messages {
			if strings.Contains(message.Content, "\ntask_id="+taskID) {
				updates = append(updates, message.Content)
			}
		}
		return updates
	}
	waitForUpdate := func(taskID string, count int, fragments ...string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			updates := updatesFor(taskID)
			if len(updates) == count {
				for _, fragment := range fragments {
					if !strings.Contains(updates[count-1], fragment) {
						t.Fatalf("update missing %q: %q", fragment, updates[count-1])
					}
				}
				return
			}
			if len(updates) > count || time.Now().After(deadline) {
				t.Fatalf("want %d updates for Task %s, got %q", count, taskID, updates)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	assertNoWake := func(targetID string) {
		t.Helper()
		// The listener marks the watch synchronously before scheduling delivery.
		watch, err := h.database.PetTaskWatch(h.ctx, targetID)
		if err != nil || watch.LastNotifiedStatus != "" || watch.LastNotifiedTurnID != "" {
			t.Fatalf("pet's own status change affected the follow: %+v, %v", watch, err)
		}
		if updates := updatesFor(targetID); len(updates) != 0 {
			t.Fatalf("pet's own status change queued a wake: %q", updates)
		}
	}
	complete := func(targetID string) {
		t.Helper()
		call("aha_complete_task", map[string]string{"review_decision": "skipped", "review_reason": "task fixture"}, targetID)
	}
	assertLifecycle := func(status domain.TaskStatus, goalChange, eventType string) domain.Task {
		t.Helper()
		current, err := h.database.Task(h.ctx, task.ID)
		if err != nil || current.Status != status {
			t.Fatalf("want persisted status %s: %+v, %v", status, current, err)
		}
		if hasCompletedAt := !current.CompletedAt.IsZero(); hasCompletedAt != (status == domain.TaskCompleted) {
			t.Fatalf("unexpected completion timestamp for %s: %v", status, current.CompletedAt)
		}
		goals, err := h.database.TaskGoalHistory(h.ctx, task.ID, 10)
		if err != nil || len(goals) == 0 || goals[len(goals)-1].ChangeType != goalChange {
			t.Fatalf("want goal change %s: %+v, %v", goalChange, goals, err)
		}
		events, err := h.database.EventsAfter(h.ctx, "task", task.ID, 0, 100)
		if err != nil || len(events) == 0 || events[len(events)-1].Type != eventType {
			t.Fatalf("want persisted owner event %s: %+v, %v", eventType, events, err)
		}
		return current
	}

	ownerEvents, unsubscribe := h.service.Hub().Subscribe(task.ID)
	defer unsubscribe()
	assertPublished := func(eventType string) {
		t.Helper()
		select {
		case event := <-ownerEvents:
			if event.Type != eventType {
				t.Fatalf("want live owner event %s, got %s", eventType, event.Type)
			}
		default:
			t.Fatalf("missing live owner event %s", eventType)
		}
	}
	complete(task.ID)
	assertPublished("task_completed")
	if decision := assertLifecycle(domain.TaskCompleted, "complete", "task_completed").TaskReviewDecision; decision.ReviewDecidedBy != "pet" {
		t.Fatalf("missing pet completion audit: %+v", decision)
	}
	assertNoWake(task.ID)
	call("aha_reopen_task", map[string]string{}, task.ID)
	assertLifecycle(domain.TaskWaitingUser, "reopen", "task_reopened")
	assertPublished("task_reopened")
	assertNoWake(task.ID)

	// Pet delegation starts an independent Turn. Its result should wake the
	// pet even though it follows immediately after the pet's own reopen.
	text := call("aha_send_task_message", map[string]string{"content": "run after reopening"}, task.ID)
	var turn domain.Turn
	if err := json.Unmarshal([]byte(text), &turn); err != nil || turn.ID == "" {
		t.Fatalf("missing delegated Turn: %+v, %v", turn, err)
	}
	waitForUpdate(task.ID, 1, "waiting_user", "turn_id="+turn.ID)
	if stored, err := h.database.Turn(h.ctx, turn.ID); err != nil || stored.Status != domain.TurnSucceeded {
		t.Fatalf("new Turn did not succeed: %+v, %v", stored, err)
	}

	// The same waiting_user status and last Turn have already been reported.
	// The owner reopening after the pet completed it is a new transition.
	complete(task.ID)
	if err := h.service.ReopenTask(h.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	waitForUpdate(task.ID, 2, "waiting_user", "turn_id="+turn.ID)
	if err := h.service.CompleteTask(h.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	waitForUpdate(task.ID, 3, "completed")

	// With no active Turn, the interrupt tool closes a Round and directly
	// moves its Task to waiting_user.
	other := createCoreTaskInProject(t, h, task, "read-only")
	if _, err := h.service.FollowPetTask(h.ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	roundTurn := createCoreTurn(t, h.database, other, "main", "")
	roundTurn.Status = domain.TurnSucceeded
	if err := h.database.UpdateTurn(h.ctx, roundTurn, domain.TurnRunning); err != nil {
		t.Fatal(err)
	}
	call("aha_interrupt_task", map[string]string{}, other.ID)
	stored, err := h.database.Task(h.ctx, other.ID)
	if err != nil || stored.Status != domain.TaskWaitingUser {
		t.Fatalf("round interruption did not move Task to waiting_user: %+v, %v", stored, err)
	}
	assertNoWake(other.ID)

	// A pet start can encounter a genuine workspace block on the same
	// request. That status comes from preparation and should still notify.
	snapshot, err := h.database.RuntimeSnapshot(h.ctx, task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := h.service.CreateTask(h.ctx, app.CreateTaskInput{
		ProjectID: task.ProjectID, WorkspaceID: task.WorkspaceID, Title: "Blocked workspace", Request: "prepare workspace",
		ModelID: snapshot.ModelID, CollaborationMode: "single", MaxAgents: 1, StartMode: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}
	h.service.SetWorkspacePreparer(blockedPetWorkspacePreparer{})
	if result := coreMCPCallTool(t, url, token, "aha_start_task", map[string]string{"task_id": blocked.ID}); result.Status != http.StatusOK || !result.IsError || !strings.Contains(result.Text, "fixture workspace preparation failed") {
		t.Fatalf("want workspace preparation failure: %+v", result)
	}
	waitForUpdate(blocked.ID, 1, "blocked")
}
