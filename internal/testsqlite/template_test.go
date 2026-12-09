package testsqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/testsqlite"
)

func TestTemplateOpensIndependentCurrentStores(t *testing.T) {
	ctx := t.Context()
	var initializations int
	template := testsqlite.NewTemplate(func(ctx context.Context, path string) (*store.Store, error) {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			initializations++
		}
		return store.Open(ctx, path)
	})
	open := func(t *testing.T, path string) *store.Store {
		t.Helper()
		db, err := template.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		})
		return db
	}
	const projectID = "fixture-only"
	t.Run("write and close first copy", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "aha2.db")
		db := open(t, path)
		now := time.Now().UTC()
		if err := db.CreateProject(ctx, domain.Project{ID: projectID, Name: "Fixture only", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
		if _, err := template.Open(ctx, path); !errors.Is(err, os.ErrExist) {
			t.Fatalf("Open on an existing fixture returned %v, want os.ErrExist", err)
		}
		if _, err := db.Project(ctx, projectID); err != nil {
			t.Fatal(err)
		}
	})
	db := open(t, filepath.Join(t.TempDir(), "aha2.db"))
	if initializations != 1 {
		t.Fatalf("initialized %d empty databases, want 1", initializations)
	}
	if _, err := db.Project(ctx, projectID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("second fixture inherited the first fixture's project: %v", err)
	}
	if root, err := db.Knowledge(ctx, store.GlobalKnowledgeRootID); err != nil || !root.IsIndex {
		t.Fatalf("second fixture missed the global knowledge root: %+v, %v", root, err)
	}
	// OpenSecondary checks WAL and the connection's foreign_keys and busy_timeout.
	secondary, err := db.OpenSecondary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := secondary.Close(); err != nil {
		t.Fatal(err)
	}
}
