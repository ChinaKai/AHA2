package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	lark "github.com/larksuite/oapi-sdk-go/v3"
)

// The core HTTP test replays these exact envelopes through the runtime endpoint.
func TestFeishuWebhookWakeDispatcher(t *testing.T) {
	ctx := context.Background()
	boot := bootstrap{AppID: "cli_mock", AppSecret: "mock", ProviderTenantID: "tenant", GroupMessageAllowlist: []string{"oc_a"}, GroupWakeBots: map[string]string{"oc_a": "ou_backup"}}
	if err := json.Unmarshal([]byte(`{"feishu_bot_mention_proof":true,"group_wake_owners":{"oc_a":"ou_owner"}}`), &boot); err != nil {
		t.Fatal(err)
	}
	reactions := make(chan string, 16)
	client := lark.NewClient(boot.AppID, boot.AppSecret, lark.WithHttpClient(mockHTTPClient{do: func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(r.URL.Path, "/auth/"):
			return mediaTestResponse(200, `{"code":0,"tenant_access_token":"mock","expire":3600}`), nil
		case r.URL.Path == "/open-apis/bot/v3/info":
			return mediaTestResponse(200, `{"code":0,"bot":{"open_id":"ou_main","app_name":"Main"}}`), nil
		case strings.HasSuffix(r.URL.Path, "/reactions"):
			reactions <- r.URL.Path
		}
		return mediaTestResponse(200, `{"code":0,"data":{}}`), nil
	}}))
	events := make(chan map[string]any, 24)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Error(err)
		}
		events <- p
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true, "feishu_wake": p["external_message_id"] == "om_backup"})
	}))
	defer server.Close()
	rt := &runtimeClient{baseURL: server.URL, instanceID: "multi-source-instance", groupTopics: true, http: server.Client()}
	_, ws := newFeishuClients(boot)
	rt.newInboundChannel(ctx, boot, client, ws, &channelHealthReporter{state: &channelHealthState{}})
	send := func(id, text, mentions, extra string) {
		t.Helper()
		raw := fmt.Sprintf(`{"schema":"2.0","header":{"event_id":"evt_%s","event_type":"im.message.receive_v1","create_time":"%d","app_id":"cli_mock","tenant_key":"tenant"},"event":{"sender":{"sender_id":{"open_id":"ou_actor"},"sender_type":"user"},"message":{"chat_id":"oc_a","chat_type":"group","message_id":"om_%s","create_time":"1767225600000","message_type":"text","content":%q,"mentions":[%s]%s}}}`, id, time.Now().UnixMilli(), id, `{"text":"`+text+` ping"}`, mentions, extra)
		if _, err := ws.EventHandler().Do(ctx, []byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	const main = `{"key":"@_user_1","id":{"open_id":"ou_main"},"name":"Main","mentioned_type":"bot"}`
	const backup = `{"key":"@_user_2","id":{"open_id":"ou_backup"},"name":"@@Fallback","mentioned_type":"bot"}`
	for range 2 {
		send("dual", "@_user_1 @_user_2", main+","+backup, "")
		send("backup", "@_user_2", backup, "")
		send("primary", "@_user_1", main, "")
	}
	send("fallback_id", "@_user_1 @_user_2", main+","+strings.Replace(backup, `"open_id":"ou_backup"`, `"user_id":"ou_impostor"`, 1), "")
	send("literal", "@@@Fallback", "", "")
	send("user", "@_user_2", strings.Replace(backup, `"bot"`, `"user"`, 1), "")
	send("missing", "@_user_2", strings.Replace(backup, "open_id", "user_id", 1), "")
	send("other", "@_user_2", strings.Replace(backup, "ou_backup", "ou_other", 1), "")
	send("foreign", "@_user_2", strings.Replace(backup, `"name"`, `"tenant_key":"other","name"`, 1), "")
	send("stale", "@_user_2", backup, `,"parent_id":"om_quote"`)
	next := func() map[string]any {
		t.Helper()
		select {
		case p := <-events:
			return p
		case <-time.After(4 * time.Second):
			t.Fatal("dispatcher timed out")
			return nil
		}
	}
	data, err := os.ReadFile("testdata/webhook_wake.json")
	var expected []map[string]any
	if err != nil || json.Unmarshal(data, &expected) != nil {
		t.Fatal("bad fixture")
	}
	for _, want := range expected {
		got := next()
		// SDK freshness filtering requires a current event time.
		if _, err := time.Parse(time.RFC3339Nano, got["occurred_at"].(string)); err != nil {
			t.Fatal(err)
		}
		got["occurred_at"] = want["occurred_at"]
		if !reflect.DeepEqual(got, want) {
			t.Errorf("unexpected plugin envelope: %#v", got)
		}
	}
	for _, id := range []string{"literal", "user", "missing", "other", "foreign", "stale"} {
		p := next()
		if p["external_message_id"] != "om_"+id || p["mentioned_bot"] != false || (p["feishu_wake"] != nil) != (id == "stale") {
			t.Fatalf("unexpected wake: %#v", p)
		}
		if id == "stale" && p["reply_context"] == nil {
			t.Fatal("dropped quoted context")
		}
	}
	const owner = `{"key":"@_user_3","id":{"open_id":"ou_owner"},"name":"Owner","mentioned_type":"user"}`
	send("owner", "@_user_3", owner, `,"parent_id":"om_parent"`)
	send("owner_main", "@_user_3 @_user_1", owner+","+main, "")
	send("owner_backup", "@_user_3 @_user_2", owner+","+backup, "")
	for _, id := range []string{"owner", "owner_main", "owner_backup"} {
		p := next()
		if p["external_message_id"] != "om_"+id || p["mentioned_bot"] != (id == "owner_main") || (p["feishu_wake"] != nil) != (id == "owner_backup") || p["mentioned_owner"] != nil {
			t.Fatalf("wrong priority for %s", id)
		}
		if id == "owner" && p["reply_context"] == nil {
			t.Fatal("owner mention lost reply")
		}
	}
	seen := map[string]bool{}
	for range 5 {
		select {
		case path := <-reactions:
			seen[path] = true
		case <-time.After(time.Second):
			t.Fatal("missing reaction")
		}
	}
	for _, id := range []string{"dual", "primary", "backup", "fallback_id", "owner_main"} {
		if !seen["/open-apis/im/v1/messages/om_"+id+"/reactions"] {
			t.Fatalf("unexpected reactions: %v", seen)
		}
	}
	select {
	case <-reactions:
		t.Fatal("unexpected extra reaction")
	case <-time.After(50 * time.Millisecond):
	}
}
