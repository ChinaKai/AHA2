package channel

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

type mockFeishuHook func(*http.Request) (*http.Response, error)

func (f mockFeishuHook) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFeishuWebhookSigningAndMentions(t *testing.T) {
	p := &store.FeishuHookDelivery{Question: &domain.ChannelInboundEnvelope{
		SenderType: "user", ExternalSenderID: "ou_human", ThreadID: "omt_real", ExternalMessageID: "om_123",
		Content: "  问题\n" + strings.Repeat("文", 180),
	}, Text: "正文\n<at user_id=\"all\">全体</at> @某人 <code>123</code>", MentionIDs: []string{"ou_human", "all", "ou_fake\">", "not_an_open_id"}}
	body := renderHook(p)
	data := hookBody(body, "synthetic", time.Unix(1700000000, 0))
	if body["sign"] != "q+/wXrFTn9Rz+U2kEvzurgnQVKC8FsHGP+IylCoRPpg=" || body["timestamp"] != "1700000000" {
		t.Fatal("signature mismatch")
	}
	if strings.Count(string(data), `"tag":"at"`) != 1 || !strings.Contains(string(data), `"user_id":"ou_human"`) || strings.Contains(string(data), "ou_fake") || !strings.Contains(string(data), "…") {
		t.Fatal("invalid mention or summary")
	}
	var result struct {
		Content struct {
			Post struct {
				Zh struct {
					Lines [][]map[string]string `json:"content"`
				} `json:"zh_cn"`
			} `json:"post"`
		} `json:"content"`
	}
	if json.Unmarshal(data, &result) != nil || len(result.Content.Post.Zh.Lines) != 5 || result.Content.Post.Zh.Lines[3][0]["text"] != "答复："+p.Text {
		t.Fatal("answer changed or lost")
	}
	p.MentionIDs = nil
	p.Question.SenderIsBot = true
	p.Question.SenderDisplayName = "机器人"
	p.Question.ThreadID = ""
	p.Question.Content = ""
	data = hookBody(renderHook(p), "", time.Now())
	if strings.Contains(string(data), `"tag":"at"`) || strings.Contains(string(data), "原话题") || !strings.Contains(string(data), "无文字摘要") || !strings.Contains(string(data), "om_123") {
		t.Fatal("bot mention, fabricated topic or missing message fallback")
	}
}

func TestFeishuWebhookDestinationAndResult(t *testing.T) {
	s, i, claims := mediaTestService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	const chat = "oc_webhook"
	const url = "https://open.feishu.cn/open-apis/bot/v2/hook/synthetic-unit"
	syncTestFeishuGroups(t, s, claims, chat, "oc_second")
	var calls, status int
	var reply, code string
	s.hookTransport = mockFeishuHook(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != url || r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
			t.Fatal("unexpected destination")
		}
		data, _ := io.ReadAll(r.Body)
		if strings.Contains(string(data), url) || strings.Contains(string(data), "fake-key") {
			t.Fatal("credential in outgoing payload")
		}
		if m := regexp.MustCompile(`确认码 ([a-zA-Z0-9]+)`).FindSubmatch(data); len(m) == 2 {
			code = string(m[1])
		}
		if status == 0 {
			return nil, errors.New("synthetic transport failure " + url)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(reply)), Header: http.Header{"Location": []string{"https://invalid.example/"}}}, nil
	})
	for _, bad := range []string{strings.Replace(url, "https", "http", 1), url + "?a=b", url + "#x", url + "/../bad", strings.Replace(url, ".cn/", ".cn.example/", 1), strings.Replace(url, ".cn/", ".cn:443/", 1), strings.Replace(url, ".cn/", ".cn@invalid.test/", 1), strings.Replace(url, "v2", "v1", 1), url + "%0d"} {
		if _, err := s.UpdateFeishuWebhook(ctx, i.OwnerID, i.ID, chat, FeishuWebhookInput{Action: "save", Mode: "auto", Address: bad}); !errors.Is(err, ErrWebhookSettings) {
			t.Fatal("invalid URL accepted")
		}
	}
	input := FeishuWebhookInput{Action: "save", Mode: "webhook", Topics: true, Address: url, SigningKey: "fake-key"}
	h, err := s.UpdateFeishuWebhook(ctx, i.OwnerID, i.ID, chat, input)
	if err != nil || !h.Configured || h.Verified || calls != 0 {
		t.Fatal("invalid initial state")
	}
	if _, err = s.UpdateFeishuWebhook(ctx, i.OwnerID, i.ID, "oc_second", input); err == nil {
		t.Fatal("duplicate group mapping accepted")
	}
	update := func(action string) store.FeishuWebhook {
		t.Helper()
		v, err := s.UpdateFeishuWebhook(ctx, i.OwnerID, i.ID, chat, FeishuWebhookInput{Action: action, Revision: h.Revision, ConfirmSend: true, Code: code})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct {
		status       int
		body, result string
	}{
		{302, "", "feishu_webhook_redirect"}, {400, "", "feishu_webhook_rejected"}, {429, "", "feishu_webhook_rate_limited"},
		{200, `{"code":11232}`, "feishu_webhook_rate_limited"}, {200, `{"code":19021,"msg":"fake-key"}`, "feishu_webhook_rejected"},
		{200, `{"StatusCode":1,"code":0}`, "feishu_webhook_rejected"}, {200, "{}", "feishu_webhook_unknown"},
		{200, "broken", "feishu_webhook_unknown"}, {503, `{"code":0}`, "feishu_webhook_unknown"}, {0, "", "feishu_webhook_unknown"},
	} {
		now = now.Add(time.Second)
		status, reply = tc.status, tc.body
		before := calls
		h = update("test")
		if calls != before+1 || h.LastFailure != tc.result || h.AwaitingCode || h.Verified {
			t.Errorf("status=%d got=%s calls=%d", status, h.LastFailure, calls-before)
		}
		raw, _ := json.Marshal(h)
		if strings.Contains(string(raw), "fake-key") || strings.Contains(string(raw), "synthetic-unit") || strings.Contains(string(raw), code) {
			t.Fatal("sensitive data exposed")
		}
	}
	before := calls
	if result, _ := s.postFeishuHook(ctx, &store.FeishuHookDelivery{Hook: h}, renderHook(&store.FeishuHookDelivery{Text: strings.Repeat("文", 7000)})); result != "feishu_webhook_too_large" || calls != before {
		t.Fatal("oversize submitted or truncated")
	}
	now = now.Add(time.Second)
	status, reply = 200, `{"StatusCode":0}`
	h = update("test")
	now = now.Add(11 * time.Minute)
	if _, err = s.UpdateFeishuWebhook(ctx, i.OwnerID, i.ID, chat, FeishuWebhookInput{Action: "confirm", Revision: h.Revision, Code: code}); !errors.Is(err, ErrWebhookCode) {
		t.Fatal("expired code accepted")
	}
	h = update("test")
	h = update("confirm")
	if !h.Verified {
		t.Fatal("confirmation missing")
	}
	syncTestFeishuGroups(t, s, claims, "oc_second")
	h, err = s.OwnerFeishuWebhook(ctx, i.OwnerID, i.ID, chat)
	if err != nil || h.Verified {
		t.Fatal("removed group still verified")
	}
	groups, err := s.OwnerConversationSummaries(ctx, i.OwnerID, i.ID)
	if err != nil || len(groups) != 2 {
		t.Fatalf("removed group cannot disable hook %v", err)
	}
	old := h.SecretRef
	h, err = s.UpdateFeishuWebhook(ctx, i.OwnerID, i.ID, chat, FeishuWebhookInput{Action: "save", Mode: "app", Revision: h.Revision})
	if err != nil || h.Configured {
		t.Fatal("failed to disable hook")
	}
	if _, ok := s.secrets.(hookVault).FeishuWebhook(old); ok {
		t.Fatal("secret not deleted")
	}
}

// A plain @ to the conversation host uses the original inbox. There is no
// channel_group_receipts row, so the source must be proven by its Task message.
func TestFeishuWebhookHostPlainReply(t *testing.T) {
	s, i, claims := mediaTestService(t)
	ctx := context.Background()
	const chat = "oc_plain"
	syncTestFeishuGroups(t, s, claims, chat)
	h, err := s.UpdateFeishuWebhook(ctx, i.OwnerID, i.ID, chat, FeishuWebhookInput{Action: "save", Mode: "webhook", Address: "https://open.feishu.cn/open-apis/bot/v2/hook/synthetic-host"})
	if err != nil {
		t.Fatal(err)
	}
	h.Verified = true
	if err = s.store.SaveFeishuWebhook(ctx, i.OwnerID, &h, false); err != nil {
		t.Fatal(err)
	}
	var sent string
	s.hookTransport = mockFeishuHook(func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		sent = string(raw)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":0}`))}, nil
	})
	group := startFeishuMentionHost(t, s, i, claims, chat, time.Now().UTC())
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); {
		items, err := s.ClaimDeliveries(ctx, claims, 20)
		if err != nil || len(items) > 0 {
			t.Fatalf("unexpected API path: %d, %v", len(items), err)
		}
		ds, err := s.store.ChannelDeliveries(ctx, i.ID, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range ds {
			if d.ConversationID != group.ID || d.State == "pending" {
				continue
			}
			if d.State != "delivered" || !strings.Contains(sent, "om_seed-"+chat) || !strings.Contains(sent, "wake group host") || !strings.Contains(sent, `"user_id":"ou_human"`) || strings.Contains(sent, "原话题") {
				t.Fatalf("wrong host delivery: state=%s error=%s", d.State, d.LastErrorCode)
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("no group delivery")
}

// The database commit precedes deletion of the detached vault entry.
type failingHookCleanup struct {
	SecretStore
	hookVault
}

func (f failingHookCleanup) DeleteMany([]string) error {
	return errors.New("synthetic private cleanup detail")
}

func TestFeishuWebhookCleanupFailureAfterCommit(t *testing.T) {
	s, i, claims := mediaTestService(t)
	ctx := context.Background()
	const chat = "oc_cleanup"
	syncTestFeishuGroups(t, s, claims, chat)
	s.secrets = failingHookCleanup{s.secrets, s.secrets.(hookVault)}
	s.hookTransport = mockFeishuHook(func(*http.Request) (*http.Response, error) {
		t.Fatal("saving must never post")
		return nil, nil
	})
	const address = "https://open.feishu.cn/open-apis/bot/v2/hook/synthetic-"
	save := func(mode, suffix, revision string) store.FeishuWebhook {
		t.Helper()
		in := FeishuWebhookInput{Action: "save", Mode: mode, Revision: revision}
		if suffix != "" {
			in.Address = address + suffix
			in.SigningKey = "synthetic-key"
		}
		got, err := s.UpdateFeishuWebhook(ctx, i.OwnerID, i.ID, chat, in)
		current, readErr := s.OwnerFeishuWebhook(ctx, i.OwnerID, i.ID, chat)
		if readErr != nil || current.Revision == revision || current.Mode != mode {
			t.Fatal("settings were not committed")
		}
		if err != nil {
			t.Errorf("committed %s but returned save failure", mode)
			return current
		}
		if current.Revision != got.Revision || got.Configured != (mode != "app") || got.Verified || got.AwaitingCode {
			t.Fatal("stale save result")
		}
		check := func(state store.FeishuWebhook, wantWarning bool) {
			t.Helper()
			data, err := json.Marshal(state)
			var status struct {
				CleanupFailed bool `json:"cleanup_failed"`
			}
			if err != nil || json.Unmarshal(data, &status) != nil || status.CleanupFailed != wantWarning || strings.Contains(string(data), "synthetic") || strings.Contains(string(data), "feishu-webhook/") {
				t.Fatal("missing or unsafe cleanup warning")
			}
		}
		check(got, revision != "")
		check(current, false)
		return got
	}
	first := save("auto", "first", "")
	replaced := save("webhook", "second", first.Revision)
	if replaced.SecretRef == first.SecretRef || replaced.Fingerprint != hookDigest(address+"second") {
		t.Fatal("old credential still active")
	}
	disabled := save("app", "", replaced.Revision)
	if disabled.SecretRef != "" || disabled.Configured {
		t.Fatal("old credential still bound after disabling")
	}
}
