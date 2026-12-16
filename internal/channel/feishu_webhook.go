package channel

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

type feishuDeliveryProvider struct{}

func (feishuDeliveryProvider) ProviderKey() string { return "feishu" }

func (feishuDeliveryProvider) TryClaimFallback(ctx context.Context, s *Service, instance domain.ChannelInstance, item domain.ChannelDelivery) (bool, error) {
	if !item.CheckFeishuWebhook {
		return false, nil
	}
	return s.deliverFeishuHook(ctx, instance.ID, item.ID, item.LeaseID, false, "")
}

func (feishuDeliveryProvider) HandleDeliveryNack(ctx context.Context, s *Service, instance domain.ChannelInstance, id, leaseID, errorCode, certainty, providerRequestID string) (DeliveryFallbackResult, error) {
	if !isFeishuQuotaExhausted(errorCode, certainty) {
		return DeliveryFallbackResult{}, nil
	}
	handled, err := s.deliverFeishuHook(ctx, instance.ID, id, leaseID, true, providerRequestID)
	if err != nil || handled {
		return DeliveryFallbackResult{Handled: handled}, err
	}
	return DeliveryFallbackResult{ForcePermanent: true}, nil
}

func isFeishuQuotaExhausted(errorCode, certainty string) bool {
	return errorCode == store.FeishuMonthLimit && certainty == "confirmed_failure"
}

var (
	feishuWebhookAddress = regexp.MustCompile(`^https://open\.feishu\.cn/open-apis/bot/v2/hook/[a-zA-Z0-9_-]{8,128}$`)
	feishuOpenID         = regexp.MustCompile(`^ou_[a-zA-Z0-9_-]{1,125}$`)
	ErrWebhookSettings   = errors.New("invalid webhook settings")
	ErrWebhookCode       = errors.New("invalid or expired group confirmation")
)

type FeishuWebhookInput struct {
	Action      string `json:"action"`
	Mode        string `json:"mode"`
	Topics      bool   `json:"topics"`
	Revision    string `json:"revision"`
	Address     string `json:"address"`
	SigningKey  string `json:"signing_key"`
	ConfirmSend bool   `json:"confirm_send"`
	Code        string `json:"code"`
}

// Generic environment-secret lookups cannot read these credentials.
type hookVault interface {
	PutFeishuWebhook(string, string) error
	FeishuWebhook(string) (string, bool)
}

type hookSecret struct{ Address, SigningKey string }

func hookDigest(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func (s *Service) OwnerFeishuWebhook(ctx context.Context, owner, instance, chat string) (store.FeishuWebhook, error) {
	if !validFeishuGroupID(chat) {
		return store.FeishuWebhook{}, sql.ErrNoRows
	}
	return s.store.OwnerFeishuWebhook(ctx, owner, instance, chat, s.now())
}

func (s *Service) UpdateFeishuWebhook(ctx context.Context, owner, instance, chat string, in FeishuWebhookInput) (store.FeishuWebhook, error) {
	h, err := s.OwnerFeishuWebhook(ctx, owner, instance, chat)
	if err != nil {
		return store.FeishuWebhook{}, err
	}
	if h.Revision != in.Revision {
		return store.FeishuWebhook{}, store.ErrChannelRevision
	}
	old := h.SecretRef
	switch in.Action {
	case "save":
		if in.Mode != "webhook" && in.Mode != "auto" && in.Mode != "app" {
			return store.FeishuWebhook{}, ErrWebhookSettings
		}
		h.Mode, h.Topics = in.Mode, in.Topics
		if in.Mode == "app" {
			h.SecretRef, h.Fingerprint, h.Challenge, h.LastResult, h.LastFailure, h.LastAt = "", "", "", "", "", ""
			h.Signed, h.Verified, h.Topics = false, false, false
		} else if in.Address != "" {
			vault, available := s.secrets.(hookVault)
			if !available || !feishuWebhookAddress.MatchString(in.Address) || len(in.SigningKey) > 256 || strings.ContainsAny(in.SigningKey, "\n\r") || strings.TrimSpace(in.SigningKey) != in.SigningKey {
				return store.FeishuWebhook{}, ErrWebhookSettings
			}
			h.SecretRef = "feishu-webhook/" + instance + "/" + rand.Text()
			raw, _ := json.Marshal(hookSecret{in.Address, in.SigningKey})
			if err = vault.PutFeishuWebhook(h.SecretRef, string(raw)); err != nil {
				return store.FeishuWebhook{}, ErrWebhookSettings
			}
			h.Fingerprint, h.Signed, h.Verified = hookDigest(in.Address), in.SigningKey != "", false
			h.Challenge, h.LastResult, h.LastFailure, h.LastAt = "", "", "", ""
		} else if !h.Configured || in.SigningKey != "" {
			return store.FeishuWebhook{}, ErrWebhookSettings
		}
	case "test":
		if !h.Ready || !in.ConfirmSend || !h.Configured || h.Mode == "app" {
			return store.FeishuWebhook{}, ErrWebhookSettings
		}
		// Consume the caller's revision first. Repeating a POST or submitting a
		// stale form must not send another test or confirm an earlier address.
		h.Verified, h.Challenge, h.LastResult, h.LastAt = false, "", "test_unknown", s.now().UTC().Format(time.RFC3339)
		if err = s.store.SaveFeishuWebhook(ctx, owner, &h, false); err != nil {
			return store.FeishuWebhook{}, err
		}
		code := rand.Text()[:10]
		result, unknown := s.postFeishuHook(ctx, h, "", "", map[string]any{"msg_type": "text", "content": map[string]string{"text": "【AHA 备用测试】请在预期群内核对，确认码 " + code + "（10 分钟内有效）。若群不对，请勿确认。"}})
		h.LastAt = s.now().UTC().Format(time.RFC3339)
		if result != "" {
			h.LastResult, h.LastFailure = "test_failed", result
			if unknown {
				h.LastResult = "test_unknown"
			}
		} else {
			h.LastResult, h.Challenge, h.ExpiresMS = "test_accepted", hookDigest(code), s.now().Add(10*time.Minute).UnixMilli()
		}
	case "confirm":
		if !h.Ready || !h.AwaitingCode || !hmac.Equal([]byte(h.Challenge), []byte(hookDigest(strings.TrimSpace(in.Code)))) {
			return store.FeishuWebhook{}, ErrWebhookCode
		}
		h.Verified, h.Challenge, h.LastResult, h.LastAt = true, "", "verified", s.now().UTC().Format(time.RFC3339)
	case "resume":
	default:
		return store.FeishuWebhook{}, ErrWebhookSettings
	}
	if err = s.store.SaveFeishuWebhook(ctx, owner, &h, in.Action == "resume"); err != nil {
		if h.SecretRef != "" && h.SecretRef != old {
			_ = s.secrets.DeleteMany([]string{h.SecretRef})
		}
		return store.FeishuWebhook{}, err
	}
	if old != "" && old != h.SecretRef {
		// The swap has committed. A detached vault entry cannot roll back
		// the new revision, and resubmitting would replace it a second time.
		h.CleanupFailed = s.secrets == nil || s.secrets.DeleteMany([]string{old}) != nil
		h.Configured = h.SecretRef != ""
		h.AwaitingCode = false
		return h, nil
	}
	return s.OwnerFeishuWebhook(ctx, owner, instance, chat)
}

func (s *Service) deliverFeishuHook(ctx context.Context, instance, id, lease string, monthly bool, request string) (bool, error) {
	p, err := s.store.PrepareFeishuHook(ctx, instance, id, lease, monthly, request, s.now().UTC())
	if err != nil || p == nil {
		return false, err
	}
	code, unknown := p.Failure, p.Failure == "feishu_webhook_prior_unknown"
	if code == "" {
		code, unknown = s.postFeishuHook(ctx, p.Hook, id, lease, renderHook(p))
	}
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return true, s.store.FinishFeishuHook(finish, p, code, unknown, s.now().UTC())
}

// Keep untrusted text out of the structured at tags, including quotes, markup
// and literal @all. A topic ID and message ID identify the exact local anchor.
func renderHook(p *store.FeishuHookDelivery) map[string]any {
	type node = map[string]string
	text := func(value string) node { return node{"tag": "text", "text": value} }
	first := []node{text("【AHA 备用回复】")}
	seen := map[string]bool{}
	addMention := func(id string) bool {
		if !feishuOpenID.MatchString(id) || seen[id] {
			return false
		}
		first = append(first, node{"tag": "at", "user_id": id})
		seen[id] = true
		return true
	}
	q := p.Question
	if q != nil {
		if q.SenderIsBot || q.SenderType != "user" || !addMention(q.ExternalSenderID) {
			if name := hookSummary(q.SenderDisplayName, 40); name != "" {
				first = append(first, text("提问人 "+name+"（未提醒）"))
			}
		}
	}
	for _, id := range p.MentionIDs {
		addMention(id)
	}
	lines := [][]node{first}
	if q != nil {
		ref := ""
		if q.ThreadID != "" {
			ref = "原话题 " + q.ThreadID + " · "
		}
		if q.ExternalMessageID != "" {
			ref += "原消息 " + q.ExternalMessageID
		} else if !q.OccurredAt.IsZero() {
			ref += "提问时间 " + q.OccurredAt.In(time.FixedZone("CST", 8*3600)).Format("01-02 15:04:05")
		}
		ref = strings.TrimSuffix(ref, " · ")
		if ref != "" {
			lines = append(lines, []node{text(ref)})
		}
		summary := hookSummary(q.Content, 100)
		if summary == "" {
			summary = "无文字摘要，请查看原消息"
		}
		lines = append(lines, []node{text("问题：" + summary)})
	}
	lines = append(lines, []node{text("答复：" + p.Text)})
	if q != nil && q.ThreadID != "" {
		lines = append(lines, []node{text("继续请在原话题 @原机器人。")})
	}
	return map[string]any{"msg_type": "post", "content": map[string]any{"post": map[string]any{"zh_cn": map[string]any{"content": lines}}}}
}

func hookSummary(value string, max int) string {
	runes := []rune(strings.Join(strings.Fields(value), " "))
	if len(runes) > max {
		return string(runes[:max]) + "…"
	}
	return string(runes)
}

func hookBody(body map[string]any, key string, at time.Time) []byte {
	if key != "" {
		ts := strconv.FormatInt(at.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(ts+"\n"+key))
		body["timestamp"], body["sign"] = ts, base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(body) != nil {
		return nil
	}
	return buf.Bytes()
}

// Never return a provider body, URL, transport error or redirect location.
// A custom bot has no idempotency key. Every network outcome is terminal.
func (s *Service) postFeishuHook(ctx context.Context, h store.FeishuWebhook, id, lease string, body map[string]any) (string, bool) {
	vault, available := s.secrets.(hookVault)
	if !available {
		return "feishu_webhook_secret_missing", false
	}
	raw, ok := vault.FeishuWebhook(h.SecretRef)
	var secret hookSecret
	if !ok || json.Unmarshal([]byte(raw), &secret) != nil || !feishuWebhookAddress.MatchString(secret.Address) || hookDigest(secret.Address) != h.Fingerprint {
		return "feishu_webhook_secret_missing", false
	}
	data := hookBody(body, secret.SigningKey, s.now())
	if len(data) == 0 || len(data) > 20*1024 {
		return "feishu_webhook_too_large", false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		delay, err := s.store.ReserveFeishuWebhook(ctx, h, id, lease, s.now().UTC())
		if err != nil {
			return "feishu_webhook_binding_changed", false
		}
		if delay == 0 {
			break
		}
		select {
		case <-ctx.Done():
			return "feishu_webhook_rate_limited", false
		case <-time.After(delay):
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, secret.Address, bytes.NewReader(data))
	if err != nil {
		return "feishu_webhook_invalid", false
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Transport: s.hookTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	return classifyFeishuWebhookResponse(resp, err)
}

// classifyFeishuWebhookResponse maps a Feishu custom-bot HTTP/JSON outcome to a
// stable error code and whether delivery certainty is unknown.
func classifyFeishuWebhookResponse(resp *http.Response, err error) (string, bool) {
	if err != nil {
		return "feishu_webhook_unknown", true
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return "feishu_webhook_redirect", false
	}
	if resp.StatusCode == 429 {
		return "feishu_webhook_rate_limited", false
	}
	if resp.StatusCode >= 500 || resp.StatusCode == 408 {
		return "feishu_webhook_unknown", true
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "feishu_webhook_rejected", false
	}
	var result struct {
		Code   *int `json:"code"`
		Legacy *int `json:"StatusCode"`
	}
	reply, readErr := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if readErr != nil || len(reply) > 65536 || json.Unmarshal(reply, &result) != nil || (result.Code == nil && result.Legacy == nil) {
		return "feishu_webhook_unknown", true
	}
	if result.Code != nil && *result.Code == 11232 {
		return "feishu_webhook_rate_limited", false
	}
	if (result.Code != nil && *result.Code != 0) || (result.Legacy != nil && *result.Legacy != 0) {
		return "feishu_webhook_rejected", false
	}
	return "", false
}
