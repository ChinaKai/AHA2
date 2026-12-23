package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

type taskDeleteFixture struct {
	db      *store.Store
	service *app.Service
	seed    domain.Task
	ownerID string
	url     string
	client  *http.Client
	csrf    string
	// hold is called after each committed deletion, between two Tasks.
	mu   sync.Mutex
	hold func(taskID string)
}

// newTaskDeleteFixture serves one completed local Task plus count-1 copies, each
// with an event.
func newTaskDeleteFixture(t *testing.T, count int) *taskDeleteFixture {
	t.Helper()
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "batch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := &taskDeleteFixture{db: db, service: app.NewService(db, nil, app.StubExecutor{})}
	f.seed = createHardwareAPITask(t, db)
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if err := db.UpdateTaskStatus(ctx, f.seed.ID, f.seed.Status, domain.TaskCompleted, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := db.ClaimLocalWorkspaces(ctx, "test-device"); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < count; i++ {
		task := f.seed
		task.ID = fmt.Sprintf("batch-task-%04d", i)
		task.CreatedAt = f.seed.CreatedAt.Truncate(time.Second).Add(time.Second + time.Duration(i-1)*time.Millisecond)
		task.UpdatedAt, task.CompletedAt, task.Status = task.CreatedAt, task.CreatedAt, domain.TaskCompleted
		if err := db.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		f.event(t, ctx, task.ID)
	}
	server := httptest.NewServer(New(Config{Store: db, Auth: auth.NewService(db, "setup-test", time.Hour), App: f.service}).Handler())
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		f.setHold(nil)
		shutdown, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := f.service.Shutdown(shutdown); err != nil {
			t.Error(err)
		}
	})
	db.SetTaskResourceReleaser(func(_ context.Context, id string, _ []domain.BrowserTaskGrant) {
		f.mu.Lock()
		hold := f.hold
		f.mu.Unlock()
		if hold != nil {
			hold(id)
		}
	})
	jar, _ := cookiejar.New(nil)
	f.url, f.client = server.URL, &http.Client{Jar: jar}
	f.csrf = registerOwner(t, f.client, server.URL)
	var session struct {
		OwnerID string `json:"owner_id"`
	}
	decodeResponse(t, requestJSON(t, f.client, http.MethodGet, f.url+"/api/v1/auth/status", nil, ""), &session)
	if f.ownerID = session.OwnerID; f.ownerID == "" {
		t.Fatal("no owner")
	}
	return f
}

func (f *taskDeleteFixture) setHold(hold func(string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hold = hold
}

// holdFirst stops the job right after its first deletion. The returned release
// is safe to call more than once and also runs at cleanup.
func (f *taskDeleteFixture) holdFirst(t *testing.T) (held <-chan string, release func()) {
	t.Helper()
	first, gate := make(chan string, 1), make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	f.setHold(func(id string) {
		select {
		case first <- id:
			<-gate
		default:
		}
	})
	return first, release
}

func (f *taskDeleteFixture) event(t *testing.T, ctx context.Context, taskID string) {
	t.Helper()
	if _, err := f.db.AppendEvent(ctx, domain.Event{ID: domain.NewID("event"), AggregateType: "task", AggregateID: taskID, Type: "agent_reply", OccurredAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func (f *taskDeleteFixture) preview(t *testing.T) (store.TaskDeleteScope, []store.TaskDeleteCandidate) {
	t.Helper()
	scope := store.TaskDeleteScope{ProjectID: f.seed.ProjectID, Statuses: []string{"completed"}, Devices: []string{"local"}, Search: "hardware"}
	var preview struct {
		Tasks []store.TaskDeleteCandidate `json:"tasks"`
	}
	decodeResponse(t, requestJSON(t, f.client, http.MethodPost, f.url+"/api/v1/tasks/batch-delete-preview", scope, f.csrf), &preview)
	return scope, preview.Tasks
}

func (f *taskDeleteFixture) targets(t *testing.T) (store.TaskDeleteScope, []store.TaskDeleteTarget) {
	t.Helper()
	scope, items := f.preview(t)
	targets := make([]store.TaskDeleteTarget, len(items))
	for i, item := range items {
		targets[i] = item.TaskDeleteTarget
	}
	return scope, targets
}

func (f *taskDeleteFixture) start(t *testing.T, scope store.TaskDeleteScope, targets []store.TaskDeleteTarget, want int) (domain.TaskDeleteJob, string) {
	t.Helper()
	response := requestJSON(t, f.client, http.MethodPost, f.url+"/api/v1/tasks/batch-delete", map[string]any{"scope": scope, "targets": targets}, f.csrf)
	if response.StatusCode != want {
		t.Fatalf("got HTTP %d, want %d: %s", response.StatusCode, want, readBody(t, response))
	}
	var body struct {
		Job   domain.TaskDeleteJob `json:"job"`
		Error string               `json:"error"`
	}
	decodeResponse(t, response, &body)
	return body.Job, body.Error
}

func (f *taskDeleteFixture) job(t *testing.T) *domain.TaskDeleteJob {
	t.Helper()
	response := requestJSON(t, f.client, http.MethodGet, f.url+"/api/v1/tasks/batch-delete/job", nil, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("job HTTP %d: %s", response.StatusCode, readBody(t, response))
	}
	var body struct {
		Job *domain.TaskDeleteJob `json:"job"`
	}
	decodeResponse(t, response, &body)
	return body.Job
}

func (f *taskDeleteFixture) wait(t *testing.T) domain.TaskDeleteJob {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		job := f.job(t)
		if job == nil {
			t.Fatal("job disappeared")
		}
		if job.Status != "running" {
			return *job
		}
		if time.Now().After(deadline) {
			t.Fatalf("job still running: %+v", job)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (f *taskDeleteFixture) kept(t *testing.T) []domain.Task {
	t.Helper()
	items, err := f.db.ListTasks(t.Context(), f.seed.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func TestTaskBatchDeleteAcrossPages(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newTaskDeleteFixture(t, 916)
	other := createHardwareAPITask(t, f.db)
	newest := "batch-task-0915"
	scope, items := f.preview(t)
	if len(items) != 916 || items[0].ID != newest || items[915].ID != f.seed.ID {
		t.Fatalf("preview len=%d", len(items))
	}
	var targets []store.TaskDeleteTarget
	for _, item := range items[16:] {
		if !item.Eligible {
			t.Fatalf("unexpected protection: %s", item.ID)
		}
		targets = append(targets, item.TaskDeleteTarget)
	}
	payload := map[string]any{"scope": scope, "targets": targets}
	check := func(c *http.Client, header string, body any, want int) {
		t.Helper()
		r := requestJSON(t, c, http.MethodPost, f.url+"/api/v1/tasks/batch-delete", body, header)
		if r.StatusCode != want {
			t.Fatalf("got HTTP %d, want %d: %s", r.StatusCode, want, readBody(t, r))
		}
		r.Body.Close()
	}
	check(http.DefaultClient, "", payload, 401)
	check(f.client, "", payload, 403)
	check(f.client, f.csrf, map[string]any{"scope": scope}, 400)
	check(f.client, f.csrf, map[string]any{"scope": scope, "targets": []store.TaskDeleteTarget{targets[0], targets[0]}}, 400)
	check(f.client, f.csrf, map[string]any{"scope": store.TaskDeleteScope{ProjectID: other.ProjectID}, "targets": targets[:1]}, 409)
	check(f.client, f.csrf, map[string]any{"scope": scope, "targets": []store.TaskDeleteTarget{targets[0], {ID: "remote_missing", Status: domain.TaskCompleted, UpdatedAt: "x"}}}, 409)
	for _, r := range []*http.Response{
		requestJSON(t, http.DefaultClient, http.MethodGet, f.url+"/api/v1/tasks/batch-delete/job", nil, ""),
		requestJSON(t, f.client, http.MethodPost, f.url+"/api/v1/tasks/batch-delete/job/none/dismiss", nil, ""),
	} {
		if r.StatusCode != 401 && r.StatusCode != 403 {
			t.Fatalf("job routes must need the owner: %d", r.StatusCode)
		}
		r.Body.Close()
	}
	if job := f.job(t); job != nil {
		t.Fatalf("rejected requests created a job: %+v", job)
	}

	held, release := f.holdFirst(t)
	start := time.Now()
	accepted, _ := f.start(t, scope, targets, http.StatusAccepted)
	t.Logf("accepted 900 in %s", time.Since(start))
	if accepted.Status != "running" || accepted.Total != 900 || accepted.Deleted != 0 || accepted.ID == "" {
		t.Fatalf("accepted: %+v", accepted)
	}
	var first string
	select {
	case first = <-held:
	case <-time.After(time.Minute):
		t.Fatal("the job did not start")
	}
	running := f.job(t)
	if running.Status != "running" || running.Deleted != 1 || running.CurrentTaskID != first || running.CurrentCode == "" {
		t.Fatalf("progress: %+v", running)
	}
	// Between two Tasks the writer is free: other writes do not wait for the batch.
	writeContext, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	f.event(t, writeContext, other.ID)
	if got := len(f.kept(t)); got != 915 {
		t.Fatalf("committed deletions are not visible: %d", got)
	}
	// Another batch is refused while this one runs, and it cannot be dismissed.
	if _, code := f.start(t, scope, targets[800:], http.StatusConflict); code != "task_delete_job_running" {
		t.Fatalf("duplicate: %s", code)
	}
	dismiss := f.url + "/api/v1/tasks/batch-delete/job/" + accepted.ID + "/dismiss"
	response := requestJSON(t, f.client, http.MethodPost, dismiss, nil, f.csrf)
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("dismiss running: %d", response.StatusCode)
	}
	response.Body.Close()
	release()
	done := f.wait(t)
	t.Logf("deleted 900 in %s", time.Since(start))
	if done.ID != accepted.ID || done.Status != "completed" || done.Deleted != 900 || done.Failed != 0 || done.CleanupFailed != 0 || done.CurrentTaskID != "" || done.FinishedAt.IsZero() {
		t.Fatalf("done: %+v", done)
	}
	// The result stays until the owner dismisses it.
	if again := f.job(t); again == nil || again.Status != "completed" {
		t.Fatalf("result lost: %+v", again)
	}
	response = requestJSON(t, f.client, http.MethodPost, dismiss, nil, f.csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("dismiss: %d %s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()
	if job := f.job(t); job != nil {
		t.Fatalf("dismissed job: %+v", job)
	}
	check(f.client, f.csrf, payload, 409)
	kept := f.kept(t)
	if len(kept) != 16 {
		t.Fatalf("kept=%d", len(kept))
	}
	for i, item := range items[:16] {
		if item.ID != fmt.Sprintf("batch-task-%04d", 915-i) {
			t.Fatalf("unexpected retained task at %d: %s", i, item.ID)
		}
		if _, err := f.db.Task(ctx, item.ID); err != nil {
			t.Fatalf("lost %s: %v", item.ID, err)
		}
	}
	if unaffected, err := f.db.ListTasks(ctx, other.ProjectID); err != nil || len(unaffected) != 1 || unaffected[0].ID != other.ID || unaffected[0].Status != other.Status {
		t.Fatalf("other project changed: %v", err)
	}
	if _, err := f.db.Task(ctx, f.seed.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("oldest task: %v", err)
	}
	if _, err := f.db.SyncTombstone(ctx, "task", "test-device:"+f.seed.ID); err != nil {
		t.Fatal(err)
	}
	if events, err := f.db.EventsAfter(ctx, "task", targets[0].ID, 0, 1); err != nil || len(events) != 0 {
		t.Fatalf("left events: %d %v", len(events), err)
	}
	// The listing is capped; each of the newest rows names a different Task.
	audits, err := f.db.BrowserAuditEvents(ctx, "task.delete", 100)
	if err != nil {
		t.Fatal(err)
	}
	audited := map[string]bool{}
	for _, item := range audits {
		audited[item.ResourceID] = true
	}
	if len(audited) != 100 {
		t.Fatalf("audits=%d", len(audited))
	}
}

// Not parallel: it reads the process log.
func TestTaskBatchDeleteReportsFailedTasksAndContinues(t *testing.T) {
	f := newTaskDeleteFixture(t, 5)
	scope, targets := f.targets(t)
	var logged bytes.Buffer
	var logMu sync.Mutex
	previous := log.Writer()
	log.SetOutput(writerFunc(func(p []byte) (int, error) {
		logMu.Lock()
		defer logMu.Unlock()
		return logged.Write(p)
	}))
	t.Cleanup(func() { log.SetOutput(previous) })

	held, release := f.holdFirst(t)
	f.start(t, scope, targets, http.StatusAccepted)
	first := <-held
	var rest []string
	for _, target := range targets {
		if target.ID != first {
			rest = append(rest, target.ID)
		}
	}
	// One Task changes after the preview and another one cannot be deleted.
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if err := f.db.UpdateTaskSkills(t.Context(), rest[0], nil, stamp); err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMessage(t.Context(), domain.Message{ID: "cross", TaskID: rest[1], Content: "x", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	// A Turn of a surviving Task that points at this message makes SQLite
	// refuse the delete.
	if err := f.db.CreateTurn(t.Context(), domain.Turn{ID: "pinned", TaskID: rest[0], AgentID: "main", Sequence: 1,
		InputMessageID: "cross", Status: domain.TurnSucceeded, RuntimeConfigSnapshotID: f.seed.RuntimeConfigSnapshotID, QueuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	release()
	job := f.wait(t)
	if job.Status != "completed" || job.Total != 5 || job.Deleted != 3 || job.Failed != 2 || len(job.Failures) != 2 {
		t.Fatalf("partial: %+v", job)
	}
	reasons := map[string]domain.TaskDeleteFailure{}
	for _, failure := range job.Failures {
		reasons[failure.TaskID] = failure
	}
	if reasons[rest[0]].Reason != "changed" || reasons[rest[1]].Reason != "error" ||
		!strings.Contains(reasons[rest[1]].Message, "FOREIGN KEY") || reasons[rest[1]].Code == "" {
		t.Fatalf("reasons: %+v", job.Failures)
	}
	if got := len(f.kept(t)); got != 2 {
		t.Fatalf("kept=%d", got)
	}
	logMu.Lock()
	output := logged.String()
	logMu.Unlock()
	for _, want := range []string{"job=" + job.ID, "task=" + rest[1], "FOREIGN KEY"} {
		if !strings.Contains(output, want) {
			t.Fatalf("log misses %q: %s", want, output)
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// A request that ends, for any reason, does not end the job it started.
func TestTaskBatchDeleteOutlivesItsRequest(t *testing.T) {
	t.Parallel()
	f := newTaskDeleteFixture(t, 4)
	scope, targets := f.targets(t)
	held, release := f.holdFirst(t)
	ctx, cancel := context.WithCancel(t.Context())
	if _, err := f.service.StartTaskDeleteJob(ctx, f.ownerID, scope, targets); err != nil {
		t.Fatal(err)
	}
	<-held
	cancel()
	release()
	if job := f.wait(t); job.Status != "completed" || job.Deleted != 4 {
		t.Fatalf("after cancel: %+v", job)
	}
}

func TestTaskBatchDeleteInterruptedByShutdownAndRestart(t *testing.T) {
	t.Parallel()
	f := newTaskDeleteFixture(t, 4)
	scope, targets := f.targets(t)
	held, release := f.holdFirst(t)
	f.start(t, scope, targets, http.StatusAccepted)
	<-held
	stopped := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		stopped <- f.service.Shutdown(ctx)
	}()
	// Shutdown waits for the job; give its cancellation time to arrive.
	select {
	case err := <-stopped:
		t.Fatalf("shutdown did not wait for the job: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	release()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	job := f.wait(t)
	if job.Status != "failed" || job.Error != "interrupted" || job.Deleted != 1 || job.Failed != 0 || len(f.kept(t)) != 3 {
		t.Fatalf("interrupted: %+v kept=%d", job, len(f.kept(t)))
	}

	// A killed process leaves a running row. The next one must not show it as
	// running for ever.
	now := time.Now().UTC()
	if err := f.db.CreateTaskDeleteJob(t.Context(), f.ownerID, domain.TaskDeleteJob{ID: "stale", ProjectID: f.seed.ProjectID, Total: 3, StartedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if job := f.job(t); job.ID != "stale" || job.Status != "failed" || job.Error != "interrupted" {
		t.Fatalf("stale: %+v", job)
	}
}

func TestTaskBatchDeleteErrorsAreLogged(t *testing.T) {
	t.Parallel()
	f := newTaskDeleteFixture(t, 1)
	var logged bytes.Buffer
	api := &Server{store: f.db, app: f.service, logger: slog.New(slog.NewTextHandler(&logged, nil))}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	recorder := httptest.NewRecorder()
	api.previewTaskDeletion(recorder, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"project_id":"p"}`)).WithContext(ctx))
	if recorder.Code != http.StatusInternalServerError || !strings.Contains(logged.String(), "context canceled") || !strings.Contains(logged.String(), "step=preview") {
		t.Fatalf("%d %s", recorder.Code, logged.String())
	}
}

// The loopback SSH fixture records exec requests without running any commands.
func TestTaskBatchDeleteSSHCleanup(t *testing.T) {
	device := &fakeDeviceFiles{}
	password := rand.Text()
	host, port := serveMaterializeSSH(t, device, password)
	t.Setenv("USERPROFILE", os.Getenv("HOME")) // Use the fixture's known_hosts on Windows too.
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "ssh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	files, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	service := app.NewService(db, files, app.StubExecutor{})
	seed := createHardwareAPITask(t, db)

	run := func(name string, port, count int) domain.TaskDeleteJob {
		t.Helper()
		now := time.Now().UTC()
		workspace := domain.Workspace{ID: "ssh-" + name, ProjectID: seed.ProjectID, Name: name, RootPath: "/fixture", Transport: "ssh",
			Locality: "remote", Platform: "linux/amd64", SSHHost: host, SSHPort: port, SSHUser: "root", SSHAuth: "password",
			SSHCredentialRef: "credential-" + name, Health: "ready", CreatedAt: now, UpdatedAt: now}
		if err := files.PutMany(map[string]string{workspace.SSHCredentialRef: password}); err != nil {
			t.Fatal(err)
		}
		if err := db.CreateWorkspace(ctx, workspace); err != nil {
			t.Fatal(err)
		}
		for i := range count {
			task := seed
			task.ID, task.WorkspaceID, task.Status = fmt.Sprintf("%s-%d", name, i), workspace.ID, domain.TaskCompleted
			if err := db.CreateTask(ctx, task); err != nil {
				t.Fatal(err)
			}
		}
		scope := store.TaskDeleteScope{ProjectID: seed.ProjectID, WorkspaceID: workspace.ID}
		items, err := db.PreviewTaskDeletion(ctx, scope)
		if err != nil || len(items) != count {
			t.Fatalf("preview %d %v", len(items), err)
		}
		var targets []store.TaskDeleteTarget
		for _, item := range items {
			targets = append(targets, item.TaskDeleteTarget)
		}
		if _, err := service.StartTaskDeleteJob(ctx, "owner", scope, targets); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(2 * time.Minute)
		for {
			job, err := service.TaskDeleteJob(ctx, "owner")
			if err != nil {
				t.Fatal(err)
			}
			if job.Status != "running" {
				return job
			}
			if time.Now().After(deadline) {
				t.Fatalf("job still running: %+v", job)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	t.Cleanup(func() {
		shutdown, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = service.Shutdown(shutdown)
	})

	if job := run("reachable", port, 2); job.Deleted != 2 || job.CleanupFailed != 0 {
		t.Fatalf("cleanup: %+v", job)
	}
	device.mu.Lock()
	calls := append([]string(nil), device.calls...)
	device.mu.Unlock()
	if len(calls) != 2 || calls[0] != "sh -s" || calls[1] != "sh -s" {
		t.Fatalf("SSH cleanup calls = %v", calls)
	}
	// An unreachable host does not keep the rows, and is reported.
	if job := run("closed", 1, 5); job.Status != "completed" || job.Deleted != 5 || job.CleanupFailed != 5 {
		t.Fatalf("unreachable cleanup: %+v", job)
	}
}
