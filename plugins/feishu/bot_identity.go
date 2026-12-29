package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkchannel "github.com/larksuite/oapi-sdk-go/v3/channel"
	channeltypes "github.com/larksuite/oapi-sdk-go/v3/channel/types"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"
)

// One channel process serves one application. Only live discoveries flow back
// through health reports. A bootstrap hint must never renew itself.
type inboundBotIdentity struct {
	reportMentionProof bool
	wakeOwners         map[string]string
	wakeBots           map[string]string
	appID, tenantID    string
	fallback           string
	sdk                func(context.Context) *channeltypes.BotIdentity
	restorePolicy      func()
}

func (r *channelHealthReporter) observeBot(id, name string) string {
	r.state.mu.Lock()
	changed := id != "" && (r.state.botOpenID != id || r.state.botName != name)
	if changed {
		r.state.botOpenID, r.state.botName = id, name
	}
	current := r.state.botOpenID
	r.state.mu.Unlock()
	if changed {
		r.notify()
	}
	return current
}

func (runtime *runtimeClient) newInboundChannel(ctx context.Context, boot bootstrap, client *lark.Client, ws *larkws.Client, reporter *channelHealthReporter) channeltypes.Channel {
	allowlist := boot.GroupMessageAllowlist
	if !runtime.groupTopics {
		allowlist = nil
	}
	ch := larkchannel.NewChannel(client, ws, inboundChannelOptions(allowlist)...)
	bot := inboundBotIdentity{reportMentionProof: boot.FeishuBotMentionProof, wakeBots: boot.GroupWakeBots, wakeOwners: boot.GroupWakeOwners, appID: boot.AppID, tenantID: boot.ProviderTenantID, fallback: boot.BotOpenID, sdk: ch.GetBotIdentity}
	id, name := feishuBotIdentity(ctx, client)
	// Warm the SDK's own cache before it starts applying its group policy.
	lookup, cancel := context.WithTimeout(ctx, 3*time.Second)
	info := ch.GetBotIdentity(lookup)
	cancel()
	sdkReady := info != nil && strings.TrimSpace(info.OpenID) != ""
	if sdkReady {
		id, name = strings.TrimSpace(info.OpenID), info.Name
	} else if id == "" {
		if bot.fallback == "" {
			fmt.Fprintln(os.Stderr, "Feishu bot identity unavailable, cannot resolve group mentions")
		} else {
			fmt.Fprintln(os.Stderr, "Feishu bot identity lookup failed, using saved instance identity")
		}
	}
	if id != "" {
		bot.fallback = id
		reporter.observeBot(id, name)
	}
	if !sdkReady && bot.fallback != "" && len(allowlist) == 0 {
		// The SDK would discard real mentions before OnMessage. Defer only
		// this check to the plugin, retaining the SDK's @all policy.
		requireMention := false
		ch.UpdatePolicy(channeltypes.PolicyConfig{RequireMention: &requireMention})
		bot.restorePolicy = sync.OnceFunc(func() {
			required := true
			ch.UpdatePolicy(channeltypes.PolicyConfig{RequireMention: &required})
		})
	}
	ch.OnMessage(runtime.inboundMessageHandler(client, allowlist, bot, reporter))
	return ch
}

// The SDK resolves identity before dispatch. Read its throttled cache again
// so a successful refresh overrides the startup identity even on a non-mention.
func (bot inboundBotIdentity) resolve(ctx context.Context, msg *channeltypes.NormalizedMessage, reporter *channelHealthReporter) (string, bool) {
	event, _ := msg.RawEvent.(*larkim.P2MessageReceiveV1)
	tenant := bot.tenantID
	if event != nil && event.EventV2Base != nil && event.EventV2Base.Header != nil {
		header := event.EventV2Base.Header
		if bot.appID != "" && header.AppID != "" && header.AppID != bot.appID ||
			tenant != "" && header.TenantKey != tenant {
			return "", false
		}
		tenant = header.TenantKey
	}
	var current, name string
	if bot.sdk != nil {
		if info := bot.sdk(ctx); info != nil {
			current, name = strings.TrimSpace(info.OpenID), info.Name
			if current == "" {
				// v3.12.2 also compares empty IDs when bot info is incomplete.
				msg.MentionedBot = false
			} else if bot.restorePolicy != nil {
				bot.restorePolicy()
			}
		}
	}
	id := reporter.observeBot(current, name)
	if id == "" {
		id = bot.fallback
	}
	if id == "" {
		return "", true
	}
	if msg.UserID == id {
		return "", false
	}
	for i, mention := range msg.Mentions {
		if mention.OpenID != id || mention.Key == "@_all" || mention.Key == "@all" {
			continue
		}
		if tenant != "" && event != nil && event.Event != nil && event.Event.Message != nil && i < len(event.Event.Message.Mentions) {
			raw := event.Event.Message.Mentions[i]
			if raw != nil && raw.TenantKey != nil && *raw.TenantKey != "" && *raw.TenantKey != tenant {
				return "", false
			}
		}
		msg.MentionedBot = true
		msg.Mentions[i].IsBot = true
	}
	return id, true
}

// Bootstrap hints control collection only. The core checks the current owner.
func (bot inboundBotIdentity) ownerMention(msg *channeltypes.NormalizedMessage) bool {
	id := bot.wakeOwners[msg.ChatID]
	if msg.ChatType != "group" || id == "" || id == "@_all" || id == "@all" {
		return false
	}
	for _, m := range msg.Mentions {
		if !m.IsBot && m.OpenID == id && m.Key != "@_all" && m.Key != "@all" {
			return true
		}
	}
	return false
}

// Never set MentionedBot for the fallback. Only the server knows whether the
// owner still has this binding enabled. UserID fallbacks are not Open IDs.
func (bot inboundBotIdentity) wakeMention(msg *channeltypes.NormalizedMessage, self string) string {
	id := bot.wakeBots[msg.ChatID]
	if id == "" || id == self || msg.MentionedBot || msg.ChatType != "group" || bot.appID == "" {
		return ""
	}
	for i, m := range msg.Mentions {
		if m.OpenID == id && bot.verifiedBotMention(msg, i) {
			return id
		}
	}
	return ""
}

// Use exactly the same raw fields for learning a candidate and waking it.
// SDK UserID fallback remains useful for ordinary mentions, never as proof.
func (bot inboundBotIdentity) verifiedBotMention(msg *channeltypes.NormalizedMessage, i int) bool {
	m := msg.Mentions[i]
	if msg.ChatType != "group" || bot.appID == "" || !m.IsBot || m.OpenID == "" || strings.TrimSpace(m.OpenID) != m.OpenID || m.Key == "" || m.Key == "@_all" || m.Key == "@all" {
		return false
	}
	event, _ := msg.RawEvent.(*larkim.P2MessageReceiveV1)
	if event == nil || event.EventV2Base == nil || event.EventV2Base.Header == nil || event.EventV2Base.Header.AppID != bot.appID || event.Event == nil || event.Event.Message == nil || i >= len(event.Event.Message.Mentions) {
		return false
	}
	raw := event.Event.Message.Mentions[i]
	return raw != nil && raw.Id != nil && raw.Id.OpenId != nil && *raw.Id.OpenId == m.OpenID &&
		raw.Key != nil && *raw.Key == m.Key && raw.MentionedType != nil && strings.EqualFold(*raw.MentionedType, "bot") &&
		(raw.TenantKey == nil || *raw.TenantKey == "" || *raw.TenantKey == event.EventV2Base.Header.TenantKey)
}
