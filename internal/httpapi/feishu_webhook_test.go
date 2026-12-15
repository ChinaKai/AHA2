package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

type hookCapture struct {
	sync.Mutex
	codes map[string]string
	posts map[string][]string
}

func (c *hookCapture) RoundTrip(r *http.Request) (*http.Response, error) {
	c.Lock()
	defer c.Unlock()
	if r.URL.Host != "open.feishu.cn" || r.Method != "POST" {
		return nil, errors.New("bad destination")
	}
	raw, _ := io.ReadAll(r.Body)
	group := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	if code := regexp.MustCompile(`确认码 ([A-Za-z0-9]+)`).FindSubmatch(raw); len(code) > 1 {
		c.codes[group] = string(code[1])
	} else {
		c.posts[group] = append(c.posts[group], string(raw))
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":0}`)), Header: http.Header{}}, nil
}

func TestFeishuWebhookMultiSource(t *testing.T) {
	c := &hookCapture{codes: map[string]string{}, posts: map[string][]string{}}
	h := newMultiSourceHarnessWithHook(t, c)
	url := func(chat string) string {
		return h.server.URL + "/api/v1/channel-instances/" + h.instance.ID + "/conversations/groups/" + chat + "/webhook"
	}
	update := func(chat string, body any, want int) store.FeishuWebhook {
		t.Helper()
		method := "POST"
		if body == nil {
			method = "GET"
		}
		r := requestJSON(t, h.client, method, url(chat), body, h.csrf)
		data := readBody(t, r)
		if r.StatusCode != want || strings.Contains(data, "open.feishu") || strings.Contains(data, "synthetic-key") || strings.Contains(data, "secret_ref") || strings.Contains(data, "challenge") {
			t.Fatalf("invalid or unredacted response status %d, want %d", r.StatusCode, want)
		}
		var result struct {
			Hook store.FeishuWebhook `json:"webhook"`
		}
		if err := json.Unmarshal([]byte(data), &result); err != nil {
			t.Fatal(err)
		}
		return result.Hook
	}
	chatA, chatB := h.groupA.ExternalChatID, h.groupB.ExternalChatID
	if resp := requestJSON(t, http.DefaultClient, "GET", url(chatA), nil, ""); resp.StatusCode != 401 {
		t.Fatal("anonymous read")
	} else {
		resp.Body.Close()
	}
	if resp := requestJSON(t, h.client, "POST", url(chatA), map[string]any{"action": "save", "mode": "app"}, ""); resp.StatusCode < 400 {
		t.Fatal("missing CSRF accepted")
	} else {
		resp.Body.Close()
	}
	update("oc_missing", nil, 404)
	if update(chatA, nil, 200).Mode != "app" {
		t.Fatal("legacy mode")
	}
	for _, chat := range []string{chatA, chatB} {
		key := "synthetic-" + chat
		cfg := update(chat, map[string]any{"action": "save", "mode": "auto", "topics": true, "address": "https://open.feishu.cn/open-apis/bot/v2/hook/" + key, "signing_key": "synthetic-key"}, 200)
		if cfg.Verified || !cfg.Signed || c.codes[key] != "" {
			t.Fatal("save must not send or confirm")
		}
		update(chat, map[string]any{"action": "test", "revision": cfg.Revision}, 400)
		update(chat, map[string]any{"action": "confirm", "revision": cfg.Revision, "code": "guess"}, 400)
		test := update(chat, map[string]any{"action": "test", "revision": cfg.Revision, "confirm_send": true}, 200)
		if !test.AwaitingCode || c.codes[key] == "" {
			t.Fatalf("test did not send: %s", test.LastFailure)
		}
		update(chat, map[string]any{"action": "confirm", "code": "wrong", "revision": test.Revision}, 400)
		update(chat, map[string]any{"action": "confirm", "code": c.codes[key], "revision": cfg.Revision}, 409)
		if !update(chat, map[string]any{"action": "confirm", "code": c.codes[key], "revision": test.Revision}, 200).Verified {
			t.Fatal("not verified")
		}
	}
	for _, id := range []string{h.groupA.ID, h.groupB.ID, h.privateChat.ConversationID} {
		h.mustBind(h.work.ID, id, "")
	}
	receive := func(chat, thread, question string) domain.ChannelInboxReceipt {
		return h.inbound(domain.ChannelInboundEnvelope{ExternalEventID: "event-" + question, ChatType: "group", ExternalChatID: chat, ExternalSenderID: "ou_" + question, ExternalMessageID: "om_" + question, Content: question, SenderType: "user", ThreadID: thread, MentionedBot: true})
	}
	a := receive(chatA, "omt_alpha", "question_A")
	token := h.token(h.nextTurn(h.work.ID))
	var live []domain.LiveInboxMessage
	var cursor int64
	b := receive(chatB, "omt_beta", "question_B")
	h.takeLive(token, &cursor, &live, 1)
	dm := h.private("dm-webhook", "private")
	h.takeLive(token, &cursor, &live, 2)
	a2 := receive(chatA, "omt_second", "question_C")
	h.takeLive(token, &cursor, &live, 3)
	for _, r := range []struct{ receipt, answer string }{{a.ID, "answer_A"}, {b.ID, "answer_B"}, {dm.ID, "answer_DM"}, {a2.ID, "answer_C"}} {
		result := coreMCPCallTool(t, h.server.URL+"/api/v1/agent/channel/mcp", token, "channel_reply", map[string]any{"inbound_receipt_id": r.receipt, "message": r.answer})
		if result.IsError {
			t.Fatalf("approved reply failed: %v", result)
		}
	}
	claims := channel.RuntimeClaims{InstanceID: h.instance.ID, Scopes: map[string]bool{"channel.delivery.claim": true, "channel.delivery.ack": true}}
	groupAPI, dmAPI := 0, 0
	for range 12 {
		items, err := h.channels.ClaimDeliveries(h.ctx, claims, 20)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range items {
			if d.ConversationID == h.privateChat.ConversationID {
				if d.SemanticPayload["text"] == "answer_DM" {
					dmAPI++
				}
				if err = h.channels.AckDelivery(h.ctx, claims, d.ID, d.LeaseID, "om_private", "", nil); err != nil {
					t.Fatal(err)
				}
				continue
			}
			groupAPI++
			var wg sync.WaitGroup
			for range 2 {
				wg.Go(func() {
					err := h.channels.NackDelivery(h.ctx, claims, d.ID, d.LeaseID, store.FeishuMonthLimit, "confirmed_failure", time.Minute, true, "req_limit")
					if err != nil && !errors.Is(err, store.ErrChannelRevision) {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			attempts, err := h.database.ChannelDeliveryAttempts(h.ctx, d.ID)
			if err != nil || len(attempts) != 1 || attempts[0].Transport != "feishu_webhook" || attempts[0].AppError != store.FeishuMonthLimit || attempts[0].Outcome != "provider_accepted" {
				t.Fatalf("attempts=%+v err=%v", attempts, err)
			}
		}
	}
	if groupAPI != 1 || dmAPI != 1 {
		t.Fatalf("API calls group=%d private=%d", groupAPI, dmAPI)
	}
	postsA, postsB := c.posts["synthetic-"+chatA], c.posts["synthetic-"+chatB]
	if len(postsA) != 2 || len(postsB) != 1 {
		t.Fatalf("posts A=%d B=%d", len(postsA), len(postsB))
	}
	for i, p := range []string{postsA[0], postsB[0], postsA[1]} {
		label := []string{"A", "B", "C"}[i]
		for _, want := range []string{[]string{"omt_alpha", "omt_beta", "omt_second"}[i], "om_question_" + label, `"user_id":"ou_question_` + label + `"`, "answer_" + label, "原话题 @原机器人", "【AHA 备用回复】"} {
			if !strings.Contains(p, want) {
				t.Fatalf("missing %q", want)
			}
		}
		if strings.Contains(p, "private") || strings.Count(p, "answer_") != 1 || strings.Count(p, `"tag":"at"`) != 1 {
			t.Fatal("cross delivery")
		}
	}
	result := update(chatA, nil, 200)
	if !result.Limited || result.LastResult != "provider_accepted" {
		t.Fatal("missing status")
	}
	if update(chatA, map[string]any{"action": "resume", "revision": result.Revision}, 200).Limited || update(chatB, nil, 200).Limited {
		t.Fatal("quota not reset")
	}
	changed := update(chatA, map[string]any{"action": "save", "revision": result.Revision, "mode": "webhook", "address": "https://open.feishu.cn/open-apis/bot/v2/hook/replaced-hook"}, 200)
	if changed.Verified || changed.AwaitingCode {
		t.Fatal("replacement reused confirmation")
	}
	if update(chatA, map[string]any{"action": "save", "mode": "app", "revision": changed.Revision}, 200).Configured {
		t.Fatal("disable retained hook")
	}
}

func (f *fakeSecretStore) PutFeishuWebhook(ref, value string) error {
	return f.PutMany(map[string]string{ref: value})
}
func (f *fakeSecretStore) FeishuWebhook(ref string) (string, bool) { return f.Get(ref) }

func TestFeishuWebhookMonthlyDeadLetters(t *testing.T) {
	c := &hookCapture{codes: map[string]string{}, posts: map[string][]string{}}
	h := newMultiSourceHarnessWithHook(t, c)
	ctx, instance, chat := h.ctx, h.instance.ID, h.groupA.ExternalChatID
	h.mustBind(h.work.ID, h.groupA.ID, "")
	claims := channel.RuntimeClaims{InstanceID: instance, Scopes: map[string]bool{"channel.delivery.claim": true, "channel.delivery.ack": true}}
	// Drain the fixture's initial private reply on its own path.
	claim := func() []domain.ChannelDelivery {
		t.Helper()
		items, err := h.channels.ClaimDeliveries(ctx, claims, 20)
		if err != nil {
			t.Fatal(err)
		}
		var groups []domain.ChannelDelivery
		for _, d := range items {
			if d.ConversationID == h.privateChat.ConversationID {
				if err := h.channels.AckDelivery(ctx, claims, d.ID, d.LeaseID, "om_dm", "", nil); err != nil {
					t.Fatal(err)
				}
			} else {
				groups = append(groups, d)
			}
		}
		return groups
	}
	enqueue := func(id string) domain.ChannelDelivery {
		t.Helper()
		d, _, _, err := h.database.EnqueueTaskChannelOutreachTo(ctx, store.TaskChannelOutreachRequest{
			TaskID: h.work.ID, TurnID: "turn", RequestID: id, Message: "合成文本", Purpose: "blocker", ConversationID: h.groupA.ID, At: time.Now().UTC(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	reject := func(id, certainty string) {
		t.Helper()
		items := claim()
		if len(items) != 1 || items[0].ID != id {
			t.Fatalf("expected original API attempt for %s", id)
		}
		if err := h.channels.NackDelivery(ctx, claims, id, items[0].LeaseID, store.FeishuMonthLimit, certainty, 0, false, "req"); err != nil {
			t.Fatal(err)
		}
	}
	check := func(id, code, certainty string, attempts int) {
		t.Helper()
		got, err := h.database.ChannelDelivery(ctx, id)
		if err != nil || got.State != "dead_letter" || got.Attempts != attempts || got.LastErrorCode != code || got.OutcomeCertainty != certainty {
			t.Fatalf("unexpected state=%s attempts=%d code=%s certainty=%s err=%v", got.State, got.Attempts, got.LastErrorCode, got.OutcomeCertainty, err)
		}
		if len(claim()) != 0 || len(c.posts) != 0 || len(c.codes) != 0 {
			t.Fatal("unexpected retry or webhook POST")
		}
	}
	claim()
	unconfigured := enqueue("no-hook")
	reject(unconfigured.ID, "confirmed_failure")
	check(unconfigured.ID, store.FeishuMonthLimit, "confirmed_failure", 1)

	cfg, err := h.channels.UpdateFeishuWebhook(ctx, h.owner.ID, instance, chat, channel.FeishuWebhookInput{Action: "save", Mode: "webhook", Address: "https://open.feishu.cn/open-apis/bot/v2/hook/synthetic-dead"})
	if err != nil {
		t.Fatal(err)
	}
	unverified := enqueue("not-verified")
	if len(claim()) != 0 {
		t.Fatal("unverified webhook fell back to original API")
	}
	check(unverified.ID, "feishu_webhook_unverified", "confirmed_failure", 1)

	cfg.Mode, cfg.Verified = "auto", true
	if err = h.database.SaveFeishuWebhook(ctx, h.owner.ID, &cfg, false); err != nil {
		t.Fatal(err)
	}
	if _, err = h.channels.UpdateFeishuWebhook(ctx, h.owner.ID, instance, chat, channel.FeishuWebhookInput{Action: "resume", Revision: cfg.Revision}); err != nil {
		t.Fatal(err)
	}
	uncertain := enqueue("previous-unknown")
	reject(uncertain.ID, "unknown")
	if got, err := h.channels.OwnerFeishuWebhook(ctx, h.owner.ID, instance, chat); err != nil || got.Limited {
		t.Fatal("unknown NACK set quota")
	}
	reject(uncertain.ID, "confirmed_failure")
	check(uncertain.ID, "feishu_webhook_prior_unknown", "unknown", 2)
}
