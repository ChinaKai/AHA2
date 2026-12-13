package httpapi

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/execution"
)

// Eighth review (task-1106): a guide Task starts only once its workspace is
// prepared, an operation stays with its owner, kind and target, and every
// created Task answers what happened to its first Turn (start_state), with a
// way back by the operation when that is not "started".

// heldPreparer holds the first workspace preparation until the test sends
// its outcome (nil: prepare for real, an error: fail). Later ones pass.
type heldPreparer struct {
	inner   execution.WorkspacePreparer
	used    atomic.Bool
	reached chan struct{}
	outcome chan error
}

func (f *onboardingCreateFixture) holdPreparation() *heldPreparer {
	held := &heldPreparer{reached: make(chan struct{}), outcome: make(chan error, 1)}
	f.app.SetWorkspacePreparer(held)
	// A failed test must not leave the create held: the server's Close
	// waits for it.
	f.t.Cleanup(func() {
		select {
		case held.outcome <- errors.New("test ended"):
		default:
		}
	})
	return held
}

func (p *heldPreparer) hold(ctx context.Context) error {
	if p.used.Swap(true) {
		return nil
	}
	close(p.reached)
	select {
	case err := <-p.outcome:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *heldPreparer) Prepare(ctx context.Context, item domain.Workspace, taskID, target, branch, isolation, dir string) (app.PreparedWorkspace, error) {
	if err := p.hold(ctx); err != nil {
		return app.PreparedWorkspace{}, err
	}
	return p.inner.Prepare(ctx, item, taskID, target, branch, isolation, dir)
}

func (p *heldPreparer) PrepareAtBase(ctx context.Context, item domain.Workspace, taskID, target, branch, dir, base string) (app.PreparedWorkspace, error) {
	if err := p.hold(ctx); err != nil {
		return app.PreparedWorkspace{}, err
	}
	return p.inner.PrepareAtBase(ctx, item, taskID, target, branch, dir, base)
}

func wantStartState(t *testing.T, label string, reply onboardingReply, status int, state string) {
	t.Helper()
	if reply.err != nil || reply.status != status || reply.body["start_state"] != state ||
		reply.body["started"] != (state == taskStarted) || reply.body["start_message"] == nil {
		t.Fatalf("%s = %d %v (%v), want %d %s", label, reply.status, reply.body, reply.err, status, state)
	}
}

// The original create is held in workspace preparation; another server on
// the same database replays the operation. While preparing nothing is sent
// and the answer is "preparing"; a replay still waiting when preparation
// ends follows its outcome; afterwards concurrent replays start the Task
// once, or (preparation failed) never.
func TestOnboardingReplayWaitsForWorkspacePreparation(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"prepared", "failed"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			f := newOnboardingCreateFixture(t)
			held := f.holdPreparation()
			g := f.peer()
			g.server.onboardingCreates.wait = 300 * time.Millisecond
			payload := f.taskPayload("Held "+outcome, "op_task_held_"+outcome)
			original := make(chan onboardingReply, 1)
			go func() { original <- f.post("/api/v1/tasks", payload) }()
			waitFor(t, held.reached, "workspace preparation held")
			tasks := f.tasksTitled("Held " + outcome)
			if len(tasks) != 1 || tasks[0].Status != domain.TaskPreparing {
				t.Fatalf("tasks while preparing = %+v", tasks)
			}
			taskID := tasks[0].ID
			// Replays at once on one server also wait for each other (the
			// operation lock, bounded as well): those answer "in progress".
			preparing := 0
			for _, reply := range concurrently(4, "/api/v1/tasks", payload, g) {
				if reply.status == http.StatusConflict && reply.body["error"] == "onboarding_operation_in_progress" {
					continue
				}
				wantStartState(t, "replay while preparing", reply, http.StatusAccepted, taskStartPreparing)
				if objectID(reply.body, "task") != taskID {
					t.Fatalf("replay while preparing answered %v", reply.body)
				}
				preparing++
			}
			if preparing == 0 {
				t.Fatal("no replay answered that the workspace is still being prepared")
			}
			f.wantStarted("while preparing", taskID, 0, 0)

			g.server.onboardingCreates.wait = 10 * time.Second
			waiting := make(chan onboardingReply, 1)
			go func() { waiting <- g.post("/api/v1/tasks", payload) }()
			time.Sleep(300 * time.Millisecond)
			f.wantStarted("while a replay waits", taskID, 0, 0)
			if outcome == "prepared" {
				held.outcome <- nil
			} else {
				held.outcome <- errors.New("injected: workspace preparation failed")
			}
			first, late := <-original, <-waiting
			if outcome == "prepared" {
				wantStartState(t, "original create", first, http.StatusCreated, taskStarted)
				wantStartState(t, "replay that waited", late, http.StatusOK, taskStarted)
			} else {
				if first.status != http.StatusInternalServerError || first.body["error"] != "onboarding_create_incomplete" {
					t.Fatalf("original create = %d %v", first.status, first.body)
				}
				wantStartState(t, "replay that waited", late, http.StatusOK, taskStartFailed)
			}
			for _, reply := range concurrently(6, "/api/v1/tasks", payload, f, g) {
				if outcome == "prepared" {
					wantStartState(t, "replay after preparation", reply, http.StatusOK, taskStarted)
				} else {
					wantStartState(t, "replay after failed preparation", reply, http.StatusOK, taskStartFailed)
				}
			}
			if outcome == "prepared" {
				f.wantStarted("after preparation", taskID, 1, 1)
			} else {
				f.wantStarted("after failed preparation", taskID, 0, 0)
				if task, err := f.database.Task(context.Background(), taskID); err != nil || task.Status != domain.TaskBlocked {
					t.Fatalf("task after failed preparation = %v %v", task.Status, err)
				}
			}
			if got := len(f.tasksTitled("Held " + outcome)); got != 1 {
				t.Fatalf("tasks = %d, want 1", got)
			}
		})
	}
}

// An operation keeps its kind and target, whether its object exists or was
// deleted: a workspace moved to another project, a Task moved to another
// project or only another workspace, is refused and creates or starts
// nothing (also at once, through two servers). The same target with
// corrected content is still made again after a delete.
func TestOnboardingOperationKeepsItsTarget(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	g := f.peer()
	ctx := context.Background()
	now := time.Now().UTC()
	otherProject := domain.Project{ID: "project-guide-other", Name: "Other", ProjectType: "git", CreatedAt: now, UpdatedAt: now}
	sibling := domain.Workspace{ID: "workspace-guide-sibling", ProjectID: f.project.ID, Name: "sibling", Locality: "local", Transport: "native", RootPath: f.workspace.RootPath, Health: "ready", CreatedAt: now, UpdatedAt: now}
	elsewhere := domain.Workspace{ID: "workspace-guide-elsewhere", ProjectID: otherProject.ID, Name: "elsewhere", Locality: "local", Transport: "native", RootPath: f.workspace.RootPath, Health: "ready", CreatedAt: now, UpdatedAt: now}
	for _, operation := range []func() error{
		func() error { return f.database.CreateProject(ctx, otherProject) },
		func() error { return f.database.CreateWorkspace(ctx, sibling) },
		func() error { return f.database.CreateWorkspace(ctx, elsewhere) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(label string, reply onboardingReply) {
		t.Helper()
		if reply.err != nil || reply.status != http.StatusConflict || reply.body["error"] != "onboarding_operation_conflict" {
			t.Fatalf("%s = %d %v (%v), want 409 conflict", label, reply.status, reply.body, reply.err)
		}
	}
	workspacesIn := func(projectID, name string) int {
		t.Helper()
		items, err := f.database.ListWorkspaces(ctx, projectID)
		if err != nil {
			t.Fatal(err)
		}
		named := 0
		for _, item := range items {
			if item.Name == name {
				named++
			}
		}
		return named
	}
	tasksIn := func(projectID, title string) []domain.Task {
		t.Helper()
		items, err := f.database.ListTasks(ctx, projectID)
		if err != nil {
			t.Fatal(err)
		}
		var named []domain.Task
		for _, item := range items {
			if item.Title == title {
				named = append(named, item)
			}
		}
		return named
	}

	// A workspace operation moved to another project.
	workspace := map[string]any{"project_id": f.project.ID, "name": "Guide ws", "root_path": f.workspace.RootPath, "onboarding_operation_id": "op_target_ws01"}
	made := objectID(f.mustPost("/api/v1/workspaces", workspace, http.StatusCreated), "workspace")
	moved := map[string]any{"project_id": otherProject.ID, "name": "Guide ws", "root_path": f.workspace.RootPath, "onboarding_operation_id": "op_target_ws01"}
	refused("workspace moved, original kept", f.post("/api/v1/workspaces", moved))
	if err := f.database.DeleteWorkspace(ctx, made); err != nil {
		t.Fatal(err)
	}
	refused("workspace moved, original deleted", f.post("/api/v1/workspaces", moved))
	for _, reply := range concurrently(6, "/api/v1/workspaces", moved, f, g) {
		refused("workspace moved at once, original deleted", reply)
	}
	if workspacesIn(otherProject.ID, "Guide ws") != 0 {
		t.Fatal("a moved workspace operation created a workspace in the other project")
	}
	workspace["name"] = "Guide ws corrected"
	if again := f.mustPost("/api/v1/workspaces", workspace, http.StatusCreated); objectID(again, "workspace") == made {
		t.Fatalf("corrected workspace retry = %v", again)
	}

	// A Task operation moved to another workspace of the project, or to
	// another project.
	task := f.taskPayload("Guide target", "op_target_task1")
	created := f.mustPost("/api/v1/tasks", task, http.StatusCreated)
	taskID := objectID(created, "task")
	otherWorkspace := f.taskPayload("Guide target", "op_target_task1")
	otherWorkspace["workspace_id"] = sibling.ID
	otherTarget := f.taskPayload("Guide target", "op_target_task1")
	otherTarget["project_id"], otherTarget["workspace_id"] = otherProject.ID, elsewhere.ID
	refused("task to another workspace, original kept", f.post("/api/v1/tasks", otherWorkspace))
	refused("task to another project, original kept", f.post("/api/v1/tasks", otherTarget))
	if err := f.database.DeleteTask(ctx, taskID); err != nil {
		t.Fatal(err)
	}
	refused("task to another workspace, original deleted", f.post("/api/v1/tasks", otherWorkspace))
	refused("task to another project, original deleted", f.post("/api/v1/tasks", otherTarget))
	for _, reply := range concurrently(8, "/api/v1/tasks", otherTarget, f, g) {
		refused("task moved at once, original deleted", reply)
	}
	for _, reply := range concurrently(8, "/api/v1/tasks", otherWorkspace, f, g) {
		refused("task to another workspace at once, original deleted", reply)
	}
	if got := tasksIn(otherProject.ID, "Guide target"); len(got) != 0 {
		t.Fatalf("a moved task operation created %d tasks in the other project", len(got))
	}
	if got := tasksIn(f.project.ID, "Guide target"); len(got) != 0 {
		t.Fatalf("a moved task operation created %d tasks", len(got))
	}
	// The same target, corrected, is made again and started once.
	task["title"] = "Guide target corrected"
	again := f.mustPost("/api/v1/tasks", task, http.StatusCreated)
	if again["start_state"] != taskStarted {
		t.Fatalf("corrected task retry = %v", again)
	}
	f.wantStarted("corrected task", objectID(again, "task"), 1, 1)
}

// When reading the first message fails, the answer says the start is
// unknown (not "started", not "nothing"), and the way back by the operation
// resumes the queued message once reads work again. It refuses other
// operations and Tasks, and never makes a second message.
func TestOnboardingTaskStartUnknownThenRecovered(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	f.faultTurns(true)
	payload := f.taskPayload("Unknown start", "op_task_unknown1")
	created := f.post("/api/v1/tasks", payload)
	wantStartState(t, "create while Turns fail", created, http.StatusCreated, taskStartFailed)
	taskID := objectID(created.body, "task")
	f.wantStarted("queued without a Turn", taskID, 1, 0)
	f.faultTurns(false)

	hide := func() { f.exec(`ALTER TABLE messages RENAME TO messages_hidden_by_test`) }
	show := func() { f.exec(`ALTER TABLE messages_hidden_by_test RENAME TO messages`) }
	hide()
	unknown := f.post("/api/v1/tasks", payload)
	recheckUnknown := f.post("/api/v1/tasks/"+taskID+"/onboarding-start", map[string]any{"onboarding_operation_id": "op_task_unknown1"})
	show()
	wantStartState(t, "replay while messages cannot be read", unknown, http.StatusOK, taskStartUnknown)
	wantStartState(t, "recheck while messages cannot be read", recheckUnknown, http.StatusOK, taskStartUnknown)
	f.wantStarted("after the unreadable attempts", taskID, 1, 0)

	recheck := "/api/v1/tasks/" + taskID + "/onboarding-start"
	for label, body := range map[string]map[string]any{
		"unknown operation":   {"onboarding_operation_id": "op_task_unknown9"},
		"another kind's":      {"onboarding_operation_id": "op_project_kind1"},
		"malformed operation": {"onboarding_operation_id": "x"},
	} {
		if label == "another kind's" {
			f.mustPost("/api/v1/projects", map[string]any{"name": "Kind", "onboarding_operation_id": "op_project_kind1"}, http.StatusCreated)
		}
		if reply := f.post(recheck, body); reply.status != http.StatusNotFound && reply.status != http.StatusBadRequest {
			t.Fatalf("recheck with %s = %d %v", label, reply.status, reply.body)
		}
	}
	other := objectID(f.mustPost("/api/v1/tasks", f.taskPayload("Other", "op_task_other01"), http.StatusCreated), "task")
	if reply := f.post("/api/v1/tasks/"+other+"/onboarding-start", map[string]any{"onboarding_operation_id": "op_task_unknown1"}); reply.status != http.StatusNotFound {
		t.Fatalf("recheck of another task by this operation = %d %v", reply.status, reply.body)
	}
	f.wantStarted("after refused rechecks", taskID, 1, 0)

	for _, reply := range concurrently(4, recheck, map[string]any{"onboarding_operation_id": "op_task_unknown1"}, f) {
		wantStartState(t, "recheck once readable", reply, http.StatusOK, taskStarted)
	}
	f.wantStarted("after recovery", taskID, 1, 1)
	wantStartState(t, "replay after recovery", f.post("/api/v1/tasks", payload), http.StatusOK, taskStarted)
	f.wantStarted("after a later replay", taskID, 1, 1)
}

// Ordinary creates answer their start state too and are otherwise as they
// were: a manual Task is a draft, an immediate one started.
func TestTaskCreateAnswersStartState(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	ordinary := f.taskPayload("Ordinary", "")
	delete(ordinary, "onboarding_operation_id")
	wantStartState(t, "ordinary create", f.post("/api/v1/tasks", ordinary), http.StatusCreated, taskStarted)
	ordinary["start_mode"] = "manual"
	draft := f.post("/api/v1/tasks", ordinary)
	wantStartState(t, "manual create", draft, http.StatusCreated, taskStartDraft)
	manual := f.taskPayload("Manual guide", "op_task_manual9")
	manual["start_mode"] = "manual"
	wantStartState(t, "manual guide create", f.post("/api/v1/tasks", manual), http.StatusCreated, taskStartDraft)
	wantStartState(t, "manual guide replay", f.post("/api/v1/tasks", manual), http.StatusOK, taskStartDraft)
}
