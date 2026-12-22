package channel

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func wakeGroup(t *testing.T) *webhookGroup {
	t.Helper()
	f := newWebhookGroup(t, false)
	i, err := f.db.ChannelInstance(f.ctx, f.instance.ID)
	f.check(err)
	i.CredentialConfigured, i.CredentialRef = true, "synthetic"
	i.Config["channel_permission_ids"] = []string{domain.FeishuFullGroupPermission}
	f.instance, err = f.db.UpdateChannelInstance(f.ctx, i, i.Revision)
	f.check(err)
	f.check(f.db.UpdateChannelInstanceHealth(f.ctx, i.ID, "ready", "", f.now, map[string]string{"runtime_bot_open_id": "ou_main"}))
	f.check(f.db.EnsureCurrentChannelBot(f.ctx, f.group.ID, f.now))
	// Claim the fixture's background member sync before testing explicit refreshes.
	_, err = f.service.ClaimCommands(f.ctx, f.claims, 20)
	f.check(err)
	setTestGroupReception(t, f.service, i, f.group.ExternalChatID, true)
	return f
}

func (f *webhookGroup) wakeSettings() store.FeishuWebhook {
	f.t.Helper()
	h, err := f.service.OwnerFeishuWebhook(f.ctx, f.owner.ID, f.instance.ID, f.group.ExternalChatID)
	f.check(err)
	return h
}

func (f *webhookGroup) bindWake(id string) {
	f.t.Helper()
	h := f.wakeSettings()
	saved, err := f.service.UpdateFeishuWebhook(f.ctx, f.owner.ID, f.instance.ID, f.group.ExternalChatID, FeishuWebhookInput{Action: "save", Mode: h.Mode, Topics: h.Topics, WakeBotID: &id, Revision: h.Revision})
	f.check(err)
	if saved.WakeBotID != id || !saved.Verified || saved.Mode != "auto" || !saved.Topics {
		f.t.Fatal("binding changed delivery settings")
	}
}

func (f *webhookGroup) wakeEvent() domain.ChannelInboundEnvelope {
	id := domain.NewID("om")
	return domain.ChannelInboundEnvelope{SchemaVersion: 1, InstanceID: f.instance.ID, ExternalEventID: "evt_" + id, ExternalMessageID: id, EventType: "message", ChatType: "group", ExternalChatID: f.group.ExternalChatID, ExternalSenderID: "ou_asker", SenderType: "user", OccurredAt: f.now, Content: "@@@same ping",
		Mentions: []domain.ChannelMention{{ExternalUserID: "ou_bot", DisplayName: "@@same", IsBot: true}}, FeishuWake: &domain.FeishuWake{AppID: f.instance.AppID, BotID: "ou_bot"}}
}

func (f *webhookGroup) expectWakeState(e domain.ChannelInboundEnvelope, state string) domain.ChannelInboxReceipt {
	f.t.Helper()
	r, dup, err := f.service.ReceiveInbound(f.ctx, f.claims, e)
	if err != nil || dup || r.State != state {
		f.t.Fatalf("state=%q want=%q duplicate=%v err=%v", r.State, state, dup, err)
	}
	return r
}

func TestFeishuWebhookWakeIsolation(t *testing.T) {
	f := wakeGroup(t)
	h := f.wakeSettings()
	if !h.WakeAvailable || len(h.WakeBots) != 2 || h.WakeBotID != "" {
		t.Fatalf("unexpected candidates: %+v", h.WakeBots)
	}
	for _, id := range []string{"ou_asker", "ou_human", "ou_main", "ou_never_seen", "invalid"} {
		if _, err := f.service.UpdateFeishuWebhook(f.ctx, f.owner.ID, f.instance.ID, f.group.ExternalChatID, FeishuWebhookInput{Action: "save", Mode: "auto", WakeBotID: &id, Revision: h.Revision}); err == nil {
			t.Fatalf("accepted %s", id)
		}
	}
	f.expectWakeState(f.wakeEvent(), "listening")
	f.bindWake("ou_bot")
	other, _ := f.readyInstance(t, f.service, "feishu", "Other", "cli_other", "ou_other_owner")
	if _, ok, err := f.db.FeishuWakeHook(f.ctx, other.ID, f.group.ExternalChatID, f.instance.AppID, "ou_bot"); ok || err != nil {
		t.Fatal("different instance matched")
	}
	wrong := f.wakeEvent()
	wrong.InstanceID = other.ID
	if _, _, err := f.service.ReceiveInbound(f.ctx, f.claims, wrong); err == nil {
		t.Fatal("wrong instance accepted")
	}
	syncTestFeishuGroups(t, f.service, f.claims, f.group.ExternalChatID, "oc_elsewhere")
	setTestGroupReception(t, f.service, f.instance, "oc_elsewhere", true)
	for name, change := range map[string]func(*domain.ChannelInboundEnvelope){
		"literal": func(e *domain.ChannelInboundEnvelope) { e.Mentions = nil },
		"user":    func(e *domain.ChannelInboundEnvelope) { e.Mentions[0].IsBot = false },
		"missing": func(e *domain.ChannelInboundEnvelope) { e.Mentions[0].ExternalUserID = "" },
		"other": func(e *domain.ChannelInboundEnvelope) {
			e.Mentions[0].ExternalUserID = "ou_zcore"
			e.FeishuWake.BotID = "ou_zcore"
		},
		"case":        func(e *domain.ChannelInboundEnvelope) { e.Mentions[0].ExternalUserID = "ou_Bot" },
		"legacy":      func(e *domain.ChannelInboundEnvelope) { e.FeishuWake = nil },
		"wrong_app":   func(e *domain.ChannelInboundEnvelope) { e.FeishuWake.AppID = "cli_other" },
		"wrong_group": func(e *domain.ChannelInboundEnvelope) { e.ExternalChatID = "oc_elsewhere" },
		"topic":       func(e *domain.ChannelInboundEnvelope) { e.ThreadID = "omt_new"; e.Mentions = nil },
	} {
		t.Run(name, func(t *testing.T) {
			e := f.wakeEvent()
			change(&e)
			r, dup, err := f.service.ReceiveInbound(f.ctx, f.claims, e)
			if err != nil || dup || r.State != "listening" {
				t.Fatalf("state=%s duplicate=%v err=%v", r.State, dup, err)
			}
		})
	}
	topic := f.wakeEvent()
	topic.ThreadID = "omt_new"
	receipt := f.expectWakeState(topic, "received")
	meta, err := f.db.ChannelGroupReceipt(f.ctx, receipt.ID)
	f.check(err)
	if receipt.NormalizedPayload["thread_id"] != topic.ThreadID || meta.TargetTaskID != f.task.ID || meta.RouteID == "" {
		t.Fatal("lost topic route")
	}
	f.bindWake("ou_zcore")
	f.expectWakeState(f.wakeEvent(), "listening")
	if err := f.service.processInboundBatch(f.ctx); err != nil {
		t.Fatal(err)
	}
	stored, err := f.db.ChannelInboxReceipt(f.ctx, f.instance.ID, receipt.ID)
	f.check(err)
	if stored.State != "failed" || stored.Outcome != store.ErrChannelGroupNotAllowed.Error() {
		t.Fatalf("stale pending wake: %s %s", stored.State, stored.Outcome)
	}
	f.bindWake("")
	f.expectWakeState(f.wakeEvent(), "listening")
}

func TestFeishuWebhookWakeInvalidation(t *testing.T) {
	for _, reason := range []string{"address", "remove", "secret", "reception", "permission", "application", "group_lost", "retest"} {
		t.Run(reason, func(t *testing.T) {
			f := wakeGroup(t)
			f.bindWake("ou_bot")
			h := f.wakeSettings()
			switch reason {
			case "address", "remove", "retest":
				input := FeishuWebhookInput{Action: "save", Mode: "app", Revision: h.Revision, WakeBotID: &h.WakeBotID}
				if reason == "address" {
					input.Mode = "auto"
					input.Address = "https://open.feishu.cn/open-apis/bot/v2/hook/replacement"
				}
				if reason == "retest" {
					input.Action = "test"
					input.ConfirmSend = true
				}
				_, err := f.service.UpdateFeishuWebhook(f.ctx, f.owner.ID, f.instance.ID, f.group.ExternalChatID, input)
				f.check(err)
			case "secret":
				f.check(f.service.secrets.DeleteMany([]string{h.SecretRef}))
			case "reception":
				setTestGroupReception(t, f.service, f.instance, f.group.ExternalChatID, false)
			case "permission", "application":
				i := f.instance
				if reason == "permission" {
					delete(i.Config, "channel_permission_ids")
				} else {
					i.AppID = "cli_replaced"
				}
				_, err := f.db.UpdateChannelInstance(f.ctx, i, i.Revision)
				f.check(err)
			case "group_lost":
				syncTestFeishuGroups(t, f.service, f.claims, "oc_other")
			}
			cfg := f.wakeSettings()
			if reason != "secret" && cfg.WakeBotID != "" {
				t.Fatal("old binding retained")
			}
			if reason == "secret" && cfg.WakeAvailable {
				t.Fatal("missing credential treated as valid")
			}
			e := f.wakeEvent()
			if reason == "reception" || reason == "permission" {
				if _, _, err := f.service.ReceiveInbound(f.ctx, f.claims, e); !errors.Is(err, store.ErrChannelGroupNotAllowed) {
					t.Fatalf("policy bypass: %v", err)
				}
			} else {
				f.expectWakeState(e, "listening")
			}
			e = f.wakeEvent()
			e.MentionedBot = true
			r := f.expectWakeState(e, "received")
			if r.NormalizedPayload["feishu_wake"] != nil {
				t.Fatal("dual mention depended on stale binding")
			}
		})
	}
}

func TestFeishuWebhookWakeHostDedup(t *testing.T) {
	f := wakeGroup(t)
	route, err := f.db.ActiveChannelTaskRoute(f.ctx, f.group.ID)
	f.check(err)
	f.check(f.service.UnbindTaskChannelRoute(f.ctx, f.owner.ID, f.task.ID, route.ID))
	earlier := f.wakeEvent()
	background := f.expectWakeState(earlier, "listening")
	f.bindWake("ou_bot")
	retry := func(e domain.ChannelInboundEnvelope, id string) {
		t.Helper()
		e.ExternalEventID += "retry"
		got, duplicate, err := f.service.ReceiveInbound(f.ctx, f.claims, e)
		if err != nil || !duplicate || got.ID != id {
			t.Fatalf("redelivery was not deduplicated: %v %v", duplicate, err)
		}
	}
	retry(earlier, background.ID)
	current := f.wakeEvent()
	r := f.expectWakeState(current, "received")
	retry(current, r.ID)
	if _, err := f.db.ChannelGroupReceipt(f.ctx, r.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("ordinary host mention gained a topic batch")
	}
	f.check(f.service.processInboundBatch(f.ctx))
	stored, err := f.db.ChannelInboxReceipt(f.ctx, f.instance.ID, r.ID)
	f.check(err)
	if stored.State != "processed" || stored.ConversationID != f.group.ID || stored.AHAMessageID == "" {
		t.Fatalf("host wake failed: %s %s", stored.State, stored.Outcome)
	}
}
