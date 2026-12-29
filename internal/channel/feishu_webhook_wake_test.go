package channel

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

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
	for _, id := range []string{"bot", "zcore"} {
		f.check(f.db.UpsertChannelMention(f.ctx, f.group.ID, id, domain.ChannelMention{ExternalUserID: "ou_" + id, IsBot: true, FeishuBotAppID: i.AppID}, f.now, f.instance))
	}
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
		Mentions: []domain.ChannelMention{{ExternalUserID: "ou_bot", DisplayName: "@@same", IsBot: true, FeishuBotAppID: f.instance.AppID}}, FeishuWake: &domain.FeishuWake{AppID: f.instance.AppID, BotID: "ou_bot"}}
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
		"unproven":      func(e *domain.ChannelInboundEnvelope) { e.Mentions[0].FeishuBotAppID = "" },
		"foreign_proof": func(e *domain.ChannelInboundEnvelope) { e.Mentions[0].FeishuBotAppID = "cli_other" },
		"literal":       func(e *domain.ChannelInboundEnvelope) { e.Mentions = nil },
		"user":          func(e *domain.ChannelInboundEnvelope) { e.Mentions[0].IsBot = false },
		"missing":       func(e *domain.ChannelInboundEnvelope) { e.Mentions[0].ExternalUserID = "" },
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

func wakeHost(t *testing.T) *webhookGroup {
	t.Helper()
	f := wakeGroup(t)
	route, err := f.db.ActiveChannelTaskRoute(f.ctx, f.group.ID)
	f.check(err)
	f.check(f.service.UnbindTaskChannelRoute(f.ctx, f.owner.ID, f.task.ID, route.ID))
	f.bindWake("ou_bot")
	return f
}

func TestFeishuWebhookWakeHostDualRetry(t *testing.T) {
	f := wakeHost(t)
	dual := f.wakeEvent()
	dual.MentionedBot = true
	dual.FeishuWake = nil
	first := f.expectWakeState(dual, "received")
	dual.ExternalEventID += "pending"
	pending, dup, err := f.service.ReceiveInbound(f.ctx, f.claims, dual)
	f.check(err)
	if !dup || pending.ID != first.ID {
		t.Fatal("host retry duplicated before processing")
	}
	f.check(f.service.processInboundBatch(f.ctx))
	stored, err := f.db.ChannelInboxReceipt(f.ctx, f.instance.ID, first.ID)
	f.check(err)
	if stored.AHAMessageID == "" || stored.ConversationID != f.group.ID || stored.NormalizedPayload["feishu_wake"] != nil {
		t.Fatal("primary mention did not reach the group host")
	}
	f.bindWake("")
	dual.ExternalEventID += "again"
	retry, dup, err := f.service.ReceiveInbound(f.ctx, f.claims, dual)
	f.check(err)
	if !dup || retry.ID != first.ID || retry.AHAMessageID != stored.AHAMessageID {
		t.Fatal("dual mention redelivered to host with a new event ID")
	}
	dual.ExternalChatID = "oc_distinct"
	dual.ExternalEventID += "other"
	f.expectWakeState(dual, "received")
}

func TestFeishuWebhookWakeReenable(t *testing.T) {
	f := wakeGroup(t)
	f.bindWake("ou_bot")
	old := f.expectWakeState(f.wakeEvent(), "received")
	oldBinding := f.wakeSettings().WakeBindingID
	f.bindWake("")
	f.bindWake("ou_bot")
	fresh := f.expectWakeState(f.wakeEvent(), "received")
	if next := f.wakeSettings().WakeBindingID; next == "" || oldBinding == "" || next == oldBinding {
		t.Fatal("wake lifetime was not renewed")
	}
	f.bindWake("ou_bot") // saving unchanged settings must not invalidate the new message
	f.check(f.service.processInboundBatch(f.ctx))
	before, err := f.db.ChannelInboxReceipt(f.ctx, f.instance.ID, old.ID)
	f.check(err)
	after, err := f.db.ChannelInboxReceipt(f.ctx, f.instance.ID, fresh.ID)
	f.check(err)
	if after.State != "processed" || after.AHAMessageID == "" {
		t.Fatal("dropped current binding")
	}
	if before.AHAMessageID != "" || before.Outcome != store.ErrChannelGroupNotAllowed.Error() {
		t.Fatalf("old receipt survived re-enable: %s", before.Outcome)
	}
}

func (f *webhookGroup) claimHostWake() domain.ChannelInboxReceipt {
	f.t.Helper()
	r := f.expectWakeState(f.wakeEvent(), "received")
	claimed, err := f.db.ClaimChannelInbox(f.ctx, 10, f.now, time.Minute)
	f.check(err)
	if len(claimed) != 1 || claimed[0].ID != r.ID {
		f.t.Fatal("missing claimed receipt")
	}
	return claimed[0]
}

func (f *webhookGroup) writeHostWake(r domain.ChannelInboxReceipt) (domain.TaskRound, domain.AgentInboxItem, error) {
	msg := domain.Message{ID: domain.NewID("msg"), TaskID: f.group.HostTaskID, Role: "user", Sender: "owner", Content: "host input", CreatedAt: f.now}
	round, item, _, _, err := f.db.EnqueueChannelOwnerMessage(f.ctx, r.ID, r.LeaseID, f.group.ID, msg, "main", map[string]any{"conversation_id": f.group.ID, "endpoint": domain.ChannelEndpointGroupDigitalHuman, "route": map[string]any{"mode": "group_qa"}})
	return round, item, err
}

func TestFeishuWebhookWakeHostWrite(t *testing.T) {
	f := wakeHost(t)
	r := f.claimHostWake()
	f.bindWake("")
	if _, _, err := f.writeHostWake(r); !errors.Is(err, store.ErrChannelGroupNotAllowed) {
		t.Fatalf("stale host receipt accepted at write: %v", err)
	}
}

func TestFeishuWebhookWakeHostSchedule(t *testing.T) {
	f := wakeHost(t)
	original := f.claimHostWake()
	_, old, err := f.writeHostWake(original)
	f.check(err)
	f.bindWake("")
	// An approval continuation can reference the old receipt for routing only.
	_, continuation, _, err := f.db.EnqueueChannelContinuationMessage(f.ctx, original.ID, f.group.ID, domain.Message{ID: domain.NewID("msg"), TaskID: f.group.HostTaskID, Role: "user", Sender: "owner", Content: "approved", CreatedAt: f.now}, "main", map[string]any{"endpoint": domain.ChannelEndpointGroupDigitalHuman, "conversation_id": f.group.ID})
	f.check(err)
	f.bindWake("ou_bot")
	round, fresh, err := f.writeHostWake(f.claimHostWake())
	f.check(err)
	host, err := f.db.Task(f.ctx, f.group.HostTaskID)
	f.check(err)
	turn := domain.Turn{ID: domain.NewID("turn"), TaskID: host.ID, RoundID: round.ID, AgentID: "main", Attempt: 1, Required: true, InputMessageID: round.InputMessageID, Status: domain.TurnQueued, RuntimeConfigSnapshotID: host.RuntimeConfigSnapshotID, InboxBatchID: domain.NewID("batch"), QueuedAt: f.now}
	_, claimed, err := f.db.ClaimInboxAndCreateTurn(f.ctx, turn, []domain.AgentInboxItem{old, continuation, fresh}, nil)
	f.check(err)
	if len(claimed) != 2 || claimed[0].ID != continuation.ID || claimed[1].ID != fresh.ID {
		t.Fatalf("scheduled %d rows, expected continuation and current host input only", len(claimed))
	}
}

func TestFeishuWebhookWakeRefreshProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX launcher")
	}
	f := wakeGroup(t)
	f.bindWake("ou_bot")
	f.check(f.secrets.PutMany(map[string]string{f.instance.CredentialRef: "mock"}))
	plugin, err := f.db.ChannelPlugin(f.ctx, f.instance.PluginID)
	f.check(err)
	exe, err := os.Executable()
	f.check(err)
	// Run this test binary as the supervised plugin. The child only records
	// non-secret group fields and the proof capability.
	plugin.ExecutablePath = filepath.Join(t.TempDir(), "wake-probe")
	f.check(os.WriteFile(plugin.ExecutablePath, []byte("#!/bin/sh\nexec '"+strings.ReplaceAll(exe, "'", "'\\''")+"' -test.run='^TestFeishuWebhookWakeProbeChild$'\n"), 0700))
	f.check(f.db.UpsertChannelPlugin(f.ctx, plugin))
	f.service.runCtx, f.service.runtimeBaseURL = f.ctx, "http://127.0.0.1:1"
	defer f.service.stopPluginProcess(f.instance.ID)
	wantOwner := ""
	probe := func(want string) *managedPluginProcess {
		t.Helper()
		f.check(f.service.ensurePluginProcess(f.instance.ID, ""))
		f.service.processMu.Lock()
		proc := f.service.processes[f.instance.ID]
		f.service.processMu.Unlock()
		if proc == nil {
			t.Fatal("managed probe failed to start")
		}
		file := filepath.Join(filepath.Dir(plugin.ExecutablePath), strconv.Itoa(proc.command.Process.Pid))
		for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
			data, err := os.ReadFile(file)
			var got pluginBootstrap
			if err == nil && json.Unmarshal(data, &got) == nil {
				if got.GroupWakeOwners[f.group.ExternalChatID] != wantOwner || !got.FeishuBotMentionProof || len(got.GroupMessageAllowlist) != 1 || got.GroupMessageAllowlist[0] != f.group.ExternalChatID || got.GroupWakeBots[f.group.ExternalChatID] != want {
					t.Fatalf("wrong plugin mapping, want %q", want)
				}
				return proc
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("managed probe did not see bootstrap")
		return nil
	}
	initial := probe("ou_bot")
	f.setOwnerWake(true)
	wantOwner = "ou_owner_fault"
	active := probe("ou_bot")
	if initial == active {
		t.Fatal("missing owner hint reload")
	}
	f.setOwnerWake(true)
	if active != probe("ou_bot") {
		t.Fatal("unchanged owner preference restarted plugin")
	}
	f.setOwnerWake(false)
	wantOwner = ""
	first := probe("ou_bot")
	if first == active {
		t.Fatal("stale owner hint")
	}
	syncTestFeishuGroups(t, f.service, f.claims, f.group.ExternalChatID)
	if probe("ou_bot") != first {
		t.Fatal("restarted without binding changes")
	}
	syncTestFeishuGroups(t, f.service, f.claims, "oc_elsewhere")
	if f.wakeSettings().WakeBotID != "" {
		t.Fatal("binding retained")
	}
	next := probe("")
	if first == next {
		t.Fatal("stale managed process")
	}
	syncTestFeishuGroups(t, f.service, f.claims, "oc_elsewhere")
	if probe("") != next {
		t.Fatal("repeated refresh restarted an unchanged plugin")
	}
}

func TestFeishuWebhookWakeProbeChild(t *testing.T) {
	if len(os.Args) != 2 || os.Args[1] != "-test.run=^TestFeishuWebhookWakeProbeChild$" {
		return
	}
	var hints struct {
		Proof  bool              `json:"feishu_bot_mention_proof"`
		Groups []string          `json:"group_message_allowlist"`
		Wake   map[string]string `json:"group_wake_bots"`
		Owners map[string]string `json:"group_wake_owners"`
	}
	if json.NewDecoder(os.Stdin).Decode(&hints) != nil {
		t.Fatal("bootstrap decode")
	}
	data, _ := json.Marshal(hints)
	if os.WriteFile(strconv.Itoa(os.Getpid()), data, 0600) != nil {
		t.Fatal("probe write")
	}
	time.Sleep(20 * time.Second)
}
