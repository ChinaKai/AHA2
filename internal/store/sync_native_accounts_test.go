package store

import (
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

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
	if _, err := db.db.ExecContext(ctx, `DROP TABLE sync_native_aliases;
		ALTER TABLE agy_accounts DROP COLUMN credential_at;
		ALTER TABLE agy_accounts DROP COLUMN label_at;
		ALTER TABLE claude_accounts DROP COLUMN credential_at;
		ALTER TABLE claude_accounts DROP COLUMN label_at;
		DELETE FROM schema_migrations WHERE version=216`); err != nil {
		t.Fatal(err)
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
