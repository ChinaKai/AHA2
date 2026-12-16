package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func insertClaimedInboxForRecoveryTest(
	t *testing.T,
	database *Store,
	taskID, roundID, agentID, batchID, content string,
	at time.Time,
) string {
	t.Helper()
	id := domain.NewID("inbox")
	if _, err := database.db.ExecContext(context.Background(), `
		INSERT INTO agent_inbox(
			id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,
			message_id,content,payload_json,status,batch_id,created_at,claimed_at,processed_at
		) VALUES(?,?,?,?,?,'owner_message','','',?,'{}','claimed',?,?,?,'')`,
		id, taskID, roundID, agentID, "owner", content, batchID, timeString(at), timeString(at),
	); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestRecoverInterruptedMarksTerminalTurnClaimedInboxProcessed(t *testing.T) {
	for _, terminalStatus := range []domain.TurnStatus{
		domain.TurnSucceeded, domain.TurnFailed, domain.TurnInterrupted, domain.TurnBlocked,
	} {
		t.Run(string(terminalStatus), func(t *testing.T) {
			ctx := context.Background()
			database := openCurrentSchemaTestStore(t, ctx)
			task, round, turn := completePendingTestSeed(t, database, domain.TaskActive, domain.RoundRunning, terminalStatus)
			at := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

			// 1. Owned by the terminal Turn: must become processed.
			terminalInbox := insertClaimedInboxForRecoveryTest(t, database, task.ID, round.ID, "main", turn.InboxBatchID, "finished turn input", at)

			// 2. Unlinked / orphan / mismatched claimed rows: must stay claimed.
			emptyBatchInbox := insertClaimedInboxForRecoveryTest(t, database, task.ID, round.ID, "main", "", "empty batch claimed", at)
			orphanBatchInbox := insertClaimedInboxForRecoveryTest(t, database, task.ID, round.ID, "main", "batch-no-turn", "orphan batch claimed", at)
			if _, err := database.UpsertTaskAgent(ctx, domain.TaskAgent{
				TaskID: task.ID, AgentID: "worker", Role: "worker", Status: "idle", Title: "worker",
				RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, CreatedAt: at, UpdatedAt: at,
			}); err != nil {
				t.Fatal(err)
			}
			wrongAgentInbox := insertClaimedInboxForRecoveryTest(t, database, task.ID, round.ID, "worker", turn.InboxBatchID, "other agent same batch id", at)
			otherTask, otherRound, otherTurn := completePendingTestSeed(t, database, domain.TaskActive, domain.RoundRunning, domain.TurnSucceeded)
			if _, err := database.db.ExecContext(ctx, `UPDATE turns SET inbox_batch_id=? WHERE id=?`, domain.NewID("inbox_batch"), otherTurn.ID); err != nil {
				t.Fatal(err)
			}
			wrongTaskInbox := insertClaimedInboxForRecoveryTest(t, database, otherTask.ID, otherRound.ID, "main", turn.InboxBatchID, "other task same batch id", at)
			// Another Round in the same Task sharing the same batch_id must not match
			// the terminal Turn in round.ID.
			otherRoundInSameTask := domain.TaskRound{
				ID: domain.NewID("round"), TaskID: task.ID, Sequence: 2,
				InputMessageID: turn.InputMessageID, Status: domain.RoundCompleted, CreatedAt: at, StartedAt: at, FinishedAt: at,
			}
			if _, err := database.db.ExecContext(ctx, `
				INSERT INTO task_rounds(id,task_id,sequence,input_message_id,status,created_at,started_at,finished_at)
				VALUES(?,?,?,?,?,?,?,?)`,
				otherRoundInSameTask.ID, otherRoundInSameTask.TaskID, otherRoundInSameTask.Sequence,
				otherRoundInSameTask.InputMessageID, otherRoundInSameTask.Status, timeString(at), timeString(at), timeString(at),
			); err != nil {
				t.Fatal(err)
			}
			wrongRoundInbox := insertClaimedInboxForRecoveryTest(t, database, task.ID, otherRoundInSameTask.ID, "main", turn.InboxBatchID, "other round same batch id", at)

			// 3. Active Turn in another Task (with its own batch ID): must be requeued to pending, not marked processed.
			activeTask, activeRound, activeTurn := completePendingTestSeed(t, database, domain.TaskActive, domain.RoundRunning, domain.TurnRunning)
			activeBatchID := domain.NewID("inbox_batch")
			if _, err := database.db.ExecContext(ctx, `UPDATE turns SET inbox_batch_id=? WHERE id=?`, activeBatchID, activeTurn.ID); err != nil {
				t.Fatal(err)
			}
			activeInbox := insertClaimedInboxForRecoveryTest(t, database, activeTask.ID, activeRound.ID, "main", activeBatchID, "active turn input", at)

			// 4. Same batch sharing a prior failed attempt and an active retry Turn:
			// recovery must interrupt the retry and requeue the claimed row to pending,
			// never mark it processed via the earlier failed attempt.
			retryTask, retryRound, failedAttempt := completePendingTestSeed(t, database, domain.TaskActive, domain.RoundRunning, domain.TurnFailed)
			retryBatchID := domain.NewID("inbox_batch")
			if _, err := database.db.ExecContext(ctx, `UPDATE turns SET inbox_batch_id=? WHERE id=?`, retryBatchID, failedAttempt.ID); err != nil {
				t.Fatal(err)
			}
			retryTurn := failedAttempt
			retryTurn.ID = domain.NewID("turn")
			retryTurn.ParentTurnID = failedAttempt.ID
			retryTurn.InboxBatchID = retryBatchID
			retryTurn.Attempt = 2
			retryTurn.Status = domain.TurnRunning
			retryTurn.FinishedAt = time.Time{}
			if _, err := database.CreateAgentTurn(ctx, retryTurn); err != nil {
				t.Fatal(err)
			}
			retryInbox := insertClaimedInboxForRecoveryTest(t, database, retryTask.ID, retryRound.ID, "main", retryBatchID, "retried turn input", at)

			recoverAt := at.Add(time.Minute)
			recovered, err := database.RecoverInterrupted(ctx, recoverAt)
			if err != nil {
				t.Fatal(err)
			}
			if recovered.Turns != 2 || recovered.RequeuedInboxItems != 2 {
				t.Fatalf("RecoverInterrupted=%+v, want Turns=2 RequeuedInboxItems=2", recovered)
			}

			var status, processedAt string
			if err := database.db.QueryRowContext(ctx, `SELECT status,processed_at FROM agent_inbox WHERE id=?`, terminalInbox).Scan(&status, &processedAt); err != nil {
				t.Fatal(err)
			}
			if status != "processed" || processedAt != timeString(recoverAt) {
				t.Fatalf("terminal claimed inbox status=%q processed_at=%q, want processed at %s", status, processedAt, timeString(recoverAt))
			}

			for name, id := range map[string]string{
				"empty-batch": emptyBatchInbox,
				"orphan":      orphanBatchInbox,
				"wrong-agent": wrongAgentInbox,
				"wrong-task":  wrongTaskInbox,
				"wrong-round": wrongRoundInbox,
			} {
				assertInboxRowStatus(t, database, id, "claimed")
				_ = name
			}
			assertInboxRowStatus(t, database, activeInbox, "pending")
			assertInboxRowStatus(t, database, retryInbox, "pending")

			// Repeating RecoverInterrupted must be idempotent and keep processed_at intact.
			recoveredAgain, err := database.RecoverInterrupted(ctx, recoverAt.Add(time.Minute))
			if err != nil || recoveredAgain.Turns != 0 || recoveredAgain.RequeuedInboxItems != 0 {
				t.Fatalf("second RecoverInterrupted=%+v err=%v", recoveredAgain, err)
			}
			if err := database.db.QueryRowContext(ctx, `SELECT status,processed_at FROM agent_inbox WHERE id=?`, terminalInbox).Scan(&status, &processedAt); err != nil {
				t.Fatal(err)
			}
			if status != "processed" || processedAt != timeString(recoverAt) {
				t.Fatalf("second recovery mutated terminal inbox: status=%q processed_at=%q", status, processedAt)
			}
		})
	}
}

func TestRecoverTerminalClaimedInboxQueryPlanUsesIndexes(t *testing.T) {
	ctx := context.Background()
	database := openCurrentSchemaTestStore(t, ctx)
	plan := strings.Join(explainQueryPlan(t, database, recoverTerminalClaimedInboxSQL, "2026-12-16T10:00:00Z"), "\n")
	t.Logf("recover terminal claimed inbox plan:\n%s", plan)
	if strings.Contains(plan, "SCAN ") {
		t.Fatalf("recover terminal claimed inbox fell back to a table scan:\n%s", plan)
	}
	for _, want := range []string{
		"idx_agent_inbox_batch (batch_id>?)",
		"idx_turns_one_active_agent (round_id=? AND agent_id=?)",
	} {
		if !strings.Contains(plan, want) {
			t.Fatalf("recover terminal claimed inbox plan missing %q:\n%s", want, plan)
		}
	}
	if !strings.Contains(plan, "idx_turns_agent (task_id=? AND agent_id=?)") &&
		!strings.Contains(plan, "idx_turns_round (round_id=?)") {
		t.Fatalf("recover terminal claimed inbox plan missing finished turn index:\n%s", plan)
	}
}
