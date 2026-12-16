package app

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func replySQL(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.Exec(query); err != nil {
		t.Fatal(err)
	}
}

func replyCounts(t *testing.T, db *sql.DB, turnID string) (int, int, int) {
	t.Helper()
	var messages, items, sources int
	if err := db.QueryRow(`SELECT
		(SELECT count(*) FROM messages WHERE turn_id=?1 AND role='assistant'),
		(SELECT count(*) FROM conversation_items WHERE turn_id=?1 AND route_kind='turn_result'),
		(SELECT count(*) FROM channel_source_events WHERE turn_id=?1 AND event_type='agent_reply')`,
		turnID).Scan(&messages, &items, &sources); err != nil {
		t.Fatal(err)
	}
	return messages, items, sources
}

func TestOrdinaryTurnReplyRecovery(t *testing.T) {
	for _, mode := range []string{"normal", "restart", "transient", "persistent"} {
		t.Run(mode, func(t *testing.T) {
			f, ex := newPetWorkPollFixture(t)
			task := f.task("reply-gap", domain.TaskWaitingUser, time.Hour)
			db := petWorkRaw(t, f)
			if mode != "normal" {
				replySQL(t, db, `CREATE TRIGGER deny_reply BEFORE INSERT ON messages
					WHEN NEW.task_id='reply-gap' AND NEW.role='assistant'
					BEGIN SELECT RAISE(ABORT,'probe denied assistant insert'); END`)
			}
			before, _ := ex.requestHistory()
			ex.next.Store(&petWorkTestReply{text: "synthetic reply"})
			turn, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, task.ID, "main", "synthetic request", nil)
			if err != nil {
				t.Fatal(err)
			}
			waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
			if mode != "normal" {
				if m, i, n := replyCounts(t, db, turn.ID); m != 0 || i != 0 || n != 0 {
					t.Fatalf("blocked: messages=%d items=%d sources=%d", m, i, n)
				}
				if mode == "persistent" {
					db.Close()
					restartRoundService(t, f, ex)
					checkRoundSettled(t, f, task.ID, domain.TaskWaitingUser, 1)
					db = petWorkRaw(t, f)
					if m, i, n := replyCounts(t, db, turn.ID); m != 0 || i != 0 || n != 0 {
						t.Fatalf("still blocked: messages=%d items=%d sources=%d", m, i, n)
					}
				}
				if mode != "transient" {
					// No in-process retry can take credit for restart recovery.
					if err := f.service.Shutdown(f.ctx); err != nil {
						t.Fatal(err)
					}
				}
				replySQL(t, db, "DROP TRIGGER deny_reply")
				if mode == "transient" {
					waitRoundReceipt(t, "online reply retry", func() bool {
						m, i, _ := replyCounts(t, db, turn.ID)
						return m == 1 && i == 1
					})
				}
			}
			db.Close()
			wantSources := 0
			if mode == "normal" {
				wantSources = 1
			}
			var messageID, itemID string
			for pass := 0; pass < 2; pass++ {
				restartRoundService(t, f, ex)
				checkRoundSettled(t, f, task.ID, domain.TaskWaitingUser, 1)
				got, err := f.database.Turn(f.ctx, turn.ID)
				if err != nil || got.Status != domain.TurnSucceeded || got.Result != "synthetic reply" {
					t.Fatalf("turn status=%s result=%q err=%v", got.Status, got.Result, err)
				}
				db = petWorkRaw(t, f)
				m, i, n := replyCounts(t, db, turn.ID)
				after, _ := ex.requestHistory()
				t.Logf("restart %d: assistant=%d turn_result=%d executions=%d sources=%d", pass+1, m, i, len(after)-len(before), n)
				if m != 1 || i != 1 || len(after)-len(before) != 1 || n != wantSources {
					t.Fatal("missing or repeated final reply, execution or channel event")
				}
				var msg, item string
				err = db.QueryRow(`SELECT m.id,c.id FROM messages m JOIN turns t ON t.id=m.turn_id
					JOIN conversation_items c ON c.turn_id=t.id WHERE t.id=? AND t.task_id=? AND t.round_id=?
					AND m.role='assistant' AND m.sender='main' AND m.task_id=t.task_id AND m.content=t.result
					AND c.task_id=t.task_id AND c.round_id=t.round_id AND c.summary=t.result
					AND c.agent_id='main' AND c.stream_agent_id='main' AND c.from_agent_id='main' AND c.to_agent_id='main'
					AND c.route_kind='turn_result' AND c.category='chat' AND c.kind='agent_message'
					AND m.created_at=t.finished_at AND c.created_at=t.finished_at
					AND json_extract(c.payload_json,'$.attempt')=t.attempt AND json_extract(c.payload_json,'$.generation')=t.generation
					AND json_extract(c.payload_json,'$.web_only') IS NULL`, turn.ID, task.ID, turn.RoundID).Scan(&msg, &item)
				if err != nil || msg == "" || item == "" || pass > 0 && (msg != messageID || item != itemID) {
					t.Fatalf("missing, misrouted or rewritten reply: %s %s %v", msg, item, err)
				}
				messageID, itemID = msg, item
				db.Close()
			}
		})
	}
}

// Stop immediately after the real terminal transaction. No finalizer, error
// handler, retry timer or round settlement has run in this process.
func TestOrdinaryTurnReplyAfterTerminalCommit(t *testing.T) {
	for _, mode := range []string{"chat", "web_only"} {
		t.Run(mode, func(t *testing.T) {
			f, ex := newPetWorkPollFixture(t)
			task := f.task("reply-gap", domain.TaskActive, time.Hour)
			message := domain.Message{ID: "request", TaskID: task.ID, Role: "user", Sender: "owner", Content: "synthetic request", CreatedAt: f.now}
			round, input, _, err := f.database.EnqueueOwnerMessage(f.ctx, message, "main", nil)
			if err != nil {
				t.Fatal(err)
			}
			turn, _, err := f.database.ClaimInboxAndCreateTurn(f.ctx, domain.Turn{
				ID: "reply-turn", TaskID: task.ID, AgentID: "main", RoundID: round.ID,
				InputMessageID: message.ID, InboxBatchID: "batch", Status: domain.TurnRunning,
				RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, Attempt: 1, StartedAt: f.now, QueuedAt: f.now,
			}, []domain.AgentInboxItem{input}, nil)
			if err != nil {
				t.Fatal(err)
			}
			before, _ := ex.requestHistory()
			ex.next.Store(&petWorkTestReply{text: "synthetic reply"})
			result, err := ex.Execute(f.ctx, ExecutionRequest{Task: task, Turn: turn, Prompt: message.Content}, func(ExecutionEvent) {})
			if err != nil {
				t.Fatal(err)
			}
			session := domain.BackendSession{ID: "reply-session", TaskID: task.ID, AgentID: turn.AgentID,
				WorkspaceID: task.WorkspaceID, Backend: "codex", ModelID: f.model.ID, ProviderSession: result.ProviderSessionID, Status: "active"}
			turn.BackendSessionID, turn.Result, turn.FinishedAt, turn.Status = session.ID, result.Reply, f.now, domain.TurnSucceeded
			webOnly := mode == "web_only"
			if err := f.database.FinishTurnWithReply(f.ctx, turn, domain.TurnRunning, session, false, &store.TurnReplyIntent{WebOnly: webOnly}); err != nil {
				t.Fatal(err)
			}
			db := petWorkRaw(t, f)
			if m, i, n := replyCounts(t, db, turn.ID); m != 0 || i != 0 || n != 0 {
				t.Fatalf("unexpected write before finalization: %d/%d/%d", m, i, n)
			}
			db.Close()
			restartRoundService(t, f, ex)
			checkRoundSettled(t, f, task.ID, domain.TaskWaitingUser, 1)
			if got, err := f.database.Turn(f.ctx, turn.ID); err != nil || got.Status != domain.TurnSucceeded || got.Result != "synthetic reply" {
				t.Fatalf("turn status=%s result=%q err=%v", got.Status, got.Result, err)
			}
			db = petWorkRaw(t, f)
			after, _ := ex.requestHistory()
			if m, i, n := replyCounts(t, db, turn.ID); m != 1 || i != 1 || n != 0 || len(after)-len(before) != 1 {
				t.Fatalf("after interruption: %d/%d/%d executions=%d", m, i, n, len(after)-len(before))
			}
			var gotWebOnly bool
			err = db.QueryRow(`SELECT coalesce(json_extract(payload_json,'$.web_only'),0) FROM conversation_items
				WHERE turn_id=? AND route_kind='turn_result' AND category='chat' AND summary=?`, turn.ID, turn.Result).Scan(&gotWebOnly)
			if err != nil || gotWebOnly != webOnly {
				t.Fatalf("web_only=%t err=%v", gotWebOnly, err)
			}
		})
	}
}

func TestOrdinaryTurnReplyRecoveryKeepsAgentStreams(t *testing.T) {
	ex := &multiAgentExecutor{holdParentUntilFanIn: true}
	svc, database, task := newLiveInboxTask(t, "stub", ex)
	ex.service = svc
	db, err := sql.Open("sqlite", filepath.Join(database.DataDir(), "aha2.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	replySQL(t, db, `CREATE TRIGGER deny_update BEFORE INSERT ON conversation_items
		WHEN NEW.route_kind='turn_result' AND NEW.category='update'
		BEGIN SELECT RAISE(ABORT,'blocked intermediate result'); END`)
	parent, err := svc.SubmitMessage(t.Context(), task.ID, "coordinate agents")
	if err != nil {
		t.Fatal(err)
	}
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	turns, err := database.TurnsForRound(t.Context(), parent.RoundID)
	if err != nil || len(turns) != 4 {
		t.Fatalf("turns=%d err=%v", len(turns), err)
	}
	if ids, err := database.PendingTurnReplyIDs(t.Context()); err != nil || len(ids) != 3 {
		t.Fatalf("pending intermediate and two child replies=%v err=%v", ids, err)
	}
	replySQL(t, db, "DROP TRIGGER deny_update")
	for range 2 {
		if err := svc.ResumePending(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, turn := range turns {
		category, kind, sources := "update", "agent_result", 0
		if turn.AgentID == "main" && turn.ID != parent.ID {
			category, kind, sources = "chat", "agent_message", 1
		}
		if m, i, n := replyCounts(t, db, turn.ID); m != 1 || i != 1 || n != sources {
			t.Fatalf("%s: messages=%d items=%d sources=%d", turn.AgentID, m, i, n)
		}
		var valid, progress, streams int
		err := db.QueryRow(`SELECT
			count(*) FILTER(WHERE route_kind='turn_result' AND category=? AND kind=? AND summary=?
				AND stream_agent_id=? AND agent_id=? AND round_id=? AND task_id=?),
			count(*) FILTER(WHERE route_kind='agent_progress' AND kind='agent_message_update'),
			count(*) FILTER(WHERE route_kind='backend_stream')
			FROM conversation_items WHERE turn_id=?`, category, kind, turn.Result, turn.AgentID, turn.AgentID,
			parent.RoundID, task.ID, turn.ID).Scan(&valid, &progress, &streams)
		if err != nil || valid != 1 || progress != 2 || streams != 0 {
			t.Fatalf("%s: valid=%d progress=%d streams=%d err=%v", turn.AgentID, valid, progress, streams, err)
		}
	}
	ex.mu.Lock()
	defer ex.mu.Unlock()
	if len(ex.turns) != 4 {
		t.Fatalf("executed %d turns", len(ex.turns))
	}
}
