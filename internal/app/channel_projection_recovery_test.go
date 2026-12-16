package app

import (
	"database/sql"
	"database/sql/driver"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	"modernc.org/sqlite"
)

// A counter in the failing transaction would roll back with the insert.
// Only this sequential test installs triggers calling the function.
var projectionFaults atomic.Int64

func init() {
	sqlite.MustRegisterScalarFunction("count_projection_fault", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
		return projectionFaults.Add(1), nil
	})
}

func projectionFixture(t *testing.T, host bool) (*petDeskFixture, *petWorkTestExecutor, domain.Task, *sql.DB) {
	t.Helper()
	f, ex := newPetWorkPollFixture(t)
	task := f.task("channel-gap", domain.TaskWaitingUser, time.Hour)
	hostID := task.ID
	if !host {
		hostID = f.task("dm-host", domain.TaskWaitingUser, time.Hour).ID
	}
	testRoundChannelReceipt(t, f, hostID)
	raw := petWorkRaw(t, f)
	replySQL(t, raw, `UPDATE channel_instances SET config_json='{"notify_task_status":1}' WHERE id='inst';
        UPDATE channel_conversations SET external_chat_id='synthetic-dm' WHERE id='conv'`)
	if err := f.database.EnsureConversationHostSubscription(f.ctx, "inst", "conv", hostID, f.now); err != nil {
		t.Fatal(err)
	}
	if err := f.database.EnsureOwnerGlobalSubscription(f.ctx, "inst", "conv", f.now); err != nil {
		t.Fatal(err)
	}
	return f, ex, task, raw
}

// Stand in for the plugin. Count calls, not unique IDs: a duplicate must fail.
func receiveProjection(t *testing.T, f *petDeskFixture, turn domain.Turn, host bool) (int, int) {
	t.Helper()
	now := f.now.Add(24 * time.Hour)
	replies, updates := 0, 0
	for range 6 {
		deliveries, err := f.database.ClaimChannelDeliveries(f.ctx, "inst", 10, now, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if len(deliveries) == 0 {
			return replies, updates
		}
		for _, d := range deliveries {
			p := d.SemanticPayload
			if d.ConversationID != "conv" || d.Target["receive_id"] != "synthetic-dm" || p["task_id"] != turn.TaskID || p["round_id"] != turn.RoundID {
				t.Fatalf("unexpected target: %+v payload=%v", d.Target, p)
			}
			switch {
			case host && p["text"] == "testing":
				updates++
			case host && p["text"] == "synthetic reply" && p["turn_id"] == turn.ID:
				replies++
			case !host && p["status"] == "waiting_user" && p["task_title"] == "title channel-gap" && p["text"] == nil:
				replies++
			default:
				t.Fatalf("unexpected delivery: %v", p)
			}
			if err := f.database.AckChannelDelivery(f.ctx, "inst", d.ID, d.LeaseID, "accepted-"+d.ID, "", nil, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Fatal("receiver did not drain")
	return 0, 0
}

func TestChannelProjectionRecovery(t *testing.T) {
	for _, kind := range []string{"agent_reply", "waiting_user"} {
		host := kind == "agent_reply"
		for _, fault := range []string{"normal", "source", "outbox", "web-event"} {
			t.Run(kind+"/"+fault, func(t *testing.T) {
				f, ex, task, db := projectionFixture(t, host)
				projectionFaults.Store(0)
				if fault != "normal" {
					table, filter := "channel_source_events", "NEW.event_type='"+kind+"' AND NEW.task_id='channel-gap'"
					if fault == "web-event" {
						eventType := "round_completed"
						if host {
							eventType = "agent_reply"
						}
						table, filter = "events", "NEW.aggregate_id='channel-gap' AND NEW.type='"+eventType+"'"
					}
					if fault == "outbox" {
						table, filter = "channel_delivery_outbox", "EXISTS(SELECT 1 FROM channel_source_events WHERE sequence=NEW.source_event_sequence AND event_type='"+kind+"' AND task_id='channel-gap')"
					}
					replySQL(t, db, "CREATE TRIGGER deny_projection BEFORE INSERT ON "+table+" WHEN "+filter+
						" BEGIN SELECT count_projection_fault(); SELECT RAISE(ABORT,'denied projection'); END")
				}
				before, _ := ex.requestHistory()
				ex.next.Store(&petWorkTestReply{text: "synthetic reply"})
				turn, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, task.ID, "main", "synthetic request", nil)
				if err != nil {
					t.Fatal(err)
				}
				waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
				if err := f.service.Shutdown(f.ctx); err != nil {
					t.Fatal(err)
				}
				if fault != "normal" {
					if projectionFaults.Load() == 0 {
						t.Fatal("fault not reached")
					}
					pending, err := f.database.PendingChannelProjectionIDs(f.ctx)
					want := 1
					if fault == "web-event" {
						want = 0
					}
					if err != nil || len(pending) != want {
						t.Fatalf("pending before restart=%v want %d err=%v", pending, want, err)
					}
					replySQL(t, db, "DROP TRIGGER deny_projection")
				}
				db.Close()
				received, updates := 0, 0
				for pass := 1; pass <= 2; pass++ {
					restartRoundService(t, f, ex)
					checkRoundSettled(t, f, task.ID, domain.TaskWaitingUser, 1)
					got, err := f.database.Turn(f.ctx, turn.ID)
					if err != nil || got.Status != domain.TurnSucceeded || got.Result != "synthetic reply" {
						t.Fatalf("turn=%s result=%q err=%v", got.Status, got.Result, err)
					}
					round, err := f.database.Round(f.ctx, turn.RoundID)
					if err != nil || round.Status != domain.RoundCompleted {
						t.Fatalf("round=%s err=%v", round.Status, err)
					}
					n, u := receiveProjection(t, f, turn, host)
					received += n
					updates += u
					db = petWorkRaw(t, f)
					var sources, queued, accepted int
					sub, wantUpdates := "owner_global", 0
					if host {
						sub, wantUpdates = "conversation_host", 1
					}
					err = db.QueryRow(`SELECT count(DISTINCT e.id),count(d.id),count(d.id) FILTER(WHERE d.state='delivered' AND d.attempts=1 AND s.kind=?)
                        FROM channel_source_events e LEFT JOIN channel_delivery_outbox d ON d.source_event_sequence=e.sequence
                        LEFT JOIN channel_subscriptions s ON s.id=d.subscription_id
                        WHERE e.task_id=? AND e.round_id=? AND e.event_type=?`, sub, task.ID, turn.RoundID, kind).Scan(&sources, &queued, &accepted)
					if err != nil {
						t.Fatal(err)
					}
					db.Close()
					after, _ := ex.requestHistory()
					t.Logf("restart=%d hits=%d executions=%d source=%d queue=%d accepted=%d received=%d updates=%d", pass, projectionFaults.Load(), len(after)-len(before), sources, queued, accepted, received, updates)
					if len(after)-len(before) != 1 || sources != 1 || queued != 1 || accepted != 1 || received != 1 || updates != wantUpdates {
						t.Error("lost, repeated or misrouted notification")
					}
				}
			})
		}
	}
}

// Commit each business write and close the database without invoking its
// publisher. No failed projection, error handler or timer seeds the retry.
func TestChannelProjectionAfterCommit(t *testing.T) {
	for _, kind := range []string{"agent_reply", "waiting_user"} {
		t.Run(kind, func(t *testing.T) {
			host := kind == "agent_reply"
			f, ex, task, db := projectionFixture(t, host)
			before, _ := ex.requestHistory()
			message := domain.Message{ID: "request", TaskID: task.ID, Role: "user", Sender: "owner", Content: "synthetic request", CreatedAt: f.now}
			round, input, _, err := f.database.EnqueueOwnerMessage(f.ctx, message, "main", nil)
			if err != nil {
				t.Fatal(err)
			}
			turn, _, err := f.database.ClaimInboxAndCreateTurn(f.ctx, domain.Turn{ID: "turn", TaskID: task.ID, RoundID: round.ID, InputMessageID: message.ID, AgentID: "main",
				InboxBatchID: "batch", RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, Attempt: 1, Status: domain.TurnRunning, QueuedAt: f.now, StartedAt: f.now}, []domain.AgentInboxItem{input}, nil)
			if err != nil {
				t.Fatal(err)
			}
			ex.next.Store(&petWorkTestReply{text: "synthetic reply"})
			result, err := ex.Execute(f.ctx, ExecutionRequest{Turn: turn, Task: task, Prompt: message.Content}, func(ExecutionEvent) {})
			if err != nil {
				t.Fatal(err)
			}
			session := domain.BackendSession{ID: "session", TaskID: task.ID, AgentID: "main", WorkspaceID: task.WorkspaceID, Backend: "codex", ModelID: f.model.ID, ProviderSession: result.ProviderSessionID, Status: "active"}
			turn.BackendSessionID, turn.Status, turn.Result, turn.FinishedAt = session.ID, domain.TurnSucceeded, result.Reply, f.now
			if err := f.database.FinishTurnWithReply(f.ctx, turn, domain.TurnRunning, session, false, &store.TurnReplyIntent{}); err != nil {
				t.Fatal(err)
			}
			_, p := f.service.taskEvent(task.ID, "conversation", "", "agent_reply", map[string]any{"agent_id": "main", "turn_id": turn.ID, "round_id": round.ID, "text": turn.Result})
			item, err := f.database.FinalizeLiveTurnReply(f.ctx, turn.ID, p)
			if err != nil || item.Category != "chat" {
				t.Fatalf("chat=%s err=%v", item.Category, err)
			}
			if !host {
				if err := f.database.ProjectPendingChannel(f.ctx, p.Source.ID); err != nil {
					t.Fatal(err)
				}
				closed, main, err := f.service.closeRoundLocked(f.ctx, task.ID, round.ID, false)
				if err != nil || main == nil || closed.Status != domain.RoundCompleted {
					t.Fatalf("close=%s err=%v", closed.Status, err)
				}
				_, p = f.service.taskEvent(task.ID, "round", round.ID, "round_completed", map[string]any{"round_id": round.ID})
				if applied, err := f.database.FinishRoundStatusWithChannel(f.ctx, closed, *main, false, store.TaskStatusSourceDefault, p); err != nil || !applied {
					t.Fatalf("status applied=%v err=%v", applied, err)
				}
			}
			ids, err := f.database.PendingChannelProjectionIDs(f.ctx)
			if err != nil || len(ids) != 1 || ids[0] != p.Source.ID {
				t.Fatalf("committed snapshot=%v %v", ids, err)
			}
			var n int
			if err := db.QueryRow(`SELECT count(*) FROM channel_source_events WHERE id=?`, p.Source.ID).Scan(&n); err != nil || n != 0 {
				t.Fatal("source already submitted", err)
			}
			db.Close()
			total := 0
			for range 2 {
				restartRoundService(t, f, ex)
				checkRoundSettled(t, f, task.ID, domain.TaskWaitingUser, 1)
				n, updates := receiveProjection(t, f, turn, host)
				total += n
				after, _ := ex.requestHistory()
				if total != 1 || updates != 0 || len(after)-len(before) != 1 {
					t.Fatalf("received=%d updates=%d executions=%d", total, updates, len(after)-len(before))
				}
			}
		})
	}
}

func TestChannelProjectionOnlineRetry(t *testing.T) {
	f, ex, task, db := projectionFixture(t, false)
	projectionFaults.Store(0)
	replySQL(t, db, `CREATE TRIGGER deny_status BEFORE INSERT ON channel_source_events
		WHEN NEW.task_id='channel-gap' AND NEW.event_type='waiting_user'
		BEGIN SELECT count_projection_fault(); SELECT RAISE(ABORT,'blocked status'); END`)
	before, _ := ex.requestHistory()
	ex.next.Store(&petWorkTestReply{text: "synthetic reply"})
	turn, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, task.ID, "main", "synthetic request", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitRoundReceipt(t, "blocked status", func() bool { return projectionFaults.Load() != 0 })
	replySQL(t, db, "DROP TRIGGER deny_status")
	waitRoundReceipt(t, "online retry", func() bool {
		ids, err := f.database.PendingChannelProjectionIDs(f.ctx)
		return err == nil && len(ids) == 0
	})
	after, _ := ex.requestHistory()
	if n, u := receiveProjection(t, f, turn, false); n != 1 || u != 0 || len(after)-len(before) != 1 {
		t.Fatalf("received=%d updates=%d executions=%d", n, u, len(after)-len(before))
	}
}

// Let the first publisher exhaust its real timers. A later publication is
// the only online trigger left. No ResumePending until after the assertion.
func TestChannelProjectionAfterRetryExhaustion(t *testing.T) {
	f, ex, task, db := projectionFixture(t, true)
	other := f.task("other-host", domain.TaskWaitingUser, time.Hour)
	if err := f.database.CreateChannelConversation(f.ctx, domain.ChannelConversation{
		ID: "second", InstanceID: "inst", EndpointID: "end", ScopeKeyVersion: 1, ScopeKey: "second",
		HostTaskID: other.ID, ExternalChatID: "other-dm", Status: "active", CreatedAt: f.now, UpdatedAt: f.now,
	}, domain.ChannelSession{ID: "second-session", Generation: 1, Mode: "assistant", Status: "active", StartedAt: f.now}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.EnsureConversationHostSubscription(f.ctx, "inst", "second", other.ID, f.now); err != nil {
		t.Fatal(err)
	}
	before, _ := ex.requestHistory()
	emit := func(taskID, text string) {
		f.service.emit(f.ctx, taskID, "turn", "turn-"+text, "agent_progress", map[string]any{
			"agent_id": "main", "turn_id": "turn-" + text, "round_id": "round-" + text, "message": text,
		})
	}
	pending := func() int {
		t.Helper()
		ids, err := f.database.PendingChannelProjectionIDs(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(ids)
	}
	receive := func(conversation, address, text string, sequence int64) {
		t.Helper()
		now := f.now.Add(time.Hour)
		rows, err := f.database.ClaimChannelDeliveries(f.ctx, "inst", 10, now, time.Minute)
		if err != nil || len(rows) != 1 {
			t.Fatalf("claim %s: got %d, err=%v", text, len(rows), err)
		}
		d := rows[0]
		if d.ConversationID != conversation || d.Target["receive_id"] != address || d.SemanticPayload["text"] != text || d.StreamSequence != sequence || d.Attempts != 1 {
			t.Fatalf("claim %s: unexpected conversation, payload, order or attempts: %+v", text, d)
		}
		if err := f.database.AckChannelDelivery(f.ctx, "inst", d.ID, d.LeaseID, "accepted-"+text, "", nil, now); err != nil {
			t.Fatal(err)
		}
	}
	projectionFaults.Store(0)
	replySQL(t, db, `CREATE TRIGGER deny_first BEFORE INSERT ON channel_source_events
		WHEN NEW.task_id='channel-gap' AND json_extract(NEW.semantic_payload_json,'$.text')='p1'
		BEGIN SELECT count_projection_fault(); SELECT RAISE(ABORT,'blocked p1'); END`)
	emit(task.ID, "p1")
	emit(other.ID, "independent")
	receive("second", "other-dm", "independent", 1)
	waitRoundReceipt(t, "last p1 retry", func() bool { return projectionFaults.Load() >= 4 })
	replySQL(t, db, "DROP TRIGGER deny_first")
	emit(other.ID, "unrelated")
	receive("second", "other-dm", "unrelated", 2)
	if n := pending(); n != 1 || projectionFaults.Load() != 4 {
		t.Fatalf("pending=%d faults=%d", n, projectionFaults.Load())
	}

	emit(task.ID, "p2")
	deadline := time.Now().Add(8 * time.Second)
	for pending() != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	var sources, queued int
	if err := db.QueryRow(`SELECT count(DISTINCT e.id),count(d.id) FROM channel_source_events e
		LEFT JOIN channel_delivery_outbox d ON d.source_event_sequence=e.sequence WHERE e.task_id=?`, task.ID).Scan(&sources, &queued); err != nil {
		t.Fatal(err)
	}
	t.Logf("before restart: faults=%d pending=%d sources=%d queued=%d independent ACKs=2", projectionFaults.Load(), pending(), sources, queued)
	if n := pending(); n != 0 || sources != 2 || queued != 2 {
		t.Fatalf("same conversation stranded: pending=%d sources=%d queued=%d", n, sources, queued)
	}
	db.Close()
	receive("conv", "synthetic-dm", "p1", 1)
	receive("conv", "synthetic-dm", "p2", 2)
	for range 2 {
		restartRoundService(t, f, ex)
	}
	if rows, err := f.database.ClaimChannelDeliveries(f.ctx, "inst", 10, f.now.Add(2*time.Hour), time.Minute); err != nil || len(rows) != 0 {
		t.Fatalf("extra delivery: %d %v", len(rows), err)
	}
	after, _ := ex.requestHistory()
	if len(after) != len(before) || pending() != 0 {
		t.Fatal("unexpected execution or pending work")
	}
}
