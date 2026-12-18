package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

type petCancelDraftFixture struct {
	*petTaskFixture
	project   domain.Project
	workspace domain.Workspace
}

func newPetCancelDraftFixture(t *testing.T) petCancelDraftFixture {
	t.Helper()
	f := newPetTaskFixture(t)
	if _, err := f.service.OwnerAssistant(f.ctx); err != nil {
		t.Fatal(err)
	}
	setPetCancelDraftPermissions(t, f, true)
	project, err := f.service.PetCreateProject(f.ctx, PetCreateProjectInput{Name: "草稿项目"})
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := f.service.PetCreateWorkspace(f.ctx, PetCreateWorkspaceInput{
		ProjectID: project.ID, Name: "草稿 Workspace", RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return petCancelDraftFixture{petTaskFixture: f, project: project, workspace: workspace}
}

func setPetCancelDraftPermissions(t *testing.T, f *petTaskFixture, createTasks bool) {
	t.Helper()
	if _, err := f.service.UpdateOwnerPetSettings(f.ctx, PetSettingsInput{
		Enabled: true, ChatModelID: f.model.ID, Actions: []string{"walk"},
		IdleMinutes: 5, QuietStart: 22, QuietEnd: 8, HourlyLimit: 2,
		AllowViewTasks: boolPointer(true), AllowCreateTasks: boolPointer(createTasks),
		AllowCreateWorkspaces: boolPointer(true), AllowMessageTasks: boolPointer(true),
	}); err != nil {
		t.Fatal(err)
	}
}

func (f petCancelDraftFixture) draft(t *testing.T, title string) domain.Task {
	t.Helper()
	task, err := f.service.PetCreateTask(f.ctx, PetCreateTaskInput{
		ProjectID: f.project.ID, WorkspaceID: f.workspace.ID, Title: title,
		Request: "草稿需求", Filesystem: "read-only", Start: boolPointer(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != domain.TaskDraft {
		t.Fatalf("%s status=%s, want draft", title, task.Status)
	}
	return task
}

func (f petCancelDraftFixture) cancel(taskID, reason string) (map[string]any, error) {
	input, _ := json.Marshal(map[string]string{"task_id": taskID, "reason": reason})
	raw, err := f.service.PetMCPToolForTask(f.ctx, petTaskID, "aha_task_lifecycle",
		json.RawMessage(`{"action":"cancel_draft","input":`+string(input)+`}`))
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		return nil, err
	}
	return result, nil
}

func requireCancelDraftRefused(t *testing.T, err error, want string) {
	t.Helper()
	coded, ok := AsCodedError(err)
	if !ok || coded.Code != ErrCodeTaskNotCancellableDraft || !strings.Contains(coded.Message, want) {
		t.Fatalf("refusal = %v, want %s containing %q", err, ErrCodeTaskNotCancellableDraft, want)
	}
}

func TestPetCancelDraftClosesNeverRunDraft(t *testing.T) {
	f := newPetCancelDraftFixture(t)
	task := f.draft(t, "撤回的草稿")
	// The Owner also follows it: the cancellation clears that follow too.
	if _, err := f.service.FollowPetTask(f.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	before, err := f.service.PetWorkState(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !petOpenTaskListed(before.OpenTasks, task.ID) || !petWatchedTaskListed(before.WatchedTasks, task.ID) {
		t.Fatalf("draft was not followed before cancel: open=%+v watched=%+v", before.OpenTasks, before.WatchedTasks)
	}

	result, err := f.cancel(task.Code, "owner 撤回需求")
	if err != nil {
		t.Fatal(err)
	}
	if result["task_id"] != task.ID || result["status"] != string(domain.TaskCancelled) || result["previous_status"] != string(domain.TaskDraft) {
		t.Fatalf("result=%v", result)
	}
	stored, err := f.database.Task(f.ctx, task.ID)
	if err != nil || stored.Status != domain.TaskCancelled || stored.TaskWorkspacePath != "" {
		t.Fatalf("stored=%+v err=%v", stored, err)
	}
	if turns, err := f.database.TaskTurnCount(f.ctx, task.ID); err != nil || turns != 0 {
		t.Fatalf("cancel created turns=%d err=%v", turns, err)
	}
	if _, err := f.database.PetTaskWatch(f.ctx, task.ID); err == nil {
		t.Fatal("follow survived the cancellation")
	}
	events, err := f.database.ListPetEventsByKind(f.ctx, "task_cancelled", 10)
	if err != nil || len(events) != 1 || events[0].Detail != task.ID || !strings.Contains(events[0].Status, "owner 撤回需求") {
		t.Fatalf("audit events=%+v err=%v", events, err)
	}
	after, err := f.service.PetWorkState(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if petOpenTaskListed(after.OpenTasks, task.ID) || petWatchedTaskListed(after.WatchedTasks, task.ID) {
		t.Fatalf("cancelled draft still followed: open=%+v watched=%+v", after.OpenTasks, after.WatchedTasks)
	}
	cancelledWork := false
	for _, item := range after.Work {
		if item.Kind == "task_cancelled" && item.TargetID == task.ID && item.CurrentStatus == string(domain.TaskCancelled) {
			cancelledWork = true
		}
	}
	if !cancelledWork {
		t.Fatalf("recent work does not show the cancellation: %+v", after.Work)
	}
	// The Owner workbench list hides it like any other cancelled Task.
	views, err := f.service.PetTaskWatchList(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range views {
		if view.TaskID == task.ID {
			t.Fatalf("workbench still lists the cancelled draft: %+v", view)
		}
	}

	// A second call is refused: it is no longer a draft.
	_, err = f.cancel(task.ID, "")
	requireCancelDraftRefused(t, err, "cancelled")
}

func TestPetCancelDraftRefusesAnythingButANeverRunDraft(t *testing.T) {
	f := newPetCancelDraftFixture(t)

	withTurn := f.draft(t, "已有 Turn 的草稿")
	now := time.Now().UTC()
	message := domain.Message{ID: domain.NewID("message"), TaskID: withTurn.ID, Role: "user", Sender: "pet", Content: "跑过", CreatedAt: now}
	if err := f.database.AddMessage(f.ctx, message); err != nil {
		t.Fatal(err)
	}
	if err := f.database.CreateTurn(f.ctx, domain.Turn{
		ID: domain.NewID("turn"), TaskID: withTurn.ID, AgentID: "main", Sequence: 1, RoundID: domain.NewID("round"),
		InputMessageID: message.ID, Status: domain.TurnSucceeded, RuntimeConfigSnapshotID: withTurn.RuntimeConfigSnapshotID,
		QueuedAt: now, FinishedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	_, err := f.cancel(withTurn.ID, "")
	requireCancelDraftRefused(t, err, "Turn")

	withWorkspace := f.draft(t, "已绑定目录的草稿")
	if err := f.database.UpdateTaskWorkspace(f.ctx, withWorkspace.ID, t.TempDir(), "", "", "", timeString(now)); err != nil {
		t.Fatal(err)
	}
	_, err = f.cancel(withWorkspace.ID, "")
	requireCancelDraftRefused(t, err, "工作目录")

	started, err := f.service.PetCreateTask(f.ctx, PetCreateTaskInput{
		ProjectID: f.project.ID, WorkspaceID: f.workspace.ID, Title: "已启动",
		Request: "直接启动", Filesystem: "read-only", Start: boolPointer(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForTask(t, f.database, started.ID, domain.TaskWaitingUser)
	_, err = f.cancel(started.ID, "")
	requireCancelDraftRefused(t, err, "只能取消从未启动的草稿")

	_, err = f.cancel(petTaskID, "")
	requireCancelDraftRefused(t, err, "宠物自己的 Task")

	if _, err := f.cancel("task-does-not-exist", ""); err == nil {
		t.Fatal("unknown Task was cancelled")
	}
	if _, err := f.cancel("", ""); err == nil {
		t.Fatal("empty task_id was accepted")
	}
	plain := f.draft(t, "无权限时的草稿")
	if _, err := f.cancel(plain.ID, strings.Repeat("长", 501)); err == nil {
		t.Fatal("oversized reason was accepted")
	}

	// create_tasks is the gate, as for start/reopen; the grouped action and
	// capabilities follow the live switch.
	setPetCancelDraftPermissions(t, f.petTaskFixture, false)
	_, err = f.cancel(plain.ID, "")
	if coded, ok := AsCodedError(err); !ok || coded.Code != ErrCodePetPermissionDenied {
		t.Fatalf("without create_tasks: %v", err)
	}
	capabilities, err := f.service.PetCapabilities(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range capabilities.Tools {
		if tool.Name == "aha_task_lifecycle" && strings.Contains(strings.Join(tool.Actions, ","), "cancel_draft") {
			t.Fatalf("capabilities list cancel_draft without create_tasks: %v", tool.Actions)
		}
	}
	setPetCancelDraftPermissions(t, f.petTaskFixture, true)
	capabilities, err = f.service.PetCapabilities(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, tool := range capabilities.Tools {
		if tool.Name == "aha_task_lifecycle" && strings.Contains(strings.Join(tool.Actions, ","), "cancel_draft") {
			listed = true
		}
	}
	if !listed {
		t.Fatal("capabilities omit cancel_draft with create_tasks")
	}

	for _, id := range []string{withTurn.ID, withWorkspace.ID, plain.ID} {
		if task, err := f.database.Task(f.ctx, id); err != nil || task.Status != domain.TaskDraft {
			t.Fatalf("%s changed: %+v %v", id, task, err)
		}
	}
	if pet, err := f.database.Task(f.ctx, petTaskID); err != nil || pet.Status == domain.TaskCancelled {
		t.Fatalf("pet task=%+v err=%v", pet, err)
	}
}

// The store write itself refuses a draft that has a Turn or a workspace, so a
// start racing the app-level checks cannot be closed behind its back.
func TestStoreCancelDraftGuardsTurnsAndWorkspaceInTheSameWrite(t *testing.T) {
	f := newPetCancelDraftFixture(t)
	now := time.Now().UTC()
	withTurn := f.draft(t, "竞态 Turn")
	message := domain.Message{ID: domain.NewID("message"), TaskID: withTurn.ID, Role: "user", Sender: "owner", Content: "x", CreatedAt: now}
	if err := f.database.AddMessage(f.ctx, message); err != nil {
		t.Fatal(err)
	}
	if err := f.database.CreateTurn(f.ctx, domain.Turn{
		ID: domain.NewID("turn"), TaskID: withTurn.ID, AgentID: "main", Sequence: 1, RoundID: domain.NewID("round"),
		InputMessageID: message.ID, Status: domain.TurnQueued, RuntimeConfigSnapshotID: withTurn.RuntimeConfigSnapshotID, QueuedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	withWorkspace := f.draft(t, "竞态目录")
	if err := f.database.UpdateTaskWorkspace(f.ctx, withWorkspace.ID, t.TempDir(), "", "", "", timeString(now)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{withTurn.ID, withWorkspace.ID} {
		if err := f.database.CancelDraftTask(f.ctx, id, timeString(now), store.TaskStatusSourcePetControl); err == nil {
			t.Fatalf("store cancelled %s", id)
		}
		if task, err := f.database.Task(f.ctx, id); err != nil || task.Status != domain.TaskDraft {
			t.Fatalf("%s: %+v %v", id, task, err)
		}
	}
	clean := f.draft(t, "干净草稿")
	if err := f.database.CancelDraftTask(f.ctx, clean.ID, timeString(now), store.TaskStatusSourcePetControl); err != nil {
		t.Fatal(err)
	}
	if task, err := f.database.Task(f.ctx, clean.ID); err != nil || task.Status != domain.TaskCancelled {
		t.Fatalf("clean draft: %+v %v", task, err)
	}
}

func petOpenTaskListed(tasks []PetOpenTask, id string) bool {
	for _, task := range tasks {
		if task.ID == id {
			return true
		}
	}
	return false
}

func petWatchedTaskListed(tasks []PetWatchedTask, id string) bool {
	for _, task := range tasks {
		if task.ID == id {
			return true
		}
	}
	return false
}
