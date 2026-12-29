package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	channeltypes "github.com/larksuite/oapi-sdk-go/v3/channel/types"
)

func TestInboundMessageKeepsOriginalText(t *testing.T) {
	client := lark.NewClient("inbound-message-test", "test-secret", lark.WithHttpClient(mockHTTPClient{do: func(req *http.Request) (*http.Response, error) {
		switch path := req.URL.Path; {
		case strings.Contains(path, "/auth/"):
			return mediaTestResponse(http.StatusOK, `{"code":0,"tenant_access_token":"test-token","expire":3600}`), nil
		case path == "/open-apis/wiki/v2/spaces/get_node":
			t.Errorf("inbound message unexpectedly called the document API: %s", path)
			return mediaTestResponse(http.StatusOK, `{"code":0,"data":{"node":{"obj_type":"docx","obj_token":"docx_one","title":"测试文档标题"}}}`), nil
		case path == "/open-apis/docx/v1/documents/docx_one/raw_content":
			t.Errorf("inbound message unexpectedly called the document API: %s", path)
			return mediaTestResponse(http.StatusOK, `{"code":0,"data":{"content":"测试文档正文"}}`), nil
		case path == "/open-apis/im/v1/chats/oc_inbound_message_test":
			return mediaTestResponse(http.StatusOK, `{"code":0,"data":{"name":"测试群"}}`), nil
		default:
			t.Errorf("unexpected Feishu API request: %s", path)
			return mediaTestResponse(http.StatusNotFound, `{"code":230008}`), nil
		}
	}}))
	t.Cleanup(func() { displayNameCache.Delete("chat:oc_inbound_message_test") })

	type inboundPayload struct {
		ChatType  string           `json:"chat_type"`
		Content   string           `json:"content"`
		Resources []map[string]any `json:"resources"`
	}
	requests := make(chan inboundPayload, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/api/channel-runtime/v1/instances/feishu/inbound-events" {
			http.Error(w, "unexpected runtime request", http.StatusNotFound)
			return
		}
		var payload inboundPayload
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			http.Error(w, "invalid payload", http.StatusBadRequest)
			return
		}
		select {
		case requests <- payload:
		default:
			http.Error(w, "duplicate inbound request", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	runtime := &runtimeClient{baseURL: server.URL, instanceID: "feishu", http: server.Client(), groupTopics: true}
	handler := runtime.inboundMessageHandler(client, []string{"oc_inbound_message_test"}, inboundBotIdentity{fallback: "ou_bot"}, &channelHealthReporter{state: &channelHealthState{}})

	for _, chatType := range []string{"p2p", "group"} {
		t.Run(chatType, func(t *testing.T) {
			for _, tc := range []struct {
				name, text string
			}{
				{name: "wiki with user text", text: "请看 https://team.feishu.cn/wiki/wiki_one?from=message#heading\n看完告诉我"},
				{name: "docx link only", text: "https://team.feishu.cn/docx/docx_one"},
				{name: "plain text", text: "你好，飞书"},
				{name: "external link", text: "请看 https://example.com/wiki/other"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if err := handler(context.Background(), &channeltypes.NormalizedMessage{
						ChatType: chatType, ChatID: "oc_inbound_message_test", EventID: "evt_inbound_message_test",
						Content: tc.text, RawContentType: "text", MentionedBot: chatType == "group",
					}); err != nil {
						t.Fatal(err)
					}
					select {
					case payload := <-requests:
						if payload.ChatType != chatType || payload.Content != tc.text {
							t.Fatalf("runtime received %s content %q, want %s content %q", payload.ChatType, payload.Content, chatType, tc.text)
						}
					default:
						t.Fatal("message was not forwarded to the runtime")
					}
				})
			}
		})
	}
	if err := handler(context.Background(), &channeltypes.NormalizedMessage{
		ChatType: "group", ChatID: "oc_inbound_message_test", EventID: "evt_listening_file",
		RawContentType: "file",
		Resources:      []channeltypes.Resource{{Type: "file", FileKey: "provider-key", FileName: "logs.bin"}},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case payload := <-requests:
		if len(payload.Resources) != 1 || payload.Resources[0]["file_name"] != "logs.bin" ||
			payload.Resources[0]["file_key"] != nil {
			t.Fatalf("listening file metadata=%v", payload.Resources)
		}
	default:
		t.Fatal("listening file did not reach the runtime")
	}
}

func TestOwnerWakeCollectsOnlyDirectMentions(t *testing.T) {
	client := lark.NewClient("test", "mock", lark.WithHttpClient(mockHTTPClient{do: func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "/auth/") {
			return mediaTestResponse(200, `{"code":0,"tenant_access_token":"mock","expire":3600}`), nil
		}
		return mediaTestResponse(200, `{"code":0,"data":{}}`), nil
	}}))
	events := make(chan map[string]any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Error(err)
		}
		events <- p
		w.WriteHeader(202)
	}))
	defer server.Close()
	rt := &runtimeClient{baseURL: server.URL, instanceID: "test", http: server.Client(), groupTopics: true}
	bot := inboundBotIdentity{wakeOwners: map[string]string{"oc_test": "ou_owner"}}
	fallback := &channeltypes.NormalizedMessage{ChatID: "oc_test", ChatType: "group", Mentions: []channeltypes.Mention{{Key: "@_user_1", UserID: "ou_owner"}}}
	if bot.ownerMention(fallback) || len(bot.inboundMentions(fallback, "")) != 0 {
		t.Fatal("user_id fallback treated as owner Open ID")
	}
	handler := rt.inboundMessageHandler(client, []string{"oc_test", "oc_other"}, bot, &channelHealthReporter{state: &channelHealthState{}})
	for _, tc := range []struct {
		key, chat string
		bot, full bool
	}{
		{"@_user_1", "oc_test", false, true}, {"@_all", "oc_test", false, false}, {"@all", "oc_test", false, false}, {"@_user_1", "oc_other", false, false}, {"@_user_1", "oc_test", true, false},
	} {
		m := inboundReplyMessage("om_parent", "")
		m.ChatType, m.ChatID, m.RawContentType = "group", tc.chat, "file"
		m.Mentions = []channeltypes.Mention{{Key: tc.key, OpenID: "ou_owner", IsBot: tc.bot}}
		m.Resources = []channeltypes.Resource{{Type: "file", FileName: "test.txt", FileKey: "test-file"}}
		if err := handler(context.Background(), m); err != nil {
			t.Fatal(err)
		}
		p := <-events
		file := p["resources"].([]any)[0].(map[string]any)
		if (p["reply_context"] != nil) != tc.full || (file["file_key"] == "test-file") != tc.full {
			t.Fatalf("wrong collection for %+v", tc)
		}
		if (tc.key == "@_all" || tc.key == "@all") && len(p["mentions"].([]any)) != 0 {
			t.Fatal("broadcast forwarded as direct mention")
		}
	}
}
