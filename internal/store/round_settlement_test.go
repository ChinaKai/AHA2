package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestSettleRoundDoesNotDropInputCommittedAfterSnapshot(t *testing.T) {
	ctx := t.Context()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	task, round, first := liveInboxTestTurn(t, database)
	first, err = database.Turn(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	first.Status, first.FinishedAt = domain.TurnSucceeded, now
	if err := database.UpdateTurn(ctx, first, domain.TurnRunning); err != nil {
		t.Fatal(err)
	}
	outcome := round
	outcome.Status, outcome.FinishedAt = domain.RoundCompleted, now
	settle := func(lastSequence int) bool {
		t.Helper()
		settled, err := database.SettleRound(ctx, outcome, domain.RoundRunning, lastSequence)
		if err != nil {
			t.Fatal(err)
		}
		return settled
	}
	message := domain.Message{ID: "follow-up-message", TaskID: task.ID, Role: "user", Sender: "owner",
		Content: "Arrived during closeout", CreatedAt: now}
	queuedRound, inbox, created, err := database.EnqueueOwnerMessage(ctx, message, "main", nil)
	if err != nil || created || queuedRound.ID != round.ID {
		t.Fatalf("enqueue did not join the still-open Round: created=%v err=%v", created, err)
	}
	if settle(first.Sequence) {
		t.Fatal("retired a Round with new pending input")
	}
	next, claimed, err := database.ClaimInboxAndCreateTurn(ctx, domain.Turn{
		ID: "follow-up-turn", TaskID: task.ID, RoundID: round.ID, AgentID: "main", InputMessageID: message.ID,
		RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, InboxBatchID: "follow-up-batch",
		Status: domain.TurnQueued, QueuedAt: now,
	}, []domain.AgentInboxItem{inbox}, nil)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim after stale settlement: claimed=%d err=%v", len(claimed), err)
	}
	if settle(first.Sequence) {
		t.Fatal("retired a Round with a newly claimed Turn")
	}
	next.Status, next.FinishedAt = domain.TurnFailed, now
	if err := database.UpdateTurn(ctx, next, domain.TurnQueued); err != nil {
		t.Fatal(err)
	}
	if settle(first.Sequence) {
		t.Fatal("retired a Round using an outcome captured before its latest Turn")
	}
	outcome.Status = domain.RoundFailed
	if !settle(next.Sequence) {
		t.Fatal("latest outcome did not settle the Round")
	}
	message.ID = "next-round-message"
	newRound, _, created, err := database.EnqueueOwnerMessage(ctx, message, "main", nil)
	if err != nil || !created || newRound.ID == round.ID {
		t.Fatalf("input after settlement did not open a new Round: created=%v err=%v", created, err)
	}
}
