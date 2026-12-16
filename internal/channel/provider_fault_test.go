package channel

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func execTestSQL(t *testing.T, dataDir string, statements ...string) {
	t.Helper()
	raw, err := sql.Open("sqlite", filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, stmt := range statements {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
}

func setupFeishuAutoGroupFixture(t *testing.T) (*providerTestEnv, *Service, domain.ChannelInstance, RuntimeClaims, domain.ChannelConversation, domain.Task, *recordedHookTransport, string) {
	t.Helper()
	env := newProviderTestEnv(t)
	installSyntheticPlugin(t, env.pluginsRoot, "feishu", "飞书", nil)
	hookRT := &recordedHookTransport{}
	svc := env.newService(Config{FeishuWebhookTransport: hookRT})
	if err := svc.RefreshPlugins(env.ctx); err != nil {
		t.Fatal(err)
	}
	instance, claims := env.readyInstance(t, svc, "feishu", "FaultFeishu", "cli_feishu_fault", "ou_owner_fault")
	const chat = "oc_fault_group"
	syncTestFeishuGroups(t, svc, claims, chat)
	h, err := svc.UpdateFeishuWebhook(env.ctx, env.owner.ID, instance.ID, chat, FeishuWebhookInput{
		Action: "save", Mode: "auto", Topics: true,
		Address: "https://open.feishu.cn/open-apis/bot/v2/hook/fault-group-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	h.Verified = true
	if err := env.db.SaveFeishuWebhook(env.ctx, env.owner.ID, &h, false); err != nil {
		t.Fatal(err)
	}
	grpEnv := domain.ChannelInboundEnvelope{
		SchemaVersion: 1, RequestID: "flt-grp", InstanceID: instance.ID, ExternalEventID: "flt-ev-1",
		EventType: "message", OccurredAt: env.now, ChatType: "group", ExternalChatID: chat,
		ExternalSenderID: "ou_flt_member", ExternalMessageID: "om_flt_1", SenderType: "user",
		Content: "fault test question", MentionedBot: true,
	}
	r, _, err := svc.ReceiveInbound(env.ctx, claims, grpEnv)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.processInboundBatch(env.ctx); err != nil {
		t.Fatal(err)
	}
	storedR, err := env.db.ChannelInboxReceipt(env.ctx, instance.ID, r.ID)
	if err != nil || storedR.ConversationID == "" {
		t.Fatalf("group receipt=%+v err=%v", storedR, err)
	}
	grpConv, err := env.db.ChannelConversation(env.ctx, storedR.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	workTask, err := env.app.CreateTask(env.ctx, app.CreateTaskInput{
		ProjectID: env.workProject.ID, WorkspaceID: env.workWorkspace.ID,
		Title: "Fault Work", Request: "Fault Work", Isolation: "inplace", Backend: "stub",
		ModelSource: "provider", ModelID: "model-stub", WireModel: "stub",
		Filesystem: "workspace-write", Approval: "never", CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "inherit",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BindTaskChannelRoute(env.ctx, env.owner.ID, workTask.ID, grpConv.ID, BindTaskChannelOptions{SharedContextAcknowledged: true}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		items, _ := svc.ClaimDeliveries(env.ctx, claims, 20)
		for _, d := range items {
			_ = svc.AckDelivery(env.ctx, claims, d.ID, d.LeaseID, "om_flt_init_"+d.ID, "req_flt_init", nil)
		}
		tk, err := env.db.Task(env.ctx, grpConv.HostTaskID)
		if err == nil && tk.Status == domain.TaskWaitingUser {
			for range 10 {
				more, _ := svc.ClaimDeliveries(env.ctx, claims, 20)
				if len(more) == 0 {
					break
				}
				for _, d := range more {
					_ = svc.AckDelivery(env.ctx, claims, d.ID, d.LeaseID, "om_flt_init2_"+d.ID, "req_flt_init2", nil)
				}
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	return env, svc, instance, claims, grpConv, workTask, hookRT, chat
}

func TestDeliveryProviderFaultS1PluginTableUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name          string
		stripPluginID bool
	}{
		{name: "claims_with_plugin_id", stripPluginID: false},
		{name: "claims_instance_id_only", stripPluginID: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, svc, instance, claims, grpConv, workTask, hookRT, chat := setupFeishuAutoGroupFixture(t)
			if tc.stripPluginID {
				claims.PluginID = ""
			}
			env.now = env.now.Add(2 * time.Second)
			d, _, _, err := env.db.EnqueueTaskChannelOutreachTo(env.ctx, store.TaskChannelOutreachRequest{
				TaskID: workTask.ID, TurnID: "turn-s1", RequestID: "req-s1-" + tc.name,
				Message: "s1 quota message", Purpose: "update", ConversationID: grpConv.ID, At: env.now,
			})
			if err != nil {
				t.Fatal(err)
			}
			items, err := svc.ClaimDeliveries(env.ctx, claims, 10)
			if err != nil || len(items) != 1 || items[0].ID != d.ID {
				t.Fatalf("claim=%+v err=%v", items, err)
			}
			leased := items[0]

			// Inject channel_plugins table outage: store.ChannelInstance swallows plugin
			// read errors and leaves ProviderKey empty. NackDelivery must fail explicitly
			// instead of falling through as an ordinary adapter-less NACK.
			execTestSQL(t, env.dataDir, "PRAGMA foreign_keys=OFF", "ALTER TABLE channel_plugins RENAME TO channel_plugins_broken")
			restored := false
			defer func() {
				if !restored {
					execTestSQL(t, env.dataDir, "PRAGMA foreign_keys=OFF", "ALTER TABLE channel_plugins_broken RENAME TO channel_plugins")
				}
			}()

			// Scope and envelope validation must still run before any DB lookup.
			noAckClaims := RuntimeClaims{InstanceID: instance.ID, PluginID: claims.PluginID, Scopes: map[string]bool{"channel.delivery.claim": true}}
			if err := svc.NackDelivery(env.ctx, noAckClaims, leased.ID, leased.LeaseID, store.FeishuMonthLimit, "confirmed_failure", 0, false, "req-scope"); !errors.Is(err, ErrCapabilityScope) {
				t.Fatalf("missing ack scope must still return ErrCapabilityScope, got %v", err)
			}
			if err := svc.NackDelivery(env.ctx, claims, leased.ID, leased.LeaseID, store.FeishuMonthLimit, "bogus", 0, false, "req-env"); err == nil || !strings.Contains(err.Error(), "invalid_envelope") {
				t.Fatalf("invalid certainty must still return invalid_envelope, got %v", err)
			}

			// Monthly quota NACK under plugin-table outage must return an error and keep the lease intact.
			if err := svc.NackDelivery(env.ctx, claims, leased.ID, leased.LeaseID, store.FeishuMonthLimit, "confirmed_failure", 0, false, "req-s1-fail"); err == nil {
				t.Fatal("expected error when channel_plugins is unavailable, got nil (silently fell back to ordinary NACK)")
			}
			stored, err := env.db.ChannelDelivery(env.ctx, leased.ID)
			if err != nil {
				t.Fatal(err)
			}
			if stored.State != "leased" || stored.LeaseID != leased.LeaseID || stored.Attempts != 1 || hookRT.postCount() != 0 {
				t.Fatalf("outage must preserve lease without fallback: stored=%+v posts=%d", stored, hookRT.postCount())
			}

			// Restore channel_plugins: quota must still be unset and retrying the same lease
			// must deliver once via Feishu webhook and record monthly quota.
			execTestSQL(t, env.dataDir, "PRAGMA foreign_keys=OFF", "ALTER TABLE channel_plugins_broken RENAME TO channel_plugins")
			restored = true
			hookBefore, err := svc.OwnerFeishuWebhook(env.ctx, env.owner.ID, instance.ID, chat)
			if err != nil || hookBefore.Limited {
				t.Fatalf("outage must not set monthly quota: hook=%+v err=%v", hookBefore, err)
			}
			if err := svc.NackDelivery(env.ctx, claims, leased.ID, leased.LeaseID, store.FeishuMonthLimit, "confirmed_failure", 0, false, "req-s1-retry"); err != nil {
				t.Fatalf("retry after recovery failed: %v", err)
			}
			stored, err = env.db.ChannelDelivery(env.ctx, leased.ID)
			if err != nil || stored.State != "delivered" || stored.OutcomeCertainty != "provider_accepted" || stored.Attempts != 1 || hookRT.postCount() != 1 {
				t.Fatalf("recovery fallback failed: stored=%+v posts=%d err=%v", stored, hookRT.postCount(), err)
			}
			hookAfter, err := svc.OwnerFeishuWebhook(env.ctx, env.owner.ID, instance.ID, chat)
			if err != nil || !hookAfter.Limited {
				t.Fatalf("recovery fallback must record monthly quota: hook=%+v err=%v", hookAfter, err)
			}
			// Replaying the same finalized lease NACK must stay idempotent without sending a duplicate webhook POST.
			if err := svc.NackDelivery(env.ctx, claims, leased.ID, leased.LeaseID, store.FeishuMonthLimit, "confirmed_failure", 0, false, "req-s1-dup"); err != nil {
				t.Fatalf("duplicate finalized lease NACK failed: %v", err)
			}
			if hookRT.postCount() != 1 {
				t.Fatalf("duplicate NACK sent extra webhook post: posts=%d", hookRT.postCount())
			}
		})
	}
}

func setupAdapterlessAcmeFixture(t *testing.T) (*providerTestEnv, *Service, domain.ChannelInstance, RuntimeClaims, domain.ChannelConversation) {
	t.Helper()
	env := newProviderTestEnv(t)
	installSyntheticPlugin(t, env.pluginsRoot, "acme", "AcmeChat", nil)
	svc := env.newService(Config{}) // DefaultDeliveryProviders only wires feishu; acme is legitimately adapter-less.
	if err := svc.RefreshPlugins(env.ctx); err != nil {
		t.Fatal(err)
	}
	instance, claims := env.readyInstance(t, svc, "acme", "FaultAcme", "acme_app_flt", "acme_owner_flt")
	grpEnv := domain.ChannelInboundEnvelope{
		SchemaVersion: 1, RequestID: "acme-flt-in", InstanceID: instance.ID, ExternalEventID: "acme-flt-ev",
		EventType: "message", OccurredAt: env.now, ChatType: "group", ExternalChatID: "acme_flt_grp",
		ExternalSenderID: "acme_flt_u", ExternalMessageID: "acme_flt_m", Content: "hi", MentionedBot: true,
	}
	r, _, err := svc.ReceiveInbound(env.ctx, claims, grpEnv)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.processInboundBatch(env.ctx); err != nil {
		t.Fatal(err)
	}
	storedR, err := env.db.ChannelInboxReceipt(env.ctx, instance.ID, r.ID)
	if err != nil || storedR.ConversationID == "" {
		t.Fatalf("acme receipt=%+v err=%v", storedR, err)
	}
	conv, err := env.db.ChannelConversation(env.ctx, storedR.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		items, _ := svc.ClaimDeliveries(env.ctx, claims, 20)
		for _, d := range items {
			_ = svc.AckDelivery(env.ctx, claims, d.ID, d.LeaseID, "acme_init_"+d.ID, "req_init", nil)
		}
		tk, err := env.db.Task(env.ctx, conv.HostTaskID)
		if err == nil && tk.Status == domain.TaskWaitingUser {
			for range 10 {
				more, _ := svc.ClaimDeliveries(env.ctx, claims, 20)
				if len(more) == 0 {
					break
				}
				for _, d := range more {
					_ = svc.AckDelivery(env.ctx, claims, d.ID, d.LeaseID, "acme_init2_"+d.ID, "req_init2", nil)
				}
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	return env, svc, instance, claims, conv
}

func TestDeliveryProviderFaultS2ClaimDoesNotLeaseOnLookupFailure(t *testing.T) {
	t.Run("instance_id_only_channel_instances_outage", func(t *testing.T) {
		env, svc, instance, claims, conv := setupAdapterlessAcmeFixture(t)
		claims.PluginID = ""

		if err := env.db.EnqueueChannelControlDelivery(env.ctx, instance.ID, conv.ID, "s2-inst-outage", "agent_reply", map[string]any{"kind": "agent_reply", "text": "s2 body"}, env.now); err != nil {
			t.Fatal(err)
		}
		beforeList, err := env.db.ChannelDeliveries(env.ctx, instance.ID, 50)
		if err != nil {
			t.Fatal(err)
		}
		var target domain.ChannelDelivery
		for _, item := range beforeList {
			if item.SemanticPayload["text"] == "s2 body" {
				target = item
			}
		}
		if target.ID == "" || target.State != "pending" || target.Attempts != 0 {
			t.Fatalf("unexpected queued target=%+v", target)
		}

		execTestSQL(t, env.dataDir, "PRAGMA foreign_keys=OFF", "ALTER TABLE channel_instances RENAME TO channel_instances_broken")
		restored := false
		defer func() {
			if !restored {
				execTestSQL(t, env.dataDir, "PRAGMA foreign_keys=OFF", "ALTER TABLE channel_instances_broken RENAME TO channel_instances")
			}
		}()

		// Scope check must still precede DB lookup.
		noClaimClaims := RuntimeClaims{InstanceID: instance.ID, Scopes: map[string]bool{"channel.delivery.ack": true}}
		if _, err := svc.ClaimDeliveries(env.ctx, noClaimClaims, 10); !errors.Is(err, ErrCapabilityScope) {
			t.Fatalf("missing claim scope expected ErrCapabilityScope, got %v", err)
		}

		// Provider lookup fails before ClaimChannelDeliveries: delivery must remain pending with attempts=0 and 0 attempts rows.
		if items, err := svc.ClaimDeliveries(env.ctx, claims, 10); err == nil || len(items) != 0 {
			t.Fatalf("expected error on channel_instances outage, got items=%+v err=%v", items, err)
		}
		during, err := env.db.ChannelDelivery(env.ctx, target.ID)
		if err != nil {
			t.Fatal(err)
		}
		duringAttempts, err := env.db.ChannelDeliveryAttempts(env.ctx, target.ID)
		if err != nil {
			t.Fatal(err)
		}
		if during.State != "pending" || during.LeaseID != "" || during.Attempts != 0 || len(duringAttempts) != 0 {
			t.Fatalf("lookup failure must not lease delivery: delivery=%+v attempts=%+v", during, duringAttempts)
		}

		// Recover and verify clean single-attempt delivery without duplicates.
		execTestSQL(t, env.dataDir, "PRAGMA foreign_keys=OFF", "ALTER TABLE channel_instances_broken RENAME TO channel_instances")
		restored = true
		items, err := svc.ClaimDeliveries(env.ctx, claims, 10)
		if err != nil || len(items) != 1 || items[0].ID != target.ID || items[0].Attempts != 1 {
			t.Fatalf("claim after recovery: items=%+v err=%v", items, err)
		}
		if err := svc.AckDelivery(env.ctx, claims, items[0].ID, items[0].LeaseID, "acme_msg_s2", "acme_req_s2", nil); err != nil {
			t.Fatal(err)
		}
		final, err := env.db.ChannelDelivery(env.ctx, target.ID)
		if err != nil || final.State != "delivered" || final.Attempts != 1 || final.ProviderMessageID != "acme_msg_s2" {
			t.Fatalf("final delivery=%+v err=%v", final, err)
		}
		finalAttempts, err := env.db.ChannelDeliveryAttempts(env.ctx, target.ID)
		if err != nil || len(finalAttempts) != 1 || finalAttempts[0].Outcome != "provider_accepted" || finalAttempts[0].FinishedAt.IsZero() {
			t.Fatalf("final attempts=%+v err=%v", finalAttempts, err)
		}
	})

	t.Run("claims_with_plugin_id_channel_plugins_outage", func(t *testing.T) {
		env, svc, instance, claims, conv := setupAdapterlessAcmeFixture(t)
		if claims.PluginID == "" {
			t.Fatal("expected authenticated claims to carry PluginID")
		}
		if err := env.db.EnqueueChannelControlDelivery(env.ctx, instance.ID, conv.ID, "s2-plug-outage", "agent_reply", map[string]any{"kind": "agent_reply", "text": "s2 plug body"}, env.now); err != nil {
			t.Fatal(err)
		}
		beforeList, _ := env.db.ChannelDeliveries(env.ctx, instance.ID, 50)
		var target domain.ChannelDelivery
		for _, item := range beforeList {
			if item.SemanticPayload["text"] == "s2 plug body" {
				target = item
			}
		}
		if target.ID == "" {
			t.Fatal("missing target delivery")
		}

		execTestSQL(t, env.dataDir, "PRAGMA foreign_keys=OFF", "ALTER TABLE channel_plugins RENAME TO channel_plugins_broken")
		restored := false
		defer func() {
			if !restored {
				execTestSQL(t, env.dataDir, "PRAGMA foreign_keys=OFF", "ALTER TABLE channel_plugins_broken RENAME TO channel_plugins")
			}
		}()

		if items, err := svc.ClaimDeliveries(env.ctx, claims, 10); err == nil || len(items) != 0 {
			t.Fatalf("expected error on channel_plugins outage, got items=%+v err=%v", items, err)
		}
		during, err := env.db.ChannelDelivery(env.ctx, target.ID)
		if err != nil {
			t.Fatal(err)
		}
		duringAttempts, err := env.db.ChannelDeliveryAttempts(env.ctx, target.ID)
		if err != nil {
			t.Fatal(err)
		}
		if during.State != "pending" || during.LeaseID != "" || during.Attempts != 0 || len(duringAttempts) != 0 {
			t.Fatalf("plugin lookup failure must not lease delivery: delivery=%+v attempts=%+v", during, duringAttempts)
		}

		execTestSQL(t, env.dataDir, "PRAGMA foreign_keys=OFF", "ALTER TABLE channel_plugins_broken RENAME TO channel_plugins")
		restored = true
		items, err := svc.ClaimDeliveries(env.ctx, claims, 10)
		if err != nil || len(items) != 1 || items[0].ID != target.ID || items[0].Attempts != 1 {
			t.Fatalf("claim after recovery: items=%+v err=%v", items, err)
		}
		if err := svc.AckDelivery(env.ctx, claims, items[0].ID, items[0].LeaseID, "acme_msg_s2p", "acme_req_s2p", nil); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("claims_with_plugin_id_reuses_plugin_lookup_without_channel_instances", func(t *testing.T) {
		env, svc, instance, claims, conv := setupAdapterlessAcmeFixture(t)
		if err := env.db.EnqueueChannelControlDelivery(env.ctx, instance.ID, conv.ID, "s2-reuse", "agent_reply", map[string]any{"kind": "agent_reply", "text": "s2 reuse body"}, env.now); err != nil {
			t.Fatal(err)
		}
		execTestSQL(t, env.dataDir, "PRAGMA foreign_keys=OFF", "ALTER TABLE channel_instances RENAME TO channel_instances_broken")
		restored := false
		defer func() {
			if !restored {
				execTestSQL(t, env.dataDir, "PRAGMA foreign_keys=OFF", "ALTER TABLE channel_instances_broken RENAME TO channel_instances")
			}
		}()

		items, err := svc.ClaimDeliveries(env.ctx, claims, 10)
		if err != nil || len(items) != 1 || items[0].SemanticPayload["text"] != "s2 reuse body" {
			t.Fatalf("adapter-less provider with PluginID should claim via ChannelPlugin without redundant ChannelInstance query: items=%+v err=%v", items, err)
		}
		execTestSQL(t, env.dataDir, "PRAGMA foreign_keys=OFF", "ALTER TABLE channel_instances_broken RENAME TO channel_instances")
		restored = true
		if err := svc.AckDelivery(env.ctx, claims, items[0].ID, items[0].LeaseID, "acme_msg_reuse", "acme_req_reuse", nil); err != nil {
			t.Fatal(err)
		}
	})
}

func TestFeishuMonthlyCodeWithUnknownCertaintyDoesNotTriggerFallbackOrQuota(t *testing.T) {
	env, svc, instance, claims, grpConv, workTask, hookRT, chat := setupFeishuAutoGroupFixture(t)

	// 1. Monthly quota error code with certainty="unknown" must neither set quota nor trigger webhook fallback.
	env.now = env.now.Add(2 * time.Second)
	dUnk, _, _, err := env.db.EnqueueTaskChannelOutreachTo(env.ctx, store.TaskChannelOutreachRequest{
		TaskID: workTask.ID, TurnID: "turn-s3", RequestID: "req-s3-unk",
		Message: "monthly code with unknown certainty", Purpose: "update", ConversationID: grpConv.ID, At: env.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	items, err := svc.ClaimDeliveries(env.ctx, claims, 10)
	if err != nil || len(items) != 1 || items[0].ID != dUnk.ID {
		t.Fatalf("claim dUnk=%+v err=%v", items, err)
	}
	if err := svc.NackDelivery(env.ctx, claims, dUnk.ID, items[0].LeaseID, store.FeishuMonthLimit, "unknown", 0, false, "req-p-s3-unk"); err != nil {
		t.Fatal(err)
	}
	stored, err := env.db.ChannelDelivery(env.ctx, dUnk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.State != "pending" || stored.OutcomeCertainty != "unknown" || stored.LastErrorCode != store.FeishuMonthLimit || stored.Attempts != 1 {
		t.Fatalf("monthly+unknown must stay pending with unknown certainty: stored=%+v", stored)
	}
	if hookRT.postCount() != 0 {
		t.Fatalf("monthly+unknown must not trigger webhook fallback: posts=%d", hookRT.postCount())
	}
	hookState, err := svc.OwnerFeishuWebhook(env.ctx, env.owner.ID, instance.ID, chat)
	if err != nil || hookState.Limited {
		t.Fatalf("monthly+unknown must not set monthly quota: hook=%+v err=%v", hookState, err)
	}

	// Reclaim on primary path and confirm normal ACK succeeds without webhook fallback.
	reclaimed, err := svc.ClaimDeliveries(env.ctx, claims, 10)
	if err != nil || len(reclaimed) != 1 || reclaimed[0].ID != dUnk.ID {
		t.Fatalf("reclaim dUnk=%+v err=%v", reclaimed, err)
	}
	if err := svc.AckDelivery(env.ctx, claims, reclaimed[0].ID, reclaimed[0].LeaseID, "om_s3_primary_ok", "req-p-s3-ok", nil); err != nil {
		t.Fatal(err)
	}
	if hookRT.postCount() != 0 {
		t.Fatalf("primary retry after monthly+unknown must not hit webhook: posts=%d", hookRT.postCount())
	}

	// 2. Contrast: confirmed_failure with the same monthly quota code triggers fallback and sets quota.
	env.now = env.now.Add(2 * time.Second)
	dConfirmed, _, _, err := env.db.EnqueueTaskChannelOutreachTo(env.ctx, store.TaskChannelOutreachRequest{
		TaskID: workTask.ID, TurnID: "turn-s3-2", RequestID: "req-s3-confirmed",
		Message: "monthly code with confirmed_failure", Purpose: "update", ConversationID: grpConv.ID, At: env.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	items, err = svc.ClaimDeliveries(env.ctx, claims, 10)
	if err != nil || len(items) != 1 || items[0].ID != dConfirmed.ID {
		t.Fatalf("claim dConfirmed=%+v err=%v", items, err)
	}
	if err := svc.NackDelivery(env.ctx, claims, dConfirmed.ID, items[0].LeaseID, store.FeishuMonthLimit, "confirmed_failure", 0, false, "req-p-s3-conf"); err != nil {
		t.Fatal(err)
	}
	stored, err = env.db.ChannelDelivery(env.ctx, dConfirmed.ID)
	if err != nil || stored.State != "delivered" || stored.OutcomeCertainty != "provider_accepted" || hookRT.postCount() != 1 {
		t.Fatalf("monthly+confirmed_failure should deliver via fallback: stored=%+v posts=%d err=%v", stored, hookRT.postCount(), err)
	}
	hookState, err = svc.OwnerFeishuWebhook(env.ctx, env.owner.ID, instance.ID, chat)
	if err != nil || !hookState.Limited {
		t.Fatalf("monthly+confirmed_failure must set monthly quota: hook=%+v err=%v", hookState, err)
	}
}
