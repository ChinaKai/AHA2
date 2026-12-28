package sync

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestKnowledgeLibraryContainerBindingAndDeletionStayLocal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	open := func() *store.Store {
		database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { database.Close() })
		return database
	}
	source, destination := open(), open()
	now := time.Now().UTC()
	target := domain.Project{ID: "project-target", Name: "Target", ProjectType: "folder", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	container := domain.Project{ID: "project-library", Name: "Library", ProjectType: "knowledge", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	if err := source.CreateProject(ctx, target); err != nil {
		t.Fatal(err)
	}
	if err := source.CreateProject(ctx, container); err != nil {
		t.Fatal(err)
	}
	library, err := source.KnowledgeLibrary(ctx, "library_"+container.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.BindKnowledgeLibrary(ctx, library.ID, target.ID, "project", now); err != nil {
		t.Fatal(err)
	}
	if err := source.CreateSkill(ctx, domain.Skill{
		ID: "skill-library", PackageSlug: "skill-library", Scope: "project", ProjectID: container.ID,
		Name: "Library skill", Description: "Bound skill", Instructions: "Use the bound skill.",
		Version: 1, Status: "active", Enabled: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		objects, err := ExportBusinessObjectsForDevice(ctx, source, "device-source")
		if err != nil {
			t.Fatal(err)
		}
		targetSeen := false
		for _, obj := range objects {
			if retiredObject(obj) || obj.ID == container.ID {
				t.Fatalf("library object exported: %s %s", obj.Type, obj.ID)
			}
			if obj.Type == TypeProject && obj.ID == target.ID {
				targetSeen = true
			}
			if err := applyBusinessObject(ctx, destination, obj); err != nil {
				t.Fatal(err)
			}
		}
		if !targetSeen {
			t.Fatal("normal project missing")
		}
		if _, err := destination.Project(ctx, container.ID); err != sql.ErrNoRows {
			t.Fatal("container synced")
		}
	}
	check()
	if _, err := source.UnbindKnowledgeLibrary(ctx, library.ID); err != nil {
		t.Fatal(err)
	}
	check()
	if _, err := source.DeleteKnowledgeLibrary(ctx, library.ID); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestKnowledgeContainerDeletionWithoutLegacyRoot(t *testing.T) {
	ctx := t.Context()
	db := businessStore(t)
	db.SetLegacyKnowledgeRootsGuard(func(string) bool { return false })
	for _, id := range []string{"library-delete", "graph-delete"} {
		now := time.Now().UTC()
		if err := db.CreateProject(ctx, domain.Project{ID: id, ProjectType: "knowledge", Name: id, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
		if id == "library-delete" {
			if _, err := db.DeleteKnowledgeLibrary(ctx, "library_"+id); err != nil {
				t.Fatal(err)
			}
		} else if err := db.DeleteProjectWithSyncTombstone(ctx, id); err != nil {
			t.Fatal(err)
		}
		if portable, err := db.PortableSyncProject(ctx, id); err != nil || portable {
			t.Fatalf("library delete became a project event: %v", err)
		}
	}
	if objects, err := ExportBusinessObjectsForDevice(ctx, db, "source"); err != nil || len(objects) != 0 {
		t.Fatalf("unexpected rootless export: %d %v", len(objects), err)
	}
}
