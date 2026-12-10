package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestRuntimeSnapshotFallbackMarkerRoundTripAndMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	database, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-fallback-marker", Name: "Marker", ProjectType: "folder", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-fallback-marker", ProjectID: project.ID, Name: "Local", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	env := domain.EnvGroup{
		ID: "env-fallback-marker", Name: "Marker", ProviderID: "provider-marker", Backend: "stub", Revision: 1,
		Environment: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-fallback-marker", DisplayName: "Marker", ProviderID: "provider-marker", Backend: "stub",
		WireModel: "marker", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now,
	}
	snapshot := domain.RuntimeConfigSnapshot{
		ID: "runtime-fallback-marker", WorkspaceID: workspace.ID, Backend: "stub", ModelID: model.ID,
		WireModel: model.WireModel, EnvGroupID: env.ID, EnvGroupRevision: 1, PermissionsJSON: "{}",
		Fallback: true, CreatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertEnvGroup(ctx, env) },
		func() error { return database.UpsertModel(ctx, model) },
		func() error { return database.CreateRuntimeSnapshot(ctx, snapshot) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	stored, err := database.RuntimeSnapshot(ctx, snapshot.ID)
	if err != nil || !stored.Fallback {
		t.Fatalf("fallback marker=%#v err=%v", stored, err)
	}
	for _, query := range []string{
		`ALTER TABLE runtime_config_snapshots DROP COLUMN fallback`,
		`DELETE FROM schema_migrations WHERE version=187`,
	} {
		if _, err := database.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	upgraded, err := reopened.RuntimeSnapshot(ctx, snapshot.ID)
	if err != nil || upgraded.Fallback {
		t.Fatalf("upgraded snapshot=%#v err=%v", upgraded, err)
	}
	var applied int
	if err := reopened.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version=187`).Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("schema v187 rows=%d err=%v", applied, err)
	}
}
