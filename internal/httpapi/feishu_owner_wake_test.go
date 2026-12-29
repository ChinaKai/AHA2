package httpapi

import (
	"github.com/ChinaKai/AHA2/internal/domain"
	"net/http"
	"slices"
	"testing"
)

func TestFeishuOwnerWakeTurn(t *testing.T) {
	for _, tc := range []struct {
		name, thread string
		bound, end   bool
	}{
		{"bound_reply", "", true, false}, {"bound_end", "omt_test", true, true}, {"host_end", "", false, true}, {"host_reply", "omt_test", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMultiSourceHarness(t)
			chat := h.groupA.ExternalChatID
			task := h.groupA.HostTaskID
			if tc.bound {
				task = h.work.ID
				h.mustBind(task, h.groupA.ID, "")
			}
			path := h.server.URL + "/api/v1/channel-instances/" + h.instance.ID + "/conversations/groups/" + chat
			save := func(suffix string, payload map[string]any) domain.FeishuGroup {
				t.Helper()
				res := requestJSON(t, h.client, http.MethodPut, path+suffix, payload, h.csrf)
				if res.StatusCode != 200 {
					t.Fatalf("%s: %d", suffix, res.StatusCode)
				}
				var updated struct{ Group domain.FeishuGroup }
				decodeResponse(t, res, &updated)
				return updated.Group
			}
			if save("/reception", map[string]any{"receive_all_messages": true}).WakeOnOwnerMention {
				t.Fatal("default enabled")
			}
			save("/topic-wake", map[string]any{"topic_wake_mode": "mention"})
			g := save("/reception", map[string]any{"wake_on_owner_mention": true})
			if !g.ReceiveAllMessages || !g.WakeOnOwnerMention || g.TopicWakeMode != "mention" || g.UpdatedBy != h.owner.ID {
				t.Fatal("wrong group settings")
			}
			r := h.inbound(domain.ChannelInboundEnvelope{ExternalEventID: "evt_owner", ExternalMessageID: "om_owner", ChatType: "group", ExternalChatID: chat, ExternalSenderID: "member-open", SenderType: "user", ThreadID: tc.thread, Content: "progress?", Mentions: []domain.ChannelMention{{ExternalUserID: "owner-open"}}})
			if r.State != "received" || r.NormalizedPayload["mentioned_bot"] != false || r.NormalizedPayload["mentioned_owner"] != true {
				t.Fatal("incorrect owner wake receipt")
			}
			req := h.nextRequest(task)
			c, err := h.database.ChannelContextForReceipt(h.ctx, task, req.Turn.ID, r.ID)
			if err != nil || c["mentioned_owner"] != true || c["mentioned_bot"] != false || c["thread_id"] != tc.thread {
				t.Fatalf("wake context missing: %v", err)
			}
			actor := c["actor"].(map[string]any)
			if actor["role"] != "participant" || actor["is_owner"] != false {
				t.Fatal("sender gained permission")
			}
			url := h.server.URL + "/api/v1/agent/channel/mcp"
			token := h.token(req.Turn)
			status, names, _ := coreMCPToolsList(t, url, token)
			if status != 200 || !slices.Contains(req.AllowedTools, "mcp__aha2_channel__channel_reply_decision") || !slices.Contains(names, "channel_reply_decision") || slices.Contains(names, "channel_reply") != tc.bound {
				t.Fatalf("tools: %v", names)
			}
			if tc.end {
				result := coreMCPCallTool(t, url, token, "channel_reply_decision", map[string]any{"inbound_receipt_id": r.ID, "reason": "私人安排"})
				if result.IsError {
					t.Fatal(result.Text)
				}
				_, ended, err := h.database.ExplicitChannelTurnOutcome(h.ctx, task, req.Turn.ID)
				if err != nil || !ended {
					t.Fatalf("missing end: %v", err)
				}
			} else if tc.bound {
				result := coreMCPCallTool(t, url, token, "channel_reply", map[string]any{"inbound_receipt_id": r.ID, "message": "verified"})
				if result.IsError {
					t.Fatal(result.Text)
				}
			}
			h.executor.release <- struct{}{}
			waitForTaskStatus(t, h.database, task, domain.TaskWaitingUser)
			deliveries, err := h.database.ChannelDeliveries(h.ctx, h.instance.ID, 100)
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, d := range deliveries {
				if d.ConversationID == h.groupA.ID {
					count++
				}
			}
			if tc.end && count != 0 || !tc.end && count != 1 {
				t.Fatalf("got %d group deliveries, end=%v", count, tc.end)
			}
			summaries, err := h.channels.OwnerConversationSummaries(h.ctx, h.owner.ID, h.instance.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(summaries, func(g domain.ChannelConversationSummary) bool {
				return g.ID == h.groupA.ID && g.Group != nil && g.Group.WakeOnOwnerMention && g.LastMentionInbound != nil && g.LastNonMentionInbound == nil
			}) {
				t.Fatal("missing @ statistics")
			}
		})
	}
}
