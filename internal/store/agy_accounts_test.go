package store

import (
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

func TestAgyAccountSoftDeleteMigrationCanReplay(t *testing.T) {
	t.Parallel()
	database := openDataRetentionTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC()
	item := domain.AgyAccount{ID: "account-legacy", Label: "legacy", Email: "legacy@example.test",
		CredentialRef: "agy-account/account-legacy/token", CredentialConfigured: true, CreatedAt: now, UpdatedAt: now}
	if err := database.InsertAgyAccount(ctx, item); err != nil {
		t.Fatal(err)
	}
	// Rebuild the pre-v189 shape: no status column, legacy triggers.
	for _, table := range []string{"tasks", "task_agents", "turns"} {
		for _, event := range []string{"insert", "update"} {
			if _, err := database.db.ExecContext(ctx, `DROP TRIGGER IF EXISTS guard_agy_account_`+table+`_`+event); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := database.db.ExecContext(ctx, `ALTER TABLE agy_accounts DROP COLUMN status`); err != nil {
		t.Fatalf("could not simulate the old schema: %v", err)
	}
	if _, err := database.db.ExecContext(ctx, `CREATE TRIGGER guard_agy_account_tasks_insert BEFORE INSERT ON tasks
		WHEN 0 BEGIN SELECT RAISE(ABORT, 'legacy trigger'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version=189`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := database.migrateAgyAccountSoftDelete(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := database.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master
		WHERE type='trigger' AND name LIKE 'guard_agy_account_%'`).Scan(&count); err != nil || count != 6 {
		t.Fatalf("guard triggers=%d err=%v", count, err)
	}
	got, err := database.AgyAccount(ctx, item.ID)
	if err != nil || got.Status != domain.AgyAccountActive || got.Label != item.Label || got.Email != item.Email {
		t.Fatalf("migration lost legacy account data: %#v err=%v", got, err)
	}
}
