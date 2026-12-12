package channel

import (
	"testing"

	"github.com/ChinaKai/AHA2/internal/store"
)

// store.ChannelCreateTaskID took over the create_task Task ID from
// stableID("task", actionID). Existing Tasks keep their IDs, and the setup
// guide relies on the same formula to skip channel-made Tasks.
func TestChannelCreateTaskIDMatchesStableID(t *testing.T) {
	for _, actionID := range []string{"action-1", "pending_0123456789abcdef", ""} {
		if got, want := store.ChannelCreateTaskID(actionID), stableID("task", actionID); got != want {
			t.Fatalf("ChannelCreateTaskID(%q) = %q, stableID = %q", actionID, got, want)
		}
	}
}
