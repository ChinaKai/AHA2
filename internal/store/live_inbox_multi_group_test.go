package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// A hosted group's Turn mirrors its answer into one topic. A running Turn that
// started from hosted group A, topic T must not absorb live group input from
// group B or from another topic, even when B uses the same name and the same
// topic ID: those wait for their own Turn.
func TestLiveInboxHostedGroupKeepsOneSource(t *testing.T) {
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
				"thread_id": threadID, "chat_display_name": "研发群", "route": map[string]any{"mode": "conversation_host"},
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
	snapshot, err := database.AgentLiveInboxSnapshot(ctx, task.ID, "main")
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

// A Turn that started from the Web has no hosted group source yet. The first
// live hosted-group message joins it; a message from another group then waits
// for its own Turn.
func TestLiveInboxWebTurnTakesOneHostedGroupSource(t *testing.T) {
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
			"route": map[string]any{"mode": "group_qa"},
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
// groups without topic batching). For a normal Task bound to group A and group
// B (two instances, same name, same topic ID) both are routed input with their
// own receipts, so whichever arrives first, both join the running Turn in
// arrival order. Without the route mode (hosted groups) they stay apart.
func TestLiveInboxGroupSourcesAcrossEntryPoints(t *testing.T) {
	for _, routed := range []bool{true, false} {
		for _, ownerFirst := range []bool{false, true} {
			name := "group message first"
			if ownerFirst {
				name = "group owner_message first"
			}
			if !routed {
				name = "hosted " + name
			}
			t.Run(name, func(t *testing.T) {
				f := newMultiGroupFixture(t)
				for i, conversation := range []domain.ChannelConversation{f.groupA1, f.groupB1} {
					if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: conversation.ID, SharedContextAcknowledged: i > 0, RequireSharedContextAck: true}); err != nil {
						t.Fatal(err)
					}
				}
				round, turn := multiGroupTurn(t, f)
				mode := "task_route"
				if !routed {
					mode = "group_qa"
				}
				var first, second string
				if ownerFirst {
					first, second = f.routedOwnerMessage(t, round, f.groupB1, "omt-same", mode, "B 群权限续接"), f.routedGroupMessage(t, round, f.groupA1, "omt-same", mode, "A 群话题消息")
				} else {
					first, second = f.routedGroupMessage(t, round, f.groupA1, "omt-same", mode, "A 群话题消息"), f.routedOwnerMessage(t, round, f.groupB1, "omt-same", mode, "B 群权限续接")
				}
				items, err := f.database.ClaimOwnerInboxForLiveInjection(f.ctx, f.taskOne.ID, "main", round.ID, turn.ID, 20)
				if routed {
					if err != nil || len(items) != 2 || items[0].ID != first || items[1].ID != second {
						t.Fatalf("routed claim=%+v err=%v (first=%s second=%s)", items, err, first, second)
					}
					return
				}
				if err != nil || len(items) != 1 || items[0].ID != first {
					t.Fatalf("one claim mixed hosted groups: %+v err=%v (first=%s second=%s)", items, err, first, second)
				}
				// A later poll still refuses the other group.
				items, err = f.database.ClaimOwnerInboxForLiveInjection(f.ctx, f.taskOne.ID, "main", round.ID, turn.ID, 20)
				if err != nil || len(items) != 0 {
					t.Fatalf("later poll claimed %+v err=%v", items, err)
				}
			})
		}
	}
}

func multiGroupTurn(t *testing.T, f *multiGroupFixture) (domain.TaskRound, domain.Turn) {
	t.Helper()
	now := time.Now().UTC()
	message := domain.Message{ID: domain.NewID("message"), TaskID: f.taskOne.ID, Role: "user", Sender: "owner", Content: "start", CreatedAt: now}
	round := domain.TaskRound{ID: domain.NewID("round"), TaskID: f.taskOne.ID, InputMessageID: message.ID, Status: domain.RoundRunning, CreatedAt: now, StartedAt: now}
	turn := domain.Turn{
		ID: domain.NewID("turn"), TaskID: f.taskOne.ID, RoundID: round.ID, AgentID: "main", InputMessageID: message.ID,
		Status: domain.TurnRunning, RuntimeConfigSnapshotID: f.taskOne.RuntimeConfigSnapshotID,
		InboxBatchID: domain.NewID("batch"), Attempt: 1, Required: true, QueuedAt: now,
	}
	if _, _, err := f.database.CreateMessageRoundAndTurn(f.ctx, message, round, turn); err != nil {
		t.Fatal(err)
	}
	return round, turn
}

func (f *multiGroupFixture) channelContext(t *testing.T, conversation domain.ChannelConversation, threadID, mode, receiptID string, owner bool) map[string]any {
	t.Helper()
	endpoint := domain.ChannelEndpointGroupDigitalHuman
	if conversation.ID == f.privateA.ID || conversation.ID == f.privateB.ID {
		endpoint = domain.ChannelEndpointAssistantDM
	}
	route := map[string]any{"mode": mode}
	if active, err := f.database.ActiveChannelTaskRoute(f.ctx, conversation.ID); err == nil {
		route["route_id"] = active.ID
		route["target_task_id"] = active.TargetTaskID
	}
	role := "participant"
	if owner {
		role = "owner"
	}
	value := map[string]any{
		"endpoint": endpoint, "conversation_id": conversation.ID, "instance_id": conversation.InstanceID,
		"chat_display_name": conversation.DisplayName, "route": route, "inbound_receipt_id": receiptID,
		"actor": map[string]any{"identity_link_id": "identity-" + role, "role": role, "is_owner": owner, "display_name": role},
	}
	if endpoint == domain.ChannelEndpointGroupDigitalHuman {
		value["thread_id"] = threadID
	}
	return value
}

func (f *multiGroupFixture) insertInbox(t *testing.T, round domain.TaskRound, sourceKind string, payload map[string]any, content string) string {
	t.Helper()
	id := domain.NewID("inbox")
	if _, err := f.database.db.ExecContext(f.ctx, `
		INSERT INTO agent_inbox(
			id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,message_id,
			content,payload_json,status,batch_id,created_at,claimed_at,processed_at
		) VALUES(?,?,?,'main','owner',?,'','',?,?,'pending','',?,'','')`,
		id, f.taskOne.ID, round.ID, sourceKind, content, encodeJSON(payload), timeString(time.Now().UTC())); err != nil {
		t.Fatal(err)
	}
	return id
}

// routedGroupMessage queues a topic-batched group message with a receipt
// pinned to the group's current route, as channel intake does.
func (f *multiGroupFixture) routedGroupMessage(t *testing.T, round domain.TaskRound, conversation domain.ChannelConversation, threadID, mode, content string) string {
	t.Helper()
	route, err := f.database.ActiveChannelTaskRoute(f.ctx, conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	receiptID := domain.NewID("channel_inbox")
	normalized := encodeJSON(map[string]any{"external_chat_id": conversation.ExternalChatID, "mentioned_bot": true})
	if _, err := f.database.db.ExecContext(f.ctx, `
		INSERT INTO channel_inbox_dedup(id,instance_id,external_event_id,event_type,payload_digest,normalized_payload_json,
			state,lease_id,lease_until,conversation_id,aha_message_id,outcome,occurred_at,received_at,processed_at)
		VALUES(?,?,?,'message','digest',?, 'processed','','',?,'','delivered_to_task',?,?,?)`,
		receiptID, conversation.InstanceID, receiptID, normalized, conversation.ID, timeString(now), timeString(now), timeString(now)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.db.ExecContext(f.ctx, `
		INSERT INTO channel_group_receipts(receipt_id,conversation_id,route_id,target_task_id,thread_id,batch_id,ready_ms)
		VALUES(?,?,?,?,?,?,0)`, receiptID, conversation.ID, route.ID, f.taskOne.ID, threadID, "topic-"+receiptID); err != nil {
		t.Fatal(err)
	}
	return f.insertInbox(t, round, "channel_group_message", map[string]any{
		"channel_receipt_id": receiptID, "channel_context": f.channelContext(t, conversation, threadID, mode, receiptID, false),
	}, content)
}

// routedOwnerMessage queues routed input that arrives as owner_message: the
// private chat, a group without topic batching or a permission continuation.
func (f *multiGroupFixture) routedOwnerMessage(t *testing.T, round domain.TaskRound, conversation domain.ChannelConversation, threadID, mode, content string) string {
	t.Helper()
	receiptID := domain.NewID("channel_inbox")
	owner := conversation.ID == f.privateA.ID || conversation.ID == f.privateB.ID
	return f.insertInbox(t, round, "owner_message", map[string]any{
		"channel_receipt_id": receiptID, "channel_context": f.channelContext(t, conversation, threadID, mode, receiptID, owner),
	}, content)
}

// A normal Task bound to the Owner private chat and groups A1, A2 (same
// instance and name) and B1 (another instance, same name). While a Turn that
// started from A1 waits, B1, a new topic of A1, the private chat and the Web
// all reach it through either live path, in arrival order. Ending one topic
// holds back only that topic; an unbound group's message is refused, never
// claimed; each message keeps its own receipt and reply context.
func TestLiveInboxRoutedSourcesShareOneTurn(t *testing.T) {
	for _, path := range []string{"inbox_wait", "injection"} {
		t.Run(path, func(t *testing.T) {
			f := newMultiGroupFixture(t)
			for i, conversation := range []domain.ChannelConversation{f.groupA1, f.privateA, f.groupA2, f.groupB1} {
				if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: conversation.ID, SharedContextAcknowledged: i > 0, RequireSharedContextAck: true}); err != nil {
					t.Fatal(err)
				}
			}
			round, turn := multiGroupTurn(t, f)
			// The Turn started from A1, topic T1.
			start := f.routedGroupMessage(t, round, f.groupA1, "omt-1", "task_route", "A1 长任务")
			if _, err := f.database.db.ExecContext(f.ctx, `UPDATE agent_inbox SET status='delivered_in_turn',batch_id=?,delivered_turn_id=?,delivered_at=? WHERE id=?`, turn.InboxBatchID, turn.ID, timeString(time.Now().UTC()), start); err != nil {
				t.Fatal(err)
			}
			claim := func() []domain.AgentInboxItem {
				t.Helper()
				var items []domain.AgentInboxItem
				var err error
				if path == "inbox_wait" {
					items, err = f.database.ClaimOwnerInboxForTurn(f.ctx, f.taskOne.ID, "main", round.ID, turn.ID, 0, 20)
				} else {
					items, err = f.database.ClaimOwnerInboxForLiveInjection(f.ctx, f.taskOne.ID, "main", round.ID, turn.ID, 20)
					ids := []string{}
					for _, item := range items {
						ids = append(ids, item.ID)
					}
					if err == nil && len(ids) > 0 {
						_, err = f.database.AckLiveInboxForTurn(f.ctx, f.taskOne.ID, "main", turn.ID, ids, true, time.Now().UTC())
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				return items
			}
			b1 := f.routedGroupMessage(t, round, f.groupB1, "omt-1", "task_route", "B1 短问题")
			a1Topic2 := f.routedGroupMessage(t, round, f.groupA1, "omt-2", "task_route", "A1 新话题")
			dm := f.routedOwnerMessage(t, round, f.privateA, "", "task_route", "私聊短问题")
			a2 := f.routedOwnerMessage(t, round, f.groupA2, "", "task_route", "A2 无话题群")
			web := f.insertInbox(t, round, "owner_message", map[string]any{"source": domain.OwnerWebMessageSource}, "Web 补充")
			a1Same := f.routedGroupMessage(t, round, f.groupA1, "omt-1", "task_route", "A1 追问")
			items := claim()
			want := []string{b1, a1Topic2, dm, a2, web, a1Same}
			if len(items) != len(want) {
				t.Fatalf("claimed %d items, want %d: %+v", len(items), len(want), items)
			}
			for index, item := range items {
				if item.ID != want[index] {
					t.Fatalf("claim order[%d]=%s (%s), want %s", index, item.ID, item.Content, want[index])
				}
			}
			// Every routed message still resolves to its own receipt and
			// conversation for a reply.
			for _, item := range items {
				receiptID := stringValue(item.Payload["channel_receipt_id"])
				if receiptID == "" {
					continue
				}
				replyContext, err := f.database.ChannelContextForReceipt(f.ctx, f.taskOne.ID, turn.ID, receiptID)
				if err != nil || replyContext["conversation_id"] != item.Payload["channel_context"].(map[string]any)["conversation_id"] {
					t.Fatalf("reply context for %s=%v err=%v", item.Content, replyContext, err)
				}
			}
			// Each topic that reached the Turn is counted on its own.
			var topics int
			if err := f.database.db.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM channel_topic_turns WHERE turn_id=? AND queued_ms>0`, turn.ID).Scan(&topics); err != nil || topics != 3 {
				t.Fatalf("topic rows=%d err=%v, want A1/T1, B1/T1 and A1/T2", topics, err)
			}
			// Ending topic T1 of A1 holds back only that topic.
			if err := f.database.SetChannelTopicReplyDecision(f.ctx, turn.ID, f.groupA1.ID, "omt-1", "end", "done"); err != nil {
				t.Fatal(err)
			}
			afterEnd := f.routedGroupMessage(t, round, f.groupA1, "omt-1", "task_route", "A1 话题结束后")
			b1Again := f.routedGroupMessage(t, round, f.groupB1, "omt-1", "task_route", "B1 同话题 ID 再问")
			items = claim()
			if len(items) != 1 || items[0].ID != b1Again {
				t.Fatalf("claim after A1/T1 ended=%+v", items)
			}
			snapshot, err := f.database.AgentLiveInboxSnapshot(f.ctx, f.taskOne.ID, "main")
			if err != nil {
				t.Fatal(err)
			}
			reasons := map[string]string{}
			for _, item := range snapshot.Items {
				reasons[item.Preview] = item.DeferReason
			}
			if reasons["A1 话题结束后"] != "channel_topic_ended" {
				t.Fatalf("defer reasons=%v (after end %s)", reasons, afterEnd)
			}
			// A group unbound during the Turn: its queued message is refused.
			b1Route, err := f.database.ActiveChannelTaskRoute(f.ctx, f.groupB1.ID)
			if err != nil {
				t.Fatal(err)
			}
			late := f.routedGroupMessage(t, round, f.groupB1, "omt-3", "task_route", "B1 解绑前排队")
			if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, b1Route.ID, f.taskOne.ID, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			if items := claim(); len(items) != 0 {
				t.Fatalf("an unbound group's message was claimed: %+v", items)
			}
			var status string
			if err := f.database.db.QueryRowContext(f.ctx, `SELECT status FROM agent_inbox WHERE id=?`, late).Scan(&status); err != nil || status != "cancelled" {
				t.Fatalf("unbound group's message status=%q err=%v", status, err)
			}
		})
	}
}
