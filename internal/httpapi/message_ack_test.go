package httpapi

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// Hold the executor past every receipt. Verify the first Turn and each
// additional inbox entry directly while context reads race the writes.
func TestMessageAcknowledgementAndContext(t *testing.T) {
	f := newTaskDetailFixture(t, false)
	executor := newHeldExecutor()
	service := app.NewService(f.database, nil, executor)
	stopServiceTurns(t, service)
	ctx := t.Context()
	if err := service.ResumePending(ctx); err != nil {
		t.Fatal(err)
	}
	auth := authServiceForTest(f.database)
	base, err := url.Parse(f.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	cookies := f.client.Jar.Cookies(base)
	if len(cookies) != 1 {
		t.Fatal("missing owner session")
	}
	cookie := cookies[0]
	session, err := auth.Authenticate(ctx, cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	mux := New(Config{Store: f.database, Auth: auth, App: service}).routeMux()
	var log bytes.Buffer
	handler := slowRequestLogHandlerWithStats(slog.New(slog.NewTextHandler(&log, nil)), time.Nanosecond, f.database.PoolStats, mux)
	prefix := "/api/v1/tasks/" + f.task.ID + "/agents/main/"
	request := func(h http.Handler, method, path, body string, csrf bool) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, method, prefix+path+"?ignored=private-marker", strings.NewReader(body))
		req.AddCookie(cookie)
		req.Header.Set("Content-Type", "application/json")
		if csrf {
			req.Header.Set("X-CSRF-Token", session.CSRFToken)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	file, err := f.database.CreateAttachment(ctx, f.task.ID, "private-name.txt", "text/plain", []byte("test"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"content":"private-text","attachment_ids":[%q]}`, file.ID)
	if got := request(handler, "POST", "messages", body, false); got.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF status=%d", got.Code)
	}
	if got := request(handler, "POST", "messages", `{"content":"bad","attachment_ids":["missing"]}`, true); got.Code != http.StatusBadRequest {
		t.Fatalf("invalid attachment status=%d", got.Code)
	}
	got := request(handler, "POST", "messages", body, true)
	var ack struct {
		Started, Queued bool
		Turn            domain.Turn
	}
	if err := json.Unmarshal(got.Body.Bytes(), &ack); err != nil || got.Code != http.StatusAccepted || !ack.Started || !ack.Queued || ack.Turn.ID == "" {
		t.Fatalf("first send status=%d err=%v", got.Code, err)
	}
	messages, err := f.database.ListMessages(ctx, f.task.ID)
	if err != nil || len(messages) != 1 || messages[0].Source != domain.OwnerWebMessageSource || messages[0].TurnID != ack.Turn.ID {
		t.Fatalf("receipt before durable owner message: count=%d err=%v", len(messages), err)
	}
	bound, err := f.database.Attachment(ctx, f.task.ID, file.ID)
	if err != nil || bound.MessageID != messages[0].ID {
		t.Fatalf("missing attachment binding: %v", err)
	}
	select {
	case turn := <-executor.started:
		if turn.ID != ack.Turn.ID {
			t.Fatal("wrong Turn started")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("executor did not start")
	}
	if got := request(handler, "GET", "context", "", false); got.Code != http.StatusOK {
		t.Fatalf("context status=%d", got.Code)
	}
	for _, stage := range []string{
		"auth", "submit", "preflight", "admission_wait", "admission_hold", "enqueue_begin", "enqueue_tx",
		"queue_events", "schedule_wait", "schedule_hold", "pending_read", "reconcile", "active_acquire",
		"active_read", "turn_prepare", "claim_begin", "claim_tx", "turn_event", "turn_dispatch",
		"context_wait", "context_load", "memory", "round_read", "turn_context", "session_usage",
		"session_metrics", "live_begin", "live_inbox", "response",
	} {
		if !strings.Contains(log.String(), stage+":") {
			t.Errorf("missing stage %s", stage)
		}
	}
	for _, value := range []string{"private-text", "private-marker", file.ID, file.Name, session.CSRFToken, cookie.Value, "SELECT "} {
		if strings.Contains(log.String(), value) {
			t.Error("slow log leaked request data")
		}
	}

	const count = 12
	var wg sync.WaitGroup
	wg.Go(func() {
		for range count {
			if got := request(mux, "GET", "context", "", false); got.Code != http.StatusOK {
				t.Errorf("concurrent context status=%d", got.Code)
				return
			}
		}
	})
	for i := range count {
		got := request(mux, "POST", "messages", fmt.Sprintf(`{"content":"next-%d"}`, i), true)
		var extra struct{ Started, Queued bool }
		if err := json.Unmarshal(got.Body.Bytes(), &extra); err != nil || got.Code != http.StatusAccepted || extra.Started || !extra.Queued {
			t.Errorf("append %d status=%d err=%v", i, got.Code, err)
		}
	}
	wg.Wait()
	items, err := f.database.PendingAgentInbox(ctx, f.task.ID, "main")
	if err != nil || len(items) != count {
		t.Fatalf("pending count=%d err=%v", len(items), err)
	}
	for i, item := range items {
		if item.Content != fmt.Sprintf("next-%d", i) || item.RoundID != ack.Turn.RoundID || item.MessageID == "" {
			t.Errorf("wrong queued message at %d", i)
		}
	}
	messages, err = f.database.ListMessages(ctx, f.task.ID)
	if err != nil || len(messages) != count+1 {
		t.Fatalf("stored count=%d err=%v", len(messages), err)
	}
}

// The two Web events share a commit, but a rejected event must not suppress
// its sibling, publish a rolled-back sequence, or cause a second submission.
func TestMessageAcknowledgementEventReplay(t *testing.T) {
	for _, fail := range []string{"none", "round_started", "agent_message_queued"} {
		t.Run(fail, func(t *testing.T) {
			f := newTaskDetailFixture(t, false)
			stopServiceTurns(t, f.app)
			ctx := t.Context()
			db, err := sql.Open("sqlite", f.database.DatabasePath())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if fail != "none" {
				if _, err := db.Exec(`CREATE TRIGGER refuse_event BEFORE INSERT ON events WHEN NEW.type='` + fail + `'
					BEGIN SELECT RAISE(ABORT,'synthetic event failure'); END`); err != nil {
					t.Fatal(err)
				}
			}
			before := f.database.MaxEventSequence(ctx, f.task.ID)
			stream, unsubscribe := f.app.Hub().Subscribe(f.task.ID)
			defer unsubscribe()
			turn, err := f.app.SubmitOwnerWebMessageWithAttachments(ctx, f.task.ID, "main", "once", nil)
			if err != nil || turn.ID == "" {
				t.Fatalf("submit: %v", err)
			}
			rows, err := f.database.EventsAfter(ctx, "task", f.task.ID, before, 20)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, row := range rows {
				switch row.Type {
				case "round_started", "agent_message_queued", "turn_queued":
					got = append(got, row.Type)
					select {
					case event := <-stream:
						if event.ID != row.ID || event.Sequence != row.Sequence {
							t.Fatal("hub order differs from durable replay")
						}
					default:
						t.Fatalf("missing publication of %s", row.Type)
					}
				}
			}
			want := slices.DeleteFunc([]string{"round_started", "agent_message_queued", "turn_queued"}, func(kind string) bool { return kind == fail })
			if !slices.Equal(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
			messages, err := f.database.ListMessages(ctx, f.task.ID)
			if err != nil || len(messages) == 0 || messages[0].TurnID != turn.ID || messages[0].Content != "once" {
				t.Fatal("missing message")
			}
		})
	}
}
