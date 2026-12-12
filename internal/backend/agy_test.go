package backend

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

type agyWindowsTestRunner struct{ agyTestRunner }

func (*agyWindowsTestRunner) DetectedPlatform() string { return "windows/amd64" }

func TestAgyWindowsAdapterUsesPowerShellSafetyChecks(t *testing.T) {
	const root = `C:\Windows Workspace`
	const dir = root + `\task`
	const managedProfile = `C:\Users\Ag y\.aha2-agy-profiles\session-fixture`
	for _, tc := range []struct {
		name, filesystem, mode, failure string
		checks                          []string
		cancelDuringVerify              bool
	}{
		{"read-only", "read-only", "plan", "", []string{"metadata", "read", "metadata", "read"}, false},
		{"read-only change", "read-only", "plan", "workspace changed", []string{"metadata", "read", "metadata", "read"}, false},
		{"cancel during verification", "read-only", "plan", "context canceled", []string{"metadata", "read", "metadata", "read"}, true},
		{"workspace-write", "workspace-write", "accept-edits", "", []string{"root", "metadata", "metadata"}, false},
		{"invalid worktree", "workspace-write", "", "metadata does not match", []string{"root", "metadata"}, false},
		{"full access", "danger-full-access", "default", "", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var checks []string
			profile := ""
			if tc.name == "workspace-write" {
				profile = managedProfile
			}
			started := false
			runner := &agyWindowsTestRunner{}
			runner.run = func(_ context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
				if command.Executable == "powershell.exe" {
					if command.Env["AHA2_GIT_METADATA_DIR"] != "" {
						checks = append(checks, "metadata")
						if command.Env["AHA2_GIT_METADATA_ROOT"] != root || command.Dir != dir {
							t.Error("unexpected metadata check paths")
						}
						if tc.name == "invalid worktree" {
							return workspace.Result{ExitCode: 1}, nil
						}
						common := root + `\.git`
						return workspace.Result{Stdout: strings.Join([]string{dir, common + `\worktrees\task`, common, "Zml4dHVyZQ=="}, "\r\n") + "\r\n"}, nil
					}
					mode := command.Env["AHA2_AGY_CHECK"]
					checks = append(checks, mode)
					if !reflect.DeepEqual(command.Args, agyWindowsWorkspaceArgs) || command.Dir != command.Env["AHA2_AGY_CHECK_DIR"] {
						t.Errorf("unexpected safety check: %#v", command)
					}
					switch mode {
					case "read":
						if tc.cancelDuringVerify && len(checks) == 4 {
							cancel()
						}
						if tc.name == "read-only change" && len(checks) == 4 {
							return workspace.Result{Stdout: strings.Repeat("b", 64) + "\r\n"}, nil
						}
						return workspace.Result{Stdout: strings.Repeat("a", 64) + "\r\n"}, nil
					case "root":
						return workspace.Result{Stdout: root + "\r\n"}, nil
					}
					return workspace.Result{}, errors.New("unexpected safety check")
				}
				started = true
				wantArgs := []string{"acp", "--log-file", "NUL", "--cli_log_file", "NUL"}
				expectedFileStorage := ""
				if profile != "" {
					wantArgs = append(wantArgs, "--gemini-dir", profile)
					expectedFileStorage = "1"
				}
				if command.Env["AGY_CLI_FORCE_FILE_TOKEN_STORAGE"] != expectedFileStorage {
					t.Fatal("unexpected agy file token storage override")
				}
				if tc.filesystem == "danger-full-access" {
					wantArgs = append(wantArgs, "--dangerously-skip-permissions")
				}
				if command.Executable != "agy" || command.Dir != dir || !reflect.DeepEqual(command.Args, wantArgs) {
					t.Errorf("unexpected Windows ACP command: %#v", command)
				}
				for line := range command.Input {
					var message agyWireMessage
					if err := json.Unmarshal([]byte(line), &message); err != nil {
						return workspace.Result{}, err
					}
					var result any = map[string]any{}
					switch message.Method {
					case "initialize":
						result = map[string]any{"protocolVersion": 1}
					case "session/new":
						result = map[string]any{"sessionId": "win", "modes": map[string]any{"availableModes": []agyMode{{ID: tc.mode}}}}
					case "session/prompt":
						agyTestEncode(t, onLine, agyRPCMessage{Method: "session/update", Params: map[string]any{"sessionId": "win", "update": map[string]any{
							"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "text", "text": "ok"},
						}}})
						result = map[string]string{"stopReason": "end_turn"}
					}
					agyTestEncode(t, onLine, agyRPCMessage{ID: message.ID, Result: result})
				}
				return workspace.Result{}, nil
			}
			var replies []Event
			result, err := (Agy{}).Execute(ctx, Request{
				Runner: runner, WorkDir: dir, AgyWorkspaceRoot: root, Filesystem: tc.filesystem, Approval: "never", Model: "default", AgyProfileDir: profile,
			}, func(event Event) {
				if event.Type == "agent_message" {
					replies = append(replies, event)
					if !reflect.DeepEqual(checks, tc.checks) {
						t.Errorf("reply emitted before workspace checks completed: %v", checks)
					}
				}
			})
			if !reflect.DeepEqual(checks, tc.checks) || started != (tc.mode != "") {
				t.Fatalf("checks = %v, started = %v", checks, started)
			}
			if tc.failure != "" {
				if err == nil || !strings.Contains(err.Error(), tc.failure) {
					t.Fatalf("unexpected error: %v", err)
				}
			} else if err != nil || result.Reply != "ok" {
				t.Fatalf("result = %#v, err = %v", result, err)
			}
			if tc.cancelDuringVerify && !errors.Is(err, context.Canceled) {
				t.Fatalf("late cancellation = %v, want context.Canceled", err)
			}
			if started && (len(replies) != 1 || replies[0].Data["text"] != "ok" ||
				replies[0].Data["final"] != (err == nil) || replies[0].Data["intermediate"] != (err != nil)) {
				t.Fatalf("reply events = %+v after err = %v", replies, err)
			}
		})
	}
}

type agyTestRunner struct {
	run   func(context.Context, workspace.Command, workspace.LineHandler) (workspace.Result, error)
	scans int
	dirty bool
}

func (*agyTestRunner) StreamsInput() bool { return true }

func (runner *agyTestRunner) Run(ctx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
	if command.Executable == "bash" {
		if command.Args[2] == "aha2-git-metadata" {
			common := command.Args[3] + "/.git"
			admin := common
			marker := "-"
			if command.Dir != command.Args[3] {
				admin = common + "/worktrees/task"
				marker = "Zml4dHVyZQ=="
			}
			return workspace.Result{Stdout: strings.Join([]string{command.Dir, admin, common, marker}, "\n") + "\n"}, nil
		}
		if command.Args[len(command.Args)-1] == "root" {
			return workspace.Result{Stdout: command.Dir + "\n"}, nil
		}
		runner.scans++
		digit := "a"
		if runner.dirty && runner.scans > 1 {
			digit = "b"
		}
		return workspace.Result{Stdout: strings.Repeat(digit, 40)}, nil
	}
	return runner.run(ctx, command, onLine)
}

func agyTestEncode(t *testing.T, onLine workspace.LineHandler, message agyRPCMessage) {
	t.Helper()
	message.Version = "2.0"
	line, err := json.Marshal(message)
	if err != nil {
		t.Error(err)
		return
	}
	onLine(string(line))
}

func agyTestPermission(t *testing.T, onLine workspace.LineHandler, id, sessionID, tool string) {
	t.Helper()
	requestID, err := json.Marshal(id)
	if err != nil {
		t.Error(err)
		return
	}
	agyTestEncode(t, onLine, agyRPCMessage{
		ID: requestID, Method: "session/request_permission", Params: map[string]any{
			"sessionId": sessionID,
			"toolCall":  map[string]string{"name": tool, "kind": "other"},
			"options":   []map[string]string{{"optionId": "a", "kind": "allow_once"}, {"optionId": "r", "kind": "reject_once"}},
		},
	})
}

func agyTestPermissionOption(t *testing.T, data json.RawMessage) string {
	t.Helper()
	var result struct {
		Outcome struct {
			Kind string `json:"outcome"`
			ID   string `json:"optionId"`
		} `json:"outcome"`
	}
	if json.Unmarshal(data, &result) != nil || result.Outcome.Kind != "selected" {
		t.Error("invalid ACP permission response")
		return ""
	}
	return result.Outcome.ID
}

func TestAgyACPLifecycle(t *testing.T) {
	for _, resume := range []bool{false, true} {
		name := "new"
		mode := "accept-edits"
		filesystem := "workspace-write"
		if resume {
			name, mode, filesystem = "load", "plan", "read-only"
		}
		wireModel := "provider-model"
		if resume {
			wireModel = "default"
		}
		t.Run(name, func(t *testing.T) {
			const token = "synthetic-test-credential"
			const mcpBearerEnv = "AGY_TEST_MCP_BEARER"
			var methods []string
			var permissions []string
			runner := &agyTestRunner{run: func(ctx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
				if command.Dir != "/task" || command.Executable != "agy" || command.Args[0] != "acp" ||
					!command.KillTree || strings.Contains(strings.Join(command.Args, " "), token) {
					t.Error("invalid process invocation")
				}
				if command.Env["AHA2_AGENT_API_TOKEN"] != "" || command.Env[mcpBearerEnv] != "" {
					t.Error("the ACP process inherited an AHA API or MCP bearer credential")
				}
				update := func(kind string, data map[string]any) {
					data["sessionUpdate"] = kind
					agyTestEncode(t, onLine, agyRPCMessage{Method: "session/update", Params: map[string]any{"sessionId": "s1", "update": data}})
				}
				var promptID json.RawMessage
				for line := range command.Input {
					var message agyWireMessage
					if err := json.Unmarshal([]byte(line), &message); err != nil || message.Version != "2.0" || !strings.HasSuffix(line, "\n") {
						t.Error("invalid NDJSON from ACP client")
						return workspace.Result{}, errors.New("test ACP client did not send NDJSON")
					}
					if message.Method != "" {
						methods = append(methods, message.Method)
					}
					var result any
					switch message.Method {
					case "initialize":
						result = map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]bool{"loadSession": true}}
					case "session/new", "session/load":
						var params struct {
							CWD     string            `json:"cwd"`
							Session string            `json:"sessionId"`
							MCP     []json.RawMessage `json:"mcpServers"`
						}
						if json.Unmarshal(message.Params, &params) != nil || params.CWD != "/task" ||
							len(params.MCP) != 2 || (resume && params.Session != "s1") {
							t.Error("invalid session registration")
						} else {
							var http agyHTTPMCP
							var stdio agyStdioMCP
							if json.Unmarshal(params.MCP[0], &http) != nil || !strings.HasPrefix(http.URL, "http://127.0.0.1:9191/mcp/") ||
								http.Headers == nil || len(http.Headers) != 0 {
								t.Error("invalid HTTP MCP headers or forwarded address")
							}
							if json.Unmarshal(params.MCP[1], &stdio) != nil || stdio.Env == nil || len(stdio.Env) != 0 ||
								strings.Contains(string(params.MCP[1]), `"type"`) {
								t.Error("invalid stdio MCP registration")
							}
						}
						if message.Method == "session/load" {
							update("agent_message_chunk", map[string]any{"content": map[string]string{"type": "text", "text": "previous turn"}})
						}
						result = map[string]any{
							"sessionId": "s1",
							"models":    map[string]any{"availableModels": []map[string]string{{"modelId": "provider-model"}}, "currentModelId": "host-default"},
							"modes":     map[string]any{"availableModes": []map[string]string{{"id": "plan"}, {"id": "accept-edits"}}},
						}
					case "session/set_mode", "session/set_model":
						var params map[string]string
						if json.Unmarshal(message.Params, &params) != nil || params["sessionId"] != "s1" ||
							(message.Method == "session/set_mode" && params["modeId"] != mode) ||
							(message.Method == "session/set_model" && params["modelId"] != "provider-model") {
							t.Error("unexpected model or mode selection")
						}
						result = map[string]any{}
					case "session/prompt":
						promptID = message.ID
						agyTestPermission(t, onLine, "permission-a", "s1", "mcp_aha2-pet_aha_pet_work_state")
						agyTestPermission(t, onLine, "permission-b", "s1", "mcp_aha2-pet_tool-with-hyphens")
						agyTestPermission(t, onLine, "permission-cross-session", "other-session", "mcp_aha2_core_inbox_wait")
						continue
					case "":
						permissions = append(permissions, agyTestPermissionOption(t, message.Result))
						if len(permissions) == 3 {
							update("agent_thought_chunk", map[string]any{"content": map[string]string{"type": "text", "text": "reason"}})
							update("tool_call_update", map[string]any{"status": "completed", "content": []any{}})
							update("agent_message_chunk", map[string]any{"content": map[string]string{"type": "text", "text": "reply synthetic-test-"}})
							update("agent_message_chunk", map[string]any{"content": map[string]string{"type": "text", "text": "credential"}})
							update("usage_update", map[string]any{"used": 123, "size": 1024})
							agyTestEncode(t, onLine, agyRPCMessage{ID: promptID, Result: map[string]any{
								"stopReason": "end_turn", "usage": map[string]int{"inputTokens": 9, "outputTokens": 3},
							}})
						}
						continue
					default:
						t.Errorf("unhandled method %s", message.Method)
					}
					agyTestEncode(t, onLine, agyRPCMessage{ID: message.ID, Result: result})
				}
				return workspace.Result{}, nil
			}}
			request := Request{
				Runner: runner, WorkDir: "/task", AgyWorkspaceRoot: "/workspace", Filesystem: filesystem, Approval: "never", Model: wireModel,
				Environment: map[string]string{
					"API_URL":              "http://127.0.0.1:8766",
					"AHA2_AGENT_API_TOKEN": token,
					mcpBearerEnv:           "synthetic-mcp-credential",
				},
				MCPProxyExpose: func(_ context.Context, _ string) (string, io.Closer, error) {
					return "http://127.0.0.1:9191", io.NopCloser(strings.NewReader("")), nil
				},
				MCPServers: []MCPServer{
					{Name: "aha2-pet", Transport: "http", URLFromEnv: "API_URL", URLPath: "/mcp", BearerTokenEnv: mcpBearerEnv},
					{Name: "stdio", Transport: "stdio", Command: "mcp"},
				},
			}
			if resume {
				request.ProviderSessionID = "s1"
			}
			var usage map[string]any
			result, err := (Agy{}).Execute(context.Background(), request, func(event Event) {
				data, _ := json.Marshal(event.Data)
				if strings.Contains(string(data), token) {
					t.Error("ACP event exposed credential")
				}
				if event.Type == "agent_usage" {
					usage = event.Data["usage"].(map[string]any)
				}
			})
			if err != nil || result.Reply != "reply [redacted]" || result.ProviderSessionID != "s1" {
				t.Fatalf("unexpected result: %+v, error: %v", result, err)
			}
			wantMethods := "initialize session/" + name + " session/set_mode"
			if wireModel != "default" {
				wantMethods += " session/set_model"
			}
			wantMethods += " session/prompt"
			if got := strings.Join(methods, " "); got != wantMethods {
				t.Errorf("ACP methods = %s", got)
			}
			if got := strings.Join(permissions, " "); got != "a a r" {
				t.Errorf("permission decisions = %s", got)
			}
			if usage["input_tokens"] != int64(9) || usage["context_window"] != int64(1024) {
				t.Errorf("unexpected usage: %+v", usage)
			}
			if resume && runner.scans != 2 {
				t.Errorf("read-only scans = %d", runner.scans)
			}
		})
	}
}

func TestAgyACPCancelAndReadOnlyChange(t *testing.T) {
	for _, tc := range []struct {
		filesystem, mode string
		dirty            bool
	}{
		{filesystem: "read-only", mode: "plan"},
		{filesystem: "read-only", mode: "plan", dirty: true},
		{filesystem: "danger-full-access", mode: "default"},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		sawCancel := false
		cancelPermission := ""
		runner := &agyTestRunner{dirty: tc.dirty, run: func(ctx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
			var promptID json.RawMessage
			for line := range command.Input {
				var request agyWireMessage
				_ = json.Unmarshal([]byte(line), &request)
				var result any
				switch request.Method {
				case "initialize":
					result = map[string]any{"protocolVersion": 1}
				case "session/new":
					result = map[string]any{"sessionId": "s1", "modes": map[string]any{"availableModes": []agyMode{{ID: tc.mode}}}}
				case "session/set_mode":
					result = map[string]any{}
				case "session/prompt":
					promptID = request.ID
					cancel()
					continue
				case "session/cancel":
					if len(request.ID) == 0 && strings.Contains(string(request.Params), "\"sessionId\":\"s1\"") && ctx.Err() == nil {
						sawCancel = true
					}
					agyTestPermission(t, onLine, "during-cancel", "s1", "mcp_fixture_read")
					continue
				case "":
					if string(request.ID) != `"during-cancel"` {
						t.Error("unexpected permission response during cancel")
					}
					cancelPermission = agyTestPermissionOption(t, request.Result)
					agyTestEncode(t, onLine, agyRPCMessage{ID: promptID, Result: map[string]string{"stopReason": "cancelled"}})
					continue
				}
				agyTestEncode(t, onLine, agyRPCMessage{ID: request.ID, Result: result})
			}
			return workspace.Result{}, nil
		}}
		_, err := (Agy{}).Execute(ctx, Request{
			Runner: runner, WorkDir: "/task", Filesystem: tc.filesystem, Approval: "never",
			MCPServers: []MCPServer{{Name: "fixture", Transport: "stdio", Command: "fixture"}},
		}, nil)
		cancel()
		if !sawCancel {
			t.Fatal("no ACP cancel notification was sent before shutting down")
		}
		if cancelPermission != "r" {
			t.Errorf("permission during %s cancellation = %q, want reject_once", tc.filesystem, cancelPermission)
		}
		if tc.dirty {
			if err == nil || !strings.Contains(err.Error(), "workspace changed") {
				t.Errorf("expected workspace change failure, got %v", err)
			}
		} else if !errors.Is(err, context.Canceled) {
			t.Errorf("cancel error = %v", err)
		}
	}
}

func TestAgyACPGroupsMessageChunksAtToolStartsAndEndTurn(t *testing.T) {
	runner := &agyTestRunner{run: func(_ context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
		update := func(kind string, fields map[string]any) {
			fields["sessionUpdate"] = kind
			agyTestEncode(t, onLine, agyRPCMessage{Method: "session/update", Params: map[string]any{
				"sessionId": "fixture", "update": fields,
			}})
		}
		chunk := func(text string) {
			update("agent_message_chunk", map[string]any{"content": map[string]string{"type": "text", "text": text}})
		}
		for line := range command.Input {
			var message agyWireMessage
			if err := json.Unmarshal([]byte(line), &message); err != nil {
				return workspace.Result{}, err
			}
			var result any = map[string]any{}
			switch message.Method {
			case "initialize":
				result = map[string]int{"protocolVersion": 1}
			case "session/new":
				result = map[string]any{"sessionId": "fixture", "modes": map[string]any{"availableModes": []agyMode{{ID: "default"}}}}
			case "session/prompt":
				chunk("先检查")
				update("usage_update", map[string]any{"used": 1, "size": 100})
				chunk("第一处。")
				update("tool_call", map[string]any{"toolCallId": "1", "status": "in_progress", "name": "read_file"})
				chunk("再检查")
				update("tool_call_update", map[string]any{"toolCallId": "1", "status": "completed"})
				chunk("第二处。")
				update("tool_call", map[string]any{"toolCallId": "2", "name": "read_file"})
				chunk("已完成。\n\n凭据是 synthetic-")
				chunk("test-secret。")
				result = map[string]string{"stopReason": "end_turn"}
			}
			agyTestEncode(t, onLine, agyRPCMessage{ID: message.ID, Result: result})
		}
		return workspace.Result{}, nil
	}}
	var got []string
	// The quiet-window flush is pinned off so only usage_update shows text
	// early; TestAgyACPShowsReplyWhileABackgroundToolHangs covers the timer.
	result, err := (Agy{MessageFlushDelay: time.Hour}).Execute(context.Background(), Request{
		Runner: runner, WorkDir: "/task", Filesystem: "danger-full-access", Approval: "never",
		Environment: map[string]string{"AHA2_AGENT_API_TOKEN": "synthetic-test-secret"},
	}, func(event Event) {
		switch event.Type {
		case "agent_message":
			kind := "unclassified"
			if event.Data["intermediate"] == true && event.Data["final"] == false {
				kind = "update"
			} else if event.Data["final"] == true && event.Data["intermediate"] == false {
				kind = "final"
			} else if event.Data["final"] == false && event.Data["intermediate"] == false && event.Data["streaming"] == true {
				kind = "stream"
			}
			got = append(got, kind, event.Data["text"].(string))
		case "agent_command_started", "agent_command_finished":
			got = append(got, event.Type, event.Data["item_id"].(string))
		}
	})
	const final = "已完成。\n\n凭据是 [redacted]。"
	if err != nil || result.Reply != final {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	// usage_update ends a model step and shows its text as the stream
	// placeholder; the tool start then stores the whole segment once.
	want := []string{"stream", "先检查", "update", "先检查第一处。", "agent_command_started", "1", "agent_command_finished", "1",
		"update", "再检查第二处。", "agent_command_started", "2", "final", final}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("event order/content = %q, want %q", got, want)
	}
}

func TestAgyACPToolOnlyEndTurn(t *testing.T) {
	run := func(t *testing.T, scenario string) (Result, error, []Event) {
		t.Helper()
		runner := &agyTestRunner{run: func(ctx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
			var promptID json.RawMessage
			for line := range command.Input {
				var message agyWireMessage
				if err := json.Unmarshal([]byte(line), &message); err != nil {
					return workspace.Result{}, err
				}
				update := func(kind string, data map[string]any) {
					data["sessionUpdate"] = kind
					agyTestEncode(t, onLine, agyRPCMessage{Method: "session/update", Params: map[string]any{"sessionId": "s1", "update": data}})
				}
				var result any
				switch message.Method {
				case "initialize":
					result = map[string]any{"protocolVersion": 1}
				case "session/new":
					result = map[string]any{
						"sessionId": "s1",
						"modes":     map[string]any{"availableModes": []map[string]string{{"id": "accept-edits"}}},
					}
				case "session/set_mode":
					result = map[string]any{}
				case "session/prompt":
					promptID = message.ID
					switch scenario {
					case "completed":
						update("tool_call", map[string]any{"toolCallId": "call-1", "name": "write_file", "status": "in_progress"})
						update("tool_call_update", map[string]any{"toolCallId": "call-1", "name": "write_file", "status": "pending"})
						update("tool_call_update", map[string]any{"toolCallId": "call-1", "name": "write_file", "status": "completed"})
						update("tool_call", map[string]any{"toolCallId": "call-2", "name": "run_command", "status": "in_progress"})
						update("tool_call_update", map[string]any{"toolCallId": "call-2", "name": "run_command", "status": "failed"})
					case "not_completed":
						update("tool_call", map[string]any{"toolCallId": "call-1", "name": "run_command", "status": "in_progress"})
						update("tool_call_update", map[string]any{"toolCallId": "call-1", "name": "run_command", "status": "failed"})
						update("tool_call", map[string]any{"toolCallId": "call-2", "name": "write_file", "status": "in_progress"})
					}
					// agy emits no agent_message_chunk before this response.
					agyTestEncode(t, onLine, agyRPCMessage{ID: promptID, Result: map[string]string{"stopReason": "end_turn"}})
					continue
				default:
					t.Errorf("unhandled method %s", message.Method)
				}
				agyTestEncode(t, onLine, agyRPCMessage{ID: message.ID, Result: result})
			}
			return workspace.Result{}, nil
		}}
		var events []Event
		result, err := (Agy{}).Execute(context.Background(), Request{
			Runner: runner, WorkDir: "/task", AgyWorkspaceRoot: "/workspace",
			Filesystem: "workspace-write", Approval: "never",
		}, func(event Event) {
			events = append(events, event)
		})
		return result, err, events
	}

	checkSummaryEvent := func(t *testing.T, events []Event, reply string) {
		t.Helper()
		var agentMessages int
		for _, event := range events {
			if event.Type == "agent_message" {
				agentMessages++
				if event.Data["text"] != reply {
					t.Errorf("agent_message = %v, want the tool summary", event.Data["text"])
				}
			}
		}
		if agentMessages != 1 {
			t.Errorf("agent_message events = %d, want exactly the synthesized summary", agentMessages)
		}
	}

	t.Run("tools_run", func(t *testing.T) {
		result, err, events := run(t, "completed")
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("tool-only end_turn was treated as a failure: result=%+v err=%v", result, err)
		}
		for _, want := range []string{"end_turn", "没有返回最终文本", "write_file 1 次（完成 1）", "run_command 1 次（失败 1）"} {
			if !strings.Contains(result.Reply, want) {
				t.Errorf("tool summary %q is missing %q", result.Reply, want)
			}
		}
		if strings.Contains(result.Reply, "正常结束") {
			t.Errorf("summary still says 正常结束: %q", result.Reply)
		}
		checkSummaryEvent(t, events, result.Reply)
	})

	t.Run("no_tools", func(t *testing.T) {
		result, err, _ := run(t, "none")
		if err == nil || !strings.Contains(err.Error(), "agy returned no agent message") || result.ExitCode != 1 {
			t.Fatalf("empty end_turn should still fail: result=%+v err=%v", result, err)
		}
	})

	t.Run("no_completed_tool", func(t *testing.T) {
		result, err, events := run(t, "not_completed")
		if err == nil || !strings.Contains(err.Error(), "no tool completed") || result.ExitCode != 1 {
			t.Fatalf("silent end_turn without a completed tool should fail: result=%+v err=%v", result, err)
		}
		for _, want := range []string{"没有任何工具完成", "run_command 1 次（失败 1）", "write_file 1 次（未完成 1）"} {
			if !strings.Contains(result.Reply, want) {
				t.Errorf("tool summary %q is missing %q", result.Reply, want)
			}
			if !strings.Contains(err.Error(), want) {
				t.Errorf("failure error %q is missing %q", err, want)
			}
		}
		if strings.Contains(result.Reply, "正常结束") {
			t.Errorf("summary still says 正常结束: %q", result.Reply)
		}
		checkSummaryEvent(t, events, result.Reply)
	})
}

func TestAgyACPRejectsMismatchedLoadedSession(t *testing.T) {
	runner := &agyTestRunner{run: func(_ context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
		for line := range command.Input {
			var request agyWireMessage
			if err := json.Unmarshal([]byte(line), &request); err != nil {
				return workspace.Result{}, err
			}
			switch request.Method {
			case "initialize":
				agyTestEncode(t, onLine, agyRPCMessage{ID: request.ID, Result: map[string]any{
					"protocolVersion": 1, "agentCapabilities": map[string]bool{"loadSession": true},
				}})
			case "session/load":
				var params struct {
					SessionID string `json:"sessionId"`
				}
				if json.Unmarshal(request.Params, &params) != nil || params.SessionID != "expected-session" {
					t.Error("ACP did not request the saved session")
				}
				agyTestEncode(t, onLine, agyRPCMessage{ID: request.ID, Result: map[string]any{
					"sessionId": "different-session",
					"modes":     map[string]any{"availableModes": []map[string]string{{"id": "plan"}}},
				}})
			default:
				t.Errorf("ACP continued with %s after a mismatched session/load response", request.Method)
				return workspace.Result{}, errors.New("unexpected ACP method")
			}
		}
		return workspace.Result{}, nil
	}}
	_, err := (Agy{}).Execute(context.Background(), Request{
		Runner: runner, WorkDir: "/task", Filesystem: "read-only",
		ProviderSessionID: "expected-session",
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "loaded session ID did not match") {
		t.Fatalf("expected the mismatched session to be rejected, got %v", err)
	}
}

func TestAgyACPErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		payload string
		want    string
	}{
		{`not JSON`, "invalid JSON-RPC"},
		{`{"jsonrpc":"2.0","id":11,"result":{}}`, "unexpected JSON-RPC response ID"},
		{`{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"hidden synthetic-test-credential"}}`, "authentication required"},
		{`{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"hidden synthetic-test-credential"}}`, "JSON-RPC error -32603"},
		{"", "agy executable was not found"},
	} {
		runner := &agyTestRunner{run: func(ctx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
			if tc.payload == "" {
				return workspace.Result{ExitCode: 127}, nil
			}
			<-command.Input
			onLine(tc.payload)
			return workspace.Result{}, nil
		}}
		_, err := (Agy{}).Execute(context.Background(), Request{Runner: runner, WorkDir: "/task"}, nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "synthetic-test-credential") {
			t.Errorf("expected sanitized error containing %q, got %v", tc.want, err)
		}
	}
	if !errors.Is(mapAgyRPCError(&agyRPCError{Code: -32603, Message: "context window exceeded"}), ErrContextWindowExceeded) {
		t.Fatal("context window failure did not map to the existing backend sentinel")
	}
	for _, reason := range []string{"cancelled", "max_tokens", "max_turn_requests", "refusal", ""} {
		if agyStopError(reason, "partial reply") == nil {
			t.Errorf("stop reason %q was treated as success", reason)
		}
	}
	if err := agyStopError("end_turn", ""); err == nil || !strings.Contains(err.Error(), "no agent message") {
		t.Errorf("empty end_turn error = %v", err)
	}
	if err := agyStopError("end_turn", "reply"); err != nil {
		t.Errorf("end_turn with text failed: %v", err)
	}
}

func TestAgyACPRejectsStdioCredentialsBeforeStarting(t *testing.T) {
	runner := &agyTestRunner{run: func(context.Context, workspace.Command, workspace.LineHandler) (workspace.Result, error) {
		t.Error("agy process started with rejected stdio credentials")
		return workspace.Result{}, errors.New("unexpected agy launch")
	}}
	_, err := (Agy{}).Execute(context.Background(), Request{
		Runner: runner, WorkDir: "/task",
		MCPServers: []MCPServer{{Name: "stdio", Transport: "stdio", Env: map[string]string{"TOKEN": "synthetic"}}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "stdio MCP credentials are disabled") {
		t.Fatalf("unsafe stdio registration did not fail closed: %v", err)
	}
}

// Windows inplace write Turns use the same PowerShell checks: kind, then for a
// Git root the checkout metadata and the config/hooks digest before and after
// the Turn. A folder root re-resolves the root instead.
func TestAgyWindowsInplaceWriteChecks(t *testing.T) {
	const root = `C:\Windows Workspace`
	digest := workspace.Result{Stdout: strings.Repeat("c", 64) + "\r\n"}
	layout := workspace.Result{ExitCode: 3, Stderr: "config sets include.path\r\n"}
	unreadable := workspace.Result{ExitCode: 1, Stderr: "Access to the path is denied.\r\n"}
	gitChecks := []string{"root", "kind", "metadata", "admin", "metadata", "admin"}
	for _, tc := range []struct {
		name, kind, failure     string
		adminBefore, adminAfter workspace.Result
		checks                  []string
	}{
		{"git", "git", "", digest, digest, gitChecks},
		{"git config changed", "git", "Git config or hooks were modified", digest, workspace.Result{Stdout: strings.Repeat("d", 64) + "\r\n"}, gitChecks},
		{"layout refused before the Turn", "git", "does not support this Git layout (config sets include.path)", layout, digest, gitChecks[:4]},
		{"layout added during the Turn", "git", "Git config or hooks were modified (config sets include.path)", digest, layout, gitChecks},
		{"unreadable after the Turn", "git", "could not re-check the Git config and hooks", digest, unreadable, gitChecks},
		{"folder", "folder", "", digest, digest, []string{"root", "kind", "root", "root"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var checks []string
			acpStarted := false
			runner := &agyWindowsTestRunner{}
			runner.run = func(_ context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
				if command.Executable == "powershell.exe" {
					if command.Env["AHA2_GIT_METADATA_DIR"] != "" {
						checks = append(checks, "metadata")
						if command.Env["AHA2_GIT_METADATA_ROOT"] != root || command.Env["AHA2_GIT_METADATA_DIR"] != root {
							t.Error("inplace metadata check must use the Workspace root for both paths")
						}
						return workspace.Result{Stdout: strings.Join([]string{root, root + `\.git`, root + `\.git`, "-"}, "\r\n") + "\r\n"}, nil
					}
					mode := command.Env["AHA2_AGY_CHECK"]
					checks = append(checks, mode)
					if command.Env["AHA2_AGY_CHECK_DIR"] != root {
						t.Errorf("unexpected check directory: %#v", command.Env)
					}
					switch mode {
					case "root":
						return workspace.Result{Stdout: root + "\r\n"}, nil
					case "kind":
						return workspace.Result{Stdout: tc.kind + "\r\n"}, nil
					case "admin":
						if command.Env["AHA2_AGY_COMMON_DIR"] != root+`\.git` || command.Env["AHA2_AGY_GIT_DIR"] != root+`\.git` {
							t.Errorf("unexpected admin paths: %#v", command.Env)
						}
						if len(checks) > 4 {
							return tc.adminAfter, nil
						}
						return tc.adminBefore, nil
					}
					return workspace.Result{}, errors.New("unexpected safety check")
				}
				acpStarted = true
				if command.Dir != root {
					t.Errorf("agy started in %q, want the Workspace root", command.Dir)
				}
				for line := range command.Input {
					var message agyWireMessage
					if err := json.Unmarshal([]byte(line), &message); err != nil {
						return workspace.Result{}, err
					}
					var result any = map[string]any{}
					switch message.Method {
					case "initialize":
						result = map[string]any{"protocolVersion": 1}
					case "session/new":
						result = map[string]any{"sessionId": "win", "modes": map[string]any{"availableModes": []agyMode{{ID: "accept-edits"}}}}
					case "session/prompt":
						agyTestEncode(t, onLine, agyRPCMessage{Method: "session/update", Params: map[string]any{"sessionId": "win", "update": map[string]any{
							"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "text", "text": "ok"},
						}}})
						result = map[string]string{"stopReason": "end_turn"}
					}
					agyTestEncode(t, onLine, agyRPCMessage{ID: message.ID, Result: result})
				}
				return workspace.Result{}, nil
			}
			result, err := (Agy{}).Execute(context.Background(), Request{
				Runner: runner, WorkDir: root, AgyWorkspaceRoot: root, AgyInplace: true,
				Filesystem: "workspace-write", Approval: "never", Model: "default",
			}, nil)
			if !reflect.DeepEqual(checks, tc.checks) {
				t.Fatalf("checks = %v, want %v", checks, tc.checks)
			}
			if refusedBeforeTurn := tc.adminBefore.ExitCode != 0; acpStarted == refusedBeforeTurn {
				t.Fatalf("ACP started = %v; a layout refused before the Turn must not start agy", acpStarted)
			}
			if tc.failure != "" {
				if err == nil || !strings.Contains(err.Error(), tc.failure) {
					t.Fatalf("unexpected error: %v", err)
				}
			} else if err != nil || result.Reply != "ok" {
				t.Fatalf("result = %#v, err = %v", result, err)
			}
		})
	}
}
