package httpapi

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// A Task bound to the Owner private chat and a group. The Turn starts from
// the Owner's Web or from the private chat; while it runs, the Owner writes
// in topic 1 of the group and a member in topic 2, both through the live
// inbox. Document calls name the message they act for and are judged by it,
// against a mock document service that counts the reads and writes that
// reach it: the Owner's topic and the private chat read and write, the
// member reads and needs an approval to write. A call that names nothing is
// refused with the messages to choose from before any request is made.
func TestDocumentCallsForGroupMessagesThatJoinAWebOrPrivateChatTurn(t *testing.T) {
	for _, start := range []string{"web", "private-chat"} {
		t.Run(start, func(t *testing.T) {
			f := newDocumentMediaMCPFixture(t)
			now := time.Now().UTC()
			raw, err := sql.Open("sqlite", f.dbPath+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			if _, err := raw.ExecContext(f.ctx, `INSERT INTO channel_endpoints(id,instance_id,kind,enabled,config_json,created_at,updated_at) VALUES(?,?,?,1,'{}',?,?)`,
				"document-dm-endpoint", f.instance.ID, domain.ChannelEndpointAssistantDM, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
				t.Fatal(err)
			}
			conversations := map[string]domain.ChannelConversation{}
			routes := map[string]domain.ChannelTaskRoute{}
			for _, key := range []string{"group", "dm"} {
				endpointID := f.endpoint.ID
				if key == "dm" {
					endpointID = "document-dm-endpoint"
				}
				conversation := domain.ChannelConversation{
					ID: "live-start-" + key, InstanceID: f.instance.ID, EndpointID: endpointID,
					ScopeKeyVersion: 1, ScopeKey: "live-start-" + key, Status: "active", CreatedAt: now, UpdatedAt: now,
				}
				if err := f.database.CreateChannelConversation(f.ctx, conversation, domain.ChannelSession{
					ID: "live-start-session-" + key, ConversationID: conversation.ID, Generation: 1, Mode: "task_route", Status: "active", StartedAt: now,
				}); err != nil {
					t.Fatal(err)
				}
				route, err := f.database.ActivateOwnerChannelTaskRoute(f.ctx, f.instance.ID, conversation.ID, f.task.ID, now)
				if err != nil {
					t.Fatal(err)
				}
				conversations[key], routes[key] = conversation, route
			}
			owner, err := f.database.BindChannelOwnerIdentity(f.ctx, domain.ChannelIdentityLink{
				ID: "live-start-owner", InstanceID: f.instance.ID, OwnerID: f.instance.OwnerID,
				ExternalUserID: "owner-open", Role: "owner", Status: "active", LinkedAt: now,
			})
			if err != nil {
				t.Fatal(err)
			}
			turn, token := f.turn, f.token
			seed := func(key, receiptID, thread, actorID, role string, live bool) {
				t.Helper()
				endpoint := f.endpoint.Kind
				if key == "dm" {
					endpoint = domain.ChannelEndpointAssistantDM
				}
				raw, err := json.Marshal(map[string]any{"channel_receipt_id": receiptID, "channel_context": map[string]any{
					"instance_id": f.instance.ID, "conversation_id": conversations[key].ID, "endpoint": endpoint,
					"inbound_receipt_id": receiptID, "thread_id": thread,
					"route": map[string]any{"mode": "task_route", "target_task_id": f.task.ID, "route_id": routes[key].ID},
					"actor": map[string]any{"identity_link_id": actorID, "role": role, "is_owner": role == "owner", "is_bot": false, "display_name": "Fixture"},
				}})
				if err != nil {
					t.Fatal(err)
				}
				seedDocumentInbox(t, f.coreMCPHarness, f.task, turn, "owner", "owner_message", string(raw), live)
			}
			receipts := []string{"group-owner-topic-1", "group-member-topic-2"}
			if start == "private-chat" {
				// The fixture's Turn started from the Web; this one starts
				// from a private-chat message.
				retireCoreTurn(t, f.database, f.turn)
				turn = createCoreTurn(t, f.database, f.task, "main", "batch-live-start-dm")
				token = f.issue(f.task.ID, turn.AgentID, turn.ID)
				seed("dm", "dm-start", "", owner.ID, "owner", false)
				receipts = append([]string{"dm-start"}, receipts...)
			}
			seed("group", "group-owner-topic-1", "omt-1", owner.ID, "owner", true)
			seed("group", "group-member-topic-2", "omt-2", "group-member", "participant", true)

			var reads, writes atomic.Int32
			mockDocumentMediaOrigin(t, func(w http.ResponseWriter, r *http.Request) {
				const doc = "/open-apis/docx/v1/documents/fixture-doc"
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "GET " + doc:
					fmt.Fprint(w, `{"code":0,"data":{"document":{"title":"Fixture"}}}`)
				case "GET " + doc + "/raw_content":
					fmt.Fprintf(w, `{"code":0,"data":{"content":"Document contents read %d"}}`, reads.Add(1))
				case "GET " + doc + "/blocks":
					fmt.Fprint(w, `{"code":0,"data":{"items":[{"block_id":"fixture-doc","block_type":1,"children":["text"]},{"block_id":"text","parent_id":"fixture-doc","block_type":2}]}}`)
				case "PATCH " + doc + "/blocks/text":
					fmt.Fprintf(w, `{"code":0,"data":{"document_revision_id":%d}}`, 100+writes.Add(1))
				default:
					t.Errorf("unexpected document operation %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			call := func(tool, receiptID string) coreMCPToolCall {
				t.Helper()
				args := map[string]any{"kind": "docx", "token": "fixture-doc"}
				if tool == writeTool {
					args["action"], args["block_id"], args["text"] = "update_text", "text", "updated by "+receiptID
				}
				if receiptID != "" {
					args["inbound_receipt_id"] = receiptID
				}
				return coreMCPCallTool(t, f.channelURL, token, tool, args)
			}

			for _, tool := range []string{app.ChannelDocumentToolName, writeTool} {
				got := call(tool, "")
				if !got.IsError || !strings.Contains(got.Text, "inbound_receipt_id") {
					t.Fatalf("unnamed %s = %#v", tool, got)
				}
				for _, receiptID := range receipts {
					if !strings.Contains(got.Text, receiptID) {
						t.Fatalf("unnamed %s does not list %s: %s", tool, receiptID, got.Text)
					}
				}
				t.Logf("evidence start=%s tool=%s receipt=none -> refused, lists %v", start, tool, receipts)
			}
			if reads.Load() != 0 || writes.Load() != 0 {
				t.Fatalf("an unnamed call reached the document service: reads=%d writes=%d", reads.Load(), writes.Load())
			}
			for index, receiptID := range receipts {
				want := fmt.Sprintf("Document contents read %d", index+1)
				if got := call(app.ChannelDocumentToolName, receiptID); got.IsError || !strings.Contains(got.Text, want) {
					t.Fatalf("read for %s = %#v, want %q", receiptID, got, want)
				}
				t.Logf("evidence start=%s tool=%s receipt=%s -> content %q", start, app.ChannelDocumentToolName, receiptID, want)
			}
			revision := 100
			for _, receiptID := range receipts {
				got := call(writeTool, receiptID)
				if receiptID == "group-member-topic-2" {
					checkDocumentWriteError(t, got, "channel_doc_permission_required:")
					t.Logf("evidence start=%s tool=%s receipt=%s -> channel_doc_permission_required, no upstream write", start, writeTool, receiptID)
					continue
				}
				revision++
				want := fmt.Sprintf(`"document_revision_id":%d`, revision)
				if got.IsError || !strings.Contains(got.Text, want) {
					t.Fatalf("write for %s = %#v, want %s", receiptID, got, want)
				}
				t.Logf("evidence start=%s tool=%s receipt=%s -> revision %d", start, writeTool, receiptID, revision)
			}
			if int(reads.Load()) != len(receipts) || int(writes.Load()) != len(receipts)-1 {
				t.Fatalf("document service saw reads=%d writes=%d", reads.Load(), writes.Load())
			}
		})
	}
}
