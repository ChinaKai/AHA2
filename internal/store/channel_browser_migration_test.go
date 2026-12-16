package store

import (
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Each branch may have already written data while the other migration was
// absent. In particular, MAX(version)=204 says nothing about shared_window.
func TestChannelProjectionBrowserMigration(t *testing.T) {
	for _, from := range []string{"v202", "v203-only", "v204-only"} {
		t.Run(from, func(t *testing.T) {
			f := newMultiGroupFixture(t)
			db, ctx := f.database, f.ctx
			reopen := func() {
				t.Helper()
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				next, err := Open(ctx, f.path)
				if err != nil {
					t.Fatal(err)
				}
				db = next
				t.Cleanup(func() { next.Close() })
			}
			// Only SQLite rows. Neither a browser host nor a plugin is started.
			for _, id := range []string{"exclusive", "windows"} {
				if err := db.UpsertBrowserProfile(ctx, domain.BrowserProfile{ID: id, Name: id, BrowserKind: "edge", HostID: "fixture", State: "ready"}); err != nil {
					t.Fatal(err)
				}
				if err := db.CreateBrowserSession(ctx, domain.BrowserSession{ID: "session-" + id, ProfileID: id, HostID: "fixture", State: "ready", StartedAt: f.now}); err != nil {
					t.Fatal(err)
				}
			}
			legacy := createStoreTestTask(t, db)
			grant := func(id, profile, task string, shared bool) {
				t.Helper()
				if err := db.CreateBrowserTaskGrant(ctx, domain.BrowserTaskGrant{
					ID: id, TaskID: task, ProfileID: profile, SessionID: "session-" + profile, SharedWindow: shared,
					Capabilities: []string{"snapshot"}, ExpiresAt: f.now.Add(time.Hour),
				}); err != nil {
					t.Fatal(err)
				}
			}
			windows := func() {
				grant("left", "windows", f.taskOne.ID, true)
				grant("right", "windows", f.taskTwo.ID, true)
			}
			grant("legacy", "exclusive", legacy.ID, false)
			projectionSQL(t, db, `UPDATE channel_instances SET config_json='{"notify_task_status":1}'`)
			if err := db.EnsureOwnerGlobalSubscription(ctx, f.instanceA.ID, f.privateA.ID, f.now); err != nil {
				t.Fatal(err)
			}
			if _, err := db.AppendEvent(ctx, domain.Event{ID: "unmarked", AggregateType: "task", AggregateID: f.taskOne.ID, Type: "round_completed", OccurredAt: f.now}); err != nil {
				t.Fatal(err)
			}
			stage := func() {
				stageProjection(t, db, domain.ChannelSourceEvent{ID: "original", SourceKey: "original", TaskID: f.taskOne.ID, RoundID: "round",
					EventClass: "status", EventType: "waiting_user", OccurredAt: f.now,
					SemanticPayload: map[string]any{"task_id": f.taskOne.ID, "status": "waiting_user"}})
				// A second eligible DM created later must not acquire this notice.
				if err := db.EnsureOwnerGlobalSubscription(ctx, f.instanceB.ID, f.privateB.ID, f.now); err != nil {
					t.Fatal(err)
				}
			}

			if from != "v203-only" {
				projectionSQL(t, db, `DROP TRIGGER browser_window_mode;
					DROP TRIGGER browser_grant_identity;
					DROP INDEX idx_browser_window_task;
					DROP INDEX idx_browser_task_grants_profile_active;
					ALTER TABLE browser_task_grants DROP COLUMN shared_window;
					CREATE UNIQUE INDEX idx_browser_task_grants_profile_active ON browser_task_grants(profile_id) WHERE revoked_at='';
					DELETE FROM schema_migrations WHERE version=203;`)
			} else {
				windows()
			}
			if from != "v204-only" {
				projectionSQL(t, db, `DROP TABLE pending_channel_projections; DELETE FROM schema_migrations WHERE version=204;`)
			} else {
				stage()
			}
			if (migrationVersionCount(t, db, 203) == 1) != (from == "v203-only") || (migrationVersionCount(t, db, 204) == 1) != (from == "v204-only") {
				t.Fatal("wrong pre-upgrade versions")
			}

			for pass := range 2 {
				reopen()
				projectionCount(t, db, 2, "SELECT count(*) FROM schema_migrations WHERE version IN (203,204)")
				projectionCount(t, db, 1, "SELECT count(*) FROM pragma_table_info('browser_task_grants') WHERE name='shared_window'")
				projectionCount(t, db, 2, `SELECT count(*) FROM sqlite_schema WHERE type='index' AND name IN ('idx_browser_task_grants_profile_active','idx_browser_window_task') AND sql LIKE '%shared_window%'`)
				projectionCount(t, db, 2, `SELECT count(*) FROM sqlite_schema WHERE type='trigger' AND name IN ('browser_window_mode','browser_grant_identity')`)
				projectionCount(t, db, 1, `SELECT count(*) FROM sqlite_schema WHERE type='index' AND name='idx_pending_channel_task' AND tbl_name='pending_channel_projections'`)
				if pass == 0 && from != "v203-only" {
					windows()
				}
				if pass == 0 && from != "v204-only" {
					projectionCount(t, db, 0, "SELECT count(*) FROM pending_channel_projections")
					stage()
				}
				projectionCount(t, db, 3, `SELECT count(*) FROM browser_task_grants WHERE revoked_at='' AND capabilities_json='["snapshot"]'
					AND ((id='legacy' AND task_id=? AND shared_window=0 AND profile_id='exclusive')
					OR (shared_window=1 AND profile_id='windows' AND session_id='session-windows'
						AND ((id='left' AND task_id=?) OR (id='right' AND task_id=?))))`, legacy.ID, f.taskOne.ID, f.taskTwo.ID)
				projectionCount(t, db, 0, "SELECT count(*) FROM pragma_foreign_key_check")
				projectionCount(t, db, 1, "SELECT count(*) FROM events WHERE id='unmarked'")
				projectionCount(t, db, 1, "SELECT count(*) FROM pending_channel_projections WHERE id='original'")
				projectionCount(t, db, 0, "SELECT count(*) FROM channel_source_events")
				projectionCount(t, db, 0, "SELECT count(*) FROM channel_delivery_outbox")
			}
			for range 2 {
				if err := db.ProjectPendingChannel(ctx, "original"); err != nil {
					t.Fatal(err)
				}
				reopen()
			}
			projectionCount(t, db, 0, "SELECT count(*) FROM pending_channel_projections")
			projectionCount(t, db, 1, "SELECT count(*) FROM channel_source_events")
			projectionCount(t, db, 1, "SELECT count(*) FROM channel_delivery_outbox")
			rows, err := db.ClaimChannelDeliveries(ctx, f.instanceA.ID, 10, f.now.Add(time.Minute), time.Minute)
			if err != nil || len(rows) != 1 || rows[0].ConversationID != f.privateA.ID || rows[0].Target["receive_id"] != f.privateA.ExternalChatID || rows[0].SemanticPayload["task_id"] != f.taskOne.ID || rows[0].SemanticPayload["status"] != "waiting_user" {
				t.Fatalf("wrong delivery after upgrade: %v %v", rows, err)
			}
		})
	}
}
