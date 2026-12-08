package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/knowledgevault"
)

func TestAgentKnowledgeProjectTriageThroughMCPAndHTTP(t *testing.T) {
	h := newCoreMCPHarness(t)
	task := createHardwareAPITask(t, h.database)
	review := createCoreTaskInProject(t, h, task, "read-only")
	peer := createCoreTaskInProject(t, h, task, "workspace-write")
	other := createHardwareAPITask(t, h.database)
	main := createCoreTurn(t, h.database, task, "main", "batch-knowledge-triage")
	sub := createCoreTurn(t, h.database, peer, "reviewer", "batch-knowledge-sub")
	readOnly := createCoreTurn(t, h.database, review, "main", "batch-knowledge-readonly")
	token := h.issue(task.ID, "main", main.ID)
	reviewToken := h.issue(review.ID, "main", readOnly.ID)
	subToken := h.issue(peer.ID, sub.AgentID, sub.ID)

	cfg := knowledgevault.DefaultConfig(t.TempDir())
	manager, err := knowledgevault.NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	if _, err := manager.Initialize(h.ctx, false); err != nil {
		t.Fatal(err)
	}
	current, err := manager.ProvisionProjectSpace(h.ctx, task.ProjectID, "Triage project")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := manager.ProvisionProjectSpace(h.ctx, other.ProjectID, "Other project")
	if err != nil {
		t.Fatal(err)
	}
	prefix := "projects/" + current.Slug
	foreignPrefix := "projects/" + foreign.Slug
	for relative, id := range map[string]string{
		prefix + "/inbox/rpc.md": "triage-rpc", prefix + "/inbox/http.md": "triage-http",
		prefix + "/existing/index.md":       "triage-existing-topic",
		foreignPrefix + "/topics/index.md":  "triage-foreign-topic",
		foreignPrefix + "/inbox/foreign.md": "triage-foreign", "global/inbox/global.md": "triage-global",
	} {
		filename := filepath.Join(cfg.VaultPath, relative)
		if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
			t.Fatal(err)
		}
		raw := "---\nid: " + id + "\nstatus: stale\n---\n# " + id + "\n"
		if strings.HasSuffix(relative, "/index.md") {
			raw += "\n<!-- aha-vault:index:start -->\n<!-- aha-vault:index:end -->\n"
		}
		if err := os.WriteFile(filename, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := manager.Rebuild(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.service.SetKnowledgeVault(manager, true)
	h.service.SetKnowledgeVaultRuntimeWrite(true)

	submit := func(mode, id, parent string) map[string]any {
		return map[string]any{"mode": mode, "entry_id": id, "parent_id": parent}
	}
	callMCP := func(token string, args map[string]any) coreMCPToolCall {
		return coreMCPCallTool(t, knowledgeMCPURL(h), token, "knowledge_submit", args)
	}
	callHTTP := func(token string, args map[string]any, status int) map[string]any {
		t.Helper()
		response := agentRequest(t, h.server.URL+"/api/v1/agent/knowledge/entries", http.MethodPost, token, args)
		var body map[string]any
		decodeResponse(t, response, &body)
		if response.StatusCode != status {
			t.Fatalf("HTTP %v returned %d %v, want %d", args, response.StatusCode, body, status)
		}
		return body
	}
	topicArgs := func(slug, parent string) map[string]any {
		return map[string]any{"mode": "create_topic", "title": slug, "slug": slug, "parent_id": parent}
	}
	for _, denied := range []string{reviewToken, subToken} {
		if result := callMCP(denied, topicArgs("topics", "")); result.Status != http.StatusForbidden {
			t.Fatalf("MCP create_topic from restricted Turn: %#v", result)
		}
		callHTTP(denied, topicArgs("topics", ""), http.StatusForbidden)
	}
	callHTTP(token, topicArgs("topics", "triage-foreign-topic"), http.StatusForbidden)
	result := callMCP(token, topicArgs("topics", ""))
	if result.Status != http.StatusOK || result.IsError {
		t.Fatalf("MCP create_topic: %#v", result)
	}
	entry, ok := decodeKnowledgeMCPText(t, result.Text)["entry"].(map[string]any)
	if !ok || entry["status"] != "verified" || entry["type"] != "navigation" {
		t.Fatalf("MCP create_topic entry: %v", entry)
	}
	topicID, _ := entry["id"].(string)
	nested := callHTTP(token, topicArgs("nested", topicID), http.StatusOK)
	if entry, _ := nested["entry"].(map[string]any); entry["path"] != prefix+"/topics/nested/index.md" {
		t.Fatalf("HTTP nested topic: %v", nested)
	}
	callHTTP(token, topicArgs("child", "triage-existing-topic"), http.StatusOK)
	for _, mode := range []string{"move", "archive"} {
		for _, denied := range []string{reviewToken, subToken} {
			args := submit(mode, "triage-rpc", topicID)
			if result := callMCP(denied, args); result.Status != http.StatusForbidden {
				t.Fatalf("MCP %s from restricted Turn: %#v", mode, result)
			}
			callHTTP(denied, args, http.StatusForbidden)
		}
		for _, id := range []string{"triage-global", "triage-foreign"} {
			args := submit(mode, id, topicID)
			if result := callMCP(token, args); !result.IsError || !strings.Contains(result.Text, "knowledge_scope_forbidden") {
				t.Fatalf("MCP %s on %s: %#v", mode, id, result)
			}
			callHTTP(token, args, http.StatusForbidden)
		}
	}
	callHTTP(token, submit("move", "triage-http", "triage-foreign-topic"), http.StatusForbidden)
	for _, operation := range []struct {
		method, mode, id, path string
	}{
		{"MCP", "move", "triage-rpc", prefix + "/topics/rpc.md"},
		{"HTTP", "move", "triage-http", prefix + "/topics/http.md"},
		{"MCP", "archive", "triage-http", "archive/" + prefix + "/topics/http.md"},
		{"HTTP", "archive", "triage-rpc", "archive/" + prefix + "/topics/rpc.md"},
	} {
		args := submit(operation.mode, operation.id, topicID)
		var body map[string]any
		if operation.method == "HTTP" {
			body = callHTTP(token, args, http.StatusOK)
		} else {
			result := callMCP(token, args)
			if result.Status != http.StatusOK || result.IsError {
				t.Fatalf("%s: %#v", operation.mode, result)
			}
			body = decodeKnowledgeMCPText(t, result.Text)
		}
		if body["path"] != operation.path {
			t.Fatalf("%s %s returned %v", operation.method, operation.mode, body)
		}
		if _, err := os.Stat(filepath.Join(cfg.VaultPath, operation.path)); err != nil {
			t.Fatal(err)
		}
	}
}
