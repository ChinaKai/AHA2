package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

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
