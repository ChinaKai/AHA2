package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestBrowserTaskAutoOpenCRUDAndProfileDeleteCascade(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	task := createStoreTestTask(t, st)
	taskID := task.ID
	now := time.Now().UTC()
	profile := domain.BrowserProfile{
		ID: "browser_profile_auto", Name: "Work Edge", BrowserKind: domain.BrowserKindEdge,
		HostID: "local", State: domain.BrowserProfileStateIdle, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.UpsertBrowserProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}

	// Missing row returns sql.ErrNoRows.
	if _, err := st.BrowserTaskAutoOpen(ctx, taskID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing auto-open err=%v, want sql.ErrNoRows", err)
	}

	// Enabled without profile_id is rejected.
	if _, err := st.UpsertBrowserTaskAutoOpen(ctx, domain.BrowserTaskAutoOpen{
		TaskID: taskID, Enabled: true, ProfileID: "",
	}); err == nil {
		t.Fatal("expected error when enabled without profile_id")
	}

	// Enabled with nonexistent profile is rejected by FK.
	if _, err := st.UpsertBrowserTaskAutoOpen(ctx, domain.BrowserTaskAutoOpen{
		TaskID: taskID, Enabled: true, ProfileID: "missing_profile",
	}); err == nil {
		t.Fatal("expected FK error for nonexistent profile")
	}

	// Enable with valid profile.
	saved, err := st.UpsertBrowserTaskAutoOpen(ctx, domain.BrowserTaskAutoOpen{
		TaskID: taskID, Enabled: true, ProfileID: profile.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !saved.Enabled || saved.ProfileID != profile.ID || saved.UpdatedAt.IsZero() {
		t.Fatalf("saved=%+v", saved)
	}
	got, err := st.BrowserTaskAutoOpen(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || got.ProfileID != profile.ID {
		t.Fatalf("got=%+v", got)
	}

	// Disable while preserving profile_id, and also allow disabling with empty profile_id.
	if _, err := st.UpsertBrowserTaskAutoOpen(ctx, domain.BrowserTaskAutoOpen{
		TaskID: taskID, Enabled: false, ProfileID: profile.ID,
	}); err != nil {
		t.Fatal(err)
	}
	got, err = st.BrowserTaskAutoOpen(ctx, taskID)
	if err != nil || got.Enabled || got.ProfileID != profile.ID {
		t.Fatalf("disabled preserving profile got=%+v err=%v", got, err)
	}
	if _, err := st.UpsertBrowserTaskAutoOpen(ctx, domain.BrowserTaskAutoOpen{
		TaskID: taskID, Enabled: false, ProfileID: "",
	}); err != nil {
		t.Fatal(err)
	}
	got, err = st.BrowserTaskAutoOpen(ctx, taskID)
	if err != nil || got.Enabled || got.ProfileID != "" {
		t.Fatalf("disabled empty profile got=%+v err=%v", got, err)
	}

	// Re-enable, then delete profile -> auto-open row must be cleaned up with no dangling reference.
	if _, err := st.UpsertBrowserTaskAutoOpen(ctx, domain.BrowserTaskAutoOpen{
		TaskID: taskID, Enabled: true, ProfileID: profile.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteBrowserProfile(ctx, profile.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.BrowserTaskAutoOpen(ctx, taskID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("after profile delete err=%v, want sql.ErrNoRows", err)
	}
}

func TestBrowserTaskAutoOpenMigrationFromV207(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "aha2.db")
	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, dropNativeAccountSyncSQL+dropTaskUsageVersionsSQL()+`
		DROP TRIGGER task_event_parent;
		DROP TRIGGER task_delete_events;
		DROP INDEX idx_feishu_group_message;
		ALTER TABLE channel_conversation_members DROP COLUMN feishu_bot_app_id;
		ALTER TABLE channel_feishu_webhooks DROP COLUMN wake_binding_id;
		ALTER TABLE channel_feishu_webhooks DROP COLUMN wake_bot_id;
		DROP INDEX idx_memory_finished;
		DROP INDEX idx_memory_epoch;
		DROP INDEX idx_memory_finalize;
		ALTER TABLE task_memory DROP COLUMN writes_json;
		DROP INDEX idx_turns_usage_timing;
		DROP TABLE browser_task_auto_open;
		DELETE FROM schema_migrations WHERE version IN (208,209,210,211,212,213,214);`); err != nil {
		t.Fatal(err)
	}
	var maxVersion int
	if err := st.db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&maxVersion); err != nil || maxVersion != 207 {
		t.Fatalf("downgraded max version = %d, err = %v", maxVersion, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	if err := upgraded.db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&maxVersion); err != nil || maxVersion < 208 {
		t.Fatalf("upgraded max version = %d, err = %v", maxVersion, err)
	}
	// Verify data_retention catalog includes the new table (not under "other").
	stats, err := upgraded.DatabaseStats(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, cat := range stats.Categories {
		if cat.Key == "other" {
			t.Fatalf("unexpected uncataloged tables in other: %+v", cat.Tables)
		}
		if cat.Key == "metadata" {
			for _, tbl := range cat.Tables {
				if tbl.Name == "browser_task_auto_open" {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatal("browser_task_auto_open missing from metadata database catalog")
	}
}
