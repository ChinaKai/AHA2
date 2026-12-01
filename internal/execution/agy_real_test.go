package execution

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestAgyRealACP(t *testing.T) {
	if os.Getenv("AHA2_TEST_AGY") != "1" {
		t.Skip("set AHA2_TEST_AGY=1 on a host with agy logged in")
	}
	dir, err := os.MkdirTemp(os.Getenv("AHA2_SCRATCH_DIR"), "agy-acp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	root, worktree := filepath.Join(dir, "repo"), filepath.Join(dir, "worktree")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(path string, args ...string) string {
		t.Helper()
		command := exec.CommandContext(ctx, "git", args...)
		command.Dir = path
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v", args[0], err)
		}
		return string(output)
	}
	git(root, "init", "-q")
	if err := os.WriteFile(filepath.Join(root, "source.txt"), []byte("ACP_INTEGRATION_848\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(root, "add", "source.txt")
	git(root, "-c", "user.name=AHA ACP Test", "-c", "user.email=agy-test@example.invalid", "commit", "-qm", "fixture")
	git(root, "worktree", "add", "-q", "--detach", worktree)

	var discovered, initialized, listed, called atomic.Int32
	mcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		response := map[string]any{"jsonrpc": "2.0", "id": message.ID}
		switch message.Method {
		case "server/discover":
			discovered.Add(1)
			response["error"] = map[string]any{"code": -32601, "message": "method not found"}
		case "initialize":
			initialized.Add(1)
			response["result"] = map[string]any{
				"protocolVersion": "2025-06-18",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]string{"name": "aha2-core", "version": "1.0.0"},
			}
		case "tools/list":
			listed.Add(1)
			response["result"] = map[string]any{"tools": []map[string]any{{
				"name": "inbox_wait", "description": "Read the test inbox immediately.",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
			}}}
		case "tools/call":
			called.Add(1)
			response["result"] = map[string]any{"content": []map[string]string{{"type": "text", "text": "ACP_TEST_INBOX"}}}
		default:
			if strings.HasPrefix(message.Method, "notifications/") {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			response["error"] = map[string]any{"code": -32601, "message": "method not found"}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer mcp.Close()

	executor := Executor{Agy: backend.Agy{Binary: os.Getenv("AHA2_AGY_BIN")}}
	request := app.ExecutionRequest{
		Snapshot:     domain.RuntimeConfigSnapshot{Backend: "agy", WireModel: "default"},
		Task:         domain.Task{Isolation: "worktree", TaskWorkspacePath: worktree},
		Workspace:    domain.Workspace{RootPath: root},
		Environment:  map[string]string{"AHA2_AGENT_API_URL": mcp.URL},
		MCPServers:   []backend.MCPServer{{Name: "aha2_core", Transport: "http", URLFromEnv: "AHA2_AGENT_API_URL", URLPath: "/mcp"}},
		AllowedTools: []string{"mcp__aha2_core__inbox_wait"},
		Filesystem:   "workspace-write",
		Prompt:       "Call mcp_aha2_core_inbox_wait and record its reply. Use the native file-reading tool to read source.txt in this worktree. Use the native file-writing tool to create output.txt with the exact byte contents of source.txt. Do not use the shell or run commands. Make no other file changes. Remember this conversation marker for a follow-up: AGY_REMEMBER_848. In your final response report the MCP reply and the source file marker.",
	}
	var usage bool
	sent := func(event app.ExecutionEvent) {
		if event.Type == "agent_usage" {
			values, _ := event.Data["usage"].(map[string]any)
			usage = usage || values["context_window"] != nil
		}
	}
	result, err := executor.Execute(ctx, request, sent)
	if err != nil {
		t.Fatalf("write Turn: %v", err)
	}
	if result.ProviderSessionID == "" || !usage || !strings.Contains(result.Reply, "ACP_TEST_INBOX") {
		t.Fatal("write Turn did not report a session, context usage and MCP result")
	}
	if discovered.Load() == 0 || initialized.Load() == 0 || listed.Load() == 0 || called.Load() == 0 {
		t.Fatal("local MCP discovery, initialization, listing and call were not all observed")
	}
	output, err := os.ReadFile(filepath.Join(worktree, "output.txt"))
	if err != nil || string(output) != "ACP_INTEGRATION_848\n" {
		t.Fatal("write Turn did not create the expected worktree file")
	}
	if status := git(worktree, "status", "--porcelain"); status != "?? output.txt\n" {
		t.Fatal("write Turn changed paths beyond the fixture output")
	}
	if status := git(root, "status", "--porcelain"); status != "" {
		t.Fatal("write Turn changed the original repository")
	}

	request.ProviderSessionID = result.ProviderSessionID
	request.Filesystem = "read-only"
	request.Prompt = "Without changing any files, reply with only the conversation marker I asked you to remember in our previous turn."
	result, err = executor.Execute(ctx, request, sent)
	if err != nil || result.ProviderSessionID != request.ProviderSessionID || !strings.Contains(result.Reply, "AGY_REMEMBER_848") {
		t.Fatalf("resumed read-only Turn did not recall the marker: %v", err)
	}

	cancelCtx, stop := context.WithCancel(ctx)
	defer stop()
	request.Prompt = "Without modifying any files, write a detailed explanation of how linked Git worktrees operate, at least fifty paragraphs."
	_, err = executor.Execute(cancelCtx, request, func(event app.ExecutionEvent) {
		if event.Type == "agent_message" || event.Type == "agent_reasoning" {
			stop()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Turn: got %v", err)
	}
	if status := git(worktree, "status", "--porcelain"); status != "?? output.txt\n" {
		t.Fatal("read-only Turns changed worktree paths")
	}
	t.Log("write, local MCP call, session/load in plan mode, and prompt cancellation passed")
}
