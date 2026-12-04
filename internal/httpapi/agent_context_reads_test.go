package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestAgentContextSharesInFlightDatabaseRead(t *testing.T) {
	var reads atomic.Int32
	var observe atomic.Bool
	var unblock sync.Once
	started, release := make(chan struct{}), make(chan struct{})
	releaseRead := func() { unblock.Do(func() { close(release) }) }
	store.SetSQLQueryObserverForTest(func(query string) {
		if observe.Load() && strings.Contains(query, "FROM tasks WHERE id=?") && reads.Add(1) == 1 {
			close(started)
			<-release
		}
	})
	database, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "context.db"))
	store.SetSQLQueryObserverForTest(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	defer releaseRead()
	ctx := t.Context()
	project := domain.Project{ID: "context-project", Name: "Context"}
	if err := database.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	workspace := domain.Workspace{ID: "context-workspace", ProjectID: project.ID, Name: "Context", Transport: "native", Locality: "local"}
	if err := database.CreateWorkspace(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	task := domain.Task{ID: "context-task", ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "Context", Status: domain.TaskActive, UpdatedAt: time.Now().UTC()}
	env := domain.EnvGroup{ID: "context-env", Name: "Stub", Backend: "stub", ProviderID: "stub", Revision: 1}
	if err := database.UpsertEnvGroup(ctx, env); err != nil {
		t.Fatal(err)
	}
	model := domain.Model{ID: "context-model", DisplayName: "Stub", Backend: "stub", ProviderID: "stub", WireModel: "stub", DefaultEnvGroupID: env.ID}
	if err := database.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	snapshot := domain.RuntimeConfigSnapshot{
		ID: "context-snapshot", WorkspaceID: workspace.ID, Backend: "stub", CreatedAt: task.UpdatedAt,
		ModelID: model.ID, WireModel: model.WireModel, EnvGroupID: env.ID, EnvGroupRevision: env.Revision,
	}
	task.RuntimeConfigSnapshotID = snapshot.ID
	if _, err := database.CreateTaskWithSnapshot(ctx, snapshot, task); err != nil {
		t.Fatal(err)
	}
	observe.Store(true)
	server := &Server{store: database}
	key := agentContextKey{task: task.ID, agent: "main"}
	request := func(ctx context.Context) int {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
		req.SetPathValue("id", key.task)
		req.SetPathValue("agent", key.agent)
		rec := httptest.NewRecorder()
		server.agentContext(rec, req)
		return rec.Code
	}
	const parallel = 8
	statuses := make(chan int, parallel)
	leader, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { statuses <- request(leader) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("database read did not start")
	}
	for range parallel - 1 {
		go func() { statuses <- request(ctx) }()
	}
	waitForContextReaders(t, server, key, parallel)
	cancel()
	if status := <-statuses; status != http.StatusGatewayTimeout {
		t.Fatalf("cancelled request status = %d", status)
	}
	releaseRead()
	for range parallel - 1 {
		if status := <-statuses; status != http.StatusOK {
			t.Fatalf("shared request status = %d", status)
		}
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("underlying task reads = %d, want 1", got)
	}
	if status := request(ctx); status != http.StatusOK || reads.Load() != 2 {
		t.Fatalf("fresh request status=%d task reads=%d", status, reads.Load())
	}
}

func TestAgentContextRequestTimesOutAndReleasesRead(t *testing.T) {
	var unblock sync.Once
	release := make(chan struct{})
	releaseRead := func() { unblock.Do(func() { close(release) }) }
	store.SetSQLQueryObserverForTest(func(query string) {
		if strings.Contains(query, "FROM tasks WHERE id=?") {
			<-release
		}
	})
	database, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "timeout.db"))
	store.SetSQLQueryObserverForTest(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	defer releaseRead()
	server := &Server{store: database, agentContextTimeout: 25 * time.Millisecond}
	key := agentContextKey{task: "slow-task", agent: "main"}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.SetPathValue("id", key.task)
	req.SetPathValue("agent", key.agent)
	rec := httptest.NewRecorder()
	server.agentContext(rec, req)
	if rec.Code != http.StatusGatewayTimeout || !strings.Contains(rec.Body.String(), "context_timeout") {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
	releaseRead()
	waitForContextReaders(t, server, key, 0)
	server.agentContextTimeout = time.Second
	rec = httptest.NewRecorder()
	server.agentContext(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("next request status=%d", rec.Code)
	}
}

func waitForContextReaders(t *testing.T, server *Server, key agentContextKey, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		server.agentContextReads.mu.Lock()
		call := server.agentContextReads.calls[key]
		matches := (call == nil && want == 0) || (call != nil && want > 0 && call.waiters == want)
		server.agentContextReads.mu.Unlock()
		if matches {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("read did not reach %d waiters", want)
}
