package httpapi

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// The tools a Turn may use are fixed when it starts, from its starting
// message. A Task bound to the Owner private chat and group A starts a Turn
// from the Web, then one from the private chat; in each, a message from a
// topic of group A arrives live. Both Turns hold the channel reply tools and
// the document tools, which take the live message's receipt. Neither holds
// the topic wake tool, which is offered only to a Turn that starts from a
// Feishu group topic. Both keep the knowledge tools: this is an ordinary
// project Task, and binding it to a chat does not take its Project's
// knowledge away — only a channel-hosted Task goes without. Discovery during
// the Turn still follows the starting message, so the live topic adds no tool.
func TestToolsOfAWebOrPrivateChatTurnThatAGroupTopicJoins(t *testing.T) {
	h := newMultiSourceHarness(t)
	for _, conversationID := range []string{h.groupA.ID, h.privateChat.ConversationID} {
		h.mustBind(h.work.ID, conversationID, "")
	}
	mcp := h.server.URL + "/api/v1/agent/channel/mcp"
	const prefix = "mcp__aha2_channel__"
	for _, start := range []string{"web", "private-chat"} {
		if start == "web" {
			h.webMessage(h.work.ID, "Web：整理一下文档")
		} else {
			h.private("live-start-dm", "私聊：看下文档")
		}
		request := h.nextRequest(h.work.ID)
		token := h.token(request.Turn)
		for _, name := range []string{"channel_reply", "channel_reply_decision", "channel_request_permission", "channel_doc_read", "channel_doc_media", "channel_doc_write"} {
			if !slices.Contains(request.AllowedTools, prefix+name) {
				t.Fatalf("start=%s: %s is not allowed: %v", start, name, request.AllowedTools)
			}
		}
		if slices.Contains(request.AllowedTools, prefix+"channel_revoke_topic_wake") {
			t.Fatalf("start=%s: the topic wake tool is allowed: %v", start, request.AllowedTools)
		}
		if !slices.ContainsFunc(request.AllowedTools, func(name string) bool { return strings.HasPrefix(name, "mcp__aha2_knowledge__") }) {
			t.Fatalf("start=%s: a bound ordinary Task lost its knowledge tools: %v", start, request.AllowedTools)
		}
		var channelTools []string
		for _, name := range request.AllowedTools {
			if strings.HasPrefix(name, prefix) {
				channelTools = append(channelTools, strings.TrimPrefix(name, prefix))
			}
		}
		t.Logf("evidence start=%s allowed channel tools at start: %v; topic wake=no; knowledge=yes", start, channelTools)

		var live []domain.LiveInboxMessage
		var cursor int64
		h.group(h.groupA, "live-start-"+start, "omt_live_"+start, "A：话题里问一下")
		h.takeLive(token, &cursor, &live, 1)
		status, names, _ := coreMCPToolsList(t, mcp, token)
		if status != 200 || slices.Contains(names, "channel_revoke_topic_wake") || !slices.Contains(names, "channel_doc_read") {
			t.Fatalf("start=%s: discovery after the live topic status=%d names=%v", start, status, names)
		}
		t.Logf("evidence start=%s discovery after group A's topic arrived live: %v", start, names)
		h.executor.release <- struct{}{}
		waitForTaskStatus(t, h.database, h.work.ID, domain.TaskWaitingUser)
	}
}

// A Web-started Turn of a Task bound to groups A and B takes a topic message
// from each live. The answer to B carries a file and the answer to A does
// not: the file goes out once, to B's topic, after B's text, and nothing of
// it reaches A.
func TestAFileAnswerGoesOnlyToTheGroupItNames(t *testing.T) {
	h := newMultiSourceHarness(t)
	for _, conversationID := range []string{h.groupA.ID, h.groupB.ID} {
		h.mustBind(h.work.ID, conversationID, "")
	}
	h.webMessage(h.work.ID, "Web：把结果发到群里")
	turn := h.nextTurn(h.work.ID)
	token := h.token(turn)
	var live []domain.LiveInboxMessage
	var cursor int64
	receiptA := h.group(h.groupA, "file-a", "omt_file_a", "A：结论是什么")
	receiptB := h.group(h.groupB, "file-b", "omt_file_b", "B：把报告发我")
	h.takeLive(token, &cursor, &live, 2)
	report, err := h.database.CreateAttachment(h.ctx, h.work.ID, "report.txt", "text/plain", []byte("fixture report"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	mcp := h.server.URL + "/api/v1/agent/channel/mcp"
	for _, args := range []map[string]any{
		{"message": "FILE-B 报告见附件", "inbound_receipt_id": receiptB.ID, "attachment_ids": []string{report.ID}},
		{"message": "FILE-A 结论是通过", "inbound_receipt_id": receiptA.ID},
	} {
		if result := coreMCPCallTool(t, mcp, token, "channel_reply", args); result.IsError {
			t.Fatalf("reply %v: %#v", args, result)
		}
	}
	deliveries, err := h.database.ChannelDeliveries(h.ctx, h.instance.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	var textB, fileB, textA int64
	var files int
	for _, delivery := range deliveries {
		target, err := h.database.ChannelDeliveryTarget(h.ctx, delivery.ConversationID, delivery.SourceEventSequence)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case delivery.SemanticPayload["attachment_id"] == report.ID:
			files++
			if delivery.ConversationID != h.groupB.ID || target["thread_id"] != "omt_file_b" || target["reply_message_id"] != "message-file-b" {
				t.Fatalf("the file went to %s %v", delivery.ConversationID, target)
			}
			fileB = delivery.StreamSequence
		case delivery.SemanticPayload["text"] == "FILE-B 报告见附件":
			textB = delivery.StreamSequence
		case delivery.SemanticPayload["text"] == "FILE-A 结论是通过":
			if delivery.ConversationID != h.groupA.ID || target["thread_id"] != "omt_file_a" {
				t.Fatalf("A's answer went to %s %v", delivery.ConversationID, target)
			}
			textA = delivery.StreamSequence
		}
	}
	if files != 1 || textB == 0 || textA == 0 || fileB != textB+1 {
		t.Fatalf("files=%d B text=%d B file=%d A text=%d", files, textB, fileB, textA)
	}
	t.Logf("evidence FILE-B text + report.txt -> group B / omt_file_b / message-file-b (file right after the text); FILE-A text only -> group A / omt_file_a; files to A: 0")
	h.executor.release <- struct{}{}
	waitForTaskStatus(t, h.database, h.work.ID, domain.TaskWaitingUser)
}
