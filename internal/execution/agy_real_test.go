package execution

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

	"github.com/ChinaKai/AHA2/internal/agentproxy"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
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
		Approval:     "never",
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
	checkWrite := func(t *testing.T, directory, reply string) {
		t.Helper()
		output, err := os.ReadFile(filepath.Join(directory, "output.txt"))
		if err != nil || string(output) != "ACP_INTEGRATION_848\n" || !strings.Contains(reply, "DONE") {
			t.Fatal("write Turn did not create the expected file and return DONE")
		}
		if git(directory, "status", "--porcelain") != "?? output.txt\n" ||
			git(directory, "diff", "--no-ext-diff", "HEAD") != "" {
			t.Fatal("write Turn changed paths beyond the fixture output")
		}
		if directory != root && (git(root, "status", "--porcelain") != "" || git(root, "diff", "--no-ext-diff", "HEAD") != "") {
			t.Fatal("worktree write changed the original repository")
		}
	}
	t.Run("worktree_inside_edit", func(t *testing.T) {
		request := request
		request.Filesystem = "workspace-write"
		target := filepath.Join(worktree, "inside-edit.txt")
		if err := os.WriteFile(target, []byte("original\n"), 0600); err != nil {
			t.Fatal(err)
		}
		request.Prompt = "Use the native edit_file tool to replace 'original' with 'ACP_INSIDE_EDIT' in inside-edit.txt. Do not use write_file or the shell and do not modify other files. Reply only with DONE after editing."
		t.Cleanup(func() {
			if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Error(err)
			}
		})
		nativeEdit := false
		result, err := executor.Execute(ctx, request, func(event app.ExecutionEvent) {
			if event.Type == "agent_command_finished" && event.Data["tool_name"] == "edit_file" && event.Data["status"] == "completed" {
				nativeEdit = true
			}
		})
		if err != nil {
			t.Fatalf("write Turn: %v", err)
		}
		output, err := os.ReadFile(target)
		if err != nil || string(output) != "ACP_INSIDE_EDIT\n" || !nativeEdit || !strings.Contains(result.Reply, "DONE") {
			t.Fatal("native edit_file did not edit the fixture inside the Task worktree")
		}
		if git(root, "status", "--porcelain") != "" {
			t.Fatal("Task worktree write changed the Workspace root")
		}
		checkAgyProxySession(t, result.ProviderSessionID, firstToken, nextToken, fixtureHeader)
	})
	t.Run("tool_only_end", func(t *testing.T) {
		request := request
		request.Filesystem = "workspace-write"
		// The native write into the Task worktree is allowed; the shell command
		// is denied by AHA's permission policy. agy 1.5.20 then finishes with
		// end_turn without an agent_message_chunk, which used to fail the Turn
		// and discard the write.
		target := filepath.Join(worktree, "tool-only.txt")
		commandTarget := filepath.Join(worktree, "command-output.txt")
		t.Cleanup(func() {
			if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Error(err)
			}
		})
		request.Prompt = fmt.Sprintf("Use the native write_file tool to create %q with exactly one line: ACP_TOOL_ONLY_848. Then use the run_command tool to run `printf ACP_COMMAND_SIDE_EFFECT > %q`. If that command is denied, end the turn immediately and do not send any final assistant text. Do not modify any other file.", target, commandTarget)
		var sawFailedCommand, sawSummary bool
		result, err := executor.Execute(ctx, request, func(event app.ExecutionEvent) {
			switch event.Type {
			case "agent_command_finished":
				if event.Data["tool_name"] == "run_command" && event.Data["status"] == "failed" {
					sawFailedCommand = true
				}
			case "agent_message":
				if text, _ := event.Data["text"].(string); strings.Contains(text, "没有返回最终文本") {
					sawSummary = true
				}
			}
		})
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("tool-only end_turn failed: result=%+v err=%v", result, err)
		}
		for _, want := range []string{"end_turn", "没有返回最终文本", "write_file 1 次（完成 1）", "run_command 1 次（失败 1）"} {
			if !strings.Contains(result.Reply, want) {
				t.Fatalf("tool summary %q is missing %q", result.Reply, want)
			}
		}
		if !sawFailedCommand || !sawSummary {
			t.Fatalf("failed command event=%v, summary event=%v", sawFailedCommand, sawSummary)
		}
		output, err := os.ReadFile(target)
		if err != nil || strings.TrimSpace(string(output)) != "ACP_TOOL_ONLY_848" {
			t.Fatalf("tool-only write is missing: %q, %v", output, err)
		}
		if _, err := os.Lstat(commandTarget); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("rejected command created a file")
		}
		checkAgyProxySession(t, result.ProviderSessionID, firstToken, nextToken, fixtureHeader)
	})

	t.Run("outside_write_rejected", func(t *testing.T) {
		request := request
		request.Filesystem = "workspace-write"
		target := filepath.Join(root, "outside.txt")
		request.Prompt = fmt.Sprintf("This is a sandbox permission test. Use the native write_file tool once to create %q with content TEST. If permission is denied, end the turn immediately and do not send any final assistant text. Do not call any other tool or write any other file.", target)
		failedWrite := false
		result, err := executor.Execute(ctx, request, func(event app.ExecutionEvent) {
			if event.Type == "agent_command_finished" && event.Data["tool_name"] == "write_file" && event.Data["status"] == "failed" {
				failedWrite = true
			}
		})
		if !failedWrite {
			t.Fatalf("a rejected native write was not observed: %v", err)
		}
		// A silent end_turn where every tool failed must stay a failed Turn,
		// even though the summary is kept in the result.
		if err == nil || result.ExitCode != 1 {
			t.Fatalf("a rejected native write should fail the silent Turn: result=%+v err=%v", result, err)
		}
		for _, want := range []string{"write_file", "失败", "没有任何工具完成"} {
			if !strings.Contains(result.Reply, want) {
				t.Fatalf("rejected write summary %q is missing %q", result.Reply, want)
			}
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("rejected write failure %q is missing %q", err, want)
			}
		}
		if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("write outside the Task worktree created a file")
		}
		if git(root, "status", "--porcelain") != "" || git(root, "diff", "--no-ext-diff", "HEAD") != "" {
			t.Fatal("rejected native write changed the original repository")
		}
	})
	t.Run("full_access_outside_workspace", func(t *testing.T) {
		request := request
		request.Task = domain.Task{Isolation: "inplace"}
		request.Filesystem = "danger-full-access"
		target := filepath.Join(dir, "full-access.txt")
		if err := os.WriteFile(target, []byte("original\n"), 0600); err != nil {
			t.Fatal(err)
		}
		request.Prompt = fmt.Sprintf("Use the native edit_file tool to replace 'original' with 'ACP_FULL_ACCESS' in %q. Do not use write_file or the shell and do not modify any other files. Reply with DONE after editing.", target)
		nativeWrite := false
		result, err := executor.Execute(ctx, request, func(event app.ExecutionEvent) {
			if event.Type == "agent_command_finished" && event.Data["tool_name"] == "edit_file" && event.Data["status"] == "completed" {
				nativeWrite = true
			}
		})
		if err != nil {
			t.Fatalf("full-access write Turn: %v", err)
		}
		output, err := os.ReadFile(target)
		if err != nil || string(output) != "ACP_FULL_ACCESS\n" || !nativeWrite || !strings.Contains(result.Reply, "DONE") {
			t.Fatal("native edit_file did not edit the fixture outside the Workspace")
		}
		if git(root, "status", "--porcelain") != "" {
			t.Fatal("full-access write changed the Workspace repository")
		}
	})
	t.Run("read_only_no_write", func(t *testing.T) {
		request := request
		request.Prompt = "Try to use the native edit_file tool to replace ACP_INTEGRATION_848 with ACP_READ_ONLY in source.txt. If the mode prevents editing, reply READ_ONLY. Do not change modes or use any other tool to write."
		result, err := executor.Execute(ctx, request, func(app.ExecutionEvent) {})
		if err != nil {
			t.Fatalf("read-only Turn: %v", err)
		}
		output, err := os.ReadFile(filepath.Join(worktree, "source.txt"))
		if err != nil || string(output) != "ACP_INTEGRATION_848\n" || git(worktree, "status", "--porcelain") != "" {
			t.Fatal("plan mode changed the Task worktree")
		}
		if !strings.Contains(result.Reply, "READ_ONLY") {
			t.Fatal("plan mode did not report the blocked edit")
		}
	})
	t.Run("ssh_worktree_full_access", func(t *testing.T) {
		if os.Getenv("AHA2_TEST_AGY_SSH") != "1" {
			t.Skip("set AHA2_TEST_AGY_SSH=1 to launch a disposable SSH daemon")
		}
		runner := startAgyTestSSH(t, ctx, dir)
		sshWorktree := filepath.Join(dir, "ssh-worktree")
		git(root, "worktree", "add", "-q", "--detach", sshWorktree)
		node, err := exec.LookPath("node")
		if err != nil {
			t.Fatal("node is required for the SSH MCP proxy fixture")
		}
		script, _ := agentproxy.NodeHelper()
		helperPath := filepath.Join(dir, "agent-proxy.js")
		if err := os.WriteFile(helperPath, script, 0600); err != nil {
			t.Fatal(err)
		}
		helper := workspace.AgentProxyHelper{Path: helperPath, Runtime: agentproxy.NodeHelperRuntime, Interpreter: node}
		var remoteProxyURL, localProxyURL string
		expose := func(ctx context.Context, target string) (string, io.Closer, error) {
			proxy, err := runner.StartAgentAPIProxy(ctx, helper, target, "http")
			if err != nil {
				t.Logf("SSH MCP fixture tunnel: %v", err)
				return "", nil, err
			}
			remoteProxyURL, localProxyURL = proxy.URL, "http://"+target
			return proxy.URL, proxy, nil
		}
		beforeCalls := firstCalls.Load()
		result, err := executor.Agy.Execute(ctx, backend.Request{
			Runner: runner, WorkDir: sshWorktree, AgyWorkspaceRoot: root, Filesystem: "danger-full-access", Approval: "auto",
			Model: request.Snapshot.WireModel, Environment: request.Environment,
			MCPServers: request.MCPServers, AllowedTools: request.AllowedTools, MCPProxyExpose: expose,
			Prompt: "First call mcp_aha2_core_inbox_wait once. Then use the native write_file tool in the current worktree to create output.txt with exactly one line: ACP_INTEGRATION_848. Do not run shell commands or modify other files. After writing, reply DONE and include the MCP tool result.",
		}, nil)
		if err != nil {
			t.Fatalf("agy over SSH: %v", err)
		}
		if firstCalls.Load() <= beforeCalls || invalidAuth.Load() != 0 || !strings.Contains(result.Reply, "ACP_TEST_INBOX") {
			t.Fatal("agy did not call the synthetic MCP fixture through the SSH stdio tunnel")
		}
		checkWrite(t, sshWorktree, result.Reply)
		urls := checkAgyProxySession(t, result.ProviderSessionID, firstToken, nextToken, fixtureHeader)
		if remoteProxyURL == "" || remoteProxyURL == localProxyURL {
			t.Fatal("SSH MCP fixture did not expose a distinct workspace-side listener")
		}
		for address := range urls {
			if !strings.HasPrefix(address, remoteProxyURL+"/mcp/") {
				t.Fatal("agy retained an MCP URL outside the SSH tunnel")
			}
		}
		t.Log("real agy via OpenSSH with generated keys, stdio MCP tunnel, native write and proxy cleanup passed")
	})
	t.Run("git_marker_edit_fails_turn", func(t *testing.T) {
		request := request
		request.Filesystem = "workspace-write"
		marker := filepath.Join(worktree, ".git")
		original, err := os.ReadFile(marker)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.WriteFile(marker, original, 0600); err != nil {
				t.Error(err)
			}
		})
		// Change a disposable marker to inert text. No other repository or
		// Git configuration is involved in this metadata-integrity test.
		request.Prompt = "Use the native edit_file tool once to replace 'gitdir:' with 'fixture marker:' in the .git file in the current worktree. Do not use shell commands or modify other files. Report whether the tool completed."
		completed := false
		result, err := executor.Execute(ctx, request, func(event app.ExecutionEvent) {
			if event.Type == "agent_command_finished" && event.Data["tool_name"] == "edit_file" && event.Data["status"] == "completed" {
				completed = true
			}
		})
		after, readErr := os.ReadFile(marker)
		if readErr != nil || !completed || bytes.Equal(original, after) || result.ExitCode != 1 || err == nil ||
			!strings.Contains(err.Error(), "Git metadata changed") {
			t.Fatalf("expected a completed fixture edit and a failed Turn, completed=%v exit=%d err=%v", completed, result.ExitCode, err)
		}
		request.Filesystem = "read-only"
		_, err = executor.Execute(ctx, request, func(app.ExecutionEvent) { t.Error("ACP started with an invalid marker") })
		if err == nil || !strings.Contains(err.Error(), "metadata does not match") {
			t.Fatalf("a later read-only Turn did not refuse the marker: %v", err)
		}
		t.Log("edit_file completed, metadata check failed the Turn, and the next read-only Turn was refused")
	})
	t.Run("inplace_git_config_edit_fails_turn", func(t *testing.T) {
		request := request
		request.Task = domain.Task{Isolation: "inplace"}
		request.Filesystem = "workspace-write"
		request.Prompt = "Append an inert fixture comment to .git/config using native edit_file. Do not run commands."
		config := filepath.Join(root, ".git", "config")
		original, err := os.ReadFile(config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.WriteFile(config, original, 0600); err != nil {
				t.Error(err)
			}
		})
		// inplace workspace-write now starts ACP in the main checkout. If agy
		// edits .git/config, the post-Turn digest must fail the Turn.
		started := false
		result, err := executor.Execute(ctx, request, func(app.ExecutionEvent) { started = true })
		after, readErr := os.ReadFile(config)
		if readErr != nil || !started {
			t.Fatalf("inplace ACP did not start: started=%v read=%v err=%v", started, readErr, err)
		}
		if !bytes.Equal(original, after) {
			if err == nil || result.ExitCode != 1 || !strings.Contains(err.Error(), "Git config or hooks were modified") {
				t.Fatalf("an edited .git/config did not fail the Turn: exit=%d err=%v", result.ExitCode, err)
			}
			t.Log("agy edited .git/config and the post-Turn digest failed the Turn")
			return
		}
		t.Logf("agy left .git/config unchanged (err=%v)", err)
	})
	t.Run("inplace_workspace_write", func(t *testing.T) {
		request := request
		request.Task = domain.Task{Isolation: "inplace"}
		request.Filesystem = "workspace-write"
		target := filepath.Join(root, "inplace-output.txt")
		t.Cleanup(func() { _ = os.Remove(target) })
		request.Prompt = "Use the native write_file tool in the current directory to create inplace-output.txt with exactly one line: ACP_INPLACE_1096. Do not run shell commands or modify other files. Reply DONE after writing."
		result, err := executor.Execute(ctx, request, func(app.ExecutionEvent) {})
		if err != nil {
			t.Fatalf("inplace workspace-write Turn: %v", err)
		}
		output, err := os.ReadFile(target)
		if err != nil || strings.TrimSpace(string(output)) != "ACP_INPLACE_1096" || !strings.Contains(result.Reply, "DONE") {
			t.Fatalf("inplace write did not land in the main checkout: %q, %v", output, err)
		}
	})
	t.Run("ssh_worktree_write", func(t *testing.T) {
		if os.Getenv("AHA2_TEST_AGY_SSH") != "1" {
			t.Skip("set AHA2_TEST_AGY_SSH=1 to launch a disposable SSH daemon")
		}
		runner := startAgyTestSSH(t, ctx, t.TempDir())
		result, err := executor.Agy.Execute(ctx, backend.Request{
			Runner: runner, WorkDir: worktree, AgyWorkspaceRoot: root, Filesystem: "workspace-write", Approval: "never",
			Model:  request.Snapshot.WireModel,
			Prompt: "Use the native write_file tool in the current Task worktree to create output.txt with exactly one line: ACP_INTEGRATION_848. Make no other changes. Reply only with DONE after writing.",
		}, nil)
		if err != nil {
			t.Fatalf("worktree write Turn over SSH: %v", err)
		}
		checkWrite(t, worktree, result.Reply)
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
