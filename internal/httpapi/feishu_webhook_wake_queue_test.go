package httpapi

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// Only the running Turn's completion may advance the queue. In particular,
// the channel maintenance loop must not rescue consecutive invalid heads.
func TestFeishuWebhookWakeBoundQueue(t *testing.T) {
	for _, tc := range []struct {
		change, follow string
		stale          int
	}{
		{"disable", "web", 1},
		{"disable", "approval", 1},
		{"rebind", "web", 1},
		{"rebind", "approval", 1},
		{"unbind", "web", 1},
		{"rebind", "ordered", 3},
		{"disable", "none", 3},
	} {
		t.Run(tc.change+"_"+tc.follow, func(t *testing.T) {
			h, host, events := wakeHostHarness(t, 0)
			// The host and bound Task share the executor's release channel.
			h.executor.release <- struct{}{}
			waitForTaskStatus(t, h.database, host.TaskID, domain.TaskWaitingUser)
			h.mustBind(h.work.ID, h.groupA.ID, "")
			setWake := func(id string) {
				t.Helper()
				hook, err := h.channels.OwnerFeishuWebhook(h.ctx, h.owner.ID, h.instance.ID, h.groupA.ExternalChatID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = h.channels.UpdateFeishuWebhook(h.ctx, h.owner.ID, h.instance.ID, h.groupA.ExternalChatID, channel.FeishuWebhookInput{Action: "save", Mode: "auto", Revision: hook.Revision, WakeBotID: &id}); err != nil {
					t.Fatal(err)
				}
			}
			setWake("ou_backup")
			origin := h.group(h.groupA, "primary-start", "", "primary request")
			first := h.nextTurn(h.work.ID)
			var rejected []string
			for n := range tc.stale {
				e := events[1]
				e.ExternalEventID = fmt.Sprintf("evt_stale_%d", n)
				e.ExternalMessageID = fmt.Sprintf("om_stale_%d", n)
				e.Content = fmt.Sprintf("STALE_WAKE_%d", n)
				r := h.inbound(e)
				waitForPendingReceipt(t, h, r.ID)
				rejected = append(rejected, r.ID)
			}
			h.stopChannels()
			var valid []string
			switch tc.follow {
			case "approval":
				req, err := h.app.CreateTaskPermissionRequest(h.ctx, app.TaskPermissionRequestInput{
					TaskID: h.work.ID, TurnID: first.ID, InboundReceiptID: origin.ID, ChannelInstanceID: h.instance.ID,
					ChannelConversationID: h.groupA.ID, ApplicantIdentityLinkID: h.participant.ID, ApplicantName: "Participant", Action: "fixture action", Risk: "medium"})
				if err != nil {
					t.Fatal(err)
				}
				resp := requestJSON(t, h.client, http.MethodPost, h.server.URL+"/api/v1/tasks/"+h.work.ID+"/permission-requests/"+req.ID+"/resolve", map[string]any{"decision": "approve", "reason": "VALID_APPROVAL"}, h.csrf)
				var body map[string]any
				decodeResponse(t, resp, &body)
				if resp.StatusCode != http.StatusOK || body["continuation_error"] != nil {
					t.Fatalf("approval continuation failed: status %d", resp.StatusCode)
				}
				valid = []string{"VALID_APPROVAL"}
			case "web", "ordered":
				valid = []string{"VALID_WEB_A"}
				if tc.follow == "ordered" {
					valid = append(valid, "VALID_WEB_B")
				}
				for _, text := range valid {
					h.webMessage(h.work.ID, text)
				}
			}
			pending, err := h.database.PendingAgentInbox(h.ctx, h.work.ID, "main")
			if err != nil || len(pending) != tc.stale+len(valid) {
				t.Fatalf("initial queue size %d: %v", len(pending), err)
			}
			for n, id := range rejected {
				if pending[n].SourceKind != "channel_group_message" || pending[n].Payload["channel_receipt_id"] != id {
					t.Fatal("expected bound group input at head")
				}
			}
			for n, text := range valid {
				item := pending[tc.stale+n]
				if item.SourceKind != "owner_message" || !strings.Contains(item.Content, text) {
					t.Fatal("missing owner input behind group head")
				}
			}
			if tc.change == "unbind" {
				route, err := h.database.ActiveChannelTaskRoute(h.ctx, h.groupA.ID)
				if err != nil {
					t.Fatal(err)
				}
				if err = h.channels.UnbindTaskChannelRoute(h.ctx, h.owner.ID, h.work.ID, route.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				setWake("")
				if tc.change == "rebind" {
					setWake("ou_backup")
				}
			}
			h.executor.release <- struct{}{}
			if len(valid) > 0 {
				select {
				case next := <-h.executor.started:
					if next.Task.ID != h.work.ID || next.Turn.RoundID != first.RoundID || next.Turn.ID == first.ID || strings.Contains(next.Turn.Instruction, "STALE_WAKE_") {
						t.Fatal("unexpected follow-up Turn")
					}
					last := -1
					for _, text := range valid {
						pos := strings.Index(next.Turn.Instruction, text)
						if pos <= last || strings.Count(next.Turn.Instruction, text) != 1 {
							t.Fatalf("missing, repeated or reordered %s", text)
						}
						last = pos
					}
					if tc.follow == "approval" {
						ctx, err := h.database.ChannelContextForReceipt(h.ctx, h.work.ID, next.Turn.ID, origin.ID)
						permission, _ := ctx["permission_request"].(map[string]any)
						if err != nil || permission["decision"] != "approved" {
							t.Fatalf("approval lost original receipt: %v", err)
						}
					}
					h.executor.release <- struct{}{}
				case <-time.After(4 * time.Second):
					remaining, _ := h.database.PendingAgentInbox(h.ctx, h.work.ID, "main")
					head, _ := h.database.ChannelInboxReceipt(h.ctx, h.instance.ID, rejected[0])
					t.Fatalf("no automatic Turn after head became %s, %d still pending", head.State, len(remaining))
				}
			}
			waitForTaskStatus(t, h.database, h.work.ID, domain.TaskWaitingUser)
			turns, err := h.database.ListTurns(h.ctx, h.work.ID)
			if err != nil || len(turns) != 1+min(1, len(valid)) {
				t.Fatalf("executed %d Turns: %v", len(turns), err)
			}
			round, err := h.database.Round(h.ctx, first.RoundID)
			if err != nil || round.Status != domain.RoundCompleted {
				t.Fatalf("round=%s err=%v", round.Status, err)
			}
			for _, id := range rejected {
				r, err := h.database.ChannelInboxReceipt(h.ctx, h.instance.ID, id)
				if err != nil || r.State != "rejected" {
					t.Fatalf("stale receipt state=%s: %v", r.State, err)
				}
			}
			if rest, err := h.database.PendingAgentInbox(h.ctx, h.work.ID, "main"); err != nil || len(rest) != 0 {
				t.Fatalf("pending=%d: %v", len(rest), err)
			}
		})
	}
}
