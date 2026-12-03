package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestSystemRuntimeWorkspaceMigrationV171(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	host := createStoreTestTask(t, db)
	channel := createChannelHistoryFixture(t, db, host.ID, host.ID).instance
	if _, err := db.EnsureOwnerAssistant(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	// Keep existing rows while recreating the v170 schema.
	if _, err := db.db.ExecContext(ctx, `
		ALTER TABLE owner_assistants DROP COLUMN pet_workspace_id;
		ALTER TABLE channel_instances DROP COLUMN runtime_workspace_id;
		DELETE FROM schema_migrations WHERE version=171;
	`); err != nil {
		t.Fatal(err)
	}
	upgraded := reopenAfterMigration(t, db, path)
	defer upgraded.Close()
	assistant, err := upgraded.OwnerAssistant(ctx, "assistant_default")
	if err != nil || assistant.PetWorkspaceID != "workspace_pet" {
		t.Fatalf("migrated pet selection = %q, %v", assistant.PetWorkspaceID, err)
	}
	instance, err := upgraded.ChannelInstance(ctx, channel.ID)
	if err != nil || instance.ExecutionWorkspaceID() != channel.HostWorkspaceID || instance.HostWorkspaceID != channel.HostWorkspaceID {
		t.Fatalf("migrated channel selection = %#v, %v", instance, err)
	}
	var version int
	if err := upgraded.db.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations WHERE version=171`).Scan(&version); err != nil || version != 1 {
		t.Fatalf("migration record count = %d, %v", version, err)
	}
	if _, err := upgraded.db.ExecContext(ctx, `UPDATE channel_instances SET runtime_workspace_id='missing' WHERE id=?`, channel.ID); err == nil {
		t.Fatal("channel runtime workspace foreign key was not enforced")
	}
}

func TestSystemWorkspaceDeleteProtection(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	task := createStoreTestTask(t, db)
	channel := createChannelHistoryFixture(t, db, task.ID, task.ID).instance
	now := time.Now().UTC()
	remote := domain.Workspace{ID: "custom-runtime", ProjectID: channel.HostProjectID, Name: "Custom",
		Transport: "ssh", Locality: "remote", RootPath: "/tmp/channel", CreatedAt: now, UpdatedAt: now}
	if err := db.CreateWorkspace(ctx, remote); err != nil {
		t.Fatal(err)
	}
	channel.RuntimeWorkspaceID = remote.ID
	channel, err = db.UpdateChannelInstance(ctx, channel, channel.Revision)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]error{channel.HostWorkspaceID: ErrBuiltInWorkspace, remote.ID: ErrActiveRuntimeWorkspace} {
		if err := db.DeleteWorkspaceWithSyncTombstone(ctx, id); !errors.Is(err, want) {
			t.Fatalf("delete %s got %v, want %v", id, err, want)
		}
	}
	channel.RuntimeWorkspaceID = channel.HostWorkspaceID
	if _, err := db.UpdateChannelInstance(ctx, channel, channel.Revision); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteWorkspaceWithSyncTombstone(ctx, remote.ID); err != nil {
		t.Fatal(err)
	}
}
