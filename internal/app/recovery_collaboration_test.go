package app

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

// A claimed assignment survives a restart as a pending Inbox item while the
// collaboration member still points at the interrupted child Turn. Startup must
// reclaim it instead of trying to create a second Turn and failing.
func TestResumePendingReclaimsInterruptedCollaborationInbox(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service, task, _, batchID, inboxID, turnsBefore := newCollaborationRecoveryFixture(
		t, true, domain.TurnInterrupted,
	)
	if err := service.ResumePending(ctx); err != nil {
		t.Fatalf("ResumePending: %v", err)
	}
	assertCollaborationInboxClosed(t, database, task.ID, "sub-001", inboxID)
	members, err := database.CollaborationMembers(ctx, batchID)
	if err != nil || len(members) != 1 {
		t.Fatalf("members=%#v err=%v", members, err)
	}
	if members[0].Status != domain.CollaborationMemberInterrupted || members[0].ChildTurnID == "" {
		t.Fatalf("member=%#v", members[0])
	}
	batch, err := database.CollaborationBatch(ctx, batchID)
	if err != nil || batch.Status != domain.CollaborationBatchComplete {
		t.Fatalf("batch=%#v err=%v", batch, err)
	}
	count, err := database.TaskTurnCount(ctx, task.ID)
	if err != nil || count != turnsBefore {
		t.Fatalf("recovery created a turn: before=%d after=%d err=%v", turnsBefore, count, err)
	}
}

// If the linked child Turn is still active, the pending item is a duplicate of
// an assignment that is already running. It must not create a second Turn.
func TestResumePendingReusesActiveCollaborationInbox(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service, task, round, batchID, inboxID, turnsBefore := newCollaborationRecoveryFixture(
		t, true, domain.TurnRunning,
	)
	if err := service.ResumePending(ctx); err != nil {
		t.Fatalf("ResumePending: %v", err)
	}
	assertCollaborationInboxClosed(t, database, task.ID, "sub-001", inboxID)
	members, err := database.CollaborationMembers(ctx, batchID)
	if err != nil || len(members) != 1 {
		t.Fatalf("members=%#v err=%v", members, err)
	}
	if members[0].Status != domain.CollaborationMemberRunning {
		t.Fatalf("member=%#v", members[0])
	}
	batch, err := database.CollaborationBatch(ctx, batchID)
	if err != nil || batch.Status != domain.CollaborationBatchPending {
		t.Fatalf("batch=%#v err=%v", batch, err)
	}
	count, err := database.TaskTurnCount(ctx, task.ID)
	if err != nil || count != turnsBefore {
		t.Fatalf("active assignment created another turn: before=%d after=%d err=%v", turnsBefore, count, err)
	}
	turns, err := database.TurnsForRound(ctx, round.ID)
	if err != nil {
		t.Fatal(err)
	}
	subTurns := 0
	for _, turn := range turns {
		if turn.AgentID == "sub-001" {
			subTurns++
		}
	}
	if subTurns != 1 {
		t.Fatalf("sub-001 turns=%d", subTurns)
	}
}

// The normal path must be untouched: an unlinked member still gets its Turn.
func TestResumePendingCreatesTurnForUnlinkedCollaborationInbox(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service, task, round, batchID, inboxID, turnsBefore := newCollaborationRecoveryFixture(
		t, false, domain.TurnQueued,
	)
	if err := service.ResumePending(ctx); err != nil {
		t.Fatalf("ResumePending: %v", err)
	}
	turn := waitForRoundAgentTurn(t, database, round.ID, "sub-001", domain.TurnSucceeded)
	assertCollaborationInboxClosed(t, database, task.ID, "sub-001", inboxID)
	members, err := database.CollaborationMembers(ctx, batchID)
	if err != nil || len(members) != 1 || members[0].ChildTurnID != turn.ID {
		t.Fatalf("members=%#v err=%v", members, err)
	}
	count, err := database.TaskTurnCount(ctx, task.ID)
	if err != nil || count != turnsBefore+1 {
		t.Fatalf("normal assignment did not create exactly one turn: before=%d after=%d err=%v", turnsBefore, count, err)
	}
}

// A restart interrupts main and its child together. The resumed main Turn is a
// new Turn, not the old batch's parent; finalize must still find and consume the
// old batch, otherwise an active resumed main Turn suppresses fallback and the
// Round stays running forever.
func TestResumePendingFinalizesInterruptedRoundCollaboration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	state := newCollaborationRecoveryState(t, collaborationRecoveryInput{
		MainStatus: domain.TurnInterrupted, ChildStatus: domain.TurnInterrupted, Linked: true,
		AssignmentInbox: true, MainInboxPending: true,
		CollaborationDelay: 2 * time.Millisecond,
	})
	if err := state.service.ResumePending(ctx); err != nil {
		t.Fatalf("ResumePending: %v", err)
	}
	batch, round, task := waitForCollaborationSettled(t, state)
	if batch.Status != domain.CollaborationBatchConsumed {
		t.Fatalf("batch=%#v", batch)
	}
	if round.Status != domain.RoundCompleted {
		t.Fatalf("round=%#v", round)
	}
	if task.Status != domain.TaskWaitingUser {
		t.Fatalf("task=%#v", task)
	}
}

// The main Turn may already have ended while its child was interrupted. Startup
// must still wake main with the recovered result and settle the Round.
func TestResumePendingFinalizesAfterMainTurnEnded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	state := newCollaborationRecoveryState(t, collaborationRecoveryInput{
		MainStatus: domain.TurnSucceeded, ChildStatus: domain.TurnInterrupted, Linked: true,
		AssignmentInbox:    true,
		CollaborationDelay: 2 * time.Millisecond,
	})
	if err := state.service.ResumePending(ctx); err != nil {
		t.Fatalf("ResumePending: %v", err)
	}
	batch, round, task := waitForCollaborationSettled(t, state)
	if batch.Status != domain.CollaborationBatchConsumed || round.Status != domain.RoundCompleted ||
		task.Status != domain.TaskWaitingUser {
		t.Fatalf("batch=%#v round=%#v task=%#v", batch, round, task)
	}
}

func TestStartupSettlesFallbackWithMissingFailedChildResult(t *testing.T) {
	t.Parallel()
	for _, childStatus := range []domain.TurnStatus{domain.TurnFailed, domain.TurnBlocked} {
		t.Run(string(childStatus), func(t *testing.T) {
			ctx := t.Context()
			state := newCollaborationRecoveryState(t, collaborationRecoveryInput{
				MainStatus: domain.TurnSucceeded, ChildStatus: childStatus, Linked: true,
				BatchStatus: domain.CollaborationBatchFallback,
			})
			if childStatus == domain.TurnFailed {
				state.child.Error = "backend rejected the request under its content policy"
				if err := state.database.UpdateTurn(ctx, state.child, childStatus); err != nil {
					t.Fatal(err)
				}
				// task-931 also had a later successful Main in the same Round.
				addCollaborationRecoveryMain(t, state, domain.TurnSucceeded, state.parent.ID)
			}
			progress, err := state.database.CollaborationProgress(ctx, state.batchID, 0)
			if err != nil || progress.Status != domain.CollaborationBatchFallback || len(progress.Results) != 0 || len(progress.PendingAgentIDs) != 1 {
				t.Fatalf("initial batch progress=%#v err=%v", progress, err)
			}
			assertNoPendingInbox := func() {
				t.Helper()
				if count, err := state.database.PendingInboxCount(ctx, state.task.ID); err != nil || count != 0 {
					t.Fatalf("pending inbox=%d err=%v", count, err)
				}
			}
			assertNoPendingInbox()

			for range 2 {
				recovery, err := state.database.RecoverInterrupted(ctx, time.Now().UTC())
				if err != nil || recovery.Turns != 0 {
					t.Fatalf("RecoverInterrupted=%#v err=%v", recovery, err)
				}
				if err := state.service.ResumePending(ctx); err != nil {
					t.Fatal(err)
				}
				state.service.enqueueCollaborationWake(ctx, state.parent.ID)
				batch, err := state.database.CollaborationBatch(ctx, state.batchID)
				if err != nil || batch.Status != domain.CollaborationBatchConsumed {
					t.Fatalf("batch=%#v err=%v", batch, err)
				}
				round, err := state.database.Round(ctx, state.round.ID)
				if err != nil || round.Status != domain.RoundCompleted || round.FinishedAt.IsZero() {
					t.Fatalf("round=%#v err=%v", round, err)
				}
				task, err := state.database.Task(ctx, state.task.ID)
				if err != nil || task.Status != domain.TaskWaitingUser {
					t.Fatalf("task status=%q err=%v", task.Status, err)
				}
				if _, err := state.database.ActiveTurn(ctx, state.task.ID); err != sql.ErrNoRows {
					t.Fatalf("expected no active Turn, got err=%v", err)
				}
				if total, err := state.database.TaskTurnCount(ctx, state.task.ID); err != nil || total != state.turnsBefore {
					t.Fatalf("recovery created a Turn: total=%d err=%v", total, err)
				}
				assertNoPendingInbox()
				assertArchivedCollaborationResult(t, state)
			}
		})
	}
}

func assertArchivedCollaborationResult(t *testing.T, state *collaborationRecoveryState) {
	t.Helper()
	ctx := t.Context()
	members, err := state.database.CollaborationMembers(ctx, state.batchID)
	if err != nil || len(members) != 1 || members[0].Status != string(state.child.Status) {
		t.Fatalf("members=%#v err=%v", members, err)
	}
	content, category := state.child.Error, "error"
	if state.child.Status == domain.TurnSucceeded {
		content, category = state.child.Result, "update"
	}
	progress, err := state.database.CollaborationProgress(ctx, state.batchID, 0)
	if err != nil || len(progress.Results) != 1 || progress.Results[0].ChildTurnID != state.child.ID ||
		progress.Results[0].Status != string(state.child.Status) || !strings.Contains(progress.Results[0].Content, content) ||
		progress.DeliveredCursor != progress.Results[0].Sequence {
		t.Fatalf("historical progress=%#v err=%v", progress, err)
	}
	unread, err := state.database.UnreadCollaborationProgress(ctx, state.batchID)
	if err != nil || len(unread.Results) != 0 {
		t.Fatalf("unread progress=%#v err=%v", unread, err)
	}
	page, err := state.database.ConversationPageForAgent(ctx, state.task.ID, state.child.AgentID, 0, 0, 200, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		if item.ID == domain.CollaborationResultConversationID(state.child.ID) && item.Category == category && item.Payload["recovered_after_restart"] == true {
			return
		}
	}
	t.Fatal("child conversation is missing the recovered result")
}

func TestResumePendingSuppressesSupersededFallback(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		mainStatus  domain.TurnStatus
		childStatus domain.TurnStatus
		round       domain.RoundStatus
	}{
		{"interrupted Main", domain.TurnInterrupted, domain.TurnFailed, domain.RoundInterrupted},
		{"later Main took over after failure", domain.TurnSucceeded, domain.TurnFailed, domain.RoundCompleted},
		{"later Main took over after success", domain.TurnSucceeded, domain.TurnSucceeded, domain.RoundCompleted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			state := newCollaborationRecoveryState(t, collaborationRecoveryInput{
				MainStatus: tc.mainStatus, ChildStatus: tc.childStatus, Linked: true,
				BatchStatus: domain.CollaborationBatchFallback,
			})
			if tc.childStatus == domain.TurnSucceeded {
				state.child.Result = "old child completed successfully"
				if err := state.database.UpdateTurn(ctx, state.child, tc.childStatus); err != nil {
					t.Fatal(err)
				}
			}
			if tc.mainStatus == domain.TurnSucceeded {
				addCollaborationRecoveryMain(t, state, domain.TurnSucceeded, "")
			}
			if _, err := state.database.RecoverInterrupted(ctx, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := state.service.ResumePending(ctx); err != nil {
					t.Fatal(err)
				}
				// Exercise the wake directly, without relying on negative timing
				// assertions about the background timer.
				state.service.enqueueCollaborationWake(ctx, state.parent.ID)
			}
			batch, round, task := waitForCollaborationSettled(t, state)
			if batch.Status != domain.CollaborationBatchConsumed || round.Status != tc.round || task.Status != domain.TaskWaitingUser {
				t.Fatalf("batch=%q round=%q task=%q", batch.Status, round.Status, task.Status)
			}
			assertArchivedCollaborationResult(t, state)
			progress, err := state.database.UnreadCollaborationProgress(ctx, batch.ID)
			if err != nil || !progress.Complete || len(progress.Results) != 0 {
				t.Fatalf("old result resurfaced or batch still pending: %#v err=%v", progress, err)
			}
			page, err := state.database.ConversationPageForAgent(ctx, state.task.ID, "main", 0, 0, 200, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range page.Items {
				if item.ID == domain.CollaborationResultConversationID(state.child.ID) {
					t.Fatal("old result appeared in Main conversation")
				}
			}
			if total, err := state.database.TaskTurnCount(ctx, state.task.ID); err != nil || total != state.turnsBefore {
				t.Fatalf("old result started a Turn: turns=%d err=%v", total, err)
			}
			raw, err := sql.Open("sqlite", state.databasePath)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			var inboxCount int
			err = raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_inbox WHERE task_id=? AND target_agent_id='main'`, state.task.ID).Scan(&inboxCount)
			if err != nil || inboxCount != 0 {
				t.Fatalf("old result wrote Main inbox: count=%d err=%v", inboxCount, err)
			}
		})
	}
}

func TestResumePendingSuppressesSupersededPendingCollaborationResult(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		closed    bool
		withEvent bool
	}{
		{name: "open Round with event", withEvent: true},
		{name: "closed Round with event", closed: true, withEvent: true},
		{name: "closed Round without event", closed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			state := newCollaborationRecoveryState(t, collaborationRecoveryInput{
				MainStatus: domain.TurnSucceeded, ChildStatus: domain.TurnSucceeded, Linked: true,
				BatchStatus: domain.CollaborationBatchFallback,
			})
			addCollaborationRecoveryMain(t, state, domain.TurnSucceeded, "")
			now := time.Now().UTC()
			if test.closed {
				round := state.round
				round.Status, round.FinishedAt = domain.RoundCompleted, now
				if err := state.database.UpdateRound(ctx, round, state.round.Status); err != nil {
					t.Fatal(err)
				}
				if err := state.database.UpdateTaskStatus(ctx, state.task.ID, state.task.Status, domain.TaskWaitingUser, timeString(now), ""); err != nil {
					t.Fatal(err)
				}
			}
			raw, err := sql.Open("sqlite", state.databasePath)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			if test.withEvent {
				if _, err := raw.ExecContext(ctx, `
					INSERT INTO collaboration_events(id,batch_id,child_turn_id,agent_id,status,content,created_at)
					VALUES(?,?,?,?,'succeeded','old result',?)`, "collaboration_event_"+state.child.ID,
					state.batchID, state.child.ID, state.child.AgentID, timeString(now)); err != nil {
					t.Fatal(err)
				}
			}
			inboxID := domain.NewID("inbox")
			if _, err := raw.ExecContext(ctx, `
				INSERT INTO agent_inbox(id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,content,payload_json,status,created_at)
				VALUES(?,?,?,'main',?,'agent_result',?,'old result',json_object('batch_id',?),'pending_collaboration',?)`,
				inboxID, state.task.ID, state.round.ID, state.child.AgentID, state.child.ID, state.batchID, timeString(now)); err != nil {
				t.Fatal(err)
			}
			if _, err := state.database.RecoverInterrupted(ctx, now); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := state.service.ResumePending(ctx); err != nil {
					t.Fatal(err)
				}
				state.service.enqueueCollaborationWake(ctx, state.parent.ID)
				progress, err := state.database.UnreadCollaborationProgress(ctx, state.batchID)
				if err != nil || progress.Status != domain.CollaborationBatchConsumed || len(progress.Results) != 0 {
					t.Fatalf("superseded batch progress=%#v err=%v", progress, err)
				}
				var total int
				var status, processedAt string
				if err := raw.QueryRowContext(ctx, `
					SELECT status,processed_at,(SELECT COUNT(*) FROM agent_inbox WHERE task_id=? AND target_agent_id='main')
					FROM agent_inbox WHERE id=?`, state.task.ID, inboxID).Scan(&status, &processedAt, &total); err != nil ||
					status != "processed" || processedAt == "" || total != 1 {
					t.Fatalf("Main inbox: status=%q processedAt=%q total=%d err=%v", status, processedAt, total, err)
				}
				if total, err := state.database.TaskTurnCount(ctx, state.task.ID); err != nil || total != state.turnsBefore {
					t.Fatalf("old result started a Turn: turns=%d err=%v", total, err)
				}
			}
			round, err := state.database.Round(ctx, state.round.ID)
			if err != nil || round.Status != domain.RoundCompleted {
				t.Fatalf("round=%#v err=%v", round, err)
			}
			task, err := state.database.Task(ctx, state.task.ID)
			if err != nil || task.Status != domain.TaskWaitingUser {
				t.Fatalf("task status=%q err=%v", task.Status, err)
			}
			var mainResults int
			if err := raw.QueryRowContext(ctx, `
				SELECT COUNT(*) FROM conversation_items WHERE task_id=? AND stream_agent_id='main' AND route_kind='collaboration_result'`,
				state.task.ID).Scan(&mainResults); err != nil || mainResults != 0 {
				t.Fatalf("old result appeared in Main conversation: count=%d err=%v", mainResults, err)
			}
		})
	}
}

func TestResumePendingKeepsMissingFailureDeliverableWithActiveMain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state := newCollaborationRecoveryState(t, collaborationRecoveryInput{
		MainStatus: domain.TurnSucceeded, ChildStatus: domain.TurnFailed, Linked: true,
		BatchStatus: domain.CollaborationBatchFallback,
	})
	// The later Main is a continuation of the dispatching Main, so the batch
	// still owns its results while that continuation is running.
	addCollaborationRecoveryMain(t, state, domain.TurnRunning, state.parent.ID)
	if err := state.service.ResumePending(ctx); err != nil {
		t.Fatal(err)
	}
	progress, err := state.database.UnreadCollaborationProgress(ctx, state.batchID)
	if err != nil || progress.Status != domain.CollaborationBatchFallback || progress.DeliveredCursor != 0 ||
		len(progress.Results) != 1 || progress.Results[0].ChildTurnID != state.child.ID || progress.Results[0].Status != string(domain.TurnFailed) {
		t.Fatalf("active Main lost the child failure: progress=%#v err=%v", progress, err)
	}
	round, err := state.database.Round(ctx, state.round.ID)
	if err != nil || round.Status != domain.RoundRunning {
		t.Fatalf("round=%#v err=%v", round, err)
	}
}

func addCollaborationRecoveryMain(t *testing.T, state *collaborationRecoveryState, status domain.TurnStatus, parentTurnID string) {
	t.Helper()
	later := state.parent
	later.ID, later.InboxBatchID = domain.NewID("turn"), domain.NewID("inbox_batch")
	later.Sequence, later.Generation = state.child.Sequence+1, state.parent.Generation+1
	later.Status, later.ParentTurnID = status, parentTurnID
	later.QueuedAt, later.FinishedAt = time.Now().UTC(), time.Time{}
	if status.Terminal() {
		later.FinishedAt = later.QueuedAt
	}
	if err := state.database.CreateTurn(t.Context(), later); err != nil {
		t.Fatal(err)
	}
	state.turnsBefore++
}

func TestResumePendingDeliversOutstandingFallbackAfterRestart(t *testing.T) {
	t.Parallel()
	for _, claimed := range []bool{false, true} {
		name := "no assignment left"
		if claimed {
			name = "assignment requeued"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			state := newCollaborationRecoveryState(t, collaborationRecoveryInput{
				MainStatus: domain.TurnSucceeded, ChildStatus: domain.TurnRunning, Linked: true,
				BatchStatus: domain.CollaborationBatchFallback, AssignmentInbox: claimed,
				CollaborationDelay: 2 * time.Millisecond,
			})
			if claimed {
				raw, err := sql.Open("sqlite", state.databasePath)
				if err != nil {
					t.Fatal(err)
				}
				defer raw.Close()
				if _, err = raw.ExecContext(ctx,
					`UPDATE agent_inbox SET status='claimed',batch_id=? WHERE id=?`, state.child.InboxBatchID, state.assignmentInboxID,
				); err != nil {
					t.Fatal(err)
				}
			}
			recovery, err := state.database.RecoverInterrupted(ctx, time.Now().UTC())
			if err != nil || recovery.Turns != 1 || (recovery.RequeuedInboxItems == 1) != claimed {
				t.Fatalf("RecoverInterrupted=%#v err=%v", recovery, err)
			}
			if err := state.service.ResumePending(ctx); err != nil {
				t.Fatal(err)
			}
			batch, round, task := waitForCollaborationSettled(t, state)
			if batch.Status != domain.CollaborationBatchConsumed || round.Status != domain.RoundCompleted ||
				task.Status != domain.TaskWaitingUser || batch.DeliveredCursor == 0 {
				t.Fatalf("batch=%#v round=%q task=%q", batch, round.Status, task.Status)
			}
			assertBackfilledCollaborationResult(t, state, 1)
			if total, err := state.database.TaskTurnCount(ctx, state.task.ID); err != nil || total != state.turnsBefore+1 {
				t.Fatalf("expected exactly one Main wake Turn: turns=%d err=%v", total, err)
			}
		})
	}
}

const recoveryFirstSubResult = "first sub-agent result to integrate"

func TestResumePendingReplaysInterruptedFallbackWake(t *testing.T) {
	t.Parallel()
	for _, coalesced := range []bool{false, true} {
		name := "original parent"
		if coalesced {
			name = "parent overwritten by another inbox item"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			state := newCollaborationRecoveryState(t, collaborationRecoveryInput{
				MainStatus: domain.TurnSucceeded, ChildStatus: domain.TurnSucceeded, Linked: true,
				BatchStatus:        domain.CollaborationBatchFallback,
				CollaborationDelay: 2 * time.Millisecond,
			})
			wake, inboxID := claimRecoveryFallbackWake(t, state, true, coalesced)
			recovery, err := state.database.RecoverInterrupted(ctx, time.Now().UTC())
			if err != nil || recovery.Turns != 1 || recovery.RequeuedInboxItems == 0 {
				t.Fatalf("RecoverInterrupted=%#v err=%v", recovery, err)
			}
			if err := state.service.ResumePending(ctx); err != nil {
				t.Fatal(err)
			}
			batch, round, task := waitForCollaborationSettled(t, state)
			if batch.Status != domain.CollaborationBatchConsumed || round.Status != domain.RoundCompleted || task.Status != domain.TaskWaitingUser {
				t.Fatalf("fallback did not finish: batch=%q round=%q task=%q", batch.Status, round.Status, task.Status)
			}
			continued := assertRecoveredFallbackMain(t, state, wake.Sequence, recoveryFirstSubResult)
			raw, err := sql.Open("sqlite", state.databasePath)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			var status, inboxBatchID string
			err = raw.QueryRowContext(ctx, `SELECT status,batch_id FROM agent_inbox WHERE id=?`, inboxID).Scan(&status, &inboxBatchID)
			if err != nil || status != "processed" || inboxBatchID != continued.InboxBatchID {
				t.Fatalf("original wake was not processed by resumed Main: status=%q batch=%q err=%v", status, inboxBatchID, err)
			}
		})
	}
}

// A fallback-wake Main Turn committed its terminal status right before a crash
// skipped afterTurnTerminal. Previously the wake inbox row stayed claimed, so
// outstandingFallbackWake stayed true and kept the collaboration batch in
// fallback, the Round running, and the Task active across restarts.
func TestResumePendingSettlesFallbackAfterTerminalWakeCrash(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		wakeState domain.TurnStatus
		wantRound domain.RoundStatus
		wantTask  domain.TaskStatus
	}{
		{name: "succeeded", wakeState: domain.TurnSucceeded, wantRound: domain.RoundCompleted, wantTask: domain.TaskWaitingUser},
		{name: "failed", wakeState: domain.TurnFailed, wantRound: domain.RoundFailed, wantTask: domain.TaskFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			state := newCollaborationRecoveryState(t, collaborationRecoveryInput{
				MainStatus: domain.TurnSucceeded, ChildStatus: domain.TurnSucceeded, Linked: true,
				BatchStatus:        domain.CollaborationBatchFallback,
				CollaborationDelay: 2 * time.Millisecond,
			})
			wake, inboxID := claimRecoveryFallbackWake(t, state, true, false)
			wake.Status, wake.FinishedAt = tc.wakeState, time.Now().UTC()
			if tc.wakeState == domain.TurnFailed {
				wake.Error = "backend error after fallback wake"
			}
			if err := state.database.UpdateTurn(ctx, wake, domain.TurnRunning); err != nil {
				t.Fatal(err)
			}
			turnsBefore, err := state.database.TaskTurnCount(ctx, state.task.ID)
			if err != nil {
				t.Fatal(err)
			}

			for start := 1; start <= 2; start++ {
				recovery, err := state.database.RecoverInterrupted(ctx, time.Now().UTC())
				if err != nil || recovery.Turns != 0 || recovery.RequeuedInboxItems != 0 {
					t.Fatalf("start %d RecoverInterrupted=%#v err=%v", start, recovery, err)
				}
				if err := state.service.ResumePending(ctx); err != nil {
					t.Fatalf("start %d ResumePending: %v", start, err)
				}
				batch, err := state.database.CollaborationBatch(ctx, state.batchID)
				if err != nil || batch.Status != domain.CollaborationBatchConsumed {
					t.Fatalf("start %d batch=%#v err=%v", start, batch, err)
				}
				round, err := state.database.Round(ctx, state.round.ID)
				if err != nil || round.Status != tc.wantRound {
					t.Fatalf("start %d round=%#v err=%v, want %s", start, round, err, tc.wantRound)
				}
				task, err := state.database.Task(ctx, state.task.ID)
				if err != nil || task.Status != tc.wantTask {
					t.Fatalf("start %d task=%q err=%v, want %s", start, task.Status, err, tc.wantTask)
				}
				if turnsAfter, err := state.database.TaskTurnCount(ctx, state.task.ID); err != nil || turnsAfter != turnsBefore {
					t.Fatalf("start %d recovery created a Turn: before=%d after=%d err=%v", start, turnsBefore, turnsAfter, err)
				}
				raw, err := sql.Open("sqlite", state.databasePath)
				if err != nil {
					t.Fatal(err)
				}
				var inboxStatus string
				err = raw.QueryRowContext(ctx, `SELECT status FROM agent_inbox WHERE id=?`, inboxID).Scan(&inboxStatus)
				raw.Close()
				if err != nil || inboxStatus != "processed" {
					t.Fatalf("start %d wake inbox status=%q err=%v, want processed", start, inboxStatus, err)
				}
			}
		})
	}
}

func TestResumePendingDeliversRemainingResultAfterIncrementalFallbackWake(t *testing.T) {
	t.Parallel()
	for _, coalesced := range []bool{false, true} {
		name := "original parent"
		if coalesced {
			name = "parent overwritten by another inbox item"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			state := newCollaborationRecoveryState(t, collaborationRecoveryInput{
				MainStatus: domain.TurnSucceeded, ChildStatus: domain.TurnSucceeded, Linked: true, SecondMember: true,
				BatchStatus: domain.CollaborationBatchFallback, CollaborationDelay: 2 * time.Millisecond,
			})
			second := state.child
			second.ID, second.AgentID, second.InboxBatchID = domain.NewID("turn"), "sub-002", domain.NewID("inbox_batch")
			second.Status, second.Sequence, second.FinishedAt = domain.TurnRunning, second.Sequence+1, time.Time{}
			if err := state.database.CreateTurn(ctx, second); err != nil {
				t.Fatal(err)
			}
			if err := state.database.LinkCollaborationMemberTurn(ctx, state.batchID, second.AgentID, second.ID, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			wake, _ := claimRecoveryFallbackWake(t, state, false, coalesced)
			if err := state.database.MarkInboxBatchProcessed(ctx, wake.InboxBatchID, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			recovery, err := state.database.RecoverInterrupted(ctx, time.Now().UTC())
			if err != nil || recovery.Turns != 1 {
				t.Fatalf("RecoverInterrupted=%#v err=%v", recovery, err)
			}
			if err := state.service.ResumePending(ctx); err != nil {
				t.Fatal(err)
			}
			batch, round, task := waitForCollaborationSettled(t, state)
			if batch.Status != domain.CollaborationBatchConsumed || round.Status != domain.RoundCompleted || task.Status != domain.TaskWaitingUser {
				t.Fatalf("fallback did not finish: batch=%q round=%q task=%q", batch.Status, round.Status, task.Status)
			}
			state.child = second
			assertBackfilledCollaborationResult(t, state, 2)
			continued := assertRecoveredFallbackMain(t, state, wake.Sequence, "sub-002 [interrupted, attempt 1]")
			if strings.Contains(continued.Instruction, recoveryFirstSubResult) {
				t.Fatal("incremental wake replayed the already delivered result")
			}
		})
	}
}

func claimRecoveryFallbackWake(t *testing.T, state *collaborationRecoveryState, allComplete, coalesced bool) (domain.Turn, string) {
	t.Helper()
	ctx := t.Context()
	_, inserted, err := state.database.RecordCollaborationResult(ctx, state.child, string(state.child.Status), recoveryFirstSubResult)
	if err != nil || !inserted {
		t.Fatalf("record first result: inserted=%v err=%v", inserted, err)
	}
	progress, err := state.database.CollaborationProgress(ctx, state.batchID, 0)
	if err != nil || progress.Complete != allComplete || len(progress.Results) != 1 {
		t.Fatalf("first result: progress=%#v err=%v", progress, err)
	}
	now := time.Now().UTC()
	item := domain.AgentInboxItem{
		ID: domain.NewID("inbox_collaboration_fallback"), TaskID: state.task.ID, RoundID: state.round.ID,
		TargetAgentID: "main", SourceAgentID: "aha", SourceKind: "collaboration_fallback",
		SourceTurnID: state.parent.ID, Content: recoveryFirstSubResult, CreatedAt: now,
		Payload: map[string]any{
			"parent_turn_id": state.parent.ID, "batch_id": state.batchID, "batch_ids": []string{state.batchID},
			"cursors": map[string]int64{state.batchID: progress.NextCursor}, "all_complete": allComplete,
		},
	}
	if inserted, err := state.database.EnqueueAgentRoute(ctx, item); err != nil || !inserted {
		t.Fatalf("enqueue fallback wake: inserted=%v err=%v", inserted, err)
	}
	if err := state.database.MarkCollaborationDelivered(ctx, state.batchID, progress.NextCursor, domain.CollaborationBatchFallback, now); err != nil {
		t.Fatal(err)
	}
	if coalesced {
		extra := domain.AgentInboxItem{
			ID: domain.NewID("inbox"), TaskID: item.TaskID, RoundID: item.RoundID, TargetAgentID: "main",
			SourceAgentID: state.child.AgentID, SourceKind: "agent_result", SourceTurnID: state.child.ID,
			Content: "another route in the same inbox batch", CreatedAt: now,
		}
		if inserted, err := state.database.EnqueueAgentRoute(ctx, extra); err != nil || !inserted {
			t.Fatalf("enqueue coalesced route: inserted=%v err=%v", inserted, err)
		}
	}
	items, err := state.database.PendingAgentInbox(ctx, state.task.ID, "main")
	if err != nil || len(items) == 0 {
		t.Fatalf("read pending wake inbox: count=%d err=%v", len(items), err)
	}
	wake := state.parent
	wake.ID, wake.InboxBatchID = domain.NewID("turn"), domain.NewID("inbox_batch")
	wake.ParentTurnID, wake.Status, wake.Generation = items[len(items)-1].SourceTurnID, domain.TurnRunning, wake.Generation+1
	wake.QueuedAt, wake.StartedAt, wake.FinishedAt = now, now, time.Time{}
	if !allComplete {
		wake.Status, wake.FinishedAt = domain.TurnSucceeded, now
	}
	wake, claimed, err := state.database.ClaimInboxAndCreateTurn(ctx, wake, items, nil)
	if err != nil || len(claimed) != len(items) {
		t.Fatalf("claim fallback wake: claimed=%d err=%v", len(claimed), err)
	}
	return wake, item.ID
}

func assertRecoveredFallbackMain(t *testing.T, state *collaborationRecoveryState, precedingSequence int, content string) domain.Turn {
	t.Helper()
	turn, err := state.database.LatestTurnForAgent(t.Context(), state.task.ID, "main")
	if err != nil || turn.Sequence != precedingSequence+1 || turn.Status != domain.TurnSucceeded ||
		!strings.Contains(turn.Instruction, content) {
		t.Fatalf("expected one recovered Main Turn carrying %q, got sequence=%d status=%q carrying=%v err=%v",
			content, turn.Sequence, turn.Status, strings.Contains(turn.Instruction, content), err)
	}
	return turn
}

// Historical or crash-window data can have a terminal child Turn and a complete
// batch without the collaboration event that routeAgentOutcome would have
// written. Startup must backfill both the event and the Web conversation item,
// and repeating the recovery must not duplicate either.
func TestResumePendingBackfillsMissingCollaborationResult(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	state := newCollaborationRecoveryState(t, collaborationRecoveryInput{
		MainStatus: domain.TurnInterrupted, ChildStatus: domain.TurnInterrupted, Linked: true,
		BatchStatus:        domain.CollaborationBatchComplete,
		CollaborationDelay: time.Hour,
	})
	if err := state.service.ResumePending(ctx); err != nil {
		t.Fatalf("ResumePending: %v", err)
	}
	assertBackfilledCollaborationResult(t, state, 1)
	batch, err := state.database.CollaborationBatch(ctx, state.batchID)
	if err != nil || batch.Status != domain.CollaborationBatchComplete {
		t.Fatalf("batch=%#v err=%v", batch, err)
	}

	if err := state.service.ResumePending(ctx); err != nil {
		t.Fatalf("second ResumePending: %v", err)
	}
	assertBackfilledCollaborationResult(t, state, 1)
	batch, err = state.database.CollaborationBatch(ctx, state.batchID)
	if err != nil || batch.Status != domain.CollaborationBatchComplete {
		t.Fatalf("repeat recovery changed batch=%#v err=%v", batch, err)
	}
}

func assertBackfilledCollaborationResult(t *testing.T, state *collaborationRecoveryState, want int) {
	t.Helper()
	ctx := context.Background()
	progress, err := state.database.CollaborationProgress(ctx, state.batchID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(progress.Results) != want || progress.Results[want-1].ChildTurnID != state.child.ID ||
		progress.Results[want-1].Status != string(domain.TurnInterrupted) {
		t.Fatalf("progress=%#v", progress)
	}
	page, err := state.database.ConversationPageForAgent(ctx, state.task.ID, "main", 0, 0, 200, nil)
	if err != nil {
		t.Fatal(err)
	}
	conversationID := domain.CollaborationResultConversationID(state.child.ID)
	found := 0
	for _, item := range page.Items {
		if item.ID != conversationID {
			continue
		}
		found++
		if item.Kind != "collaboration_error_routed" || item.Category != "error" {
			t.Fatalf("conversation item=%#v", item)
		}
	}
	if found != 1 {
		t.Fatalf("recovered child conversation items=%d want 1", found)
	}
}

func waitForCollaborationSettled(
	t *testing.T,
	state *collaborationRecoveryState,
) (domain.CollaborationBatch, domain.TaskRound, domain.Task) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(15 * time.Second)
	for {
		batch, err := state.database.CollaborationBatch(ctx, state.batchID)
		if err != nil {
			t.Fatal(err)
		}
		round, err := state.database.Round(ctx, state.round.ID)
		if err != nil {
			t.Fatal(err)
		}
		task, err := state.database.Task(ctx, state.task.ID)
		if err != nil {
			t.Fatal(err)
		}
		// settleRound writes the Round before it compare-and-swaps the Task
		// status. Waiting only for the Round can therefore observe a half-applied
		// settlement where the Task is still active, so require the Task status
		// write as well. The final assertions below stay strict.
		if batch.Status == domain.CollaborationBatchConsumed && round.Status.Terminal() &&
			(task.Status == domain.TaskWaitingUser || task.Status.Terminal()) {
			return batch, round, task
		}
		if time.Now().After(deadline) {
			t.Fatalf("collaboration did not settle: batch=%q round=%q task=%q", batch.Status, round.Status, task.Status)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func assertCollaborationInboxClosed(t *testing.T, database *store.Store, taskID, agentID, inboxID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		pending, err := database.PendingAgentInbox(context.Background(), taskID, agentID)
		if err != nil {
			t.Fatal(err)
		}
		pendingItem := false
		for _, item := range pending {
			if item.ID == inboxID {
				pendingItem = true
			}
		}
		count, countErr := database.PendingInboxCount(context.Background(), taskID)
		if countErr != nil {
			t.Fatal(countErr)
		}
		if !pendingItem && count == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("inbox %s is still pending (task pending count=%d)", inboxID, count)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type collaborationRecoveryInput struct {
	MainStatus         domain.TurnStatus
	ChildStatus        domain.TurnStatus
	Linked             bool
	SecondMember       bool
	BatchStatus        string
	AssignmentInbox    bool
	MainInboxPending   bool
	CollaborationDelay time.Duration
}

type collaborationRecoveryState struct {
	database          *store.Store
	databasePath      string
	service           *Service
	task              domain.Task
	round             domain.TaskRound
	parent            domain.Turn
	child             domain.Turn
	batchID           string
	assignmentInboxID string
	mainInboxID       string
	turnsBefore       int
}

// newCollaborationRecoveryFixture is the original narrow fixture: an
// interrupted main Turn, an optional linked child Turn, and a pending
// assignment Inbox.
func newCollaborationRecoveryFixture(
	t *testing.T,
	linked bool,
	childStatus domain.TurnStatus,
) (*store.Store, *Service, domain.Task, domain.TaskRound, string, string, int) {
	t.Helper()
	state := newCollaborationRecoveryState(t, collaborationRecoveryInput{
		MainStatus: domain.TurnInterrupted, ChildStatus: childStatus, Linked: linked,
		AssignmentInbox: true, CollaborationDelay: time.Hour,
	})
	return state.database, state.service, state.task, state.round, state.batchID, state.assignmentInboxID, state.turnsBefore
}

func newCollaborationRecoveryState(t *testing.T, input collaborationRecoveryInput) *collaborationRecoveryState {
	t.Helper()
	ctx := context.Background()
	databasePath := filepath.Join(t.TempDir(), "aha2.db")
	database, err := currentSchemaStoreTemplate.Open(ctx, databasePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(database, secretStore, &stubExecutor{})
	delay := input.CollaborationDelay
	if delay <= 0 {
		delay = time.Hour
	}
	// Keep the collaboration fallback timer out of the test's assertion window
	// unless the test explicitly drives the fallback flow.
	service.collaborationDelay = delay
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })

	now := time.Now().UTC()
	project := domain.Project{ID: "project-collaboration-recovery", Name: "Recovery", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-collaboration-recovery", ProjectID: project.ID, Name: "local", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	env := domain.EnvGroup{
		ID: "env-collaboration-recovery", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-collaboration-recovery", DisplayName: "Stub", ProviderID: "stub", Backend: "stub",
		WireModel: "stub", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now,
	}
	snapshot := domain.RuntimeConfigSnapshot{
		ID: "runtime-collaboration-recovery", WorkspaceID: workspace.ID, Backend: "stub",
		ModelID: model.ID, WireModel: "stub", EnvGroupID: env.ID, EnvGroupRevision: 1, CreatedAt: now,
	}
	task := domain.Task{
		ID: "task-collaboration-recovery", ProjectID: project.ID, WorkspaceID: workspace.ID,
		Title: "Collaboration recovery", OriginalRequest: "recover", CurrentGoal: "recover",
		Status: domain.TaskActive, RuntimeConfigSnapshotID: snapshot.ID,
		CollaborationMode: "auto", MaxAgents: 2, CreatedAt: now, UpdatedAt: now,
	}
	if input.SecondMember {
		task.MaxAgents++
	}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertEnvGroup(ctx, env) },
		func() error { return database.UpsertModel(ctx, model) },
		func() error {
			_, err := database.CreateTaskWithSnapshot(ctx, snapshot, task)
			return err
		},
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	message := domain.Message{
		ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "owner",
		Content: "recover the interrupted collaboration", CreatedAt: now,
	}
	round := domain.TaskRound{
		ID: domain.NewID("round"), TaskID: task.ID, InputMessageID: message.ID,
		Status: domain.RoundRunning, CreatedAt: now, StartedAt: now,
	}
	parent := domain.Turn{
		ID: domain.NewID("turn"), TaskID: task.ID, RoundID: round.ID, AgentID: "main",
		InputMessageID: message.ID, Status: input.MainStatus,
		RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, InboxBatchID: "inbox-batch-parent",
		Attempt: 1, Required: true, QueuedAt: now,
		Error: "AHA service restarted during this turn",
	}
	if input.MainStatus.Terminal() {
		parent.FinishedAt = now
	}
	createdRound, createdParent, err := database.CreateMessageRoundAndTurn(ctx, message, round, parent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpsertTaskAgent(ctx, domain.TaskAgent{
		TaskID: task.ID, AgentID: "sub-001", Role: "sub", Status: "idle", Title: "Sub",
		RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	batchID := domain.NewID("collaboration_batch")
	members := []domain.CollaborationMember{{
		BatchID: batchID, AgentID: "sub-001", Required: true,
		Status: domain.CollaborationMemberQueued, CreatedAt: now, UpdatedAt: now,
	}}
	if input.SecondMember {
		if _, err := database.UpsertTaskAgent(ctx, domain.TaskAgent{
			TaskID: task.ID, AgentID: "sub-002", Role: "sub", Status: "idle", Title: "Sub 2",
			RuntimeConfigSnapshotID: snapshot.ID, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		member := members[0]
		member.AgentID = "sub-002"
		members = append(members, member)
	}
	if err := database.CreateCollaborationBatch(ctx, domain.CollaborationBatch{
		ID: batchID, TaskID: task.ID, RoundID: createdRound.ID, ParentTurnID: createdParent.ID,
		Status: domain.CollaborationBatchPending, CreatedAt: now, UpdatedAt: now,
	}, members); err != nil {
		t.Fatal(err)
	}
	var child domain.Turn
	if input.Linked {
		child = domain.Turn{
			ID: domain.NewID("turn"), TaskID: task.ID, RoundID: createdRound.ID, AgentID: "sub-001",
			Sequence: createdParent.Sequence + 1, ParentTurnID: createdParent.ID,
			InputMessageID: message.ID, Status: input.ChildStatus,
			RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, InboxBatchID: "inbox-batch-child",
			Attempt: 1, Generation: 1, Required: true, QueuedAt: now,
			Error: "AHA service restarted during this turn",
		}
		if input.ChildStatus.Terminal() {
			child.FinishedAt = now
		}
		if err := database.CreateTurn(ctx, child); err != nil {
			t.Fatal(err)
		}
		if err := database.LinkCollaborationMemberTurn(ctx, batchID, "sub-001", child.ID, now); err != nil {
			t.Fatal(err)
		}
	}
	switch input.BatchStatus {
	case domain.CollaborationBatchComplete:
		if err := database.MarkCollaborationDelivered(ctx, batchID, 0, domain.CollaborationBatchComplete, now); err != nil {
			t.Fatal(err)
		}
	case domain.CollaborationBatchFallback:
		if err := database.MarkCollaborationFallback(ctx, batchID, now); err != nil {
			t.Fatal(err)
		}
	case domain.CollaborationBatchConsumed:
		if err := database.MarkCollaborationConsumed(ctx, batchID, now); err != nil {
			t.Fatal(err)
		}
	}
	assignmentInboxID := ""
	if input.AssignmentInbox {
		assignmentInboxID = domain.NewID("inbox")
		if _, err := database.EnqueueAgentRoute(ctx, domain.AgentInboxItem{
			ID: assignmentInboxID, TaskID: task.ID, RoundID: createdRound.ID, TargetAgentID: "sub-001",
			SourceAgentID: "main", SourceKind: "assignment", SourceTurnID: createdParent.ID,
			Content: "implement the interrupted assignment",
			Payload: map[string]any{
				"collaboration_batch_id": batchID, "parent_turn_id": createdParent.ID, "required": true,
			},
			Status: "pending", CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	mainInboxID := ""
	if input.MainInboxPending {
		mainInboxID = domain.NewID("inbox")
		if _, err := database.EnqueueAgentRoute(ctx, domain.AgentInboxItem{
			ID: mainInboxID, TaskID: task.ID, RoundID: createdRound.ID, TargetAgentID: "main",
			SourceAgentID: "owner", SourceKind: "owner_message",
			Content: "continue the interrupted work", Status: "pending", CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	turnsBefore, err := database.TaskTurnCount(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return &collaborationRecoveryState{
		database: database, databasePath: databasePath, service: service, task: task, round: createdRound,
		parent: createdParent, child: child, batchID: batchID,
		assignmentInboxID: assignmentInboxID, mainInboxID: mainInboxID,
		turnsBefore: turnsBefore,
	}
}
