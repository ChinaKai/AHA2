package execution

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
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

	firstToken, nextToken := "synthetic-"+rand.Text(), "synthetic-"+rand.Text()
	fixtureHeader := "fixture-" + rand.Text()
	var discovered, initialized, listed, firstCalls, nextCalls, invalidAuth atomic.Int32
	mcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers := r.Header
		authorization := headers.Get("Authorization")
		if (authorization != "Bearer "+firstToken && authorization != "Bearer "+nextToken) ||
			headers.Get("X-Test-Header") != fixtureHeader {
			invalidAuth.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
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
			w.Header().Set("Mcp-Session-Id", "fixture-session")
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
			if headers.Get("Mcp-Session-Id") != "fixture-session" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if authorization == "Bearer "+firstToken {
				firstCalls.Add(1)
			} else {
				nextCalls.Add(1)
			}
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
		Snapshot:  domain.RuntimeConfigSnapshot{Backend: "agy", WireModel: "default"},
		Task:      domain.Task{Isolation: "worktree", TaskWorkspacePath: worktree},
		Workspace: domain.Workspace{RootPath: root},
		Environment: map[string]string{
			"AHA2_AGENT_API_URL": mcp.URL, "AHA2_AGENT_API_TOKEN": firstToken,
		},
		MCPServers: []backend.MCPServer{{
			Name: "aha2_core", Transport: "http", URLFromEnv: "AHA2_AGENT_API_URL", URLPath: "/mcp",
			BearerTokenEnv: "AHA2_AGENT_API_TOKEN", Headers: map[string]string{"X-Test-Header": fixtureHeader},
		}},
		AllowedTools: []string{"mcp__aha2_core__inbox_wait"},
		Filesystem:   "read-only",
	}
	t.Run("proxy_resume_cancel", func(t *testing.T) {
		request := request
		request.Prompt = "Run a read-only check. Call mcp_aha2_core_inbox_wait. Use the native file-reading tool to read source.txt. Do not use the shell or change any files. Reply with the tool result and source file marker. Remember this separate conversation marker for the next turn: AGY_REMEMBER_848."
		var usage bool
		sent := func(event app.ExecutionEvent) {
			if event.Type == "agent_usage" {
				values, _ := event.Data["usage"].(map[string]any)
				usage = usage || values["context_window"] != nil
			}
		}
		result, err := executor.Execute(ctx, request, sent)
		if err != nil {
			t.Fatalf("read-only Turn: %v", err)
		}
		if result.ProviderSessionID == "" || !usage || !strings.Contains(result.Reply, "ACP_TEST_INBOX") ||
			!strings.Contains(result.Reply, "ACP_INTEGRATION_848") {
			t.Fatal("read-only Turn did not report a session, context usage, file marker and MCP result")
		}
		if discovered.Load() == 0 || initialized.Load() == 0 || listed.Load() == 0 || firstCalls.Load() == 0 || invalidAuth.Load() != 0 {
			t.Fatal("proxied MCP discovery, initialization, listing and authorized call were not all observed")
		}
		firstURLs := checkAgyProxySession(t, result.ProviderSessionID, firstToken, nextToken, fixtureHeader)
		request.ProviderSessionID = result.ProviderSessionID
		request.Environment = map[string]string{"AHA2_AGENT_API_URL": mcp.URL, "AHA2_AGENT_API_TOKEN": nextToken}
		request.Prompt = "Call mcp_aha2_core_inbox_wait once again. Without changing any files, reply with only the conversation marker I asked you to remember in our previous turn."
		result, err = executor.Execute(ctx, request, sent)
		if err != nil || result.ProviderSessionID != request.ProviderSessionID || !strings.Contains(result.Reply, "AGY_REMEMBER_848") {
			t.Fatalf("resumed read-only Turn did not recall the marker: %v", err)
		}
		if nextCalls.Load() == 0 || invalidAuth.Load() != 0 {
			t.Fatal("session/load did not use the new Turn's MCP proxy and credential")
		}
		nextURLs := checkAgyProxySession(t, result.ProviderSessionID, firstToken, nextToken, fixtureHeader)
		foundNewURL := false
		for value := range nextURLs {
			foundNewURL = foundNewURL || !firstURLs[value]
		}
		if !foundNewURL {
			t.Fatal("session/load did not persist a new Turn's proxy URL")
		}

		cancelCtx, stop := context.WithCancel(ctx)
		defer stop()
		request.Prompt = "Without changing any files, write at least fifty paragraphs explaining Git worktrees."
		_, err = executor.Execute(cancelCtx, request, func(event app.ExecutionEvent) {
			if event.Type == "agent_message" || event.Type == "agent_reasoning" {
				stop()
			}
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled Turn: got %v", err)
		}
		checkAgyProxySession(t, result.ProviderSessionID, firstToken, nextToken, fixtureHeader)
		if git(worktree, "status", "--porcelain") != "" || git(root, "status", "--porcelain") != "" {
			t.Fatal("read-only Turns changed fixture files")
		}
		t.Log("proxied MCP, file read, fresh session/load proxy, expired listeners, credential scan and prompt cancellation passed")
	})
	t.Run("worktree_write", func(t *testing.T) {
		request := request
		request.Filesystem = "workspace-write"
		request.Prompt = "Use the native write_file tool to create output.txt in the current worktree with exactly one line: ACP_INTEGRATION_848. Do not use the shell or run commands. Make no other file changes. Reply only with DONE after the file is written."
		result, err := executor.Execute(ctx, request, func(event app.ExecutionEvent) {
			if event.Type == "agent_command_finished" {
				t.Logf("tool %s: %s", event.Data["tool_name"], event.Data["status"])
			}
		})
		if err != nil {
			t.Fatalf("write Turn: %v", err)
		}
		output, err := os.ReadFile(filepath.Join(worktree, "output.txt"))
		if err != nil || string(output) != "ACP_INTEGRATION_848\n" || !strings.Contains(result.Reply, "DONE") {
			t.Fatal("write Turn did not create the expected worktree file and return DONE")
		}
		if git(worktree, "status", "--porcelain") != "?? output.txt\n" || git(root, "status", "--porcelain") != "" {
			t.Fatal("write Turn changed paths beyond the fixture output")
		}
		checkAgyProxySession(t, result.ProviderSessionID, firstToken, nextToken, fixtureHeader)
	})
}

func checkAgyProxySession(t *testing.T, sessionID string, syntheticValues ...string) map[string]bool {
	t.Helper()
	if !regexp.MustCompile(`^[a-zA-Z0-9_-]+$`).MatchString(sessionID) {
		t.Fatal("unexpected agy session ID format")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(home, ".gemini", "antigravity-cli")
	name := filepath.Join(profile, "conversations", sessionID+".db")
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal("could not read the agy integration session database")
	}
	check := func(data []byte) {
		for _, value := range syntheticValues {
			if bytes.Contains(data, []byte(value)) {
				t.Fatal("synthetic MCP credential persisted in the agy profile")
			}
		}
	}
	check(data)
	for _, path := range []string{name + "-wal", filepath.Join(profile, "brain", sessionID), filepath.Join(profile, "log")} {
		err := filepath.WalkDir(path, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			content, err := os.ReadFile(path)
			if err == nil {
				check(content)
			}
			return err
		})
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal("could not check agy profile artifacts")
		}
	}
	matches := regexp.MustCompile(`http://127[.]0[.]0[.]1:[0-9]+/mcp/[A-Z2-7]{26}`).FindAll(data, -1)
	if len(matches) == 0 {
		t.Fatal("the agy session database did not contain a loopback proxy URL")
	}
	urls := make(map[string]bool)
	client := &http.Client{Timeout: time.Second}
	for _, match := range matches {
		address := string(match)
		if urls[address] {
			continue
		}
		urls[address] = true
		response, err := client.Get(address)
		if err == nil {
			response.Body.Close()
			t.Fatal("the persisted proxy URL was still reachable after the Turn")
		}
	}
	return urls
}
