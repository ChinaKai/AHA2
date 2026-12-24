package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type steeringFixture struct {
	database *Store
	task     domain.Task
	round    domain.TaskRound
	main     domain.Turn
}

func newSteeringFixture(t *testing.T) steeringFixture {
	t.Helper()
	database, err := Open(t.Context(), filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	task, round, main := liveInboxTestTurn(t, database)
	f := steeringFixture{database: database, task: task, round: round, main: main}
	for _, agentID := range []string{"sub-001", "sub-002"} {
		if _, err := database.UpsertTaskAgent(t.Context(), domain.TaskAgent{
			TaskID: task.ID, AgentID: agentID, Role: "sub", Status: "idle",
			RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f steeringFixture) sub(t *testing.T, agentID string, status domain.TurnStatus) domain.Turn {
	t.Helper()
	turn, err := f.database.CreateAgentTurn(t.Context(), domain.Turn{
		ID: domain.NewID("turn"), TaskID: f.task.ID, RoundID: f.round.ID, AgentID: agentID,
		InputMessageID: f.main.InputMessageID, Status: status, Attempt: 1, Required: true,
		RuntimeConfigSnapshotID: f.task.RuntimeConfigSnapshotID, InboxBatchID: domain.NewID("batch"),
		QueuedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

func (f steeringFixture) send(t *testing.T, agentID, content string) (domain.AgentInboxItem, error) {
	t.Helper()
	item, _, err := f.database.EnqueueMainSteering(t.Context(), MainSteering{
		TaskID: f.task.ID, RoundID: f.round.ID, ParentTurnID: f.main.ID,
		TargetAgentID: agentID, Content: content, CreatedAt: time.Now().UTC(),
	})
	return item, err
}

func (f steeringFixture) mustSend(t *testing.T, agentID, content string) string {
	t.Helper()
	item, err := f.send(t, agentID, content)
	if err != nil {
		t.Fatal(err)
	}
	return item.ID
}

func (f steeringFixture) status(t *testing.T, id string) string {
	t.Helper()
	var status string
	if err := f.database.db.QueryRowContext(t.Context(), `SELECT status FROM agent_inbox WHERE id=?`, id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

func (f steeringFixture) claim(t *testing.T, turn domain.Turn) []domain.AgentInboxItem {
	t.Helper()
	items, err := f.database.ClaimOwnerInboxForLiveInjection(t.Context(), f.task.ID, turn.AgentID, f.round.ID, turn.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func (f steeringFixture) finish(t *testing.T, turn domain.Turn, status domain.TurnStatus) {
	t.Helper()
	from := turn.Status
	turn.Status, turn.FinishedAt = status, time.Now().UTC()
	if err := f.database.UpdateTurn(t.Context(), turn, from); err != nil {
		t.Fatal(err)
	}
}

func (f steeringFixture) ack(t *testing.T, turn domain.Turn, id string, delivered bool) {
	t.Helper()
	if _, err := f.database.AckLiveInboxForTurn(t.Context(), f.task.ID, turn.AgentID, turn.ID, []string{id}, delivered, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
}

func (f steeringFixture) requireNothingSchedulable(t *testing.T) {
	t.Helper()
	pending, err := f.database.PendingAgentInbox(t.Context(), f.task.ID, "sub-001")
	if err != nil || len(pending) != 0 {
		t.Fatalf("steering left schedulable input: %#v err=%v", pending, err)
	}
}

func TestMainSteeringReachesOnlyItsOpenTurn(t *testing.T) {
	t.Parallel()
	for _, status := range []domain.TurnStatus{domain.TurnQueued, domain.TurnPreparing, domain.TurnStarting, domain.TurnRunning} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			f := newSteeringFixture(t)
			turn := f.sub(t, "sub-001", status)
			other := f.sub(t, "sub-002", domain.TurnRunning)
			// Main may steer one sub-agent several times from the same Turn.
			first := f.mustSend(t, "sub-001", "first correction")
			second := f.mustSend(t, "sub-001", "second correction")

			snapshot, err := f.database.AgentLiveInboxSnapshot(t.Context(), f.task.ID, "sub-001")
			if err != nil || snapshot.TurnStatus != string(status) || snapshot.Count != 2 ||
				snapshot.Items[0].SourceKind != domain.MainSteeringSourceKind || snapshot.Items[0].Preview != "first correction" {
				t.Fatalf("sub snapshot = %+v, %v", snapshot, err)
			}
			wantReason := ""
			if status == domain.TurnQueued || status == domain.TurnPreparing {
				wantReason = "turn_not_ready"
			}
			if snapshot.Items[0].DeferReason != wantReason {
				t.Fatalf("defer reason = %q, want %q", snapshot.Items[0].DeferReason, wantReason)
			}
			for _, agentID := range []string{"main", "sub-002"} {
				view, err := f.database.AgentLiveInboxSnapshot(t.Context(), f.task.ID, agentID)
				if err != nil || view.Count != 0 {
					t.Fatalf("%s sees another Agent's inbox: %+v, %v", agentID, view, err)
				}
			}
			if items := f.claim(t, other); len(items) != 0 {
				t.Fatalf("another sub claimed the steering: %#v", items)
			}
			if wantReason != "" {
				if items := f.claim(t, turn); len(items) != 0 {
					t.Fatalf("a Turn that is not running claimed: %#v", items)
				}
				next := turn
				next.Status = domain.TurnStarting
				if status == domain.TurnQueued {
					preparing := turn
					preparing.Status = domain.TurnPreparing
					if err := f.database.UpdateTurn(t.Context(), preparing, turn.Status); err != nil {
						t.Fatal(err)
					}
					turn = preparing
				}
				if err := f.database.UpdateTurn(t.Context(), next, turn.Status); err != nil {
					t.Fatal(err)
				}
				turn = next
			}
			items := f.claim(t, turn)
			if len(items) != 2 || items[0].ID != first || items[1].ID != second {
				t.Fatalf("claim = %#v", items)
			}
			f.ack(t, turn, first, true)
			f.ack(t, turn, second, true)
			if err := f.database.MarkLiveInboxProcessedForTurn(t.Context(), turn.ID, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			if f.status(t, first) != "processed" || f.status(t, second) != "processed" {
				t.Fatalf("delivered steering = %s, %s", f.status(t, first), f.status(t, second))
			}
		})
	}
}

func TestMainSteeringInboxWaitDeliversToSub(t *testing.T) {
	t.Parallel()
	f := newSteeringFixture(t)
	turn := f.sub(t, "sub-001", domain.TurnRunning)
	id := f.mustSend(t, "sub-001", "through inbox_wait")
	items, err := f.database.ClaimOwnerInboxForTurn(t.Context(), f.task.ID, "sub-001", f.round.ID, turn.ID, 0, 20)
	if err != nil || len(items) != 1 || items[0].ID != id || f.status(t, id) != "delivered_in_turn" {
		t.Fatalf("inbox_wait = %#v, %v (%s)", items, err, f.status(t, id))
	}
}

func TestMainSteeringRefusedWithoutAnOpenTurn(t *testing.T) {
	t.Parallel()
	f := newSteeringFixture(t)
	refuse := func(name, agentID string, want error) {
		t.Helper()
		if _, err := f.send(t, agentID, name); !errors.Is(err, want) {
			t.Fatalf("%s: err = %v, want %v", name, err, want)
		}
	}
	refuse("never dispatched", "sub-001", ErrSteeringTurnInactive)
	refuse("unknown agent", "sub-009", ErrSteeringAgentUnknown)
	refuse("main itself", "main", ErrSteeringAgentUnknown)
	turn := f.sub(t, "sub-001", domain.TurnRunning)
	finalizing := turn
	finalizing.BackendFinishedAt = time.Now().UTC()
	if err := f.database.UpdateTurn(t.Context(), finalizing, turn.Status); err != nil {
		t.Fatal(err)
	}
	refuse("finalizing", "sub-001", ErrSteeringTurnFinalizing)
	f.finish(t, finalizing, domain.TurnSucceeded)
	refuse("finished", "sub-001", ErrSteeringTurnInactive)

	var rows int
	if err := f.database.db.QueryRowContext(t.Context(), `SELECT
		(SELECT COUNT(*) FROM agent_inbox WHERE source_kind=?1)+(SELECT COUNT(*) FROM conversation_items WHERE route_kind=?1)`,
		domain.MainSteeringSourceKind).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("a refused message left %d rows, err=%v", rows, err)
	}
	// The sender must be an open Main Turn too.
	f.sub(t, "sub-002", domain.TurnRunning)
	f.finish(t, f.main, domain.TurnSucceeded)
	refuse("parent finished", "sub-002", ErrRoundTerminal)
}

func TestMainSteeringNeverOutlivesItsTurn(t *testing.T) {
	t.Parallel()
	for _, status := range []domain.TurnStatus{domain.TurnSucceeded, domain.TurnFailed, domain.TurnInterrupted, domain.TurnBlocked} {
		t.Run("pending when "+string(status), func(t *testing.T) {
			t.Parallel()
			f := newSteeringFixture(t)
			turn := f.sub(t, "sub-001", domain.TurnRunning)
			id := f.mustSend(t, "sub-001", "never read")
			f.finish(t, turn, status)
			if got := f.status(t, id); got != "cancelled" {
				t.Fatalf("status = %s", got)
			}
			f.requireNothingSchedulable(t)
		})
	}
	t.Run("unconfirmed claim is cancelled by the requeue", func(t *testing.T) {
		t.Parallel()
		f := newSteeringFixture(t)
		turn := f.sub(t, "sub-001", domain.TurnRunning)
		id := f.mustSend(t, "sub-001", "claimed")
		f.claim(t, turn)
		f.finish(t, turn, domain.TurnFailed)
		if got := f.status(t, id); got != "claimed_in_turn" {
			t.Fatalf("status before requeue = %s", got)
		}
		if count, err := f.database.RequeueClaimedInboxForTurn(t.Context(), turn.ID); err != nil || count != 0 {
			t.Fatalf("requeued %d, err=%v", count, err)
		}
		if got := f.status(t, id); got != "cancelled" {
			t.Fatalf("status = %s", got)
		}
		f.requireNothingSchedulable(t)
	})
	t.Run("a late positive ack still wins", func(t *testing.T) {
		t.Parallel()
		f := newSteeringFixture(t)
		turn := f.sub(t, "sub-001", domain.TurnRunning)
		id := f.mustSend(t, "sub-001", "claimed")
		f.claim(t, turn)
		f.finish(t, turn, domain.TurnSucceeded)
		f.ack(t, turn, id, true)
		if got := f.status(t, id); got != "delivered_in_turn" {
			t.Fatalf("status = %s", got)
		}
	})
	t.Run("rollback depends on the Turn", func(t *testing.T) {
		t.Parallel()
		f := newSteeringFixture(t)
		turn := f.sub(t, "sub-001", domain.TurnRunning)
		id := f.mustSend(t, "sub-001", "claimed")
		f.claim(t, turn)
		f.ack(t, turn, id, false)
		if got := f.status(t, id); got != "pending" || len(f.claim(t, turn)) != 1 {
			t.Fatalf("open Turn rollback = %s", got)
		}
		f.finish(t, turn, domain.TurnFailed)
		f.ack(t, turn, id, false)
		if got := f.status(t, id); got != "cancelled" {
			t.Fatalf("finished Turn rollback = %s", got)
		}
		f.requireNothingSchedulable(t)
	})
	t.Run("restart recovery", func(t *testing.T) {
		t.Parallel()
		f := newSteeringFixture(t)
		crashed := f.sub(t, "sub-002", domain.TurnRunning)
		orphanClaim := f.mustSend(t, "sub-002", "claimed by a Turn that ended before its sweep")
		f.claim(t, crashed)
		f.finish(t, crashed, domain.TurnSucceeded)
		turn := f.sub(t, "sub-001", domain.TurnRunning)
		claimed := f.mustSend(t, "sub-001", "claimed")
		f.claim(t, turn)
		pending := f.mustSend(t, "sub-001", "pending")
		if _, err := f.database.RecoverInterrupted(t.Context(), time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{orphanClaim, claimed, pending} {
			if got := f.status(t, id); got != "cancelled" {
				t.Fatalf("%s status = %s", id, got)
			}
		}
		f.requireNothingSchedulable(t)
	})
	t.Run("scheduler guard", func(t *testing.T) {
		t.Parallel()
		f := newSteeringFixture(t)
		turn := f.sub(t, "sub-001", domain.TurnRunning)
		id := f.mustSend(t, "sub-001", "bound")
		cancel := func() {
			t.Helper()
			if err := f.database.CancelOrphanSteering(t.Context(), f.task.ID, "sub-001", time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
		}
		cancel()
		if got := f.status(t, id); got != "pending" {
			t.Fatalf("an open Turn lost its steering: %s", got)
		}
		// A row left behind by a write path that skipped the terminal sweep.
		if _, err := f.database.db.ExecContext(t.Context(), `UPDATE turns SET status='failed' WHERE id=?`, turn.ID); err != nil {
			t.Fatal(err)
		}
		cancel()
		if got := f.status(t, id); got != "cancelled" {
			t.Fatalf("orphan status = %s", got)
		}
	})
}

func TestMainSteeringFollowsAutomaticRetry(t *testing.T) {
	t.Parallel()
	f := newSteeringFixture(t)
	turn := f.sub(t, "sub-001", domain.TurnRunning)
	missed := f.mustSend(t, "sub-001", "missed by the first attempt")
	f.finish(t, turn, domain.TurnFailed)
	retry := turn
	retry.ID, retry.ParentTurnID, retry.Attempt, retry.Status = domain.NewID("turn"), turn.ID, 2, domain.TurnRunning
	retry, err := f.database.CreateAgentTurn(t.Context(), retry)
	if err != nil {
		t.Fatal(err)
	}
	items := f.claim(t, retry)
	if len(items) != 1 || items[0].ID != missed {
		t.Fatalf("retry claim = %#v", items)
	}
	f.finish(t, retry, domain.TurnSucceeded)
	if _, err := f.database.RequeueClaimedInboxForTurn(t.Context(), retry.ID); err != nil {
		t.Fatal(err)
	}
	note, err := f.database.UndeliveredSteeringNote(t.Context(), retry, "result")
	if err != nil || !strings.HasPrefix(note, "result\n\n[AHA] Not delivered") || !strings.Contains(note, "- missed by the first attempt") {
		t.Fatalf("note = %q, %v", note, err)
	}
	// The first attempt no longer owns the message.
	if note, err := f.database.UndeliveredSteeringNote(t.Context(), turn, "result"); err != nil || note != "result" {
		t.Fatalf("first attempt note = %q, %v", note, err)
	}
}
