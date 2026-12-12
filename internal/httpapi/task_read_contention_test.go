package httpapi

import (
	"context"
	"io"
	"net/http"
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
}
