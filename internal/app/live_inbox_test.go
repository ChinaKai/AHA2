package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestLiveInboxInjectionTextCarriesSourceAndAttachments(t *testing.T) {
	t.Parallel()
	messages := []domain.LiveInboxMessage{
		{
			ID: "inbox-1", Content: "please stop and check the screenshot",
			Payload: map[string]any{
				"channel_receipt_id": "channel_inbox_123",
				"channel_context":    map[string]any{"thread_id": "omt_release"},
				"attachments": []any{map[string]any{
					"id": "attachment-1", "name": "screen shot.png", "media_type": "image/png", "size": float64(2048),
				}},
			},
			Source: domain.LiveInboxSource{
				Kind: "channel", Authority: "task_channel_participant",
				DisplayName: "蒋开开", Role: "owner", IsBot: false,
			},
		},
		{ID: "inbox-2", Content: "second", Source: domain.LiveInboxSource{Kind: "owner", Authority: "owner"}},
	}
	text := liveInboxInjectionText(messages, map[string]string{"attachment-1": ".aha2-context/live-attachments/attachment-1/screen shot.png"}, nil)
	for _, expected := range []string{
		"[AHA live inbox] 2 new message(s)",
		"蒋开开 (channel, role=owner, authority=task_channel_participant)",
		"Channel reply receipt: channel_inbox_123",
		"Channel topic: omt_release",
		"please stop and check the screenshot",
		"screen shot.png (image/png, 2048 bytes, id attachment-1, sha256 )",
		".aha2-context/live-attachments/attachment-1/screen shot.png",
		"owner (authority=owner)",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("injection text missing %q:\n%s", expected, text)
		}
	}
	if !strings.Contains(text, "do not call inbox/wait for them") {
		t.Fatalf("injection text must tell the model not to poll again:\n%s", text)
	}
}

func TestLiveInboxInjectionTextLabelsPeerTaskMessage(t *testing.T) {
	t.Parallel()
	message := liveInboxMessage(domain.AgentInboxItem{
		ID: "inbox-peer", SourceKind: "peer_task_message", SourceAgentID: "task-source",
		Content: "the build is ready",
	})
	if message.Source.Kind != "task" || message.Source.Authority != "task_peer" {
		t.Fatalf("peer source = %#v", message.Source)
	}
	text := liveInboxInjectionText([]domain.LiveInboxMessage{message}, nil, nil)
	if !strings.Contains(text, "Source: peer task task-source (authority=task_peer)") {
		t.Fatalf("peer injection text missing authority:\n%s", text)
	}
	if strings.Contains(text, "authority=owner") {
		t.Fatalf("peer message was labelled as owner:\n%s", text)
	}
}

func TestLiveInboxInjectionTextLabelsPetDelegatedMessage(t *testing.T) {
	t.Parallel()
	message := liveInboxMessage(domain.AgentInboxItem{
		ID: "inbox-pet", SourceKind: "pet_delegate_message", SourceAgentID: "pet",
		Content: "please check the deployment",
	})
	if message.Source.Kind != "pet" || message.Source.Authority != "owner_delegate" {
		t.Fatalf("pet source = %#v", message.Source)
	}
	text := liveInboxInjectionText([]domain.LiveInboxMessage{message}, nil, nil)
	for _, expected := range []string{
		"[AHA live inbox] 1 new message(s)",
		"### Message 1",
		"Source: pet (authority=owner_delegate)",
		"please check the deployment",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("injection text missing %q:\n%s", expected, text)
		}
	}
	if strings.Contains(text, "owner (authority=owner)") {
		t.Fatalf("pet message must not be rendered as the owner:\n%s", text)
	}
}

func TestLiveInboxInjectionTextKeepsLargeAttachmentMetadataOnly(t *testing.T) {
	t.Parallel()
	hash := strings.Repeat("a", 64)
	messages := []domain.LiveInboxMessage{{
		ID: "inbox-1", Content: "large log attached",
		Payload: map[string]any{
			"attachments": []any{map[string]any{
				"id": "attachment-big", "task_id": "task-1", "name": "large.log",
				"media_type": "text/plain", "size": float64(5 << 20), "sha256": hash,
			}},
		},
		Source: domain.LiveInboxSource{Kind: "owner", Authority: "owner"},
	}}
	text := liveInboxInjectionText(messages, nil, map[string]string{"attachment-big": liveAttachmentOmitTooLarge})
	for _, expected := range []string{
		"large.log (text/plain, 5242880 bytes, id attachment-big, sha256 " + hash + ")",
		"content not inlined",
		"4 MiB per-Turn Context inline limit",
		"GET /api/v1/tasks/task-1/attachments/attachment-big",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("injection text missing %q:\n%s", expected, text)
		}
	}
}

func TestLiveInboxInjectionTextReportsBudgetExhausted(t *testing.T) {
	t.Parallel()
	hash := strings.Repeat("b", 64)
	messages := []domain.LiveInboxMessage{{
		ID: "inbox-1", Content: "older attachment downgraded",
		Payload: map[string]any{
			"attachments": []any{map[string]any{
				"id": "attachment-old", "task_id": "task-1", "name": "old.log",
				"media_type": "text/plain", "size": float64(3 << 20), "sha256": hash,
			}},
		},
		Source: domain.LiveInboxSource{Kind: "owner", Authority: "owner"},
	}}
	text := liveInboxInjectionText(messages, nil, map[string]string{"attachment-old": liveAttachmentOmitBudget})
	if !strings.Contains(text, "per-Turn Context inline budget was exhausted by newer attachments") {
		t.Fatalf("injection text missing budget reason:\n%s", text)
	}
	if strings.Contains(text, "exceeds the 4 MiB") {
		t.Fatalf("budget-exhausted attachment reported the size reason:\n%s", text)
	}
}

func TestLiveAttachmentNameRejectsTraversal(t *testing.T) {
	t.Parallel()
	for input, expected := range map[string]string{
		"../../etc/passwd":      "passwd",
		`..\..\windows\evil`:    "evil",
		"":                      "attachment",
		"..":                    "attachment",
		"normal screenshot.png": "normal screenshot.png",
	} {
		if got := liveAttachmentName(input); got != expected {
			t.Fatalf("liveAttachmentName(%q) = %q, want %q", input, got, expected)
		}
	}
}

func TestWriteLiveAttachmentNative(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	content := []byte{0x89, 'P', 'N', 'G', 0x00, 0x01}
	if err := writeLiveAttachment(context.Background(), domain.Workspace{Transport: "native", RootPath: root}, nil, root,
		".aha2-context/live-attachments/attachment-1/screen.png", content); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, ".aha2-context", "live-attachments", "attachment-1", "screen.png"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(content) {
		t.Fatalf("materialized attachment bytes = %v", got)
	}
}

func TestLiveInboxInjectionTextEmptyMessages(t *testing.T) {
	t.Parallel()
	if got := liveInboxInjectionText(nil, nil, nil); got != "" {
		t.Fatalf("empty injection text = %q", got)
	}
}

// One Turn can take the Owner private chat and several groups, two of them
// with the same name in different instances. Each injected message names its
// own instance, conversation, topic and receipt.
func TestLiveInboxInjectionTextNamesEachConversation(t *testing.T) {
	t.Parallel()
	message := func(id, receipt string, channelContext map[string]any) domain.LiveInboxMessage {
		return domain.LiveInboxMessage{
			ID: id, Content: id, Payload: map[string]any{"channel_receipt_id": receipt, "channel_context": channelContext},
			Source: domain.LiveInboxSource{Kind: "channel", Authority: "task_channel_participant", DisplayName: "成员", Role: "participant"},
		}
	}
	text := liveInboxInjectionText([]domain.LiveInboxMessage{
		message("group-a", "channel_inbox_a", map[string]any{"endpoint": domain.ChannelEndpointGroupDigitalHuman, "instance_name": "飞书 A", "chat_display_name": "研发群", "conversation_id": "conv-a", "thread_id": "omt_1"}),
		message("group-b", "channel_inbox_b", map[string]any{"endpoint": domain.ChannelEndpointGroupDigitalHuman, "instance_name": "飞书 B", "chat_display_name": "研发群", "conversation_id": "conv-b", "thread_id": "omt_1"}),
		message("private", "channel_inbox_dm", map[string]any{"endpoint": domain.ChannelEndpointAssistantDM, "instance_name": "飞书 A", "conversation_id": "conv-dm"}),
	}, nil, nil)
	for _, expected := range []string{
		"Channel conversation: 飞书 A · group 研发群 (conversation_id=conv-a)\nChannel topic: omt_1",
		"Channel conversation: 飞书 B · group 研发群 (conversation_id=conv-b)\nChannel topic: omt_1",
		"Channel reply receipt: channel_inbox_dm (use this with the channel reply API if this message needs a reply)\nChannel conversation: 飞书 A · Owner private chat (conversation_id=conv-dm)\nprivate",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("injection text missing %q:\n%s", expected, text)
		}
	}
	items := inboxTemplateItems([]domain.AgentInboxItem{
		{SourceKind: "owner_message", Payload: map[string]any{"channel_context": map[string]any{"endpoint": domain.ChannelEndpointGroupDigitalHuman, "instance_name": "飞书 B", "chat_display_name": "研发群", "thread_id": "omt_1"}}},
		{SourceKind: "owner_message", Payload: map[string]any{"channel_context": map[string]any{"endpoint": domain.ChannelEndpointAssistantDM, "instance_name": "飞书 A"}}},
	})
	if items[0].ChannelConversation != "飞书 B · 研发群 · topic omt_1" || items[1].ChannelConversation != "飞书 A · Owner private chat" {
		t.Fatalf("batch conversation labels=%q, %q", items[0].ChannelConversation, items[1].ChannelConversation)
	}
	// Two groups of one instance with the same name and topic ID start a
	// Turn together: the starting batch tells them apart as the live text does.
	items = inboxTemplateItems([]domain.AgentInboxItem{
		{SourceKind: "channel_group_message", Payload: map[string]any{"channel_context": map[string]any{"endpoint": domain.ChannelEndpointGroupDigitalHuman, "instance_name": "飞书 A", "chat_display_name": "研发群", "conversation_id": "conv-a1", "thread_id": "omt_1"}}},
		{SourceKind: "channel_group_message", Payload: map[string]any{"channel_context": map[string]any{"endpoint": domain.ChannelEndpointGroupDigitalHuman, "instance_name": "飞书 A", "chat_display_name": "研发群", "conversation_id": "conv-a2", "thread_id": "omt_1"}}},
		{SourceKind: "owner_message", Payload: map[string]any{"channel_context": map[string]any{"endpoint": domain.ChannelEndpointAssistantDM, "instance_name": "飞书 A", "conversation_id": "conv-dm"}}},
	})
	for index, want := range []string{
		"飞书 A · 研发群 · topic omt_1 (conversation_id=conv-a1)",
		"飞书 A · 研发群 · topic omt_1 (conversation_id=conv-a2)",
		"飞书 A · Owner private chat (conversation_id=conv-dm)",
	} {
		if items[index].ChannelConversation != want {
			t.Fatalf("batch label %d=%q, want %q", index, items[index].ChannelConversation, want)
		}
	}
}
