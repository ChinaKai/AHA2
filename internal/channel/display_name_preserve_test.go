package channel

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Feishu reports names empty once its API quota is gone. These tests pin that
// an unresolved name never replaces one that was already learned, while a
// never-seen member or group still gets a stable placeholder that a real name
// can later replace.

func displayNameEnvelope(instance domain.ChannelInstance, chat, chatName, sender, senderName, event string) domain.ChannelInboundEnvelope {
	return domain.ChannelInboundEnvelope{
		SchemaVersion: 1, InstanceID: instance.ID, EventType: "message", ChatType: "group",
		ExternalChatID: chat, ChatDisplayName: chatName, ExternalSenderID: sender, SenderDisplayName: senderName,
		ExternalEventID: "ev-" + event, ExternalMessageID: "om-" + event, Content: "hello " + event,
		MentionedBot: true, SenderType: "user", OccurredAt: time.Now().UTC(),
	}
}

func receiveAndProcess(t *testing.T, service *Service, claims RuntimeClaims, envelope domain.ChannelInboundEnvelope) {
	t.Helper()
	ctx := context.Background()
	if _, duplicate, err := service.ReceiveInbound(ctx, claims, envelope); err != nil || duplicate {
		t.Fatalf("receive %s: duplicate=%v err=%v", envelope.ExternalEventID, duplicate, err)
	}
	if err := service.processInboundBatch(ctx); err != nil {
		t.Fatal(err)
	}
}

// receiveLegacyReceipt stores a receipt the way an older core persisted it:
// the placeholder names were already written into the payload.
func receiveLegacyReceipt(t *testing.T, service *Service, instance domain.ChannelInstance, envelope domain.ChannelInboundEnvelope) {
	t.Helper()
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	receipt := domain.ChannelInboxReceipt{
		ID: domain.NewID("channel_inbox"), InstanceID: instance.ID, ExternalEventID: envelope.ExternalEventID, EventType: "message",
		PayloadDigest: envelope.ExternalEventID, NormalizedPayload: payload, State: "received", OccurredAt: now, ReceivedAt: now,
	}
	if _, _, err := service.store.ReceiveChannelInbox(context.Background(), receipt); err != nil {
		t.Fatal(err)
	}
	if err := service.processInboundBatch(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func memberNames(t *testing.T, service *Service, instanceID, conversationID string) map[string]string {
	t.Helper()
	members, err := service.store.ChannelMembersForConversation(context.Background(), instanceID, conversationID)
	if err != nil {
		t.Fatal(err)
	}
	identities := map[string]string{}
	for _, member := range members {
		identities[member.IdentityLinkID] = member.DisplayName
	}
	return identities
}

func hasName(names map[string]string, want string) bool {
	for _, name := range names {
		if name == want {
			return true
		}
	}
	return false
}

// The newest routed message of a Task carries the sender and group names the
// agent sees.
func latestChannelContext(t *testing.T, service *Service, taskID string) (actor, chat string) {
	t.Helper()
	page, err := service.store.ConversationPageForAgent(context.Background(), taskID, "main", 0, 0, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		channelContext, _ := item.Payload["channel_context"].(map[string]any)
		if channelContext == nil {
			continue
		}
		who, _ := channelContext["actor"].(map[string]any)
		actor, _ = who["display_name"].(string)
		chat, _ = channelContext["chat_display_name"].(string)
	}
	return actor, chat
}

func TestFeishuUnresolvedSenderNameKeepsResolvedName(t *testing.T) {
	service, instance, claims := mediaTestService(t)
	ctx := context.Background()
	const chat, sender = "oc_name_sender", "ou_zhangsan"

	receiveAndProcess(t, service, claims, displayNameEnvelope(instance, chat, "BULBCAM全功能联调群", sender, "张三", "first"))
	preferred := startFeishuMentionHostLookup(t, service, instance, chat)
	waitForTaskTurnsTerminal(t, service, preferred.HostTaskID)
	if actor, _ := latestChannelContext(t, service, preferred.HostTaskID); actor != "张三" {
		t.Fatalf("first message actor = %q", actor)
	}

	placeholder := domain.ChannelFallbackDisplayName(domain.ChannelFallbackMember, instance.ID, sender)
	cases := []struct {
		name    string
		receive func(event string)
	}{
		{"quota exhausted: empty names", func(event string) {
			receiveAndProcess(t, service, claims, displayNameEnvelope(instance, chat, "", sender, "", event))
		}},
		{"placeholder echoed by the provider", func(event string) {
			receiveAndProcess(t, service, claims, displayNameEnvelope(instance, chat, "", sender, placeholder, event))
		}},
		{"historical receipt already holding a placeholder", func(event string) {
			receiveLegacyReceipt(t, service, instance, displayNameEnvelope(instance, chat, "", sender, placeholder, event))
		}},
	}
	for index, tc := range cases {
		tc.receive("later-" + string(rune('a'+index)))
		waitForTaskTurnsTerminal(t, service, preferred.HostTaskID)
		names := memberNames(t, service, instance.ID, preferred.ID)
		if !hasName(names, "张三") || hasName(names, placeholder) {
			t.Fatalf("%s: stored member names = %v", tc.name, names)
		}
		if actor, _ := latestChannelContext(t, service, preferred.HostTaskID); actor != "张三" {
			t.Fatalf("%s: routed actor = %q", tc.name, actor)
		}
	}
	_ = ctx
}

func TestFeishuUnresolvedMentionAndMemberSyncKeepResolvedNames(t *testing.T) {
	service, instance, claims := mediaTestService(t)
	ctx := context.Background()
	const chat = "oc_name_mention"

	first := displayNameEnvelope(instance, chat, "研发群", "ou_asker", "提问者", "mention-first")
	first.Mentions = []domain.ChannelMention{{ExternalUserID: "ou_lisi", DisplayName: "李四"}}
	receiveAndProcess(t, service, claims, first)
	conversation := startFeishuMentionHostLookup(t, service, instance, chat)
	waitForTaskTurnsTerminal(t, service, conversation.HostTaskID)

	second := displayNameEnvelope(instance, chat, "", "ou_asker", "", "mention-second")
	second.Mentions = []domain.ChannelMention{{ExternalUserID: "ou_lisi", DisplayName: ""}}
	receiveAndProcess(t, service, claims, second)
	waitForTaskTurnsTerminal(t, service, conversation.HostTaskID)

	command := domain.ChannelPluginCommand{InstanceID: instance.ID, Payload: map[string]any{"conversation_id": conversation.ID}}
	if err := service.applyChannelMemberSync(ctx, command, map[string]any{"members": []any{
		map[string]any{"external_user_id": "ou_asker", "display_name": ""},
		map[string]any{"external_user_id": "ou_lisi", "display_name": domain.ChannelFallbackDisplayName(domain.ChannelFallbackMember, instance.ID, "ou_lisi")},
	}}); err != nil {
		t.Fatal(err)
	}
	names := memberNames(t, service, instance.ID, conversation.ID)
	if !hasName(names, "提问者") || !hasName(names, "李四") || len(names) != 2 {
		t.Fatalf("member names after empty mention and sync = %v", names)
	}
}

func TestFeishuUnresolvedChatNameKeepsGroupAndHostTitle(t *testing.T) {
	service, instance, claims := mediaTestService(t)
	ctx := context.Background()
	const chat, real = "oc_name_chat", "BULBCAM全功能联调群"

	receiveAndProcess(t, service, claims, displayNameEnvelope(instance, chat, real, "ou_human", "张三", "chat-first"))
	conversation := startFeishuMentionHostLookup(t, service, instance, chat)
	waitForTaskTurnsTerminal(t, service, conversation.HostTaskID)
	wantTitle := "飞书群聊 · " + real
	placeholder := domain.ChannelFallbackDisplayName(domain.ChannelFallbackChat, instance.ID, chat)

	for index, chatName := range []string{"", placeholder} {
		receiveAndProcess(t, service, claims, displayNameEnvelope(instance, chat, chatName, "ou_human", "", "chat-later-"+string(rune('a'+index))))
		waitForTaskTurnsTerminal(t, service, conversation.HostTaskID)
		stored, err := service.store.ChannelConversation(ctx, conversation.ID)
		if err != nil || stored.DisplayName != real {
			t.Fatalf("chat name %q: conversation = %+v err=%v", chatName, stored, err)
		}
		task, err := service.store.Task(ctx, conversation.HostTaskID)
		if err != nil || task.Title != wantTitle {
			t.Fatalf("chat name %q: host title = %q err=%v", chatName, task.Title, err)
		}
		if _, chatSeen := latestChannelContext(t, service, conversation.HostTaskID); chatSeen != real {
			t.Fatalf("chat name %q: routed chat_display_name = %q", chatName, chatSeen)
		}
	}
	receiveLegacyReceipt(t, service, instance, displayNameEnvelope(instance, chat, placeholder, "ou_human", "", "chat-legacy"))
	waitForTaskTurnsTerminal(t, service, conversation.HostTaskID)
	if stored, _ := service.store.ChannelConversation(ctx, conversation.ID); stored.DisplayName != real {
		t.Fatalf("legacy placeholder receipt renamed the group to %q", stored.DisplayName)
	}

	// A real new name still wins.
	receiveAndProcess(t, service, claims, displayNameEnvelope(instance, chat, "改名后的群", "ou_human", "", "chat-renamed"))
	waitForTaskTurnsTerminal(t, service, conversation.HostTaskID)
	stored, _ := service.store.ChannelConversation(ctx, conversation.ID)
	task, _ := service.store.Task(ctx, conversation.HostTaskID)
	if stored.DisplayName != "改名后的群" || task.Title != "飞书群聊 · 改名后的群" {
		t.Fatalf("real rename not applied: conversation=%q title=%q", stored.DisplayName, task.Title)
	}
}

func TestFeishuNeverSeenNamesGetStablePlaceholderThenUpgrade(t *testing.T) {
	service, instance, claims := mediaTestService(t)
	ctx := context.Background()
	const chat, sender = "oc_name_new", "ou_stranger"
	chatPlaceholder := domain.ChannelFallbackDisplayName(domain.ChannelFallbackChat, instance.ID, chat)
	memberPlaceholder := domain.ChannelFallbackDisplayName(domain.ChannelFallbackMember, instance.ID, sender)
	botPlaceholder := domain.ChannelFallbackDisplayName(domain.ChannelFallbackBot, instance.ID, "ou_helper_bot")

	first := displayNameEnvelope(instance, chat, "", sender, "", "new-first")
	first.Mentions = []domain.ChannelMention{{ExternalUserID: "ou_helper_bot", IsBot: true}}
	receiveAndProcess(t, service, claims, first)
	conversation := startFeishuMentionHostLookup(t, service, instance, chat)
	waitForTaskTurnsTerminal(t, service, conversation.HostTaskID)
	task, err := service.store.Task(ctx, conversation.HostTaskID)
	if err != nil || conversation.DisplayName != chatPlaceholder || task.Title != "飞书群聊 · "+chatPlaceholder {
		t.Fatalf("new group placeholders: name=%q title=%q err=%v", conversation.DisplayName, task.Title, err)
	}
	names := memberNames(t, service, instance.ID, conversation.ID)
	if !hasName(names, memberPlaceholder) || !hasName(names, botPlaceholder) {
		t.Fatalf("new member placeholders = %v", names)
	}
	if actor, chatSeen := latestChannelContext(t, service, conversation.HostTaskID); actor != memberPlaceholder || chatSeen != chatPlaceholder {
		t.Fatalf("routed placeholders actor=%q chat=%q", actor, chatSeen)
	}

	// Quota is back: real names replace the placeholders.
	second := displayNameEnvelope(instance, chat, "恢复后的群", sender, "王五", "new-second")
	second.Mentions = []domain.ChannelMention{{ExternalUserID: "ou_helper_bot", IsBot: true, DisplayName: "助手机器人"}}
	receiveAndProcess(t, service, claims, second)
	waitForTaskTurnsTerminal(t, service, conversation.HostTaskID)
	stored, _ := service.store.ChannelConversation(ctx, conversation.ID)
	task, _ = service.store.Task(ctx, conversation.HostTaskID)
	names = memberNames(t, service, instance.ID, conversation.ID)
	if stored.DisplayName != "恢复后的群" || task.Title != "飞书群聊 · 恢复后的群" || !hasName(names, "王五") || !hasName(names, "助手机器人") || hasName(names, memberPlaceholder) {
		t.Fatalf("upgrade failed: conversation=%q title=%q names=%v", stored.DisplayName, task.Title, names)
	}
}

func TestFeishuGroupRefreshKeepsCachedNameWhenUnresolved(t *testing.T) {
	service, instance, claims := mediaTestService(t)
	ctx := context.Background()
	const chatKnown, chatNew = "oc_refresh_known", "oc_refresh_new"
	refresh := func(groups ...domain.FeishuGroup) {
		t.Helper()
		command, err := service.EnqueueCommand(ctx, claims.InstanceID, "sync_feishu_groups", domain.NewID("group_refresh"), nil)
		if err != nil {
			t.Fatal(err)
		}
		leased, err := service.ClaimCommands(ctx, claims, 1)
		if err != nil || len(leased) != 1 || leased[0].ID != command.ID {
			t.Fatalf("claim refresh command: %v, %v", leased, err)
		}
		if err := service.CompleteCommand(ctx, claims, command.ID, leased[0].LeaseID, true, map[string]any{"groups": groups}, ""); err != nil {
			t.Fatal(err)
		}
	}
	names := func() map[string]string {
		t.Helper()
		items, err := service.OwnerConversationSummaries(ctx, instance.OwnerID, instance.ID)
		if err != nil {
			t.Fatal(err)
		}
		result := map[string]string{}
		for _, item := range items {
			if item.Group != nil {
				result[item.Group.ChatID] = item.Group.DisplayName
			}
		}
		return result
	}
	knownPlaceholder := domain.ChannelFallbackDisplayName(domain.ChannelFallbackChat, instance.ID, chatKnown)
	newPlaceholder := domain.ChannelFallbackDisplayName(domain.ChannelFallbackChat, instance.ID, chatNew)

	refresh(domain.FeishuGroup{ChatID: chatKnown, DisplayName: "BULBCAM全功能联调群"})
	refresh(domain.FeishuGroup{ChatID: chatKnown, DisplayName: ""}, domain.FeishuGroup{ChatID: chatNew, DisplayName: ""})
	if got := names(); got[chatKnown] != "BULBCAM全功能联调群" || got[chatNew] != newPlaceholder {
		t.Fatalf("empty refresh names = %v", got)
	}
	refresh(domain.FeishuGroup{ChatID: chatKnown, DisplayName: knownPlaceholder}, domain.FeishuGroup{ChatID: chatNew, DisplayName: newPlaceholder})
	if got := names(); got[chatKnown] != "BULBCAM全功能联调群" || got[chatNew] != newPlaceholder {
		t.Fatalf("placeholder refresh names = %v", got)
	}
	refresh(domain.FeishuGroup{ChatID: chatKnown, DisplayName: "改名后的群"}, domain.FeishuGroup{ChatID: chatNew, DisplayName: "恢复后拿到的群名"})
	if got := names(); got[chatKnown] != "改名后的群" || got[chatNew] != "恢复后拿到的群名" {
		t.Fatalf("resolved refresh names = %v", got)
	}
}

func startFeishuMentionHostLookup(t *testing.T, service *Service, instance domain.ChannelInstance, chat string) domain.ChannelConversation {
	t.Helper()
	endpoint, err := service.store.ChannelEndpoint(context.Background(), instance.ID, domain.ChannelEndpointGroupDigitalHuman)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := service.store.PreferredChannelGroupConversation(context.Background(), endpoint.ID, chat)
	if err != nil {
		t.Fatalf("group conversation for %s: %v", chat, err)
	}
	return conversation
}

// A private chat keeps its host title once the Owner's real name is known; an
// empty or placeholder sender name must not rewrite it to the AHA username.
func TestFeishuUnresolvedOwnerNameKeepsPrivateChatTitle(t *testing.T) {
	service, instance, claims := mediaTestService(t)
	ctx := context.Background()
	send := func(event, name string) {
		t.Helper()
		receiveAndProcess(t, service, claims, domain.ChannelInboundEnvelope{
			SchemaVersion: 1, InstanceID: instance.ID, EventType: "message", ChatType: "p2p",
			ExternalChatID: "owner-chat", ExternalSenderID: "owner-open", SenderDisplayName: name,
			ExternalEventID: "dm-" + event, ExternalMessageID: "om-dm-" + event, Content: "hi " + event,
			OccurredAt: time.Now().UTC(),
		})
	}
	state := func() (string, string) {
		t.Helper()
		conversation, err := service.store.OwnerChannelConversation(ctx, instance.ID)
		if err != nil {
			t.Fatal(err)
		}
		task, err := service.store.Task(ctx, conversation.HostTaskID)
		if err != nil {
			t.Fatal(err)
		}
		waitForTaskTurnsTerminal(t, service, task.ID)
		return conversation.DisplayName, task.Title
	}
	send("first", "张三")
	if name, title := state(); name != "张三" || title != "飞书私聊 · 张三" {
		t.Fatalf("first private chat: name=%q title=%q", name, title)
	}
	placeholder := domain.ChannelFallbackDisplayName(domain.ChannelFallbackOwner, instance.ID, "owner-open")
	for index, name := range []string{"", placeholder} {
		send("later-"+string(rune('a'+index)), name)
		if got, title := state(); got != "张三" || title != "飞书私聊 · 张三" {
			t.Fatalf("sender name %q: name=%q title=%q", name, got, title)
		}
	}
	send("renamed", "张三丰")
	if name, title := state(); name != "张三丰" || title != "飞书私聊 · 张三丰" {
		t.Fatalf("real rename: name=%q title=%q", name, title)
	}
}
