# task-879 评审包

基线 `9c9f021`，实现 `077f191376585695cedbe3080b5d610af91ffe5a`，分支 `aha/task_5d42cc34bd195797d989`。本文件单独提交。

## 调用链

`mcpRuntimeForTurn → aha2_core.attachment_upload({"path":"output/report.pdf"}) → UploadAgentAttachment → RunnerFor / StreamWorkspaceAttachment → CreateAgentAttachmentUpload`。可写普通 Task 的 Main 传入 worktree 相对路径，inplace 使用 Workspace 根。Unix/Windows 逐段打开目录句柄，POSIX SSH/WSL 在执行主机运行 Python 3。拒绝遍历、链接、受管路径和非普通文件，允许本 Agent 的 scratch。单文件 1 字节至 200 MiB。

来源成功结束才返回 EOF。存储流式写临时文件和计算 SHA-256，清理失败残片，在写事务里重验 Turn，再进入现有 blob 和 Task 附件表。HTTP multipart 保留原端点和响应。Web 用 `attachment_bind`，渠道用 `channel_reply(attachment_ids)`。中英文协议同步更新。

## 实测

Linux amd64、Go 1.27.4。六包定向检查、上传 race 检查和账本门禁通过。

```sh
go test ./internal/{workspace,store,httpapi,app,backend,prompt} -run 'Attachment|CoreMCPRuntimeInjection|MCPConfigMatrix|AgyMCP|TaskChannelRouteAPI|AgentCoreMCP|PetCoverage|MCPToolCatalog|AgentChannelMCP|ChannelDocumentMCPDispatch|PetChannelTurnUsesEveryChannelTool|PetDomainRuntimeUsesCurrentBindingsPermissionsAndMode' -count=1
go test -race ./internal/{workspace,store,httpapi} -run 'Test(WorkspaceAttachmentUpload|SSHAttachmentUpload|AgentAttachmentUploadFailure|AgentMCPAttachmentUpload)' -count=1
go run ./cmd/aha-pet-coverage
```

- Linux 本机和回环 SSH 测试服务通过二进制、路径边界、FIFO、链接及大小检查。模拟远端部分输出后异常退出。存储验证断流及 Turn 失效无草稿或 blob 残留。
- MCP 实测 worktree 优先、哈希、MIME、Web 绑定及下载、跨 Task/权限拒绝和 200 MiB + 1 字节拒绝。渠道 outbox 实测文本和文件按序入队、重试幂等。HTTP 和宠物旧入口回归通过。
- Windows amd64、Darwin arm64、Linux armv7 工作区包交叉编译通过。首轮全包中的渠道账本漂移、宠物 core 数量断言已核对基线并修正，定向复跑通过。以下两项全包失败在基线复现，未改其业务代码。`TestProviderAvailabilityMatchesChatRuntime`、`TestOwnerAssistantRollsFailedPetStartBackToDraft`。

### 实际运行时 core 工具（已脱敏）

Codex 0.168.0 实跑 app-server，`mcpServerStatus/list` 返回以下集合，`mcpServer/tool/call` 得到 ID。agy 用模拟 ACP 客户端走真实 AHA adapter 和 MCP 代理，`tools/list` 得到同样集合、上传返回 ID，ACP 侧无 bearer。

```text
attachment_bind, attachment_materialize, attachment_upload, capabilities, inbox_wait, memory_update, progress, task_get, task_list, task_message
```

Claude Code 2.1.333 实跑 AHA adapter，回环 Anthropic SSE mock 看到以下集合，收到含附件 ID 的工具结果。

```text
mcp__aha2_core__attachment_bind, mcp__aha2_core__attachment_materialize, mcp__aha2_core__attachment_upload, mcp__aha2_core__capabilities, mcp__aha2_core__inbox_wait, mcp__aha2_core__memory_update, mcp__aha2_core__progress, mcp__aha2_core__task_get, mcp__aha2_core__task_list, mcp__aha2_core__task_message
```

## 缺口

未实跑 agy 原生 CLI、独立远程 OpenSSH 主机、本机 Windows、WSL 和 macOS。Windows SSH 暂不支持。Codex 仅靠旧式 SSH 反向隧道时沿用现有 MCP 地址限制。渠道验证到 outbox，未真实外发。

## 完整 diff

`git diff --binary --unified=0 9c9f021 077f191`。可在实现提交上提取代码块，用 `git apply --reverse --check --unidiff-zero` 验证。

````diff
diff --git a/docs/pet-mcp/coverage.tsv b/docs/pet-mcp/coverage.tsv
index 40b4ffc..ee491f6 100644
--- a/docs/pet-mcp/coverage.tsv
+++ b/docs/pet-mcp/coverage.tsv
@@ -242 +242 @@ POST /api/v1/agent/channel/handoffs	httpapi	internal/httpapi/server.go	createAge
-POST /api/v1/agent/channel/mcp	httpapi	internal/httpapi/server.go	agentChannelMCP	agent_turn	v2:d29e0f78bd61	none	Agent token; Turn capability and per-domain gate in the handler; channel_doc_read requires a live Main Turn on an active ordinary Task private or group route	MCP JSON-RPC transport only; every tool it serves is a row of task-mcp-tools.tsv or the pet tool catalog	internal/httpapi/channel_mcp_test.go:TestAgentChannelMCPRequiresCapabilityAndExposesOnlyTwoTools; internal/httpapi/agent_pet_channel_turn_test.go:TestPetChannelTurnUsesEveryChannelToolThroughARealTaskRoute; internal/httpapi/channel_mcp_test.go:TestChannelDocumentMCPDispatch	transport_na
+POST /api/v1/agent/channel/mcp	httpapi	internal/httpapi/server.go	agentChannelMCP	agent_turn	v2:010808c977d7	none	Agent token; Turn capability and per-domain gate in the handler; channel_doc_read requires a live Main Turn on an active ordinary Task private or group route	MCP JSON-RPC transport only; every tool it serves is a row of task-mcp-tools.tsv or the pet tool catalog	internal/httpapi/channel_mcp_test.go:TestAgentChannelMCPRequiresCapabilityAndExposesOnlyTwoTools; internal/httpapi/agent_pet_channel_turn_test.go:TestPetChannelTurnUsesEveryChannelToolThroughARealTaskRoute; internal/httpapi/channel_mcp_test.go:TestChannelDocumentMCPDispatch; internal/httpapi/agent_attachment_upload_test.go:TestAgentMCPAttachmentUploadAndBoundChannelReply	transport_na
diff --git a/docs/pet-mcp/task-mcp-tools.tsv b/docs/pet-mcp/task-mcp-tools.tsv
index 082088f..a4f8ac3 100644
--- a/docs/pet-mcp/task-mcp-tools.tsv
+++ b/docs/pet-mcp/task-mcp-tools.tsv
@@ -27,0 +28 @@ aha2_core.attachment_materialize	same tool via the aha2_core server injected int
+aha2_core.attachment_upload	Pet Turns use their existing multipart upload and attachment_bind	ordinary writable Task Main and a live Turn for workspace uploads	internal/httpapi/agent_attachment_upload_test.go:TestAgentMCPAttachmentUploadAndBind; internal/httpapi/agent_pet_shared_control_test.go:TestPetUploadsAndBindsOwnTurnAttachment	mode_gated
diff --git a/internal/app/agent_attachment.go b/internal/app/agent_attachment.go
index 3f9536d..aca8562 100644
--- a/internal/app/agent_attachment.go
+++ b/internal/app/agent_attachment.go
@@ -6,0 +7 @@ import (
+	"io"
@@ -8,0 +10,3 @@ import (
+	"github.com/ChinaKai/AHA2/internal/agentapi"
+	"github.com/ChinaKai/AHA2/internal/domain"
+	"github.com/ChinaKai/AHA2/internal/store"
@@ -51 +55 @@ func (s *Service) MaterializeAgentAttachment(ctx context.Context, call AgentCall
-	boundWorkspace, err := s.store.Workspace(ctx, call.Task.WorkspaceID)
+	boundWorkspace, workDir, err := s.agentAttachmentWorkspace(ctx, call.Task)
@@ -54,0 +59,34 @@ func (s *Service) MaterializeAgentAttachment(ctx context.Context, call AgentCall
+	result, err := workspace.MaterializeScratchAttachment(ctx, boundWorkspace, workDir, call.Task.ID, call.Turn.AgentID, file, item.Size, item.SHA256, limit)
+	return AgentAttachmentMaterialization{ScratchAttachment: result, MediaType: item.MediaType}, err
+}
+
+func (s *Service) UploadAgentAttachment(ctx context.Context, claims agentapi.Claims, relativePath string) (domain.Attachment, error) {
+	call, err := s.agentWriteCallContext(ctx, claims)
+	if err != nil {
+		return domain.Attachment{}, err
+	}
+	if call.Task.ID == petTaskID {
+		return domain.Attachment{}, ErrAgentCallForbidden
+	}
+	bound, workDir, err := s.agentAttachmentWorkspace(ctx, call.Task)
+	if err != nil || bound.ReadOnly {
+		return domain.Attachment{}, workspace.ErrAttachmentUploadSource
+	}
+	var result domain.Attachment
+	err = workspace.StreamWorkspaceAttachment(ctx, bound, workDir, call.Task.ID, call.Turn.AgentID, relativePath, store.MaxAttachmentBytes,
+		func(ctx context.Context, name string, reader io.Reader) error {
+			var err error
+			result, err = s.store.CreateAgentAttachmentUpload(ctx, call.Task.ID, call.Turn.ID, name, reader, s.now().UTC())
+			return err
+		})
+	if errors.Is(err, store.ErrAttachmentTurnInactive) {
+		err = ErrAgentTurnInactive
+	}
+	return result, err
+}
+
+func (s *Service) agentAttachmentWorkspace(ctx context.Context, task domain.Task) (domain.Workspace, string, error) {
+	boundWorkspace, err := s.store.Workspace(ctx, task.WorkspaceID)
+	if err != nil {
+		return domain.Workspace{}, "", err
+	}
@@ -58 +96 @@ func (s *Service) MaterializeAgentAttachment(ctx context.Context, call AgentCall
-			return AgentAttachmentMaterialization{}, workspace.ErrScratchAttachmentDestination
+			return domain.Workspace{}, "", errors.New("workspace SSH credential unavailable")
@@ -62 +100 @@ func (s *Service) MaterializeAgentAttachment(ctx context.Context, call AgentCall
-	workDir := call.Task.TaskWorkspacePath
+	workDir := task.TaskWorkspacePath
@@ -66,2 +104 @@ func (s *Service) MaterializeAgentAttachment(ctx context.Context, call AgentCall
-	result, err := workspace.MaterializeScratchAttachment(ctx, boundWorkspace, workDir, call.Task.ID, call.Turn.AgentID, file, item.Size, item.SHA256, limit)
-	return AgentAttachmentMaterialization{ScratchAttachment: result, MediaType: item.MediaType}, err
+	return boundWorkspace, workDir, nil
diff --git a/internal/app/agent_pet_domains.go b/internal/app/agent_pet_domains.go
index 885dc42..4c3d8c6 100644
--- a/internal/app/agent_pet_domains.go
+++ b/internal/app/agent_pet_domains.go
@@ -23 +23 @@ func coreMCPNamesForTask(task domain.Task, write bool) []string {
-		if name != "task_message" {
+		if name != "task_message" && name != "attachment_upload" {
diff --git a/internal/app/agent_pet_domains_test.go b/internal/app/agent_pet_domains_test.go
index c48a1bc..550a0b5 100644
--- a/internal/app/agent_pet_domains_test.go
+++ b/internal/app/agent_pet_domains_test.go
@@ -37 +37 @@ func TestPetDomainRuntimeUsesCurrentBindingsPermissionsAndMode(t *testing.T) {
-	if len(mcpDomainTools(allowed, hardwareMCPName)) != 7 || len(mcpDomainTools(allowed, coreMCPName)) != 7 || len(mcpDomainTools(allowed, knowledgeMCPName)) != 2 {
+	if len(mcpDomainTools(allowed, hardwareMCPName)) != 7 || len(mcpDomainTools(allowed, coreMCPName)) != 8 || len(mcpDomainTools(allowed, knowledgeMCPName)) != 2 {
@@ -41,2 +41,2 @@ func TestPetDomainRuntimeUsesCurrentBindingsPermissionsAndMode(t *testing.T) {
-		if name == "mcp__aha2_core__task_message" {
-			t.Fatal("peer tool widened pet management")
+		if name == "mcp__aha2_core__task_message" || name == "mcp__aha2_core__attachment_upload" {
+			t.Fatalf("ordinary Task tool widened pet management: %s", name)
diff --git a/internal/app/mcp.go b/internal/app/mcp.go
index b99e1e5..761f117 100644
--- a/internal/app/mcp.go
+++ b/internal/app/mcp.go
@@ -127,0 +128 @@ func (s *Service) coreMCPDetail() domain.MCPServer {
+		"attachment_upload":      "按相对路径流式上传 Task 工作区里的文件，返回供本 Task 使用的附件 ID；可写普通 Task 的 Main 专用。",
diff --git a/internal/app/mcp_runtime.go b/internal/app/mcp_runtime.go
index 1937919..ae099c8 100644
--- a/internal/app/mcp_runtime.go
+++ b/internal/app/mcp_runtime.go
@@ -95 +95 @@ var coreMCPWriteToolNames = []string{
-	"memory_update", "progress", "task_message", "attachment_bind",
+	"memory_update", "progress", "task_message", "attachment_upload", "attachment_bind",
diff --git a/internal/app/mcp_runtime_test.go b/internal/app/mcp_runtime_test.go
index db8d40a..59ea3c5 100644
--- a/internal/app/mcp_runtime_test.go
+++ b/internal/app/mcp_runtime_test.go
@@ -275,0 +276 @@ func TestCoreMCPRuntimeInjectionScopesTools(t *testing.T) {
+			t.Logf("runtime core MCP allowlist: %s", strings.Join(got, ", "))
diff --git a/internal/httpapi/agent_attachment_upload_test.go b/internal/httpapi/agent_attachment_upload_test.go
new file mode 100644
index 0000000..9f2c1b4
--- /dev/null
+++ b/internal/httpapi/agent_attachment_upload_test.go
@@ -0,0 +1,239 @@
+package httpapi
+
+import (
+	"crypto/sha256"
+	"database/sql"
+	"encoding/hex"
+	"encoding/json"
+	"errors"
+	"io"
+	"net/http"
+	"net/http/httptest"
+	"os"
+	"path/filepath"
+	"slices"
+	"strings"
+	"testing"
+	"time"
+
+	"github.com/ChinaKai/AHA2/internal/channel"
+	"github.com/ChinaKai/AHA2/internal/domain"
+	"github.com/ChinaKai/AHA2/internal/store"
+)
+
+func uploadMCPFixture(t *testing.T, url, token, path string) domain.Attachment {
+	t.Helper()
+	call := coreMCPCallTool(t, url, token, "attachment_upload", map[string]any{"path": path})
+	var result struct {
+		OK         bool              `json:"ok"`
+		Attachment domain.Attachment `json:"attachment"`
+	}
+	if call.Status != http.StatusOK || call.IsError || json.Unmarshal([]byte(call.Text), &result) != nil ||
+		!result.OK || result.Attachment.ID == "" || result.Attachment.MessageID != "" {
+		t.Fatalf("upload failed: %+v", call)
+	}
+	return result.Attachment
+}
+
+func TestAgentMCPAttachmentUploadAndBind(t *testing.T) {
+	h := newCoreMCPHarness(t)
+	task := createHardwareAPITask(t, h.database)
+	root := t.TempDir()
+	if err := h.database.UpdateTaskWorkspace(h.ctx, task.ID, root, "", "", "", time.Now().Format(time.RFC3339Nano)); err != nil {
+		t.Fatal(err)
+	}
+	const name, payload = "测试 report.bin", "\x89PNG\r\n\x1a\nprivate-fixture-content"
+	if err := os.WriteFile(filepath.Join(root, name), []byte(payload), 0o600); err != nil {
+		t.Fatal(err)
+	}
+	turn := createCoreTurn(t, h.database, task, "main", "batch-upload")
+	token := h.issue(task.ID, turn.AgentID, turn.ID)
+	url := h.server.URL + "/api/v1/agent/core/mcp"
+	status, tools, _ := coreMCPToolsList(t, url, token)
+	if status != http.StatusOK || !slices.Contains(tools, "attachment_upload") {
+		t.Fatalf("missing upload tool: status=%d tools=%v", status, tools)
+	}
+	t.Logf("writable Main core tools/list: %s", strings.Join(tools, ", "))
+	item := uploadMCPFixture(t, url, token, name)
+	digest := sha256.Sum256([]byte(payload))
+	if item.TaskID != task.ID || item.Name != name || item.Size != int64(len(payload)) ||
+		item.MediaType != "image/png" || item.SHA256 != hex.EncodeToString(digest[:]) {
+		t.Fatalf("uploaded metadata: %+v", item)
+	}
+	if content, err := h.database.AttachmentContent(item); err != nil || string(content) != payload {
+		t.Fatalf("stored bytes=%d err=%v", len(content), err)
+	}
+
+	foreign := createCoreTaskInProject(t, h, task, "workspace-write")
+	foreignTurn := createCoreTurn(t, h.database, foreign, "main", "batch-foreign")
+	args := map[string]any{"attachment_ids": []string{item.ID}, "message": "see attachment"}
+	if call := coreMCPCallTool(t, url, h.issue(foreign.ID, "main", foreignTurn.ID), "attachment_bind", args); !call.IsError {
+		t.Fatalf("foreign Task bound the attachment: %+v", call)
+	}
+	if _, err := h.database.Attachment(h.ctx, foreign.ID, item.ID); !errors.Is(err, sql.ErrNoRows) {
+		t.Fatalf("foreign attachment lookup: %v", err)
+	}
+	if call := coreMCPCallTool(t, url, token, "attachment_bind", args); call.IsError || !strings.Contains(call.Text, item.ID) {
+		t.Fatalf("Web binding: %+v", call)
+	}
+	stored, err := h.database.Attachment(h.ctx, task.ID, item.ID)
+	if err != nil || stored.MessageID == "" {
+		t.Fatalf("unbound Web attachment: %+v; %v", stored, err)
+	}
+	response := agentRequest(t, h.server.URL+"/api/v1/tasks/"+task.ID+"/attachments/"+item.ID, http.MethodGet, token, nil)
+	defer response.Body.Close()
+	body, err := io.ReadAll(response.Body)
+	if err != nil || response.StatusCode != http.StatusOK || string(body) != payload {
+		t.Fatalf("attachment download status=%d bytes=%d err=%v", response.StatusCode, len(body), err)
+	}
+}
+
+func TestAgentMCPAttachmentUploadRejectsInvalidRequests(t *testing.T) {
+	h := newCoreMCPHarness(t)
+	task := createHardwareAPITask(t, h.database)
+	turn := createCoreTurn(t, h.database, task, "main", "batch-invalid-upload")
+	token := h.issue(task.ID, turn.AgentID, turn.ID)
+	url := h.server.URL + "/api/v1/agent/core/mcp"
+	bound, err := h.database.Workspace(h.ctx, task.WorkspaceID)
+	if err != nil {
+		t.Fatal(err)
+	}
+	large, err := os.Create(filepath.Join(bound.RootPath, "oversize"))
+	if err != nil {
+		t.Fatal(err)
+	}
+	err = large.Truncate(store.MaxAttachmentBytes + 1)
+	_ = large.Close()
+	if err != nil {
+		t.Fatal(err)
+	}
+	for _, tc := range []struct {
+		args map[string]any
+		code string
+	}{
+		{map[string]any{"path": "name", "task_id": "other"}, "invalid_attachment_request"},
+		{map[string]any{"path": "name", "content": "base64"}, "invalid_attachment_request"},
+		{map[string]any{"path": "../outside"}, "invalid_attachment_path"},
+		{map[string]any{"path": "missing"}, "attachment_source_unavailable"},
+		{map[string]any{"path": "oversize"}, "invalid_attachment_size"},
+	} {
+		if call := coreMCPCallTool(t, url, token, "attachment_upload", tc.args); !call.IsError || call.Text != tc.code {
+			t.Errorf("upload refusal: %+v, want %s", call, tc.code)
+		}
+	}
+	readOnly := createCoreTaskInProject(t, h, task, "read-only")
+	readOnlyTurn := createCoreTurn(t, h.database, readOnly, "main", "batch-readonly")
+	retireCoreTurn(t, h.database, turn)
+	sub := createCoreTurn(t, h.database, task, "sub", "batch-sub")
+	for _, tc := range []struct {
+		token  string
+		status int
+	}{
+		{"", http.StatusUnauthorized},
+		{token, http.StatusConflict},
+		{h.issue(task.ID, "main", readOnlyTurn.ID), http.StatusForbidden},
+		{h.issue(readOnly.ID, "main", readOnlyTurn.ID), http.StatusForbidden},
+		{h.issue(task.ID, "sub", sub.ID), http.StatusForbidden},
+	} {
+		if call := coreMCPCallTool(t, url, tc.token, "attachment_upload", map[string]any{"path": "missing"}); call.Status != tc.status {
+			t.Errorf("upload authorization status=%d want=%d", call.Status, tc.status)
+		}
+	}
+	items, err := h.database.ListTaskAttachmentsIncludingDrafts(h.ctx, task.ID)
+	if err != nil || len(items) != 0 {
+		t.Fatalf("rejected uploads left drafts: %v; err=%v", items, err)
+	}
+}
+
+func TestAgentMCPAttachmentUploadAndBoundChannelReply(t *testing.T) {
+	h := newCoreMCPHarness(t)
+	task := createHardwareAPITask(t, h.database)
+	turn := createCoreTurn(t, h.database, task, "main", "batch-channel-attachment")
+	seedControlChannel(t, h.database, task, turn, "active_route")
+	route, err := h.database.ActiveChannelTaskRouteForTask(h.ctx, task.ID)
+	if err != nil {
+		t.Fatal(err)
+	}
+	now := time.Now()
+	receipt, _, err := h.database.ReceiveChannelInbox(h.ctx, domain.ChannelInboxReceipt{
+		ID: domain.NewID("channel_inbox"), InstanceID: route.InstanceID, ConversationID: route.ConversationID, State: "processed",
+		EventType: "message", ExternalEventID: "attachment-request", PayloadDigest: "fixture",
+		NormalizedPayload: map[string]any{"external_message_id": "request", "thread_id": "topic"}, ReceivedAt: now, ProcessedAt: now,
+	})
+	if err != nil {
+		t.Fatal(err)
+	}
+	payload := map[string]any{
+		"channel_receipt_id": receipt.ID,
+		"channel_context": map[string]any{
+			"instance_id": route.InstanceID, "conversation_id": route.ConversationID,
+			"endpoint": domain.ChannelEndpointGroupDigitalHuman, "thread_id": "topic",
+			"route": map[string]any{"mode": "task_route", "target_task_id": task.ID},
+		},
+	}
+	raw, err := json.Marshal(payload)
+	if err != nil {
+		t.Fatal(err)
+	}
+	seedDocumentInbox(t, h, task, turn, "channel", "channel_group_message", string(raw), true)
+	if _, err := h.database.AddConversationItem(h.ctx, domain.ConversationItem{
+		TaskID: task.ID, RoundID: turn.RoundID, TurnID: turn.ID, AgentID: "owner", StreamAgentID: "main",
+		Kind: "user_message", Category: "chat", Summary: "send file", Payload: payload, CreatedAt: now,
+	}); err != nil {
+		t.Fatal(err)
+	}
+	bound, err := h.database.Workspace(h.ctx, task.WorkspaceID)
+	if err != nil {
+		t.Fatal(err)
+	}
+	const name = "result.txt"
+	if err := os.WriteFile(filepath.Join(bound.RootPath, name), []byte("fixture content"), 0o600); err != nil {
+		t.Fatal(err)
+	}
+	channelService := channel.New(channel.Config{Store: h.database, App: h.service, DataDir: h.database.DataDir()})
+	server := httptest.NewServer(New(Config{Store: h.database, App: h.service, AgentCapabilities: h.caps, Channels: channelService}).Handler())
+	defer server.Close()
+	token := h.issue(task.ID, turn.AgentID, turn.ID)
+	item := uploadMCPFixture(t, server.URL+"/api/v1/agent/core/mcp", token, name)
+	url := server.URL + "/api/v1/agent/channel/mcp"
+	foreign := createCoreTaskInProject(t, h, task, "workspace-write")
+	foreignDraft, err := h.database.CreateAttachment(h.ctx, foreign.ID, "foreign.txt", "text/plain", []byte("foreign"), now)
+	if err != nil {
+		t.Fatal(err)
+	}
+	args := map[string]any{"message": "the result", "inbound_receipt_id": receipt.ID, "attachment_ids": []string{foreignDraft.ID}}
+	if call := coreMCPCallTool(t, url, token, "channel_reply", args); !call.IsError {
+		t.Fatalf("channel accepted foreign attachment: %+v", call)
+	}
+	args["attachment_ids"] = []string{item.ID}
+	for range 2 {
+		if call := coreMCPCallTool(t, url, token, "channel_reply", args); call.IsError || !strings.Contains(call.Text, "Reply queued") {
+			t.Fatalf("channel reply: %+v", call)
+		}
+	}
+	deliveries, err := h.database.ChannelDeliveries(h.ctx, route.InstanceID, 20)
+	if err != nil {
+		t.Fatal(err)
+	}
+	var textPart, filePart domain.ChannelDelivery
+	count := 0
+	for _, delivery := range deliveries {
+		switch {
+		case delivery.SemanticPayload["text"] == "the result":
+			textPart = delivery
+		case delivery.SemanticPayload["attachment_id"] == item.ID:
+			filePart = delivery
+		default:
+			continue
+		}
+		count++
+	}
+	if count != 2 || textPart.ID == "" || filePart.ID == "" || textPart.StreamSequence+1 != filePart.StreamSequence ||
+		filePart.State != "pending" || filePart.Attempts != 0 {
+		t.Fatalf("channel outbox text=%+v file=%+v matching=%d", textPart, filePart, count)
+	}
+	stored, err := h.database.Attachment(h.ctx, task.ID, item.ID)
+	if err != nil || stored.MessageID == "" {
+		t.Fatalf("channel attachment binding: %+v err=%v", stored, err)
+	}
+}
diff --git a/internal/httpapi/agent_core_mcp.go b/internal/httpapi/agent_core_mcp.go
index 53c03d9..ca6ebdd 100644
--- a/internal/httpapi/agent_core_mcp.go
+++ b/internal/httpapi/agent_core_mcp.go
@@ -4,0 +5 @@ import (
+	"context"
@@ -15,0 +17,2 @@ import (
+	"github.com/ChinaKai/AHA2/internal/store"
+	"github.com/ChinaKai/AHA2/internal/workspace"
@@ -19 +22 @@ import (
-// carries Task metadata and short messages; attachments use the upload API.
+// carries Task metadata, short messages and attachment references.
@@ -346,0 +350,35 @@ func (s *Server) callAgentCoreMCPTool(writer http.ResponseWriter, request *http.
+	case "attachment_upload":
+		var args struct {
+			Path string `json:"path"`
+		}
+		if err := decodeCoreToolArguments(input.Arguments, &args); err != nil {
+			auditResult = "invalid"
+			toolError("invalid_attachment_request")
+			return
+		}
+		item, err := s.app.UploadAgentAttachment(request.Context(), claims, args.Path)
+		if err != nil {
+			auditResult = "error"
+			switch {
+			case errors.Is(err, workspace.ErrAttachmentUploadPath):
+				toolError("invalid_attachment_path")
+			case errors.Is(err, workspace.ErrAttachmentUploadSource):
+				toolError("attachment_source_unavailable")
+			case errors.Is(err, workspace.ErrAttachmentUploadSize), errors.Is(err, store.ErrInvalidAttachmentSize):
+				toolError("invalid_attachment_size")
+			case errors.Is(err, workspace.ErrAttachmentUploadUnsupported):
+				toolError("attachment_workspace_unsupported")
+			case errors.Is(err, workspace.ErrAttachmentUploadInterrupted), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), errors.Is(err, io.ErrUnexpectedEOF):
+				toolError("attachment_transfer_interrupted")
+			case errors.Is(err, app.ErrAgentCallForbidden), errors.Is(err, app.ErrAgentReadOnly), errors.Is(err, app.ErrAgentTurnInactive):
+				fail(err)
+			default:
+				toolError("create_attachment_failed")
+			}
+			return
+		}
+		s.audit(request, "agent.attachment.upload", "attachment", item.ID, map[string]any{
+			"task_id": call.Task.ID, "turn_id": call.Turn.ID, "media_type": item.MediaType, "size": item.Size,
+		})
+		respondJSON(map[string]any{"ok": true, "attachment": item})
+
@@ -599,0 +638,13 @@ func coreMCPTools() []mcpTool {
+		{
+			Name: "attachment_upload",
+			Description: "Stream a non-empty regular file (up to 200 MiB) from the current Task workspace. " +
+				"Returns attachment.id and metadata for attachment_bind or channel_reply. Ordinary writable Task Main only.",
+			InputSchema: map[string]any{
+				"type": "object",
+				"properties": map[string]any{
+					"path": map[string]any{"type": "string", "minLength": 1, "maxLength": workspace.MaxAttachmentUploadPath,
+						"description": "Task workspace-relative file path using forward slashes. Links are rejected."},
+				},
+				"required": []string{"path"}, "additionalProperties": false,
+			},
+		},
@@ -603 +654 @@ func coreMCPTools() []mcpTool {
-				"Task. Main Agent only. Upload stays on the HTTP attachment API.",
+				"Task. Main Agent only.",
diff --git a/internal/httpapi/agent_pet_shared_control_test.go b/internal/httpapi/agent_pet_shared_control_test.go
index 4f5b6e7..891ee4e 100644
--- a/internal/httpapi/agent_pet_shared_control_test.go
+++ b/internal/httpapi/agent_pet_shared_control_test.go
@@ -335,0 +336,7 @@ func TestPetUploadsAndBindsOwnTurnAttachment(t *testing.T) {
+	status, names, _ := coreMCPToolsList(t, url, token)
+	if status != http.StatusOK || coreMCPNameIncluded(names, "attachment_upload") {
+		t.Fatalf("ordinary Task upload exposed to pet: status=%d tools=%v", status, names)
+	}
+	if call := coreMCPCallTool(t, url, token, "attachment_upload", map[string]string{"path": "pet-note.txt"}); call.Status != http.StatusForbidden {
+		t.Fatalf("ordinary Task upload accepted a pet call: %+v", call)
+	}
diff --git a/internal/prompt/attachment_protocol_test.go b/internal/prompt/attachment_protocol_test.go
index 2d0ab2c..44904c7 100644
--- a/internal/prompt/attachment_protocol_test.go
+++ b/internal/prompt/attachment_protocol_test.go
@@ -45 +45 @@ func TestAttachmentProtocolIsRequiredAcrossTasksAndChannels(t *testing.T) {
-		for _, backend := range []string{"codex", "claude"} {
+		for _, backend := range []string{"codex", "claude", "agy"} {
@@ -55,0 +56,3 @@ func TestAttachmentProtocolIsRequiredAcrossTasksAndChannels(t *testing.T) {
+					if backend == "agy" {
+						input.AgentAPIURL = ""
+					}
@@ -75 +78,2 @@ func TestAttachmentProtocolIsRequiredAcrossTasksAndChannels(t *testing.T) {
-							if !strings.Contains(resource.Content, "Upload alone does not publish") {
+							if !strings.Contains(resource.Content, "Upload alone does not publish") ||
+								!strings.Contains(resource.Content, "aha2_core.attachment_upload") {
@@ -80,2 +84,2 @@ func TestAttachmentProtocolIsRequiredAcrossTasksAndChannels(t *testing.T) {
-					if !foundResource {
-						t.Fatal("Task API resource missing")
+					if foundResource != (backend != "agy") {
+						t.Fatalf("Task API resource availability = %t for %s", foundResource, backend)
@@ -108,0 +113 @@ func TestAttachmentProtocolIncludesPublicationAndReceiptBoundaries(t *testing.T)
+		"aha2_core.attachment_upload", "aha2_core.attachment_bind", "aha2_channel.channel_reply",
diff --git a/internal/prompt/templates/protocol-attachment-delivery.md b/internal/prompt/templates/protocol-attachment-delivery.md
index 052ba60..04d0d00 100644
--- a/internal/prompt/templates/protocol-attachment-delivery.md
+++ b/internal/prompt/templates/protocol-attachment-delivery.md
@@ -3 +3 @@ Attachments: they require the actual file bytes inside the permitted Task worksp
-Read the `attachment-protocol.md` entry in the Available context list for the upload, binding, and receipt procedure before sending an image or file: file bytes are uploaded over HTTP only, and binding them to a message can use the `attachment_bind` MCP tool.
+Before sending an image or file, read `attachment-protocol.md` under Available context. Use `attachment_upload` with a workspace-relative path when the tool is available, then send the returned ID as described there.
diff --git a/internal/prompt/templates/resource-agent-api.md b/internal/prompt/templates/resource-agent-api.md
index cabbad7..fb895ab 100644
--- a/internal/prompt/templates/resource-agent-api.md
+++ b/internal/prompt/templates/resource-agent-api.md
@@ -14 +14 @@ AHA exposes one Task-scoped control plane two ways, behind the same server-side
-| `aha2_core` | `inbox_wait`, `progress`, `memory_update`, `attachment_bind`, `task_get`, `task_list`, `task_message`, `capabilities` | Turn state |
+| `aha2_core` | `inbox_wait`, `progress`, `memory_update`, `attachment_upload`, `attachment_bind`, `task_get`, `task_list`, `task_message`, `capabilities` | Turn state |
@@ -19 +19 @@ AHA exposes one Task-scoped control plane two ways, behind the same server-side
-Which servers a Turn receives depends on the Task; a Sub Agent or a read-only Turn sees only the read tools. HTTP only: uploading attachment bytes, creating Tasks, creating or updating Skills, and channel contact messages that are not a reply.
+Which servers a Turn receives depends on the Task; a Sub Agent or a read-only Turn sees only the read tools. Use `attachment_upload` for a file already in the Task workspace. Direct multipart uploads, creating Tasks, creating or updating Skills, and channel contact messages outside a reply use HTTP.
diff --git a/internal/prompt/templates/resource-attachment-protocol.md b/internal/prompt/templates/resource-attachment-protocol.md
index 91c7322..bf1e952 100644
--- a/internal/prompt/templates/resource-attachment-protocol.md
+++ b/internal/prompt/templates/resource-attachment-protocol.md
@@ -7 +7 @@ This is the complete procedure for attaching a file to an AHA message. Read it w
-For a new upload, prepare the actual file bytes inside the permitted Task workspace.
+Prepare the file inside the current Task workspace. A writable ordinary Task's Main can use the same upload tool in Codex, Claude, or agy.
@@ -9 +9 @@ For a new upload, prepare the actual file bytes inside the permitted Task worksp
-1. Upload the file with `POST /api/v1/agent/turn/attachments` as multipart/form-data with one `file` field.
+1. Call `aha2_core.attachment_upload` with a workspace-relative `path`, for example `{"path":"output/report.pdf"}`. Use forward slashes. The runner streams a regular file of 1 byte to 200 MiB. It rejects symlinks, hard links, `.git` and `.aha2-worktrees`. Within `.aha2-context`, use this Agent's scratch for deliverables.
@@ -11 +11 @@ For a new upload, prepare the actual file bytes inside the permitted Task worksp
-3. Publish a message with `POST /api/v1/agent/turn/messages`, including that ID in `attachment_ids`, and verify success.
+3. For Web delivery, call `aha2_core.attachment_bind` with the ID in `attachment_ids` and optional `message`. Verify success.
@@ -14,0 +15,4 @@ Upload alone does not publish a message; generated previews, descriptions, Markd
+Supported runners are native Unix and Windows, WSL, and POSIX SSH. WSL and POSIX SSH require Python 3 on the execution host.
+
+Existing HTTP clients with Agent API access can still upload using `POST /api/v1/agent/turn/attachments` as multipart/form-data with one `file` field, then post the ID in `attachment_ids` using `POST /api/v1/agent/turn/messages`.
+
@@ -32 +36 @@ The server gives transferred attachments new IDs in the target Task and returns
-Channel attachments are sent with the final reply, not as group progress updates. Attachment IDs must come from this Turn's Task attachment upload API; text and native image/file deliveries are ordered and share the same idempotent request.
+For a bound channel reply, include this Task's uploaded IDs in `aha2_channel.channel_reply` using `attachment_ids`. Send them with the final reply. Text and native image/file deliveries are ordered and share the same idempotent request.
diff --git a/internal/prompt/templates/zh-CN/protocol-attachment-delivery.md b/internal/prompt/templates/zh-CN/protocol-attachment-delivery.md
index b7704ef..3ed761a 100644
--- a/internal/prompt/templates/zh-CN/protocol-attachment-delivery.md
+++ b/internal/prompt/templates/zh-CN/protocol-attachment-delivery.md
@@ -3 +3 @@
-发送图片或文件前，先读“可用上下文”里的 `attachment-protocol.md`，按其中的上传、绑定和回执流程做：文件字节只能通过 HTTP 上传，绑定到消息可以用 MCP 工具 `attachment_bind`。
+发送图片或文件前，先读“可用上下文”里的 `attachment-protocol.md`。如果有 `attachment_upload`，用工作区相对路径上传，再按文中的流程发送返回的附件 ID。
diff --git a/internal/prompt/templates/zh-CN/resource-attachment-protocol.md b/internal/prompt/templates/zh-CN/resource-attachment-protocol.md
index db1e4b8..b163aad 100644
--- a/internal/prompt/templates/zh-CN/resource-attachment-protocol.md
+++ b/internal/prompt/templates/zh-CN/resource-attachment-protocol.md
@@ -7 +7 @@
-上传新文件前，在允许的 Task 工作区内准备好实际文件。
+先在当前 Task 工作区准备好文件。可写普通 Task 的 Main 在 Codex、Claude、agy 中使用同一个上传工具。
@@ -9 +9 @@
-1. 使用 `POST /api/v1/agent/turn/attachments` 以 multipart/form-data 上传文件，包含一个 `file` 字段。
+1. 调用 `aha2_core.attachment_upload`，传入工作区相对路径 `path`，例如 `{"path":"output/report.pdf"}`。路径用正斜杠。runner 在执行主机上流式读取 1 字节到 200 MiB 的普通文件，拒绝符号链接、硬链接、`.git` 和 `.aha2-worktrees`。`.aha2-context` 里可以上传当前 Agent 的 scratch 文件。
@@ -11 +11 @@
-3. 使用 `POST /api/v1/agent/turn/messages` 发布消息，把该 ID 放进 `attachment_ids`，并验证成功。
+3. 发到 Web 时，调用 `aha2_core.attachment_bind`，把 ID 放进 `attachment_ids`，可附带 `message`。确认绑定成功。
@@ -14,0 +15,4 @@
+支持本机 Unix 和 Windows、WSL，以及 POSIX SSH。WSL 和 POSIX SSH 的执行主机需要 Python 3。
+
+已有 Agent API 访问权限的 HTTP 客户端仍可用 `POST /api/v1/agent/turn/attachments` 上传 multipart/form-data，包含一个 `file` 字段，再用 `POST /api/v1/agent/turn/messages` 把 ID 放进 `attachment_ids`。
+
@@ -32 +36 @@
-渠道附件随最终回复发送，而不是作为群组进度更新。附件 ID 必须来自本 Turn 的 Task 附件上传 API；文本和原生图片/文件投递按顺序执行，并共享同一个幂等请求。
+回复已绑定的渠道时，把本 Task 上传得到的 ID 放进 `aha2_channel.channel_reply` 的 `attachment_ids`，随最终回复发出。文本和渠道原生图片、文件按顺序投递，共用同一个幂等请求。
diff --git a/internal/store/attachments.go b/internal/store/attachments.go
index 89de982..378a794 100644
--- a/internal/store/attachments.go
+++ b/internal/store/attachments.go
@@ -3,0 +4,2 @@ import (
+	"bufio"
+	"bytes"
@@ -9,0 +12,2 @@ import (
+	"io"
+	"net/http"
@@ -23,0 +28,5 @@ const MaxAttachmentBytes = 200 << 20
+var (
+	ErrInvalidAttachmentSize  = errors.New("invalid attachment size")
+	ErrAttachmentTurnInactive = errors.New("attachment upload Turn is inactive")
+)
+
@@ -61,0 +71,6 @@ func (s *Store) createAttachment(ctx context.Context, id, taskID, name, mediaTyp
+	file, err := stageAttachment(bytes.NewReader(content), filepath.Join(s.dataDir, "attachments", "blobs"))
+	if err != nil {
+		return domain.Attachment{}, err
+	}
+	defer os.Remove(file)
+	item := domain.Attachment{ID: id, TaskID: taskID, Name: name, MediaType: mediaType, CreatedAt: now}
@@ -63,4 +78,14 @@ func (s *Store) createAttachment(ctx context.Context, id, taskID, name, mediaTyp
-	hash := hex.EncodeToString(digest[:])
-	directory := filepath.Join(s.dataDir, "attachments", "blobs", hash[:2])
-	if err := os.MkdirAll(directory, 0o700); err != nil {
-		return domain.Attachment{}, fmt.Errorf("create attachment directory: %w", err)
+	item.SHA256, item.Size = hex.EncodeToString(digest[:]), int64(len(content))
+	return s.publishAttachment(ctx, item, "", file)
+}
+
+// CreateAgentAttachmentUpload stages and hashes the stream before publication.
+// The upload's EOF must mean that the workspace confirmed the transfer.
+func (s *Store) CreateAgentAttachmentUpload(ctx context.Context, taskID, turnID, name string, content io.Reader, now time.Time) (domain.Attachment, error) {
+	if turnID == "" {
+		return domain.Attachment{}, ErrAttachmentTurnInactive
+	}
+	source := bufio.NewReader(content)
+	header, err := source.Peek(512)
+	if err != nil && err != io.EOF {
+		return domain.Attachment{}, err
@@ -68,24 +93,13 @@ func (s *Store) createAttachment(ctx context.Context, id, taskID, name, mediaTyp
-	target := filepath.Join(directory, hash)
-	if _, err := os.Stat(target); os.IsNotExist(err) {
-		temporary, createErr := os.CreateTemp(directory, ".upload-*")
-		if createErr != nil {
-			return domain.Attachment{}, fmt.Errorf("create attachment file: %w", createErr)
-		}
-		temporaryName := temporary.Name()
-		defer os.Remove(temporaryName)
-		if chmodErr := temporary.Chmod(0o600); chmodErr != nil {
-			temporary.Close()
-			return domain.Attachment{}, chmodErr
-		}
-		if _, writeErr := temporary.Write(content); writeErr != nil {
-			temporary.Close()
-			return domain.Attachment{}, fmt.Errorf("write attachment: %w", writeErr)
-		}
-		if closeErr := temporary.Close(); closeErr != nil {
-			return domain.Attachment{}, closeErr
-		}
-		if renameErr := os.Rename(temporaryName, target); renameErr != nil {
-			if _, statErr := os.Stat(target); statErr != nil {
-				return domain.Attachment{}, fmt.Errorf("store attachment: %w", renameErr)
-			}
-		}
+	if len(header) == 0 {
+		return domain.Attachment{}, ErrInvalidAttachmentSize
+	}
+	mediaType := http.DetectContentType(header)
+	hash := sha256.New()
+	bounded := &io.LimitedReader{R: io.TeeReader(source, hash), N: MaxAttachmentBytes + 1}
+	file, err := stageAttachment(bounded, filepath.Join(s.dataDir, "attachments", "blobs"))
+	if err != nil {
+		return domain.Attachment{}, err
+	}
+	defer os.Remove(file)
+	if bounded.N == 0 {
+		return domain.Attachment{}, ErrInvalidAttachmentSize
@@ -94,2 +108,9 @@ func (s *Store) createAttachment(ctx context.Context, id, taskID, name, mediaTyp
-		ID: id, TaskID: taskID, Name: cleanAttachmentName(name),
-		MediaType: strings.TrimSpace(mediaType), Size: int64(len(content)), SHA256: hash, CreatedAt: now.UTC(),
+		ID: domain.NewID("attachment"), TaskID: taskID, Name: name, MediaType: mediaType,
+		Size: MaxAttachmentBytes + 1 - bounded.N, SHA256: hex.EncodeToString(hash.Sum(nil)), CreatedAt: now,
+	}
+	return s.publishAttachment(ctx, item, turnID, file)
+}
+
+func stageAttachment(source io.Reader, directory string) (string, error) {
+	if err := os.MkdirAll(directory, 0o700); err != nil {
+		return "", err
@@ -96,0 +118,15 @@ func (s *Store) createAttachment(ctx context.Context, id, taskID, name, mediaTyp
+	file, err := os.CreateTemp(directory, ".upload-*")
+	if err != nil {
+		return "", err
+	}
+	_, copyErr := io.Copy(file, source)
+	if err := errors.Join(copyErr, file.Close()); err != nil {
+		_ = os.Remove(file.Name())
+		return "", err
+	}
+	return file.Name(), nil
+}
+
+func (s *Store) publishAttachment(ctx context.Context, item domain.Attachment, turnID, stagedFile string) (domain.Attachment, error) {
+	item.Name, item.MediaType = cleanAttachmentName(item.Name), strings.TrimSpace(item.MediaType)
+	item.CreatedAt = item.CreatedAt.UTC()
@@ -100 +136,20 @@ func (s *Store) createAttachment(ctx context.Context, id, taskID, name, mediaTyp
-	_, err := s.db.ExecContext(ctx, `INSERT INTO attachments(id,task_id,message_id,name,media_type,size_bytes,sha256,created_at) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`,
+	tx, err := s.db.BeginTx(ctx, nil)
+	if err != nil {
+		return domain.Attachment{}, err
+	}
+	defer tx.Rollback()
+	if turnID != "" {
+		var active bool
+		err = tx.QueryRowContext(ctx, `SELECT EXISTS(
+			SELECT 1 FROM turns u JOIN tasks t ON t.id=u.task_id
+			WHERE u.id=? AND u.task_id=? AND u.agent_id='main' AND u.status IN (?,?)
+				AND t.status NOT IN (?,?,?))`, turnID, item.TaskID,
+			domain.TurnStarting, domain.TurnRunning, domain.TaskCompleted, domain.TaskFailed, domain.TaskCancelled).Scan(&active)
+		if err != nil {
+			return domain.Attachment{}, err
+		}
+		if !active {
+			return domain.Attachment{}, ErrAttachmentTurnInactive
+		}
+	}
+	_, err = tx.ExecContext(ctx, `INSERT INTO attachments(id,task_id,message_id,name,media_type,size_bytes,sha256,created_at) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`,
@@ -105 +160 @@ func (s *Store) createAttachment(ctx context.Context, id, taskID, name, mediaTyp
-	existing, err := s.Attachment(ctx, taskID, id)
+	existing, err := taskAttachment(ctx, tx, item.TaskID, item.ID)
@@ -111,0 +167,22 @@ func (s *Store) createAttachment(ctx context.Context, id, taskID, name, mediaTyp
+	directory := filepath.Join(s.dataDir, "attachments", "blobs", item.SHA256[:2])
+	target := filepath.Join(directory, item.SHA256)
+	installed := false
+	if _, err := os.Stat(target); os.IsNotExist(err) {
+		if err := os.MkdirAll(directory, 0o700); err != nil {
+			return domain.Attachment{}, err
+		}
+		if err := os.Rename(stagedFile, target); err != nil {
+			return domain.Attachment{}, err
+		}
+		installed = true
+	} else if err != nil {
+		return domain.Attachment{}, err
+	}
+	if err := tx.Commit(); err != nil {
+		if installed {
+			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
+			defer cancel()
+			s.removeOrphanedAttachmentBlobs(cleanup, []string{item.SHA256})
+		}
+		return domain.Attachment{}, err
+	}
@@ -196 +273,6 @@ func (s *Store) CloneAttachment(ctx context.Context, taskID, sourceID string, no
-	source, err := s.Attachment(ctx, taskID, sourceID)
+	tx, err := s.db.BeginTx(ctx, nil)
+	if err != nil {
+		return domain.Attachment{}, err
+	}
+	defer tx.Rollback()
+	source, err := taskAttachment(ctx, tx, taskID, sourceID)
@@ -212 +294 @@ func (s *Store) CloneAttachment(ctx context.Context, taskID, sourceID string, no
-	if _, err := s.db.ExecContext(ctx, `INSERT INTO attachments(id,task_id,message_id,name,media_type,size_bytes,sha256,created_at) VALUES(?,?,'',?,?,?,?,?)`,
+	if _, err := tx.ExecContext(ctx, `INSERT INTO attachments(id,task_id,message_id,name,media_type,size_bytes,sha256,created_at) VALUES(?,?,'',?,?,?,?,?)`,
@@ -216 +298 @@ func (s *Store) CloneAttachment(ctx context.Context, taskID, sourceID string, no
-	return s.Attachment(ctx, taskID, item.ID)
+	return item, tx.Commit()
@@ -381,5 +463 @@ func (s *Store) DeleteDraftAttachment(ctx context.Context, taskID, id string) er
-	var references int
-	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM attachments WHERE sha256=?`, item.SHA256).Scan(&references)
-	if references == 0 && len(item.SHA256) == 64 {
-		_ = os.Remove(filepath.Join(s.dataDir, "attachments", "blobs", item.SHA256[:2], item.SHA256))
-	}
+	s.removeOrphanedAttachmentBlobs(ctx, []string{item.SHA256})
diff --git a/internal/store/attachments_test.go b/internal/store/attachments_test.go
index 86c5af5..7bc9da3 100644
--- a/internal/store/attachments_test.go
+++ b/internal/store/attachments_test.go
@@ -3,0 +4 @@ import (
+	"bytes"
@@ -6,0 +8 @@ import (
+	"io"
@@ -8,0 +11 @@ import (
+	"strings"
@@ -101,0 +105,34 @@ func countBlobFiles(t *testing.T, dataDir string) int {
+type interruptedAttachmentUpload struct{}
+
+func (interruptedAttachmentUpload) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
+
+func TestAgentAttachmentUploadFailureLeavesNoDraftOrBlob(t *testing.T) {
+	ctx := t.Context()
+	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
+	if err != nil {
+		t.Fatal(err)
+	}
+	defer database.Close()
+	taskID := attachmentTestTask(t, database)
+	for _, tc := range []struct {
+		name string
+		data io.Reader
+		err  error
+	}{
+		{"empty", strings.NewReader(""), ErrInvalidAttachmentSize},
+		{"interrupted after staging began", io.MultiReader(bytes.NewReader(bytes.Repeat([]byte("image"), 2000)), interruptedAttachmentUpload{}), io.ErrUnexpectedEOF},
+		{"complete stream after Turn ended", strings.NewReader("fixture content"), ErrAttachmentTurnInactive},
+	} {
+		t.Run(tc.name, func(t *testing.T) {
+			_, err := database.CreateAgentAttachmentUpload(ctx, taskID, "inactive-turn", "report.bin", tc.data, time.Now())
+			if !errors.Is(err, tc.err) {
+				t.Fatalf("upload err=%v, want %v", err, tc.err)
+			}
+			drafts, err := database.ListTaskAttachmentsIncludingDrafts(ctx, taskID)
+			if err != nil || len(drafts) != 0 || countBlobFiles(t, database.DataDir()) != 0 {
+				t.Fatalf("failed upload left attachment data: drafts=%+v err=%v", drafts, err)
+			}
+		})
+	}
+}
+
diff --git a/internal/store/channel_lifecycle.go b/internal/store/channel_lifecycle.go
index 577f9c2..35559b6 100644
--- a/internal/store/channel_lifecycle.go
+++ b/internal/store/channel_lifecycle.go
@@ -7,2 +6,0 @@ import (
-	"os"
-	"path/filepath"
@@ -257,10 +255 @@ func (s *Store) PurgeRetiredChannelInstance(ctx context.Context, id, ownerID str
-	for _, hash := range hashes {
-		if len(hash) != 64 {
-			continue
-		}
-		var references int
-		_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM attachments WHERE sha256=?`, hash).Scan(&references)
-		if references == 0 {
-			_ = os.Remove(filepath.Join(s.dataDir, "attachments", "blobs", hash[:2], hash))
-		}
-	}
+	s.removeOrphanedAttachmentBlobs(ctx, hashes)
diff --git a/internal/store/tasks.go b/internal/store/tasks.go
index 63a98ea..d5ebefc 100644
--- a/internal/store/tasks.go
+++ b/internal/store/tasks.go
@@ -769,0 +770,10 @@ func (s *Store) removeOrphanedAttachmentBlobs(ctx context.Context, hashes []stri
+	if len(hashes) == 0 {
+		return
+	}
+	// Reserve the SQLite writer until unlinking is done. Publishers and
+	// transfers of the same hash cannot insert a reference after our check.
+	tx, err := s.db.BeginTx(ctx, nil)
+	if err != nil {
+		return
+	}
+	defer tx.Rollback()
@@ -772 +782 @@ func (s *Store) removeOrphanedAttachmentBlobs(ctx context.Context, hashes []stri
-		if seen[hash] {
+		if seen[hash] || len(hash) != 64 || strings.ContainsAny(hash, `/\`) {
@@ -777,2 +787 @@ func (s *Store) removeOrphanedAttachmentBlobs(ctx context.Context, hashes []stri
-		_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM attachments WHERE sha256=?`, hash).Scan(&references)
-		if references == 0 && len(hash) == 64 {
+		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attachments WHERE sha256=?`, hash).Scan(&references); err == nil && references == 0 {
diff --git a/internal/workspace/attachment_upload.go b/internal/workspace/attachment_upload.go
new file mode 100644
index 0000000..acdd998
--- /dev/null
+++ b/internal/workspace/attachment_upload.go
@@ -0,0 +1,226 @@
+package workspace
+
+import (
+	"context"
+	"errors"
+	"io"
+	"os"
+	"os/exec"
+	"path"
+	"strconv"
+	"strings"
+	"time"
+	"unicode"
+
+	"github.com/ChinaKai/AHA2/internal/domain"
+	"golang.org/x/crypto/ssh"
+)
+
+const MaxAttachmentUploadPath = 4096
+
+var (
+	ErrAttachmentUploadPath        = errors.New("invalid workspace attachment path")
+	ErrAttachmentUploadSource      = errors.New("workspace attachment source is unavailable or unsafe")
+	ErrAttachmentUploadSize        = errors.New("invalid workspace attachment size")
+	ErrAttachmentUploadInterrupted = errors.New("workspace attachment stream interrupted")
+	ErrAttachmentUploadUnsupported = errors.New("workspace attachment upload is unsupported")
+)
+
+// StreamWorkspaceAttachment resolves a Task-relative path on the execution
+// host. The reader only reaches EOF after the producer confirms success.
+func StreamWorkspaceAttachment(ctx context.Context, item domain.Workspace, workDir, taskID, agentID, relativePath string, limit int64, consume func(context.Context, string, io.Reader) error) error {
+	parts, err := attachmentUploadPath(relativePath, taskID, agentID)
+	if err != nil {
+		return err
+	}
+	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
+	defer cancel()
+
+	var produce func(io.Writer) error
+	switch runner := RunnerFor(item).(type) {
+	case LocalRunner:
+		produce = func(out io.Writer) error {
+			return streamLocalAttachment(ctx, workDir, parts, limit, out)
+		}
+	case *SSHRunner:
+		if IsWindowsWorkspace(item) {
+			return ErrAttachmentUploadUnsupported
+		}
+		if !path.IsAbs(workDir) {
+			return ErrAttachmentUploadSource
+		}
+		args := attachmentUploadArgs(workDir, limit, parts)
+		produce = func(out io.Writer) error {
+			return runner.streamAttachment(ctx, args, out)
+		}
+	case WSLRunner:
+		if !path.IsAbs(workDir) {
+			return ErrAttachmentUploadSource
+		}
+		args := attachmentUploadArgs(workDir, limit, parts)
+		produce = func(out io.Writer) error {
+			command := exec.CommandContext(ctx, findWSLExecutable(), append([]string{"-d", runner.Distro, "-e", "python3"}, args...)...)
+			command.Env = wslHostEnvironment()
+			command.Stdout = out
+			err := command.Run()
+			var exit *exec.ExitError
+			if errors.As(err, &exit) {
+				return attachmentUploadExit(ctx, exit.ExitCode())
+			}
+			if errors.Is(err, exec.ErrNotFound) {
+				return ErrAttachmentUploadUnsupported
+			}
+			return attachmentUploadProcessError(ctx, err)
+		}
+	default:
+		return ErrAttachmentUploadUnsupported
+	}
+
+	reader, writer := io.Pipe()
+	stop := context.AfterFunc(ctx, func() { _ = writer.CloseWithError(ctx.Err()) })
+	defer stop()
+	done := make(chan struct{})
+	go func() {
+		defer close(done)
+		_ = writer.CloseWithError(produce(writer))
+	}()
+	err = consume(ctx, parts[len(parts)-1], reader)
+	_ = reader.Close()
+	cancel()
+	<-done
+	return err
+}
+
+func attachmentUploadPath(value, taskID, agentID string) ([]string, error) {
+	if value == "" || len(value) > MaxAttachmentUploadPath || strings.ContainsAny(value, `\:`) ||
+		strings.ContainsFunc(value, unicode.IsControl) {
+		return nil, ErrAttachmentUploadPath
+	}
+	parts := strings.Split(value, "/")
+	for index, part := range parts {
+		if part == "" || part == "." || part == ".." || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") ||
+			strings.EqualFold(part, ".git") || strings.EqualFold(part, ".aha2-worktrees") ||
+			(index != 0 && strings.EqualFold(part, ahaContextDirectoryName)) {
+			return nil, ErrAttachmentUploadPath
+		}
+	}
+	// Runtime state can contain credentials. The only uploadable context files
+	// are deliverables placed in this Agent's scratch.
+	if strings.EqualFold(parts[0], ahaContextDirectoryName) &&
+		(len(parts) < 5 || parts[1] != taskID || parts[2] != scratchDirectoryName || parts[3] != agentID) {
+		return nil, ErrAttachmentUploadPath
+	}
+	return parts, nil
+}
+
+func attachmentUploadArgs(workDir string, limit int64, parts []string) []string {
+	return append([]string{"-I", "-c", attachmentUploadPython, workDir, strconv.FormatInt(limit, 10)}, parts...)
+}
+
+func (runner *SSHRunner) streamAttachment(ctx context.Context, args []string, out io.Writer) error {
+	client, err := runner.dial(ctx)
+	if err != nil {
+		return attachmentUploadProcessError(ctx, err)
+	}
+	defer client.Close()
+	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
+	defer stop()
+	session, err := client.NewSession()
+	if err != nil {
+		return attachmentUploadProcessError(ctx, err)
+	}
+	defer session.Close()
+	session.Stdout = out
+	command := "exec python3"
+	for _, arg := range args {
+		command += " " + shellQuote(arg)
+	}
+	err = session.Run(command)
+	var exit *ssh.ExitError
+	if errors.As(err, &exit) {
+		return attachmentUploadExit(ctx, exit.ExitStatus())
+	}
+	return attachmentUploadProcessError(ctx, err)
+}
+
+func attachmentUploadProcessError(ctx context.Context, err error) error {
+	if ctx.Err() != nil {
+		return ctx.Err()
+	}
+	if err != nil {
+		return ErrAttachmentUploadInterrupted
+	}
+	return nil
+}
+
+func attachmentUploadExit(ctx context.Context, code int) error {
+	if ctx.Err() != nil {
+		return ctx.Err()
+	}
+	switch code {
+	case 65:
+		return ErrAttachmentUploadSource
+	case 66:
+		return ErrAttachmentUploadSize
+	case 127:
+		return ErrAttachmentUploadUnsupported
+	default:
+		return ErrAttachmentUploadInterrupted
+	}
+}
+
+func copyLocalAttachment(ctx context.Context, file *os.File, size, limit int64, out io.Writer) error {
+	if size < 1 || size > limit {
+		return ErrAttachmentUploadSize
+	}
+	source := scratchAttachmentReader{ctx: ctx, source: file}
+	if _, err := io.CopyN(out, source, size); err != nil {
+		return attachmentUploadProcessError(ctx, err)
+	}
+	var extra [1]byte
+	if _, err := io.ReadFull(source, extra[:]); err != io.EOF {
+		if err == nil && size == limit {
+			return ErrAttachmentUploadSize
+		}
+		return attachmentUploadProcessError(ctx, ErrAttachmentUploadInterrupted)
+	}
+	return ctx.Err()
+}
+
+const attachmentUploadPython = `
+import os, stat, sys
+
+root, limit, *parts = sys.argv[1:]
+limit = int(limit)
+directory_flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
+try:
+    directory = os.open(root.rstrip('/') or '/', directory_flags)
+    for part in parts[:-1]:
+        child = os.open(part, directory_flags, dir_fd=directory)
+        os.close(directory)
+        directory = child
+    name = parts[-1]
+    before = os.stat(name, dir_fd=directory, follow_symlinks=False)
+    if not stat.S_ISREG(before.st_mode) or before.st_nlink != 1:
+        sys.exit(65)
+    handle = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_NOCTTY, dir_fd=directory)
+    opened = os.fstat(handle)
+    if not os.path.samestat(before, opened) or not stat.S_ISREG(opened.st_mode) or opened.st_nlink != 1:
+        sys.exit(65)
+except OSError:
+    sys.exit(65)
+
+size = opened.st_size
+if not 0 < size <= limit:
+    sys.exit(66)
+with os.fdopen(handle, 'rb') as source:
+    remaining = size
+    while remaining:
+        chunk = source.read(min(32768, remaining))
+        if not chunk:
+            sys.exit(67)
+        sys.stdout.buffer.write(chunk)
+        remaining -= len(chunk)
+    if source.read(1):
+        sys.exit(66 if size == limit else 67)
+`
diff --git a/internal/workspace/attachment_upload_other.go b/internal/workspace/attachment_upload_other.go
new file mode 100644
index 0000000..c2418cb
--- /dev/null
+++ b/internal/workspace/attachment_upload_other.go
@@ -0,0 +1,12 @@
+//go:build !unix && !windows
+
+package workspace
+
+import (
+	"context"
+	"io"
+)
+
+func streamLocalAttachment(context.Context, string, []string, int64, io.Writer) error {
+	return ErrAttachmentUploadUnsupported
+}
diff --git a/internal/workspace/attachment_upload_test.go b/internal/workspace/attachment_upload_test.go
new file mode 100644
index 0000000..aac3bf1
--- /dev/null
+++ b/internal/workspace/attachment_upload_test.go
@@ -0,0 +1,146 @@
+package workspace
+
+import (
+	"bytes"
+	"context"
+	"errors"
+	"io"
+	"os"
+	"os/exec"
+	"path/filepath"
+	"runtime"
+	"strings"
+	"testing"
+
+	"github.com/ChinaKai/AHA2/internal/domain"
+)
+
+func TestWorkspaceAttachmentUpload(t *testing.T) {
+	for _, transport := range []string{"native", "ssh"} {
+		t.Run(transport, func(t *testing.T) {
+			item := domain.Workspace{Transport: transport}
+			if transport == "ssh" {
+				if runtime.GOOS == "windows" {
+					t.Skip("SSH fixture requires a POSIX shell")
+				}
+				if _, err := exec.LookPath("python3"); err != nil {
+					t.Skip("SSH fixture requires Python 3")
+				}
+				host, port := startExecSSHServer(t)
+				item = agentProxyTestWorkspace(host, port)
+			}
+			root, outside := t.TempDir(), t.TempDir()
+			subdir := filepath.Join(root, "results")
+			scratch := filepath.Join(root, ".aha2-context", "task-a", "scratch", "main")
+			for _, dir := range []string{subdir, scratch} {
+				if err := os.MkdirAll(dir, 0o700); err != nil {
+					t.Fatal(err)
+				}
+			}
+			name := "数据 $(false) 'result'.bin"
+			data := bytes.Repeat([]byte{0, 1, 10, 255}, 20000)
+			for file, content := range map[string][]byte{
+				filepath.Join(subdir, name):           data,
+				filepath.Join(scratch, "deliverable"): data,
+				filepath.Join(root, "empty"):          nil,
+				filepath.Join(outside, "outside.bin"): data,
+			} {
+				if err := os.WriteFile(file, content, 0o600); err != nil {
+					t.Fatal(err)
+				}
+			}
+			read := func(path string, limit int64) (string, []byte, error) {
+				var name string
+				var data []byte
+				err := StreamWorkspaceAttachment(t.Context(), item, root, "task-a", "main", path, limit,
+					func(_ context.Context, base string, source io.Reader) error {
+						name = base
+						var err error
+						data, err = io.ReadAll(source)
+						return err
+					})
+				return name, data, err
+			}
+			for _, rel := range []string{"results/" + name, ".aha2-context/task-a/scratch/main/deliverable"} {
+				base, content, err := read(rel, int64(len(data)))
+				if err != nil || base != filepath.Base(rel) || !bytes.Equal(content, data) {
+					t.Fatalf("read %q: name=%q bytes=%d err=%v", rel, base, len(content), err)
+				}
+			}
+			for _, rel := range []string{"", "/etc/hosts", "../outside", "results/../empty", "results//file",
+				"C:/file", `results\file`, "file\x00", ".aha2-context/runtime/config",
+				".aha2-context/task-a/scratch/other/file", ".git/config", ".aha2-worktrees/other/file", strings.Repeat("x", MaxAttachmentUploadPath+1)} {
+				if _, _, err := read(rel, int64(len(data))); !errors.Is(err, ErrAttachmentUploadPath) {
+					t.Errorf("invalid path %q: %v", rel, err)
+				}
+			}
+			for _, rel := range []string{"results/" + name, "empty"} {
+				if _, data, err := read(rel, 8); !errors.Is(err, ErrAttachmentUploadSize) || len(data) != 0 {
+					t.Errorf("invalid size for %q: %d bytes; err=%v", rel, len(data), err)
+				}
+			}
+			unsafe := []string{"results", "missing"}
+			for link, target := range map[string]string{
+				"outside-file": filepath.Join(outside, "outside.bin"),
+				"outside-dir":  outside,
+				"inside-file":  filepath.Join(subdir, name),
+			} {
+				if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
+					if runtime.GOOS == "windows" {
+						t.Log("symlinks require Windows developer mode or elevated privileges")
+						continue
+					}
+					t.Fatal(err)
+				}
+				if link == "outside-dir" {
+					link += "/outside.bin"
+				}
+				unsafe = append(unsafe, link)
+			}
+			if err := os.Link(filepath.Join(outside, "outside.bin"), filepath.Join(root, "hardlink")); err != nil {
+				t.Fatal(err)
+			}
+			unsafe = append(unsafe, "hardlink")
+			if runtime.GOOS != "windows" {
+				if err := exec.Command("mkfifo", filepath.Join(root, "fifo")).Run(); err != nil {
+					t.Fatal(err)
+				}
+				unsafe = append(unsafe, "fifo")
+			}
+			for _, rel := range unsafe {
+				if _, data, err := read(rel, 1<<20); !errors.Is(err, ErrAttachmentUploadSource) || len(data) != 0 {
+					t.Errorf("unsafe source %q: %d bytes; err=%v", rel, len(data), err)
+				}
+			}
+			want := errors.New("consumer stopped")
+			err := StreamWorkspaceAttachment(t.Context(), item, root, "task-a", "main", "results/"+name, int64(len(data)),
+				func(context.Context, string, io.Reader) error { return want })
+			if err != want {
+				t.Fatalf("early consumer return: %v", err)
+			}
+		})
+	}
+}
+
+func TestSSHAttachmentUploadRequiresSuccessfulExit(t *testing.T) {
+	if runtime.GOOS == "windows" {
+		t.Skip("SSH fixture requires a POSIX shell")
+	}
+	bin := t.TempDir()
+	if err := os.WriteFile(filepath.Join(bin, "python3"), []byte("#!/bin/sh\nprintf 'partial-stream'\nexit 67\n"), 0o700); err != nil {
+		t.Fatal(err)
+	}
+	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
+	host, port := startExecSSHServer(t)
+	err := StreamWorkspaceAttachment(t.Context(), agentProxyTestWorkspace(host, port), t.TempDir(), "task-a", "main", "report.bin", 1<<20,
+		func(_ context.Context, _ string, source io.Reader) error {
+			payload, err := io.ReadAll(source)
+			if string(payload) != "partial-stream" {
+				t.Errorf("transfer produced %d bytes", len(payload))
+			}
+			return err
+		})
+	if !errors.Is(err, ErrAttachmentUploadInterrupted) {
+		t.Fatalf("unsuccessful remote exit became a successful copy: %v", err)
+	}
+}
diff --git a/internal/workspace/attachment_upload_unix.go b/internal/workspace/attachment_upload_unix.go
new file mode 100644
index 0000000..d797ceb
--- /dev/null
+++ b/internal/workspace/attachment_upload_unix.go
@@ -0,0 +1,51 @@
+//go:build unix
+
+package workspace
+
+import (
+	"context"
+	"io"
+	"os"
+	"path/filepath"
+
+	"golang.org/x/sys/unix"
+)
+
+func streamLocalAttachment(ctx context.Context, workDir string, parts []string, limit int64, out io.Writer) error {
+	if !filepath.IsAbs(workDir) {
+		return ErrAttachmentUploadSource
+	}
+	const dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
+	parent, err := unix.Open(filepath.Clean(workDir), dirFlags, 0)
+	if err != nil {
+		return ErrAttachmentUploadSource
+	}
+	defer func() { _ = unix.Close(parent) }()
+	for _, part := range parts[:len(parts)-1] {
+		child, err := unix.Openat(parent, part, dirFlags, 0)
+		if err != nil {
+			return ErrAttachmentUploadSource
+		}
+		_ = unix.Close(parent)
+		parent = child
+	}
+
+	name := parts[len(parts)-1]
+	var before unix.Stat_t
+	if err := unix.Fstatat(parent, name, &before, unix.AT_SYMLINK_NOFOLLOW); err != nil ||
+		before.Mode&unix.S_IFMT != unix.S_IFREG || before.Nlink != 1 {
+		return ErrAttachmentUploadSource
+	}
+	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
+	if err != nil {
+		return ErrAttachmentUploadSource
+	}
+	file := os.NewFile(uintptr(fd), name)
+	defer file.Close()
+	var opened unix.Stat_t
+	if err := unix.Fstat(fd, &opened); err != nil || opened.Dev != before.Dev || opened.Ino != before.Ino ||
+		opened.Mode&unix.S_IFMT != unix.S_IFREG || opened.Nlink != 1 {
+		return ErrAttachmentUploadSource
+	}
+	return copyLocalAttachment(ctx, file, opened.Size, limit, out)
+}
diff --git a/internal/workspace/attachment_upload_windows.go b/internal/workspace/attachment_upload_windows.go
new file mode 100644
index 0000000..bfba5d8
--- /dev/null
+++ b/internal/workspace/attachment_upload_windows.go
@@ -0,0 +1,88 @@
+package workspace
+
+import (
+	"context"
+	"io"
+	"os"
+	"path/filepath"
+	"strings"
+	"unsafe"
+
+	"golang.org/x/sys/windows"
+)
+
+func streamLocalAttachment(ctx context.Context, workDir string, parts []string, limit int64, out io.Writer) error {
+	if !filepath.IsAbs(workDir) {
+		return ErrAttachmentUploadSource
+	}
+	root, err := windows.UTF16PtrFromString(filepath.Clean(workDir))
+	if err != nil {
+		return ErrAttachmentUploadSource
+	}
+	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
+	parent, err := windows.CreateFile(root, windows.FILE_TRAVERSE|windows.FILE_READ_ATTRIBUTES, share, nil,
+		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
+	if err != nil {
+		return ErrAttachmentUploadSource
+	}
+	defer func() {
+		if parent != windows.InvalidHandle {
+			_ = windows.CloseHandle(parent)
+		}
+	}()
+	var info windows.ByHandleFileInformation
+	if err := windows.GetFileInformationByHandle(parent, &info); err != nil ||
+		info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != windows.FILE_ATTRIBUTE_DIRECTORY {
+		return ErrAttachmentUploadSource
+	}
+
+	for index, part := range parts {
+		last := index == len(parts)-1
+		access, options := uint32(windows.FILE_TRAVERSE|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE), uint32(windows.FILE_DIRECTORY_FILE)
+		if last {
+			access, options = windows.FILE_GENERIC_READ, windows.FILE_NON_DIRECTORY_FILE
+		}
+		name, err := windows.NewNTUnicodeString(part)
+		if err != nil {
+			return ErrAttachmentUploadSource
+		}
+		attributes := windows.OBJECT_ATTRIBUTES{RootDirectory: parent, ObjectName: name, Attributes: windows.OBJ_CASE_INSENSITIVE}
+		attributes.Length = uint32(unsafe.Sizeof(attributes))
+		var child windows.Handle
+		var status windows.IO_STATUS_BLOCK
+		err = windows.NtCreateFile(&child, access, &attributes, &status, nil, 0, share, windows.FILE_OPEN,
+			options|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
+		if err != nil {
+			return ErrAttachmentUploadSource
+		}
+		_ = windows.CloseHandle(parent)
+		parent = child
+		if err := windows.GetFileInformationByHandle(parent, &info); err != nil ||
+			info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || !attachmentNameMatchesHandle(parent, part) {
+			return ErrAttachmentUploadSource
+		}
+	}
+	if kind, err := windows.GetFileType(parent); err != nil || kind != windows.FILE_TYPE_DISK || info.NumberOfLinks != 1 {
+		return ErrAttachmentUploadSource
+	}
+	file := os.NewFile(uintptr(parent), parts[len(parts)-1])
+	parent = windows.InvalidHandle // The final handle now belongs to file.
+	defer file.Close()
+	size := int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
+	return copyLocalAttachment(ctx, file, size, limit, out)
+}
+
+// Reject DOS aliases so a short name cannot bypass the context path policy.
+func attachmentNameMatchesHandle(handle windows.Handle, part string) bool {
+	buffer := make([]uint16, windows.MAX_PATH)
+	for {
+		n, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0)
+		if err != nil || n == 0 {
+			return false
+		}
+		if n < uint32(len(buffer)) {
+			return strings.EqualFold(part, filepath.Base(windows.UTF16ToString(buffer[:n])))
+		}
+		buffer = make([]uint16, n+1)
+	}
+}
````
