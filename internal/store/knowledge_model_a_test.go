package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestKnowledgeModelASchemaAndBindings(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	var migrated int
	if err := database.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schema_migrations WHERE version=142`).Scan(&migrated); err != nil || migrated != 1 {
		t.Fatalf("schema v142 missing: count=%d err=%v", migrated, err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-space", Name: "Space", ProjectType: "folder", CreatedAt: now, UpdatedAt: now}
	if err := database.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	stored, err := database.Project(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.KnowledgeState != domain.KnowledgeStateUninitialized {
		t.Fatalf("new project knowledge_state = %q, want uninitialized", stored.KnowledgeState)
	}
	if err := database.SetProjectKnowledgeState(ctx, project.ID, domain.KnowledgeStateReady); err != nil {
		t.Fatal(err)
	}
	stored, err = database.Project(ctx, project.ID)
	if err != nil || stored.KnowledgeState != domain.KnowledgeStateReady {
		t.Fatalf("project state after update = %q err=%v", stored.KnowledgeState, err)
	}
	if err := database.SetProjectKnowledgeState(ctx, "missing-project", domain.KnowledgeStateReady); err == nil {
		t.Fatal("setting state on a missing project must report not found")
	}
}

func TestKnowledgeModelAClassifiesLegacyDedicatedLibrary(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	project := domain.Project{ID: "project_2d75fd0e267704c87d20", Name: "Dedicated", ProjectType: "folder", CreatedAt: now, UpdatedAt: now}
	if err := database.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	lookalike := domain.Project{ID: "project_2d75other", Name: "Lookalike", ProjectType: "folder", CreatedAt: now, UpdatedAt: now}
	if err := database.CreateProject(ctx, lookalike); err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version=144`); err != nil {
		t.Fatal(err)
	}
	if err := database.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	stored, err := database.Project(ctx, project.ID)
	if err != nil || stored.ProjectType != "knowledge" {
		t.Fatalf("project type = %q err=%v", stored.ProjectType, err)
	}
	other, err := database.Project(ctx, lookalike.ID)
	if err != nil || other.ProjectType != "folder" {
		t.Fatalf("same-prefix project type = %q err=%v", other.ProjectType, err)
	}
}

func TestKnowledgeGlobalBindingMigrationFromV145(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	database, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	// Simulate a database that stopped at v145: the table and version row from
	// v146 are absent, and reopening must apply exactly one migration.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `DROP TABLE knowledge_global_bindings`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version=146`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var migrated, tableCount int
	if err := database.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version=146`).Scan(&migrated); err != nil {
		t.Fatal(err)
	}
	if err := database.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='knowledge_global_bindings'`).Scan(&tableCount); err != nil {
		t.Fatal(err)
	}
	if migrated != 1 || tableCount != 1 {
		t.Fatalf("v146 upgrade = migrations:%d tables:%d", migrated, tableCount)
	}
}
