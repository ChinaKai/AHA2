package app

// Test databases are disposable; see internal/testsqlite for why they skip fsync.
import (
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/testsqlite"
)

// currentSchemaStoreTemplate opens a copy of an already migrated database for
// fixtures that need the current schema but do not test migrations or reopen
// an existing file. Each fixture still opens its copy with store.Open.
var currentSchemaStoreTemplate = testsqlite.NewTemplate(store.Open)
