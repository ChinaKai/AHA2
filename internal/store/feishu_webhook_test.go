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
	if limited, err := f.database.OwnerFeishuLimited(f.ctx, f.instanceA.OwnerID, h.InstanceID, f.now); err != nil || !limited {
		t.Fatal("missing confirmed monthly quota")
	}
	if limited, err := f.database.OwnerFeishuLimited(f.ctx, f.instanceA.OwnerID, h.InstanceID, f.now.Add(24*time.Hour)); err != nil || limited {
		t.Fatal("carried last month's quota forward")
	}
	if _, err := f.database.OwnerFeishuLimited(f.ctx, "other", h.InstanceID, f.now); err == nil {
		t.Fatal("foreign instance exposed")
	}
	if _, err = f.database.ReserveFeishuHookPost(f.ctx, p, f.now); err != nil {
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
			if _, err = f.database.ReserveFeishuHookPost(f.ctx, p, f.now); !errors.Is(err, ErrChannelRevision) {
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
		// Corrupt the leased part after the claim-time dependency check.
		// Webhook preparation must still reject it independently.
		d := hookClaim(t, f, original.ID)
		if kind == "mixed" {
			if _, err := f.database.db.ExecContext(f.ctx, `UPDATE channel_source_events SET semantic_payload_json=json_set(semantic_payload_json,'$.attachments',json('[{}]')) WHERE sequence=?`, original.SourceEventSequence); err != nil {
				t.Fatal(err)
			}
		} else if _, err := f.database.db.ExecContext(f.ctx, `UPDATE channel_delivery_outbox SET semantic_payload_json=json_set(semantic_payload_json,'$.kind',?) WHERE id=?`, kind, original.ID); err != nil {
			t.Fatal(err)
		}
		p, err := f.database.PrepareFeishuHook(f.ctx, h.InstanceID, d.ID, d.LeaseID, false, "", f.now)
		if kind == "attachment" || kind == "mixed" {
			if err != nil || p == nil || p.Failure != "feishu_webhook_media_invalid" {
				t.Fatalf("invalid %s must fail before sending: %v", kind, err)
			}
			if err = f.database.FinishFeishuHook(f.ctx, p, p.Failure, false, f.now); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if p != nil || err != nil {
			t.Fatalf("converted %s", kind)
		}
		if err := f.database.NackChannelDelivery(f.ctx, h.InstanceID, d.ID, d.LeaseID, "rejected", "confirmed_failure", 0, true, "", f.now); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []time.Duration{0, 610 * time.Millisecond} {
		if got, err := f.database.ReserveFeishuHookPost(f.ctx, &FeishuHookDelivery{Hook: h}, f.now); err != nil || got != want {
			t.Fatalf("delay %s err=%v", got, err)
		}
	}
}

// v196 (pet work items) and v197 (Feishu webhooks) each check their own
// marker. Every database a user can have upgrades to both, once: a fresh
// one, one at v195, one from the current main (v197 only) and one from a
// pet work candidate (v196 only). All of them, including a candidate
// with both markers, also gain v198. A version already applied keeps
// its applied_at and its data; a version applied by the upgrade is applied
// on the first open and never again, and its data survives reopening.
func TestFeishuWebhookMigrationSharesHistory(t *testing.T) {
	const original = "2026-12-11T01:02:03.000Z"
	const dropPetWork = `
    DROP TABLE pet_work_items;
    DROP TABLE pet_work_wakes;
    DROP TABLE pet_work_rechecks;
    DROP TABLE pet_task_handbacks;
    DELETE FROM schema_migrations WHERE version=196;`
	const dropFeishuWebhooks = `
    DROP TABLE channel_feishu_webhooks;
    DROP TABLE channel_feishu_quota;
    DROP TABLE channel_feishu_hook_rate;
    ALTER TABLE channel_delivery_attempts DROP COLUMN hook_revision;
    ALTER TABLE channel_delivery_attempts DROP COLUMN transport;
    ALTER TABLE channel_delivery_attempts DROP COLUMN app_error;
    ALTER TABLE channel_delivery_attempts DROP COLUMN certainty;
    DROP INDEX idx_feishu_group_message;
    ALTER TABLE channel_conversation_members DROP COLUMN feishu_bot_app_id;
    DELETE FROM schema_migrations WHERE version IN (197,211,212);`
	for _, c := range []struct {
		name           string
		has196, has197 bool
	}{
		{"fresh", true, true},
		{"integrated-v196-v197", true, true},
		{"v195", false, false},
		{"main-v197-only", false, true},
		{"candidate-v196", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, hook, _ := hookFixture(t)
			for _, step := range []struct {
				keep bool
				sql  string
			}{{c.has196, dropPetWork}, {c.has197, dropFeishuWebhooks}} {
				if !step.keep {
					if _, err := f.database.db.ExecContext(f.ctx, step.sql); err != nil {
						t.Fatal(err)
					}
				}
			}
			writePetWork := func(db *Store) {
				t.Helper()
				if _, err := db.SyncPetWorkItems(f.ctx, f.now, 7, []PetWorkObservation{{Key: "task:fixture", Kind: "task", Subject: "fixture", Fingerprint: "f1"}}, time.Hour); err != nil {
					t.Fatal(err)
				}
				if _, err := db.HandBackPetTask(f.ctx, f.taskOne.ID, "owner", "", f.now); err != nil {
					t.Fatal(err)
				}
			}
			writeFeishu := func(db *Store) {
				t.Helper()
				if _, err := db.db.ExecContext(f.ctx, "INSERT INTO channel_feishu_quota VALUES('fixture','2027-01')"); err != nil {
					t.Fatal(err)
				}
				saved := hook
				saved.Revision = "" // the table is new: no binding to replace
				if err := db.SaveFeishuWebhook(f.ctx, f.instanceA.OwnerID, &saved, false); err != nil {
					t.Fatal(err)
				}
			}
			// The versions the database already had carry a known stamp and
			// data written before the upgrade.
			for _, v := range []struct {
				has     bool
				version int
				write   func(*Store)
			}{{c.has196, 196, writePetWork}, {c.has197, 197, writeFeishu}} {
				if !v.has {
					continue
				}
				if _, err := f.database.db.ExecContext(f.ctx, "UPDATE schema_migrations SET applied_at=? WHERE version=?", original, v.version); err != nil {
					t.Fatal(err)
				}
				if v.version == 196 {
					v.write(f.database)
				} else if _, err := f.database.db.ExecContext(f.ctx, "INSERT INTO channel_feishu_quota VALUES('fixture','2027-01')"); err != nil {
					t.Fatal(err)
				}
			}
			if c.name != "fresh" {
				if _, err := f.database.db.ExecContext(f.ctx, "DROP TABLE pet_work_events; DELETE FROM schema_migrations WHERE version=198;"); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.database.Close(); err != nil {
				t.Fatal(err)
			}
			stamps := map[int]string{}
			for open := range 3 {
				db, err := Open(f.ctx, f.path)
				if err != nil {
					t.Fatal(err)
				}
				for _, v := range []struct {
					version int
					had     bool
				}{{196, c.has196}, {197, c.has197}, {198, false}} {
					var count int
					var at string
					if err := db.db.QueryRowContext(f.ctx, `SELECT COUNT(*),COALESCE(MAX(applied_at),'') FROM schema_migrations WHERE version=?`, v.version).Scan(&count, &at); err != nil {
						t.Fatal(err)
					}
					if count != 1 || at == "" || (v.had && at != original) {
						t.Fatalf("open %d: v%d recorded %d times at %q (had it: %t)", open, v.version, count, at, v.had)
					}
					if previous, ok := stamps[v.version]; ok && previous != at {
						t.Fatalf("open %d: v%d applied again: %q -> %q", open, v.version, previous, at)
					}
					stamps[v.version] = at
				}
				if open == 0 {
					if !c.has196 {
						writePetWork(db)
					}
					if !c.has197 {
						writeFeishu(db)
					}
				}
				items, err := db.PetWorkItems(f.ctx)
				if err != nil || items["task:fixture"].Fingerprint != "f1" || items["task:fixture"].SeenSeq != 7 {
					t.Fatalf("open %d: pet work items = %+v, %v", open, items, err)
				}
				handbacks, err := db.PetTaskHandbacks(f.ctx)
				if err != nil || handbacks[f.taskOne.ID].Actor != "owner" {
					t.Fatalf("open %d: hand-backs = %+v, %v", open, handbacks, err)
				}
				var month string
				var hooks int
				if err := db.db.QueryRowContext(f.ctx, "SELECT month FROM channel_feishu_quota WHERE scope='fixture'").Scan(&month); err != nil || month != "2027-01" {
					t.Fatalf("open %d: quota lost: %q %v", open, month, err)
				}
				if err := db.db.QueryRowContext(f.ctx, "SELECT COUNT(*) FROM channel_feishu_webhooks WHERE instance_id=? AND chat_id=?", hook.InstanceID, hook.ChatID).Scan(&hooks); err != nil || hooks != 1 {
					t.Fatalf("open %d: webhook rows = %d %v", open, hooks, err)
				}
				if err := db.Close(); err != nil {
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

func TestFeishuWebhookWakeMigration(t *testing.T) {
	f, h, _ := hookFixture(t)
	if _, err := f.database.db.ExecContext(f.ctx, `DROP INDEX idx_feishu_group_message;
    ALTER TABLE channel_conversation_members DROP COLUMN feishu_bot_app_id;
    ALTER TABLE channel_feishu_webhooks DROP COLUMN wake_binding_id;
    ALTER TABLE channel_feishu_webhooks DROP COLUMN wake_bot_id;
    DELETE FROM schema_migrations WHERE version IN (211,212);`); err != nil {
		t.Fatal(err)
	}
	if err := f.database.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		db, err := Open(f.ctx, f.path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := readHook(f.ctx, db.db, h.InstanceID, h.ChatID)
		if err != nil || got.WakeBotID != "" || !got.Verified || got.Revision != h.Revision || got.SecretRef != h.SecretRef || got.Mode != h.Mode || got.Topics != h.Topics {
			t.Fatalf("legacy webhook changed: %v", err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFeishuWebhookWakeLegacyProofMigration(t *testing.T) {
	f, h, _ := hookFixture(t)
	if _, err := f.database.db.ExecContext(f.ctx, `
 DROP INDEX idx_feishu_group_message;
 ALTER TABLE channel_conversation_members DROP COLUMN feishu_bot_app_id;
 ALTER TABLE channel_feishu_webhooks DROP COLUMN wake_binding_id;
 UPDATE channel_feishu_webhooks SET wake_bot_id='ou_untyped';
 DELETE FROM schema_migrations WHERE version=212;`); err != nil {
		t.Fatal(err)
	}
	if err := f.database.Close(); err != nil {
		t.Fatal(err)
	}
	var revision string
	for range 2 {
		db, err := Open(f.ctx, f.path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := readHook(f.ctx, db.db, h.InstanceID, h.ChatID)
		if err != nil || got.WakeBotID != "" || got.WakeBindingID != "" || !got.Verified || got.Revision == h.Revision || got.Mode != h.Mode || got.SecretRef != h.SecretRef || got.Topics != h.Topics {
			t.Fatalf("legacy wake survived or delivery changed: %v", err)
		}
		if revision != "" && got.Revision != revision {
			t.Fatal("migration repeated")
		}
		revision = got.Revision
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
