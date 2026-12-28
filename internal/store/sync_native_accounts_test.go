package store

import (
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Remove all v216 changes before constructing an older test database.
const dropNativeAccountSyncSQL = `
	DROP TABLE sync_native_aliases;
	ALTER TABLE agy_accounts DROP COLUMN credential_at;
	ALTER TABLE agy_accounts DROP COLUMN label_at;
	ALTER TABLE claude_accounts DROP COLUMN credential_at;
	ALTER TABLE claude_accounts DROP COLUMN label_at;
	DELETE FROM schema_migrations WHERE version=216;`

func TestNativeAccountSyncUpgradeAndConcurrentEdit(t *testing.T) {
	ctx := t.Context()
	db := openDataRetentionTestStore(t)
	now := time.Now().UTC().Add(-time.Hour)
	if err := db.InsertAgyAccount(ctx, domain.AgyAccount{ID: "a", Email: "a@example.test", Label: "Before", CreatedAt: now, UpdatedAt: now, CredentialRef: "agy-account/a/token", CredentialConfigured: true}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertClaudeAccount(ctx, domain.ClaudeAccount{ID: "c", Email: "c@example.test", Label: "Before", Status: "ready", CreatedAt: now, UpdatedAt: now, CredentialRef: "claude-account/c/credential", CredentialConfigured: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, dropNativeAccountSyncSQL); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 215 {
		t.Fatalf("fixture schema version = %d, want 215, err = %v", version, err)
	}
	for range 2 {
		if err := db.migrateNativeAccountSync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range []string{"agy", "claude"} {
		rows, err := db.NativeAccounts(ctx, kind)
		if err != nil || len(rows) != 1 || !rows[0].CredentialAt.Equal(now) || !rows[0].LabelAt.Equal(now) {
			t.Fatalf("upgrade lost %s timestamps: %v", kind, err)
		}
		previous := rows[0]
		update := previous
		update.Label = "After"
		update.CredentialRef = kind + "-account/" + previous.ID + "/rotated"
		update.LabelAt = now.Add(time.Minute)
		update.CredentialAt = now.Add(2 * time.Minute)
		update.UpdatedAt = update.CredentialAt
		if err := db.SaveNativeSync(ctx, kind, "source", previous.ID, &previous, &update); err != nil {
			t.Fatalf("update migrated %s account: %v", kind, err)
		}
		rows, err = db.NativeAccounts(ctx, kind)
		if err != nil || len(rows) != 1 || rows[0] != update {
			t.Fatalf("migrated %s account did not round-trip: %v", kind, err)
		}
		if got, err := db.NativeAlias(ctx, kind, "source"); err != nil || got != previous.ID {
			t.Fatalf("migrated %s alias missing: %v", kind, err)
		}

		previous = rows[0]
		if err := db.NoteNativeRefresh(ctx, kind, previous.ID, previous.CredentialRef, time.Now()); err != nil {
			t.Fatal(err)
		}
		next := previous
		next.Label = "Stale"
		if err := db.SaveNativeSync(ctx, kind, "other", previous.ID, &previous, &next); err == nil {
			t.Fatal("overwrote concurrent refresh")
		}
		if got, err := db.NativeAlias(ctx, kind, "other"); err != nil || got != "other" {
			t.Fatal("failed transaction left alias")
		}
	}
}
