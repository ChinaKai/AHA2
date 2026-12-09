package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestTaskChannelTopics(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	instance, group := createDeliveryTestInstance(t, db)
	task, otherTask := createStoreTestTask(t, db), createStoreTestTask(t, db)
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	at := func(second int) time.Time { return now.Add(time.Duration(second) * time.Second) }
	bind := func(taskID, conversationID string) domain.ChannelTaskRoute {
		t.Helper()
		route, err := db.ActivateOwnerChannelTaskRoute(ctx, instance.ID, conversationID, taskID, now)
		if err != nil {
			t.Fatal(err)
		}
		return route
	}
	exec := func(query string, args ...any) sql.Result {
		t.Helper()
		result, err := db.db.ExecContext(ctx, query, args...)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	read := func(route domain.ChannelTaskRoute) []domain.TaskChannelTopic {
		t.Helper()
		topics, err := db.TaskChannelTopics(ctx, route)
		if err != nil || topics == nil {
			t.Fatalf("topics=%+v err=%v", topics, err)
		}
		return topics
	}
	receipt := func(route domain.ChannelTaskRoute, second int, thread, state, outcome, name, content string, grouped bool) string {
		t.Helper()
		id := domain.NewID("receipt")
		_, _, err := db.ReceiveChannelInbox(ctx, domain.ChannelInboxReceipt{
			ID: id, InstanceID: instance.ID, ConversationID: route.ConversationID, ExternalEventID: id, EventType: "message",
			PayloadDigest: id, State: state, Outcome: outcome, OccurredAt: at(second), ReceivedAt: at(second),
			LeaseID: "lease", NormalizedPayload: map[string]any{
				"thread_id": thread, "external_message_id": "om_" + id, "sender_display_name": name, "content": content,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if grouped {
			exec(`INSERT INTO channel_group_receipts(receipt_id,conversation_id,route_id,target_task_id,thread_id,batch_id,ready_ms)
			      VALUES(?,?,?,?,?,?,?)`, id, route.ConversationID, route.ID, route.TargetTaskID, thread, id, at(second).UnixMilli())
		}
		return id
	}
	var stream int64
	delivery := func(route domain.ChannelTaskRoute, second int, state, thread, anchor string, attemptThreads ...string) {
		t.Helper()
		id := domain.NewID("source")
		payload := map[string]any{"kind": "agent_outreach", "reply_to_receipt_id": anchor}
		result := exec(`INSERT INTO channel_source_events(id,source_key,source_revision,task_id,event_class,event_type,semantic_payload_json,occurred_at)
		                VALUES(?,?,1,?,'message','agent_outreach',?,?)`, id, id, route.TargetTaskID, encodeJSON(payload), timeString(at(second)))
		sequence, err := result.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		stream++
		item := domain.ChannelDelivery{
			ID: id, InstanceID: instance.ID, ConversationID: route.ConversationID, SourceEventSequence: sequence,
			StreamSequence: stream, IdempotencyKey: id, PayloadVersion: 1, State: state, Attempts: len(attemptThreads),
			AvailableAt: at(second), CreatedAt: at(second), UpdatedAt: at(second),
			SemanticPayload: map[string]any{"thread_id": thread},
		}
		if state == "delivered" {
			item.DeliveredAt = at(second + 1)
		}
		if _, err := db.EnqueueChannelDelivery(ctx, item); err != nil {
			t.Fatal(err)
		}
		for i, attemptedThread := range attemptThreads {
			exec(`INSERT INTO channel_delivery_attempts(id,delivery_id,attempt_no,lease_id,outcome,started_at,feishu_thread_id)
			      VALUES(?,?,?,?,?,?,?)`, domain.NewID("attempt"), id, i+1, "lease", state, timeString(at(second)), attemptedThread)
		}
	}

	otherRoute := bind(otherTask.ID, group.ID)
	receipt(otherRoute, 90, "omt_other_task", "processed", "delivered_to_task", "", "", true)
	delivery(otherRoute, 91, "delivered", "omt_other_task", "")
	if err := db.ExitOwnerChannelTaskRoute(ctx, otherRoute.ID, otherTask.ID, now); err != nil {
		t.Fatal(err)
	}
	if got := read(otherRoute); len(got) != 0 {
		t.Fatalf("exited binding returned topics: %+v", got)
	}
	otherGroup := group
	otherGroup.ID, otherGroup.ExternalChatID, otherGroup.ScopeKey = domain.NewID("conversation"), "oc_other", "other-scope"
	otherGroup.HostTaskID = ""
	if err := db.CreateChannelConversation(ctx, otherGroup, domain.ChannelSession{
		ID: domain.NewID("session"), ConversationID: otherGroup.ID, Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	oldRoute := bind(task.ID, otherGroup.ID)
	receipt(oldRoute, 93, "omt_other_group", "processed", "delivered_to_task", "", "", true)
	delivery(oldRoute, 92, "pending", "omt_other_group", "")
	route := bind(task.ID, group.ID)
	if got := read(route); len(got) != 0 {
		t.Fatalf("new binding included unrelated topics: %+v", got)
	}

	anchor := receipt(route, 10, "omt_shared", "processed", "delivered_to_task", "林", "旧消息", true)
	receipt(route, 20, "omt_shared", "processed", "delivered_to_task", "陈", "新消息  \n 第二行", true)
	receipt(route, 21, "omt_shared", "processed", "delivered_to_task", "陈", " \n ", true)
	receipt(route, 95, "omt_listening", "processed", "listening_only", "林", "旁听", true)
	receipt(route, 96, "omt_undelivered", "processed", "media_route_changed", "", "", true)
	receipt(route, 97, "omt_unprocessed", "received", "", "", "", true)
	receipt(route, 98, "", "processed", "delivered_to_task", "", "", true)
	exec(`INSERT INTO channel_group_listening(id,conversation_id,route_id,target_task_id,message_id,thread_id,sender_name,sender_type,content,occurred_at,received_ms)
	      VALUES('listening',?,?,?,'om_listening','omt_listening_only','','','',?,?)`, group.ID, route.ID, task.ID, timeString(at(99)), at(99).UnixMilli())
	legacyID := receipt(route, 6, "omt_legacy", "processing", "", "", "", false)
	if _, _, _, _, err := db.EnqueueChannelOwnerMessage(ctx, legacyID, "lease", group.ID, domain.Message{
		ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "旧版发送人", Content: "旧版正文", CreatedAt: at(6),
	}, "main", nil); err != nil {
		t.Fatal(err)
	}
	delivery(route, 30, "pending", "", anchor)
	delivery(route, 40, "delivered", "omt_ignored_payload", "", "omt_old_attempt", "omt_outbound")
	delivery(route, 35, "leased", "omt_outbound", "")
	delivery(route, 99, "pending", "", "")
	delivery(route, 100, "dead_letter", "omt_failed", "")
	want := []domain.TaskChannelTopic{
		{ThreadID: "omt_outbound", LastActivityAt: at(41), OutboundCount: 2},
		{ThreadID: "omt_shared", SenderName: "陈", Summary: "新消息 第二行", LastActivityAt: at(30), InboundCount: 3, OutboundCount: 1},
		{ThreadID: "omt_legacy", SenderName: "旧版发送人", Summary: "旧版正文", LastActivityAt: at(6), InboundCount: 1},
	}
	if got := read(route); !reflect.DeepEqual(got, want) {
		t.Fatalf("topics=%+v, want %+v", got, want)
	}
	for i := range 51 {
		receipt(route, 200+i, fmt.Sprintf("omt_%02d", i), "processed", "delivered_to_task", "", "", true)
	}
	got := read(route)
	if len(got) != 50 || got[0].ThreadID != "omt_50" || got[49].ThreadID != "omt_01" {
		t.Fatalf("topics are not the 50 most recent: %+v", got)
	}
}
