package app

import (
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func groupInboxItem(id, conversationID, threadID string) domain.AgentInboxItem {
	return domain.AgentInboxItem{ID: id, SourceKind: "owner_message", Payload: map[string]any{
		"channel_context": map[string]any{
			"endpoint": domain.ChannelEndpointGroupDigitalHuman, "conversation_id": conversationID,
			"thread_id": threadID, "chat_display_name": "研发群",
		},
	}}
}

func batchIDs(items []domain.AgentInboxItem) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

// Concurrent questions from two groups (same name, same topic ID) and the Web
// arrive together. One Turn takes one group source; the rest stay pending.
func TestSelectInboxBatchSplitsGroupSources(t *testing.T) {
	web := domain.AgentInboxItem{ID: "web", SourceKind: "owner_message", Payload: map[string]any{}}
	private := domain.AgentInboxItem{ID: "dm", SourceKind: "owner_message", Payload: map[string]any{
		"channel_context": map[string]any{"endpoint": domain.ChannelEndpointAssistantDM, "conversation_id": "dm"},
	}}
	items := []domain.AgentInboxItem{
		groupInboxItem("a1", "group-a", "t1"),
		web,
		groupInboxItem("b1", "group-b", "t1"),
		groupInboxItem("a2", "group-a", "t1"),
		groupInboxItem("a-other-topic", "group-a", "t2"),
		private,
	}
	input := append([]domain.AgentInboxItem(nil), items...)
	if got := batchIDs(selectInboxBatch(input)); strings.Join(got, ",") != "a1,web,a2,dm" {
		t.Fatalf("group batch=%v", got)
	}
	// The scheduler must not reorder or overwrite the claimed list it passed.
	for i := range items {
		if input[i].ID != items[i].ID {
			t.Fatalf("selectInboxBatch mutated its input at %d: %s", i, input[i].ID)
		}
	}
	// A Web head still batches with the first group (single-group Tasks keep
	// their old batching); the second group waits.
	rest := []domain.AgentInboxItem{web, groupInboxItem("b1", "group-b", "t1"), private, groupInboxItem("a3", "group-a", "t1")}
	if got := batchIDs(selectInboxBatch(rest)); strings.Join(got, ",") != "web,b1,dm" {
		t.Fatalf("web batch=%v", got)
	}
	if got := batchIDs(selectInboxBatch([]domain.AgentInboxItem{groupInboxItem("a3", "group-a", "t1")})); strings.Join(got, ",") != "a3" {
		t.Fatalf("second group batch=%v", got)
	}
}
