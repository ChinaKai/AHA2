package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestLiveCollaborationAndBatchWaitShareDelivery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	task, round, parent := liveInboxTestTurn(t, database)
	agentID := "sub-001"
	if _, err := database.UpsertTaskAgent(ctx, domain.TaskAgent{
		TaskID: task.ID, AgentID: agentID, Role: "sub", Status: "idle",
		RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	var firstSequence int64
	var previous int64
	var inboxCursor int64
	for _, kind := range []string{"agent_result", "agent_error"} {
		batch := domain.CollaborationBatch{
			ID: domain.NewID("batch"), TaskID: task.ID, RoundID: round.ID, ParentTurnID: parent.ID,
			CreatedAt: now, UpdatedAt: now,
		}
		item := domain.AgentInboxItem{
			ID: domain.NewID("inbox"), TaskID: task.ID, RoundID: round.ID, TargetAgentID: agentID,
			SourceAgentID: "main", SourceKind: "assignment", SourceTurnID: parent.ID, Content: "review",
			Payload: map[string]any{"collaboration_batch_id": batch.ID}, CreatedAt: now,
		}
		accepted, duplicates, err := database.EnqueueCollaborationBatch(ctx, batch, []PreparedCollaborationAssignment{{
			Item: item, PreviousAssignmentSeq: previous,
		}})
		if err != nil || len(accepted) != 1 || len(duplicates) != 0 {
			t.Fatalf("dispatch: accepted=%v duplicate=%v err=%v", accepted, duplicates, err)
		}
		child := domain.Turn{
			ID: domain.NewID("turn"), TaskID: task.ID, RoundID: round.ID, AgentID: agentID,
			ParentTurnID: parent.ID, Status: domain.TurnSucceeded, Attempt: 1, Required: true,
			InputMessageID: parent.InputMessageID,
			InboxBatchID:   domain.NewID("turn_inbox"), QueuedAt: now, FinishedAt: now,
			RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, Result: "reviewed",
		}
		if kind == "agent_error" {
			child.Status, child.Result, child.Error = domain.TurnFailed, "", "failed to review"
		}
		if _, _, err := database.ClaimInboxAndCreateTurn(ctx, child, []domain.AgentInboxItem{item}, nil); err != nil {
			t.Fatal(err)
		}
		if id, inserted, err := database.RecordCollaborationResult(ctx, child, string(child.Status), "outcome"); err != nil || !inserted || id != batch.ID {
			t.Fatalf("record outcome: batch=%q inserted=%t err=%v", id, inserted, err)
		}
		if _, inserted, err := database.RecordCollaborationResult(ctx, child, string(child.Status), "duplicate"); err != nil || inserted {
			t.Fatalf("repeated outcome: inserted=%t err=%v", inserted, err)
		}
		sequence, blocked, err := database.AgentAssignmentStateForTurn(ctx, task.ID, agentID, parent.ID)
		if err != nil || !blocked || sequence <= previous {
			t.Fatalf("gate before claim: sequence=%d previous=%d blocked=%t err=%v", sequence, previous, blocked, err)
		}
		preview, err := database.AgentLiveInboxSnapshot(ctx, task.ID, "main")
		if err != nil || len(preview.Items) != 1 || preview.Items[0].SourceKind != kind || preview.Items[0].DeferReason != "" {
			t.Fatalf("preview: %#v err=%v", preview, err)
		}
		pending, err := database.PendingAgentInbox(ctx, task.ID, "main")
		if err != nil || len(pending) != 0 {
			t.Fatalf("live-eligible batch outcome reached the normal queue: %#v err=%v", pending, err)
		}
		auto, err := database.ClaimOwnerInboxForLiveInjection(ctx, task.ID, "main", round.ID, parent.ID, 20)
		if err != nil || len(auto) != 0 {
			t.Fatalf("automatic injection claimed a batch outcome: %#v err=%v", auto, err)
		}

		// Both entry points race for the same result under BEGIN IMMEDIATE.
		type claim struct {
			count int
			seq   int64
			err   error
		}
		claims := make(chan claim, 2)
		go func() {
			items, err := database.ClaimOwnerInboxForTurn(ctx, task.ID, "main", round.ID, parent.ID, inboxCursor, 20)
			result := claim{count: len(items), err: err}
			if len(items) == 1 {
				result.seq = items[0].Sequence
			}
			claims <- result
		}()
		go func() {
			progress, err := database.ClaimCollaborationProgress(ctx, batch, parent.ID, 0, now)
			claims <- claim{count: len(progress.Results), err: err}
		}()
		first, second := <-claims, <-claims
		if first.err != nil || second.err != nil || first.count+second.count != 1 {
			t.Fatalf("competing claims: %#v and %#v", first, second)
		}
		if claimed := max(first.seq, second.seq); claimed > 0 {
			if _, blocked, err := database.AgentAssignmentStateForTurn(ctx, task.ID, agentID, parent.ID); err != nil || !blocked {
				t.Fatalf("gate before live confirmation: blocked=%t err=%v", blocked, err)
			}
			inboxCursor = claimed
			if items, err := database.ClaimOwnerInboxForTurn(ctx, task.ID, "main", round.ID, parent.ID, inboxCursor, 20); err != nil || len(items) != 0 {
				t.Fatalf("confirm live outcome: items=%#v err=%v", items, err)
			}
		}
		previous, blocked, err = database.AgentAssignmentStateForTurn(ctx, task.ID, agentID, parent.ID)
		if err != nil || blocked || previous != sequence {
			t.Fatalf("gate after claim: sequence=%d blocked=%t err=%v", previous, blocked, err)
		}
		unread, err := database.UnreadCollaborationProgress(ctx, batch.ID)
		if err != nil || !unread.Complete || len(unread.Results) != 0 {
			t.Fatalf("claimed outcome still marked unread: %#v err=%v", unread, err)
		}
		if firstSequence == 0 {
			firstSequence = previous
		}
	}
	// A competing submission prepared against the first assignment stays
	// stale even though the winning second assignment has already been read.
	staleBatch := domain.CollaborationBatch{
		ID: domain.NewID("batch"), TaskID: task.ID, RoundID: round.ID, ParentTurnID: parent.ID,
		CreatedAt: now, UpdatedAt: now,
	}
	stale := domain.AgentInboxItem{
		ID: domain.NewID("inbox"), TaskID: task.ID, RoundID: round.ID, TargetAgentID: agentID,
		SourceKind: "assignment", SourceAgentID: "main", SourceTurnID: parent.ID,
		Payload: map[string]any{"collaboration_batch_id": staleBatch.ID}, CreatedAt: now,
	}
	accepted, duplicates, err := database.EnqueueCollaborationBatch(ctx, staleBatch, []PreparedCollaborationAssignment{{
		Item: stale, PreviousAssignmentSeq: firstSequence,
	}})
	if err != nil || len(accepted) != 0 || len(duplicates) != 1 {
		t.Fatalf("stale dispatch: accepted=%v duplicates=%v err=%v", accepted, duplicates, err)
	}
	batches, err := database.CollaborationBatchesForParentTurn(ctx, parent.ID)
	if err != nil || len(batches) != 2 {
		t.Fatalf("stale dispatch left a batch: batches=%#v err=%v", batches, err)
	}
}

func TestLiveCollaborationMigrationRepairsV184DuplicateOutcomes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "aha2.db")
	database, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	taskID, batchID, assignmentID, childID, _ := createCollaborationReconciliationFixture(t, database, domain.TurnSucceeded, false)
	child, err := database.Turn(ctx, childID)
	if err != nil {
		t.Fatal(err)
	}
	if _, inserted, err := database.RecordCollaborationResult(ctx, child, string(child.Status), "old batch event"); err != nil || !inserted {
		t.Fatalf("seed old event: inserted=%t err=%v", inserted, err)
	}
	result := domain.AgentInboxItem{
		ID: domain.NewID("inbox"), TaskID: taskID, RoundID: child.RoundID, TargetAgentID: "main",
		SourceAgentID: child.AgentID, SourceKind: "agent_result", SourceTurnID: child.ID,
		Content: "old routed result", Status: "processed", CreatedAt: time.Now().UTC(),
	}
	// Recreate the v184 index and batch layout with populated rows, then
	// exercise the normal store startup and migration path twice.
	for _, statement := range []string{
		`DROP INDEX idx_agent_inbox_routed_turn`,
		`DROP INDEX idx_agent_inbox_assignment_turn`,
		`DROP INDEX idx_agent_inbox_outcome_turn`,
		`ALTER TABLE collaboration_batches DROP COLUMN live_result_delivery`,
		`CREATE UNIQUE INDEX idx_agent_inbox_routed_turn
		   ON agent_inbox(task_id,target_agent_id,source_turn_id,source_kind)
		   WHERE source_turn_id<>'' AND source_kind<>'collaboration_fallback'`,
		`DELETE FROM schema_migrations WHERE version=185`,
	} {
		if _, err := database.db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	conflict := result
	conflict.ID, conflict.SourceKind = domain.NewID("inbox"), "agent_error"
	conflict.Content, conflict.Status = "contradicts the persisted succeeded Turn", "pending"
	if inserted, err := database.EnqueueAgentRoute(ctx, conflict); err != nil || !inserted {
		t.Fatalf("seed conflicting v184 outcome: inserted=%t err=%v", inserted, err)
	}
	if inserted, err := database.EnqueueAgentRoute(ctx, result); err != nil || !inserted {
		t.Fatalf("seed old result: inserted=%t err=%v", inserted, err)
	}
	for range 2 {
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
		database, err = Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
	}
	for id, expected := range map[string]string{assignmentID: "implement the interrupted assignment", result.ID: result.Content} {
		var content string
		if err := database.db.QueryRowContext(ctx, `SELECT content FROM agent_inbox WHERE id=?`, id).Scan(&content); err != nil || content != expected {
			t.Fatalf("v184 inbox row %s: content=%q err=%v", id, content, err)
		}
	}
	var outcomes, conflicts int
	if err := database.db.QueryRowContext(ctx, `
		SELECT COUNT(*),COALESCE(SUM(id=?),0) FROM agent_inbox
		WHERE source_turn_id=? AND source_kind IN ('agent_result','agent_error')`, conflict.ID, child.ID).
		Scan(&outcomes, &conflicts); err != nil || outcomes != 1 || conflicts != 0 {
		t.Fatalf("after migration: outcomes=%d conflicts=%d err=%v", outcomes, conflicts, err)
	}
	progress, err := database.CollaborationProgress(ctx, batchID, 0)
	if err != nil || len(progress.Results) != 1 || progress.Results[0].Content != "old batch event" {
		t.Fatalf("v184 event: %#v err=%v", progress, err)
	}
	result.ID, result.SourceKind = domain.NewID("inbox"), "agent_error"
	if inserted, err := database.EnqueueAgentRoute(ctx, result); err != nil || inserted {
		t.Fatalf("second terminal outcome for the same child: inserted=%t err=%v", inserted, err)
	}
	next := domain.AgentInboxItem{
		ID: domain.NewID("inbox"), TaskID: taskID, RoundID: child.RoundID, TargetAgentID: child.AgentID,
		SourceAgentID: "main", SourceKind: "assignment", SourceTurnID: child.ParentTurnID,
		Content: "review after upgrade", CreatedAt: time.Now().UTC(),
	}
	if inserted, err := database.EnqueueAgentRoute(ctx, next); err != nil || !inserted {
		t.Fatalf("reuse after migration: inserted=%t err=%v", inserted, err)
	}
	next.ID = domain.NewID("inbox")
	if inserted, err := database.EnqueueAgentRoute(ctx, next); err != nil || inserted {
		t.Fatalf("reuse while new assignment is pending: inserted=%t err=%v", inserted, err)
	}
}
