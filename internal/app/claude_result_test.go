package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

// Each step returns only after the real adapter and service have handled
// stdout. This lets the test change SQLite faults exactly between results.
type steppedClaude struct {
	calls   atomic.Int32
	input   chan (<-chan string)
	lines   chan string
	handled chan struct{}
}

func (f *steppedClaude) Execute(ctx context.Context, req ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	if f.calls.Add(1) > 1 {
		return ExecutionResult{Reply: "next turn", ProviderSessionID: "test-session"}, nil
	}
	adapter := backend.Claude{LivePoll: 5 * time.Millisecond}
	result, err := adapter.Execute(ctx, backend.Request{Runner: f, Prompt: req.Prompt, LiveInbox: req.LiveInbox}, func(e backend.Event) {
		emit(ExecutionEvent{Type: e.Type, Data: e.Data})
	})
	return ExecutionResult{Reply: result.Reply, ExitCode: result.ExitCode, ProviderSessionID: result.ProviderSessionID}, err
}

func (*steppedClaude) StreamsInput() bool { return true }

func (f *steppedClaude) Run(ctx context.Context, cmd workspace.Command, line workspace.LineHandler) (workspace.Result, error) {
	f.input <- cmd.Input
	for {
		select {
		case <-ctx.Done():
			return workspace.Result{}, ctx.Err()
		case raw, ok := <-f.lines:
			if !ok {
				return workspace.Result{}, nil
			}
			line(raw)
			f.handled <- struct{}{}
		}
	}
}

func TestClaudeResultHistoryAndInbox(t *testing.T) {
	const first = `{"type":"result","subtype":"success","session_id":"test-session","result":"A 原文","usage":{"output_tokens":21},"duration_api_ms":2100,"modelUsage":{"model":{"outputTokens":18},"small":{"outputTokens":3}},"duration_ms":100}`
	const repeated = `{"type":"result","subtype":"success","session_id":"test-session","result":"A 原文","usage":{"output_tokens":21},"duration_api_ms":2100,"modelUsage":{"model":{"outputTokens":18},"small":{"outputTokens":3}},"duration_ms":200}`
	const second = `{"type":"result","subtype":"success","session_id":"test-session","result":"B 原文","usage":{"output_tokens":23},"duration_ms":200}`
	for _, mode := range []string{
		"duration", "stale after replay", "stale then answer", "stale then failure",
		"retry single", "retry before B", "retry after B", "retry without B",
		"persistent", "persistent with B",
	} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			f := &steppedClaude{input: make(chan (<-chan string), 1), lines: make(chan string), handled: make(chan struct{}, 1)}
			service, db, task := newLiveInboxTask(t, "claude", f)
			raw, err := sql.Open("sqlite", filepath.Join(db.DataDir(), "aha2.db")+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			exec := func(query string) {
				t.Helper()
				if _, err := raw.ExecContext(ctx, query); err != nil {
					t.Fatal(err)
				}
			}
			// Inspect the exact transaction that marked the follow-up processed.
			// Checking only the final status would miss A sweeping B early.
			exec(`CREATE TABLE observed_answer (body TEXT)`)
			exec(`CREATE TRIGGER observe_answer AFTER UPDATE OF status ON agent_inbox
				WHEN OLD.steered_at<>'' AND NEW.status='processed'
				BEGIN INSERT INTO observed_answer SELECT summary FROM conversation_items
					WHERE turn_id=OLD.delivered_turn_id AND route_kind='turn_result'; END`)
			persistent := strings.HasPrefix(mode, "persistent")
			fault := strings.HasPrefix(mode, "retry") || persistent
			if fault {
				exec(`CREATE TRIGGER reject_first_reply BEFORE INSERT ON conversation_items
					WHEN NEW.route_kind='turn_result' AND NEW.summary='A 原文'
					BEGIN SELECT RAISE(ABORT,'intentional first reply fault'); END`)
			}
			turn, err := service.SubmitMessage(ctx, task.ID, "initial")
			if err != nil {
				t.Fatal(err)
			}
			send := func(frame string) {
				t.Helper()
				select {
				case f.lines <- frame:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				select {
				case <-f.handled:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			var input <-chan string
			select {
			case input = <-f.input:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			live := mode != "duration" && mode != "retry single" && mode != "persistent"
			var queued struct{ UUID string }
			if live {
				if _, err := service.SubmitMessage(ctx, task.ID, "follow-up"); err != nil {
					t.Fatal(err)
				}
				select {
				case batch := <-input:
					if json.Unmarshal([]byte(batch), &queued) != nil || queued.UUID == "" || !strings.Contains(batch, "follow-up") {
						t.Fatal("bad live input")
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			send(first)
			if fault {
				checkClaudeHistory(t, db, task.ID)
				if mode != "retry after B" && !persistent {
					exec("DROP TRIGGER reject_first_reply")
				}
			}
			if live {
				send(fmt.Sprintf(`{"type":"user","uuid":%q,"isReplay":true}`, queued.UUID))
			}
			if !fault {
				send(repeated)
			}
			if live {
				var status string
				if err := raw.QueryRowContext(ctx, `SELECT status FROM agent_inbox WHERE delivered_turn_id=? AND steered_at<>''`, turn.ID).Scan(&status); err != nil || status != "delivered_in_turn" {
					t.Errorf("before B status=%s err=%v", status, err)
				}
			}
			answered := live && mode != "stale after replay" && mode != "retry without B" && mode != "stale then failure"
			if mode == "stale then failure" {
				send(`{"type":"result","subtype":"error_during_execution","errors":["later failure"]}`)
			}
			if answered {
				send(second)
			}
			if mode == "retry after B" {
				exec("DROP TRIGGER reject_first_reply")
			}
			close(f.lines)
			waitForRoundSettled(t, db, turn.RoundID)
			if ids, err := db.PendingTurnReplyIDs(ctx); err != nil || len(ids) != 0 {
				t.Fatalf("Claude steps entered single-reply recovery: %v %v", ids, err)
			}
			service.resumeTurnReplies(ctx)
			turns, err := db.ListTurns(ctx, task.ID)
			if err != nil || len(turns) == 0 {
				t.Fatal("missing turns", err)
			}
			if mode == "duration" {
				summary, err := db.TaskUsage(ctx, task.ID)
				if err != nil || summary.Total != 21 || len(summary.ByModel) != 2 || summary.ByModel[1].Total != 3 || summary.ModelTPS != 10 || summary.Estimated {
					t.Fatalf("settled replay usage=%+v, err=%v", summary, err)
				}
				synced, err := db.SyncTurns(ctx, task.ID)
				if err != nil || len(synced) != 1 || synced[0].Usage["model_active_ms"] != float64(2100) || synced[0].Usage["tool_wait_ms"] != float64(0) {
					t.Fatalf("missing turn timing in sync projection, err=%v", err)
				}
			}
			want := []string{"A 原文"}
			runs, usage, replies := 1, 1, 1
			status := domain.TurnSucceeded
			if answered {
				usage++
				want = append(want, "B 原文")
			}
			if live && !answered {
				runs, replies, status = 2, 0, domain.TurnFailed
				want = append(want, "next turn")
			}
			if mode == "stale then failure" && !strings.Contains(turns[0].Error, "later failure") {
				t.Errorf("failure detail=%q", turns[0].Error)
			}
			if persistent {
				status, replies = domain.TurnFailed, 0
				if !strings.Contains(turns[0].Result, "A 原文") || answered && !strings.Contains(turns[0].Result, "B 原文") || !strings.Contains(turns[0].Error, "persist") {
					t.Errorf("missing failure or original body: status=%s error=%q result=%q", turns[0].Status, turns[0].Error, turns[0].Result)
				}
				want = nil
			}
			var observed string
			if err := raw.QueryRowContext(ctx, `SELECT coalesce(group_concat(body), '') FROM observed_answer`).Scan(&observed); err != nil {
				t.Fatal(err)
			}
			expected := ""
			if answered && !persistent {
				expected = "B 原文"
			}
			if observed != expected {
				t.Errorf("follow-up processed by %q, want %q", observed, expected)
			}
			if int(f.calls.Load()) != runs || len(turns) != runs || turns[0].Status != status {
				t.Errorf("status=%s calls=%d turns=%d want %s/%d", turns[0].Status, f.calls.Load(), len(turns), status, runs)
			}
			if len(turns) == 2 && (turns[1].Attempt != 1 || turns[1].InboxBatchID == turns[0].InboxBatchID || !strings.Contains(turns[1].PromptSnapshot, "follow-up")) {
				t.Error("repeated original batch")
			}
			events, err := db.EventsAfter(ctx, "task", task.ID, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			var usages, published, finals, updates int
			for _, e := range events {
				if e.Data["turn_id"] != turn.ID {
					continue
				}
				switch e.Type {
				case "agent_usage":
					usages++
				case "agent_reply":
					published++
				case "agent_message":
					if e.Data["final"] == true {
						finals++
					}
					if e.Data["intermediate"] == true {
						updates++
					}
				}
			}
			if usages != usage || finals != usage || published != replies || updates != usage-1 {
				t.Errorf("usage=%d finals=%d published=%d updates=%d", usages, finals, published, updates)
			}
			var sources int
			if err := raw.QueryRowContext(ctx, `SELECT count(*) FROM channel_source_events
				WHERE turn_id=? AND event_type IN ('agent_reply','agent_message_update')`, turn.ID).Scan(&sources); err != nil || sources != replies+usage-1 {
				t.Errorf("channel sources=%d, want %d, err=%v", sources, replies+usage-1, err)
			}
			checkClaudeHistory(t, db, task.ID, want...)
			page, err := db.OwnerConversationPageForAgent(ctx, task.ID, "main", 0, 0, 100, []string{"update"})
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range page.Items {
				if item.Kind == "agent_message_update" && item.Summary == "A 原文" {
					t.Error("first reply duplicated in updates")
				}
			}
		})
	}
}
