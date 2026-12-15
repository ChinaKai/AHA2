package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	channeltypes "github.com/larksuite/oapi-sdk-go/v3/channel/types"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

func TestInboundGetReaction(t *testing.T) {
	for _, tc := range []struct {
		name, chatType, sender, thread, response string
		mentioned, reaction                      bool
	}{
		{name: "group mention", chatType: "group", sender: "user", mentioned: true, reaction: true, response: `{"code":0}`},
		{name: "direct message", chatType: "p2p", sender: "user", reaction: true, response: `{"code":0}`},
		{name: "topic mention", chatType: "group", sender: "user", thread: "omt_fixture", mentioned: true, reaction: true, response: `{"code":0}`},
		{name: "topic no mention", chatType: "group", sender: "user", thread: "omt_fixture"},
		{name: "listen only", chatType: "group", sender: "user"},
		{name: "bot mention", chatType: "group", sender: "bot", mentioned: true},
		{name: "provider failure", chatType: "group", sender: "user", mentioned: true, reaction: true, response: `{"code":231002}`},
		{name: "already exists", chatType: "group", sender: "user", mentioned: true, reaction: true, response: `{"code":231015}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const messageID = "om_get_fixture"
			reactionCalls := make(chan struct{}, 3)
			inbound := make(chan string, 2)
			release := make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/open-apis/auth/v3/tenant_access_token/internal":
					_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"test-token","expire":3600}`))
				case "/open-apis/im/v1/messages/" + messageID + "/reactions":
					var body struct {
						ReactionType struct {
							EmojiType string `json:"emoji_type"`
						} `json:"reaction_type"`
					}
					if req.Method != http.MethodPost || json.NewDecoder(req.Body).Decode(&body) != nil ||
						body.ReactionType.EmojiType != "Get" {
						t.Errorf("invalid reaction request %s %s: %+v", req.Method, req.URL.Path, body)
					}
					reactionCalls <- struct{}{}
					<-release
					_, _ = w.Write([]byte(tc.response))
				case "/api/channel-runtime/v1/instances/feishu/inbound-events":
					var body struct {
						MessageID string `json:"external_message_id"`
					}
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					inbound <- body.MessageID
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte(`{"ok":true}`))
				default:
					t.Errorf("unexpected request %s", req.URL.Path)
					http.NotFound(w, req)
				}
			}))
			defer server.Close()
			defer unblock()
			client := lark.NewClient("reaction-test", "test-secret", lark.WithOpenBaseUrl(server.URL), lark.WithHttpClient(server.Client()))
			runtime := &runtimeClient{baseURL: server.URL, instanceID: "feishu", http: server.Client(), groupTopics: true}
			handler := runtime.inboundMessageHandler(client, []string{""}, inboundBotIdentity{fallback: "ou_bot"}, &channelHealthReporter{state: &channelHealthState{}})

			for _, eventID := range []string{"first-event", "duplicate-event"} {
				done := make(chan error, 1)
				go func() {
					done <- handler(context.Background(), &channeltypes.NormalizedMessage{
						ChatType: tc.chatType, MessageID: messageID, EventID: eventID, MentionedBot: tc.mentioned,
						RawEvent: &larkim.P2MessageReceiveV1{Event: &larkim.P2MessageReceiveV1Data{
							Sender:  &larkim.EventSender{SenderType: &tc.sender},
							Message: &larkim.EventMessage{ThreadId: &tc.thread},
						}},
					})
				}()
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("reaction request blocked inbound")
				}
				if got := <-inbound; got != messageID {
					t.Fatalf("runtime received %q, want %q", got, messageID)
				}
			}
			if tc.reaction {
				select {
				case <-reactionCalls:
				case <-time.After(2 * time.Second):
					t.Fatal("missing reaction request")
				}
			}
			unblock()
			select {
			case <-reactionCalls:
				t.Fatal("unexpected reaction request")
			case <-time.After(30 * time.Millisecond):
			}
		})
	}
}

func TestReceiptReactionCacheExpires(t *testing.T) {
	var cache receiptReactions
	now := time.Now()
	if !cache.claim("first", now) || cache.claim("first", now.Add(time.Second)) ||
		!cache.claim("first", now.Add(receiptReactionTTL)) || len(cache.expires) != 1 {
		t.Fatalf("unexpected reaction cache contents: %v", cache.expires)
	}
}

func TestReceiptReactionHasDeadline(t *testing.T) {
	client := lark.NewClient("reaction-deadline-test", "test-secret", lark.WithHttpClient(mockHTTPClient{do: func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "/auth/") {
			return mediaTestResponse(http.StatusOK, `{"code":0,"tenant_access_token":"test-token","expire":3600}`), nil
		}
		deadline, ok := req.Context().Deadline()
		if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 3*time.Second {
			t.Errorf("unexpected reaction deadline: %v (present: %t)", deadline, ok)
		}
		return nil, errors.New("fixture transport failure")
	}}))
	sendReceiptReaction(context.Background(), client, "om_deadline_fixture")
}
