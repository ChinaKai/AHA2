package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	channeltypes "github.com/larksuite/oapi-sdk-go/v3/channel/types"
)

// Exercise the actual dispatcher, including SDK identity, policy, dedup and
// serial dispatch. No normalized message or MentionedBot flag is supplied.
func TestFeishuBotIdentityDispatcher(t *testing.T) {
	const self = "ou_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const other = "ou_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	for _, tc := range []struct {
		name, saved, plugin, sdk, mention string
		full, forward, wake               bool
	}{
		{"restart full", self, "", "", self, true, true, true},
		{"restart mention only", self, "", "", self, false, true, true},
		{"only plugin succeeded", other, self, "", self, false, true, true},
		{"only SDK succeeded", other, "", self, self, false, true, true},
		{"native", "", self, self, self, false, true, true},
		{"latest lookup wins", other, other, self, other, true, true, false},
		{"plugin supersedes saved", other, self, "", other, false, false, false},
		{"no identity", "", "", "", self, true, true, false},
		{"no identity mention only", "", "", "", self, false, false, false},
		{"other bot", self, "", "", other, false, false, false},
		{"other bot listening", self, "", "", other, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			boot := bootstrap{AppID: "cli_mock", AppSecret: "mock", BotOpenID: tc.saved, ProviderTenantID: "tenant"}
			if tc.full {
				boot.GroupMessageAllowlist = []string{"oc_test"}
			}
			var calls atomic.Int32
			client := lark.NewClient(boot.AppID, boot.AppSecret, lark.WithHttpClient(mockHTTPClient{do: func(req *http.Request) (*http.Response, error) {
				switch {
				case strings.Contains(req.URL.Path, "/auth/"):
					return mediaTestResponse(200, `{"code":0,"tenant_access_token":"mock","expire":3600}`), nil
				case req.URL.Path == "/open-apis/bot/v3/info":
					id := tc.plugin
					if calls.Add(1) > 1 {
						id = tc.sdk
					}
					if id == "" {
						return mediaTestResponse(200, `{"code":99991403}`), nil
					}
					return mediaTestResponse(200, fmt.Sprintf(`{"code":0,"bot":{"open_id":%q,"app_name":"Bot"}}`, id)), nil
				default:
					return mediaTestResponse(200, `{"code":0,"data":{}}`), nil
				}
			}}))
			payloads := make(chan map[string]any, 8)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var p map[string]any
				if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
					t.Error(err)
				}
				payloads <- p
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			defer server.Close()
			rt := &runtimeClient{baseURL: server.URL, instanceID: "instance", groupTopics: true, http: server.Client()}
			_, ws := newFeishuClients(boot)
			reporter := &channelHealthReporter{state: &channelHealthState{}}
			rt.newInboundChannel(ctx, boot, client, ws, reporter)
			send := func(id, chat, app, tenant, sender, body, mentions string) {
				t.Helper()
				raw := fmt.Sprintf(`{"schema":"2.0","header":{"event_id":"evt_%s","event_type":"im.message.receive_v1","create_time":"%d","app_id":%q,"tenant_key":%q},"event":{"sender":{"sender_id":{"open_id":%q},"sender_type":"user"},"message":{"chat_id":"oc_test","chat_type":%q,"message_id":%q,"message_type":"text","content":%q,"mentions":%s}}}`, id, time.Now().UnixMilli(), app, tenant, sender, chat, id, `{"text":"`+body+`"}`, mentions)
				if _, err := ws.EventHandler().Do(ctx, []byte(raw)); err != nil {
					t.Fatal(err)
				}
			}
			mentions := fmt.Sprintf(`[{"key":"@_user_1","id":{"open_id":%q},"name":"Bot"},{"key":"@_user_10","id":{"open_id":"ou_peer"},"name":"Alex","mentioned_type":"user"}]`, tc.mention)
			for range 2 {
				send("om_request", "group", boot.AppID, "tenant", "ou_user", "@_user_1 ping @_user_10", mentions)
			}
			send("foreign_app", "group", "different", "tenant", "ou_user", "@_user_1", mentions)
			send("foreign_tenant", "group", boot.AppID, "different", "ou_user", "@_user_1", mentions)
			if !tc.full {
				send("literal", "group", boot.AppID, "tenant", "ou_user", "@Bot ping", "[]")
				send("everyone", "group", boot.AppID, "tenant", "ou_user", "@_all", `[{"key":"@_all","name":"Bot"}]`)
			}
			if tc.wake {
				foreign := strings.Replace(mentions, `"name":"Bot"`, `"tenant_key":"different","name":"Bot"`, 1)
				send("foreign_target", "group", boot.AppID, "tenant", "ou_user", "@_user_1", foreign)
			}
			if tc.saved == self && tc.sdk == "" && tc.plugin == "" {
				send("self", "group", boot.AppID, "tenant", self, "@_user_1", mentions)
			}
			// Same SDK dispatch queue: reaching the private message proves all
			// earlier callbacks finished, including rejected and duplicate input.
			send("end", "p2p", boot.AppID, "tenant", "ou_user", "private", "[]")
			next := func() map[string]any {
				t.Helper()
				select {
				case p := <-payloads:
					return p
				case <-time.After(3 * time.Second):
					t.Fatal("dispatcher timed out")
					return nil
				}
			}
			if tc.forward {
				p := next()
				if p["external_message_id"] != "om_request" || p["mentioned_bot"] != tc.wake {
					t.Fatal("incorrect group routing")
				}
				if tc.wake {
					m := p["mentions"].([]any)
					if p["content"] != "ping @Alex" || len(m) != 1 || m[0].(map[string]any)["external_user_id"] != "ou_peer" {
						t.Fatal("self or peer mention normalization failed")
					}
				} else if p["content"] != "@Bot ping @Alex" {
					t.Fatal("another mention was stripped")
				}
			}
			if p := next(); p["external_message_id"] != "end" || p["content"] != "private" {
				t.Fatalf("unexpected message %v", p["external_message_id"])
			}
			if calls.Load() != 2 {
				t.Fatalf("identity requests=%d", calls.Load())
			}
			_, _, metadata := reporter.state.snapshot()
			live := tc.sdk
			if live == "" {
				live = tc.plugin
			}
			if metadata["bot_open_id"] != live {
				t.Fatal("health should publish only live identity")
			}
		})
	}
}

func TestFeishuBotIdentityRefresh(t *testing.T) {
	reporter := &channelHealthReporter{state: &channelHealthState{}}
	bot := inboundBotIdentity{fallback: "ou_saved", sdk: func(context.Context) *channeltypes.BotIdentity {
		return &channeltypes.BotIdentity{OpenID: "ou_current", Name: "Bot"}
	}}
	for _, id := range []string{"ou_saved", "ou_current"} {
		message := &channeltypes.NormalizedMessage{ChatType: "group", Mentions: []channeltypes.Mention{{OpenID: id}}}
		self, ok := bot.resolve(context.Background(), message, reporter)
		if !ok || self != "ou_current" || message.MentionedBot != (id == self) {
			t.Fatal("refresh retained stale identity")
		}
		bot.sdk = func(context.Context) *channeltypes.BotIdentity { return nil }
	}
	_, _, metadata := reporter.state.snapshot()
	if metadata["bot_open_id"] != "ou_current" {
		t.Fatal("refresh did not reach health")
	}
}
