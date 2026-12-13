package store

import (
	"slices"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Messages queued under a binding that was later taken over or unbound are
// not sent to the group under the new binding: claiming, retrying and
// replaying all re-check the binding. A route released because its Task
// finished still sends the Task's last messages.
func TestDeliveriesFromAnEndedBindingAreNotSent(t *testing.T) {
	f := newMultiGroupFixture(t)
	for i, conversation := range []domain.ChannelConversation{f.groupA1, f.groupA2, f.groupB1} {
		if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: conversation.ID, SharedContextAcknowledged: i > 0, RequireSharedContextAck: true}); err != nil {
			t.Fatal(err)
		}
	}
	sequence := int64(0)
	enqueue := func(conversation domain.ChannelConversation, state string) domain.ChannelDelivery {
		t.Helper()
		route, err := f.database.ActiveChannelTaskRoute(f.ctx, conversation.ID)
		if err != nil {
			t.Fatal(err)
		}
		var subscriptionID string
		if err := f.database.db.QueryRowContext(f.ctx, `SELECT id FROM channel_subscriptions WHERE route_id=? AND kind='task_route' AND state='active'`, route.ID).Scan(&subscriptionID); err != nil {
			t.Fatal(err)
		}
		sequence++
		sourceID := domain.NewID("source")
		if _, err := f.database.db.ExecContext(f.ctx, `INSERT INTO channel_source_events(id,source_key,source_revision,task_id,round_id,turn_id,conversation_item_id,event_class,event_type,semantic_payload_json,occurred_at)
			VALUES(?,?,1,?,'','','', 'message','agent_outreach','{}',?)`,
			sourceID, domain.NewID("source-key"), route.TargetTaskID, timeString(f.now)); err != nil {
			t.Fatal(err)
		}
		var sourceSequence int64
		if err := f.database.db.QueryRowContext(f.ctx, `SELECT sequence FROM channel_source_events WHERE id=?`, sourceID).Scan(&sourceSequence); err != nil {
			t.Fatal(err)
		}
		item, err := f.database.EnqueueChannelDelivery(f.ctx, domain.ChannelDelivery{
			ID: domain.NewID("channel_delivery"), InstanceID: conversation.InstanceID, ConversationID: conversation.ID,
			SubscriptionID: subscriptionID, SourceEventSequence: sourceSequence, StreamSequence: sequence, IdempotencyKey: domain.NewID("delivery-key"),
			PayloadVersion: 1, SemanticPayload: map[string]any{"kind": "agent_outreach", "task_id": route.TargetTaskID, "text": "hi"},
			State: state, AvailableAt: f.now, CreatedAt: f.now, UpdatedAt: f.now,
		})
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	claim := func(instanceID string, at time.Time) []string {
		t.Helper()
		claimed, err := f.database.ClaimChannelDeliveries(f.ctx, instanceID, 20, at, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, item := range claimed {
			ids = append(ids, item.ID)
		}
		slices.Sort(ids)
		return ids
	}
	stateOf := func(id string) (string, string) {
		t.Helper()
		var state, code string
		if err := f.database.db.QueryRowContext(f.ctx, `SELECT state,last_error_code FROM channel_delivery_outbox WHERE id=?`, id).Scan(&state, &code); err != nil {
			t.Fatal(err)
		}
		return state, code
	}
	sorted := func(ids ...string) []string { slices.Sort(ids); return ids }

	// Task one queued a message for A2; Task two then takes A2 over.
	keptA1 := enqueue(f.groupA1, "pending")
	staleA2 := enqueue(f.groupA2, "pending")
	deadA1 := enqueue(f.groupA1, "dead_letter")
	occupant := f.taskOne.ID
	if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskTwo.ID, ConversationID: f.groupA2.ID, ExpectedOccupantTaskID: &occupant}); err != nil {
		t.Fatal(err)
	}
	freshA2 := enqueue(f.groupA2, "pending")
	if got := claim(f.instanceA.ID, f.now.Add(time.Second)); !slices.Equal(got, sorted(keptA1.ID, freshA2.ID)) {
		t.Fatalf("claimed %v, want A1's message and the new binding's A2 message", got)
	}
	if state, code := stateOf(staleA2.ID); state != "skipped" || code != "channel_route_changed" {
		t.Fatalf("taken-over message state=%s code=%s", state, code)
	}

	// An Owner unbind drops A1's unsent retry and refuses to replay its dead letter.
	retryA1 := enqueue(f.groupA1, "pending")
	route, err := f.database.ActiveChannelTaskRoute(f.ctx, f.groupA1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, route.ID, f.taskOne.ID, f.now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := claim(f.instanceA.ID, f.now.Add(3*time.Second)); len(got) != 0 {
		t.Fatalf("claimed %v after unbind", got)
	}
	if state, _ := stateOf(retryA1.ID); state != "skipped" {
		t.Fatalf("unbound retry state=%s", state)
	}
	if _, err := f.database.ReplayChannelDelivery(f.ctx, deadA1.ID, f.instanceA.ID, f.now.Add(4*time.Second)); err == nil {
		t.Fatal("replayed a dead letter of an unbound group")
	} else {
		requireRouteError(t, err, ChannelRouteErrorRouteChanged)
	}

	// A finished Task's binding still sends what it queued, and replays.
	lastB1 := enqueue(f.groupB1, "pending")
	deadB1 := enqueue(f.groupB1, "dead_letter")
	route, err = f.database.ActiveChannelTaskRoute(f.ctx, f.groupB1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.ExitTerminalChannelTaskRoute(f.ctx, route.ID, f.taskOne.ID, f.now.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := claim(f.instanceB.ID, f.now.Add(6*time.Second)); !slices.Equal(got, []string{lastB1.ID}) {
		t.Fatalf("claimed %v, want the finished Task's last message", got)
	}
	if _, err := f.database.ReplayChannelDelivery(f.ctx, deadB1.ID, f.instanceB.ID, f.now.Add(7*time.Second)); err != nil {
		t.Fatalf("replay after terminal release: %v", err)
	}
}

// A finished Task's binding keeps sending its last messages through a
// natural continuation, but an explicit new binding of the group ends that:
// the old retry is skipped at claim and its dead letter is not replayed.
func TestTerminalDeliveryExemptionEndsAtAnExplicitRebind(t *testing.T) {
	f := newMultiGroupFixture(t)
	for i, conversation := range []domain.ChannelConversation{f.groupA1, f.groupB1} {
		if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: conversation.ID, SharedContextAcknowledged: i > 0, RequireSharedContextAck: true}); err != nil {
			t.Fatal(err)
		}
	}
	sequence := int64(0)
	enqueue := func(conversation domain.ChannelConversation, state string) domain.ChannelDelivery {
		t.Helper()
		route, err := f.database.ActiveChannelTaskRoute(f.ctx, conversation.ID)
		if err != nil {
			t.Fatal(err)
		}
		var subscriptionID string
		if err := f.database.db.QueryRowContext(f.ctx, `SELECT id FROM channel_subscriptions WHERE route_id=? AND kind='task_route' AND state='active'`, route.ID).Scan(&subscriptionID); err != nil {
			t.Fatal(err)
		}
		sequence++
		sourceID := domain.NewID("source")
		if _, err := f.database.db.ExecContext(f.ctx, `INSERT INTO channel_source_events(id,source_key,source_revision,task_id,round_id,turn_id,conversation_item_id,event_class,event_type,semantic_payload_json,occurred_at)
			VALUES(?,?,1,?,'','','', 'message','agent_outreach','{}',?)`,
			sourceID, domain.NewID("source-key"), route.TargetTaskID, timeString(f.now)); err != nil {
			t.Fatal(err)
		}
		var sourceSequence int64
		if err := f.database.db.QueryRowContext(f.ctx, `SELECT sequence FROM channel_source_events WHERE id=?`, sourceID).Scan(&sourceSequence); err != nil {
			t.Fatal(err)
		}
		item, err := f.database.EnqueueChannelDelivery(f.ctx, domain.ChannelDelivery{
			ID: domain.NewID("channel_delivery"), InstanceID: conversation.InstanceID, ConversationID: conversation.ID,
			SubscriptionID: subscriptionID, SourceEventSequence: sourceSequence, StreamSequence: sequence, IdempotencyKey: domain.NewID("delivery-key"),
			PayloadVersion: 1, SemanticPayload: map[string]any{"kind": "agent_outreach", "task_id": route.TargetTaskID, "text": "hi"},
			State: state, AvailableAt: f.now, CreatedAt: f.now, UpdatedAt: f.now,
		})
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	claim := func(instanceID string, at time.Time) []string {
		t.Helper()
		claimed, err := f.database.ClaimChannelDeliveries(f.ctx, instanceID, 20, at, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, item := range claimed {
			ids = append(ids, item.ID)
		}
		return ids
	}
	stateOf := func(id string) string {
		t.Helper()
		var state string
		if err := f.database.db.QueryRowContext(f.ctx, `SELECT state FROM channel_delivery_outbox WHERE id=?`, id).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}

	// Each group has a message in flight (leased, about to be retried) and a
	// dead letter when Task one finishes and cleanup releases both bindings.
	retryA, deadA := enqueue(f.groupA1, "pending"), enqueue(f.groupA1, "dead_letter")
	retryB, deadB := enqueue(f.groupB1, "pending"), enqueue(f.groupB1, "dead_letter")
	if got := claim(f.instanceA.ID, f.now); !slices.Equal(got, []string{retryA.ID}) {
		t.Fatalf("first A claim %v", got)
	}
	if got := claim(f.instanceB.ID, f.now); !slices.Equal(got, []string{retryB.ID}) {
		t.Fatalf("first B claim %v", got)
	}
	if _, err := f.database.db.ExecContext(f.ctx, `UPDATE tasks SET status='completed' WHERE id=?`, f.taskOne.ID); err != nil {
		t.Fatal(err)
	}
	released := map[string]domain.ChannelTaskRoute{}
	for _, conversation := range []domain.ChannelConversation{f.groupA1, f.groupB1} {
		route, err := f.database.ActiveChannelTaskRoute(f.ctx, conversation.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.database.ExitTerminalChannelTaskRoute(f.ctx, route.ID, f.taskOne.ID, f.now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		released[conversation.ID] = route
	}

	// A: a mention continues the finished Task. Its last messages still go.
	continuation := createStoreTestTask(t, f.database)
	previous, err := f.database.ChannelTaskRouteForMention(f.ctx, f.groupA1.ID)
	if err != nil || previous.ID != released[f.groupA1.ID].ID {
		t.Fatalf("mention route=%#v err=%v", previous, err)
	}
	if err := f.database.ContinueChannelGroupTaskRoute(f.ctx, previous, continuation.ID, "", f.now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := claim(f.instanceA.ID, f.now.Add(5*time.Minute)); !slices.Equal(got, []string{retryA.ID}) {
		t.Fatalf("retry after a continuation claimed %v", got)
	}
	if _, err := f.database.ReplayChannelDelivery(f.ctx, deadA.ID, f.instanceA.ID, f.now.Add(6*time.Minute)); err != nil {
		t.Fatalf("replay after a continuation: %v", err)
	}

	// B: the Owner binds the group to another Task. The finished Task's
	// retry is skipped and its dead letter is not replayed under the new
	// binding, whose own message is sent.
	if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskTwo.ID, ConversationID: f.groupB1.ID}); err != nil {
		t.Fatal(err)
	}
	freshB := enqueue(f.groupB1, "pending")
	if got := claim(f.instanceB.ID, f.now.Add(5*time.Minute)); !slices.Equal(got, []string{freshB.ID}) {
		t.Fatalf("claimed %v after an explicit rebind, want only the new binding's message", got)
	}
	if state := stateOf(retryB.ID); state != "skipped" {
		t.Fatalf("finished Task's retry state=%s after an explicit rebind", state)
	}
	if _, err := f.database.ReplayChannelDelivery(f.ctx, deadB.ID, f.instanceB.ID, f.now.Add(6*time.Minute)); err == nil {
		t.Fatal("replayed a finished Task's dead letter under an explicit new binding")
	} else {
		requireRouteError(t, err, ChannelRouteErrorRouteChanged)
	}
}
