package httpapi

// Test databases are disposable; see internal/testsqlite for why they skip fsync.
import (
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/testsqlite"
)

var currentSchemaStoreTemplate = testsqlite.NewTemplate(store.Open)
