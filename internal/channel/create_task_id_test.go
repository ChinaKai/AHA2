package channel

import (
	"testing"

	"github.com/ChinaKai/AHA2/internal/store"
)

// store.ChannelCreateTaskID and store.ChannelContinuationTaskID took over the
// channel Task IDs from stableID. Existing Tasks keep their IDs, and the setup
// guide tells channel-made Tasks by this shape (store.IsChannelTaskID).
func TestChannelTaskIDsMatchStableID(t *testing.T) {
	for _, actionID := range []string{"action-1", "pending_0123456789abcdef", ""} {
		got, want := store.ChannelCreateTaskID(actionID), stableID("task", actionID)
		if got != want || !store.IsChannelTaskID(got) {
			t.Fatalf("ChannelCreateTaskID(%q) = %q, stableID = %q", actionID, got, want)
		}
	}
	for _, pair := range [][2]string{{"task_7_abcdef", "inbox-1"}, {"task_0123456789abcdef0123", ""}} {
		got, want := store.ChannelContinuationTaskID(pair[0], pair[1]), stableID("task", "channel-continuation", pair[0], pair[1])
		if got != want || !store.IsChannelTaskID(got) {
			t.Fatalf("ChannelContinuationTaskID(%q, %q) = %q, stableID = %q", pair[0], pair[1], got, want)
		}
	}
	// Continuations made before the inbound message joined the formula.
	if legacy := stableID("task", "channel-continuation", "task_7_abcdef"); !store.IsChannelTaskID(legacy) {
		t.Fatalf("legacy continuation ID %q not recognized", legacy)
	}
}
