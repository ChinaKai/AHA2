package httpapi

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestTaskBatchDeleteAcrossPages(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "batch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	other := createHardwareAPITask(t, db)
	seed := createHardwareAPITask(t, db)
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if err := db.UpdateTaskStatus(ctx, seed.ID, seed.Status, domain.TaskCompleted, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := db.ClaimLocalWorkspaces(ctx, "test-device"); err != nil {
		t.Fatal(err)
	}
	var newest string
	for i := 1; i < 916; i++ {
		task := seed
		task.ID = fmt.Sprintf("batch-task-%04d", i)
		task.CreatedAt = seed.CreatedAt.Truncate(time.Second).Add(time.Second + time.Duration(i-1)*time.Millisecond)
		task.UpdatedAt, task.CompletedAt, task.Status = task.CreatedAt, task.CreatedAt, domain.TaskCompleted
		if err := db.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		if _, err := db.AppendEvent(ctx, domain.Event{ID: domain.NewID("event"), AggregateType: "task", AggregateID: task.ID, Type: "agent_reply", OccurredAt: task.CreatedAt}); err != nil {
			t.Fatal(err)
		}
		newest = task.ID
	}
	server := httptest.NewServer(New(Config{Store: db, Auth: auth.NewService(db, "setup-test", time.Hour), App: app.NewService(db, nil, app.StubExecutor{})}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	endpoint := server.URL + "/api/v1/tasks/batch-delete"
	scope := store.TaskDeleteScope{ProjectID: seed.ProjectID, Statuses: []string{"completed"}, Devices: []string{"local"}, Search: "hardware"}
	var preview struct {
		Tasks []store.TaskDeleteCandidate `json:"tasks"`
	}
	start := time.Now()
	resp := requestJSON(t, client, http.MethodPost, endpoint+"-preview", scope, csrf)
	decodeResponse(t, resp, &preview)
	if len(preview.Tasks) != 916 || preview.Tasks[0].ID != newest || preview.Tasks[915].ID != seed.ID {
		t.Fatalf("preview status=%d len=%d", resp.StatusCode, len(preview.Tasks))
	}
	t.Logf("preview of 916: %s", time.Since(start))
	var targets []store.TaskDeleteTarget
	for _, item := range preview.Tasks[16:] {
		if !item.Eligible {
			t.Fatalf("unexpected protection: %s", item.ID)
		}
		targets = append(targets, item.TaskDeleteTarget)
	}
	// Cancellation must still abort the database work before commit.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.DeleteTasksWithSyncTombstones(cancelled, "owner", scope, targets); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled batch: %v", err)
	}
	payload := map[string]any{"scope": scope, "targets": targets}
	check := func(c *http.Client, header string, body any, want int) {
		t.Helper()
		r := requestJSON(t, c, http.MethodPost, endpoint, body, header)
		if r.StatusCode != want {
			t.Fatalf("got HTTP %d, want %d: %s", r.StatusCode, want, readBody(t, r))
		}
		r.Body.Close()
	}
	check(http.DefaultClient, "", payload, 401)
	check(client, "", payload, 403)
	check(client, csrf, map[string]any{"scope": scope}, 400)
	check(client, csrf, map[string]any{"scope": scope, "targets": []store.TaskDeleteTarget{targets[0], targets[0]}}, 400)
	check(client, csrf, map[string]any{"scope": store.TaskDeleteScope{ProjectID: other.ProjectID}, "targets": targets[:1]}, 409)
	check(client, csrf, map[string]any{"scope": scope, "targets": []store.TaskDeleteTarget{targets[0], {ID: "remote_missing", Status: domain.TaskCompleted, UpdatedAt: stamp}}}, 409)
	start = time.Now()
	var result struct {
		Deleted int `json:"deleted"`
	}
	resp = requestJSON(t, client, http.MethodPost, endpoint, payload, csrf)
	decodeResponse(t, resp, &result)
	if resp.StatusCode != 200 || result.Deleted != 900 {
		t.Fatalf("delete status=%d count=%d", resp.StatusCode, result.Deleted)
	}
	t.Logf("one HTTP request deleting 900: %s", time.Since(start))
	check(client, csrf, payload, 409)
	kept, err := db.ListTasks(ctx, seed.ProjectID)
	if err != nil || len(kept) != 16 {
		t.Fatalf("kept=%d err=%v", len(kept), err)
	}
	for i, item := range preview.Tasks[:16] {
		if item.ID != fmt.Sprintf("batch-task-%04d", 915-i) {
			t.Fatalf("unexpected retained task at %d: %s", i, item.ID)
		}
		if _, err := db.Task(ctx, item.ID); err != nil {
			t.Fatalf("lost %s: %v", item.ID, err)
		}
	}
	if unaffected, err := db.ListTasks(ctx, other.ProjectID); err != nil || len(unaffected) != 1 || unaffected[0].ID != other.ID || unaffected[0].Status != other.Status {
		t.Fatalf("other project changed: %v", err)
	}
	if _, err := db.Task(ctx, seed.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("oldest task: %v", err)
	}
	if _, err := db.SyncTombstone(ctx, "task", "test-device:"+seed.ID); err != nil {
		t.Fatal(err)
	}
	if events, err := db.EventsAfter(ctx, "task", targets[0].ID, 0, 1); err != nil || len(events) != 0 {
		t.Fatalf("left events: %d %v", len(events), err)
	}
}

// The loopback SSH fixture records exec requests without running any commands.
func TestTaskBatchDeleteSSHCleanupAfterDisconnect(t *testing.T) {
	device := &fakeDeviceFiles{}
	password := rand.Text()
	host, port := serveMaterializeSSH(t, device, password)
	t.Setenv("USERPROFILE", os.Getenv("HOME")) // Use the fixture's known_hosts on Windows too.
	ws := domain.Workspace{ID: "fixture", RootPath: "/fixture", Transport: "ssh", Locality: "remote", Platform: "linux/amd64",
		SSHHost: host, SSHPort: port, SSHUser: "root", SSHAuth: "password", SSHPassword: password}
	tasks := []domain.Task{{ID: "first", WorkspaceID: ws.ID}, {ID: "second", WorkspaceID: ws.ID}}
	api := &Server{app: app.NewService(nil, nil, app.StubExecutor{})}
	clientCtx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		disconnect()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			t.Error("handler did not observe disconnect")
			return
		}
		api.cleanupTaskBatchScratch(r.Context(), []domain.Workspace{ws}, tasks)
	}))
	req, err := http.NewRequestWithContext(clientCtx, http.MethodPost, server.URL, nil)
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	resp, err := server.Client().Do(req)
	if resp != nil {
		resp.Body.Close()
	}
	server.Close() // Wait for the handler and its synchronous cleanup.
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected client disconnect, got %v", err)
	}
	device.mu.Lock()
	defer device.mu.Unlock()
	if len(device.calls) != len(tasks) {
		t.Fatalf("SSH cleanup calls = %d, want %d", len(device.calls), len(tasks))
	}
	for _, cmd := range device.calls {
		if cmd != "sh -s" {
			t.Fatal("unexpected SSH command")
		}
	}
}
