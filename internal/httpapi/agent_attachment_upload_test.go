package httpapi

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func uploadMCPFixture(t *testing.T, url, token, path string) domain.Attachment {
	t.Helper()
	call := coreMCPCallTool(t, url, token, "attachment_upload", map[string]any{"path": path})
	var result struct {
		OK         bool              `json:"ok"`
		Attachment domain.Attachment `json:"attachment"`
	}
	if call.Status != http.StatusOK || call.IsError || json.Unmarshal([]byte(call.Text), &result) != nil ||
		!result.OK || result.Attachment.ID == "" || result.Attachment.MessageID != "" {
		t.Fatalf("upload failed: %+v", call)
	}
	return result.Attachment
}

func TestAgentMCPAttachmentUploadAndBind(t *testing.T) {
	h := newCoreMCPHarness(t)
	task := createHardwareAPITask(t, h.database)
	root := t.TempDir()
	if err := h.database.UpdateTaskWorkspace(h.ctx, task.ID, root, "", "", "", time.Now().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	const name, payload = "测试 report.bin", "\x89PNG\r\n\x1a\nprivate-fixture-content"
	if err := os.WriteFile(filepath.Join(root, name), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	turn := createCoreTurn(t, h.database, task, "main", "batch-upload")
	token := h.issue(task.ID, turn.AgentID, turn.ID)
	url := h.server.URL + "/api/v1/agent/core/mcp"
	status, tools, _ := coreMCPToolsList(t, url, token)
	if status != http.StatusOK || !slices.Contains(tools, "attachment_upload") {
		t.Fatalf("missing upload tool: status=%d tools=%v", status, tools)
	}
	t.Logf("writable Main core tools/list: %s", strings.Join(tools, ", "))
	item := uploadMCPFixture(t, url, token, name)
	digest := sha256.Sum256([]byte(payload))
	if item.TaskID != task.ID || item.Name != name || item.Size != int64(len(payload)) ||
		item.MediaType != "image/png" || item.SHA256 != hex.EncodeToString(digest[:]) {
		t.Fatalf("uploaded metadata: %+v", item)
	}
	if content, err := h.database.AttachmentContent(item); err != nil || string(content) != payload {
		t.Fatalf("stored bytes=%d err=%v", len(content), err)
	}

	foreign := createCoreTaskInProject(t, h, task, "workspace-write")
	foreignTurn := createCoreTurn(t, h.database, foreign, "main", "batch-foreign")
	args := map[string]any{"attachment_ids": []string{item.ID}, "message": "see attachment"}
	if call := coreMCPCallTool(t, url, h.issue(foreign.ID, "main", foreignTurn.ID), "attachment_bind", args); !call.IsError {
		t.Fatalf("foreign Task bound the attachment: %+v", call)
	}
	if _, err := h.database.Attachment(h.ctx, foreign.ID, item.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign attachment lookup: %v", err)
	}
	if call := coreMCPCallTool(t, url, token, "attachment_bind", args); call.IsError || !strings.Contains(call.Text, item.ID) {
		t.Fatalf("Web binding: %+v", call)
	}
	stored, err := h.database.Attachment(h.ctx, task.ID, item.ID)
	if err != nil || stored.MessageID == "" {
		t.Fatalf("unbound Web attachment: %+v; %v", stored, err)
	}
	response := agentRequest(t, h.server.URL+"/api/v1/tasks/"+task.ID+"/attachments/"+item.ID, http.MethodGet, token, nil)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK || string(body) != payload {
		t.Fatalf("attachment download status=%d bytes=%d err=%v", response.StatusCode, len(body), err)
	}
}

func TestAgentMCPAttachmentUploadRejectsWindowsSSH(t *testing.T) {
	h := newCoreMCPHarness(t)
	task := createHardwareAPITask(t, h.database)
	bound, err := h.database.Workspace(h.ctx, task.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	bound.Locality, bound.Transport, bound.RootPath = "remote", "ssh", `C:\fixture`
	if err := h.database.UpdateWorkspaceConfig(h.ctx, bound); err != nil {
		t.Fatal(err)
	}
	bound.Platform = "windows/amd64"
	if err := h.database.UpdateWorkspaceDetection(h.ctx, bound); err != nil {
		t.Fatal(err)
	}
	turn := createCoreTurn(t, h.database, task, "main", "batch-windows-ssh")
	call := coreMCPCallTool(t, h.server.URL+"/api/v1/agent/core/mcp", h.issue(task.ID, turn.AgentID, turn.ID),
		"attachment_upload", map[string]string{"path": "report.txt"})
	if call.Status != http.StatusOK || !call.IsError || call.Text != "attachment_workspace_unsupported" {
		t.Fatalf("Windows SSH refusal: %+v", call)
	}
	items, err := h.database.ListTaskAttachmentsIncludingDrafts(h.ctx, task.ID)
	if err != nil || len(items) != 0 {
		t.Fatalf("Windows SSH upload left drafts: %v; err=%v", items, err)
	}
}

func TestAgentMCPAttachmentUploadRejectsInvalidRequests(t *testing.T) {
	h := newCoreMCPHarness(t)
	task := createHardwareAPITask(t, h.database)
	turn := createCoreTurn(t, h.database, task, "main", "batch-invalid-upload")
	token := h.issue(task.ID, turn.AgentID, turn.ID)
	url := h.server.URL + "/api/v1/agent/core/mcp"
	bound, err := h.database.Workspace(h.ctx, task.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	large, err := os.Create(filepath.Join(bound.RootPath, "oversize"))
	if err != nil {
		t.Fatal(err)
	}
	err = large.Truncate(store.MaxAttachmentBytes + 1)
	_ = large.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args map[string]any
		code string
	}{
		{map[string]any{"path": "name", "task_id": "other"}, "invalid_attachment_request"},
		{map[string]any{"path": "name", "content": "base64"}, "invalid_attachment_request"},
		{map[string]any{"path": "../outside"}, "invalid_attachment_path"},
		{map[string]any{"path": "missing"}, "attachment_source_unavailable"},
		{map[string]any{"path": "oversize"}, "invalid_attachment_size"},
	} {
		if call := coreMCPCallTool(t, url, token, "attachment_upload", tc.args); !call.IsError || call.Text != tc.code {
			t.Errorf("upload refusal: %+v, want %s", call, tc.code)
		}
	}
	readOnly := createCoreTaskInProject(t, h, task, "read-only")
	readOnlyTurn := createCoreTurn(t, h.database, readOnly, "main", "batch-readonly")
	retireCoreTurn(t, h.database, turn)
	sub := createCoreTurn(t, h.database, task, "sub", "batch-sub")
	for _, tc := range []struct {
		token  string
		status int
	}{
		{"", http.StatusUnauthorized},
		{token, http.StatusConflict},
		{h.issue(task.ID, "main", readOnlyTurn.ID), http.StatusForbidden},
		{h.issue(readOnly.ID, "main", readOnlyTurn.ID), http.StatusForbidden},
		{h.issue(task.ID, "sub", sub.ID), http.StatusForbidden},
	} {
		if call := coreMCPCallTool(t, url, tc.token, "attachment_upload", map[string]any{"path": "missing"}); call.Status != tc.status {
			t.Errorf("upload authorization status=%d want=%d", call.Status, tc.status)
		}
	}
	items, err := h.database.ListTaskAttachmentsIncludingDrafts(h.ctx, task.ID)
	if err != nil || len(items) != 0 {
		t.Fatalf("rejected uploads left drafts: %v; err=%v", items, err)
	}
}

func TestAgentMCPAttachmentUploadAndBoundChannelReply(t *testing.T) {
	h := newCoreMCPHarness(t)
	task := createHardwareAPITask(t, h.database)
	turn := createCoreTurn(t, h.database, task, "main", "batch-channel-attachment")
	seedControlChannel(t, h.database, task, turn, "active_route")
	route, err := h.database.ActiveChannelTaskRouteForTask(h.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	receipt, _, err := h.database.ReceiveChannelInbox(h.ctx, domain.ChannelInboxReceipt{
		ID: domain.NewID("channel_inbox"), InstanceID: route.InstanceID, ConversationID: route.ConversationID, State: "processed",
		EventType: "message", ExternalEventID: "attachment-request", PayloadDigest: "fixture",
		NormalizedPayload: map[string]any{"external_message_id": "request", "thread_id": "topic"}, ReceivedAt: now, ProcessedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{
		"channel_receipt_id": receipt.ID,
		"channel_context": map[string]any{
			"instance_id": route.InstanceID, "conversation_id": route.ConversationID,
			"endpoint": domain.ChannelEndpointGroupDigitalHuman, "thread_id": "topic",
			"route": map[string]any{"mode": "task_route", "target_task_id": task.ID, "route_id": route.ID},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	seedDocumentInbox(t, h, task, turn, "channel", "channel_group_message", string(raw), true)
	if _, err := h.database.AddConversationItem(h.ctx, domain.ConversationItem{
		TaskID: task.ID, RoundID: turn.RoundID, TurnID: turn.ID, AgentID: "owner", StreamAgentID: "main",
		Kind: "user_message", Category: "chat", Summary: "send file", Payload: payload, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	bound, err := h.database.Workspace(h.ctx, task.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	const name = "result.txt"
	if err := os.WriteFile(filepath.Join(bound.RootPath, name), []byte("fixture content"), 0o600); err != nil {
		t.Fatal(err)
	}
	channelService := channel.New(channel.Config{Store: h.database, App: h.service, DataDir: h.database.DataDir()})
	server := httptest.NewServer(New(Config{Store: h.database, App: h.service, AgentCapabilities: h.caps, Channels: channelService}).Handler())
	defer server.Close()
	token := h.issue(task.ID, turn.AgentID, turn.ID)
	item := uploadMCPFixture(t, server.URL+"/api/v1/agent/core/mcp", token, name)
	url := server.URL + "/api/v1/agent/channel/mcp"
	foreign := createCoreTaskInProject(t, h, task, "workspace-write")
	foreignDraft, err := h.database.CreateAttachment(h.ctx, foreign.ID, "foreign.txt", "text/plain", []byte("foreign"), now)
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"message": "the result", "inbound_receipt_id": receipt.ID, "attachment_ids": []string{foreignDraft.ID}}
	if call := coreMCPCallTool(t, url, token, "channel_reply", args); !call.IsError {
		t.Fatalf("channel accepted foreign attachment: %+v", call)
	}
	args["attachment_ids"] = []string{item.ID}
	// The second call is the same reply: it is reported as already given.
	for _, want := range []string{"Reply queued", "already given"} {
		if call := coreMCPCallTool(t, url, token, "channel_reply", args); call.IsError || !strings.Contains(call.Text, want) {
			t.Fatalf("channel reply: %+v", call)
		}
	}
	deliveries, err := h.database.ChannelDeliveries(h.ctx, route.InstanceID, 20)
	if err != nil {
		t.Fatal(err)
	}
	var textPart, filePart domain.ChannelDelivery
	count := 0
	for _, delivery := range deliveries {
		switch {
		case delivery.SemanticPayload["text"] == "the result":
			textPart = delivery
		case delivery.SemanticPayload["attachment_id"] == item.ID:
			filePart = delivery
		default:
			continue
		}
		count++
	}
	if count != 2 || textPart.ID == "" || filePart.ID == "" || textPart.StreamSequence+1 != filePart.StreamSequence ||
		filePart.State != "pending" || filePart.Attempts != 0 {
		t.Fatalf("channel outbox text=%+v file=%+v matching=%d", textPart, filePart, count)
	}
	stored, err := h.database.Attachment(h.ctx, task.ID, item.ID)
	if err != nil || stored.MessageID == "" {
		t.Fatalf("channel attachment binding: %+v err=%v", stored, err)
	}
}
