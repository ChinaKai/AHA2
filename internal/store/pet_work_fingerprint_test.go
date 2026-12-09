package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestPetWorkWakeMigrationPreservesInbox(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	task := createStoreTestTask(t, db)
	now := time.Now().UTC()
	_, inbox, _, err := db.EnqueuePetWake(ctx, domain.Message{
		ID: "legacy-wake", TaskID: task.ID, Role: "user", Sender: "aha", Content: "legacy wake", CreatedAt: now,
	}, "main", domain.PetWake{Kind: domain.PetWakeAutonomous})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `
		ALTER TABLE agent_inbox DROP COLUMN pet_work_fingerprint;
		DELETE FROM schema_migrations WHERE version=172;
	`); err != nil {
		t.Fatal(err)
	}
	upgraded := reopenAfterMigration(t, db, path)
	defer upgraded.Close()
	var content, fingerprint string
	err = upgraded.db.QueryRowContext(ctx, `SELECT content,pet_work_fingerprint FROM agent_inbox WHERE id=?`, inbox.ID).Scan(&content, &fingerprint)
	if err != nil || content != "legacy wake" || fingerprint != "" {
		t.Fatalf("legacy wake after migration: content=%q fingerprint=%q err=%v", content, fingerprint, err)
	}

	if _, err := upgraded.db.ExecContext(ctx, `
		UPDATE agent_inbox SET pet_work_fingerprint='saved' WHERE id=?;
		DELETE FROM schema_migrations WHERE version=172;
	`, inbox.ID); err != nil {
		t.Fatal(err)
	}
	reopened := reopenAfterMigration(t, upgraded, path)
	defer reopened.Close()
	err = reopened.db.QueryRowContext(ctx, `SELECT pet_work_fingerprint FROM agent_inbox WHERE id=?`, inbox.ID).Scan(&fingerprint)
	if err != nil || fingerprint != "saved" {
		t.Fatalf("rerunning migration changed the saved fingerprint: %q, %v", fingerprint, err)
	}
}

func TestLatestPetWorkWakeRequiresSuccessfulUnmixedMainTurn(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	task := createStoreTestTask(t, db)
	now := time.Now().UTC()
	message := domain.Message{ID: "test-wake", TaskID: task.ID, Role: "user", Sender: "aha", Content: "wake", CreatedAt: now}
	round, inbox, _, err := db.EnqueuePetWake(ctx, message, "main", domain.PetWake{Kind: domain.PetWakeAutonomous, WorkFingerprint: "submitted-fingerprint"})
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox.Payload) != 1 || inbox.Payload["wake_kind"] != domain.PetWakeAutonomous {
		t.Fatalf("inbox payload must expose only the structured wake kind: %v", inbox.Payload)
	}
	turn := domain.Turn{
		ID: "wake-turn", TaskID: task.ID, AgentID: "main", Sequence: 1, RoundID: round.ID, InputMessageID: message.ID,
		RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, QueuedAt: now, FinishedAt: now.Add(time.Minute),
		Status: domain.TurnSucceeded, Result: "NOOP", InboxBatchID: "batch",
	}
	if err := db.CreateTurn(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `UPDATE agent_inbox SET status='processed',batch_id=? WHERE id=?`, turn.InboxBatchID, inbox.ID); err != nil {
		t.Fatal(err)
	}
	expect := func(want PetWorkWake) {
		t.Helper()
		if got, err := db.LatestPetWorkWake(ctx, task.ID); err != nil || got != want {
			t.Fatalf("latest wake = %+v, want %+v, err=%v", got, want, err)
		}
	}
	acknowledged := PetWorkWake{TurnID: turn.ID, Fingerprint: "submitted-fingerprint", Reply: "NOOP", FinishedAt: turn.FinishedAt}
	expect(acknowledged)
	for _, status := range []domain.TurnStatus{domain.TurnFailed, domain.TurnStatus("cancelled"), domain.TurnInterrupted, domain.TurnSucceeded} {
		if _, err := db.db.ExecContext(ctx, `UPDATE turns SET status=? WHERE id=?`, status, turn.ID); err != nil {
			t.Fatal(err)
		}
		if status != domain.TurnSucceeded {
			expect(PetWorkWake{})
		}
	}
	expect(acknowledged)

	// A message can be delivered into a running Turn without joining its batch.
	owner := domain.Message{ID: "live-chat", TaskID: task.ID, Role: "user", Sender: "owner", Content: "owner", CreatedAt: now}
	_, item, _, err := db.EnqueueOwnerMessage(ctx, owner, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `UPDATE agent_inbox SET status='processed',delivered_turn_id=? WHERE id=?`, turn.ID, item.ID); err != nil {
		t.Fatal(err)
	}
	expect(PetWorkWake{})
	if _, err := db.RecordPetSilentInspection(ctx, task.ID, now, time.Minute, PetSilentInspection{}, turn.ID); !errors.Is(err, ErrActiveTurn) {
		t.Fatalf("a stale preflight was allowed to write a silent card: %v", err)
	}
}
