package httpapi

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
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
				args := map[string]any{"reason": "私人安排"}
				if tc.bound {
					args["inbound_receipt_id"] = r.ID
				}
				result := coreMCPCallTool(t, url, token, "channel_reply_decision", args)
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

// The host mirrors one final answer. Ending a live receipt must not silence
// another question or change the quoted message, topic or mentioned sender.
func TestFeishuHostMixedReceipts(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		firstBot, endFirst, endLast bool
		firstThread, lastThread     string
	}{
		{"bot_then_silent_owner", true, false, true, "", ""},
		{"owner_then_silent_owner", false, false, true, "omt_first", "omt_first"},
		{"same_topic_latest_open", false, false, false, "omt_same", "omt_same"},
		{"both_ended", false, true, true, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMultiSourceHarness(t)
			chat := h.groupA.ExternalChatID
			if _, err := h.channels.SetFeishuGroupReception(h.ctx, h.owner.ID, h.instance.ID, chat, true); err != nil {
				t.Fatal(err)
			}
			if _, err := h.channels.SetFeishuGroupOwnerWake(h.ctx, h.owner.ID, h.instance.ID, chat, true); err != nil {
				t.Fatal(err)
			}
			send := func(label, thread string, bot bool) domain.ChannelInboxReceipt {
				e := domain.ChannelInboundEnvelope{ExternalEventID: "event-" + label, ExternalMessageID: "om_" + label, ChatType: "group",
					ExternalChatID: chat, ExternalSenderID: "ou_" + label, SenderType: "user", SenderDisplayName: label,
					ThreadID: thread, Content: "question " + label, MentionedBot: bot}
				if thread != "" {
					e.RootID = "root_" + thread
				}
				if !bot {
					e.Mentions = []domain.ChannelMention{{ExternalUserID: "owner-open"}}
				}
				return h.inbound(e)
			}
			first := send("first", tc.firstThread, tc.firstBot)
			turn := h.nextTurn(h.groupA.HostTaskID)
			token := h.token(turn)
			last := send("last", tc.lastThread, false)
			var live []domain.LiveInboxMessage
			var cursor int64
			h.takeLive(token, &cursor, &live, 1)
			if live[0].Payload["channel_receipt_id"] != last.ID || live[0].RoundID != turn.RoundID {
				t.Fatal("second receipt missing from the live round")
			}
			mcp := h.server.URL + "/api/v1/agent/channel/mcp"
			implicit := coreMCPCallTool(t, mcp, token, "channel_reply_decision", map[string]any{"reason": "省略回执"})
			if !implicit.IsError || !strings.Contains(implicit.Text, "inbound_receipt_id") {
				t.Fatalf("ambiguous decision: %s", implicit.Text)
			}
			end := func(id string) {
				t.Helper()
				result := coreMCPCallTool(t, mcp, token, "channel_reply_decision", map[string]any{"inbound_receipt_id": id, "reason": "私人安排"})
				if result.IsError {
					t.Fatal(result.Text)
				}
			}
			if tc.endFirst {
				end(first.ID)
			}
			if tc.endLast {
				end(last.ID)
			}
			h.executor.release <- struct{}{}
			waitForTaskStatus(t, h.database, turn.TaskID, domain.TaskWaitingUser)
			deliveries, err := h.database.ChannelDeliveries(h.ctx, h.instance.ID, 100)
			if err != nil {
				t.Fatal(err)
			}
			var group []domain.ChannelDelivery
			for _, d := range deliveries {
				if d.ConversationID == h.groupA.ID {
					group = append(group, d)
				}
			}
			if tc.endFirst && tc.endLast {
				if len(group) != 0 {
					t.Fatal("closed receipts produced a delivery")
				}
				return
			}
			if len(group) != 1 {
				t.Fatalf("got %d host deliveries, want 1", len(group))
			}
			want, thread := "first", tc.firstThread
			if !tc.endLast {
				want, thread = "last", tc.lastThread
			}
			root := ""
			if thread != "" {
				root = "root_" + thread
			}
			target, err := h.database.ChannelDeliveryTarget(h.ctx, h.groupA.ID, group[0].SourceEventSequence)
			if err != nil {
				t.Fatal(err)
			}
			if target["reply_message_id"] != "om_"+want || target["thread_id"] != thread || target["root_id"] != root || target["mention_user_ids"] != `["ou_`+want+`"]` {
				t.Fatalf("wrong host target for %s: %v", want, target)
			}
		})
	}
}

func TestFeishuOwnerWakeDecisionToolOnce(t *testing.T) {
	h := newMultiSourceHarness(t)
	chat := h.groupA.ExternalChatID
	if _, err := h.channels.SetFeishuGroupReception(h.ctx, h.owner.ID, h.instance.ID, chat, true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.channels.SetFeishuGroupOwnerWake(h.ctx, h.owner.ID, h.instance.ID, chat, true); err != nil {
		t.Fatal(err)
	}
	// The host also has an active route from another conversation.
	if _, err := h.database.ActivateOwnerChannelTaskRoute(h.ctx, h.instance.ID, h.groupB.ID, h.groupA.HostTaskID, time.Now()); err != nil {
		t.Fatal(err)
	}
	h.group(h.groupA, "host-start", "", "question")
	req := h.nextRequest(h.groupA.HostTaskID)
	status, names, _ := coreMCPToolsList(t, h.server.URL+"/api/v1/agent/channel/mcp", h.token(req.Turn))
	if status != http.StatusOK {
		t.Fatalf("tools/list status %d", status)
	}
	for _, tools := range [][]string{req.AllowedTools, names} {
		count := 0
		for _, name := range tools {
			if strings.TrimPrefix(name, "mcp__aha2_channel__") == "channel_reply_decision" {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("decision tool count=%d", count)
		}
	}
}
