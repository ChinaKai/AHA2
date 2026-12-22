package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// When a provider lookup fails (for example the API quota is gone) the name
// arrives empty or as one of AHA's placeholders. It must not replace a name
// that was already learned.

func TestUpsertObservedParticipantNeverDowngradesResolvedName(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	instance, _ := createDeliveryTestInstance(t, database)
	now := time.Now().UTC()
	upsert := func(user, name, fallback string) string {
		t.Helper()
		identity, err := database.UpsertObservedChannelParticipant(ctx, domain.ChannelIdentityLink{
			ID: domain.NewID("identity"), InstanceID: instance.ID, ExternalUserID: user,
			Role: "participant", DisplayName: name, Status: "active", LinkedAt: now,
		}, fallback)
		if err != nil {
			t.Fatal(err)
		}
		return identity.DisplayName
	}

	const known, fresh = "ou_known", "ou_fresh"
	placeholder := domain.ChannelFallbackDisplayName(domain.ChannelFallbackMember, instance.ID, known)
	if got := upsert(known, "张三", placeholder); got != "张三" {
		t.Fatalf("first real name = %q", got)
	}
	for label, name := range map[string]string{
		"empty":               "",
		"member placeholder":  placeholder,
		"bot placeholder":     domain.ChannelFallbackDisplayName(domain.ChannelFallbackBot, instance.ID, known),
		"owner placeholder":   domain.ChannelFallbackDisplayName(domain.ChannelFallbackOwner, instance.ID, known),
		"padded placeholder":  "  " + placeholder + " ",
		"empty, no fallback ": "",
	} {
		fallback := placeholder
		if label == "empty, no fallback " {
			fallback = ""
		}
		if got := upsert(known, name, fallback); got != "张三" {
			t.Fatalf("%s overwrote the resolved name: %q", label, got)
		}
	}
	// A different real name that merely looks similar is a real name.
	if got := upsert(known, "群成员 张三", placeholder); got != "群成员 张三" {
		t.Fatalf("lookalike real name rejected: %q", got)
	}
	if got := upsert(known, "张三", placeholder); got != "张三" {
		t.Fatalf("real name not restored: %q", got)
	}

	// A never-seen user gets the deterministic placeholder, and a real name
	// that arrives later replaces it.
	freshPlaceholder := domain.ChannelFallbackDisplayName(domain.ChannelFallbackMember, instance.ID, fresh)
	if got := upsert(fresh, "", freshPlaceholder); got != freshPlaceholder {
		t.Fatalf("new user placeholder = %q", got)
	}
	if got := upsert(fresh, freshPlaceholder, freshPlaceholder); got != freshPlaceholder {
		t.Fatalf("placeholder replay = %q", got)
	}
	if got := upsert(fresh, "李四", freshPlaceholder); got != "李四" {
		t.Fatalf("placeholder was not upgraded: %q", got)
	}
	if got := upsert(fresh, "", freshPlaceholder); got != "李四" {
		t.Fatalf("upgraded name lost: %q", got)
	}
}

func TestPromoteChannelConversationScopeKeepsGroupNameOverPlaceholder(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	instance, conversation := createDeliveryTestInstance(t, database)
	now := time.Now().UTC()
	if err := database.UpdateChannelConversationDisplayName(ctx, conversation.ID, "BULBCAM全功能联调群", now); err != nil {
		t.Fatal(err)
	}
	placeholder := domain.ChannelFallbackDisplayName(domain.ChannelFallbackChat, instance.ID, conversation.ExternalChatID)
	for index, name := range []string{"", "  ", placeholder} {
		if err := database.PromoteChannelConversationScope(ctx, conversation.ID, 2, "scope-"+string(rune('a'+index)), name, now); err != nil {
			t.Fatal(err)
		}
		stored, err := database.ChannelConversation(ctx, conversation.ID)
		if err != nil || stored.DisplayName != "BULBCAM全功能联调群" || stored.ScopeKeyVersion != 2 {
			t.Fatalf("promote with %q: %+v, %v", name, stored, err)
		}
	}
	if err := database.PromoteChannelConversationScope(ctx, conversation.ID, 2, "scope-real", "改名后的群", now); err != nil {
		t.Fatal(err)
	}
	if stored, err := database.ChannelConversation(ctx, conversation.ID); err != nil || stored.DisplayName != "改名后的群" {
		t.Fatalf("real name not applied: %+v, %v", stored, err)
	}
}

func TestCompleteFeishuGroupRefreshKeepsResolvedNameOverUnresolved(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	instance, _ := createDeliveryTestInstance(t, database)
	now := time.Now().UTC()
	count := 0
	refresh := func(groups ...domain.FeishuGroup) map[string]string {
		t.Helper()
		count++
		id := "refresh-" + string(rune('a'+count))
		if _, err := database.EnqueueChannelCommand(ctx, domain.ChannelPluginCommand{
			ID: id, InstanceID: instance.ID, Kind: FeishuGroupRefreshCommand, IdempotencyKey: id,
			State: "pending", CreatedAt: now, AvailableAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		leased, err := database.ClaimChannelCommands(ctx, instance.ID, 1, now, time.Minute)
		if err != nil || len(leased) != 1 {
			t.Fatalf("claim refresh: %v, %v", leased, err)
		}
		if _, err := database.CompleteFeishuGroupRefresh(ctx, instance.ID, id, leased[0].LeaseID, groups, now); err != nil {
			t.Fatal(err)
		}
		stored, _, err := database.feishuConversationGroups(ctx, instance.ID)
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]string{}
		for chat, group := range stored {
			names[chat] = group.DisplayName
		}
		return names
	}
	const known, fresh = "oc_known", "oc_fresh"
	knownPlaceholder := domain.ChannelFallbackDisplayName(domain.ChannelFallbackChat, instance.ID, known)
	freshPlaceholder := domain.ChannelFallbackDisplayName(domain.ChannelFallbackChat, instance.ID, fresh)

	if got := refresh(domain.FeishuGroup{ChatID: known, DisplayName: "BULBCAM全功能联调群"}); got[known] != "BULBCAM全功能联调群" {
		t.Fatalf("first refresh = %v", got)
	}
	if got := refresh(domain.FeishuGroup{ChatID: known, DisplayName: ""}, domain.FeishuGroup{ChatID: fresh, DisplayName: freshPlaceholder}); got[known] != "BULBCAM全功能联调群" || got[fresh] != freshPlaceholder {
		t.Fatalf("empty refresh = %v", got)
	}
	if got := refresh(domain.FeishuGroup{ChatID: known, DisplayName: knownPlaceholder}, domain.FeishuGroup{ChatID: fresh, DisplayName: ""}); got[known] != "BULBCAM全功能联调群" || got[fresh] != freshPlaceholder {
		t.Fatalf("placeholder refresh = %v", got)
	}
	if got := refresh(domain.FeishuGroup{ChatID: known, DisplayName: "改名后的群"}, domain.FeishuGroup{ChatID: fresh, DisplayName: "恢复后拿到的群名"}); got[known] != "改名后的群" || got[fresh] != "恢复后拿到的群名" {
		t.Fatalf("resolved refresh = %v", got)
	}
}

func TestListeningMessageNamesSenderFromLearnedNameNotPlaceholder(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	instance, conversation := createDeliveryTestInstance(t, database)
	task := createStoreTestTask(t, database)
	now := time.Now().UTC()
	route, err := database.ActivateOwnerChannelTaskRoute(ctx, instance.ID, conversation.ID, task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	instance, err = database.ChannelInstance(ctx, instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	instance.Config["channel_permission_ids"] = []string{domain.FeishuFullGroupPermission}
	if instance, err = database.UpdateChannelInstance(ctx, instance, instance.Revision); err != nil {
		t.Fatal(err)
	}
	if _, _, err := database.SetFeishuGroupReception(ctx, instance.ID, instance.OwnerID, conversation.ExternalChatID, true, now); err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpsertObservedChannelParticipant(ctx, domain.ChannelIdentityLink{
		ID: domain.NewID("identity"), InstanceID: instance.ID, ExternalUserID: "ou_known",
		Role: "participant", DisplayName: "张三", Status: "active", LinkedAt: now,
	}, "x"); err != nil {
		t.Fatal(err)
	}
	listen := func(id, sender, name string) string {
		t.Helper()
		envelope := domain.ChannelInboundEnvelope{
			InstanceID: instance.ID, ExternalChatID: conversation.ExternalChatID, ExternalMessageID: id, Content: "background " + id,
			ExternalSenderID: sender, SenderDisplayName: name, SenderType: "user",
		}
		if _, _, err := database.ReceiveChannelGroupMessage(ctx, domain.ChannelInboxReceipt{
			ID: id, InstanceID: instance.ID, ExternalEventID: id, EventType: "message",
			State: "received", ReceivedAt: now, OccurredAt: now, PayloadDigest: id,
			NormalizedPayload: map[string]any{"external_chat_id": conversation.ExternalChatID},
		}, route, envelope); err != nil {
			t.Fatal(err)
		}
		var stored string
		if err := database.db.QueryRowContext(ctx, `SELECT sender_name FROM channel_group_listening WHERE message_id=?`, id).Scan(&stored); err != nil {
			t.Fatalf("listening row for %s: %v", id, err)
		}
		return stored
	}
	if got := listen("om_known", "ou_known", ""); got != "张三" {
		t.Fatalf("known sender listened as %q", got)
	}
	if got := listen("om_known_ph", "ou_known", domain.ChannelFallbackDisplayName(domain.ChannelFallbackMember, instance.ID, "ou_known")); got != "张三" {
		t.Fatalf("known sender with placeholder listened as %q", got)
	}
	if got := listen("om_real", "ou_known", "张三丰"); got != "张三丰" {
		t.Fatalf("provider name ignored: %q", got)
	}
	if got, want := listen("om_new", "ou_new", ""), domain.ChannelFallbackDisplayName(domain.ChannelFallbackMember, instance.ID, "ou_new"); got != want {
		t.Fatalf("unknown sender listened as %q, want %q", got, want)
	}
}

func TestListenPendingFeishuTopicUsesReceiptInstanceForSenderName(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	instance, conversation := createDeliveryTestInstance(t, database)
	task := createStoreTestTask(t, database)
	now := time.Now().UTC()
	route, err := database.ActivateOwnerChannelTaskRoute(ctx, instance.ID, conversation.ID, task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpsertObservedChannelParticipant(ctx, domain.ChannelIdentityLink{
		ID: domain.NewID("identity"), InstanceID: instance.ID, ExternalUserID: "ou_known",
		Role: "participant", DisplayName: "张三", Status: "active", LinkedAt: now,
	}, "x"); err != nil {
		t.Fatal(err)
	}
	listen := func(id, sender, name string) string {
		t.Helper()
		envelope := domain.ChannelInboundEnvelope{
			InstanceID: instance.ID, ExternalChatID: conversation.ExternalChatID, ExternalMessageID: id, ThreadID: "omt_pending",
			Content: "pending " + id, ExternalSenderID: sender, SenderDisplayName: name, MentionedBot: true, SenderType: "user",
		}
		if _, _, err := database.ReceiveChannelGroupMessage(ctx, domain.ChannelInboxReceipt{
			ID: id, InstanceID: instance.ID, ExternalEventID: id, EventType: "message",
			State: "received", ReceivedAt: now, OccurredAt: now, PayloadDigest: id,
			NormalizedPayload: map[string]any{"external_chat_id": conversation.ExternalChatID, "thread_id": "omt_pending"},
		}, route, envelope); err != nil {
			t.Fatal(err)
		}
		claimed, err := database.ClaimChannelInbox(ctx, 10, now, time.Minute)
		if err != nil || len(claimed) != 1 || claimed[0].ID != id {
			t.Fatalf("claim %s: %v, %v", id, claimed, err)
		}
		group, err := database.ChannelGroupReceipt(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if listened, err := database.ListenPendingFeishuTopic(ctx, claimed[0], group, envelope, now); err != nil || !listened {
			t.Fatalf("listen %s: %v, %v", id, listened, err)
		}
		var stored string
		if err := database.db.QueryRowContext(ctx, `SELECT sender_name FROM channel_group_listening WHERE message_id=?`, id).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		return stored
	}
	if got := listen("om_empty", "ou_known", ""); got != "张三" {
		t.Fatalf("empty name listened as %q", got)
	}
	historical := domain.ChannelFallbackDisplayName(domain.ChannelFallbackMember, instance.ID, "ou_known")
	if got := listen("om_historical", "ou_known", historical); got != "张三" {
		t.Fatalf("historical placeholder listened as %q", got)
	}
	if got, want := listen("om_unknown", "ou_unknown", ""), domain.ChannelFallbackDisplayName(domain.ChannelFallbackMember, instance.ID, "ou_unknown"); got != want {
		t.Fatalf("unknown member listened as %q, want %q", got, want)
	}
	if got := listen("om_legacy_bot", "ou_known", domain.ChannelLegacyFallbackBot); got != "张三" {
		t.Fatalf("legacy bot placeholder listened as %q", got)
	}
}

func TestChannelConversationSummariesKeepRealNameOverCachedPlaceholder(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	instance, conversation := createDeliveryTestInstance(t, database)
	now := time.Now().UTC()
	if err := database.UpdateChannelConversationDisplayName(ctx, conversation.ID, "BULBCAM全功能联调群", now); err != nil {
		t.Fatal(err)
	}
	instance, err = database.ChannelInstance(ctx, instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Seed the group cache directly so it holds a placeholder under the real name.
	seed := func(name string) {
		t.Helper()
		if _, err := database.db.ExecContext(ctx, `INSERT INTO channel_feishu_groups(instance_id,chat_id,display_name,provider_listed)
			VALUES(?,?,?,1) ON CONFLICT(instance_id,chat_id) DO UPDATE SET display_name=excluded.display_name`,
			instance.ID, conversation.ExternalChatID, name); err != nil {
			t.Fatal(err)
		}
	}
	shown := func() string {
		t.Helper()
		items, err := database.ChannelConversationSummaries(ctx, instance.OwnerID, instance)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.ID == conversation.ID {
				return item.DisplayName
			}
		}
		t.Fatal("conversation not listed")
		return ""
	}
	seed(domain.ChannelFallbackDisplayName(domain.ChannelFallbackChat, instance.ID, conversation.ExternalChatID))
	if got := shown(); got != "BULBCAM全功能联调群" {
		t.Fatalf("placeholder cache hid the real name: %q", got)
	}
	seed("群里改的新名字")
	if got := shown(); got != "群里改的新名字" {
		t.Fatalf("real cached name not shown: %q", got)
	}
}
