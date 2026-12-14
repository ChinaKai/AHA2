package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/execution"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

type onboardingCreateFixture struct {
	t         *testing.T
	database  *store.Store
	dbPath    string
	secrets   *secrets.FileStore
	app       *app.Service
	server    *Server
	url       string
	client    *http.Client
	csrf      string
	project   domain.Project
	workspace domain.Workspace
	model     domain.Model
}

func newOnboardingCreateFixture(t *testing.T) *onboardingCreateFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitHelper(t, root, "init", "-b", "main")
	gitHelper(t, root, "commit", "--allow-empty", "-m", "base")
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "aha2.db")
	database, err := currentSchemaStoreTemplate.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	fixture := &onboardingCreateFixture{t: t, database: database, dbPath: dbPath, secrets: secretStore}
	fixture.project = domain.Project{ID: "project-guide-existing", Name: "Existing", ProjectType: "git", CreatedAt: now, UpdatedAt: now}
	fixture.workspace = domain.Workspace{ID: "workspace-guide-existing", ProjectID: fixture.project.ID, Name: "local", Locality: "local", Transport: "native", RootPath: root, Health: "ready", CreatedAt: now, UpdatedAt: now}
	envGroup := domain.EnvGroup{ID: "env-guide", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	fixture.model = domain.Model{ID: "model-guide", DisplayName: "Stub", ProviderID: "stub", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, fixture.project) },
		func() error { return database.CreateWorkspace(ctx, fixture.workspace) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, fixture.model) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	appService.SetWorkspacePreparer(execution.WorkspacePreparer{})
	stopServiceTurns(t, appService)
	authService := auth.NewService(database, "setup-test", time.Hour)
	fixture.app = appService
	fixture.server = New(Config{Store: database, Auth: authService, App: appService, Secrets: secretStore})
	httpServer := httptest.NewServer(fixture.server.Handler())
	t.Cleanup(httpServer.Close)
	fixture.url = httpServer.URL
	fixture.client = newCookieClient(t)
	fixture.csrf = registerOwner(t, fixture.client, fixture.url)
	return fixture
}

// stopServiceTurns stops the service's background Turns when the test ends.
// A Turn runs on after the request that started it: one still preparing can
// write the Task's context into the Workspace (with real Git, its
// .git/info/exclude), and every Turn records its end in the database. Without
// this it writes into temporary directories while they are removed, and into
// the database after it is closed ("finish turn ...: sql: database is closed").
// Cleanups run last in, first out: registered after the database and
// directories and before the HTTP server, Shutdown runs once the server has
// finished its requests and waits (bounded) for every Turn to return, before
// the database is closed.
func stopServiceTurns(t *testing.T, service *app.Service) {
	t.Helper()
	t.Cleanup(func() { shutdownServiceTurns(t, service) })
}

// shutdownServiceTurns is stopServiceTurns for tests that close the database
// and server with defer: defer it between the two.
func shutdownServiceTurns(t *testing.T, service *app.Service) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := service.Shutdown(ctx); err != nil {
		t.Errorf("stop the app service's Turns: %v", err)
	}
}

type onboardingReply struct {
	status int
	body   map[string]any
	err    error
}

// post is safe from goroutines: it reports errors instead of failing.
func (f *onboardingCreateFixture) post(path string, payload map[string]any) onboardingReply {
	data, _ := json.Marshal(payload)
	request, err := http.NewRequest(http.MethodPost, f.url+path, bytes.NewReader(data))
	if err != nil {
		return onboardingReply{err: err}
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", f.csrf)
	response, err := f.client.Do(request)
	if err != nil {
		return onboardingReply{err: err}
	}
	defer response.Body.Close()
	reply := onboardingReply{status: response.StatusCode}
	reply.err = json.NewDecoder(response.Body).Decode(&reply.body)
	return reply
}

func (f *onboardingCreateFixture) mustPost(path string, payload map[string]any, status int) map[string]any {
	f.t.Helper()
	reply := f.post(path, payload)
	if reply.err != nil || reply.status != status {
		f.t.Fatalf("POST %s = %d %v (%v), want %d", path, reply.status, reply.body, reply.err, status)
	}
	return reply.body
}

func (f *onboardingCreateFixture) projectsNamed(name string) []domain.Project {
	f.t.Helper()
	items, err := f.database.ListProjects(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	var named []domain.Project
	for _, item := range items {
		if item.Name == name {
			named = append(named, item)
		}
	}
	return named
}

func (f *onboardingCreateFixture) tasksTitled(title string) []domain.Task {
	f.t.Helper()
	items, err := f.database.ListTasks(context.Background(), f.project.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	var named []domain.Task
	for _, item := range items {
		if item.Title == title {
			named = append(named, item)
		}
	}
	return named
}

// turns counts the Task's Turns, and fails when the first request was
// submitted more than once (a second start of a busy Task queues another
// message instead of a Turn).
func (f *onboardingCreateFixture) turns(taskID string) int {
	f.t.Helper()
	count, err := f.database.TaskTurnCount(context.Background(), taskID)
	if err != nil {
		f.t.Fatal(err)
	}
	messages, err := f.database.ListMessages(context.Background(), taskID)
	if err != nil {
		f.t.Fatal(err)
	}
	requests := 0
	for _, message := range messages {
		if message.Role == "user" {
			requests++
		}
	}
	if requests > count || requests > 1 {
		f.t.Fatalf("task %s: %d owner messages for %d turns", taskID, requests, count)
	}
	return count
}

func objectID(body map[string]any, kind string) string {
	item, _ := body[kind].(map[string]any)
	id, _ := item["id"].(string)
	return id
}

// gate blocks the first request that reaches stage until release is closed.
type onboardingGate struct {
	once    sync.Once
	reached chan struct{}
	release chan struct{}
}

func (f *onboardingCreateFixture) holdFirst(stage string) *onboardingGate {
	gate := &onboardingGate{reached: make(chan struct{}), release: make(chan struct{})}
	f.server.onboardingCreates.hook = func(at string, _ store.OnboardingCreate) {
		if at != stage {
			return
		}
		first := false
		gate.once.Do(func() { first = true })
		if first {
			close(gate.reached)
			<-gate.release
		}
	}
	return gate
}

func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestOnboardingProjectCreateReplaysAndKeepsOrdinaryCreates(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	payload := map[string]any{"name": "Guide project", "project_type": "folder", "onboarding_operation_id": "op_project_0001"}
	first := f.mustPost("/api/v1/projects", payload, http.StatusCreated)
	// The response was lost: the same operation sent again gets the same project.
	again := f.mustPost("/api/v1/projects", payload, http.StatusOK)
	if objectID(again, "project") != objectID(first, "project") || again["replayed"] != true {
		t.Fatalf("replay = %v, want project %s", again, objectID(first, "project"))
	}
	// Other content under the same operation is refused, naming what it made.
	changed := map[string]any{"name": "Renamed project", "project_type": "folder", "onboarding_operation_id": "op_project_0001"}
	refused := f.mustPost("/api/v1/projects", changed, http.StatusConflict)
	if refused["error"] != "onboarding_operation_conflict" || refused["object_id"] != objectID(first, "project") {
		t.Fatalf("changed retry = %v", refused)
	}
	if got := len(f.projectsNamed("Guide project")); got != 1 {
		t.Fatalf("guide projects = %d, want 1", got)
	}
	if got := len(f.projectsNamed("Renamed project")); got != 0 {
		t.Fatalf("renamed retry saved %d projects", got)
	}
	// Ordinary creates with the same name, and a new guide operation, still
	// make their own projects.
	f.mustPost("/api/v1/projects", map[string]any{"name": "Guide project", "project_type": "folder"}, http.StatusCreated)
	f.mustPost("/api/v1/projects", map[string]any{"name": "Guide project", "project_type": "folder"}, http.StatusCreated)
	f.mustPost("/api/v1/projects", map[string]any{"name": "Guide project", "project_type": "folder", "onboarding_operation_id": "op_project_0002"}, http.StatusCreated)
	if got := len(f.projectsNamed("Guide project")); got != 4 {
		t.Fatalf("projects named alike = %d, want 4", got)
	}
	f.mustPost("/api/v1/projects", map[string]any{"name": "Bad id", "onboarding_operation_id": "short"}, http.StatusBadRequest)
	if got := len(f.projectsNamed("Bad id")); got != 0 {
		t.Fatalf("invalid operation id saved %d projects", got)
	}
}

func TestOnboardingCreateIsPerOwner(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	// Another owner's operation with the same id and a made object.
	if _, _, err := f.database.ReserveOnboardingCreate(context.Background(), store.OnboardingCreate{
		OwnerID: "owner-other", OperationID: "op_shared_0001", Kind: "project", Fingerprint: "x",
	}); err != nil {
		t.Fatal(err)
	}
	created := f.mustPost("/api/v1/projects", map[string]any{"name": "Mine", "onboarding_operation_id": "op_shared_0001"}, http.StatusCreated)
	if objectID(created, "project") == "" || len(f.projectsNamed("Mine")) != 1 {
		t.Fatalf("own create = %v", created)
	}
}

func TestOnboardingProjectConcurrentRetriesMakeOne(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	payload := map[string]any{"name": "Concurrent", "onboarding_operation_id": "op_concurrent_01"}
	replies := make([]onboardingReply, 8)
	var wg sync.WaitGroup
	for index := range replies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			replies[index] = f.post("/api/v1/projects", payload)
		}()
	}
	wg.Wait()
	created, replayed := 0, 0
	ids := map[string]bool{}
	for _, reply := range replies {
		switch {
		case reply.err != nil:
			t.Fatal(reply.err)
		case reply.status == http.StatusCreated:
			created++
		case reply.status == http.StatusOK && reply.body["replayed"] == true:
			replayed++
		default:
			t.Fatalf("reply = %d %v", reply.status, reply.body)
		}
		ids[objectID(reply.body, "project")] = true
	}
	if created != 1 || replayed != 7 || len(ids) != 1 || len(f.projectsNamed("Concurrent")) != 1 {
		t.Fatalf("created=%d replayed=%d ids=%v projects=%d", created, replayed, ids, len(f.projectsNamed("Concurrent")))
	}
}

// The old tab's create is held, the old tab closes, the tab that takes over
// reads nothing yet and sends the same operation again; then the old request
// is let go. Both orders end with one project, and a retry that changed the
// name is never reported as saved.
func TestOnboardingProjectHeldOldRequestBothOrders(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		stage   string // where the old request is held
		retry   string // the retry's project name
		oldWins bool   // the old request makes the project
	}{
		{"old held before arriving, retry lands first", "arrived", "Held", false},
		{"old held after reserving, retry waits", "reserved", "Held", true},
		{"renamed retry lands first", "arrived", "Held renamed", false},
		{"renamed retry waits for the old one", "reserved", "Held renamed", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newOnboardingCreateFixture(t)
			gate := f.holdFirst(test.stage)
			oldReply := make(chan onboardingReply, 1)
			go func() {
				oldReply <- f.post("/api/v1/projects", map[string]any{"name": "Held", "onboarding_operation_id": "op_held_000001"})
			}()
			waitFor(t, gate.reached, "old request held")
			if got := len(f.projectsNamed("Held")); got != 0 {
				t.Fatalf("held request already made %d projects", got)
			}
			retryReply := make(chan onboardingReply, 1)
			go func() {
				retryReply <- f.post("/api/v1/projects", map[string]any{"name": test.retry, "onboarding_operation_id": "op_held_000001"})
			}()
			var retry onboardingReply
			if !test.oldWins {
				retry = <-retryReply
				if retry.status != http.StatusCreated {
					t.Fatalf("retry = %d %v", retry.status, retry.body)
				}
			}
			close(gate.release)
			old := <-oldReply
			if test.oldWins {
				retry = <-retryReply
			}
			winner, loser := old, retry
			if !test.oldWins {
				winner, loser = retry, old
			}
			if winner.status != http.StatusCreated {
				t.Fatalf("winner = %d %v", winner.status, winner.body)
			}
			sameContent := test.retry == "Held"
			switch {
			case sameContent && (loser.status != http.StatusOK || loser.body["replayed"] != true || objectID(loser.body, "project") != objectID(winner.body, "project")):
				t.Fatalf("same-content loser = %d %v", loser.status, loser.body)
			case !sameContent && (loser.status != http.StatusConflict || loser.body["object_id"] != objectID(winner.body, "project")):
				t.Fatalf("changed-content loser = %d %v", loser.status, loser.body)
			}
			total := len(f.projectsNamed("Held")) + len(f.projectsNamed("Held renamed"))
			if total != 1 {
				t.Fatalf("projects = %d, want 1", total)
			}
		})
	}
}

func TestOnboardingCreateWaitIsBounded(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	f.server.onboardingCreates.wait = 200 * time.Millisecond
	gate := f.holdFirst("reserved")
	oldReply := make(chan onboardingReply, 1)
	go func() {
		oldReply <- f.post("/api/v1/projects", map[string]any{"name": "Slow", "onboarding_operation_id": "op_slow_000001"})
	}()
	waitFor(t, gate.reached, "old request held")
	busy := f.mustPost("/api/v1/projects", map[string]any{"name": "Slow", "onboarding_operation_id": "op_slow_000001"}, http.StatusConflict)
	if busy["error"] != "onboarding_operation_in_progress" {
		t.Fatalf("busy = %v", busy)
	}
	close(gate.release)
	if old := <-oldReply; old.status != http.StatusCreated {
		t.Fatalf("old = %d %v", old.status, old.body)
	}
	f.mustPost("/api/v1/projects", map[string]any{"name": "Slow", "onboarding_operation_id": "op_slow_000001"}, http.StatusOK)
	if got := len(f.projectsNamed("Slow")); got != 1 {
		t.Fatalf("projects = %d, want 1", got)
	}
}

func TestOnboardingWorkspaceCreateReplays(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	payload := map[string]any{"project_id": f.project.ID, "name": "Guide ws", "root_path": f.workspace.RootPath, "onboarding_operation_id": "op_workspace_01"}
	first := f.mustPost("/api/v1/workspaces", payload, http.StatusCreated)
	again := f.mustPost("/api/v1/workspaces", payload, http.StatusOK)
	if objectID(again, "workspace") != objectID(first, "workspace") {
		t.Fatalf("replay = %v", again)
	}
	moved := map[string]any{"project_id": f.project.ID, "name": "Guide ws", "root_path": f.workspace.RootPath + "/other", "onboarding_operation_id": "op_workspace_01"}
	f.mustPost("/api/v1/workspaces", moved, http.StatusConflict)
	f.mustPost("/api/v1/workspaces", map[string]any{"project_id": f.project.ID, "name": "Guide ws", "root_path": f.workspace.RootPath}, http.StatusCreated)
	items, err := f.database.ListWorkspaces(context.Background(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	named := 0
	for _, item := range items {
		if item.Name == "Guide ws" {
			named++
		}
	}
	if named != 2 {
		t.Fatalf("workspaces named alike = %d, want 2 (one guide, one ordinary)", named)
	}
}

func (f *onboardingCreateFixture) taskPayload(title, operationID string) map[string]any {
	return map[string]any{
		"project_id": f.project.ID, "workspace_id": f.workspace.ID, "title": title, "request": "first request",
		"model_id": f.model.ID, "isolation": "worktree", "onboarding_operation_id": operationID,
	}
}

func TestOnboardingFirstTaskStartsOnce(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	gate := f.holdFirst("reserved")
	payload := f.taskPayload("Guide task", "op_task_000001")
	oldReply := make(chan onboardingReply, 1)
	go func() { oldReply <- f.post("/api/v1/tasks", payload) }()
	waitFor(t, gate.reached, "old task create held")
	replies := make([]onboardingReply, 4)
	var wg sync.WaitGroup
	for index := range replies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			replies[index] = f.post("/api/v1/tasks", payload)
		}()
	}
	close(gate.release)
	wg.Wait()
	old := <-oldReply
	if old.status != http.StatusCreated || old.body["started"] != true {
		t.Fatalf("old = %d %v", old.status, old.body)
	}
	taskID := objectID(old.body, "task")
	for _, reply := range replies {
		if reply.status != http.StatusOK || reply.body["replayed"] != true || objectID(reply.body, "task") != taskID || reply.body["started"] != true {
			t.Fatalf("retry = %d %v", reply.status, reply.body)
		}
	}
	if got := len(f.tasksTitled("Guide task")); got != 1 {
		t.Fatalf("tasks = %d, want 1", got)
	}
	if got := f.turns(taskID); got != 1 {
		t.Fatalf("turns = %d, want 1", got)
	}
	// An ordinary create with the same title is its own Task.
	ordinary := f.taskPayload("Guide task", "")
	delete(ordinary, "onboarding_operation_id")
	f.mustPost("/api/v1/tasks", ordinary, http.StatusCreated)
	if got := len(f.tasksTitled("Guide task")); got != 2 {
		t.Fatalf("tasks titled alike = %d, want 2", got)
	}
}

// A replay of a Task whose first attempt never started it starts it, once.
func TestOnboardingTaskReplayStartsUnstartedTaskOnce(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	manual := f.taskPayload("Unstarted", "op_task_manual1")
	manual["start_mode"] = "manual"
	created := f.mustPost("/api/v1/tasks", manual, http.StatusCreated)
	taskID := objectID(created, "task")
	if f.turns(taskID) != 0 {
		t.Fatal("manual task started")
	}
	// A manual replay does not start it either.
	if again := f.mustPost("/api/v1/tasks", manual, http.StatusOK); again["started"] != false {
		t.Fatalf("manual replay = %v", again)
	}
	if f.turns(taskID) != 0 {
		t.Fatal("manual replay started the task")
	}
	// An immediate create whose start never happened (the process stopped
	// between saving the Task and starting it): the operation names a Task
	// without Turns. Capture what an immediate create records, then make the
	// Task under that claim without starting it.
	immediate := f.taskPayload("Unstarted", "op_task_lost001")
	claims := make(chan store.OnboardingCreate, 1)
	f.server.onboardingCreates.hook = func(at string, claim store.OnboardingCreate) {
		if at == "arrived" {
			claims <- claim
		}
	}
	probe := f.taskPayload("Unstarted", "op_task_probe01")
	f.mustPost("/api/v1/tasks", probe, http.StatusCreated)
	claim := <-claims
	f.server.onboardingCreates.hook = nil
	claim.OperationID = "op_task_lost001"
	ctx := context.Background()
	if _, reserved, err := f.database.ReserveOnboardingCreate(ctx, claim); err != nil || !reserved {
		t.Fatalf("reserve = %v %v", reserved, err)
	}
	unstarted, err := f.app.CreateTask(store.WithOnboardingClaim(ctx, claim), app.CreateTaskInput{
		ProjectID: f.project.ID, WorkspaceID: f.workspace.ID, Title: "Unstarted", Request: "first request",
		ModelID: f.model.ID, Isolation: "worktree",
	})
	if err != nil || f.turns(unstarted.ID) != 0 {
		t.Fatalf("unstarted task = %v turns=%d", err, f.turns(unstarted.ID))
	}
	replies := make([]onboardingReply, 4)
	var wg sync.WaitGroup
	for index := range replies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			replies[index] = f.post("/api/v1/tasks", immediate)
		}()
	}
	wg.Wait()
	for _, reply := range replies {
		if reply.status != http.StatusOK || objectID(reply.body, "task") != unstarted.ID || reply.body["started"] != true {
			t.Fatalf("replay = %d %v", reply.status, reply.body)
		}
	}
	if got := f.turns(unstarted.ID); got != 1 {
		t.Fatalf("turns after replays = %d, want 1", got)
	}
}

func TestOnboardingTaskFailedCreateCanBeCorrected(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	broken := f.taskPayload("Fix me", "op_task_fix0001")
	broken["model_id"] = "model-missing"
	refused := f.mustPost("/api/v1/tasks", broken, http.StatusBadRequest)
	if refused["error"] != "create_task_failed" || len(f.tasksTitled("Fix me")) != 0 {
		t.Fatalf("broken create = %v", refused)
	}
	// The corrected form keeps the operation and is saved.
	fixed := f.mustPost("/api/v1/tasks", f.taskPayload("Fix me", "op_task_fix0001"), http.StatusCreated)
	if objectID(fixed, "task") == "" || len(f.tasksTitled("Fix me")) != 1 {
		t.Fatalf("corrected create = %v", fixed)
	}
	// After it succeeded, the next guide create is a new operation.
	f.mustPost("/api/v1/tasks", f.taskPayload("Fix me", "op_task_fix0002"), http.StatusCreated)
	if got := len(f.tasksTitled("Fix me")); got != 2 {
		t.Fatalf("tasks = %d, want 2", got)
	}
}

// The Task is saved and its workspace preparation then fails: the answer
// says it was created but not finished (never "nothing was created"), and
// a retry of the operation gets that Task back instead of a second one. An
// ordinary create keeps its old answer.
func TestOnboardingTaskSavedThenFailedIsNotReportedAsNothing(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	payload := f.taskPayload("Half done", "op_task_half001")
	payload["base_commit"] = "0000000000000000000000000000000000000000"
	incomplete := f.mustPost("/api/v1/tasks", payload, http.StatusInternalServerError)
	tasks := f.tasksTitled("Half done")
	if incomplete["error"] != "onboarding_create_incomplete" || len(tasks) != 1 || incomplete["object_id"] != tasks[0].ID {
		t.Fatalf("incomplete = %v tasks=%d", incomplete, len(tasks))
	}
	again := f.mustPost("/api/v1/tasks", payload, http.StatusOK)
	if objectID(again, "task") != tasks[0].ID || again["replayed"] != true {
		t.Fatalf("retry = %v", again)
	}
	if got := len(f.tasksTitled("Half done")); got != 1 {
		t.Fatalf("tasks after retry = %d, want 1", got)
	}
	ordinary := f.taskPayload("Half done ordinary", "")
	delete(ordinary, "onboarding_operation_id")
	ordinary["base_commit"] = "0000000000000000000000000000000000000000"
	if refused := f.mustPost("/api/v1/tasks", ordinary, http.StatusBadRequest); refused["error"] != "create_task_failed" {
		t.Fatalf("ordinary = %v", refused)
	}
}

// The owner deleted what an operation made; a later retry of it creates
// again instead of answering with an object that is gone (or staying
// "unknown" forever).
func TestOnboardingRetryAfterTheObjectWasDeletedCreatesAgain(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	payload := map[string]any{"name": "Short lived", "onboarding_operation_id": "op_deleted_0001"}
	first := f.mustPost("/api/v1/projects", payload, http.StatusCreated)
	if err := f.database.DeleteProject(context.Background(), objectID(first, "project")); err != nil {
		t.Fatal(err)
	}
	again := f.mustPost("/api/v1/projects", payload, http.StatusCreated)
	if objectID(again, "project") == "" || objectID(again, "project") == objectID(first, "project") {
		t.Fatalf("retry = %v", again)
	}
	// And from then on it answers with the new one.
	replay := f.mustPost("/api/v1/projects", payload, http.StatusOK)
	if objectID(replay, "project") != objectID(again, "project") || len(f.projectsNamed("Short lived")) != 1 {
		t.Fatalf("replay = %v projects=%d", replay, len(f.projectsNamed("Short lived")))
	}
}
