package store

import (
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestFeishuAttachmentBodyScope(t *testing.T) {
	f, _, enqueue := hookFixture(t)
	db := f.database
	ctx := f.ctx
	// Identical text and an accepted delivery from a different event
	// cannot satisfy this attachment's dependency.
	other := hookClaim(t, f, enqueue().ID)
	if err := db.AckChannelDelivery(ctx, other.InstanceID, other.ID, other.LeaseID, "om_other", "", nil, f.now); err != nil {
		t.Fatal(err)
	}
	body := hookClaim(t, f, enqueue().ID)
	if err := db.AckChannelDelivery(ctx, body.InstanceID, body.ID, body.LeaseID, "om_body", "", nil, f.now); err != nil {
		t.Fatal(err)
	}
	a, err := db.EnqueueChannelDelivery(ctx, domain.ChannelDelivery{
		ID: "img", InstanceID: body.InstanceID, ConversationID: body.ConversationID, SubscriptionID: body.SubscriptionID,
		SourceEventSequence: body.SourceEventSequence, StreamSequence: body.StreamSequence + 1, IdempotencyKey: "img", PayloadVersion: 1,
		SemanticPayload: map[string]any{"kind": "attachment", "attachment_id": "photo", "media_type": "image/png"}, State: "pending", AvailableAt: f.now, CreatedAt: f.now, UpdatedAt: f.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, stmt string
		args       []any
		blocked    bool
	}{
		{"matching body", "", nil, false},
		{"missing body", `DELETE FROM channel_delivery_outbox WHERE id=?`, []any{body.ID}, true},
		{"other conversation", `UPDATE channel_delivery_outbox SET conversation_id=? WHERE id=?`, []any{f.groupA2.ID, body.ID}, true},
		{"missing subscription", `UPDATE channel_delivery_outbox SET subscription_id=NULL WHERE id=?`, []any{body.ID}, true},
		{"skipped body", `UPDATE channel_delivery_outbox SET state='skipped' WHERE id=?`, []any{body.ID}, true},
		{"missing proof", `UPDATE channel_delivery_outbox SET outcome_certainty='' WHERE id=?`, []any{body.ID}, true},
		{"other attachment", `UPDATE channel_delivery_outbox SET semantic_payload_json=json_set(semantic_payload_json,'$.kind','attachment') WHERE id=?`, []any{body.ID}, true},
		{"private channel", `UPDATE channel_delivery_outbox SET conversation_id=? WHERE id=?`, []any{f.privateA.ID, a.ID}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := db.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if tc.stmt != "" {
				if _, err = tx.ExecContext(ctx, tc.stmt, tc.args...); err != nil {
					t.Fatal(err)
				}
			}
			blocked, err := feishuAttachmentBlocked(ctx, tx, a.ID)
			if err != nil || blocked != tc.blocked {
				t.Fatalf("blocked=%v err=%v", blocked, err)
			}
		})
	}
	// A non-Feishu provider keeps its own attachment policy even when
	// the matching body is unavailable.
	if _, err = db.db.ExecContext(ctx, `UPDATE channel_plugins SET provider_key='acme' WHERE id=?`, f.instanceA.PluginID); err != nil {
		t.Fatal(err)
	}
	if _, err = db.db.ExecContext(ctx, `UPDATE channel_delivery_outbox SET state='skipped' WHERE id=?`, body.ID); err != nil {
		t.Fatal(err)
	}
	hookClaim(t, f, a.ID)
}

func TestFeishuAttachmentStandalone(t *testing.T) {
	f, _, enqueue := hookFixture(t)
	d := enqueue()
	// Model an independent image with no text part at any generation.
	payload := encodeJSON(map[string]any{"kind": "attachment", "task_id": f.taskOne.ID, "media_type": "image/png", "attachment_id": "photo"})
	if _, err := f.database.db.ExecContext(f.ctx, `UPDATE channel_source_events SET event_type='agent_reply',semantic_payload_json=? WHERE sequence=?`, payload, d.SourceEventSequence); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.db.ExecContext(f.ctx, `UPDATE channel_delivery_outbox SET semantic_payload_json=? WHERE id=?`, payload, d.ID); err != nil {
		t.Fatal(err)
	}
	img := hookClaim(t, f, d.ID)
	if img.Target["receive_id"] != f.groupA1.ExternalChatID || img.SemanticPayload["attachment_id"] != "photo" {
		t.Fatal("standalone image lost its target")
	}
}

func TestFeishuAttachmentBodyReplayAndLease(t *testing.T) {
	f, _, _ := hookFixture(t)
	db, ctx := f.database, f.ctx
	var ids []string
	for _, name := range []string{"one", "two"} {
		a, err := db.CreateAttachment(ctx, f.taskOne.ID, name, "text/plain", []byte(name), f.now)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, a.ID)
	}
	d, _, _, err := db.EnqueueTaskChannelOutreachTo(ctx, TaskChannelOutreachRequest{TaskID: f.taskOne.ID, ConversationID: f.groupA1.ID, TurnID: "turn", RequestID: "draft", Purpose: "blocker", Message: "report", AttachmentIDs: ids, At: f.now})
	if err != nil {
		t.Fatal(err)
	}
	body := hookClaim(t, f, d.ID)
	claim := func(n int) domain.ChannelDelivery {
		t.Helper()
		ds, err := db.ClaimChannelDeliveries(ctx, d.InstanceID, 20, f.now, time.Minute)
		if err != nil || len(ds) != n {
			t.Fatalf("claim=%d want %d err=%v", len(ds), n, err)
		}
		if n == 0 {
			return domain.ChannelDelivery{}
		}
		return ds[0]
	}
	fail := func(item domain.ChannelDelivery) {
		t.Helper()
		if err := db.NackChannelDelivery(ctx, d.InstanceID, item.ID, item.LeaseID, "denied", "confirmed_failure", 0, true, "", f.now); err != nil {
			t.Fatal(err)
		}
	}
	ack := func(item domain.ChannelDelivery) {
		t.Helper()
		if err := db.AckChannelDelivery(ctx, d.InstanceID, item.ID, item.LeaseID, "om_"+item.ID, "", nil, f.now); err != nil {
			t.Fatal(err)
		}
	}
	replay := func(item domain.ChannelDelivery) domain.ChannelDelivery {
		t.Helper()
		r, err := db.ReplayChannelDelivery(ctx, item.ID, d.InstanceID, f.now)
		if err != nil || r.ReplayGeneration != item.ReplayGeneration+1 {
			t.Fatalf("generation=%d err=%v", r.ReplayGeneration, err)
		}
		return r
	}
	claim(0) // actively leased body
	fail(body)
	claim(0) // first attachment is stopped, not handed out
	var firstID string
	if err = db.db.QueryRowContext(ctx, `SELECT id FROM channel_delivery_outbox WHERE source_event_sequence=? AND stream_sequence=? AND state='dead_letter' AND lease_id='' AND last_error_code='feishu_webhook_body_unconfirmed'`, d.SourceEventSequence, body.StreamSequence+1).Scan(&firstID); err != nil {
		t.Fatal(err)
	}
	attempts, err := db.ChannelDeliveryAttempts(ctx, firstID)
	if err != nil || len(attempts) != 1 || attempts[0].Outcome != "dead_letter" || attempts[0].FinishedAt.IsZero() || attempts[0].Transport != "" {
		t.Fatal("blocked attachment has no terminal local result")
	}
	// A synthetic manual replay of the attachment alone cannot bypass
	// the failed body. Replaying the body never requeues that attachment.
	first := replay(domain.ChannelDelivery{ID: firstID})
	claim(0)
	retry := replay(body)
	retry = hookClaim(t, f, retry.ID)
	claim(0)
	ack(retry)
	second := claim(1)
	if second.SemanticPayload["attachment_id"] != ids[1] {
		t.Fatal("wrong attachment after body replay")
	}
	ack(second)
	claim(0)
	first = replay(first)
	first = hookClaim(t, f, first.ID)
	if first.SemanticPayload["attachment_id"] != ids[0] {
		t.Fatal("wrong replayed part")
	}
	ack(first)
	claim(0)
}
