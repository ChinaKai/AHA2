package channel

// Test databases are disposable; see internal/testsqlite for why they skip fsync.
import (
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/testsqlite"
)

// channelStoreTemplate opens a copy of an already migrated database. Under
// -race, running every migration again takes most of a fixture's time.
// Fixtures that do not test migrations use it.
var channelStoreTemplate = testsqlite.NewTemplate(store.Open)
