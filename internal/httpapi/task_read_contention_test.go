package httpapi

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestOwnerReadsWhileTurnFinalizesAndChannelClaimsQueue(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce, enteredOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	store.SetSQLQueryObserverForTest(func(query string) {
		if strings.Contains(query, "SELECT id FROM messages") && strings.Contains(query, "AND role='assistant'") {
			enteredOnce.Do(func() { close(entered) })
			<-release
		}
	})
	defer store.SetSQLQueryObserverForTest(nil)
	fixture := newTaskDetailFixture(t, false)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	if err := fixture.app.EnsurePetProject(ctx); err != nil {
		t.Fatal(err)
	}
	serverURL, err := url.Parse(fixture.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	cookies := fixture.client.Jar.Cookies(serverURL)
	if len(cookies) != 1 {
		t.Fatalf("expected an owner session cookie, got %d cookies", len(cookies))
	}
	session, err := authServiceForTest(fixture.database).Authenticate(ctx, cookies[0].Value)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := fixture.database.TouchSession(ctx, session.ID, now.Add(-2*time.Minute).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	msg := domain.Message{ID: "message-contention", TaskID: fixture.task.ID, Role: "user", Sender: "owner", Content: "hello", CreatedAt: now}
	round := domain.TaskRound{ID: "round-contention", TaskID: fixture.task.ID, InputMessageID: msg.ID, Status: domain.RoundCompleted, CreatedAt: now}
	turn := domain.Turn{ID: "turn-contention", TaskID: fixture.task.ID, AgentID: "main", InputMessageID: msg.ID,
		Status: domain.TurnSucceeded, RuntimeConfigSnapshotID: fixture.task.RuntimeConfigSnapshotID, QueuedAt: now, FinishedAt: now}
	round, turn, err = fixture.database.CreateMessageRoundAndTurn(ctx, msg, round, turn)
	if err != nil {
		t.Fatal(err)
	}
	pet := fixture.task
	pet.ID, pet.Code, pet.Status = "task_pet", "", domain.TaskActive
	snapshot, err := fixture.database.RuntimeSnapshot(ctx, pet.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.ID = "snapshot-contention"
	pet.RuntimeConfigSnapshotID = snapshot.ID
	if _, err := fixture.database.CreateTaskWithSnapshot(ctx, snapshot, pet); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.EnsureOwnerAssistant(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.AddConversationItem(ctx, domain.ConversationItem{ID: "before", TaskID: fixture.task.ID, AgentID: "main", Kind: "user_message", Category: "chat", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	writeErrors := make(chan error, 9)
	go func() {
		_, err := fixture.database.FinalizeTurnReply(ctx,
			domain.Message{ID: "reply-contention", TaskID: fixture.task.ID, TurnID: turn.ID, Role: "assistant", Sender: "main", Content: "done", CreatedAt: now},
			domain.ConversationItem{ID: "item-contention", TaskID: fixture.task.ID, RoundID: round.ID, TurnID: turn.ID, AgentID: "main",
				Category: "chat", Kind: "agent_message", Summary: "done", CreatedAt: now})
		writeErrors <- err
	}()
	select {
	case <-entered:
	case err := <-writeErrors:
		t.Fatalf("final reply write did not reach its transaction hook: %v", err)
	case <-ctx.Done():
		t.Fatal("final reply write did not reach its transaction hook")
	}

	// Both polling paths enter a write transaction even when the outbox is empty.
	for range 4 {
		go func() {
			_, err := fixture.database.ClaimChannelCommands(ctx, "instance", 10, now, time.Minute)
			writeErrors <- err
		}()
		go func() {
			_, err := fixture.database.ClaimChannelDeliveries(ctx, "instance", 10, now, time.Minute)
			writeErrors <- err
		}()
	}

	readCtx, cancelReads := context.WithTimeout(ctx, 2*time.Second)
	defer cancelReads()
	for _, route := range []string{
		"/api/v1/tasks/task_pet", "/api/v1/tasks/" + fixture.task.ID + "/agents/main/conversation",
		"/api/v1/tasks", "/api/v1/projects", "/api/v1/workspaces",
		"/api/v1/tasks/" + fixture.task.ID, "/api/v1/tasks/" + fixture.task.ID + "/desktop",
	} {
		request, err := http.NewRequestWithContext(readCtx, http.MethodGet, fixture.server.URL+route, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := fixture.client.Do(request)
		if err != nil {
			t.Fatalf("%s did not return with the final reply transaction still open: %v", route, err)
		}
		_, err = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("%s status=%d, read error=%v", route, response.StatusCode, err)
		}
	}
	unblock()
	for range 9 {
		select {
		case err := <-writeErrors:
			if err != nil {
				t.Fatalf("queued write: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("queued writes did not drain after final reply committed")
		}
	}
	// Only the reply committed after the page snapshot must remain unread.
	for {
		agent, err := fixture.database.TaskAgent(ctx, fixture.task.ID, "main")
		if err != nil {
			t.Fatal(err)
		}
		if agent.UnreadCount == 1 {
			break
		}
		if agent.UnreadCount == 0 || ctx.Err() != nil {
			t.Fatalf("unread after finalization = %d", agent.UnreadCount)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestTaskReadAuthCancellationAndSlowStages(t *testing.T) {
	f := newTaskDetailFixture(t, true)
	base, err := url.Parse(f.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	cookies := f.client.Jar.Cookies(base)
	if len(cookies) != 1 {
		t.Fatal("missing owner session")
	}
	var log bytes.Buffer
	srv := New(Config{Store: f.database, Auth: authServiceForTest(f.database), App: f.app})
	handler := slowRequestLogHandlerWithStats(slog.New(slog.NewTextHandler(&log, nil)), time.Nanosecond, f.database.PoolStats, srv.routeMux())
	get := func(ctx context.Context, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, "GET", path+"?ignored=private-search", nil)
		req.AddCookie(cookies[0])
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	detail := "/api/v1/tasks/" + f.task.ID
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := get(ctx, detail); got.Code != 503 || len(got.Result().Cookies()) != 0 {
		t.Fatalf("failed auth lookup status=%d, cookies=%d", got.Code, len(got.Result().Cookies()))
	}
	if !strings.Contains(log.String(), "canceled=true") {
		t.Fatal("missing cancellation flag")
	}
	log.Reset()
	for _, path := range []string{detail, detail + "/agents/main/conversation", "/api/v1/tasks"} {
		if got := get(t.Context(), path); got.Code != 200 {
			t.Fatalf("status=%d", got.Code)
		}
	}
	for _, stage := range []string{"auth", "session_acquire", "session_read", "usage_acquire", "usage_read", "list_usage_acquire", "list_usage_read", "TaskAgents", "snapshot", "page_acquire", "page_read", "response"} {
		if !strings.Contains(log.String(), stage+":") {
			t.Errorf("missing stage %s", stage)
		}
	}
	for _, value := range []string{"private-search", cookies[0].Value, f.task.Title, "SELECT "} {
		if strings.Contains(log.String(), value) {
			t.Error("slow log leaked request data")
		}
	}
	session, err := authServiceForTest(f.database).Authenticate(t.Context(), cookies[0].Value)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.RevokeSession(t.Context(), session.ID, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if got := get(t.Context(), detail); got.Code != 401 || len(got.Result().Cookies()) == 0 {
		t.Fatal("revoked session was not rejected and cleared")
	}
}

func TestDetailTranscriptCancellationKeepsStoredUsage(t *testing.T) {
	server := &Server{}
	turns := []domain.Turn{{Usage: map[string]any{"context_tokens": 100}}}
	started, release, returned, finished := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		defer close(returned)
		server.enrichDetailContext(ctx, turns, func(_ context.Context, copy []domain.Turn) {
			close(started)
			<-release // simulate an OS call that ignores cancellation
			copy[0].Usage["context_tokens"] = 200
			close(finished)
		})
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("probe did not start")
	}
	cancel()
	select {
	case <-returned:
	case <-time.After(500 * time.Millisecond):
		close(release)
		t.Fatal("handler waited for the OS call")
	}
	if len(server.detailTranscriptSlots) != 1 {
		t.Error("running probe no longer counts against the bound")
	}
	close(release)
	<-finished
	if turns[0].Usage["context_tokens"] != 100 {
		t.Fatal("late probe changed the response")
	}
}
