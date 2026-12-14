package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/execution"
	"github.com/ChinaKai/AHA2/internal/store"
)

// Seventh review (task-1106): the guide Task's first message is part of the
// guide create, a replayed workspace create never takes an SSH password, and
// a changed retry after the operation's object was deleted checks that it is
// really gone. Everything runs over HTTP on a temporary database; faults are
// SQLite triggers or a renamed table, switched on and off by the test.

// peer is a second server process on the fixture's database file: its own
// store connection, app service, auth service and operation locks. The
// owner's session is in the database, so the fixture's client signs in.
func (f *onboardingCreateFixture) peer() *onboardingCreateFixture {
	f.t.Helper()
	database, err := store.Open(context.Background(), f.dbPath)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { database.Close() })
	appService := app.NewService(database, f.secrets, app.StubExecutor{})
	appService.SetWorkspacePreparer(execution.WorkspacePreparer{})
	stopOnboardingTurns(f.t, appService)
	authService := auth.NewService(database, "setup-test", time.Hour)
	server := New(Config{Store: database, Auth: authService, App: appService, Secrets: f.secrets})
	httpServer := httptest.NewServer(server.Handler())
	f.t.Cleanup(httpServer.Close)
	peer := *f
	peer.database, peer.app, peer.server, peer.url = database, appService, server, httpServer.URL
	return &peer
}

// exec runs statements on a separate connection to the database file.
func (f *onboardingCreateFixture) exec(statements ...string) {
	f.t.Helper()
	db, err := sql.Open("sqlite", f.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			f.t.Fatalf("%s: %v", statement, err)
		}
	}
}

// faultTurns makes every Turn insert fail while on: the scheduler's claim
// transaction rolls back after the message was committed.
func (f *onboardingCreateFixture) faultTurns(on bool) {
	f.t.Helper()
	f.exec(`CREATE TABLE IF NOT EXISTS test_faults(name TEXT PRIMARY KEY)`,
		`CREATE TRIGGER IF NOT EXISTS test_fault_turns BEFORE INSERT ON turns
		 WHEN EXISTS(SELECT 1 FROM test_faults WHERE name='turns')
		 BEGIN SELECT RAISE(ABORT, 'injected: turn write failed'); END`)
	if on {
		f.exec(`INSERT OR IGNORE INTO test_faults(name) VALUES('turns')`)
	} else {
		f.exec(`DELETE FROM test_faults WHERE name='turns'`)
	}
}

// started counts the Task's owner messages and Turns.
func (f *onboardingCreateFixture) started(taskID string) (messages, turns int) {
	f.t.Helper()
	turns, err := f.database.TaskTurnCount(context.Background(), taskID)
	if err != nil {
		f.t.Fatal(err)
	}
	items, err := f.database.ListMessages(context.Background(), taskID)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, item := range items {
		if item.Role == "user" {
			messages++
		}
	}
	return messages, turns
}

func (f *onboardingCreateFixture) wantStarted(label, taskID string, messages, turns int) {
	f.t.Helper()
	gotMessages, gotTurns := f.started(taskID)
	if gotMessages != messages || gotTurns != turns {
		f.t.Fatalf("%s: task %s has %d owner messages and %d turns, want %d and %d", label, taskID, gotMessages, gotTurns, messages, turns)
	}
}

// concurrently sends payload n times at once, alternating between servers.
func concurrently(n int, path string, payload map[string]any, servers ...*onboardingCreateFixture) []onboardingReply {
	replies := make([]onboardingReply, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for index := range replies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			replies[index] = servers[index%len(servers)].post(path, payload)
		}()
	}
	close(start)
	wg.Wait()
	return replies
}

// The first attempt saved the Task and queued its first message, then the
// Turn could not be written. Retries while that still fails resend nothing;
// once it works, retries (at once, and later) resume the queued message:
// one Task, one message, one Turn. Later owner input is ordinary.
func TestOnboardingFirstMessageQueuedWithoutTurnResumesOnce(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	f.faultTurns(true)
	payload := f.taskPayload("Half started", "op_task_halfstart")
	created := f.mustPost("/api/v1/tasks", payload, http.StatusCreated)
	taskID := objectID(created, "task")
	if taskID == "" || created["start_error"] == nil || created["started"] == true {
		t.Fatalf("create under the fault = %v", created)
	}
	f.wantStarted("after the partial create", taskID, 1, 0)
	for attempt := range 3 {
		again := f.mustPost("/api/v1/tasks", payload, http.StatusOK)
		if objectID(again, "task") != taskID || again["started"] != false || again["start_error"] == nil {
			t.Fatalf("retry %d before recovery = %v", attempt, again)
		}
		f.wantStarted(fmt.Sprintf("retry %d before recovery", attempt), taskID, 1, 0)
	}
	f.faultTurns(false)
	for _, reply := range concurrently(4, "/api/v1/tasks", payload, f) {
		if reply.status != http.StatusOK || objectID(reply.body, "task") != taskID || reply.body["started"] != true || reply.body["start_error"] != nil {
			t.Fatalf("retry after recovery = %d %v", reply.status, reply.body)
		}
	}
	f.wantStarted("after recovery", taskID, 1, 1)
	for attempt := range 2 {
		again := f.mustPost("/api/v1/tasks", payload, http.StatusOK)
		if again["started"] != true || again["start_error"] != nil {
			t.Fatalf("later retry %d = %v", attempt, again)
		}
	}
	f.wantStarted("later retries", taskID, 1, 1)
	if got := len(f.tasksTitled("Half started")); got != 1 {
		t.Fatalf("tasks = %d, want 1", got)
	}
	f.mustPost("/api/v1/tasks/"+taskID+"/messages", map[string]any{"content": "one more thing"}, http.StatusAccepted)
	if messages, _ := f.started(taskID); messages != 2 {
		t.Fatalf("owner messages after a follow-up = %d, want 2", messages)
	}
	// Once the Task has ended, a replay still says it started, and sends
	// nothing.
	ctx := context.Background()
	task, err := f.database.Task(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpdateTaskStatus(ctx, taskID, task.Status, domain.TaskCompleted, time.Now().UTC().Format(time.RFC3339Nano), ""); err != nil {
		t.Fatal(err)
	}
	if ended := f.mustPost("/api/v1/tasks", payload, http.StatusOK); ended["started"] != true || ended["start_error"] != nil {
		t.Fatalf("replay of an ended task = %v", ended)
	}
	if messages, turns := f.started(taskID); messages != 2 || turns < 1 {
		t.Fatalf("after the ended replay: %d messages, %d turns", messages, turns)
	}
}

// Two server processes on one database: neither one's operation lock covers
// the other. Concurrent first creates, then (after a partial create)
// concurrent replays through both before and after recovery, make one Task
// with one first message and one Turn.
func TestOnboardingFirstMessageAcrossTwoServersOnOneDatabase(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	g := f.peer()

	payload := f.taskPayload("Two servers", "op_task_twoservers")
	replies := concurrently(8, "/api/v1/tasks", payload, f, g)
	tasks := f.tasksTitled("Two servers")
	if len(tasks) != 1 {
		t.Fatalf("tasks = %d, want 1 (%v)", len(tasks), replies)
	}
	taskID := tasks[0].ID
	for _, reply := range replies {
		answeredWith := objectID(reply.body, "task")
		if answeredWith == "" {
			answeredWith, _ = reply.body["object_id"].(string)
		}
		inProgress := reply.status == http.StatusConflict && reply.body["error"] == "onboarding_operation_in_progress"
		if reply.err != nil || (!inProgress && answeredWith != taskID) {
			t.Fatalf("concurrent create = %d %v (%v)", reply.status, reply.body, reply.err)
		}
	}
	f.wantStarted("concurrent creates", taskID, 1, 1)

	f.faultTurns(true)
	partial := f.taskPayload("Two servers partial", "op_task_twopartial")
	created := f.mustPost("/api/v1/tasks", partial, http.StatusCreated)
	partialID := objectID(created, "task")
	f.wantStarted("partial create", partialID, 1, 0)
	for _, reply := range concurrently(8, "/api/v1/tasks", partial, f, g) {
		if reply.status != http.StatusOK || objectID(reply.body, "task") != partialID || reply.body["started"] != false {
			t.Fatalf("replay before recovery = %d %v", reply.status, reply.body)
		}
	}
	f.wantStarted("replays before recovery", partialID, 1, 0)
	f.faultTurns(false)
	for _, reply := range concurrently(8, "/api/v1/tasks", partial, f, g) {
		if reply.status != http.StatusOK || objectID(reply.body, "task") != partialID || reply.body["started"] != true {
			t.Fatalf("replay after recovery = %d %v", reply.status, reply.body)
		}
	}
	f.wantStarted("replays after recovery", partialID, 1, 1)
	if got := len(f.tasksTitled("Two servers partial")); got != 1 {
		t.Fatalf("tasks = %d, want 1", got)
	}
}

// A replayed workspace create never writes the SSH credential, and since no
// copy of the saved password is kept to compare with, a password sent again
// (the same or another) is reported as not saved. Mock credentials only; the
// create path makes no SSH connection.
func TestOnboardingWorkspaceReplayNeverTakesThePassword(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	const firstPassword, otherPassword = "mock-pass-first", "mock-pass-other"
	payload := map[string]any{
		"project_id": f.project.ID, "name": "Build host", "locality": "remote", "transport": "ssh",
		"root_path": "/home/owner/repo", "ssh_host": "build.invalid", "ssh_user": "owner", "ssh_port": 22,
		"ssh_auth": "password", "ssh_password": firstPassword, "onboarding_operation_id": "op_ws_ssh_0001",
	}
	noPassword := func(label string, body map[string]any) {
		t.Helper()
		encoded, _ := json.Marshal(body)
		if strings.Contains(string(encoded), firstPassword) || strings.Contains(string(encoded), otherPassword) {
			t.Fatalf("%s: the answer carries a password", label)
		}
	}
	first := f.mustPost("/api/v1/workspaces", payload, http.StatusCreated)
	noPassword("create", first)
	if _, said := first["ssh_password_saved"]; said || first["notice"] != nil {
		t.Fatalf("a first create said the password was not saved: %v", first)
	}
	workspace, err := f.database.Workspace(context.Background(), objectID(first, "workspace"))
	if err != nil || workspace.SSHCredentialRef == "" || !workspace.SSHPasswordConfigured {
		t.Fatalf("workspace = %+v %v", workspace, err)
	}
	savedIs := func(label, want string) {
		t.Helper()
		if got, ok := f.secrets.Get(workspace.SSHCredentialRef); !ok || got != want {
			t.Fatalf("%s: the saved credential changed", label)
		}
	}
	savedIs("create", firstPassword)
	for _, password := range []string{firstPassword, otherPassword} {
		retry := map[string]any{}
		for key, value := range payload {
			retry[key] = value
		}
		retry["ssh_password"] = password
		label := "replay with the same password"
		if password != firstPassword {
			label = "replay with another password"
		}
		again := f.mustPost("/api/v1/workspaces", retry, http.StatusOK)
		noPassword(label, again)
		if objectID(again, "workspace") != workspace.ID || again["replayed"] != true ||
			again["ssh_password_saved"] != false || again["notice"] != onboardingPasswordNotSaved {
			t.Fatalf("%s = %v", label, again)
		}
		savedIs(label, firstPassword)
	}
	// Without the password (auto login, so the form is valid) the content
	// differs: refused.
	without := map[string]any{}
	for key, value := range payload {
		without[key] = value
	}
	delete(without, "ssh_password")
	without["ssh_auth"] = "auto"
	refused := f.mustPost("/api/v1/workspaces", without, http.StatusConflict)
	noPassword("replay without a password", refused)
	savedIs("replay without a password", firstPassword)
	// A workspace created without a password, retried with one: refused, and
	// nothing is stored for it.
	keyed := map[string]any{
		"project_id": f.project.ID, "name": "Key host", "locality": "remote", "transport": "ssh",
		"root_path": "/home/owner/repo", "ssh_host": "key.invalid", "ssh_user": "owner", "ssh_port": 22,
		"ssh_auth": "auto", "onboarding_operation_id": "op_ws_ssh_0002",
	}
	keyedWorkspace := objectID(f.mustPost("/api/v1/workspaces", keyed, http.StatusCreated), "workspace")
	keyed["ssh_password"] = otherPassword
	noPassword("password added on retry", f.mustPost("/api/v1/workspaces", keyed, http.StatusConflict))
	if item, err := f.database.Workspace(context.Background(), keyedWorkspace); err != nil || item.SSHPasswordConfigured || item.SSHCredentialRef != "" {
		t.Fatalf("keyed workspace = %+v %v", item, err)
	}
	items, err := f.database.ListWorkspaces(context.Background(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	named := 0
	for _, item := range items {
		if item.Name == "Build host" || item.Name == "Key host" {
			named++
		}
	}
	if named != 2 {
		t.Fatalf("workspaces = %d, want 2", named)
	}
}

// The operation's project, workspace or Task was deleted and the guide then
// retries with changed content: it creates again with the new content, and
// from then on the new object is the operation's.
func TestOnboardingChangedRetryAfterDeleteCreatesAgain(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	ctx := context.Background()

	project := map[string]any{"name": "Before rename", "onboarding_operation_id": "op_renamed_0001"}
	oldProject := objectID(f.mustPost("/api/v1/projects", project, http.StatusCreated), "project")
	if err := f.database.DeleteProject(ctx, oldProject); err != nil {
		t.Fatal(err)
	}
	renamed := map[string]any{"name": "After rename", "onboarding_operation_id": "op_renamed_0001"}
	created := f.mustPost("/api/v1/projects", renamed, http.StatusCreated)
	newProject := objectID(created, "project")
	if newProject == "" || newProject == oldProject || len(f.projectsNamed("After rename")) != 1 || len(f.projectsNamed("Before rename")) != 0 {
		t.Fatalf("renamed retry = %v", created)
	}
	if replay := f.mustPost("/api/v1/projects", renamed, http.StatusOK); objectID(replay, "project") != newProject {
		t.Fatalf("replay = %v", replay)
	}
	if refused := f.mustPost("/api/v1/projects", project, http.StatusConflict); refused["object_id"] != newProject {
		t.Fatalf("old name after the new create = %v", refused)
	}

	// An operation stays with its kind: a deleted project's operation does
	// not make a workspace.
	other := objectID(f.mustPost("/api/v1/projects", map[string]any{"name": "Kind kept", "onboarding_operation_id": "op_kind_kept01"}, http.StatusCreated), "project")
	if err := f.database.DeleteProject(ctx, other); err != nil {
		t.Fatal(err)
	}
	if refused := f.mustPost("/api/v1/workspaces", map[string]any{"project_id": f.project.ID, "name": "Kind ws", "root_path": f.workspace.RootPath, "onboarding_operation_id": "op_kind_kept01"}, http.StatusConflict); refused["kind"] != "project" {
		t.Fatalf("another kind under a deleted project's operation = %v", refused)
	}

	workspace := map[string]any{"project_id": f.project.ID, "name": "Old ws", "root_path": f.workspace.RootPath, "onboarding_operation_id": "op_renamed_ws01"}
	oldWorkspace := objectID(f.mustPost("/api/v1/workspaces", workspace, http.StatusCreated), "workspace")
	if err := f.database.DeleteWorkspace(ctx, oldWorkspace); err != nil {
		t.Fatal(err)
	}
	workspace["name"] = "New ws"
	newWorkspace := objectID(f.mustPost("/api/v1/workspaces", workspace, http.StatusCreated), "workspace")
	if newWorkspace == "" || newWorkspace == oldWorkspace {
		t.Fatalf("workspace retry made %q (old %q)", newWorkspace, oldWorkspace)
	}

	task := f.taskPayload("Old task", "op_renamed_task1")
	oldTask := objectID(f.mustPost("/api/v1/tasks", task, http.StatusCreated), "task")
	if err := f.database.DeleteTask(ctx, oldTask); err != nil {
		t.Fatal(err)
	}
	task["title"] = "New task"
	again := f.mustPost("/api/v1/tasks", task, http.StatusCreated)
	newTask := objectID(again, "task")
	if newTask == "" || newTask == oldTask || again["started"] != true || len(f.tasksTitled("New task")) != 1 {
		t.Fatalf("task retry = %v", again)
	}
	f.wantStarted("the new task", newTask, 1, 1)
}

// Changed retries of one deleted operation, at once and through two servers,
// create one project and never answer with the deleted one.
func TestOnboardingChangedRetriesAfterDeleteMakeOne(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	g := f.peer()
	oldProject := objectID(f.mustPost("/api/v1/projects", map[string]any{"name": "Gone", "onboarding_operation_id": "op_renamed_many"}, http.StatusCreated), "project")
	if err := f.database.DeleteProject(context.Background(), oldProject); err != nil {
		t.Fatal(err)
	}
	renamed := map[string]any{"name": "Renamed once", "onboarding_operation_id": "op_renamed_many"}
	replies := concurrently(8, "/api/v1/projects", renamed, f, g)
	projects := f.projectsNamed("Renamed once")
	if len(projects) != 1 {
		t.Fatalf("projects = %d, want 1 (%v)", len(projects), replies)
	}
	for _, reply := range replies {
		answeredWith := objectID(reply.body, "project")
		if answeredWith == "" {
			answeredWith, _ = reply.body["object_id"].(string)
		}
		inProgress := reply.status == http.StatusConflict && reply.body["error"] == "onboarding_operation_in_progress"
		if reply.err != nil || answeredWith == oldProject || (!inProgress && answeredWith != projects[0].ID) {
			t.Fatalf("concurrent renamed retry = %d %v (%v)", reply.status, reply.body, reply.err)
		}
	}
	if replay := f.mustPost("/api/v1/projects", renamed, http.StatusOK); objectID(replay, "project") != projects[0].ID {
		t.Fatalf("later replay = %v", replay)
	}
}

// A failed read of the operation's object is not "deleted": a changed retry
// while projects cannot be read answers that the result is unknown, and
// creates nothing; once reads work, a project that exists refuses it and a
// deleted one is made again.
func TestOnboardingChangedRetryReadErrorIsNotGone(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	hide := func() { f.exec(`ALTER TABLE projects RENAME TO projects_hidden_by_test`) }
	show := func() { f.exec(`ALTER TABLE projects_hidden_by_test RENAME TO projects`) }

	kept := objectID(f.mustPost("/api/v1/projects", map[string]any{"name": "Kept", "onboarding_operation_id": "op_unread_00001"}, http.StatusCreated), "project")
	changed := map[string]any{"name": "Kept renamed", "onboarding_operation_id": "op_unread_00001"}
	hide()
	unknown := f.mustPost("/api/v1/projects", changed, http.StatusInternalServerError)
	show()
	if unknown["error"] != "onboarding_create_unknown" {
		t.Fatalf("changed retry while unreadable = %v", unknown)
	}
	if refused := f.mustPost("/api/v1/projects", changed, http.StatusConflict); refused["object_id"] != kept {
		t.Fatalf("changed retry once readable = %v", refused)
	}
	if len(f.projectsNamed("Kept renamed")) != 0 || len(f.projectsNamed("Kept")) != 1 {
		t.Fatal("a changed retry of an existing project was saved")
	}

	gone := objectID(f.mustPost("/api/v1/projects", map[string]any{"name": "Gone", "onboarding_operation_id": "op_unread_00002"}, http.StatusCreated), "project")
	if err := f.database.DeleteProject(context.Background(), gone); err != nil {
		t.Fatal(err)
	}
	renamed := map[string]any{"name": "Gone renamed", "onboarding_operation_id": "op_unread_00002"}
	hide()
	unknown = f.mustPost("/api/v1/projects", renamed, http.StatusInternalServerError)
	show()
	if unknown["error"] != "onboarding_create_unknown" || len(f.projectsNamed("Gone renamed")) != 0 {
		t.Fatalf("changed retry of a deleted project while unreadable = %v", unknown)
	}
	created := f.mustPost("/api/v1/projects", renamed, http.StatusCreated)
	if id := objectID(created, "project"); id == "" || id == gone || len(f.projectsNamed("Gone renamed")) != 1 {
		t.Fatalf("changed retry once readable = %v", created)
	}
}
