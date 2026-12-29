package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	channeltypes "github.com/larksuite/oapi-sdk-go/v3/channel/types"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkevent "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	"github.com/larksuite/oapi-sdk-go/v3/scene/registration"
	larkapplication "github.com/larksuite/oapi-sdk-go/v3/service/application/v6"
	larkapplicationv7 "github.com/larksuite/oapi-sdk-go/v3/service/application/v7"
	larkcontact "github.com/larksuite/oapi-sdk-go/v3/service/contact/v3"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"
)

type bootstrap struct {
	Schema                string   `json:"schema"`
	Protocol              string   `json:"protocol"`
	RuntimeBaseURL        string   `json:"runtime_base_url"`
	PluginID              string   `json:"plugin_id"`
	ProviderKey           string   `json:"provider_key"`
	InstanceID            string   `json:"instance_id"`
	Capability            string   `json:"capability"`
	AppID                 string   `json:"app_id"`
	AppSecret             string   `json:"app_secret"`
	TenantBrand           string   `json:"tenant_brand"`
	ProviderTenantID      string   `json:"provider_tenant_id,omitempty"`
	BotOpenID             string   `json:"bot_open_id,omitempty"`
	Registration          bool     `json:"registration"`
	GroupMessageAllowlist []string `json:"group_message_allowlist,omitempty"`

	FeishuBotMentionProof bool              `json:"feishu_bot_mention_proof,omitempty"`
	GroupWakeOwners       map[string]string `json:"group_wake_owners,omitempty"`
	GroupWakeBots         map[string]string `json:"group_wake_bots,omitempty"`
}

type runtimeClient struct {
	baseURL, instanceID, token string
	http                       *http.Client
	groupTopics                bool
}

type command struct {
	ID             string         `json:"id"`
	Kind           string         `json:"kind"`
	IdempotencyKey string         `json:"idempotency_key"`
	Payload        map[string]any `json:"payload"`
	LeaseID        string         `json:"lease_id"`
	Attempts       int            `json:"attempts"`
	CreatedAt      time.Time      `json:"created_at"`
}

type delivery struct {
	ID                string            `json:"id"`
	IdempotencyKey    string            `json:"idempotency_key"`
	SemanticPayload   map[string]any    `json:"semantic_payload"`
	Target            map[string]string `json:"target"`
	LeaseID           string            `json:"lease_id"`
	Attempts          int               `json:"attempts"`
	FirstAttemptAt    time.Time         `json:"first_attempt_at"`
	OutcomeCertainty  string            `json:"outcome_certainty"`
	providerThreadAck bool
}

type secretMessage struct {
	Schema        string `json:"schema"`
	Type          string `json:"type"`
	InstanceID    string `json:"instance_id"`
	OnboardingID  string `json:"onboarding_id"`
	CommandID     string `json:"command_id"`
	LeaseID       string `json:"lease_id"`
	URL           string `json:"url,omitempty"`
	ExpireIn      int    `json:"expire_in,omitempty"`
	AppID         string `json:"app_id,omitempty"`
	AppSecret     string `json:"app_secret,omitempty"`
	ScannerOpenID string `json:"scanner_open_id,omitempty"`
	TenantBrand   string `json:"tenant_brand,omitempty"`
}

var secretOutput sync.Mutex
var displayNameCache sync.Map

const applicationPublishTimeout = 15 * time.Second

type cachedDisplayName struct {
	value     string
	expiresAt time.Time
}

type menuConfigFailure struct {
	stage       string
	code        int
	message     string
	field       string
	description string
}

func rejectedMenuConfig(stage string, providerError larkcore.CodeError) menuConfigFailure {
	failure := menuConfigFailure{stage: stage, code: providerError.Code, message: safeProviderDetail(providerError.Msg)}
	if providerError.Err != nil && len(providerError.Err.FieldViolations) > 0 && providerError.Err.FieldViolations[0] != nil {
		failure.field = safeProviderDetail(providerError.Err.FieldViolations[0].Field)
		failure.description = safeProviderDetail(providerError.Err.FieldViolations[0].Description)
	}
	return failure
}

func safeProviderDetail(value string) string {
	value = strings.Map(func(character rune) rune {
		if character < 32 || character == 127 {
			return -1
		}
		return character
	}, strings.TrimSpace(value))
	if len([]rune(value)) > 160 {
		value = string([]rune(value)[:160])
	}
	return value
}

func menuConfigurationFailureResult(err error) map[string]any {
	var failure menuConfigFailure
	if !errors.As(err, &failure) {
		return map[string]any{"stage": "unknown"}
	}
	result := map[string]any{"stage": failure.stage, "code": failure.code}
	if failure.message != "" {
		result["message"] = failure.message
	}
	if failure.field != "" {
		result["field"] = failure.field
	}
	if failure.description != "" {
		result["description"] = failure.description
	}
	return result
}

func (e menuConfigFailure) Error() string {
	return e.errorCode()
}

func (e menuConfigFailure) errorCode() string {
	if e.stage == "confirmation_required" {
		return "menu_confirmation_required"
	}
	if e.code != 0 {
		return fmt.Sprintf("menu_%s_rejected_%d", e.stage, e.code)
	}
	return "menu_" + e.stage + "_transport_failed"
}

func menuConfigurationErrorCode(err error) string {
	var failure menuConfigFailure
	if errors.As(err, &failure) {
		return failure.errorCode()
	}
	return "menu_configuration_failed"
}

type applicationPublishFailure struct {
	code    int
	message string
}

func rejectedApplicationPublish(providerError larkcore.CodeError) applicationPublishFailure {
	return applicationPublishFailure{code: providerError.Code, message: safeProviderDetail(providerError.Msg)}
}

func applicationPublishFailureResult(err error) map[string]any {
	var failure applicationPublishFailure
	if !errors.As(err, &failure) {
		return map[string]any{"stage": "publish"}
	}
	result := map[string]any{"stage": "publish", "code": failure.code}
	if failure.message != "" {
		result["message"] = failure.message
	}
	return result
}

func applicationPublishErrorCode(err error) string {
	var failure applicationPublishFailure
	if errors.As(err, &failure) && failure.code != 0 {
		return fmt.Sprintf("registration_publish_rejected_%d", failure.code)
	}
	return "registration_publish_failed"
}

func (e applicationPublishFailure) Error() string {
	return applicationPublishErrorCode(e)
}

func main() {
	if len(os.Args) != 2 || os.Args[1] != "--channel-runtime" {
		fmt.Fprintln(os.Stderr, "this binary is managed by AHA2")
		os.Exit(2)
	}
	var boot bootstrap
	if err := json.NewDecoder(os.Stdin).Decode(&boot); err != nil || boot.Schema != "channel-secret/v1" || boot.Protocol != "channel-runtime/v1" || boot.RuntimeBaseURL == "" || boot.InstanceID == "" || boot.Capability == "" {
		fmt.Fprintln(os.Stderr, "invalid AHA2 channel bootstrap")
		os.Exit(2)
	}
	client := &runtimeClient{baseURL: strings.TrimRight(boot.RuntimeBaseURL, "/"), instanceID: boot.InstanceID, token: boot.Capability, http: &http.Client{Timeout: 35 * time.Second}}
	ctx := context.Background()
	if err := client.handshake(ctx, boot); err != nil {
		fmt.Fprintln(os.Stderr, "AHA2 channel handshake failed")
		os.Exit(1)
	}
	if registrationOnly(boot) {
		if err := registrationLoop(ctx, client); err != nil {
			fmt.Fprintln(os.Stderr, "Feishu registration failed")
			os.Exit(1)
		}
		return
	}
	if err := runChannel(ctx, client, boot); err != nil {
		_ = client.health(context.Background(), "degraded", "channel_runtime_stopped")
		fmt.Fprintln(os.Stderr, "Feishu channel runtime stopped")
		os.Exit(1)
	}
}

func registrationOnly(boot bootstrap) bool {
	return boot.AppID == "" || boot.AppSecret == ""
}

func (c *runtimeClient) request(ctx context.Context, method, path string, body, output any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return c.requestJSON(ctx, method, path, raw, output)
}

func (c *runtimeClient) requestJSON(ctx context.Context, method, path string, raw []byte, output any) error {
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-AHA-Channel-Protocol", "1")
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		status := runtimeStatusError(response.StatusCode)
		if retryAfter := runtimeRetryAfter(response.Header.Get("Retry-After"), time.Now()); retryAfter > 0 {
			return runtimeRetryHint{status: status, delay: retryAfter}
		}
		return status
	}
	if output != nil {
		return json.NewDecoder(response.Body).Decode(output)
	}
	return nil
}

func (c *runtimeClient) handshake(ctx context.Context, boot bootstrap) error {
	var result struct {
		GroupTopics bool `json:"group_topics"`
	}
	err := c.request(ctx, http.MethodPost, "/api/channel-runtime/v1/handshake", map[string]any{"schema_version": 1, "instance_id": c.instanceID, "plugin_id": boot.PluginID, "supported_protocols": []string{"channel-runtime/v1"}, "boot_id": fmt.Sprint(time.Now().UnixNano())}, &result)
	c.groupTopics = result.GroupTopics
	return err
}

func (c *runtimeClient) claimCommands(ctx context.Context) ([]command, error) {
	var result struct {
		Commands []command `json:"commands"`
	}
	err := c.request(ctx, http.MethodPost, "/api/channel-runtime/v1/instances/"+c.instanceID+"/commands:claim", map[string]any{"schema_version": 1, "limit": 1}, &result)
	return result.Commands, err
}

func (c *runtimeClient) progress(ctx context.Context, command command, progress map[string]any) error {
	return c.request(ctx, http.MethodPost, "/api/channel-runtime/v1/commands/"+command.ID+"/progress", map[string]any{"schema_version": 1, "lease_id": command.LeaseID, "progress": progress}, &map[string]any{})
}

func (c *runtimeClient) complete(ctx context.Context, command command, success bool, result map[string]any, code string) error {
	return c.request(ctx, http.MethodPost, "/api/channel-runtime/v1/commands/"+command.ID+"/complete", map[string]any{"schema_version": 1, "lease_id": command.LeaseID, "success": success, "result": result, "error_code": code}, &map[string]any{})
}

func registrationLoop(ctx context.Context, client *runtimeClient) error {
	var backoff runtimePollBackoff
	for ctx.Err() == nil {
		commands, err := client.claimCommands(ctx)
		delay := backoff.next(err, time.Second)
		if err != nil {
			waitRuntime(ctx, delay)
			continue
		}
		for _, item := range commands {
			if item.Kind != "register_app" {
				_ = client.complete(ctx, item, false, map[string]any{}, "unsupported_command")
				continue
			}
			return registerApp(ctx, client, item)
		}
		waitRuntime(ctx, delay)
	}
	return ctx.Err()
}

func registerApp(ctx context.Context, client *runtimeClient, item command) error {
	onboardingID := stringValue(item.Payload, "onboarding_id")
	options := registrationOptions(item)
	if !options.CreateOnly && options.AppID == "" {
		_ = client.complete(ctx, item, false, map[string]any{}, "reauthorization_app_missing")
		return errors.New("reauthorization app is required")
	}
	options.OnQRCode = func(info *registration.QRCodeInfo) {
		emitSecret(secretMessage{Schema: "channel-secret/v1", Type: "verification_url", InstanceID: client.instanceID, OnboardingID: onboardingID, CommandID: item.ID, LeaseID: item.LeaseID, URL: info.URL, ExpireIn: info.ExpireIn})
	}
	options.OnStatusChange = func(info *registration.StatusChangeInfo) {
		_ = client.progress(context.Background(), item, map[string]any{"status": info.Status, "interval": info.Interval})
	}
	result, err := registration.RegisterApp(ctx, options)
	if err != nil {
		_ = client.complete(context.Background(), item, false, map[string]any{}, registrationErrorCode(err))
		return err
	}
	if result.UserInfo == nil || result.UserInfo.OpenID == "" {
		err := errors.New("registration result omitted scanner identity")
		_ = client.complete(context.Background(), item, false, map[string]any{}, "scanner_identity_missing")
		return err
	}
	if !options.CreateOnly {
		if strings.TrimSpace(result.ClientID) == "" || result.ClientID != options.AppID {
			err := errors.New("registration result app mismatch")
			_ = client.complete(context.Background(), item, false, map[string]any{}, "reauthorization_app_mismatch")
			return err
		}
		_ = client.progress(context.Background(), item, map[string]any{"status": "publishing", "interval": 0})
		publishCtx, cancel := context.WithTimeout(ctx, applicationPublishTimeout)
		publishClient := lark.NewClient(result.ClientID, result.ClientSecret)
		publishErr := publishFeishuApplication(publishCtx, publishClient, result.ClientID)
		cancel()
		if publishErr != nil {
			_ = client.complete(context.Background(), item, false, applicationPublishFailureResult(publishErr), applicationPublishErrorCode(publishErr))
			return publishErr
		}
	}
	emitSecret(secretMessage{Schema: "channel-secret/v1", Type: "registration_result", InstanceID: client.instanceID, OnboardingID: onboardingID, CommandID: item.ID, LeaseID: item.LeaseID, AppID: result.ClientID, AppSecret: result.ClientSecret, ScannerOpenID: result.UserInfo.OpenID, TenantBrand: result.UserInfo.TenantBrand})
	return nil
}

func registrationOptions(item command) *registration.Options {
	tenantScopes := registrationTenantScopes()
	if configured, present := stringValues(item.Payload, "tenant_scopes"); present {
		tenantScopes = configured
	}
	if !boolValue(item.Payload, "create_only") && len(tenantScopes) == 0 {
		// The registration API requires a non-empty additive payload. This scope
		// is already part of every AHA channel app, so re-submitting it keeps the
		// authorization a no-op while still allowing the scan-and-publish flow.
		tenantScopes = []string{"im:message:readonly"}
	}
	options := &registration.Options{
		CreateOnly: boolValue(item.Payload, "create_only"),
		AppID:      stringValue(item.Payload, "app_id"),
		Addons:     &registration.AppAddons{Scopes: registration.AppAddonsScopes{Tenant: tenantScopes}},
	}
	if options.CreateOnly {
		preset := false
		options.AppPreset = &registration.AppPreset{Name: stringValue(item.Payload, "app_name"), Desc: "AHA2 channel assistant"}
		options.Addons.Preset = &preset
		options.Addons.Events = registration.AppAddonsEvents{Items: registration.AppAddonsEventItems{Tenant: []string{"im.message.receive_v1", "application.bot.menu_v6"}}}
		options.Addons.Callbacks = registration.AppAddonsCallbacks{Items: []string{"card.action.trigger"}}
	}
	return options
}

func registrationTenantScopes() []string {
	return []string{
		"im:message.p2p_msg:readonly", "im:message.group_at_msg:readonly", "im:message.group_at_msg.include_bot:readonly", "im:message:send_as_bot",
		"application:bot.basic_info:read", "im:message.reactions:write_only",
		"im:chat:readonly", "contact:user.base:readonly", "cardkit:card:write", "application:application:patch", "im:resource", "im:message:readonly",
		"wiki:node:read", "docx:document:readonly",
	}
}

func stringValues(values map[string]any, key string) ([]string, bool) {
	raw, present := values[key]
	if !present {
		return nil, false
	}
	result := []string{}
	switch typed := raw.(type) {
	case []any:
		for _, item := range typed {
			if value := strings.TrimSpace(fmt.Sprint(item)); value != "" && value != "<nil>" {
				result = append(result, value)
			}
		}
	case []string:
		for _, item := range typed {
			if value := strings.TrimSpace(item); value != "" {
				result = append(result, value)
			}
		}
	}
	return result, true
}

func registrationErrorCode(err error) string {
	var registerErr *registration.RegisterAppError
	if errors.As(err, &registerErr) && registerErr.Code != "" {
		return registerErr.Code
	}
	return "registration_failed"
}

func emitSecret(message secretMessage) {
	secretOutput.Lock()
	defer secretOutput.Unlock()
	_ = json.NewEncoder(os.Stdout).Encode(message)
}

const (
	channelHeartbeatInterval = 30 * time.Second
	channelHealthTimeout     = 5 * time.Second
)

type channelLifecycle interface {
	OnReady(func())
	OnReconnecting(func())
	OnReconnected(func())
}

// channelHealthState is the latest lifecycle state plus the most recent
// inbound observation. Lifecycle callbacks only update it; the reporter sends
// it asynchronously so a slow AHA runtime can never block SDK reconnects.
type channelHealthState struct {
	mu                       sync.Mutex
	status                   string
	errorCode                string
	botOpenID, botName       string
	lastInboundAt            time.Time
	lastNonMentionBotTopicAt time.Time
}

func (s *channelHealthState) set(status, errorCode string) {
	s.mu.Lock()
	s.status, s.errorCode = status, errorCode
	s.mu.Unlock()
}

func (s *channelHealthState) inbound() {
	s.mu.Lock()
	s.lastInboundAt = time.Now().UTC()
	s.mu.Unlock()
}

func (s *channelHealthState) observeNonMentionBotTopic() {
	s.mu.Lock()
	s.lastNonMentionBotTopicAt = time.Now().UTC()
	s.mu.Unlock()
}

func (s *channelHealthState) snapshot() (string, string, map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	metadata := map[string]string{}
	if s.botOpenID != "" {
		metadata["bot_open_id"], metadata["bot_display_name"] = s.botOpenID, s.botName
	}
	if !s.lastInboundAt.IsZero() {
		metadata["last_inbound_at"] = s.lastInboundAt.Format(time.RFC3339Nano)
	}
	if !s.lastNonMentionBotTopicAt.IsZero() {
		metadata["last_non_mention_bot_topic_at"] = s.lastNonMentionBotTopicAt.Format(time.RFC3339Nano)
	}
	return s.status, s.errorCode, metadata
}

type channelHealthReporter struct {
	state  *channelHealthState
	report func(context.Context, string, string, map[string]string) error
	wake   chan struct{}
}

func newChannelHealthReporter(state *channelHealthState, report func(context.Context, string, string, map[string]string) error) *channelHealthReporter {
	reporter := &channelHealthReporter{state: state, report: report, wake: make(chan struct{}, 1)}
	reporter.state.set("degraded", "feishu_starting")
	reporter.notify()
	return reporter
}

func (r *channelHealthReporter) set(status, errorCode string) {
	r.state.set(status, errorCode)
	r.notify()
}

func (r *channelHealthReporter) notify() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// run coalesces lifecycle changes and additionally reports a heartbeat every
// interval, so the control plane can distinguish a live plugin from a stale
// "ready" row left behind by a dead process or an expired capability.
func (r *channelHealthReporter) run(ctx context.Context) {
	var backoff runtimePollBackoff
	for ctx.Err() == nil {
		select {
		case <-r.wake:
		default:
		}
		status, errorCode, metadata := r.state.snapshot()
		reportCtx, cancel := context.WithTimeout(ctx, channelHealthTimeout)
		err := r.report(reportCtx, status, errorCode, metadata)
		cancel()
		delay := backoff.next(err, channelHeartbeatInterval)
		if retryableRuntimeError(err) {
			// Coalesce lifecycle notifications while the server is unavailable.
			waitRuntime(ctx, delay)
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
		case <-timer.C:
		case <-r.wake:
		}
		timer.Stop()
	}
}

func registerChannelHealth(callbacks channelLifecycle, set func(status, errorCode string)) {
	reportReady := func() { set("ready", "") }
	callbacks.OnReady(reportReady)
	callbacks.OnReconnecting(func() { set("degraded", "feishu_reconnecting") })
	// A successful SDK reconnect only fires OnReconnected; it does not repeat
	// OnReady. Without this handler the instance would stay degraded until the
	// plugin process restarts.
	callbacks.OnReconnected(reportReady)
}

func runChannel(ctx context.Context, runtime *runtimeClient, boot bootstrap) error {
	client, wsClient := newFeishuClients(boot)
	healthState := &channelHealthState{}
	reporter := newChannelHealthReporter(healthState, func(reportCtx context.Context, status, errorCode string, metadata map[string]string) error {
		return runtime.health(reportCtx, status, errorCode, metadata)
	})
	channel := runtime.newInboundChannel(ctx, boot, client, wsClient, reporter)
	go reporter.run(ctx)
	registerChannelHealth(channel, reporter.set)
	wsClient.EventHandler().OnP2BotMenuV6(func(eventCtx context.Context, event *larkapplication.P2BotMenuV6) error {
		if event == nil || event.Event == nil || event.Event.Operator == nil || event.Event.Operator.OperatorId == nil || event.Event.Operator.OperatorId.OpenId == nil || event.Event.EventKey == nil || event.EventV2Base == nil || event.EventV2Base.Header == nil {
			return nil
		}
		healthState.inbound()
		occurredAt := time.Now().UTC()
		if event.Event.Timestamp != nil && *event.Event.Timestamp > 0 {
			occurredAt = feishuEventTime(*event.Event.Timestamp)
		}
		senderName := ""
		if event.Event.Operator.OperatorName != nil {
			senderName = *event.Event.Operator.OperatorName
		}
		return runtime.inbound(eventCtx, map[string]any{
			"schema_version": 1, "request_id": event.EventV2Base.Header.EventID, "instance_id": runtime.instanceID,
			"external_event_id": event.EventV2Base.Header.EventID, "event_type": "menu_action", "occurred_at": occurredAt,
			"chat_type": "p2p", "external_sender_id": *event.Event.Operator.OperatorId.OpenId,
			"sender_display_name": senderName, "menu_action": map[string]any{"key": *event.Event.EventKey},
		})
	})
	channel.OnCardAction(func(eventCtx context.Context, action *channeltypes.CardActionEvent) error {
		healthState.inbound()
		messageID, chatID := action.MessageID, action.ChatID
		if messageID == "" {
			messageID = action.Context.OpenMessageID
		}
		if chatID == "" {
			chatID = action.Context.OpenChatID
		}
		value := normalizedCardActionValue(action.Action.Value)
		value["provider_message_id"] = messageID
		formValues := normalizedCardFormValues(action.Action.FormValue)
		if len(formValues) > 0 {
			value["form_values"] = formValues
		}
		return runtime.inbound(eventCtx, map[string]any{"schema_version": 1, "request_id": action.EventID, "instance_id": runtime.instanceID, "external_event_id": action.EventID, "event_type": "card_action", "occurred_at": time.Now().UTC(), "chat_type": "p2p", "external_chat_id": chatID, "external_sender_id": action.Operator.OpenID, "external_message_id": messageID, "card_action": value})
	})
	go runtime.deliveryLoop(ctx, client)
	go runtime.commandLoop(ctx, client, boot)
	return channel.Start(ctx)
}

func (runtime *runtimeClient) inboundMessageHandler(client *lark.Client, allowlist []string, bot inboundBotIdentity, reporter *channelHealthReporter) func(context.Context, *channeltypes.NormalizedMessage) error {
	var reactions receiptReactions
	return func(eventCtx context.Context, message *channeltypes.NormalizedMessage) error {
		selfBotOpenID, accepted := bot.resolve(eventCtx, message, reporter)
		if !accepted || !allowInboundMessage(message, allowlist) {
			return nil
		}
		reporter.state.inbound()
		threadID, rootID := inboundTopic(message)
		restoreInboundMentionTypes(message)
		wakeID := bot.wakeMention(message, selfBotOpenID)
		listenOnly := message.ChatType == "group" && !message.MentionedBot && wakeID == "" && threadID == "" && !bot.ownerMention(message)
		senderIsBot := inboundSenderIsBot(message)
		acknowledge := message.ChatType == "p2p" || (message.ChatType == "group" && message.MentionedBot)
		if acknowledge && !senderIsBot && reactions.claim(message.MessageID, time.Now()) {
			go sendReceiptReaction(context.WithoutCancel(eventCtx), client, message.MessageID)
		}
		replyContextResult := make(chan map[string]any, 1)
		go func() {
			if listenOnly {
				replyContextResult <- nil
				return
			}
			replyContextResult <- inboundReplyContext(eventCtx, client, message)
		}()
		content, resources := normalizedInboundMedia(message, selfBotOpenID)
		chatName, senderName := feishuDisplayNames(eventCtx, client, message)
		if listenOnly {
			files := resources[:0]
			for _, resource := range resources {
				if resource["type"] == "file" {
					delete(resource, "file_key")
					files = append(files, resource)
				}
			}
			resources = files
		}
		// An unresolved name stays empty: the server keeps the name it already
		// learned for this sender or falls back to its own placeholder.
		payload := map[string]any{"schema_version": 1, "request_id": message.EventID, "instance_id": runtime.instanceID, "external_event_id": message.EventID, "event_type": "message", "occurred_at": time.UnixMilli(message.CreateTimeMs).UTC(), "chat_type": message.ChatType, "external_chat_id": message.ChatID, "external_sender_id": message.UserID, "external_message_id": message.MessageID, "content": content, "chat_display_name": chatName, "sender_display_name": senderName, "sender_is_bot": senderIsBot, "sender_type": inboundSenderType(message), "thread_id": threadID, "root_id": rootID, "mentions": bot.inboundMentions(message, selfBotOpenID), "mentioned_bot": message.MentionedBot, "resources": resources}
		if replyContext := <-replyContextResult; replyContext != nil {
			payload["reply_context"] = replyContext
		}
		var result struct {
			Wake bool `json:"feishu_wake"`
		}
		var response any
		if wakeID != "" {
			payload["feishu_wake"] = map[string]string{"app_id": bot.appID, "bot_id": wakeID}
			response = &result
		}
		if err := runtime.inboundWithResult(eventCtx, payload, response); err != nil {
			return err
		}
		// Stale bootstrap hints and duplicate receipts must not generate reactions.
		if result.Wake && !senderIsBot && reactions.claim(message.MessageID, time.Now()) {
			go sendReceiptReaction(context.WithoutCancel(eventCtx), client, message.MessageID)
		}
		if runtime.groupTopics && message.ChatType == "group" && threadID != "" && !message.MentionedBot && !result.Wake && senderIsBot {
			reporter.state.observeNonMentionBotTopic()
			reporter.notify()
		}
		return nil
	}
}

func normalizedCardActionValue(values map[string]any) map[string]any {
	result := map[string]any{}
	for key, item := range values {
		switch key {
		case "action_id", "decision", "kind", "menu_action", "task_id", "project_id":
			result[key] = item
		}
	}
	return result
}

func feishuEventTime(timestamp int64) time.Time {
	if timestamp >= 1_000_000_000_000 {
		return time.UnixMilli(timestamp).UTC()
	}
	return time.Unix(timestamp, 0).UTC()
}

func normalizedCardFormValues(values map[string]any) map[string]any {
	result := map[string]any{}
	var collect func(map[string]any, int)
	collect = func(items map[string]any, depth int) {
		if depth > 3 {
			return
		}
		for key, item := range items {
			name := strings.TrimPrefix(key, "aha_menu_control.")
			switch name {
			case "project_id", "workspace_id", "status", "keyword", "title", "request":
				limit := 1000
				if name != "request" {
					limit = 300
				}
				if normalized := cardFormScalar(item, limit); normalized != "" {
					result[name] = normalized
				}
			default:
				if nested, ok := item.(map[string]any); ok {
					collect(nested, depth+1)
				}
			}
		}
	}
	collect(values, 0)
	return result
}

func cardFormScalar(value any, limit int) string {
	if nested, ok := value.(map[string]any); ok {
		for _, key := range []string{"value", "text", "content"} {
			if item, exists := nested[key]; exists {
				value = item
				break
			}
		}
	}
	if items, ok := value.([]any); ok {
		if len(items) == 0 {
			return ""
		}
		value = items[0]
	}
	result := strings.TrimSpace(fmt.Sprint(value))
	if result == "" || result == "<nil>" {
		return ""
	}
	runes := []rune(result)
	if limit > 0 && len(runes) > limit {
		result = string(runes[:limit])
	}
	return result
}

func inboundChannelOptions(allowlist []string) []channeltypes.ChannelOption {
	safety := channeltypes.DefaultChannelConfig().Safety
	safety.Batch.DelayMs = 0
	respondToMentionAll := len(allowlist) > 0
	requireMention := !respondToMentionAll
	return []channeltypes.ChannelOption{
		channeltypes.WithSafetyConfig(safety),
		channeltypes.WithPolicyConfig(channeltypes.PolicyConfig{
			RequireMention:      &requireMention,
			RespondToMentionAll: &respondToMentionAll,
		}),
	}
}

func allowInboundMessage(message *channeltypes.NormalizedMessage, allowlist []string) bool {
	switch message.ChatType {
	case "p2p":
		return true
	case "group":
		return message.MentionedBot || slices.Contains(allowlist, message.ChatID)
	default:
		return false
	}
}

func feishuDisplayNames(ctx context.Context, client *lark.Client, message *channeltypes.NormalizedMessage) (string, string) {
	chatName, senderName := "", ""
	if message == nil {
		return chatName, senderName
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	type result struct{ kind, value string }
	results := make(chan result, 2)
	pending := 0
	senderKey := "user:" + message.UserID
	if message.UserID != "" {
		if cached, found := cachedName(senderKey); found {
			senderName = cached
		} else {
			pending++
			go func() {
				value := ""
				if message.ChatType == "group" && message.ChatID != "" {
					if inboundSenderIsBot(message) {
						value = inboundBotDisplayName(lookupCtx, client, message.MessageID)
						if value == "" && ctx.Err() == nil {
							// High-volume group traffic should not retry a failed
							// sender lookup on every event, or overwrite a good name.
							displayNameCache.LoadOrStore(senderKey, cachedDisplayName{expiresAt: time.Now().Add(30 * time.Second)})
						}
					} else {
						value = groupMemberDisplayName(lookupCtx, client, message.ChatID, message.UserID)
					}
				} else {
					request := larkcontact.NewGetUserReqBuilder().UserId(message.UserID).UserIdType("open_id").Build()
					if response, err := client.Contact.V3.User.Get(lookupCtx, request); err == nil && response.Success() && response.Data != nil && response.Data.User != nil && response.Data.User.Name != nil {
						value = strings.TrimSpace(*response.Data.User.Name)
					}
				}
				results <- result{kind: "user", value: value}
			}()
		}
	}
	if message.ChatType == "group" && message.ChatID != "" {
		if cached, found := cachedName("chat:" + message.ChatID); found {
			chatName = cached
		} else {
			pending++
			go func() {
				value := ""
				request := larkim.NewGetChatReqBuilder().ChatId(message.ChatID).UserIdType("open_id").Build()
				if response, err := client.Im.V1.Chat.Get(lookupCtx, request); err == nil && response.Success() && response.Data != nil && response.Data.Name != nil {
					value = strings.TrimSpace(*response.Data.Name)
				}
				results <- result{kind: "chat", value: value}
			}()
		}
	}
	for pending > 0 {
		select {
		case item := <-results:
			pending--
			if item.kind == "user" {
				senderName = item.value
				cacheName(senderKey, item.value)
			} else {
				chatName = item.value
				cacheName("chat:"+message.ChatID, item.value)
			}
		case <-lookupCtx.Done():
			return chatName, senderName
		}
	}
	return chatName, senderName
}

func groupMemberDisplayName(ctx context.Context, client *lark.Client, chatID, senderOpenID string) string {
	pageToken := ""
	for page := 0; page < 5 && ctx.Err() == nil; page++ {
		builder := larkim.NewGetChatMembersReqBuilder().ChatId(chatID).MemberIdType("open_id").PageSize(100)
		if pageToken != "" {
			builder.PageToken(pageToken)
		}
		response, err := client.Im.V1.ChatMembers.Get(ctx, builder.Build())
		if err != nil || !response.Success() || response.Data == nil {
			return ""
		}
		for _, member := range response.Data.Items {
			if member != nil && member.MemberId != nil && *member.MemberId == senderOpenID && member.Name != nil {
				return strings.TrimSpace(*member.Name)
			}
		}
		if response.Data.HasMore == nil || !*response.Data.HasMore || response.Data.PageToken == nil || *response.Data.PageToken == "" {
			return ""
		}
		pageToken = *response.Data.PageToken
	}
	return ""
}

func cachedName(key string) (string, bool) {
	raw, ok := displayNameCache.Load(key)
	if !ok {
		return "", false
	}
	item := raw.(cachedDisplayName)
	if !item.expiresAt.After(time.Now()) {
		displayNameCache.CompareAndDelete(key, item)
		return "", false
	}
	return item.value, true
}

func cacheName(key, value string) {
	if value != "" {
		displayNameCache.Store(key, cachedDisplayName{value: value, expiresAt: time.Now().Add(15 * time.Minute)})
	}
}

func newFeishuClients(boot bootstrap) (*lark.Client, *larkws.Client) {
	clientOptions := []lark.ClientOptionFunc{lark.WithHttpClient(mediaHTTPClient{client: &http.Client{Timeout: 30 * time.Second}})}
	// ws.Client does not create an EventDispatcher by default. A Channel can
	// report the socket as ready without one, but every inbound event then
	// panics inside ws.Client before reaching the registered Channel handlers.
	wsOptions := []larkws.ClientOption{larkws.WithEventHandler(larkevent.NewEventDispatcher("", ""))}
	if strings.EqualFold(boot.TenantBrand, "lark") {
		clientOptions = append(clientOptions, lark.WithOpenBaseUrl(lark.LarkBaseUrl), lark.WithOAuthBaseUrl(lark.OAuthBaseUrlLark))
		wsOptions = append(wsOptions, larkws.WithDomain(lark.LarkBaseUrl))
	}
	client := lark.NewClient(boot.AppID, boot.AppSecret, clientOptions...)
	wsClient := larkws.NewClient(boot.AppID, boot.AppSecret, wsOptions...)
	return client, wsClient
}

func (c *runtimeClient) health(ctx context.Context, status, code string, metadata ...map[string]string) error {
	payload := map[string]any{"schema_version": 1, "status": status, "error_code": code, "heartbeat": "1"}
	for _, values := range metadata {
		for key, value := range values {
			if key == "bot_open_id" || key == "bot_display_name" || key == "last_inbound_at" ||
				(c.groupTopics && key == "last_non_mention_bot_topic_at") {
				payload[key] = strings.TrimSpace(value)
			}
		}
	}
	return c.request(ctx, http.MethodPut, "/api/channel-runtime/v1/instances/"+c.instanceID+"/health", payload, &map[string]any{})
}

func (c *runtimeClient) inbound(ctx context.Context, payload map[string]any) error {
	return c.inboundWithResult(ctx, payload, nil)
}

func (c *runtimeClient) inboundWithResult(ctx context.Context, payload map[string]any, response any) error {
	if !c.groupTopics {
		// Older cores reject unknown JSON fields. Keep the original v1
		// sender fields and the quote context understood by those cores.
		delete(payload, "thread_id")
		delete(payload, "root_id")
		delete(payload, "sender_type")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	path := "/api/channel-runtime/v1/instances/" + c.instanceID + "/inbound-events"
	err = retryRuntimeInbound(ctx, func(attemptCtx context.Context) error {
		return c.requestJSON(attemptCtx, http.MethodPost, path, raw, response)
	}, waitRuntime)
	if err != nil {
		var status runtimeStatusError
		if errors.As(err, &status) {
			fmt.Fprintln(os.Stderr, "feishu inbound event rejected:", status)
		} else {
			fmt.Fprintln(os.Stderr, "feishu inbound event delivery failed")
		}
	}
	return err
}

func (c *runtimeClient) commandLoop(ctx context.Context, client *lark.Client, boot bootstrap) {
	var backoff runtimePollBackoff
	for ctx.Err() == nil {
		commands, err := c.claimCommands(ctx)
		delay := backoff.next(err, time.Second)
		if err != nil {
			waitRuntime(ctx, delay)
			continue
		}
		for _, item := range commands {
			switch item.Kind {
			case "download_resource":
				if err := c.downloadResource(ctx, client, item); err != nil {
					_ = c.complete(ctx, item, false, map[string]any{}, mediaErrorCode(err))
				}
			case "register_app":
				if !boot.Registration {
					_ = c.complete(ctx, item, false, map[string]any{}, "unsupported_command")
					continue
				}
				_ = registerApp(ctx, c, item)
			case "verify_installation":
				_ = c.complete(ctx, item, true, map[string]any{"status": "ready"}, "")
			case "sync_chat_members":
				result, err := syncChatMembersCommand(ctx, client, item)
				if err != nil {
					_ = c.complete(ctx, item, false, map[string]any{}, "chat_member_sync_failed")
					continue
				}
				_ = c.complete(ctx, item, true, result, "")
			case "sync_feishu_groups":
				listCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				groups, err := listBotGroups(listCtx, client)
				cancel()
				if err != nil {
					_ = c.complete(ctx, item, false, nil, "feishu_group_list_failed")
					continue
				}
				_ = c.complete(ctx, item, true, map[string]any{"groups": groups}, "")
			case "configure_menu", "initialize_menu", "reset_menu":
				result, err := configureMenuCommand(ctx, client, boot.AppID, item)
				if err != nil {
					_ = c.complete(ctx, item, false, menuConfigurationFailureResult(err), menuConfigurationErrorCode(err))
					continue
				}
				_ = c.complete(ctx, item, true, result, "")
			case "stop_runtime":
				_ = c.complete(ctx, item, true, map[string]any{"status": "stopping"}, "")
				return
			default:
				_ = c.complete(ctx, item, false, map[string]any{}, "unsupported_command")
			}
		}
		waitRuntime(ctx, time.Second)
	}
}

func syncChatMembersCommand(ctx context.Context, client *lark.Client, item command) (map[string]any, error) {
	chatID := stringValue(item.Payload, "external_chat_id")
	if chatID == "" || stringValue(item.Payload, "conversation_id") == "" {
		return nil, errors.New("invalid chat member sync command")
	}
	members := []map[string]any{}
	pageToken := ""
	seenTokens := map[string]bool{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		builder := larkim.NewGetChatMembersReqBuilder().ChatId(chatID).MemberIdType("open_id").PageSize(100)
		if pageToken != "" {
			builder.PageToken(pageToken)
		}
		response, err := client.Im.V1.ChatMembers.Get(ctx, builder.Build())
		if err != nil || !response.Success() || response.Data == nil {
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("feishu chat member sync rejected: %d", response.Code)
		}
		for _, member := range response.Data.Items {
			if member == nil || member.MemberId == nil || strings.TrimSpace(*member.MemberId) == "" {
				continue
			}
			name := ""
			if member.Name != nil {
				name = strings.TrimSpace(*member.Name)
			}
			members = append(members, map[string]any{
				"external_user_id": strings.TrimSpace(*member.MemberId),
				"display_name":     name,
				// Feishu's chat-member list excludes bots even in open_id mode.
				// Other bots are learned from message mention events instead.
				"is_bot": false,
			})
		}
		if response.Data.HasMore == nil || !*response.Data.HasMore {
			break
		}
		pageToken = optionalString(response.Data.PageToken)
		if pageToken == "" || seenTokens[pageToken] {
			return nil, errors.New("invalid Feishu member pagination")
		}
		seenTokens[pageToken] = true
	}
	return map[string]any{"members": members}, nil
}

func feishuBotIdentity(ctx context.Context, client *lark.Client) (string, string) {
	lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	response, err := client.Get(lookupCtx, "/open-apis/bot/v3/info", nil, larkcore.AccessTokenTypeTenant)
	if err != nil || response == nil || response.StatusCode != http.StatusOK {
		return "", ""
	}
	var payload struct {
		Code int `json:"code"`
		Bot  struct {
			OpenID  string `json:"open_id"`
			AppName string `json:"app_name"`
		} `json:"bot"`
	}
	if json.Unmarshal(response.RawBody, &payload) != nil || payload.Code != 0 {
		return "", ""
	}
	return strings.TrimSpace(payload.Bot.OpenID), strings.TrimSpace(payload.Bot.AppName)
}

func configureMenuCommand(ctx context.Context, client *lark.Client, appID string, item command) (map[string]any, error) {
	if item.Kind == "configure_menu" {
		return map[string]any{"status": "skipped", "reason": "existing_menu_preserved"}, nil
	}
	age := time.Since(item.CreatedAt)
	if item.Kind == "reset_menu" {
		if !boolValue(item.Payload, "reset_existing") || stringValue(item.Payload, "app_id") != appID || appID == "" || item.Attempts != 1 || item.CreatedAt.IsZero() || age < 0 || age > 5*time.Minute {
			return nil, menuConfigFailure{stage: "confirmation_required"}
		}
		tenantScopes, present := stringValues(item.Payload, "tenant_scopes")
		if !present {
			tenantScopes = registrationTenantScopes()
		}
		if err := configureFeishuMenu(ctx, client, appID, tenantScopes, defaultFeishuMenuKeys()); err != nil {
			return nil, err
		}
		return map[string]any{"status": "menu_initialized", "menu_version": 1}, nil
	}
	if item.Kind != "initialize_menu" || !boolValue(item.Payload, "new_app") || stringValue(item.Payload, "app_id") != appID || appID == "" || stringValue(item.Payload, "onboarding_id") == "" || item.Attempts != 1 || item.CreatedAt.IsZero() || age < 0 || age > 5*time.Minute {
		return nil, menuConfigFailure{stage: "confirmation_required"}
	}
	tenantScopes, present := stringValues(item.Payload, "tenant_scopes")
	if !present {
		tenantScopes = registrationTenantScopes()
	}
	if err := configureFeishuMenu(ctx, client, appID, tenantScopes, defaultFeishuMenuKeys()); err != nil {
		return nil, err
	}
	return map[string]any{"status": "publish_submitted", "menu_version": 1}, nil
}

func configureFeishuMenu(ctx context.Context, client *lark.Client, appID string, scopeNames, menuKeys []string) error {
	scopeNames = menuConfigurationScopes(scopeNames)
	scopes := make([]*larkapplicationv7.AppConfigScopeItem, 0, len(scopeNames))
	for _, name := range scopeNames {
		scopes = append(scopes, larkapplicationv7.NewAppConfigScopeItemBuilder().ScopeName(name).TokenType("tenant").Build())
	}
	configBody := larkapplicationv7.NewPatchApplicationConfigReqBodyBuilder().
		Scope(larkapplicationv7.NewAppConfigScopeBuilder().AddScopes(scopes).Build()).
		Event(larkapplicationv7.NewAppConfigEventBuilder().SubscriptionType("websocket").AddEvents([]string{"application.bot.menu_v6"}).Build()).Build()
	configRequest := larkapplicationv7.NewPatchApplicationConfigReqBuilder().AppId(appID).UserIdType("open_id").Body(configBody).Build()
	configResponse, err := client.Application.V7.ApplicationConfig.Patch(ctx, configRequest)
	if err != nil || !configResponse.Success() {
		if err != nil {
			return menuConfigFailure{stage: "config"}
		}
		return rejectedMenuConfig("config", configResponse.CodeError)
	}
	abilityBody := larkapplicationv7.NewPatchApplicationAbilityReqBodyBuilder().Bot(
		buildFeishuMenuAbility(menuKeys),
	).Build()
	abilityRequest := larkapplicationv7.NewPatchApplicationAbilityReqBuilder().AppId(appID).Body(abilityBody).Build()
	abilityResponse, err := client.Application.V7.ApplicationAbility.Patch(ctx, abilityRequest)
	if err != nil || !abilityResponse.Success() {
		if err != nil {
			return menuConfigFailure{stage: "ability"}
		}
		return rejectedMenuConfig("ability", abilityResponse.CodeError)
	}
	publishBody := larkapplicationv7.NewCreateApplicationPublishReqBodyBuilder().MobileDefaultAbility("bot").PcDefaultAbility("bot").Remark("Configure AHA channel menu").Changelog("Configure Owner menu and channel display permissions").Build()
	publishRequest := larkapplicationv7.NewCreateApplicationPublishReqBuilder().AppId(appID).Body(publishBody).Build()
	publishResponse, err := client.Application.V7.ApplicationPublish.Create(ctx, publishRequest)
	if err != nil || !publishResponse.Success() {
		if err != nil {
			return menuConfigFailure{stage: "publish"}
		}
		return rejectedMenuConfig("publish", publishResponse.CodeError)
	}
	return nil
}

func publishFeishuApplication(ctx context.Context, client *lark.Client, appID string) error {
	if client == nil || strings.TrimSpace(appID) == "" {
		return applicationPublishFailure{}
	}
	publishBody := larkapplicationv7.NewCreateApplicationPublishReqBodyBuilder().
		MobileDefaultAbility("bot").
		PcDefaultAbility("bot").
		Remark("Update AHA channel permissions").
		Changelog("Apply Owner-authorized Feishu channel permissions").
		Build()
	publishRequest := larkapplicationv7.NewCreateApplicationPublishReqBuilder().AppId(appID).Body(publishBody).Build()
	publishResponse, err := client.Application.V7.ApplicationPublish.Create(ctx, publishRequest)
	if err != nil {
		return applicationPublishFailure{}
	}
	if !publishResponse.Success() {
		return rejectedApplicationPublish(publishResponse.CodeError)
	}
	return nil
}

func menuConfigurationScopes(selected []string) []string {
	allowed := map[string]bool{
		"im:chat:readonly": true, "contact:user.base:readonly": true,
		"im:resource": true, "im:message:readonly": true,
	}
	result := []string{}
	for _, scope := range selected {
		if allowed[scope] {
			result = append(result, scope)
		}
	}
	if !containsString(result, "im:message:readonly") {
		result = append(result, "im:message:readonly")
	}
	return result
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func buildFeishuMenuAbility(menuKeys []string) *larkapplicationv7.AppAbilityBot {
	menu := func(id, parent, label string, sort, action int, eventKey string) *larkapplicationv7.BotMenuNode {
		builder := larkapplicationv7.NewBotMenuNodeBuilder().MenuId(id).Sort(sort).DefaultName(label).I18nName(map[string]string{"zh_cn": label}).MenuContentType(action)
		if parent != "" {
			builder.ParentMenuId(parent)
		}
		if eventKey != "" {
			builder.EventKey(eventKey)
		}
		return builder.Build()
	}
	selected := map[string]bool{}
	for _, key := range menuKeys {
		selected[key] = true
	}
	menus := []*larkapplicationv7.BotMenuNode{}
	sortOrder := 1
	appendGroup := func(id, label string, children ...[3]any) {
		active := false
		for _, child := range children {
			if selected[child[2].(string)] {
				active = true
				break
			}
		}
		if !active {
			return
		}
		menus = append(menus, menu(id, "", label, sortOrder, 3, ""))
		sortOrder++
		for _, child := range children {
			eventKey := child[2].(string)
			if !selected[eventKey] {
				continue
			}
			menus = append(menus, menu(child[0].(string), id, child[1].(string), sortOrder, 2, eventKey))
			sortOrder++
		}
	}
	appendGroup("aha_project", "项目",
		[3]any{"aha_project_query", "查询项目", "aha.project.query"},
		[3]any{"aha_workspace_query", "查询 Workspace", "aha.workspace.query"},
	)
	appendGroup("aha_task", "任务",
		[3]any{"aha_task_query", "查询任务", "aha.task.query"},
		[3]any{"aha_task_create", "创建任务", "aha.task.create"},
	)
	return larkapplicationv7.NewAppAbilityBotBuilder().Enable(true).I18ns([]*larkapplicationv7.AppAbilityBotI18n{
		larkapplicationv7.NewAppAbilityBotI18nBuilder().I18nKey("zh_cn").GetStartedDesc("使用 AHA2 管理项目和任务").Build(),
	}).BotMenuEnable(true).BotMenus(menus).BotMenuDisplayStrategy(1).Build()
}

func defaultFeishuMenuKeys() []string {
	return []string{"aha.project.query", "aha.workspace.query", "aha.task.query", "aha.task.create"}
}

func (c *runtimeClient) deliveryLoop(ctx context.Context, client *lark.Client) {
	var backoff runtimePollBackoff
	for ctx.Err() == nil {
		var result struct {
			Deliveries        []delivery `json:"deliveries"`
			ProviderThreadAck bool       `json:"provider_thread_ack"`
		}
		err := c.request(ctx, http.MethodPost, "/api/channel-runtime/v1/instances/"+c.instanceID+"/deliveries:claim", map[string]any{"schema_version": 1, "limit": 20}, &result)
		delay := backoff.next(err, time.Second)
		if err != nil {
			waitRuntime(ctx, delay)
			continue
		}
		for _, item := range result.Deliveries {
			item.providerThreadAck = result.ProviderThreadAck
			c.deliver(ctx, client, item)
		}
		if len(result.Deliveries) == 0 {
			waitRuntime(ctx, 500*time.Millisecond)
		}
	}
}

func (c *runtimeClient) deliver(ctx context.Context, client *lark.Client, item delivery) {
	if stringValue(item.SemanticPayload, "kind") == "feishu_webhook_upload" {
		c.uploadForWebhook(ctx, client, item)
		return
	}
	var sent deliverySendResult
	var err error
	if stringValue(item.SemanticPayload, "kind") == "attachment" {
		sent, err = c.sendAttachmentDelivery(ctx, client, item)
	} else if stringValue(item.SemanticPayload, "kind") == "agent_outreach" && len(deliveryImageItems(item.SemanticPayload)) > 0 {
		sent, err = c.sendOutreachImageDelivery(ctx, client, item)
	} else {
		sent, err = sendDelivery(ctx, client, item)
	}
	if err == nil {
		ack := map[string]any{"schema_version": 1, "lease_id": item.LeaseID, "provider_message_id": sent.messageID, "provider_request_id": sent.requestID}
		if item.providerThreadAck && sent.threadID != nil {
			ack["provider_thread_id"] = *sent.threadID
		}
		_ = c.request(ctx, http.MethodPost, "/api/channel-runtime/v1/deliveries/"+item.ID+"/ack", ack, &map[string]any{})
		return
	}
	failure := classifyDeliveryError(err)
	certainty, permanent := deliveryRetryDecision(item, failure, time.Now())
	_ = c.request(ctx, http.MethodPost, "/api/channel-runtime/v1/deliveries/"+item.ID+"/nack", map[string]any{
		"schema_version": 1, "lease_id": item.LeaseID, "error_code": failure.code,
		"outcome_certainty": certainty, "retry_after_ms": deliveryBackoffMS(item.IdempotencyKey, item.Attempts),
		"permanent": permanent, "provider_request_id": sent.requestID,
	}, &map[string]any{})
}

func deliveryBackoffMS(key string, attempt int) int64 {
	steps := []int64{1000, 5000, 30000, 120000, 600000, 3600000}
	index := attempt - 1
	if index < 0 {
		index = 0
	}
	if index >= len(steps) {
		index = len(steps) - 1
	}
	limit := steps[index]
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", key, attempt)))
	seed := int64(digest[0])<<8 | int64(digest[1])
	return 1 + seed%limit
}

type deliverySendResult struct {
	messageID string
	requestID string
	threadID  *string
}

func sendDelivery(ctx context.Context, client *lark.Client, item delivery) (deliverySendResult, error) {
	msgType, content := renderDelivery(item.SemanticPayload)
	msgType, content = applyDeliveryMentions(msgType, content, item.Target)
	return sendRenderedDelivery(ctx, client, item, msgType, content)
}

func sendRenderedDelivery(ctx context.Context, client *lark.Client, item delivery, msgType, content string) (deliverySendResult, error) {
	receiveID := item.Target["receive_id"]
	receiveIDType := item.Target["receive_id_type"]
	if receiveID == "" {
		receiveID = item.Target["chat_id"]
	}
	if receiveIDType == "" {
		receiveIDType = "chat_id"
	}
	if receiveID == "" {
		return deliverySendResult{}, deliverySendFailure{code: "feishu_target_missing"}
	}
	if updateID := item.Target["update_message_id"]; updateID != "" {
		request := larkim.NewPatchMessageReqBuilder().MessageId(updateID).Body(larkim.NewPatchMessageReqBodyBuilder().Content(content).Build()).Build()
		response, err := client.Im.V1.Message.Patch(ctx, request)
		if err != nil {
			return deliverySendResult{}, err
		}
		if !response.Success() || response.StatusCode >= 400 {
			return deliverySendResult{requestID: response.RequestId()}, deliveryResponseError(item, "patch", response.StatusCode, response.Code)
		}
		return deliverySendResult{messageID: updateID, requestID: response.RequestId()}, nil
	}
	uuid := deterministicUUID(item.IdempotencyKey)
	threadID, replyID := item.Target["thread_id"], item.Target["reply_message_id"]
	if item.Target["thread_reply_required"] == "true" {
		// Ordinary quote chains also have a root ID. Require a known topic
		// before ReplyInThread, which can otherwise start a new topic.
		if threadID == "" {
			return deliverySendResult{}, deliverySendFailure{code: "feishu_topic_target_missing"}
		}
		if replyID == "" {
			replyID = item.Target["root_id"]
		}
		if replyID == "" {
			return deliverySendResult{}, deliverySendFailure{code: "feishu_topic_target_missing"}
		}
		return replyRenderedDelivery(ctx, client, item, replyID, true, msgType, content, uuid)
	}
	if threadID != "" && replyID == "" {
		replyID = item.Target["root_id"]
		if replyID == "" {
			return deliverySendResult{}, deliverySendFailure{code: "feishu_topic_target_missing"}
		}
	}
	if replyID != "" {
		sent, err := replyRenderedDelivery(ctx, client, item, replyID, threadID != "", msgType, content, uuid)
		var failure deliverySendFailure
		if err == nil || !errors.As(err, &failure) || !failure.replyTargetInvalid {
			return sent, err
		}
		if threadID != "" {
			rootID := item.Target["root_id"]
			if rootID == "" || rootID == replyID {
				return sent, err
			}
			return replyRenderedDelivery(ctx, client, item, rootID, true, msgType, content, uuid)
		}
	}
	request := larkim.NewCreateMessageReqBuilder().ReceiveIdType(receiveIDType).Body(larkim.NewCreateMessageReqBodyBuilder().ReceiveId(receiveID).MsgType(msgType).Content(content).Uuid(uuid).Build()).Build()
	response, err := client.Im.V1.Message.Create(ctx, request)
	if err != nil {
		return deliverySendResult{}, err
	}
	if !response.Success() || response.StatusCode >= 400 {
		return deliverySendResult{requestID: response.RequestId()}, deliveryResponseError(item, "create", response.StatusCode, response.Code)
	}
	if response.Data == nil || optionalString(response.Data.MessageId) == "" {
		return deliverySendResult{requestID: response.RequestId()}, invalidDeliveryResponse("create")
	}
	return deliverySendResult{messageID: *response.Data.MessageId, requestID: response.RequestId(), threadID: response.Data.ThreadId}, nil
}

func replyRenderedDelivery(ctx context.Context, client *lark.Client, item delivery, replyID string, inThread bool, msgType, content, uuid string) (deliverySendResult, error) {
	body := larkim.NewReplyMessageReqBodyBuilder().MsgType(msgType).Content(content).Uuid(uuid)
	if inThread {
		body.ReplyInThread(true)
	}
	request := larkim.NewReplyMessageReqBuilder().MessageId(replyID).Body(body.Build()).Build()
	response, err := client.Im.V1.Message.Reply(ctx, request)
	if err != nil {
		return deliverySendResult{}, err
	}
	if response.Success() && response.StatusCode < 400 {
		if response.Data == nil || optionalString(response.Data.MessageId) == "" {
			return deliverySendResult{requestID: response.RequestId()}, invalidDeliveryResponse("reply")
		}
		return deliverySendResult{messageID: *response.Data.MessageId, requestID: response.RequestId(), threadID: response.Data.ThreadId}, nil
	}
	return deliverySendResult{requestID: response.RequestId()}, deliveryResponseError(item, "reply", response.StatusCode, response.Code)
}

func renderOutreachImagePost(payload map[string]any, target map[string]string, imageKeys []string) (string, error) {
	var userIDs []string
	if target["mention_user_ids"] != "" {
		if err := json.Unmarshal([]byte(target["mention_user_ids"]), &userIDs); err != nil {
			return "", err
		}
	}
	first := make([]map[string]string, 0, len(userIDs)+1)
	for _, userID := range userIDs {
		if strings.TrimSpace(userID) != "" {
			first = append(first, map[string]string{"tag": "at", "user_id": userID})
		}
	}
	if text := strings.TrimSpace(stringValue(payload, "text")); text != "" {
		prefix := ""
		if len(first) > 0 {
			prefix = " "
		}
		first = append(first, map[string]string{"tag": "text", "text": prefix + text})
	}
	content := make([][]map[string]string, 0, len(imageKeys)+1)
	if len(first) > 0 {
		content = append(content, first)
	}
	for _, key := range imageKeys {
		if strings.TrimSpace(key) == "" {
			return "", errors.New("missing image key")
		}
		content = append(content, []map[string]string{{"tag": "img", "image_key": key}})
	}
	raw, err := json.Marshal(map[string]any{"zh_cn": map[string]any{"content": content}})
	return string(raw), err
}

func applyDeliveryMentions(msgType, content string, target map[string]string) (string, string) {
	if msgType != "text" || target["mention_user_ids"] == "" {
		return msgType, content
	}
	var userIDs, names []string
	if json.Unmarshal([]byte(target["mention_user_ids"]), &userIDs) != nil || len(userIDs) == 0 {
		return msgType, content
	}
	_ = json.Unmarshal([]byte(target["mention_names"]), &names)
	var payload map[string]string
	if json.Unmarshal([]byte(content), &payload) != nil {
		return msgType, content
	}
	mentions := make([]string, 0, len(userIDs))
	for index, userID := range userIDs {
		name := ""
		if index < len(names) {
			name = names[index]
		}
		mentions = append(mentions, fmt.Sprintf(`<at user_id="%s">%s</at>`, html.EscapeString(userID), html.EscapeString(name)))
	}
	if target["mention_as_post"] == "true" {
		post := map[string]any{
			"zh_cn": map[string]any{
				"content": [][]map[string]string{{{
					"tag":  "md",
					"text": strings.TrimSpace(strings.Join(mentions, " ") + " " + payload["text"]),
				}}},
			},
		}
		raw, _ := json.Marshal(post)
		return "post", string(raw)
	}
	payload["text"] = strings.Join(mentions, " ") + " " + payload["text"]
	raw, _ := json.Marshal(payload)
	return msgType, string(raw)
}

func renderDelivery(payload map[string]any) (string, string) {
	if stringValue(payload, "kind") == "provider_media" {
		kind := stringValue(payload, "resource_type")
		field := "file_key"
		if kind == "image" {
			field = "image_key"
		}
		raw, _ := json.Marshal(map[string]string{field: stringValue(payload, "resource_key")})
		return kind, string(raw)
	}
	if stringValue(payload, "kind") == "menu_card" {
		card := renderMenuCard(payload)
		raw, _ := json.Marshal(card)
		return "interactive", string(raw)
	}
	if stringValue(payload, "kind") == "confirmation" {
		actionID := stringValue(payload, "action_id")
		operation := stringValue(payload, "operation")
		title, confirmLabel, cancelLabel := "请确认 AHA 操作", "确认", "取消"
		if operation == "task_permission" {
			title, confirmLabel, cancelLabel = "AHA 权限申请", "批准", "拒绝"
		}
		preview, _ := payload["preview"].(map[string]any)
		content := renderConfirmationPreview(preview)
		if operation == "task_permission" {
			content += "\n\n**状态：** 待审批"
		}
		elements := []any{}
		if strings.TrimSpace(content) != "" {
			elements = append(elements, map[string]any{"tag": "markdown", "content": content})
		}
		elements = append(elements, map[string]any{"tag": "column_set", "columns": []any{buttonColumn(confirmLabel, "primary", actionID, "confirm"), buttonColumn(cancelLabel, "default", actionID, "cancel")}})
		card := map[string]any{"schema": "2.0", "header": map[string]any{"title": map[string]any{"tag": "plain_text", "content": title}}, "body": map[string]any{"elements": elements}}
		raw, _ := json.Marshal(card)
		return "interactive", string(raw)
	}
	if stringValue(payload, "kind") == "action_result" {
		card := renderActionResultCard(payload)
		raw, _ := json.Marshal(card)
		return "interactive", string(raw)
	}
	if stringValue(payload, "kind") == "handoff" {
		card := map[string]any{"schema": "2.0", "header": map[string]any{"template": "orange", "title": map[string]any{"tag": "plain_text", "content": "群聊转单待处理"}}, "body": map[string]any{"elements": []any{map[string]any{"tag": "markdown", "content": "**" + stringValue(payload, "summary") + "**\n\n" + stringValue(payload, "details") + "\n\n请在私聊中选择整理为待办、创建 Task 或忽略；写操作仍需一次性确认。"}}}}
		raw, _ := json.Marshal(card)
		return "interactive", string(raw)
	}
	text := stringValue(payload, "text")
	if text == "" {
		text = stringValue(payload, "error")
	}
	if text != "" {
		raw, _ := json.Marshal(map[string]string{"text": text})
		return "text", string(raw)
	}
	if status := stringValue(payload, "status"); status != "" {
		statusLabel := map[string]string{
			"waiting_user":      "等待处理",
			"round_failed":      "执行失败",
			"round_interrupted": "执行已中断",
			"task_completed":    "任务已完成",
		}[status]
		if statusLabel == "" {
			statusLabel = status
		}
		task := stringValue(payload, "task_code")
		if task == "" {
			task = "Task"
		}
		text := task + " · " + statusLabel
		if title := stringValue(payload, "task_title"); title != "" {
			text += "\n" + title
		}
		raw, _ := json.Marshal(map[string]string{"text": text})
		return "text", string(raw)
	}
	rawPayload, _ := json.Marshal(payload)
	text = string(rawPayload)
	raw, _ := json.Marshal(map[string]string{"text": text})
	return "text", string(raw)
}

// Confirmation cards used to dump the raw preview JSON into a code block.
// Render the known fields as labeled markdown instead so the Owner can read
// what is being approved without decoding internal keys.
var confirmationFields = []struct{ Key, Label string }{
	{"task_code", "Task"},
	{"title", "标题"},
	{"applicant", "申请人"},
	{"action", "动作"},
	{"scope", "范围"},
	{"reason", "原因"},
	{"risk", "风险"},
	{"effect", "影响"},
	{"project", "项目"},
	{"workspace", "Workspace"},
	{"request", "请求"},
	{"summary", "摘要"},
	{"details", "详情"},
	{"decision", "决策"},
	{"current_status", "当前状态"},
}

func renderConfirmationPreview(preview map[string]any) string {
	lines := make([]string, 0, len(confirmationFields))
	for _, field := range confirmationFields {
		value, ok := preview[field.Key]
		if !ok || value == nil {
			continue
		}
		text := strings.TrimSpace(fmt.Sprint(value))
		if text == "" {
			continue
		}
		if field.Key == "risk" {
			text = confirmationRiskLabel(text)
		}
		if field.Key == "decision" {
			text = actionDecisionLabel(text)
		}
		lines = append(lines, "**"+field.Label+"：** "+text)
	}
	if len(lines) > 0 {
		return strings.Join(lines, "\n\n")
	}
	if len(preview) == 0 {
		return ""
	}
	raw, _ := json.MarshalIndent(preview, "", "  ")
	return "```\n" + string(raw) + "\n```"
}

func confirmationRiskLabel(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "high":
		return "高"
	case "medium":
		return "中"
	case "low":
		return "低"
	}
	return value
}

var actionStatusLabels = map[string]string{
	"succeeded": "已完成",
	"cancelled": "已取消",
	"failed":    "处理失败",
}

// renderActionResultCard replaces a confirmation card in place after the
// decision. It used to print the raw status and result JSON, so the updated
// permission card was unreadable; render the same labeled fields as the
// confirmation card plus a Chinese status instead.
func renderActionResultCard(payload map[string]any) map[string]any {
	status := strings.TrimSpace(stringValue(payload, "status"))
	operation := strings.TrimSpace(stringValue(payload, "operation"))
	result, _ := payload["result"].(map[string]any)
	preview, _ := payload["preview"].(map[string]any)

	title, template := "AHA 操作", "grey"
	statusLabel := actionStatusLabels[status]
	if statusLabel == "" {
		statusLabel = status
	}
	if statusLabel == "" {
		statusLabel = "已处理"
	}
	if operation == "task_permission" {
		title = "AHA 权限申请"
		switch status {
		case "succeeded":
			statusLabel, template = "已批准", "green"
		case "cancelled":
			statusLabel, template = "已拒绝", "grey"
		case "failed":
			statusLabel, template = "处理失败", "red"
		}
	} else if status == "succeeded" {
		template = "green"
	}

	lines := []string{"**状态：** " + statusLabel}
	if content := renderConfirmationPreview(preview); content != "" {
		lines = append(lines, content)
	}
	// Permission cards already show 已批准/已拒绝 as the status, so repeating
	// the decision would only add noise.
	if decision := actionDecisionLabel(stringValue(result, "decision")); decision != "" && operation != "task_permission" {
		lines = append(lines, "**决策：** "+decision)
	}
	target := stringValue(result, "target_task_id")
	if target == "" {
		target = stringValue(payload, "target_task_id")
	}
	if target != "" {
		lines = append(lines, "**目标 Task：** "+target)
	}
	return map[string]any{
		"schema": "2.0",
		"header": map[string]any{"template": template, "title": map[string]any{"tag": "plain_text", "content": title}},
		"body":   map[string]any{"elements": []any{map[string]any{"tag": "markdown", "content": strings.Join(lines, "\n\n")}}},
	}
}

func actionDecisionLabel(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "approve", "approved", "confirm":
		return "批准"
	case "reject", "rejected", "cancel":
		return "拒绝"
	case "accepted_todo":
		return "整理为待办"
	case "accepted_task":
		return "创建 Task"
	case "dismissed":
		return "忽略"
	}
	return strings.TrimSpace(value)
}

func renderMenuCard(payload map[string]any) map[string]any {
	title := stringValue(payload, "title")
	if title == "" {
		title = "AHA"
	}
	template := stringValue(payload, "template")
	if template == "" {
		template = "blue"
	}
	elements := []any{}
	if markdown := stringValue(payload, "markdown"); markdown != "" {
		elements = append(elements, map[string]any{"tag": "markdown", "content": markdown})
	}
	fields := mapList(payload["fields"])
	if len(fields) > 0 {
		formElements := []any{}
		for _, field := range fields {
			name, label, fieldType := stringValue(field, "name"), stringValue(field, "label"), stringValue(field, "type")
			if name == "" || label == "" {
				continue
			}
			formElements = append(formElements, map[string]any{"tag": "markdown", "content": "**" + label + "**"})
			switch fieldType {
			case "select":
				options := []any{}
				for _, option := range mapList(field["options"]) {
					value, optionLabel := stringValue(option, "value"), stringValue(option, "label")
					if value != "" && optionLabel != "" {
						options = append(options, map[string]any{"text": map[string]any{"tag": "plain_text", "content": optionLabel}, "value": value})
					}
				}
				if len(options) == 0 {
					options = append(options, map[string]any{"text": map[string]any{"tag": "plain_text", "content": "无可用选项"}, "value": ""})
				}
				formElements = append(formElements, map[string]any{"tag": "select_static", "element_id": name, "name": name, "placeholder": map[string]any{"tag": "plain_text", "content": label}, "options": options})
			case "text", "multiline":
				maxLength := numericInt(field["max_length"], 1000)
				if maxLength < 1 || maxLength > 1000 {
					maxLength = 1000
				}
				input := map[string]any{"tag": "input", "element_id": name, "name": name, "placeholder": map[string]any{"tag": "plain_text", "content": label}, "max_length": maxLength}
				if fieldType == "multiline" {
					input["input_type"] = "multiline_text"
				}
				formElements = append(formElements, input)
			}
		}
		submit := mapValue(payload["submit"])
		value := mapValue(submit["value"])
		label := stringValue(submit, "label")
		if label == "" {
			label = "提交"
		}
		button := map[string]any{"tag": "button", "element_id": "aha_menu_submit", "name": "form_submit", "text": map[string]any{"tag": "plain_text", "content": label}, "type": "primary", "action_type": "form_submit", "form_action_type": "submit", "behaviors": []any{map[string]any{"type": "callback", "value": value}}}
		formElements = append(formElements, map[string]any{"tag": "column_set", "columns": []any{map[string]any{"tag": "column", "width": "auto", "elements": []any{button}}}})
		elements = append(elements, map[string]any{"tag": "form", "name": "aha_menu_control", "elements": formElements})
	}
	for index, action := range mapList(payload["actions"]) {
		label := stringValue(action, "label")
		value := mapValue(action["value"])
		if label == "" || len(value) == 0 {
			continue
		}
		style := stringValue(action, "style")
		if style != "primary" && style != "danger" {
			style = "default"
		}
		button := map[string]any{"tag": "button", "element_id": fmt.Sprintf("aha_menu_action_%d", index+1), "text": map[string]any{"tag": "plain_text", "content": label}, "type": style, "behaviors": []any{map[string]any{"type": "callback", "value": value}}}
		elements = append(elements, map[string]any{"tag": "column_set", "columns": []any{map[string]any{"tag": "column", "width": "auto", "elements": []any{button}}}})
	}
	elements = append(elements, map[string]any{"tag": "markdown", "content": "<font color='grey'>由 AHA 控制面直接处理，不调用 Agent/Backend。</font>"})
	return map[string]any{"schema": "2.0", "header": map[string]any{"template": template, "title": map[string]any{"tag": "plain_text", "content": title}}, "body": map[string]any{"elements": elements}}
}

func mapValue(value any) map[string]any {
	result, _ := value.(map[string]any)
	return result
}

func mapList(value any) []map[string]any {
	result := []map[string]any{}
	switch typed := value.(type) {
	case []map[string]any:
		return typed
	case []any:
		for _, item := range typed {
			if mapped, ok := item.(map[string]any); ok {
				result = append(result, mapped)
			}
		}
	}
	return result
}

func numericInt(value any, fallback int) int {
	switch typed := value.(type) {
	case int:
		return typed
	case float64:
		return int(typed)
	case json.Number:
		parsed, _ := typed.Int64()
		return int(parsed)
	default:
		return fallback
	}
}

func buttonColumn(label, style, actionID, decision string) map[string]any {
	return map[string]any{"tag": "column", "width": "weighted", "weight": 1, "elements": []any{map[string]any{"tag": "button", "text": map[string]any{"tag": "plain_text", "content": label}, "type": style, "behaviors": []any{map[string]any{"type": "callback", "value": map[string]any{"action_id": actionID, "decision": decision}}}}}}
}

func deterministicUUID(value string) string {
	digest := sha256.Sum256([]byte(value))
	digest[6] = (digest[6] & 0x0f) | 0x40
	digest[8] = (digest[8] & 0x3f) | 0x80
	hexValue := hex.EncodeToString(digest[:16])
	return hexValue[:8] + "-" + hexValue[8:12] + "-" + hexValue[12:16] + "-" + hexValue[16:20] + "-" + hexValue[20:32]
}

func stringValue(values map[string]any, key string) string {
	if values == nil {
		return ""
	}
	value, exists := values[key]
	if !exists || value == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(value))
}

func boolValue(values map[string]any, key string) bool {
	value, _ := values[key].(bool)
	return value
}

func isAmbiguous(err error) bool {
	var failure mediaFailure
	if errors.As(err, &failure) && failure.cause != nil {
		return isAmbiguous(failure.cause)
	}
	var urlError interface{ Timeout() bool }
	return errors.As(err, &urlError) || strings.Contains(strings.ToLower(err.Error()), "connection") || strings.Contains(strings.ToLower(err.Error()), "timeout")
}
