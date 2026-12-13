package store

import (
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// After terminal cleanup released a finished Task's groups, a mention in
// group A is stored without a route. Continuing A must move that triggering
// receipt to the continuation, so it can anchor replies in the original
// topic; group B's receipts stay with the finished Task.
func TestContinuationAfterTerminalCleanupMovesTheTriggerReceipt(t *testing.T) {
	f := newMultiGroupFixture(t)
	for i, conversation := range []domain.ChannelConversation{f.groupA1, f.groupB1} {
		if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: conversation.ID, SharedContextAcknowledged: i > 0, RequireSharedContextAck: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.database.db.ExecContext(f.ctx, `UPDATE tasks SET status='completed' WHERE id=?`, f.taskOne.ID); err != nil {
		t.Fatal(err)
	}
	routes := map[string]domain.ChannelTaskRoute{}
	for _, conversation := range []domain.ChannelConversation{f.groupA1, f.groupB1} {
		route, err := f.database.ActiveChannelTaskRoute(f.ctx, conversation.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.database.ExitTerminalChannelTaskRoute(f.ctx, route.ID, f.taskOne.ID, f.now); err != nil {
			t.Fatal(err)
		}
		routes[conversation.ID] = route
	}
	receipt := func(conversation domain.ChannelConversation, routeID, targetTaskID string) string {
		t.Helper()
		id := domain.NewID("channel_inbox")
		if _, err := f.database.db.ExecContext(f.ctx, `
			INSERT INTO channel_inbox_dedup(id,instance_id,external_event_id,event_type,payload_digest,normalized_payload_json,
				state,lease_id,lease_until,conversation_id,aha_message_id,outcome,occurred_at,received_at,processed_at)
			VALUES(?,?,?,'message','digest',?, 'processing','lease','',?,'','',?,?,'')`,
			id, conversation.InstanceID, id, encodeJSON(map[string]any{"mentioned_bot": true, "external_chat_id": conversation.ExternalChatID}),
			conversation.ID, timeString(f.now), timeString(f.now)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.database.db.ExecContext(f.ctx, `
			INSERT INTO channel_group_receipts(receipt_id,conversation_id,route_id,target_task_id,thread_id,batch_id,ready_ms)
			VALUES(?,?,?,?, 'omt-topic', ?, 0)`, id, conversation.ID, nullableString(routeID), targetTaskID, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// Stored after cleanup: no route, addressed to the group's default host.
	trigger := receipt(f.groupA1, "", "")
	otherGroup := receipt(f.groupB1, routes[f.groupB1.ID].ID, f.taskOne.ID)

	continuation := createStoreTestTask(t, f.database)
	previous, err := f.database.ChannelTaskRouteForMention(f.ctx, f.groupA1.ID)
	if err != nil || previous.ID != routes[f.groupA1.ID].ID {
		t.Fatalf("mention route=%#v err=%v", previous, err)
	}
	if err := f.database.ContinueChannelGroupTaskRoute(f.ctx, previous, continuation.ID, trigger, f.now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	current, err := f.database.ActiveChannelTaskRoute(f.ctx, f.groupA1.ID)
	if err != nil || current.TargetTaskID != continuation.ID {
		t.Fatalf("A route=%#v err=%v", current, err)
	}
	moved, err := f.database.ChannelGroupReceipt(f.ctx, trigger)
	if err != nil || moved.RouteID != current.ID || moved.TargetTaskID != continuation.ID {
		t.Fatalf("trigger receipt=%#v err=%v, want route %s and Task %s", moved, err, current.ID, continuation.ID)
	}
	kept, err := f.database.ChannelGroupReceipt(f.ctx, otherGroup)
	if err != nil || kept.RouteID != routes[f.groupB1.ID].ID || kept.TargetTaskID != f.taskOne.ID {
		t.Fatalf("group B receipt=%#v err=%v", kept, err)
	}
	if onRoute, err := f.database.ChannelReceiptOnRoute(f.ctx, continuation.ID, trigger, current.ID); err != nil || !onRoute {
		t.Fatalf("trigger on the continuation's route=%v err=%v", onRoute, err)
	}
}
