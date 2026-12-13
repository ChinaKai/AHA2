package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// A Task bound to several groups shares one Main. A running Turn that started
// from group A, topic T must not absorb live group input from group B or from
// another topic, even when B uses the same name and the same topic ID: those
// wait for their own Turn so each reply keeps its own receipt and context.
func TestLiveInboxKeepsGroupSourcesApart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	task, round, turn := liveInboxTestTurn(t, database)
	insert := func(status, batchID, conversationID, threadID, content string) string {
		t.Helper()
		payload := map[string]any{}
		if conversationID != "" {
			payload["channel_context"] = map[string]any{
				"endpoint": domain.ChannelEndpointGroupDigitalHuman, "conversation_id": conversationID,
				"thread_id": threadID, "chat_display_name": "研发群",
			}
		}
		id := domain.NewID("inbox")
		now := timeString(time.Now().UTC())
		if _, err := database.db.ExecContext(ctx, `
			INSERT INTO agent_inbox(
				id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,message_id,
				content,payload_json,status,batch_id,created_at,claimed_at,processed_at,delivered_turn_id
			) VALUES(?,?,?,'main','owner','owner_message','','',?,?,?,?,?,?,'',?)`,
			id, task.ID, round.ID, content, encodeJSON(payload), status, batchID, now, now, map[bool]string{true: turn.ID, false: ""}[batchID != ""],
		); err != nil {
			t.Fatal(err)
		}
		return id
	}
	insert("delivered_in_turn", turn.InboxBatchID, "conversation-a", "thread-1", "A 群提问")
	sameSource := insert("pending", "", "conversation-a", "thread-1", "A 群追问")
	insert("pending", "", "conversation-b", "thread-1", "B 群同话题 ID")
	insert("pending", "", "conversation-a", "thread-2", "A 群另一话题")
	web := insert("pending", "", "", "", "Web 输入")

	items, err := database.ClaimOwnerInboxForLiveInjection(ctx, task.ID, "main", round.ID, turn.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	claimed := map[string]bool{}
	for _, item := range items {
		claimed[item.ID] = true
	}
	if len(items) != 2 || !claimed[sameSource] || !claimed[web] {
		t.Fatalf("claimed=%v (same=%s web=%s)", claimed, sameSource, web)
	}
	snapshot, err := database.MainLiveInboxSnapshot(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	for _, item := range snapshot.Items {
		reasons[item.Preview] = item.DeferReason
	}
	if reasons["B 群同话题 ID"] != "channel_source_mismatch" || reasons["A 群另一话题"] != "channel_source_mismatch" {
		t.Fatalf("defer reasons=%v snapshot=%+v", reasons, snapshot)
	}
}

// A Turn that started from the Web has no group source yet. The first live
// group message joins it (a single-group Task keeps answering mid-Turn as
// before); a message from another group then waits for its own Turn.
func TestLiveInboxWebTurnTakesOneGroupSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	task, round, turn := liveInboxTestTurn(t, database)
	insert := func(conversationID, content string) {
		t.Helper()
		payload := map[string]any{"channel_context": map[string]any{
			"endpoint": domain.ChannelEndpointGroupDigitalHuman, "conversation_id": conversationID, "thread_id": "",
		}}
		now := timeString(time.Now().UTC())
		if _, err := database.db.ExecContext(ctx, `
			INSERT INTO agent_inbox(
				id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,message_id,
				content,payload_json,status,batch_id,created_at,claimed_at,processed_at
			) VALUES(?,?,?,'main','owner','owner_message','','',?,?,'pending','',?,'','')`,
			domain.NewID("inbox"), task.ID, round.ID, content, encodeJSON(payload), now,
		); err != nil {
			t.Fatal(err)
		}
	}
	insert("conversation-a", "A 群")
	insert("conversation-b", "B 群")
	insert("conversation-a", "A 群追问")
	items, err := database.ClaimOwnerInboxForLiveInjection(ctx, task.ID, "main", round.ID, turn.ID, 20)
	if err != nil || len(items) != 2 || items[0].Content != "A 群" || items[1].Content != "A 群追问" {
		t.Fatalf("claimed=%+v err=%v", items, err)
	}
	// The source sticks after the claim: a later page still refuses group B.
	insert("conversation-b", "B 群又来")
	items, err = database.ClaimOwnerInboxForLiveInjection(ctx, task.ID, "main", round.ID, turn.ID, 20)
	if err != nil || len(items) != 0 {
		t.Fatalf("second claim=%+v err=%v", items, err)
	}
}

// Group input reaches Main two ways: topic-batched group messages
// (channel_group_message) and group owner_messages (permission continuations,
// groups without topic batching). Both follow one source rule, so group A
// and group B, in two instances with the same topic ID, never share a Turn,
// whichever arrives first, in one claim or across later polls.
func TestLiveInboxKeepsGroupSourcesApartAcrossEntryPoints(t *testing.T) {
	for _, ownerFirst := range []bool{false, true} {
		name := "group message first"
		if ownerFirst {
			name = "group owner_message first"
		}
		t.Run(name, func(t *testing.T) {
			f := newMultiGroupFixture(t)
			for i, conversation := range []domain.ChannelConversation{f.groupA1, f.groupB1} {
				if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: conversation.ID, SharedContextAcknowledged: i > 0, RequireSharedContextAck: true}); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now().UTC()
			message := domain.Message{ID: domain.NewID("message"), TaskID: f.taskOne.ID, Role: "user", Sender: "owner", Content: "start", CreatedAt: now}
			round := domain.TaskRound{ID: domain.NewID("round"), TaskID: f.taskOne.ID, InputMessageID: message.ID, Status: domain.RoundRunning, CreatedAt: now, StartedAt: now}
			turn := domain.Turn{
				ID: domain.NewID("turn"), TaskID: f.taskOne.ID, RoundID: round.ID, AgentID: "main", InputMessageID: message.ID,
				Status: domain.TurnRunning, RuntimeConfigSnapshotID: f.taskOne.RuntimeConfigSnapshotID,
				InboxBatchID: "batch-entry-points", Attempt: 1, Required: true, QueuedAt: now,
			}
			if _, _, err := f.database.CreateMessageRoundAndTurn(f.ctx, message, round, turn); err != nil {
				t.Fatal(err)
			}
			channelContext := func(conversation domain.ChannelConversation) map[string]any {
				return map[string]any{"endpoint": domain.ChannelEndpointGroupDigitalHuman, "conversation_id": conversation.ID, "instance_id": conversation.InstanceID, "thread_id": "omt-same"}
			}
			insertInbox := func(sourceKind string, payload map[string]any, content string) string {
				t.Helper()
				id := domain.NewID("inbox")
				if _, err := f.database.db.ExecContext(f.ctx, `
					INSERT INTO agent_inbox(
						id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,message_id,
						content,payload_json,status,batch_id,created_at,claimed_at,processed_at
					) VALUES(?,?,?,'main','owner',?,'','',?,?,'pending','',?,'','')`,
					id, f.taskOne.ID, round.ID, sourceKind, content, encodeJSON(payload), timeString(now)); err != nil {
					t.Fatal(err)
				}
				return id
			}
			groupMessage := func() string {
				t.Helper()
				route, err := f.database.ActiveChannelTaskRoute(f.ctx, f.groupA1.ID)
				if err != nil {
					t.Fatal(err)
				}
				receiptID := domain.NewID("channel_inbox")
				normalized := encodeJSON(map[string]any{"external_chat_id": f.groupA1.ExternalChatID, "mentioned_bot": true})
				if _, err := f.database.db.ExecContext(f.ctx, `
					INSERT INTO channel_inbox_dedup(id,instance_id,external_event_id,event_type,payload_digest,normalized_payload_json,
						state,lease_id,lease_until,conversation_id,aha_message_id,outcome,occurred_at,received_at,processed_at)
					VALUES(?,?,?,'message','digest',?, 'processed','','',?,'','delivered_to_task',?,?,?)`,
					receiptID, f.instanceA.ID, receiptID, normalized, f.groupA1.ID, timeString(now), timeString(now), timeString(now)); err != nil {
					t.Fatal(err)
				}
				if _, err := f.database.db.ExecContext(f.ctx, `
					INSERT INTO channel_group_receipts(receipt_id,conversation_id,route_id,target_task_id,thread_id,batch_id,ready_ms)
					VALUES(?,?,?,?, 'omt-same', ?, 0)`, receiptID, f.groupA1.ID, route.ID, f.taskOne.ID, "topic-"+receiptID); err != nil {
					t.Fatal(err)
				}
				return insertInbox("channel_group_message", map[string]any{"channel_receipt_id": receiptID, "channel_context": channelContext(f.groupA1)}, "A 群话题消息")
			}
			ownerMessage := func() string {
				return insertInbox("owner_message", map[string]any{"channel_context": channelContext(f.groupB1)}, "B 群权限续接")
			}
			var first, second string
			if ownerFirst {
				first, second = ownerMessage(), groupMessage()
			} else {
				first, second = groupMessage(), ownerMessage()
			}
			items, err := f.database.ClaimOwnerInboxForLiveInjection(f.ctx, f.taskOne.ID, "main", round.ID, turn.ID, 20)
			if err != nil || len(items) != 1 || items[0].ID != first {
				t.Fatalf("one claim mixed groups: %+v err=%v (first=%s second=%s)", items, err, first, second)
			}
			// A later poll still refuses the other group.
			items, err = f.database.ClaimOwnerInboxForLiveInjection(f.ctx, f.taskOne.ID, "main", round.ID, turn.ID, 20)
			if err != nil || len(items) != 0 {
				t.Fatalf("later poll claimed %+v err=%v", items, err)
			}
		})
	}
}
