package app

import (
	"database/sql"
	"database/sql/driver"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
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
		for _, fault := range []string{"normal", "source", "outbox"} {
			t.Run(kind+"/"+fault, func(t *testing.T) {
				f, ex, task, db := projectionFixture(t, host)
				projectionFaults.Store(0)
				if fault != "normal" {
					table, filter := "channel_source_events", "NEW.event_type='"+kind+"' AND NEW.task_id='channel-gap'"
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
