package store

import (
	"context"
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
