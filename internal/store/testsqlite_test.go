package store

// Test databases are disposable; see internal/testsqlite for why they skip fsync.
import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ChinaKai/AHA2/internal/testsqlite"
)

var currentSchemaStoreTemplate = testsqlite.NewTemplate(Open)

func openCurrentSchemaTestStore(t *testing.T, ctx context.Context) *Store {
	t.Helper()
	database, err := currentSchemaStoreTemplate.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}
