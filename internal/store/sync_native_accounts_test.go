package store

import (
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Recreate the v176 singleton before rolling back v217 and earlier.
// Keep the most recently checked local login just as the old schema did.
const dropAgyUsageByAccountSQL = dropChannelReplyIndexesSQL + `
	ALTER TABLE agy_accounts DROP COLUMN usage_json;
	ALTER TABLE agy_local_usage RENAME TO agy_local_usage_v218;
	CREATE TABLE agy_local_usage (
		id INTEGER PRIMARY KEY CHECK(id=1),
		email TEXT NOT NULL,
		usage_json TEXT NOT NULL
	);
	INSERT INTO agy_local_usage SELECT 1,email,usage_json FROM agy_local_usage_v218 ORDER BY id DESC LIMIT 1;
	DROP TABLE agy_local_usage_v218;
	DELETE FROM schema_migrations WHERE version=218;`

const dropAgyRecoverySQL = dropAgyUsageByAccountSQL + `
	DROP TABLE sync_agy_candidates;
	DROP TABLE sync_agy_recovery;
	DELETE FROM schema_migrations WHERE version=217;`

const dropNativeAccountSyncSQL = dropAgyRecoverySQL + `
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

func TestAgyRecoveryUpgradeAndAtomicCheckpoint(t *testing.T) {
	ctx := t.Context()
	db := openDataRetentionTestStore(t)
	settings := domain.SyncSettings{Scope: "default", Endpoint: "https://center.invalid", DeviceID: "first", IntervalSeconds: 60}
	if err := db.PutSyncSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, dropAgyRecoverySQL); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkSyncApplied(ctx, settings.Scope, domain.SyncObject{IdempotencyKey: "local:agy-recovery:v1:default"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := db.migrateAgyRecovery(ctx); err != nil {
			t.Fatal(err)
		}
	}
	original, err := db.AgyRecovery(ctx, settings)
	if err != nil || original.Through != 0 {
		t.Fatal("legacy marker not carried forward")
	}
	settings.DeviceID = "other"
	if _, err = db.AgyRecovery(ctx, settings); err == nil {
		t.Fatal("reused another device's marker")
	}
	obj := domain.SyncObject{Type: "secret_bundle", ID: "native-account-test", RemoteVersion: "1", IdempotencyKey: "secret_bundle:native-account-test:synthetic", Payload: []byte(`"opaque"`)}
	if err = db.MarkSyncApplied(ctx, settings.Scope, obj, time.Now()); err != nil {
		t.Fatal(err)
	}
	mark, err := db.SyncAppliedWatermark(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p, err := db.StartAgyRecovery(ctx, settings, 123, mark, nil)
	if err != nil {
		t.Fatal(err)
	}
	first, err := db.SaveAgyPage(ctx, p, 100, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.SaveAgyPage(ctx, p, 120, 100, []domain.SyncObject{obj}); err == nil {
		t.Fatal("accepted stale worker")
	}
	if _, err = db.db.ExecContext(ctx, `CREATE TRIGGER stop_page BEFORE UPDATE ON sync_agy_recovery BEGIN SELECT RAISE(ABORT,'test'); END;`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.SaveAgyPage(ctx, first, 123, 100, []domain.SyncObject{obj}); err == nil {
		t.Fatal("missing injected failure")
	}
	got, err := db.AgyRecovery(ctx, settings)
	if err != nil || got.After != 100 || got.Through != 123 {
		t.Fatal("rollback advanced recovery")
	}
	if _, missing, err := db.AgyRecoveryRemaining(ctx, p.ID); err != nil || !missing {
		t.Fatal("uncommitted payload visible")
	}
	if _, err = db.db.ExecContext(ctx, "DROP TRIGGER stop_page"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.SaveAgyPage(ctx, first, 123, 100, []domain.SyncObject{obj}); err != nil {
		t.Fatal(err)
	}
	settings.Endpoint = "https://other.invalid"
	if _, err = db.AgyRecovery(ctx, settings); err == nil {
		t.Fatal("reused another center's checkpoint")
	}
	if state, err := db.SyncState(ctx, "default"); err != nil || state.Cursor != "" {
		t.Fatal("recovery wrote normal cursor")
	}
}
