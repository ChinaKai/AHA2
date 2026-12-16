package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func completePendingTestSeed(t *testing.T, database *Store, taskStatus domain.TaskStatus, roundStatus domain.RoundStatus, turnStatus domain.TurnStatus) (domain.Task, domain.TaskRound, domain.Turn) {
	t.Helper()
	ctx := context.Background()
	task, round, turn := liveInboxTestTurn(t, database)
	now := time.Now().UTC()
	if turnStatus != domain.TurnRunning {
		turn.Status = turnStatus
		turn.FinishedAt = now
		if err := database.UpdateTurn(ctx, turn, domain.TurnRunning); err != nil {
			t.Fatal(err)
		}
	}
	if roundStatus != domain.RoundRunning {
		round.Status = roundStatus
		if roundStatus.Terminal() {
			round.FinishedAt = now
		}
		if err := database.UpdateRound(ctx, round, domain.RoundRunning); err != nil {
			t.Fatal(err)
		}
	}
	if taskStatus != domain.TaskActive {
		completedAt := ""
		if taskStatus == domain.TaskFailed {
			completedAt = timeString(now)
		}
		if err := database.UpdateTaskStatus(ctx, task.ID, domain.TaskActive, taskStatus, timeString(now), completedAt); err != nil {
			t.Fatal(err)
		}
	}
	reloaded, err := database.Task(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return reloaded, round, turn
}

func assertInboxRowStatus(t *testing.T, database *Store, inboxID, want string) {
	t.Helper()
	var got string
	if err := database.db.QueryRowContext(context.Background(), `SELECT status FROM agent_inbox WHERE id=?`, inboxID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("inbox %s status=%q, want %q", inboxID, got, want)
	}
}

func TestCompleteTaskRefusesPendingAndLiveClaimInOpenRound(t *testing.T) {
	cases := []struct {
		name        string
		roundStatus domain.RoundStatus
		turnStatus  domain.TurnStatus
		sourceKind  string
		inboxStatus string
		deliver     bool
		payloadJSON string
		wantErr     error
	}{
		{name: "pending-in-running-round", roundStatus: domain.RoundRunning, turnStatus: domain.TurnSucceeded, sourceKind: "owner_message", inboxStatus: "pending", wantErr: ErrPendingInbox},
		{name: "pending-in-waiting-round", roundStatus: domain.RoundWaiting, turnStatus: domain.TurnSucceeded, sourceKind: "owner_message", inboxStatus: "pending", wantErr: ErrPendingInbox},
		{name: "pending-collaboration-in-running-round", roundStatus: domain.RoundRunning, turnStatus: domain.TurnSucceeded, sourceKind: "agent_result", inboxStatus: inboxPendingCollaboration, wantErr: ErrPendingInbox},
		{name: "claimed-in-turn-open-round", roundStatus: domain.RoundRunning, turnStatus: domain.TurnSucceeded, sourceKind: "owner_message", inboxStatus: "claimed_in_turn", deliver: true, wantErr: ErrPendingInbox},
		{name: "claimed-in-turn-pet-wake-empty-object", roundStatus: domain.RoundRunning, turnStatus: domain.TurnSucceeded, sourceKind: "pet_wake", inboxStatus: "claimed_in_turn", deliver: true, payloadJSON: `{}`, wantErr: ErrPendingInbox},
		{name: "claimed-in-turn-pet-wake-task-status", roundStatus: domain.RoundRunning, turnStatus: domain.TurnSucceeded, sourceKind: "pet_wake", inboxStatus: "claimed_in_turn", deliver: true, payloadJSON: `{"wake_kind":"task_status"}`, wantErr: ErrPendingInbox},
		{name: "claimed-in-turn-pet-wake-cancel-zero", roundStatus: domain.RoundRunning, turnStatus: domain.TurnSucceeded, sourceKind: "pet_wake", inboxStatus: "claimed_in_turn", deliver: true, payloadJSON: `{"cancel_on_rollback":0}`, wantErr: ErrPendingInbox},
		{name: "claimed-in-turn-pet-wake-empty-string-payload", roundStatus: domain.RoundRunning, turnStatus: domain.TurnSucceeded, sourceKind: "pet_wake", inboxStatus: "claimed_in_turn", deliver: true, payloadJSON: ``, wantErr: ErrPendingInbox},
		{name: "claimed-in-turn-pet-wake-invalid-json-payload", roundStatus: domain.RoundRunning, turnStatus: domain.TurnSucceeded, sourceKind: "pet_wake", inboxStatus: "claimed_in_turn", deliver: true, payloadJSON: `not-json`, wantErr: ErrPendingInbox},
		{name: "delivered-agent-result-open-round", roundStatus: domain.RoundRunning, turnStatus: domain.TurnSucceeded, sourceKind: "agent_result", inboxStatus: "delivered_in_turn", deliver: true, wantErr: ErrPendingInbox},
		{name: "active-turn-still-reports-active-turn", roundStatus: domain.RoundRunning, turnStatus: domain.TurnRunning, sourceKind: "owner_message", inboxStatus: "pending", wantErr: ErrActiveTurn},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			database := openCurrentSchemaTestStore(t, ctx)
			task, round, turn := completePendingTestSeed(t, database, domain.TaskActive, tc.roundStatus, tc.turnStatus)
			inboxID := insertLiveInboxItemWithSource(t, database, task, round.ID, "owner", tc.sourceKind, tc.inboxStatus, "queued work")
			if tc.deliver {
				if _, err := database.db.ExecContext(ctx, `UPDATE agent_inbox SET delivered_turn_id=? WHERE id=?`, turn.ID, inboxID); err != nil {
					t.Fatal(err)
				}
			}
			if tc.payloadJSON != "" || tc.name == "claimed-in-turn-pet-wake-empty-string-payload" {
				if _, err := database.db.ExecContext(ctx, `UPDATE agent_inbox SET payload_json=? WHERE id=?`, tc.payloadJSON, inboxID); err != nil {
					t.Fatal(err)
				}
			}
			decision := &domain.TaskReviewDecision{
				ReviewDecision: "skipped", ReviewReason: "must not leak on refusal",
				ReviewDecidedBy: "pet", ReviewDecidedAt: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC),
			}
			err := database.CompleteTaskWithReviewDecision(ctx, task.ID, domain.TaskActive, "2026-12-16T09:00:00Z", decision)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("CompleteTaskWithReviewDecision err=%v, want %v", err, tc.wantErr)
			}
			reloaded, err := database.Task(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if reloaded.Status != domain.TaskActive || reloaded.ReviewDecision != "" {
				t.Fatalf("refused completion mutated task: status=%s decision=%q", reloaded.Status, reloaded.ReviewDecision)
			}
			assertInboxRowStatus(t, database, inboxID, tc.inboxStatus)
		})
	}
}

func TestCompleteTaskAllowsRetiredAndClosedRoundInbox(t *testing.T) {
	cases := []struct {
		name        string
		taskStatus  domain.TaskStatus
		roundStatus domain.RoundStatus
		sourceKind  string
		inboxStatus string
		deliver     bool
		payloadJSON string
	}{
		{name: "waiting-user-processed", taskStatus: domain.TaskWaitingUser, roundStatus: domain.RoundCompleted, sourceKind: "owner_message", inboxStatus: "processed"},
		{name: "failed-task-processed", taskStatus: domain.TaskFailed, roundStatus: domain.RoundFailed, sourceKind: "owner_message", inboxStatus: "processed"},
		{name: "cancelled-inbox-open-round", taskStatus: domain.TaskWaitingUser, roundStatus: domain.RoundRunning, sourceKind: "owner_message", inboxStatus: "cancelled"},
		{name: "d3-claimed-after-terminal-turn", taskStatus: domain.TaskWaitingUser, roundStatus: domain.RoundCompleted, sourceKind: "owner_message", inboxStatus: "claimed"},
		{name: "confirmed-owner-live-delivery", taskStatus: domain.TaskActive, roundStatus: domain.RoundRunning, sourceKind: "owner_message", inboxStatus: "delivered_in_turn", deliver: true},
		{name: "cancelled-pet-wake-live-claim", taskStatus: domain.TaskActive, roundStatus: domain.RoundRunning, sourceKind: "pet_wake", inboxStatus: "claimed_in_turn", deliver: true, payloadJSON: `{"cancel_on_rollback":1}`},
		{name: "pending-leftover-completed-round", taskStatus: domain.TaskWaitingUser, roundStatus: domain.RoundCompleted, sourceKind: "owner_message", inboxStatus: "pending"},
		{name: "pending-leftover-failed-round", taskStatus: domain.TaskFailed, roundStatus: domain.RoundFailed, sourceKind: "owner_message", inboxStatus: "pending"},
		{name: "pending-leftover-interrupted-round", taskStatus: domain.TaskWaitingUser, roundStatus: domain.RoundInterrupted, sourceKind: "owner_message", inboxStatus: "pending"},
		{name: "pending-collaboration-completed-round", taskStatus: domain.TaskWaitingUser, roundStatus: domain.RoundCompleted, sourceKind: "agent_result", inboxStatus: inboxPendingCollaboration},
		{name: "pending-collaboration-interrupted-round", taskStatus: domain.TaskWaitingUser, roundStatus: domain.RoundInterrupted, sourceKind: "agent_result", inboxStatus: inboxPendingCollaboration},
		{name: "claimed-in-turn-interrupted-round", taskStatus: domain.TaskWaitingUser, roundStatus: domain.RoundInterrupted, sourceKind: "owner_message", inboxStatus: "claimed_in_turn", deliver: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			database := openCurrentSchemaTestStore(t, ctx)
			task, round, turn := completePendingTestSeed(t, database, tc.taskStatus, tc.roundStatus, domain.TurnSucceeded)
			inboxID := insertLiveInboxItemWithSource(t, database, task, round.ID, "owner", tc.sourceKind, tc.inboxStatus, "retired or leftover")
			if tc.deliver {
				if _, err := database.db.ExecContext(ctx, `UPDATE agent_inbox SET delivered_turn_id=? WHERE id=?`, turn.ID, inboxID); err != nil {
					t.Fatal(err)
				}
			}
			if tc.payloadJSON != "" {
				if _, err := database.db.ExecContext(ctx, `UPDATE agent_inbox SET payload_json=? WHERE id=?`, tc.payloadJSON, inboxID); err != nil {
					t.Fatal(err)
				}
			}
			// A pending row on a different Task must not block this Task either.
			otherTask, otherRound, _ := completePendingTestSeed(t, database, domain.TaskActive, domain.RoundRunning, domain.TurnSucceeded)
			insertLiveInboxItem(t, database, otherTask, otherRound, "other task queued input")

			if err := database.CompleteTaskWithReviewDecision(ctx, task.ID, tc.taskStatus, "2026-12-16T09:05:00Z", nil); err != nil {
				t.Fatalf("CompleteTaskWithReviewDecision failed: %v", err)
			}
			reloaded, err := database.Task(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if reloaded.Status != domain.TaskCompleted {
				t.Fatalf("task status=%s, want completed", reloaded.Status)
			}
			// Completion must never silently cancel or delete inbox rows.
			assertInboxRowStatus(t, database, inboxID, tc.inboxStatus)
		})
	}
}

// A new pending inbox row is inserted inside an uncommitted write transaction
// while the Task is already active with no active Turn. Completion must decide
// after that transaction commits: a check-then-write split would observe zero
// pending rows before commit and then mark the Task completed anyway.
func TestCompleteTaskDecidesAfterAConcurrentPendingInboxInsert(t *testing.T) {
	ctx := context.Background()
	database := openCurrentSchemaTestStore(t, ctx)
	task, round, _ := completePendingTestSeed(t, database, domain.TaskActive, domain.RoundRunning, domain.TurnSucceeded)

	tx, err := database.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	now := "2026-12-16T09:10:00Z"
	inboxID := domain.NewID("inbox")
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO agent_inbox(
			id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,
			message_id,content,payload_json,status,batch_id,created_at,claimed_at,processed_at
		) VALUES(?,?,?,?,?,'owner_message','','','concurrent input','{}','pending','',?,'','')`,
		inboxID, task.ID, round.ID, "main", "owner", now,
	); err != nil {
		t.Fatal(err)
	}

	decision := &domain.TaskReviewDecision{
		ReviewDecision: "skipped", ReviewReason: "must not win against concurrent enqueue",
		ReviewDecidedBy: "pet", ReviewDecidedAt: time.Date(2026, 12, 16, 9, 10, 0, 0, time.UTC),
	}
	done := make(chan error, 1)
	go func() {
		done <- database.CompleteTaskWithReviewDecision(ctx, task.ID, domain.TaskActive, now, decision)
	}()

	select {
	case err := <-done:
		t.Fatalf("completion finished while the enqueue write transaction was still open: err=%v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrPendingInbox) {
			t.Fatalf("completion err=%v after concurrent enqueue committed, want ErrPendingInbox", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("completion did not finish after commit")
	}

	reloaded, err := database.Task(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Status != domain.TaskActive || reloaded.ReviewDecision != "" {
		t.Fatalf("task mutated after refused completion: status=%s decision=%q", reloaded.Status, reloaded.ReviewDecision)
	}
	assertInboxRowStatus(t, database, inboxID, "pending")
}

func TestCompleteTaskPendingGuardQueryPlanUsesIndexes(t *testing.T) {
	ctx := context.Background()
	database := openCurrentSchemaTestStore(t, ctx)
	query := `
		UPDATE tasks SET status=?,updated_at=?,completed_at=?,preparation_interrupted=0,preparation_failed=0,review_decision_json='{}'
		WHERE id=? AND status=?
		  AND NOT EXISTS (
			SELECT 1 FROM turns
			WHERE turns.task_id=? AND turns.status IN ('queued','preparing','starting','running','waiting')
		  )
		  AND NOT (` + runnablePendingInboxSQL + `)`
	plan := strings.Join(explainQueryPlan(t, database, query,
		domain.TaskCompleted, "2026-12-16T09:15:00Z", "2026-12-16T09:15:00Z",
		"task-plan", domain.TaskActive, "task-plan", "task-plan", "task-plan", "task-plan",
	), "\n")
	t.Logf("complete task guard plan:\n%s", plan)
	if strings.Contains(plan, "SCAN ") {
		t.Fatalf("complete task guard fell back to a table scan:\n%s", plan)
	}
	for _, want := range []string{
		"idx_agent_inbox_pending_task (task_id=?)",
		"idx_agent_inbox_pending (task_id=? AND target_agent_id=? AND status=?)",
		"idx_rounds_task (task_id=?)",
		"idx_turns_round (round_id=?)",
	} {
		if !strings.Contains(plan, want) {
			t.Fatalf("complete task guard plan missing %q:\n%s", want, plan)
		}
	}
	if !strings.Contains(plan, "idx_agent_inbox_injected (delivered_turn_id=?)") &&
		!strings.Contains(plan, "idx_agent_inbox_live_delivery (delivered_turn_id=?)") {
		t.Fatalf("complete task guard plan missing delivered_turn_id index:\n%s", plan)
	}
}
