package store

import (
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPetWorkbenchIndexesMigration(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "aha2.db")
	legacy, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = legacy.Close() })
	if _, err := legacy.db.ExecContext(ctx, dropNativeAccountSyncSQL+dropTaskUsageVersionsSQL()+`
		DROP TRIGGER task_event_parent;
		DROP TRIGGER task_delete_events;
		DROP INDEX idx_conversation_pet_delegate;
		DROP INDEX idx_turns_finished_at;
		DROP INDEX idx_turns_task_finished_at;
		DROP INDEX idx_turns_pet_insights;
		ALTER TABLE general_settings DROP COLUMN ui_scale;
		ALTER TABLE general_settings DROP COLUMN font_scale;
		DROP INDEX idx_messages_assistant_turn;
		DROP INDEX idx_turns_input_message;
		DROP INDEX idx_rounds_input_message;
		DROP INDEX idx_conversation_channel_receipt;
		DROP INDEX idx_agent_inbox_pending_task;
		DROP INDEX idx_collaboration_batches_open_round;
		DROP TABLE pending_channel_projections;
		DROP TABLE model_cooldowns;
		DROP TABLE channel_group_access;
		DROP TRIGGER browser_window_mode;
		DROP TRIGGER browser_grant_identity;
		DROP INDEX idx_browser_window_task;
		DROP INDEX idx_browser_task_grants_profile_active;
		ALTER TABLE browser_task_grants DROP COLUMN shared_window;
		CREATE UNIQUE INDEX idx_browser_task_grants_profile_active
			ON browser_task_grants(profile_id) WHERE revoked_at='';
		DROP TABLE pending_turn_replies;
		DROP TABLE task_delete_jobs;
		DROP TABLE onboarding_creates;
		ALTER TABLE tasks DROP COLUMN preparation_failed;
		ALTER TABLE tasks DROP COLUMN preparation_interrupted;
		DROP INDEX idx_round_pending_status;
		ALTER TABLE task_rounds DROP COLUMN pending_task_status;
		DROP TABLE pet_work_events;
		DROP TABLE pet_work_items;
		DROP TABLE pet_work_wakes;
		DROP TABLE pet_work_rechecks;
		DROP TABLE pet_task_handbacks;
		DROP INDEX idx_feishu_group_message;
		ALTER TABLE channel_conversation_members DROP COLUMN feishu_bot_app_id;
		DROP TABLE channel_feishu_webhooks;
		DROP TABLE channel_feishu_quota;
		DROP TABLE channel_feishu_hook_rate;
		ALTER TABLE channel_delivery_attempts DROP COLUMN hook_revision;
		ALTER TABLE channel_delivery_attempts DROP COLUMN transport;
		ALTER TABLE channel_delivery_attempts DROP COLUMN app_error;
		ALTER TABLE channel_delivery_attempts DROP COLUMN certainty;
		DROP INDEX idx_conversation_user_claims;
		DROP INDEX idx_turns_diagnostics;
		DROP TABLE browser_task_auto_open;
		DROP INDEX idx_memory_finished;
		DROP INDEX idx_memory_epoch;
		DROP INDEX idx_memory_finalize;
		ALTER TABLE task_memory DROP COLUMN writes_json;
		DELETE FROM schema_migrations WHERE version IN (190,191,192,193,194,195,196,197,198,199,200,201,202,203,204,205,206,207,208,209,210,211,212,213,214);`); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := legacy.db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 189 {
		t.Fatalf("fixture schema version = %d, err = %v", version, err)
	}
	conn := rawConn(t, legacy)
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO tasks(id,project_id,workspace_id,title,original_request,current_goal,status,runtime_config_snapshot_id,created_at,updated_at)
		VALUES('long','p','w','Long','','','active','s','',''),
		      ('delegated','p','w','Delegated','','','completed','s','',''),
		      ('old','p','w','Old','','','active','s','',''),
		      ('unfinished','p','w','Unfinished','','','active','s','','');

		WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<32000)
		INSERT INTO conversation_items(id,task_id,category,kind,summary,created_at,route_kind,from_agent_id)
		SELECT 'owner-'||i,'long','chat','user_message','Owner message','2026-12-01T00:00:00Z','owner_message','owner' FROM seq;
		INSERT INTO conversation_items(id,task_id,category,kind,summary,created_at,route_kind,from_agent_id) VALUES
			('first','delegated','chat','user_message','First','2026-12-02T00:00:00Z','pet_delegate_message','pet'),
			('latest','delegated','chat','user_message','Latest','2026-12-01T00:00:00Z','pet_delegate_message','pet'),
			('wrong-route','delegated','chat','user_message','Wrong route','2026-12-03T00:00:00Z','owner_message','pet'),
			('wrong-sender','delegated','chat','user_message','Wrong sender','2026-12-03T00:00:00Z','pet_delegate_message','owner'),
			('wrong-kind','delegated','chat','assistant_message','Wrong kind','2026-12-03T00:00:00Z','pet_delegate_message','pet');

		INSERT INTO turns(id,task_id,agent_id,sequence,input_message_id,status,runtime_config_snapshot_id,queued_at,finished_at,round_id) VALUES
			('fraction','delegated','sub-001',1,'m','succeeded','s','','2026-12-04T00:00:00.000000001Z','r1'),
			('whole','delegated','main',2,'m','succeeded','s','','2026-12-04T00:00:00Z','r1'),
			('before','old','sub-001',1,'m','succeeded','s','','2026-12-03T23:59:59.999999999Z','r2'),
			('running','old','main',2,'m','running','s','','','r2'),
			('only-running','unfinished','main',1,'m','running','s','','','r3'),
			('exact','long','main',1,'m','succeeded','s','','2026-12-04T00:00:00Z','r4');`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	var appliedAt, reappliedAt string
	const migrationTime = `SELECT applied_at FROM schema_migrations WHERE version=190`
	if err := upgraded.db.QueryRowContext(ctx, migrationTime).Scan(&appliedAt); err != nil || appliedAt == "" {
		t.Fatalf("v190 applied_at = %q, err = %v", appliedAt, err)
	}
	if err := upgraded.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.db.QueryRowContext(ctx, migrationTime).Scan(&reappliedAt); err != nil || reappliedAt != appliedAt {
		t.Fatalf("v190 reapplied_at = %q, want %q, err = %v", reappliedAt, appliedAt, err)
	}

	cutoff := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	for _, check := range []struct {
		query, lookup string
		args          []any
	}{
		{latestPetTaskMessagesQuery(2), "idx_conversation_pet_delegate (task_id=?)", []any{"long", "delegated"}},
		{petTaskMessagesQuery, "idx_conversation_pet_delegate (task_id=?)", []any{"delegated"}},
		{latestTaskTurnFinishesSinceQuery, "idx_turns_finished_at (<expr>>?)", []any{timeString(cutoff)}},
		{latestTaskTurnFinishesQuery(2), "idx_turns_task_finished_at (task_id=?)", []any{"old", "unfinished"}},
	} {
		plan := petInsightsPlan(t, upgraded, check.query, check.args...)
		t.Log(plan)
		if !strings.Contains(plan, check.lookup) || strings.Contains(plan, "USE TEMP B-TREE FOR ORDER BY") {
			t.Errorf("expected indexed lookup %s without an ORDER BY sort:\n%s", check.lookup, plan)
		}
	}

	latest, err := upgraded.LatestPetTaskMessages(ctx, []string{"long", "delegated"})
	if err != nil || len(latest) != 1 || latest["delegated"].ID != "latest" || latest["delegated"].Text != "Latest" {
		t.Fatalf("latest messages = %+v, err = %v", latest, err)
	}
	for _, taskID := range []string{"long", "missing"} {
		if got, err := upgraded.PetTaskMessages(ctx, taskID); err != nil || len(got) != 0 {
			t.Fatalf("message history for %s = %+v, err = %v", taskID, got, err)
		}
	}
	if got, err := upgraded.PetTaskMessages(ctx, "delegated"); err != nil || len(got) != 2 || got[0].ID != "first" || got[1].ID != "latest" {
		t.Fatalf("delegated message history = %+v, err = %v", got, err)
	}

	finishes, err := upgraded.LatestTaskTurnFinishes(ctx, nil, cutoff)
	want := map[string]time.Time{"delegated": cutoff.Add(time.Nanosecond), "long": cutoff}
	if err != nil || !maps.Equal(finishes, want) {
		t.Fatalf("recent finishes = %+v, want %+v, err = %v", finishes, want, err)
	}
	finishes, err = upgraded.LatestTaskTurnFinishes(ctx, []string{"old", "unfinished", "missing", "delegated"}, cutoff)
	want["old"] = cutoff.Add(-time.Nanosecond)
	if err != nil || !maps.Equal(finishes, want) {
		t.Fatalf("recent and progress finishes = %+v, want %+v, err = %v", finishes, want, err)
	}
	if got, err := upgraded.LatestTaskTurnFinishes(ctx, nil, cutoff.Add(time.Second)); err != nil || len(got) != 0 {
		t.Fatalf("empty finish window = %+v, err = %v", got, err)
	}
}
