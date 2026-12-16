package channel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

const acmeMonthLimitCode = "acme_monthly_quota_exceeded"

type acmePrimaryOutcome struct {
	messageID string
	requestID string
	errorCode string
	certainty string
	permanent bool
}

// classifyAcmePrimaryResponse models a second same-semantic provider's own
// primary API response classification (kept completely inside the provider).
func classifyAcmePrimaryResponse(resp *http.Response, err error) acmePrimaryOutcome {
	if err != nil {
		return acmePrimaryOutcome{errorCode: "acme_send_ambiguous", certainty: "unknown", permanent: false}
	}
	defer resp.Body.Close()
	reqID := resp.Header.Get("X-Acme-Request-Id")
	if resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500 {
		return acmePrimaryOutcome{requestID: reqID, errorCode: "acme_send_ambiguous", certainty: "unknown", permanent: false}
	}
	var body struct {
		OK        bool   `json:"ok"`
		MessageID string `json:"message_id"`
		Err       string `json:"err"`
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if readErr != nil || len(raw) > 65536 || json.Unmarshal(raw, &body) != nil {
		return acmePrimaryOutcome{requestID: reqID, errorCode: "acme_send_ambiguous", certainty: "unknown", permanent: false}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && body.OK && body.MessageID != "" {
		return acmePrimaryOutcome{messageID: body.MessageID, requestID: reqID}
	}
	switch body.Err {
	case "MONTHLY_QUOTA":
		return acmePrimaryOutcome{requestID: reqID, errorCode: acmeMonthLimitCode, certainty: "confirmed_failure", permanent: true}
	case "BURST_LIMIT":
		return acmePrimaryOutcome{requestID: reqID, errorCode: "acme_rate_limited", certainty: "confirmed_failure", permanent: false}
	case "FORBIDDEN":
		return acmePrimaryOutcome{requestID: reqID, errorCode: "acme_permission_denied", certainty: "confirmed_failure", permanent: true}
	default:
		if resp.StatusCode == http.StatusTooManyRequests {
			return acmePrimaryOutcome{requestID: reqID, errorCode: "acme_rate_limited", certainty: "confirmed_failure", permanent: false}
		}
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return acmePrimaryOutcome{requestID: reqID, errorCode: "acme_rejected", certainty: "confirmed_failure", permanent: true}
		}
		return acmePrimaryOutcome{requestID: reqID, errorCode: "acme_send_ambiguous", certainty: "unknown", permanent: false}
	}
}

func classifyAcmeWebhookResponse(resp *http.Response, err error) (messageID, errorCode string, unknown bool) {
	if err != nil {
		return "", "acme_webhook_unknown", true
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500 {
		return "", "acme_webhook_unknown", true
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "acme_webhook_rejected", false
	}
	var body struct {
		Accepted  bool   `json:"accepted"`
		MessageID string `json:"message_id"`
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if readErr != nil || len(raw) > 65536 || json.Unmarshal(raw, &body) != nil {
		return "", "acme_webhook_unknown", true
	}
	if !body.Accepted || body.MessageID == "" {
		return "", "acme_webhook_rejected", false
	}
	return body.MessageID, "", false
}

// acmeDeliveryProvider is a test-only second same-semantic DeliveryProvider
// wired through the formal channel.New assembly entry without adding any branch
// to Service.ClaimDeliveries or Service.NackDelivery.
type acmeDeliveryProvider struct {
	mu            sync.Mutex
	allowedGroups map[string]string // chat_id -> synthetic webhook endpoint
	quotaLimited  map[string]bool   // instance_id -> quota exhausted flag
	transport     http.RoundTripper
	posts         []string
}

func newAcmeDeliveryProvider(rt http.RoundTripper) *acmeDeliveryProvider {
	return &acmeDeliveryProvider{
		allowedGroups: map[string]string{},
		quotaLimited:  map[string]bool{},
		transport:     rt,
	}
}

func (p *acmeDeliveryProvider) ProviderKey() string { return "acme" }

func (p *acmeDeliveryProvider) allowGroup(chatID, endpoint string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.allowedGroups[chatID] = endpoint
}

func (p *acmeDeliveryProvider) postCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.posts)
}

func (p *acmeDeliveryProvider) lastPost() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.posts) == 0 {
		return ""
	}
	return p.posts[len(p.posts)-1]
}

func (p *acmeDeliveryProvider) TryClaimFallback(ctx context.Context, s *Service, instance domain.ChannelInstance, item domain.ChannelDelivery) (bool, error) {
	p.mu.Lock()
	limited := p.quotaLimited[instance.ID]
	p.mu.Unlock()
	if !limited {
		return false, nil
	}
	return p.deliverFallback(ctx, s, instance, item.ID, item.LeaseID, "")
}

func (p *acmeDeliveryProvider) HandleDeliveryNack(ctx context.Context, s *Service, instance domain.ChannelInstance, id, leaseID, errorCode, certainty, providerRequestID string) (DeliveryFallbackResult, error) {
	if errorCode != acmeMonthLimitCode || certainty != "confirmed_failure" {
		return DeliveryFallbackResult{}, nil
	}
	p.mu.Lock()
	p.quotaLimited[instance.ID] = true
	p.mu.Unlock()
	handled, err := p.deliverFallback(ctx, s, instance, id, leaseID, providerRequestID)
	if err != nil || handled {
		return DeliveryFallbackResult{Handled: handled}, err
	}
	return DeliveryFallbackResult{ForcePermanent: true}, nil
}

func (p *acmeDeliveryProvider) deliverFallback(ctx context.Context, s *Service, instance domain.ChannelInstance, id, leaseID, providerRequestID string) (bool, error) {
	item, err := s.store.ChannelDelivery(ctx, id)
	if err != nil || item.InstanceID != instance.ID {
		return false, err
	}
	conv, err := s.store.ChannelConversation(ctx, item.ConversationID)
	if err != nil {
		return false, err
	}
	groupEndpoint, err := s.store.ChannelEndpoint(ctx, instance.ID, domain.ChannelEndpointGroupDigitalHuman)
	if err != nil {
		return false, err
	}
	// Private chats (assistant_dm) must never be redirected to a group webhook.
	if conv.EndpointID != groupEndpoint.ID {
		return false, nil
	}
	p.mu.Lock()
	hookURL := p.allowedGroups[conv.ExternalChatID]
	p.mu.Unlock()
	if hookURL == "" {
		return false, nil
	}
	// Prior uncertain outcome (or an unfinished prior lease) blocks cross-transport
	// fallback to prevent duplicates. Note: domain.ChannelDeliveryAttempt does not
	// yet expose per-attempt certainty, so this test adapter checks the delivery's
	// recorded OutcomeCertainty and unfinished attempts; full multi-attempt history
	// requires exposing attempt.Certainty across the store/domain boundary.
	priorUnknown := item.OutcomeCertainty == "unknown"
	if !priorUnknown {
		attempts, err := s.store.ChannelDeliveryAttempts(ctx, id)
		if err != nil {
			return false, err
		}
		for _, attempt := range attempts {
			if attempt.LeaseID == leaseID {
				continue
			}
			if attempt.FinishedAt.IsZero() {
				priorUnknown = true
				break
			}
		}
	}
	if priorUnknown {
		return true, s.store.NackChannelDelivery(ctx, instance.ID, id, leaseID, "acme_webhook_prior_unknown", "unknown", 0, true, providerRequestID, s.now().UTC())
	}
	text, _ := item.SemanticPayload["text"].(string)
	if strings.TrimSpace(text) == "" {
		return false, nil
	}
	payload, _ := json.Marshal(map[string]any{"provider": "acme", "chat_id": conv.ExternalChatID, "text": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hookURL, bytes.NewReader(payload))
	if err != nil {
		return true, s.store.NackChannelDelivery(ctx, instance.ID, id, leaseID, "acme_webhook_invalid", "confirmed_failure", 0, true, providerRequestID, s.now().UTC())
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Transport: p.transport}
	resp, doErr := client.Do(req)
	p.mu.Lock()
	p.posts = append(p.posts, string(payload))
	p.mu.Unlock()
	msgID, code, unknown := classifyAcmeWebhookResponse(resp, doErr)
	if code == "" {
		return true, s.store.AckChannelDelivery(ctx, instance.ID, id, leaseID, msgID, providerRequestID, nil, s.now().UTC())
	}
	certainty := "confirmed_failure"
	if unknown {
		certainty = "unknown"
	}
	return true, s.store.NackChannelDelivery(ctx, instance.ID, id, leaseID, code, certainty, 0, true, providerRequestID, s.now().UTC())
}

type scriptedRoundTripper struct {
	mu      sync.Mutex
	handler func(*http.Request) (*http.Response, error)
}

func (s *scriptedRoundTripper) set(fn func(*http.Request) (*http.Response, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handler = fn
}

func (s *scriptedRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	fn := s.handler
	s.mu.Unlock()
	return fn(r)
}

func TestSecondProviderAdapterFullLifecycle(t *testing.T) {
	env := newProviderTestEnv(t)
	installSyntheticPlugin(t, env.pluginsRoot, "acme", "AcmeChat", nil)

	primaryRT := &scriptedRoundTripper{}
	webhookRT := &scriptedRoundTripper{}
	acmeAdapter := newAcmeDeliveryProvider(webhookRT)

	svc := env.newService(Config{
		DeliveryProviders: append(DefaultDeliveryProviders(), acmeAdapter),
	})
	if err := svc.RefreshPlugins(env.ctx); err != nil {
		t.Fatal(err)
	}
	instance, claims := env.readyInstance(t, svc, "acme", "PilotAcme", "acme_app_pilot", "acme_owner_pilot")

	const groupChat = "acme_group_allowed"
	acmeAdapter.allowGroup(groupChat, "https://acme.invalid/hooks/group-allowed")

	// Establish DM and group conversations through real inbound receipts.
	dmEnv := domain.ChannelInboundEnvelope{
		SchemaVersion: 1, RequestID: "dm-1", InstanceID: instance.ID, ExternalEventID: "acme-pilot-dm-1",
		EventType: "message", OccurredAt: env.now, ChatType: "p2p", ExternalChatID: "acme_dm_chat",
		ExternalSenderID: "acme_owner_pilot", ExternalMessageID: "am_in_dm_1", Content: "dm init",
	}
	dmR, _, err := svc.ReceiveInbound(env.ctx, claims, dmEnv)
	if err != nil {
		t.Fatal(err)
	}
	grpEnv := domain.ChannelInboundEnvelope{
		SchemaVersion: 1, RequestID: "grp-1", InstanceID: instance.ID, ExternalEventID: "acme-pilot-grp-1",
		EventType: "message", OccurredAt: env.now, ChatType: "group", ExternalChatID: groupChat,
		ExternalSenderID: "acme_member_1", ExternalMessageID: "am_in_grp_1", Content: "grp init", MentionedBot: true,
	}
	grpR, _, err := svc.ReceiveInbound(env.ctx, claims, grpEnv)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.processInboundBatch(env.ctx); err != nil {
		t.Fatal(err)
	}
	dmStored, _ := env.db.ChannelInboxReceipt(env.ctx, instance.ID, dmR.ID)
	grpStored, _ := env.db.ChannelInboxReceipt(env.ctx, instance.ID, grpR.ID)
	dmConv, _ := env.db.ChannelConversation(env.ctx, dmStored.ConversationID)
	grpConv, _ := env.db.ChannelConversation(env.ctx, grpStored.ConversationID)

	// Wait for host turns to finish and drain initial host deliveries.
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		items, _ := svc.ClaimDeliveries(env.ctx, claims, 20)
		for _, d := range items {
			_ = svc.AckDelivery(env.ctx, claims, d.ID, d.LeaseID, "am_init_"+d.ID, "req_init", nil)
		}
		t1, e1 := env.db.Task(env.ctx, dmConv.HostTaskID)
		t2, e2 := env.db.Task(env.ctx, grpConv.HostTaskID)
		if e1 == nil && e2 == nil && t1.Status == domain.TaskWaitingUser && t2.Status == domain.TaskWaitingUser {
			for range 10 {
				more, _ := svc.ClaimDeliveries(env.ctx, claims, 20)
				if len(more) == 0 {
					break
				}
				for _, d := range more {
					_ = svc.AckDelivery(env.ctx, claims, d.ID, d.LeaseID, "am_init2_"+d.ID, "req_init2", nil)
				}
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Simulate the second provider's plugin sending via its primary HTTP transport
	// and reporting AckDelivery/NackDelivery back to channel.Service.
	deliverViaAcmePlugin := func(d domain.ChannelDelivery) {
		t.Helper()
		req, _ := http.NewRequestWithContext(env.ctx, http.MethodPost, "https://acme.invalid/api/messages", strings.NewReader(d.ID))
		resp, doErr := (&http.Client{Transport: primaryRT}).Do(req)
		out := classifyAcmePrimaryResponse(resp, doErr)
		if out.errorCode == "" {
			if err := svc.AckDelivery(env.ctx, claims, d.ID, d.LeaseID, out.messageID, out.requestID, nil); err != nil {
				t.Fatal(err)
			}
			return
		}
		if err := svc.NackDelivery(env.ctx, claims, d.ID, d.LeaseID, out.errorCode, out.certainty, 0, out.permanent, out.requestID); err != nil {
			t.Fatal(err)
		}
	}

	enqueue := func(convID, key, text string) domain.ChannelDelivery {
		t.Helper()
		if err := env.db.EnqueueChannelControlDelivery(env.ctx, instance.ID, convID, key, "agent_reply", map[string]any{"kind": "agent_reply", "text": text}, env.now); err != nil {
			t.Fatal(err)
		}
		items, err := svc.ClaimDeliveries(env.ctx, claims, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 1 {
			t.Fatalf("expected 1 claimed delivery for %s, got %d", key, len(items))
		}
		return items[0]
	}

	// 1. Normal success + duplicate ACK idempotency + bad lease conflict.
	primaryRT.set(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"X-Acme-Request-Id": []string{"acme-req-ok"}}, Body: io.NopCloser(strings.NewReader(`{"ok":true,"message_id":"am_ok_1"}`))}, nil
	})
	d1 := enqueue(grpConv.ID, "acme-pilot-ok", "normal acme message")
	deliverViaAcmePlugin(d1)
	if err := svc.AckDelivery(env.ctx, claims, d1.ID, d1.LeaseID, "am_ok_1", "acme-req-ok", nil); err != nil {
		t.Fatalf("duplicate ack should succeed: %v", err)
	}
	if err := svc.AckDelivery(env.ctx, claims, d1.ID, "wrong-lease", "am_different", "acme-req-bad", nil); !errors.Is(err, store.ErrChannelRevision) {
		t.Fatalf("conflicting ack expected ErrChannelRevision, got %v", err)
	}

	// 2. Transient failure retries and succeeds without touching webhook.
	primaryRT.set(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 429, Header: http.Header{"X-Acme-Request-Id": []string{"acme-req-temp"}}, Body: io.NopCloser(strings.NewReader(`{"ok":false,"err":"BURST_LIMIT"}`))}, nil
	})
	d2 := enqueue(grpConv.ID, "acme-pilot-temp", "transient acme message")
	deliverViaAcmePlugin(d2)
	if st, _ := env.db.ChannelDelivery(env.ctx, d2.ID); st.State != "pending" || st.Attempts != 1 || acmeAdapter.postCount() != 0 {
		t.Fatalf("transient state=%+v posts=%d", st, acmeAdapter.postCount())
	}
	primaryRT.set(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"X-Acme-Request-Id": []string{"acme-req-temp2"}}, Body: io.NopCloser(strings.NewReader(`{"ok":true,"message_id":"am_temp_ok"}`))}, nil
	})
	reclaimed, err := svc.ClaimDeliveries(env.ctx, claims, 10)
	if err != nil || len(reclaimed) != 1 {
		t.Fatalf("reclaim=%+v err=%v", reclaimed, err)
	}
	deliverViaAcmePlugin(reclaimed[0])

	// 3. Permanent failure dead-letters and unblocks subsequent delivery.
	primaryRT.set(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 403, Header: http.Header{"X-Acme-Request-Id": []string{"acme-req-perm"}}, Body: io.NopCloser(strings.NewReader(`{"ok":false,"err":"FORBIDDEN"}`))}, nil
	})
	d3 := enqueue(grpConv.ID, "acme-pilot-perm", "permanent acme failure")
	deliverViaAcmePlugin(d3)
	if st, _ := env.db.ChannelDelivery(env.ctx, d3.ID); st.State != "dead_letter" || st.LastErrorCode != "acme_permission_denied" || st.OutcomeCertainty != "confirmed_failure" {
		t.Fatalf("permanent state=%+v", st)
	}

	// 4. Unknown outcome (disconnect) never triggers fallback and pins delivery against later quota fallback.
	primaryRT.set(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection reset by peer")
	})
	d4 := enqueue(grpConv.ID, "acme-pilot-unk", "uncertain acme message")
	deliverViaAcmePlugin(d4)
	if st, _ := env.db.ChannelDelivery(env.ctx, d4.ID); st.State != "pending" || st.OutcomeCertainty != "unknown" || acmeAdapter.postCount() != 0 {
		t.Fatalf("unknown state=%+v posts=%d", st, acmeAdapter.postCount())
	}
	// Second attempt hits explicit monthly quota: prior unknown must prevent fallback!
	primaryRT.set(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 429, Header: http.Header{"X-Acme-Request-Id": []string{"acme-req-unk-q"}}, Body: io.NopCloser(strings.NewReader(`{"ok":false,"err":"MONTHLY_QUOTA"}`))}, nil
	})
	reclaimed, err = svc.ClaimDeliveries(env.ctx, claims, 10)
	if err != nil || len(reclaimed) != 1 || reclaimed[0].ID != d4.ID {
		t.Fatalf("reclaim d4=%+v err=%v", reclaimed, err)
	}
	deliverViaAcmePlugin(reclaimed[0])
	if st, _ := env.db.ChannelDelivery(env.ctx, d4.ID); st.State != "dead_letter" || st.OutcomeCertainty != "unknown" || st.LastErrorCode != "acme_webhook_prior_unknown" || acmeAdapter.postCount() != 0 {
		t.Fatalf("prior unknown must block fallback: state=%+v posts=%d", st, acmeAdapter.postCount())
	}

	// Reset acme quota flag before testing DM prohibition and group fallback cleanly.
	acmeAdapter.mu.Lock()
	acmeAdapter.quotaLimited[instance.ID] = false
	acmeAdapter.mu.Unlock()

	// 5. Monthly quota on private chat (DM): strictly forbidden from falling back to group webhook; forced dead_letter.
	dDM := enqueue(dmConv.ID, "acme-pilot-dm-quota", "private acme dm secret")
	// Even if a caller passes permanent=false with acmeMonthLimitCode, the adapter enforces ForcePermanent=true.
	if err := svc.NackDelivery(env.ctx, claims, dDM.ID, dDM.LeaseID, acmeMonthLimitCode, "confirmed_failure", 0, false, "acme-req-dm-q"); err != nil {
		t.Fatal(err)
	}
	if st, _ := env.db.ChannelDelivery(env.ctx, dDM.ID); st.State != "dead_letter" || st.LastErrorCode != acmeMonthLimitCode || st.OutcomeCertainty != "confirmed_failure" || acmeAdapter.postCount() != 0 {
		t.Fatalf("DM quota must not redirect to group webhook: state=%+v posts=%d", st, acmeAdapter.postCount())
	}

	// Reset quota flag so the first group quota hit enters via HandleDeliveryNack.
	acmeAdapter.mu.Lock()
	acmeAdapter.quotaLimited[instance.ID] = false
	acmeAdapter.mu.Unlock()

	// 6. Monthly quota on allowed group: NACK falls back to acme webhook and delivers.
	webhookRT.set(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"accepted":true,"message_id":"am_hook_1"}`))}, nil
	})
	dGrpQuota := enqueue(grpConv.ID, "acme-pilot-grp-quota", "group fallback via acme adapter")
	deliverViaAcmePlugin(dGrpQuota)
	if st, _ := env.db.ChannelDelivery(env.ctx, dGrpQuota.ID); st.State != "delivered" || st.OutcomeCertainty != "provider_accepted" || st.ProviderMessageID != "am_hook_1" || acmeAdapter.postCount() != 1 || !strings.Contains(acmeAdapter.lastPost(), "group fallback via acme adapter") || strings.Contains(acmeAdapter.lastPost(), "private acme dm secret") {
		t.Fatalf("acme group fallback failed: state=%+v posts=%d last=%s", st, acmeAdapter.postCount(), acmeAdapter.lastPost())
	}

	// 7. Subsequent eligible group message during active quota window routes directly in ClaimDeliveries.
	webhookRT.set(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"accepted":true,"message_id":"am_hook_2"}`))}, nil
	})
	if err := env.db.EnqueueChannelControlDelivery(env.ctx, instance.ID, grpConv.ID, "acme-pilot-grp-direct", "agent_reply", map[string]any{"kind": "agent_reply", "text": "direct claim fallback"}, env.now); err != nil {
		t.Fatal(err)
	}
	claimed, err := svc.ClaimDeliveries(env.ctx, claims, 10)
	if err != nil || len(claimed) != 0 {
		t.Fatalf("expected direct claim fallback, got claimed=%+v err=%v", claimed, err)
	}
	if acmeAdapter.postCount() != 2 || !strings.Contains(acmeAdapter.lastPost(), "direct claim fallback") {
		t.Fatalf("direct claim fallback post missing: count=%d last=%s", acmeAdapter.postCount(), acmeAdapter.lastPost())
	}

	// 8. Webhook unknown (503) and permanent rejection (400) record exact certainty on dead_letter.
	webhookRT.set(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(`gateway error`))}, nil
	})
	if err := env.db.EnqueueChannelControlDelivery(env.ctx, instance.ID, grpConv.ID, "acme-pilot-hook-unk", "agent_reply", map[string]any{"kind": "agent_reply", "text": "hook unknown"}, env.now); err != nil {
		t.Fatal(err)
	}
	if items, err := svc.ClaimDeliveries(env.ctx, claims, 10); err != nil || len(items) != 0 {
		t.Fatalf("hook unknown claim=%+v err=%v", items, err)
	}
	all, _ := env.db.ChannelDeliveries(env.ctx, instance.ID, 50)
	var hookUnk domain.ChannelDelivery
	for _, item := range all {
		if item.SemanticPayload["text"] == "hook unknown" {
			hookUnk = item
		}
	}
	if hookUnk.State != "dead_letter" || hookUnk.OutcomeCertainty != "unknown" || hookUnk.LastErrorCode != "acme_webhook_unknown" {
		t.Fatalf("hook unknown delivery=%+v", hookUnk)
	}

	webhookRT.set(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(`{"accepted":false}`))}, nil
	})
	if err := env.db.EnqueueChannelControlDelivery(env.ctx, instance.ID, grpConv.ID, "acme-pilot-hook-rej", "agent_reply", map[string]any{"kind": "agent_reply", "text": "hook rejected"}, env.now); err != nil {
		t.Fatal(err)
	}
	if items, err := svc.ClaimDeliveries(env.ctx, claims, 10); err != nil || len(items) != 0 {
		t.Fatalf("hook rejected claim=%+v err=%v", items, err)
	}
	all, _ = env.db.ChannelDeliveries(env.ctx, instance.ID, 50)
	var hookRej domain.ChannelDelivery
	for _, item := range all {
		if item.SemanticPayload["text"] == "hook rejected" {
			hookRej = item
		}
	}
	if hookRej.State != "dead_letter" || hookRej.OutcomeCertainty != "confirmed_failure" || hookRej.LastErrorCode != "acme_webhook_rejected" {
		t.Fatalf("hook rejected delivery=%+v", hookRej)
	}
}

func TestCrossProviderIsolationAndNoLeak(t *testing.T) {
	env := newProviderTestEnv(t)
	installSyntheticPlugin(t, env.pluginsRoot, "feishu", "飞书", nil)
	installSyntheticPlugin(t, env.pluginsRoot, "acme", "AcmeChat", nil)
	installSyntheticPlugin(t, env.pluginsRoot, "plain", "PlainChat", nil)

	feishuHookRT := &recordedHookTransport{}
	acmeHookRT := &scriptedRoundTripper{}
	acmeHookRT.set(func(*http.Request) (*http.Response, error) {
		t.Error("unexpected acme webhook call during cross-provider isolation test")
		return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	acmeAdapter := newAcmeDeliveryProvider(acmeHookRT)

	svc := env.newService(Config{
		FeishuWebhookTransport: feishuHookRT,
		DeliveryProviders:      append(DefaultDeliveryProviders(), acmeAdapter),
	})
	if err := svc.RefreshPlugins(env.ctx); err != nil {
		t.Fatal(err)
	}

	setupGroup := func(pluginID, name, appID, ownerExt, chatID string) (domain.ChannelInstance, RuntimeClaims, domain.ChannelConversation) {
		t.Helper()
		inst, claims := env.readyInstance(t, svc, pluginID, name, appID, ownerExt)
		grpEnv := domain.ChannelInboundEnvelope{
			SchemaVersion: 1, RequestID: "iso-" + pluginID, InstanceID: inst.ID, ExternalEventID: "iso-ev-" + pluginID,
			EventType: "message", OccurredAt: env.now, ChatType: "group", ExternalChatID: chatID,
			ExternalSenderID: "u_" + pluginID, ExternalMessageID: "m_" + pluginID, SenderType: "user",
			Content: "iso hi", MentionedBot: true,
		}
		r, _, err := svc.ReceiveInbound(env.ctx, claims, grpEnv)
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.processInboundBatch(env.ctx); err != nil {
			t.Fatal(err)
		}
		storedR, _ := env.db.ChannelInboxReceipt(env.ctx, inst.ID, r.ID)
		conv, _ := env.db.ChannelConversation(env.ctx, storedR.ConversationID)
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
			items, _ := svc.ClaimDeliveries(env.ctx, claims, 20)
			for _, d := range items {
				_ = svc.AckDelivery(env.ctx, claims, d.ID, d.LeaseID, "init_"+d.ID, "req", nil)
			}
			tk, err := env.db.Task(env.ctx, conv.HostTaskID)
			if err == nil && tk.Status == domain.TaskWaitingUser {
				for range 10 {
					more, _ := svc.ClaimDeliveries(env.ctx, claims, 20)
					if len(more) == 0 {
						break
					}
					for _, d := range more {
						_ = svc.AckDelivery(env.ctx, claims, d.ID, d.LeaseID, "init2_"+d.ID, "req2", nil)
					}
				}
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		return inst, claims, conv
	}

	feishuInst, feishuClaims, feishuConv := setupGroup("feishu", "IsoFeishu", "cli_iso_f", "ou_iso_f", "oc_iso_f")
	acmeInst, acmeClaims, acmeConv := setupGroup("acme", "IsoAcme", "app_iso_a", "u_iso_owner_a", "acme_iso_g")
	plainInst, plainClaims, plainConv := setupGroup("plain", "IsoPlain", "app_iso_p", "u_iso_owner_p", "plain_iso_g")

	enqueueAndNack := func(inst domain.ChannelInstance, claims RuntimeClaims, conv domain.ChannelConversation, key, errCode string) domain.ChannelDelivery {
		t.Helper()
		if err := env.db.EnqueueChannelControlDelivery(env.ctx, inst.ID, conv.ID, key, "agent_reply", map[string]any{"kind": "agent_reply", "text": "iso"}, env.now); err != nil {
			t.Fatal(err)
		}
		items, err := svc.ClaimDeliveries(env.ctx, claims, 10)
		if err != nil || len(items) != 1 {
			t.Fatalf("%s claim=%+v err=%v", key, items, err)
		}
		if err := svc.NackDelivery(env.ctx, claims, items[0].ID, items[0].LeaseID, errCode, "confirmed_failure", 0, false, "req-iso"); err != nil {
			t.Fatal(err)
		}
		got, _ := env.db.ChannelDelivery(env.ctx, items[0].ID)
		return got
	}

	// 1. Post-change fix: acme reporting Feishu's quota code with permanent=false
	// must NOT leak into Feishu's adapter or get forced to dead_letter.
	if got := enqueueAndNack(acmeInst, acmeClaims, acmeConv, "acme-feishu-code", store.FeishuMonthLimit); got.State != "pending" {
		t.Fatalf("acme leaked into feishu quota rule: state=%s", got.State)
	}
	// 2. Feishu reporting acme's quota code must NOT leak into acme's adapter.
	if got := enqueueAndNack(feishuInst, feishuClaims, feishuConv, "feishu-acme-code", acmeMonthLimitCode); got.State != "pending" {
		t.Fatalf("feishu leaked into acme quota rule: state=%s", got.State)
	}
	// 3. Unregistered provider ('plain') reporting either vendor's quota code stays pending.
	if got := enqueueAndNack(plainInst, plainClaims, plainConv, "plain-feishu-code", store.FeishuMonthLimit); got.State != "pending" {
		t.Fatalf("plain leaked into feishu quota rule: state=%s", got.State)
	}
	if feishuHookRT.postCount() != 0 || acmeAdapter.postCount() != 0 {
		t.Fatalf("unexpected fallback posts: feishu=%d acme=%d", feishuHookRT.postCount(), acmeAdapter.postCount())
	}
}

func TestMissingAdapterWiringControl(t *testing.T) {
	run := func(t *testing.T, disableAdapters bool) (domain.ChannelDelivery, int) {
		t.Helper()
		env := newProviderTestEnv(t)
		installSyntheticPlugin(t, env.pluginsRoot, "feishu", "飞书", nil)
		hookRT := &recordedHookTransport{}
		cfg := Config{FeishuWebhookTransport: hookRT}
		if disableAdapters {
			cfg.DeliveryProviders = []DeliveryProvider{}
		}
		svc := env.newService(cfg)
		if err := svc.RefreshPlugins(env.ctx); err != nil {
			t.Fatal(err)
		}
		instance, claims := env.readyInstance(t, svc, "feishu", "WiringFeishu", "cli_wiring", "ou_owner_wiring")
		const chat = "oc_wiring_group"
		syncTestFeishuGroups(t, svc, claims, chat)
		h, err := svc.UpdateFeishuWebhook(env.ctx, env.owner.ID, instance.ID, chat, FeishuWebhookInput{
			Action: "save", Mode: "auto", Topics: true, Address: "https://open.feishu.cn/open-apis/bot/v2/hook/wiring-group-key",
		})
		if err != nil {
			t.Fatal(err)
		}
		h.Verified = true
		if err := env.db.SaveFeishuWebhook(env.ctx, env.owner.ID, &h, false); err != nil {
			t.Fatal(err)
		}
		grpEnv := domain.ChannelInboundEnvelope{
			SchemaVersion: 1, RequestID: "w-grp", InstanceID: instance.ID, ExternalEventID: "w-ev",
			EventType: "message", OccurredAt: env.now, ChatType: "group", ExternalChatID: chat,
			ExternalSenderID: "ou_w_member", ExternalMessageID: "om_w_1", SenderType: "user",
			Content: "wiring question", MentionedBot: true,
		}
		r, _, err := svc.ReceiveInbound(env.ctx, claims, grpEnv)
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.processInboundBatch(env.ctx); err != nil {
			t.Fatal(err)
		}
		storedR, _ := env.db.ChannelInboxReceipt(env.ctx, instance.ID, r.ID)
		grpConv, _ := env.db.ChannelConversation(env.ctx, storedR.ConversationID)
		workTask, err := env.app.CreateTask(env.ctx, app.CreateTaskInput{
			ProjectID: env.workProject.ID, WorkspaceID: env.workWorkspace.ID,
			Title: "Wiring Work", Request: "Wiring Work", Isolation: "inplace", Backend: "stub",
			ModelSource: "provider", ModelID: "model-stub", WireModel: "stub",
			Filesystem: "workspace-write", Approval: "never", CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "inherit",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.BindTaskChannelRoute(env.ctx, env.owner.ID, workTask.ID, grpConv.ID, BindTaskChannelOptions{SharedContextAcknowledged: true}); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
			items, _ := svc.ClaimDeliveries(env.ctx, claims, 20)
			for _, d := range items {
				_ = svc.AckDelivery(env.ctx, claims, d.ID, d.LeaseID, "om_w_init_"+d.ID, "req_w_init", nil)
			}
			tk, err := env.db.Task(env.ctx, grpConv.HostTaskID)
			if err == nil && tk.Status == domain.TaskWaitingUser {
				for range 10 {
					more, _ := svc.ClaimDeliveries(env.ctx, claims, 20)
					if len(more) == 0 {
						break
					}
					for _, d := range more {
						_ = svc.AckDelivery(env.ctx, claims, d.ID, d.LeaseID, "om_w_init2_"+d.ID, "req_w_init2", nil)
					}
				}
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		env.now = env.now.Add(2 * time.Second)
		d, _, _, err := env.db.EnqueueTaskChannelOutreachTo(env.ctx, store.TaskChannelOutreachRequest{
			TaskID: workTask.ID, TurnID: "turn-w", RequestID: "req-w-quota", Message: "wiring fallback text",
			Purpose: "update", ConversationID: grpConv.ID, At: env.now,
		})
		if err != nil {
			t.Fatal(err)
		}
		items, err := svc.ClaimDeliveries(env.ctx, claims, 10)
		if err != nil || len(items) != 1 || items[0].ID != d.ID {
			t.Fatalf("claim=%+v err=%v", items, err)
		}
		if err := svc.NackDelivery(env.ctx, claims, d.ID, items[0].LeaseID, store.FeishuMonthLimit, "confirmed_failure", 0, false, "req-w-q"); err != nil {
			t.Fatal(err)
		}
		got, _ := env.db.ChannelDelivery(env.ctx, d.ID)
		return got, hookRT.postCount()
	}

	wired, wiredPosts := run(t, false)
	if wired.State != "delivered" || wiredPosts != 1 {
		t.Fatalf("default wiring should deliver via feishu adapter: state=%s posts=%d", wired.State, wiredPosts)
	}
	unwired, unwiredPosts := run(t, true)
	if unwired.State != "pending" || unwiredPosts != 0 {
		t.Fatalf("missing adapter wiring must not secretly run feishu fallback: state=%s posts=%d", unwired.State, unwiredPosts)
	}
}

func TestClassifyFeishuWebhookResponse(t *testing.T) {
	t.Parallel()
	resp := func(status int, body string) *http.Response {
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
	}
	cases := []struct {
		name    string
		resp    *http.Response
		err     error
		code    string
		unknown bool
	}{
		{"ok_code_0", resp(200, `{"code":0}`), nil, "", false},
		{"ok_legacy_0", resp(200, `{"StatusCode":0}`), nil, "", false},
		{"redirect", resp(302, ``), nil, "feishu_webhook_redirect", false},
		{"http_429", resp(429, ``), nil, "feishu_webhook_rate_limited", false},
		{"biz_11232", resp(200, `{"code":11232}`), nil, "feishu_webhook_rate_limited", false},
		{"http_400", resp(400, `{"code":0}`), nil, "feishu_webhook_rejected", false},
		{"biz_nonzero", resp(200, `{"code":19021}`), nil, "feishu_webhook_rejected", false},
		{"legacy_nonzero", resp(200, `{"code":0,"StatusCode":1}`), nil, "feishu_webhook_rejected", false},
		{"http_408", resp(408, `{"code":0}`), nil, "feishu_webhook_unknown", true},
		{"http_503", resp(503, `{"code":0}`), nil, "feishu_webhook_unknown", true},
		{"transport_err", nil, errors.New("connection reset"), "feishu_webhook_unknown", true},
		{"empty_json", resp(200, `{}`), nil, "feishu_webhook_unknown", true},
		{"broken_json", resp(200, `broken`), nil, "feishu_webhook_unknown", true},
		{"oversize_body", resp(200, strings.Repeat("a", 65537)), nil, "feishu_webhook_unknown", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, unknown := classifyFeishuWebhookResponse(tc.resp, tc.err)
			if code != tc.code || unknown != tc.unknown {
				t.Fatalf("got=(%q,%v) want=(%q,%v)", code, unknown, tc.code, tc.unknown)
			}
		})
	}
}
