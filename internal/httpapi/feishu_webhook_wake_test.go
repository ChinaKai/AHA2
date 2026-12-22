package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// TestFeishuWebhookWakeDispatcher in the standalone plugin module verifies
// the fixture against raw im.message.receive_v1 events and the real dispatcher.
func TestFeishuWebhookWakeRuntime(t *testing.T) {
	mock := &hookCapture{codes: map[string]string{}, posts: map[string][]string{}}
	h := newMultiSourceHarnessWithHook(t, mock)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile("../../plugins/feishu/testdata/webhook_wake.json")
	check(err)
	var events []map[string]any
	check(json.Unmarshal(data, &events))
	i := h.instance
	i.AppID, i.CredentialConfigured, i.CredentialRef = "cli_mock", true, "synthetic"
	i, err = h.database.UpdateChannelInstance(h.ctx, i, i.Revision)
	check(err)
	check(h.database.UpdateChannelInstanceHealth(h.ctx, i.ID, "ready", "", time.Now(), map[string]string{"runtime_bot_open_id": "ou_main"}))
	chat := h.groupA.ExternalChatID
	h.mustBind(h.work.ID, h.groupA.ID, "")
	cap, _, err := h.channels.IssueCapability(h.ctx, i.ID, []string{"channel.inbound.write"}, time.Hour)
	check(err)
	runtimeURL := h.server.URL + "/api/channel-runtime/v1/instances/" + i.ID + "/inbound-events"
	receive := func(event map[string]any, wake bool) string {
		t.Helper()
		var first string
		for attempt := range 3 {
			if attempt == 2 {
				event["external_event_id"] = "retry_" + event["external_event_id"].(string)
			}
			r := agentRequest(t, runtimeURL, "POST", cap, event)
			var response struct {
				ID        string `json:"receipt_id"`
				Duplicate bool   `json:"duplicate"`
				Wake      bool   `json:"feishu_wake"`
			}
			check(json.Unmarshal([]byte(readBody(t, r)), &response))
			if attempt == 0 {
				first = response.ID
			}
			if first == "" || response.ID != first || response.Duplicate != (attempt > 0) || response.Wake != (wake && attempt == 0) {
				t.Fatalf("event %s attempt %d: status=%d receipt=%+v", event["external_event_id"], attempt, r.StatusCode, response)
			}
		}
		return first
	}
	// A prior dual mention supplies the observation before full reception is enabled.
	receive(events[0], false)
	liveToken := h.token(h.nextTurn(h.work.ID))
	path := h.server.URL + "/api/v1/channel-instances/" + i.ID + "/conversations/groups/" + chat + "/webhook"
	settings := func(body any, want int) store.FeishuWebhook {
		t.Helper()
		method := http.MethodGet
		if body != nil {
			method = http.MethodPost
		}
		r := requestJSON(t, h.client, method, path, body, h.csrf)
		raw := readBody(t, r)
		if r.StatusCode != want || strings.Contains(raw, "synthetic") || strings.Contains(raw, "secret_ref") || strings.Contains(raw, "fingerprint") {
			t.Fatalf("unexpected settings response, status %d", r.StatusCode)
		}
		var result struct {
			Hook store.FeishuWebhook `json:"webhook"`
		}
		check(json.Unmarshal([]byte(raw), &result))
		return result.Hook
	}
	cfg := settings(map[string]any{"action": "save", "mode": "auto", "address": "https://open.feishu.cn/open-apis/bot/v2/hook/synthetic-wake"}, 200)
	cfg = settings(map[string]any{"action": "test", "revision": cfg.Revision, "confirm_send": true}, 200)
	cfg = settings(map[string]any{"action": "confirm", "revision": cfg.Revision, "code": mock.codes["synthetic-wake"]}, 200)
	save := func(id string, want int) store.FeishuWebhook {
		return settings(map[string]any{"action": "save", "mode": "auto", "revision": cfg.Revision, "wake_bot_id": id}, want)
	}
	save("ou_backup", 400)
	_, err = h.channels.SetFeishuGroupReception(h.ctx, i.OwnerID, i.ID, chat, true)
	check(err)
	cfg = settings(nil, 200)
	if len(cfg.WakeBots) != 1 || cfg.WakeBots[0].ID != "ou_backup" || !cfg.WakeAvailable || cfg.WakeBotID != "" {
		t.Fatalf("dual mention not found: %+v", cfg.WakeBots)
	}
	save("ou_main", 409)
	saved := save("ou_backup", 200)
	save("", 409)
	cfg = settings(nil, 200)
	if cfg.WakeBotID != "ou_backup" || cfg.Revision != saved.Revision || cfg.Mode != "auto" || !cfg.Verified {
		t.Fatal("binding did not round trip")
	}
	hints, err := h.database.FeishuWakeHints(h.ctx, i)
	check(err)
	if len(hints) != 1 || hints[chat] != "ou_backup" {
		t.Fatal("incorrect bootstrap hints")
	}
	var cursor int64
	var live []domain.LiveInboxMessage
	events[0]["external_message_id"], events[0]["external_event_id"] = "om_both", "evt_both"
	for index, event := range []map[string]any{events[1], events[2], events[0]} {
		id := receive(event, index == 0)
		h.takeLive(liveToken, &cursor, &live, index+1)
		msg := live[index]
		if msg.Payload["channel_receipt_id"] != id || msg.Source.Authority != "task_channel_participant" || msg.Source.RouteMode != "task_route" {
			t.Fatalf("incorrect delivery for %s: %+v", id, msg.Source)
		}
		group, err := h.database.ChannelGroupReceipt(h.ctx, id)
		check(err)
		if group.ConversationID != h.groupA.ID || group.TargetTaskID != h.work.ID {
			t.Fatal("wrong route")
		}
	}
	if save("", 200).WakeBotID != "" || settings(nil, 200).WakeBotID != "" {
		t.Fatal("disable failed")
	}
}

func wakeHostHarness(t *testing.T, seed int) (*multiSourceHarness, domain.Turn, []domain.ChannelInboundEnvelope) {
	t.Helper()
	h := newMultiSourceHarnessWithHook(t, &hookCapture{codes: map[string]string{}, posts: map[string][]string{}})
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile("../../plugins/feishu/testdata/webhook_wake.json")
	check(err)
	var events []domain.ChannelInboundEnvelope
	check(json.Unmarshal(raw, &events))
	i := h.instance
	i.AppID, i.CredentialConfigured, i.CredentialRef = "cli_mock", true, "synthetic"
	i, err = h.database.UpdateChannelInstance(h.ctx, i, i.Revision)
	check(err)
	check(h.database.UpdateChannelInstanceHealth(h.ctx, i.ID, "ready", "", time.Now(), map[string]string{"runtime_bot_open_id": "ou_main"}))
	chat := h.groupA.ExternalChatID
	_, err = h.channels.SetFeishuGroupReception(h.ctx, i.OwnerID, i.ID, chat, true)
	check(err)
	cfg, err := h.channels.UpdateFeishuWebhook(h.ctx, i.OwnerID, i.ID, chat, channel.FeishuWebhookInput{Action: "save", Mode: "auto", Address: "https://open.feishu.cn/open-apis/bot/v2/hook/synthetic-wake"})
	check(err)
	cfg.Verified = true
	check(h.database.SaveFeishuWebhook(h.ctx, i.OwnerID, &cfg, false))
	h.inbound(events[seed])
	return h, h.nextTurn(h.groupA.HostTaskID), events
}

func TestFeishuWebhookWakeOpenIDSource(t *testing.T) {
	// The dispatcher fixture has only id.user_id on this dual mention.
	h, _, _ := wakeHostHarness(t, 3)
	path := h.server.URL + "/api/v1/channel-instances/" + h.instance.ID + "/conversations/groups/" + h.groupA.ExternalChatID + "/webhook"
	r := requestJSON(t, h.client, "GET", path, nil, h.csrf)
	var resp struct {
		Hook store.FeishuWebhook `json:"webhook"`
	}
	if json.Unmarshal([]byte(readBody(t, r)), &resp) != nil || r.StatusCode != 200 || !resp.Hook.WakeAvailable {
		t.Fatal("settings unavailable")
	}
	if len(resp.Hook.WakeBots) != 0 {
		t.Error("user_id masqueraded as an Open ID in GET")
	}
	r = requestJSON(t, h.client, "POST", path, map[string]any{"action": "save", "mode": "auto", "revision": resp.Hook.Revision, "wake_bot_id": "ou_impostor"}, h.csrf)
	r.Body.Close()
	if r.StatusCode != 409 && r.StatusCode != 400 {
		t.Fatalf("unproven ID save returned %d", r.StatusCode)
	}
}

func TestFeishuWebhookWakeHostLive(t *testing.T) {
	for _, mode := range []string{"wait", "injection"} {
		t.Run(mode, func(t *testing.T) {
			h, turn, events := wakeHostHarness(t, 0)
			bind := func(id string) {
				t.Helper()
				cfg, err := h.channels.OwnerFeishuWebhook(h.ctx, h.owner.ID, h.instance.ID, h.groupA.ExternalChatID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := h.channels.UpdateFeishuWebhook(h.ctx, h.owner.ID, h.instance.ID, h.groupA.ExternalChatID, channel.FeishuWebhookInput{Action: "save", Mode: "auto", Revision: cfg.Revision, WakeBotID: &id}); err != nil {
					t.Fatal(err)
				}
			}
			bind("ou_backup")
			stale := h.inbound(events[1])
			primary := h.inbound(events[2])
			deadline := time.Now().Add(5 * time.Second)
			for {
				pending, err := h.database.PendingAgentInbox(h.ctx, turn.TaskID, "main")
				if err != nil {
					t.Fatal(err)
				}
				if len(pending) == 2 {
					if pending[0].SourceKind != "owner_message" || pending[0].Payload["channel_receipt_id"] != stale.ID || pending[1].Payload["channel_receipt_id"] != primary.ID {
						t.Fatal("unexpected host queue")
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("host inputs did not reach pending queue")
				}
				time.Sleep(10 * time.Millisecond)
			}
			bind("")
			if mode == "wait" {
				var live []domain.LiveInboxMessage
				var cursor int64
				h.takeLive(h.token(turn), &cursor, &live, 1)
				if live[0].Payload["channel_receipt_id"] != primary.ID {
					t.Fatal("inbox/wait chose stale receipt")
				}
			} else {
				bind("ou_backup")
				items, err := h.database.ClaimOwnerInboxForLiveInjection(h.ctx, turn.TaskID, "main", turn.RoundID, turn.ID, 10)
				if err != nil || len(items) != 1 || items[0].Payload["channel_receipt_id"] != primary.ID {
					t.Fatalf("live injection got %d inputs, expected primary only: %v", len(items), err)
				}
			}
			r, err := h.database.ChannelInboxReceipt(h.ctx, h.instance.ID, stale.ID)
			if err != nil || r.State != "rejected" || r.Outcome != store.ErrChannelGroupNotAllowed.Error() {
				t.Fatalf("stale state=%s outcome=%s err=%v", r.State, r.Outcome, err)
			}
		})
	}
}
