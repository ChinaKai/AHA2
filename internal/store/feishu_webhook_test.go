package store

import (
	"errors"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func hookFixture(t *testing.T) (*multiGroupFixture, FeishuWebhook, func() domain.ChannelDelivery) {
	t.Helper()
	f := newMultiGroupFixture(t)
	if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupA1.ID}); err != nil {
		t.Fatal(err)
	}
	h := FeishuWebhook{InstanceID: f.instanceA.ID, ChatID: f.groupA1.ExternalChatID, Mode: "auto", Verified: true, Topics: true, SecretRef: "synthetic-ref", Fingerprint: "synthetic-hash"}
	if err := f.database.SaveFeishuWebhook(f.ctx, f.instanceA.OwnerID, &h, false); err != nil {
		t.Fatal(err)
	}
	return f, h, func() domain.ChannelDelivery {
		t.Helper()
		d, _, _, err := f.database.EnqueueTaskChannelOutreachTo(f.ctx, TaskChannelOutreachRequest{TaskID: f.taskOne.ID, TurnID: "turn", RequestID: domain.NewID("req"), Purpose: "blocker", Message: "合成文本", ConversationID: f.groupA1.ID, At: f.now})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
}

func hookClaim(t *testing.T, f *multiGroupFixture, want string) domain.ChannelDelivery {
	t.Helper()
	ds, err := f.database.ClaimChannelDeliveries(f.ctx, f.instanceA.ID, 20, f.now, time.Minute)
	if err != nil || len(ds) != 1 || ds[0].ID != want {
		t.Fatalf("claim count=%d want=%s err=%v", len(ds), want, err)
	}
	return ds[0]
}

func TestFeishuWebhookQuotaAndCrashRestart(t *testing.T) {
	f, h, enqueue := hookFixture(t)
	f.now = time.Date(2027, 1, 31, 15, 50, 0, 0, time.UTC)
	first, second := enqueue(), enqueue()
	d := hookClaim(t, f, first.ID)
	if p, err := f.database.PrepareFeishuHook(f.ctx, h.InstanceID, d.ID, d.LeaseID, false, "", f.now); p != nil || err != nil {
		t.Fatal("auto skipped original before quota")
	}
	p, err := f.database.PrepareFeishuHook(f.ctx, h.InstanceID, d.ID, d.LeaseID, true, "req", f.now)
	if err != nil || p == nil || p.Failure != "" {
		t.Fatalf("first switch: %v", err)
	}
	if _, err = f.database.ReserveFeishuWebhook(f.ctx, p.Hook, p.ID, p.LeaseID, f.now); err != nil {
		t.Fatal(err)
	}
	if err = f.database.NackChannelDelivery(f.ctx, h.InstanceID, d.ID, d.LeaseID, "late", "confirmed_failure", 0, false, "", f.now); !errors.Is(err, ErrChannelRevision) {
		t.Fatal("late NACK reopened webhook")
	}
	if err = f.database.Close(); err != nil {
		t.Fatal(err)
	}
	f.database, err = Open(f.ctx, f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.database.Close()
	f.now = f.now.Add(2 * time.Minute)
	d2 := hookClaim(t, f, second.ID)
	expired, err := f.database.ChannelDelivery(f.ctx, d.ID)
	if err != nil || expired.State != "dead_letter" || expired.OutcomeCertainty != "unknown" || expired.Attempts != 1 {
		t.Fatalf("unknown POST retried: %+v %v", expired, err)
	}
	p, err = f.database.PrepareFeishuHook(f.ctx, h.InstanceID, d2.ID, d2.LeaseID, false, "", f.now)
	if p == nil || err != nil || p.Failure != "" {
		t.Fatalf("lost quota after restart: %v", err)
	}
	if err = f.database.FinishFeishuHook(f.ctx, p, "feishu_webhook_unknown", true, f.now); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		g    domain.ChannelConversation
		want bool
	}{{f.groupA2, true}, {f.groupB1, false}} {
		got, err := f.database.OwnerFeishuWebhook(f.ctx, "multi-owner", tc.g.InstanceID, tc.g.ExternalChatID, f.now)
		if err != nil || got.Limited != tc.want {
			t.Fatalf("scope: got=%v want=%v err=%v", got.Limited, tc.want, err)
		}
	}
	f.now = time.Date(2027, 1, 31, 16, 0, 0, 0, time.UTC)
	d3 := hookClaim(t, f, enqueue().ID)
	if p, err = f.database.PrepareFeishuHook(f.ctx, h.InstanceID, d3.ID, d3.LeaseID, false, "", f.now); p != nil || err != nil {
		t.Fatal("did not resume at UTC+8 midnight")
	}
	if _, err = f.database.db.ExecContext(f.ctx, `UPDATE channel_instances SET provider_tenant_id='tenant1'`); err != nil {
		t.Fatal(err)
	}
	if p, err = f.database.PrepareFeishuHook(f.ctx, h.InstanceID, d3.ID, d3.LeaseID, true, "", f.now); p == nil || err != nil {
		t.Fatal("new limit")
	}
	other := func(want bool) {
		got, err := f.database.OwnerFeishuWebhook(f.ctx, "multi-owner", f.instanceB.ID, f.groupB1.ExternalChatID, f.now)
		if err != nil || got.Limited != want || !got.Shared {
			t.Fatalf("tenant scope: %v %v", got.Limited, err)
		}
	}
	other(true)
	if _, err = f.database.db.ExecContext(f.ctx, `UPDATE channel_instances SET provider_tenant_id='tenant2' WHERE id=?`, f.instanceB.ID); err != nil {
		t.Fatal(err)
	}
	other(false)
}

func TestFeishuWebhookNeverCrossAfterUnknown(t *testing.T) {
	f, h, enqueue := hookFixture(t)
	d := hookClaim(t, f, enqueue().ID)
	for _, certainty := range []string{"unknown", "confirmed_failure"} {
		if err := f.database.NackChannelDelivery(f.ctx, h.InstanceID, d.ID, d.LeaseID, "test", certainty, 0, false, "", f.now); err != nil {
			t.Fatal(err)
		}
		d = hookClaim(t, f, d.ID)
	}
	p, err := f.database.PrepareFeishuHook(f.ctx, h.InstanceID, d.ID, d.LeaseID, true, "", f.now)
	if err != nil || p == nil || p.Failure != "feishu_webhook_prior_unknown" {
		t.Fatalf("crossed transport after uncertain API: %v", err)
	}
}

func TestFeishuWebhookRechecksAtSend(t *testing.T) {
	for _, change := range []string{"unbind", "disable", "rotate", "reset"} {
		t.Run(change, func(t *testing.T) {
			f, h, enqueue := hookFixture(t)
			d := hookClaim(t, f, enqueue().ID)
			p, err := f.database.PrepareFeishuHook(f.ctx, h.InstanceID, d.ID, d.LeaseID, true, "", f.now)
			if err != nil || p == nil || p.Failure != "" {
				t.Fatal(err)
			}
			switch change {
			case "unbind":
				r, _ := f.database.ActiveChannelTaskRoute(f.ctx, d.ConversationID)
				err = f.database.ExitOwnerChannelTaskRoute(f.ctx, r.ID, f.taskOne.ID, f.now)
			case "disable":
				_, err = f.database.db.ExecContext(f.ctx, `UPDATE channel_instances SET status='disabled' WHERE id=?`, h.InstanceID)
			case "rotate":
				h.Verified = false
				h.SecretRef = "new"
				err = f.database.SaveFeishuWebhook(f.ctx, "multi-owner", &h, false)
			case "reset":
				var refs []string
				_, refs, err = f.database.ResetChannelBinding(f.ctx, h.InstanceID, "multi-owner", 1, f.now)
				if len(refs) != 1 || refs[0] != h.SecretRef {
					t.Fatalf("secret cleanup references: %d %v", len(refs), err)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.database.ReserveFeishuWebhook(f.ctx, p.Hook, p.ID, p.LeaseID, f.now); !errors.Is(err, ErrChannelRevision) {
				t.Fatalf("obsolete plan accepted: %v", err)
			}
		})
	}
}

func TestFeishuWebhookExclusionsAndRate(t *testing.T) {
	f, h, enqueue := hookFixture(t)
	h.Mode = "webhook"
	if err := f.database.SaveFeishuWebhook(f.ctx, "multi-owner", &h, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.OwnerFeishuWebhook(f.ctx, "stranger", h.InstanceID, h.ChatID, f.now); err == nil {
		t.Fatal("non-owner allowed")
	}
	for _, kind := range []string{"attachment", "action_result", "confirmation", "menu_card", "provider_media", "mixed"} {
		original := enqueue()
		if kind == "mixed" {
			if _, err := f.database.db.ExecContext(f.ctx, `UPDATE channel_source_events SET semantic_payload_json=json_set(semantic_payload_json,'$.attachments',json('[{}]')) WHERE sequence=?`, original.SourceEventSequence); err != nil {
				t.Fatal(err)
			}
		} else if _, err := f.database.db.ExecContext(f.ctx, `UPDATE channel_delivery_outbox SET semantic_payload_json=json_set(semantic_payload_json,'$.kind',?) WHERE id=?`, kind, original.ID); err != nil {
			t.Fatal(err)
		}
		d := hookClaim(t, f, original.ID)
		if p, err := f.database.PrepareFeishuHook(f.ctx, h.InstanceID, d.ID, d.LeaseID, false, "", f.now); p != nil || err != nil {
			t.Fatalf("converted %s", kind)
		}
		if err := f.database.NackChannelDelivery(f.ctx, h.InstanceID, d.ID, d.LeaseID, "rejected", "confirmed_failure", 0, true, "", f.now); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []time.Duration{0, 610 * time.Millisecond} {
		if got, err := f.database.ReserveFeishuWebhook(f.ctx, h, "", "", f.now); err != nil || got != want {
			t.Fatalf("delay %s err=%v", got, err)
		}
	}
}

// The adjacent release owns v196. Only this disposable fixture models the
// presence of its migration row. The application never writes that version.
func TestFeishuWebhookMigrationSharesHistory(t *testing.T) {
	for _, present := range []bool{false, true} {
		name := "v195"
		if present {
			name = "existing-v196"
		}
		t.Run(name, func(t *testing.T) {
			f := newMultiGroupFixture(t)
			if _, err := f.database.db.ExecContext(f.ctx, `
    DROP TABLE channel_feishu_webhooks;
    DROP TABLE channel_feishu_quota;
    DROP TABLE channel_feishu_hook_rate;
    ALTER TABLE channel_delivery_attempts DROP COLUMN hook_revision;
    ALTER TABLE channel_delivery_attempts DROP COLUMN transport;
    ALTER TABLE channel_delivery_attempts DROP COLUMN app_error;
    ALTER TABLE channel_delivery_attempts DROP COLUMN certainty;
    DELETE FROM schema_migrations WHERE version=197;`); err != nil {
				t.Fatal(err)
			}
			const original = "2026-12-11T01:02:03.000Z"
			if present {
				if _, err := f.database.db.ExecContext(f.ctx, "INSERT INTO schema_migrations VALUES(196,?)", original); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.database.Close(); err != nil {
				t.Fatal(err)
			}
			var first string
			for range 2 {
				db, err := Open(f.ctx, f.path)
				if err != nil {
					t.Fatal(err)
				}
				var previous, current string
				if err = db.db.QueryRowContext(f.ctx, `SELECT COALESCE((SELECT applied_at FROM schema_migrations WHERE version=196),''),applied_at FROM schema_migrations WHERE version=197`).Scan(&previous, &current); err != nil {
					t.Fatal(err)
				}
				if (present && previous != original) || (!present && previous != "") || current == "" || (first != "" && current != first) {
					t.Fatal("migration markers changed")
				}
				if _, err = db.db.ExecContext(f.ctx, "SELECT * FROM channel_feishu_webhooks"); err != nil {
					t.Fatal(err)
				}
				if first == "" {
					if _, err = db.db.ExecContext(f.ctx, "INSERT INTO channel_feishu_quota VALUES('fixture','2027-01')"); err != nil {
						t.Fatal(err)
					}
				} else {
					var month string
					if err = db.db.QueryRowContext(f.ctx, "SELECT month FROM channel_feishu_quota WHERE scope='fixture'").Scan(&month); err != nil || month != "2027-01" {
						t.Fatal("quota lost after reopen")
					}
				}
				first = current
				if err = db.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestFeishuWebhookTopicGateAndExactReceipt(t *testing.T) {
	f, h, enqueue := hookFixture(t)
	r, err := f.database.ActiveChannelTaskRoute(f.ctx, f.groupA1.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.Mode, h.Topics = "webhook", false
	if err = f.database.SaveFeishuWebhook(f.ctx, "multi-owner", &h, false); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, chat, thread, failure string
		topics                      bool
	}{
		{"not-enabled", h.ChatID, "omt_first", "feishu_webhook_topic_disabled", false},
		{"foreign", f.groupA2.ExternalChatID, "omt_first", "feishu_webhook_receipt_invalid", true},
		{"other-thread", h.ChatID, "omt_second", "feishu_webhook_receipt_invalid", true},
		{"missing-question-id", h.ChatID, "omt_first", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.Topics = tc.topics
			if err := f.database.SaveFeishuWebhook(f.ctx, "multi-owner", &h, false); err != nil {
				t.Fatal(err)
			}
			receipt, _, err := f.database.ReceiveChannelGroupMessage(f.ctx, domain.ChannelInboxReceipt{
				ID: tc.name, InstanceID: h.InstanceID, ExternalEventID: tc.name, EventType: "message", State: "processed", ReceivedAt: f.now, OccurredAt: f.now,
				NormalizedPayload: map[string]any{"instance_id": h.InstanceID, "external_chat_id": tc.chat, "chat_type": "group", "thread_id": tc.thread, "mentioned_bot": true, "content": tc.name},
			}, r, domain.ChannelInboundEnvelope{ExternalChatID: h.ChatID, MentionedBot: true, ThreadID: "omt_first"})
			if err != nil {
				t.Fatal(err)
			}
			d := enqueue()
			if _, err = f.database.db.ExecContext(f.ctx, `UPDATE channel_source_events SET semantic_payload_json=json_set(semantic_payload_json,'$.reply_to_receipt_id',?) WHERE sequence=?`, receipt.ID, d.SourceEventSequence); err != nil {
				t.Fatal(err)
			}
			lease := hookClaim(t, f, d.ID)
			p, err := f.database.PrepareFeishuHook(f.ctx, h.InstanceID, d.ID, lease.LeaseID, false, "", f.now)
			if err != nil || p == nil || p.Failure != tc.failure {
				t.Fatalf("unexpected decision %+v err=%v", p, err)
			}
			if tc.failure == "" && (p.Question == nil || p.Question.Content != tc.name || p.Question.ThreadID != "omt_first") {
				t.Fatal("lost question")
			}
			if err = f.database.FinishFeishuHook(f.ctx, p, tc.failure, false, f.now); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFeishuWebhookConfigurationRaceAndOrdinary429(t *testing.T) {
	f, h, enqueue := hookFixture(t)
	d := hookClaim(t, f, enqueue().ID)
	if err := f.database.NackChannelDelivery(f.ctx, h.InstanceID, d.ID, d.LeaseID, "feishu_rate_limited", "confirmed_failure", time.Second, false, "", f.now); err != nil {
		t.Fatal(err)
	}
	if rows, err := f.database.ClaimChannelDeliveries(f.ctx, h.InstanceID, 10, f.now, time.Minute); len(rows) != 0 || err != nil {
		t.Fatal("429 bypassed native backoff")
	}
	f.now = f.now.Add(2 * time.Second)
	d = hookClaim(t, f, d.ID)
	if p, err := f.database.PrepareFeishuHook(f.ctx, h.InstanceID, d.ID, d.LeaseID, false, "", f.now); p != nil || err != nil {
		t.Fatal("burst limit triggered webhook")
	}
	h.Fingerprint = "different"
	if err := f.database.SaveFeishuWebhook(f.ctx, "multi-owner", &h, false); err != nil {
		t.Fatal(err)
	}
	if p, err := f.database.PrepareFeishuHook(f.ctx, h.InstanceID, d.ID, d.LeaseID, true, "", f.now); p != nil || err != nil {
		t.Fatal("changed hook received an old lease")
	}
}
