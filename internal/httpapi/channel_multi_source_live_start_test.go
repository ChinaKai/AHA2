package httpapi

import (
	"slices"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// The tools a Turn may use are fixed when it starts, from its starting
// message. A Task bound to the Owner private chat and group A starts a Turn
// from the Web, then one from the private chat; in each, a message from a
// topic of group A arrives live. Both Turns hold the channel reply tools and
// the document tools, which take the live message's receipt. Neither holds
// the topic wake tool, which is offered only to a Turn that starts from a
// Feishu group topic, nor the knowledge tools, which channel-bound Turns do
// not get. Discovery during the Turn still follows the starting message, so
// the live topic adds no tool. This records the limit; nothing is widened.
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
		for _, name := range request.AllowedTools {
			if strings.HasPrefix(name, "mcp__aha2_knowledge__") {
				t.Fatalf("start=%s: knowledge tool %s is allowed in a channel-bound Turn", start, name)
			}
		}
		var channelTools []string
		for _, name := range request.AllowedTools {
			if strings.HasPrefix(name, prefix) {
				channelTools = append(channelTools, strings.TrimPrefix(name, prefix))
			}
		}
		t.Logf("evidence start=%s allowed channel tools at start: %v; topic wake=no; knowledge=no", start, channelTools)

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
