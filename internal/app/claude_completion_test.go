package app

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

// Run the production adapter and service against a controlled stream. The
// first process cannot return until the test has read the live SQLite view.
type claudeCompletionFixture struct {
	mode    string
	calls   atomic.Int32
	arrived chan struct{}
	release chan struct{}
}

func (f *claudeCompletionFixture) Execute(ctx context.Context, req ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	if f.calls.Add(1) != 1 {
		return ExecutionResult{Reply: "next turn", ProviderSessionID: "session"}, nil
	}
	adapter := backend.Claude{
		LivePoll: 5 * time.Millisecond, LiveReplayGrace: 100 * time.Millisecond,
		IdleTimeout: 800 * time.Millisecond, ExitGrace: 80 * time.Millisecond,
	}
	result, err := adapter.Execute(ctx, backend.Request{Runner: f, Prompt: req.Prompt, LiveInbox: req.LiveInbox}, func(event backend.Event) {
		emit(ExecutionEvent{Type: event.Type, Data: event.Data})
	})
	return ExecutionResult{Reply: result.Reply, ProviderSessionID: result.ProviderSessionID, ExitCode: result.ExitCode}, err
}

func (*claudeCompletionFixture) StreamsInput() bool { return true }

func (f *claudeCompletionFixture) Run(ctx context.Context, cmd workspace.Command, line workspace.LineHandler) (workspace.Result, error) {
	var queued struct{ UUID string }
	switch f.mode {
	case "queued", "drop", "failure", "unanswered":
		select {
		case raw := <-cmd.Input:
			if json.Unmarshal([]byte(raw), &queued) != nil || queued.UUID == "" || !strings.Contains(raw, "follow-up") {
				return workspace.Result{}, fmt.Errorf("bad live input")
			}
		case <-ctx.Done():
			return workspace.Result{}, ctx.Err()
		}
	}
	const first = `{"type":"result","subtype":"success","uuid":"r1","result":"original answer","session_id":"session","usage":{"output_tokens":42}}`
	line(`{"type":"assistant","message":{"content":[{"type":"text","text":"original answer"}]}}`)
	line(first)
	if f.mode != "single" {
		line(`{"type":"assistant","message":{"content":[{"type":"text","text":"original answer"}]}}`)
		line(first)
	}
	close(f.arrived)
	select {
	case <-f.release:
	case <-ctx.Done():
		return workspace.Result{ProcessTreeStopped: true}, ctx.Err()
	}
	if queued.UUID != "" && f.mode != "drop" {
		replay := fmt.Sprintf(`{"type":"user","isReplay":true,"uuid":%q}`, queued.UUID)
		line(replay)
		line(replay)
		line(first)
		switch f.mode {
		case "failure":
			line(`{"type":"result","subtype":"error_during_execution","errors":["later failure"]}`)
			return workspace.Result{}, nil
		case "unanswered":
			return workspace.Result{}, nil
		case "queued":
			line(`{"type":"result","subtype":"success","uuid":"r2","result":"live answer","session_id":"session"}`)
		}
	}
	<-ctx.Done()
	return workspace.Result{ProcessTreeStopped: f.mode != "unconfirmed"}, ctx.Err()
}

func checkClaudeHistory(t *testing.T, db *store.Store, taskID string, expected ...string) {
	t.Helper()
	page, err := db.OwnerConversationPageForAgent(t.Context(), taskID, "main", 0, 0, 100, []string{"chat"})
	if err != nil {
		t.Fatal(err)
	}
	var chat, messages []string
	for _, item := range page.Items {
		if item.Kind == "agent_message" {
			if item.Category != "chat" || item.AgentID != "main" || item.FromAgentID != "main" || item.TurnID == "" || item.RoundID == "" {
				t.Fatalf("reply provenance: %+v", item)
			}
			chat = append(chat, item.Summary)
		}
	}
	rows, err := db.ListMessages(t.Context(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range rows {
		if m.Role == "assistant" {
			messages = append(messages, m.Content)
		}
	}
	if !slices.Equal(chat, expected) || !slices.Equal(messages, expected) {
		t.Fatalf("chat=%q messages=%q want=%q", chat, messages, expected)
	}
}

func TestClaudeCompletionPersistsBeforeExit(t *testing.T) {
	for _, mode := range []string{"hung", "unconfirmed", "late", "drop", "queued", "failure", "unanswered", "interrupt", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := &claudeCompletionFixture{mode: mode, arrived: make(chan struct{}), release: make(chan struct{})}
			service, db, task := newLiveInboxTask(t, "claude", f)
			turn, err := service.SubmitMessage(ctx, task.ID, "initial request")
			if err != nil {
				t.Fatal(err)
			}
			submit := func() {
				t.Helper()
				if _, err := service.SubmitMessage(ctx, task.ID, "follow-up"); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "queued", "drop", "failure", "unanswered":
				submit()
			}
			select {
			case <-f.arrived:
			case <-time.After(5 * time.Second):
				t.Fatal("no protocol result")
			}
			checkClaudeHistory(t, db, task.ID, "original answer")
			running, err := db.Turn(ctx, turn.ID)
			if err != nil || running.Status != domain.TurnRunning || service.activitySnapshot(running).Phase != domain.ActivityFinalizing {
				t.Fatalf("before exit: status=%s phase=%s err=%v", running.Status, service.activitySnapshot(running).Phase, err)
			}
			switch mode {
			case "late":
				submit()
			case "interrupt":
				if err := service.InterruptTurn(ctx, turn.ID); err != nil {
					t.Fatal(err)
				}
			case "shutdown":
				if err := service.Shutdown(ctx); err != nil {
					t.Fatal(err)
				}
				if recovered, err := db.RecoverInterrupted(ctx, time.Now().UTC()); err != nil || recovered.Turns != 1 || recovered.RequeuedInboxItems != 0 {
					t.Fatalf("answered input replayed on restart: %+v err=%v", recovered, err)
				}
			}
			close(f.release)
			waitForRoundSettled(t, db, turn.RoundID)
			want := []string{"original answer"}
			status, wantRuns, firstResult := domain.TurnSucceeded, 1, "original answer"
			switch mode {
			case "queued":
				firstResult = "live answer"
				want = append(want, firstResult)
			case "failure", "unanswered":
				status = domain.TurnFailed
				fallthrough
			case "late", "drop":
				want = append(want, "next turn")
				wantRuns = 2
			case "interrupt", "shutdown":
				status = domain.TurnInterrupted
			}
			turns, err := db.ListTurns(ctx, task.ID)
			if err != nil || len(turns) != wantRuns || int(f.calls.Load()) != wantRuns {
				t.Fatalf("turns=%d calls=%d err=%v", len(turns), f.calls.Load(), err)
			}
			first := turns[0]
			if first.Status != status || first.Attempt != 1 || first.Result != firstResult || usageValue(first.Usage["output_tokens"]) != 42 {
				t.Fatalf("first status=%s attempt=%d result=%q usage=%v err=%s", first.Status, first.Attempt, first.Result, first.Usage, first.Error)
			}
			if mode == "failure" && !strings.Contains(first.Error, "later failure") {
				t.Fatalf("lost failure detail: %s", first.Error)
			}
			if wantRuns == 2 && (turns[1].Attempt != 1 || turns[1].InboxBatchID == turns[0].InboxBatchID || !strings.Contains(turns[1].PromptSnapshot, "follow-up")) {
				t.Fatal("expected only a new batch for the unanswered input")
			}
			if status != domain.TurnInterrupted {
				sessions, err := db.ListBackendSessionsForAgent(ctx, task.ID, "main")
				if err != nil || len(sessions) == 0 || sessions[0].ProviderSession != "session" || sessions[0].ID != turns[0].BackendSessionID {
					t.Fatalf("missing provider session: %v", err)
				}
				if mode == "unconfirmed" && sessions[0].Status != "superseded" {
					t.Fatal("an unconfirmed writer's transcript is still reusable")
				}
			}
			checkClaudeHistory(t, db, task.ID, want...)
			all, err := db.OwnerConversationPageForAgent(ctx, task.ID, "main", 0, 0, 100, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range all.Items {
				if item.Kind == "agent_message_update" && item.Summary == "original answer" {
					t.Fatal("duplicate reply in updates")
				}
			}
			events, err := db.EventsAfter(ctx, "task", task.ID, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			replies, cleanups := 0, 0
			for _, event := range events {
				if event.Data["turn_id"] != turn.ID {
					continue
				}
				switch event.Type {
				case "agent_idle_timeout", "agent_stalled", "agent_turn_retrying":
					t.Fatalf("unexpected %s after success", event.Type)
				case "agent_reply":
					replies++
				case "claude_exit_grace_expired":
					cleanups++
					if event.Data["process_tree_stopped"] != (mode != "unconfirmed") {
						t.Fatal("incorrect cleanup diagnostic")
					}
				}
			}
			if (status == domain.TurnSucceeded && cleanups != 1) || (status != domain.TurnSucceeded && cleanups != 0) {
				t.Fatalf("cleanups=%d", cleanups)
			}
			if status == domain.TurnSucceeded && wantRuns == 1 {
				if replies != 1 {
					t.Fatalf("agent_reply count=%d", replies)
				}
			} else if replies != 0 {
				t.Fatal("unexpected channel publication")
			}
		})
	}
}

// A single successful result followed only by silence used to lose the
// answer, record model_silence and start a second attempt on the same input.
func TestClaudeCompletionDoesNotRetryAnsweredBatch(t *testing.T) {
	f := &claudeCompletionFixture{mode: "single", arrived: make(chan struct{}), release: make(chan struct{})}
	close(f.release)
	service, db, task := newLiveInboxTask(t, "claude", f)
	turn, err := service.SubmitMessage(t.Context(), task.ID, "initial request")
	if err != nil {
		t.Fatal(err)
	}
	waitForRoundSettled(t, db, turn.RoundID)
	first, err := db.Turn(t.Context(), turn.ID)
	if err != nil || first.Status != domain.TurnSucceeded || first.Result != "original answer" || f.calls.Load() != 1 {
		t.Fatalf("first status=%s reason=%s result=%q executions=%d err=%v", first.Status, first.WaitingReason, first.Result, f.calls.Load(), err)
	}
	checkClaudeHistory(t, db, task.ID, "original answer")
}
