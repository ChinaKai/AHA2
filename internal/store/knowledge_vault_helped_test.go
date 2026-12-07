package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestMigrateVaultHelpedFrom178IsIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	database, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	if _, err := database.db.ExecContext(ctx, `
		DROP TABLE knowledge_vault_helped_counts;
		DROP TABLE knowledge_vault_helped_keys;
		ALTER TABLE knowledge_vault_settings DROP COLUMN helped_backfilled;
		DELETE FROM schema_migrations WHERE version=179;`); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	votes := []VaultHelpedFeedback{
		{EntryID: "entry", TaskID: "task", Key: "first", Result: []byte("{}"), At: "2026-08-18T00:00:00Z"},
		{EntryID: "entry", TaskID: "task", Key: "first", Result: []byte("{}"), At: "2026-08-19T00:00:00Z"},
		{EntryID: "entry", At: "2026-08-18T02:00:00Z"},
	}
	if _, err := database.RecordVaultHelped(ctx, VaultHelpedFeedback{EntryID: "entry", At: "2026-08-20T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := database.migrateVaultHelped(ctx); err != nil {
			t.Fatal(err)
		}
		if err := database.BackfillVaultHelped(ctx, votes); err != nil {
			t.Fatal(err)
		}
	}
	var got int
	var last string
	err = database.db.QueryRowContext(ctx, `SELECT helped_count,last_helped_at FROM knowledge_vault_helped_counts WHERE entry_id='entry'`).Scan(&got, &last)
	if err != nil || got != 3 || last != "2026-08-20T00:00:00Z" {
		t.Fatalf("count = %d, last = %q, err = %v", got, last, err)
	}
}
