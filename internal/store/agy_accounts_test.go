package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestAgyAccountDeletionGuardsTaskAndAgentReferences(t *testing.T) {
	t.Parallel()
	database := openDataRetentionTestStore(t)
	task := createStoreTestTask(t, database)
	ctx := t.Context()
	now := time.Now().UTC()
	for _, tc := range []struct {
		id   string
		bind func(string) error
	}{
		{"task", func(snapshot string) error {
			return database.UpdateTaskRuntimeSnapshot(ctx, task.ID, snapshot, timeString(now))
		}},
		{"agent", func(snapshot string) error {
			return database.UpdateTaskAgentSnapshot(ctx, task.ID, "main", snapshot, false, now)
		}},
		{"orphan", nil},
	} {
		t.Run(tc.id, func(t *testing.T) {
			account := domain.AgyAccount{ID: tc.id, Label: tc.id, Email: "synthetic@example.test", CredentialRef: "agy-account/" + tc.id + "/token",
				CredentialConfigured: true, CreatedAt: now, UpdatedAt: now}
			if err := database.InsertAgyAccount(ctx, account); err != nil {
				t.Fatal(err)
			}
			snapshot, err := database.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
			if err != nil {
				t.Fatal(err)
			}
			snapshot.ID, snapshot.Backend, snapshot.AgyAccountID = "snapshot-"+tc.id, "agy", account.ID
			if err := database.CreateRuntimeSnapshot(ctx, snapshot); err != nil {
				t.Fatal(err)
			}
			if tc.bind != nil {
				if err := tc.bind(snapshot.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := database.MarkAgyAccountForDeletion(ctx, account.ID); !errors.Is(err, ErrAgyAccountInUse) {
					t.Fatalf("expected reference protection: %v", err)
				}
				return
			}
			if item, err := database.MarkAgyAccountForDeletion(ctx, account.ID); err != nil || !item.DeletionPending {
				t.Fatalf("unattached snapshot blocked deletion: %v", err)
			}
			if err := database.UpdateTaskRuntimeSnapshot(ctx, task.ID, snapshot.ID, timeString(now)); err == nil ||
				!strings.Contains(err.Error(), "selected agy account is unavailable") {
				t.Fatal("can attach a snapshot after its account has been marked for deletion")
			}
		})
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
	if _, err := database.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version=175`); err != nil {
		t.Fatal(err)
	}
	if err := database.migrateAgyAccounts(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := database.AgyAccount(ctx, item.ID)
	if err != nil || got.CredentialRef != item.CredentialRef || !got.CredentialConfigured {
		t.Fatalf("migration replay lost account metadata: %v", err)
	}
}
