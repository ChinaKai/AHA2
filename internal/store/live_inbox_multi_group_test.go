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
