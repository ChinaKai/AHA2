package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/plugins/feishu/cloudread"
)

const writeTool = app.ChannelDocumentWriteToolName

func checkDocumentWriteError(t *testing.T, call coreMCPToolCall, code string) {
	t.Helper()
	if !call.IsError || !strings.HasPrefix(call.Text, code) {
		t.Fatalf("tool call = %#v, want %s", call, code)
	}
}

func TestChannelDocumentWriteMCPAttachmentSources(t *testing.T) {
	f := newDocumentMediaMCPFixture(t)
	bound, err := f.database.Workspace(f.ctx, f.task.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	root := f.task.TaskWorkspacePath
	if root == "" {
		root = bound.RootPath
	}
	if err := os.WriteFile(filepath.Join(root, "report.txt"), []byte("from path"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("report.txt", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".aha2-context", "runtime"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".aha2-context", "runtime", "internal"), []byte("protected"), 0600); err != nil {
		t.Fatal(err)
	}
	large, err := os.Create(filepath.Join(root, "large.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := large.Truncate(cloudread.MaxMediaBytes + 1); err != nil {
		large.Close()
		t.Fatal(err)
	}
	if err := large.Close(); err != nil {
		t.Fatal(err)
	}
	attachment, err := f.database.CreateAttachment(f.ctx, f.task.ID, "stored.txt", "text/plain", []byte("from attachment"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	otherTask := createCoreTaskInProject(t, f.coreMCPHarness, f.task, "workspace-write")
	foreign, err := f.database.CreateAttachment(f.ctx, otherTask.ID, "foreign.txt", "text/plain", []byte("from other Task"), time.Now())
	if err != nil {
		t.Fatal(err)
	}

	var mediaCalls atomic.Int32
	mockDocumentMediaOrigin(t, func(w http.ResponseWriter, r *http.Request) {
		const docBlocks = "/open-apis/docx/v1/documents/fixture-doc/blocks"
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST " + docBlocks + "/fixture-doc/children":
			fmt.Fprint(w, `{"code":0,"data":{"document_revision_id":2,"children":[{"block_id":"file","block_type":23}]}}`)
		case "POST /open-apis/drive/v1/medias/upload_all":
			if err := r.ParseMultipartForm(1024); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			defer r.MultipartForm.RemoveAll()
			file, _, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			defer file.Close()
			content, err := io.ReadAll(file)
			num := mediaCalls.Add(1)
			wantName, wantBytes := "report.txt", "from path"
			if num == 2 {
				wantName, wantBytes = "renamed.txt", "from attachment"
			}
			if err != nil || string(content) != wantBytes || r.FormValue("file_name") != wantName ||
				r.FormValue("size") != strconv.Itoa(len(wantBytes)) {
				t.Error("wrong multipart source, size or filename")
			}
			fmt.Fprint(w, `{"code":0,"data":{"file_token":"private-media"}}`)
		case "PATCH " + docBlocks + "/file":
			fmt.Fprint(w, `{"code":0,"data":{"document_revision_id":3}}`)
		default:
			t.Errorf("unexpected upload endpoint %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	})
	call := func(input map[string]any) coreMCPToolCall {
		t.Helper()
		input["kind"], input["token"], input["action"] = "docx", "fixture-doc", "upload_file"
		return coreMCPCallTool(t, f.channelURL, f.token, writeTool, input)
	}
	for _, source := range []map[string]any{
		{"path": "../outside"}, {"path": "link"}, {"path": ".aha2-context/runtime/internal"}, {"path": root},
		{"path": "report.txt", "attachment_id": attachment.ID}, {"path": "", "attachment_id": attachment.ID},
		{"attachment_id": foreign.ID}, {},
	} {
		checkDocumentWriteError(t, call(source), "channel_doc_write_invalid_arguments:")
	}
	checkDocumentWriteError(t, call(map[string]any{"path": "large.txt"}), "channel_doc_attachment_too_large:")
	if mediaCalls.Load() != 0 {
		t.Fatal("rejected path/attachment reached upload")
	}
	for _, source := range []map[string]any{{"path": "report.txt"}, {"attachment_id": attachment.ID, "file_name": "renamed.txt"}} {
		result := call(source)
		var response cloudread.WriteResult
		if result.IsError || json.Unmarshal([]byte(result.Text), &response) != nil || response.BlockID != "file" ||
			response.Revision == nil || *response.Revision != 3 || strings.Contains(result.Text, "private-media") {
			t.Fatalf("valid source rejected or leaked data: %#v", result)
		}
	}
	if mediaCalls.Load() != 2 {
		t.Fatalf("uploads = %d, want two", mediaCalls.Load())
	}
	audits, err := f.database.BrowserAuditEvents(f.ctx, writeTool, 20)
	if err != nil || len(audits) != 11 {
		t.Fatalf("audits = %d, err = %v", len(audits), err)
	}
	last := audits[0]
	if last.ResourceID != f.task.ID || last.Data["task_id"] != f.task.ID || last.Data["channel_instance_id"] != f.instance.ID ||
		last.Data["provider"] != "feishu" || last.Data["action"] != "upload_file" || last.Data["result_code"] != "ok" || len(last.Data) != 5 {
		t.Fatalf("wrong audit data: %+v", last)
	}
	if audits[2].Data["result_code"] != "channel_doc_attachment_too_large" {
		t.Fatalf("rejection not audited: %+v", audits[2])
	}
}

func TestPetChannelDocumentWriteMCPDispatch(t *testing.T) {
	f := newDocumentMediaMCPFixture(t)
	pet := createPetDomainHTTPTask(t, f.coreMCPHarness, f.task)
	turn := createCoreTurn(t, f.database, pet, "main", "pet-write")
	token := f.issue(pet.ID, turn.AgentID, turn.ID)
	url := strings.TrimSuffix(f.channelURL, "/agent/channel/mcp") + "/pet/mcp"
	mockDocumentMediaOrigin(t, func(w http.ResponseWriter, r *http.Request) {
		const doc = "/open-apis/docx/v1/documents/fixture-doc"
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET " + doc:
			fmt.Fprint(w, `{"code":0,"data":{"document":{"title":"Fixture"}}}`)
		case "GET " + doc + "/raw_content":
			fmt.Fprint(w, `{"code":0,"data":{"content":"Document contents"}}`)
		case "PATCH " + doc + "/blocks/text":
			fmt.Fprint(w, `{"code":0,"data":{"document_revision_id":10}}`)
		default:
			t.Errorf("unexpected pet upstream operation %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	assistant, err := f.database.EnsureOwnerAssistant(f.ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	setPermissions := func(viewTasks, manageChannels bool) {
		t.Helper()
		if err := f.database.UpdateOwnerPetPermissions(f.ctx, assistant.ID, viewTasks, false, false, false, false, false, manageChannels, false, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	checkTools := func(wantRead, wantWrite bool) {
		t.Helper()
		status, names, _ := coreMCPToolsList(t, url, token)
		if status != http.StatusOK || slices.Contains(names, app.ChannelDocumentToolName) != wantRead || slices.Contains(names, writeTool) != wantWrite {
			t.Fatalf("document tool discovery: status=%d names=%v, want read=%t write=%t", status, names, wantRead, wantWrite)
		}
	}
	checkWriteDenied := func() {
		t.Helper()
		for _, args := range []map[string]any{
			{"action": "list_blocks", "kind": "docx", "token": "fixture-doc"},
			{"action": "delete_blocks", "kind": "docx", "token": "fixture-doc", "start_index": 0, "end_index": 1},
		} {
			if call := coreMCPCallTool(t, url, token, writeTool, args); call.Status != http.StatusForbidden {
				t.Fatalf("pet %s must be denied: %#v", args["action"], call)
			}
		}
	}

	setPermissions(true, false)
	checkTools(true, false)
	checkWriteDenied()
	read := coreMCPCallTool(t, url, token, app.ChannelDocumentToolName, map[string]any{"kind": "docx", "token": "fixture-doc"})
	if read.IsError || !strings.Contains(read.Text, "Document contents") {
		t.Fatalf("view_tasks still grants document read: %#v", read)
	}

	setPermissions(false, true)
	checkTools(true, true)
	args := map[string]any{"action": "update_text", "kind": "docx", "token": "fixture-doc", "block_id": "text", "text": "pet edit"}
	call := coreMCPCallTool(t, url, token, writeTool, args)
	if call.IsError || !strings.Contains(call.Text, `"document_revision_id":10`) {
		t.Fatalf("pet cannot dispatch write: %#v", call)
	}
	checkDocumentWriteError(t, coreMCPCallTool(t, f.channelURL, token, writeTool, args), app.ErrAgentCallForbidden.Error())

	setCoreSnapshotPermissions(t, f.dbPath, pet.RuntimeConfigSnapshotID, `{"filesystem":"read-only","approval":"never"}`)
	checkTools(true, false)
	checkWriteDenied()
	setPermissions(false, false)
	checkTools(false, false)
	checkWriteDenied()
}

func TestChannelDocumentWriteMCPRequiresGroupPermission(t *testing.T) {
	f := newDocumentMediaMCPFixture(t)
	now := time.Now().UTC()
	conversation := domain.ChannelConversation{
		ID: "write-conversation", InstanceID: f.instance.ID, EndpointID: f.endpoint.ID,
		ScopeKeyVersion: 1, ScopeKey: "doc-write-test", Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := f.database.CreateChannelConversation(f.ctx, conversation, domain.ChannelSession{
		ID: "write-session", ConversationID: conversation.ID, Generation: 1, Mode: "task_route", Status: "active", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	route, err := f.database.ActivateOwnerChannelTaskRoute(f.ctx, f.instance.ID, conversation.ID, f.task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := f.database.BindChannelOwnerIdentity(f.ctx, domain.ChannelIdentityLink{
		ID: "write-owner", InstanceID: f.instance.ID, OwnerID: f.instance.OwnerID,
		ExternalUserID: "owner-open", Role: "owner", Status: "active", LinkedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	seedChannelInput := func(turn domain.Turn, receiptID, actorID, role string, bot, live bool) {
		t.Helper()
		provenance := map[string]any{
			"instance_id": f.instance.ID, "conversation_id": conversation.ID, "endpoint": f.endpoint.Kind,
			"inbound_receipt_id": receiptID,
			"route":              map[string]any{"mode": "task_route", "target_task_id": f.task.ID, "route_id": route.ID},
			"actor":              map[string]any{"identity_link_id": actorID, "role": role, "is_owner": role == "owner", "is_bot": bot, "display_name": "Fixture"},
		}
		raw, err := json.Marshal(map[string]any{"channel_receipt_id": receiptID, "channel_context": provenance})
		if err != nil {
			t.Fatal(err)
		}
		// Older channel paths also label non-owner messages "owner_message".
		seedDocumentInbox(t, f.coreMCPHarness, f.task, turn, "owner", "owner_message", string(raw), live)
	}

	var writes atomic.Int32
	mockDocumentMediaOrigin(t, func(w http.ResponseWriter, r *http.Request) {
		const blocks = "/open-apis/docx/v1/documents/fixture-doc/blocks"
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET " + blocks:
			fmt.Fprint(w, `{"code":0,"data":{"items":[{"block_id":"fixture-doc","block_type":1,"children":["text"]},{"block_id":"text","parent_id":"fixture-doc","block_type":2}]}}`)
		case "PATCH " + blocks + "/text":
			writes.Add(1)
			fmt.Fprint(w, `{"code":0,"data":{"document_revision_id":3}}`)
		default:
			t.Errorf("unexpected write endpoint %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	})
	args := map[string]any{"action": "update_text", "kind": "docx", "token": "fixture-doc", "block_id": "text", "text": "updated"}
	seedChannelInput(f.turn, "message-owner", owner.ID, "owner", false, false)
	if call := coreMCPCallTool(t, f.channelURL, f.token, writeTool, args); call.IsError {
		t.Fatalf("verified owner channel request blocked: %#v", call)
	}
	seedChannelInput(f.turn, "bot-live", "external-bot", "participant", true, true)
	checkDocumentWriteError(t, coreMCPCallTool(t, f.channelURL, f.token, writeTool, args), "channel_doc_permission_required:")
	retireCoreTurn(t, f.database, f.turn)

	memberTurn := createCoreTurn(t, f.database, f.task, "main", "batch-document-member")
	memberToken := f.issue(f.task.ID, memberTurn.AgentID, memberTurn.ID)
	seedChannelInput(memberTurn, "member-message", "group-member", "participant", false, false)
	checkDocumentWriteError(t, coreMCPCallTool(t, f.channelURL, memberToken, writeTool, args), "channel_doc_permission_required:")
	listed := coreMCPCallTool(t, f.channelURL, memberToken, writeTool, map[string]string{"action": "list_blocks", "kind": "docx", "token": "fixture-doc"})
	if listed.IsError || !strings.Contains(listed.Text, `"index":0`) {
		t.Fatalf("group preflight list_blocks = %#v", listed)
	}
	asked := coreMCPCallTool(t, f.channelURL, memberToken, "channel_request_permission", map[string]string{
		"action": "update Feishu document", "scope": "fixture-doc, text block", "reason": "fix wording",
		"inbound_receipt_id": "member-message",
	})
	if asked.IsError {
		t.Fatalf("group permission request = %+v", asked)
	}
	checkDocumentWriteError(t, coreMCPCallTool(t, f.channelURL, memberToken, writeTool, args), "channel_doc_permission_required:")
	if writes.Load() != 1 {
		t.Fatalf("logged %d upstream writes, want just the owner's write", writes.Load())
	}
}
