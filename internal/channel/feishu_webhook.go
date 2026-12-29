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
	p, err := s.store.PrepareFeishuHook(ctx, instance.ID, item.ID, item.LeaseID, false, "", s.now().UTC())
	if err != nil || p == nil {
		return false, err
	}
	if p.Failure == "" && len(p.UploadIDs) > 0 {
		// The runtime gets an upload-only job with no recipient, text or
		// webhook address. Even a previous plugin cannot send it as a message.
		clear(item.Target)
		clear(item.SemanticPayload)
		item.SemanticPayload["kind"] = "feishu_webhook_upload"
		item.SemanticPayload["upload_ids"] = p.UploadIDs
		return false, nil
	}
	return true, s.deliverFeishuHook(ctx, p)
}

func (feishuDeliveryProvider) HandleDeliveryNack(ctx context.Context, s *Service, instance domain.ChannelInstance, id, leaseID, errorCode, certainty, providerRequestID string) (DeliveryFallbackResult, error) {
	var p *store.FeishuHookDelivery
	var err error
	switch {
	case isFeishuQuotaExhausted(errorCode, certainty):
		p, err = s.store.PrepareFeishuHook(ctx, instance.ID, id, leaseID, true, providerRequestID, s.now().UTC())
	case (errorCode == "feishu_webhook_upload_complete" || errorCode == "feishu_webhook_image_unavailable") && certainty == "confirmed_failure":
		p, err = s.store.ResumeFeishuHook(ctx, instance.ID, id, leaseID, s.now().UTC())
		if p != nil && p.Failure == "" && errorCode == "feishu_webhook_image_unavailable" {
			p.Failure = errorCode
		}
	default:
		return DeliveryFallbackResult{}, nil
	}
	if err != nil || p == nil {
		return DeliveryFallbackResult{ForcePermanent: true}, err
	}
	return DeliveryFallbackResult{Handled: true}, s.deliverFeishuHook(ctx, p)
}

func isFeishuQuotaExhausted(errorCode, certainty string) bool {
	return errorCode == store.FeishuMonthLimit && certainty == "confirmed_failure"
}

var (
	feishuWebhookAddress = regexp.MustCompile(`^https://open\.feishu\.cn/open-apis/bot/v2/hook/[a-zA-Z0-9_-]{8,128}$`)
	ErrWebhookSettings   = errors.New("invalid webhook settings")
	ErrWebhookCode       = errors.New("invalid or expired group confirmation")
)

type FeishuWebhookInput struct {
	WakeBotID *string `json:"wake_bot_id,omitempty"`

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
	h, err := s.store.OwnerFeishuWebhook(ctx, owner, instance, chat, s.now())
	if h.WakeAvailable {
		_, h.WakeAvailable = s.feishuHookSecret(h)
	}
	return h, err
}

func (s *Service) UpdateFeishuWebhook(ctx context.Context, owner, instance, chat string, in FeishuWebhookInput) (store.FeishuWebhook, error) {
	h, err := s.OwnerFeishuWebhook(ctx, owner, instance, chat)
	if err != nil {
		return store.FeishuWebhook{}, err
	}
	if h.Revision != in.Revision {
		return store.FeishuWebhook{}, store.ErrChannelRevision
	}
	old, oldBot := h.SecretRef, h.WakeBotID
	switch in.Action {
	case "save":
		if in.Mode != "webhook" && in.Mode != "auto" && in.Mode != "app" {
			return store.FeishuWebhook{}, ErrWebhookSettings
		}
		h.Mode, h.Topics = in.Mode, in.Topics
		if in.WakeBotID != nil && in.Address == "" && in.Mode != "app" {
			h.WakeBotID = *in.WakeBotID
			if h.WakeBotID != "" && (!h.WakeAvailable || !store.ValidFeishuOpenID(h.WakeBotID)) {
				return store.FeishuWebhook{}, ErrWebhookSettings
			}
		}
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
		if oldBot != "" {
			s.stopPluginProcess(instance)
			oldBot = ""
		}
		code := rand.Text()[:10]
		result, unknown := s.postFeishuHook(ctx, &store.FeishuHookDelivery{Hook: h}, map[string]any{"msg_type": "text", "content": map[string]string{"text": "【AHA 备用测试】请在预期群内核对，确认码 " + code + "（10 分钟内有效）。若群不对，请勿确认。"}})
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
	if oldBot != h.WakeBotID {
		s.stopPluginProcess(instance)
	}
	if old != "" && old != h.SecretRef {
		h.WakeAvailable = false
		// The swap has committed. A detached vault entry cannot roll back
		// the new revision, and resubmitting would replace it a second time.
		h.CleanupFailed = s.secrets == nil || s.secrets.DeleteMany([]string{old}) != nil
		h.Configured = h.SecretRef != ""
		h.AwaitingCode = false
		return h, nil
	}
	return s.OwnerFeishuWebhook(ctx, owner, instance, chat)
}

func (s *Service) deliverFeishuHook(ctx context.Context, p *store.FeishuHookDelivery) error {
	code, unknown := p.Failure, p.Failure == "feishu_webhook_prior_unknown"
	if code == "" {
		code, unknown = s.postFeishuHook(ctx, p, renderHook(p))
	}
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.store.FinishFeishuHook(finish, p, code, unknown, s.now().UTC())
}

// Keep untrusted text out of the structured at tags, including quotes, markup
// and literal @all. A topic ID and message ID identify the exact local anchor.
func renderHook(p *store.FeishuHookDelivery) map[string]any {
	type node = map[string]string
	text := func(value string) node { return node{"tag": "text", "text": value} }
	first := []node{text("【AHA 备用回复】")}
	if p.Attachment {
		if p.Question == nil || p.Question.ThreadID == "" {
			return map[string]any{"msg_type": "image", "content": node{"image_key": p.ImageKeys[0]}}
		}
		// An attachment is a separate lease. Keep its topic anchor,
		// without repeating the answer or notifying the group again.
		first = []node{text("【AHA 备用图片】原话题 " + p.Question.ThreadID + " · 原消息 " + p.Question.ExternalMessageID)}
		return hookPost([][]node{first, {{"tag": "img", "image_key": p.ImageKeys[0]}}})
	}
	seen := map[string]bool{}
	for _, id := range p.MentionIDs {
		if store.ValidFeishuOpenID(id) && !seen[id] {
			first = append(first, node{"tag": "at", "user_id": id})
			seen[id] = true
		}
	}
	q := p.Question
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
	for _, key := range p.ImageKeys {
		lines = append(lines, []node{{"tag": "img", "image_key": key}})
	}
	if q != nil && q.ThreadID != "" {
		lines = append(lines, []node{text("继续请在原话题 @原机器人。")})
	}
	return hookPost(lines)
}

func hookPost(lines [][]map[string]string) map[string]any {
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

func (s *Service) feishuHookSecret(h store.FeishuWebhook) (hookSecret, bool) {
	vault, available := s.secrets.(hookVault)
	if !available {
		return hookSecret{}, false
	}
	raw, ok := vault.FeishuWebhook(h.SecretRef)
	var secret hookSecret
	if !ok || json.Unmarshal([]byte(raw), &secret) != nil || !feishuWebhookAddress.MatchString(secret.Address) || hookDigest(secret.Address) != h.Fingerprint {
		return hookSecret{}, false
	}
	return secret, true
}

// Never return a provider body, URL, transport error or redirect location.
// A custom bot has no idempotency key. Every network outcome is terminal.
func (s *Service) postFeishuHook(ctx context.Context, p *store.FeishuHookDelivery, body map[string]any) (string, bool) {
	h := p.Hook
	secret, ok := s.feishuHookSecret(h)
	if !ok {
		return "feishu_webhook_secret_missing", false
	}
	data := hookBody(body, secret.SigningKey, s.now())
	if len(data) == 0 || len(data) > 20*1024 {
		return "feishu_webhook_too_large", false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		delay, err := s.store.ReserveFeishuHookPostWithClock(ctx, p, s.now)
		// Nothing has been sent. Finish the fenced attempt as a confirmed
		// failure even if the caller can no longer wait.
		switch {
		case errors.Is(err, context.DeadlineExceeded), errors.Is(ctx.Err(), context.DeadlineExceeded):
			return "feishu_webhook_reserve_timeout", false
		case errors.Is(err, context.Canceled), errors.Is(ctx.Err(), context.Canceled):
			return "feishu_webhook_reserve_canceled", false
		case errors.Is(err, store.ErrFeishuHookLeaseExpired):
			return "feishu_webhook_lease_expired", false
		case errors.Is(err, store.ErrChannelRevision):
			return "feishu_webhook_binding_changed", false
		case err != nil:
			return "feishu_webhook_reserve_failed", false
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
