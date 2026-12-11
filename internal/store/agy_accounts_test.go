package store

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestAgyAccountSoftDeletionIgnoresHistoricalReferences(t *testing.T) {
	t.Parallel()
	database := openDataRetentionTestStore(t)
	task := createStoreTestTask(t, database)
	ctx := t.Context()
	now := time.Now().UTC()
	account := domain.AgyAccount{ID: "account-used", Label: "Used account", Email: "synthetic@example.test",
		CredentialRef: "agy-account/account-used/token", CredentialConfigured: true, CreatedAt: now, UpdatedAt: now}
	if err := database.InsertAgyAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	snapshot, err := database.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.ID, snapshot.Backend, snapshot.AgyAccountID = "snapshot-used", "agy", account.ID
	if err := database.CreateRuntimeSnapshot(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	// Bind the snapshot to a history Task, Agent and Turn, and record a
	// backend session that used the account. None of these block deletion.
	if err := database.UpdateTaskRuntimeSnapshot(ctx, task.ID, snapshot.ID, timeString(now)); err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateTaskAgentSnapshot(ctx, task.ID, "main", snapshot.ID, false, now); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertBackendSession(ctx, domain.BackendSession{
		ID: domain.NewID("session"), TaskID: task.ID, AgentID: "main", WorkspaceID: task.WorkspaceID,
		Backend: "agy", ModelID: snapshot.ModelID, EnvGroupRevision: 1, AgyAccountID: account.ID,
		ProviderSession: domain.NewID("provider"), Status: "active", LastUsedAt: now, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	item, err := database.MarkAgyAccountForDeletion(ctx, account.ID)
	if err != nil || !item.DeletionPending {
		t.Fatalf("historical references blocked deletion: %v", err)
	}
	if err := database.FinishAgyAccountDeletion(ctx, account.ID); err != nil {
		t.Fatal(err)
	}
	deleted, err := database.AgyAccount(ctx, account.ID)
	if err != nil || deleted.Status != domain.AgyAccountDeleted || deleted.DeletionPending ||
		deleted.Label != account.Label || deleted.Email != account.Email || deleted.CredentialConfigured {
		t.Fatalf("soft-deleted account lost history or stayed selectable: %#v err=%v", deleted, err)
	}
	if items, err := database.ListAgyAccounts(ctx); err != nil || len(items) != 0 {
		t.Fatalf("deleted account still listed: %v", err)
	}
	if items, err := database.ListAgyAccountsIncludingDeleted(ctx); err != nil || len(items) != 1 {
		t.Fatalf("deleted account row disappeared from history: %v", err)
	}
	if stored, err := database.RuntimeSnapshot(ctx, snapshot.ID); err != nil || stored.AgyAccountID != account.ID {
		t.Fatalf("historical snapshot lost its account reference: %v", err)
	}
	// A new Turn cannot attach a snapshot that points at the deleted account.
	late, err := database.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	late.ID, late.Backend, late.AgyAccountID = "snapshot-late", "agy", account.ID
	if err := database.CreateRuntimeSnapshot(ctx, late); err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateTaskRuntimeSnapshot(ctx, task.ID, late.ID, timeString(now)); err == nil ||
		!strings.Contains(err.Error(), "selected agy account is unavailable") {
		t.Fatal("a deleted account could be attached to a new Turn")
	}
}

func TestAgyAccountSoftDeletionReleasesCredentialReferences(t *testing.T) {
	t.Parallel()
	database := openDataRetentionTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC()
	for _, id := range []string{"account-a", "account-b"} {
		account := domain.AgyAccount{ID: id, Label: id, Email: id + "@example.test",
			CredentialRef: "agy-account/" + id + "/token", CredentialConfigured: true, CreatedAt: now, UpdatedAt: now}
		if err := database.InsertAgyAccount(ctx, account); err != nil {
			t.Fatal(err)
		}
		if _, err := database.MarkAgyAccountForDeletion(ctx, id); err != nil {
			t.Fatal(err)
		}
		if err := database.FinishAgyAccountDeletion(ctx, id); err != nil {
			t.Fatalf("finishing %s collided with another deleted credential: %v", id, err)
		}
	}
	// The original unique value is free again, as a fresh import would need.
	if _, err := database.db.ExecContext(ctx, `INSERT INTO agy_accounts (id,label,email,status,credential_ref,credential_configured,deletion_pending,created_at,updated_at)
		VALUES ('account-c','c','c@example.test','active','agy-account/account-a/token',1,0,?,?)`, timeString(now), timeString(now)); err != nil {
		t.Fatalf("deleted credential reference was not released: %v", err)
	}
	// Repeating the finish is a no-op, not an error or a resurrection.
	if err := database.FinishAgyAccountDeletion(ctx, "account-a"); err != nil {
		t.Fatal(err)
	}
	if items, err := database.ListAgyAccounts(ctx); err != nil || len(items) != 1 || items[0].ID != "account-c" {
		t.Fatalf("unexpected selectable accounts: %#v err=%v", items, err)
	}
}

func TestAgySessionReuseRequiresSameAccount(t *testing.T) {
	t.Parallel()
	database := openDataRetentionTestStore(t)
	task := createStoreTestTask(t, database)
	ctx := t.Context()
	snapshot, err := database.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	for i, accountID := range []string{"", "account-a", "account-b"} {
		session := domain.BackendSession{
			ID: domain.NewID("session"), TaskID: task.ID, AgentID: "main", WorkspaceID: task.WorkspaceID,
			Backend: "agy", ModelID: snapshot.ModelID, EnvGroupRevision: 1,
			AgyAccountID: accountID, ProviderSession: domain.NewID("provider"), Status: "active",
			LastUsedAt: time.Now().Add(time.Duration(i) * time.Minute), CreatedAt: time.Now(),
		}
		if err := database.UpsertBackendSession(ctx, session); err != nil {
			t.Fatal(err)
		}
		got, err := database.ReusableBackendSessionForAccounts(ctx, task.ID, "main", task.WorkspaceID, "agy", session.ModelID, 1, "", accountID, "", "")
		if err != nil || got.ID != session.ID || got.AgyAccountID != accountID {
			t.Fatalf("wrong runtime account reused: %v", err)
		}
	}
	// A newer managed session must never win for a Task using host login.
	got, err := database.ReusableBackendSession(ctx, task.ID, "main", task.WorkspaceID, "agy", snapshot.ModelID, 1, "", "")
	if err != nil || got.AgyAccountID != "" {
		t.Fatalf("default login took over a managed agy session: %v", err)
	}
}

func TestAgyAccountMigrationCanReplay(t *testing.T) {
	t.Parallel()
	database := openDataRetentionTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC()
	item := domain.AgyAccount{
		ID: "account-replay", Email: "synthetic@example.test", Label: "replay",
		CredentialRef: "agy-account/account-replay/token", CredentialConfigured: true,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := database.InsertAgyAccount(ctx, item); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := database.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version=175`); err != nil {
			t.Fatal(err)
		}
		if err := database.migrateAgyAccounts(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got, err := database.AgyAccount(ctx, item.ID)
	if err != nil || got.CredentialRef != item.CredentialRef || !got.CredentialConfigured {
		t.Fatalf("migration replay lost account metadata: %v", err)
	}
}

func TestAgyAccountSoftDeleteMigrationReplacesLegacyTriggers(t *testing.T) {
	t.Parallel()
	database := openDataRetentionTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC()
	item := domain.AgyAccount{ID: "account-legacy", Label: "legacy", Email: "legacy@example.test",
		CredentialRef: "agy-account/account-legacy/token", CredentialConfigured: true, CreatedAt: now, UpdatedAt: now}
	if err := database.InsertAgyAccount(ctx, item); err != nil {
		t.Fatal(err)
	}
	// Rebuild the exact pre-v189 shape: no status column and the six legacy
	// triggers copied from the base schema.
	for _, table := range []string{"tasks", "task_agents", "turns"} {
		for _, event := range []struct{ name, clause string }{
			{"insert", "INSERT"}, {"update", "UPDATE OF runtime_config_snapshot_id"},
		} {
			if _, err := database.db.ExecContext(ctx, `DROP TRIGGER IF EXISTS guard_agy_account_`+table+`_`+event.name); err != nil {
				t.Fatal(err)
			}
			legacy := fmt.Sprintf(`
				CREATE TRIGGER IF NOT EXISTS guard_agy_account_%s_%s BEFORE %s ON %s
				WHEN EXISTS (
					SELECT 1 FROM runtime_config_snapshots snapshot
					WHERE snapshot.id=NEW.runtime_config_snapshot_id AND snapshot.agy_account_id<>''
					  AND NOT EXISTS(SELECT 1 FROM agy_accounts
							WHERE id=snapshot.agy_account_id AND deletion_pending=0)
				)
				BEGIN SELECT RAISE(ABORT, 'selected agy account is unavailable'); END`,
				table, event.name, event.clause, table)
			if _, err := database.db.ExecContext(ctx, legacy); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := database.db.ExecContext(ctx, `ALTER TABLE agy_accounts DROP COLUMN status`); err != nil {
		t.Fatalf("could not simulate the old schema: %v", err)
	}
	if _, err := database.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version=189`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := database.migrateAgyAccountSoftDelete(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Every guard was replaced, not merely skipped by IF NOT EXISTS.
	rows, err := database.db.QueryContext(ctx, `SELECT sql FROM sqlite_master
		WHERE type='trigger' AND name LIKE 'guard_agy_account_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	triggerCount := 0
	for rows.Next() {
		var statement string
		if err := rows.Scan(&statement); err != nil {
			t.Fatal(err)
		}
		triggerCount++
		if !strings.Contains(statement, "status='active'") {
			t.Fatalf("legacy trigger was not replaced: %s", statement)
		}
	}
	if err := rows.Err(); err != nil || triggerCount != 6 {
		t.Fatalf("guard triggers=%d err=%v", triggerCount, err)
	}
	// The legacy row survived the column rebuild as an active account.
	got, err := database.AgyAccount(ctx, item.ID)
	if err != nil || got.Status != domain.AgyAccountActive || got.Label != item.Label || got.Email != item.Email {
		t.Fatalf("migration lost legacy account data: %#v err=%v", got, err)
	}

	// The upgraded guards must refuse a soft-deleted account from every path.
	if _, err := database.MarkAgyAccountForDeletion(ctx, item.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.FinishAgyAccountDeletion(ctx, item.ID); err != nil {
		t.Fatal(err)
	}
	task := createStoreTestTask(t, database)
	snapshot, err := database.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.ID, snapshot.Backend, snapshot.AgyAccountID = "snapshot-deleted", "agy", item.ID
	if err := database.CreateRuntimeSnapshot(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	expectGuard := func(label string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "selected agy account is unavailable") {
			t.Fatalf("%s accepted a soft-deleted agy account: %v", label, err)
		}
	}
	_, err = database.db.ExecContext(ctx, `INSERT INTO tasks
		(id,project_id,workspace_id,title,original_request,current_goal,status,runtime_config_snapshot_id,created_at,updated_at)
		VALUES ('guarded-task',?,?,'guarded','request','goal','active',?,?,?)`,
		task.ProjectID, task.WorkspaceID, snapshot.ID, timeString(now), timeString(now))
	expectGuard("tasks insert", err)
	expectGuard("tasks update", database.UpdateTaskRuntimeSnapshot(ctx, task.ID, snapshot.ID, timeString(now)))
	_, err = database.db.ExecContext(ctx, `INSERT INTO task_agents
		(task_id,agent_id,role,status,title,runtime_config_snapshot_id,inherit_main,last_read_sequence,created_at,updated_at)
		VALUES (?,'guarded','sub','idle','',?,0,0,?,?)`,
		task.ID, snapshot.ID, timeString(now), timeString(now))
	expectGuard("task_agents insert", err)
	expectGuard("task_agents update", database.UpdateTaskAgentSnapshot(ctx, task.ID, "main", snapshot.ID, false, now))
	if _, err := database.db.ExecContext(ctx, `INSERT INTO messages(id,task_id,role,sender,content,created_at)
		VALUES ('guarded-message',?,'user','owner','test',?)`, task.ID, timeString(now)); err != nil {
		t.Fatal(err)
	}
	_, err = database.db.ExecContext(ctx, `INSERT INTO turns
		(id,task_id,agent_id,sequence,input_message_id,status,runtime_config_snapshot_id,queued_at)
		VALUES ('guarded-turn',?,'main',999,'guarded-message','queued',?,?)`,
		task.ID, snapshot.ID, timeString(now))
	expectGuard("turns insert", err)
	if _, err := database.db.ExecContext(ctx, `INSERT INTO turns
		(id,task_id,agent_id,sequence,input_message_id,status,runtime_config_snapshot_id,queued_at)
		VALUES ('movable-turn',?,'main',1000,'guarded-message','queued',?,?)`,
		task.ID, task.RuntimeConfigSnapshotID, timeString(now)); err != nil {
		t.Fatal(err)
	}
	_, err = database.db.ExecContext(ctx, `UPDATE turns SET runtime_config_snapshot_id=? WHERE id='movable-turn'`, snapshot.ID)
	expectGuard("turns update", err)
}
