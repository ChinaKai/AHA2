package backend

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

type agyTestRunner struct {
	run   func(context.Context, workspace.Command, workspace.LineHandler) (workspace.Result, error)
	scans int
	dirty bool
}

func (*agyTestRunner) StreamsInput() bool { return true }

func (runner *agyTestRunner) Run(ctx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
	if command.Executable == "bash" {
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

func TestAgyACPLifecycle(t *testing.T) {
	for _, resume := range []bool{false, true} {
		name := "new"
		mode := "default"
		filesystem := "workspace-write"
		if resume {
			name, mode, filesystem = "load", "plan", "read-only"
		}
		t.Run(name, func(t *testing.T) {
			const token = "synthetic-test-credential"
			var methods []string
			var permissions []string
			runner := &agyTestRunner{run: func(ctx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
				if command.Dir != "/task" || command.Executable != "agy" || command.Args[0] != "acp" ||
					!command.KillTree || strings.Contains(strings.Join(command.Args, " "), token) {
					t.Error("invalid process invocation")
				}
				update := func(kind string, data map[string]any) {
					data["sessionUpdate"] = kind
					agyTestEncode(t, onLine, agyRPCMessage{Method: "session/update", Params: map[string]any{"sessionId": "s1", "update": data}})
				}
				permission := func(id, name string) {
					agyTestEncode(t, onLine, agyRPCMessage{ID: json.RawMessage(id), Method: "session/request_permission", Params: map[string]any{
						"sessionId": "s1",
						"toolCall":  map[string]string{"name": name, "kind": "other"},
						"options":   []map[string]string{{"optionId": "a", "kind": "allow_once"}, {"optionId": "r", "kind": "reject_once"}},
					}})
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
							if json.Unmarshal(params.MCP[0], &http) != nil || http.URL != "http://127.0.0.1:9191/mcp" ||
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
							"modes":     map[string]any{"availableModes": []map[string]string{{"id": "plan"}, {"id": "default"}}},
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
						permission("\"permission-a\"", "mcp_aha2_core_inbox_wait")
						permission("\"permission-b\"", "mcp_aha2_core_unknown")
						continue
					case "":
						var result struct {
							Outcome struct {
								ID string `json:"optionId"`
							} `json:"outcome"`
						}
						if json.Unmarshal(message.Result, &result) != nil {
							t.Error("invalid ACP permission response")
						}
						permissions = append(permissions, result.Outcome.ID)
						if len(permissions) == 2 {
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
			run := runner.run
			runner.run = func(ctx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
				command.ReverseForward.OnResolved("http://127.0.0.1:9191")
				return run(ctx, command, onLine)
			}
			request := Request{
				Runner: runner, WorkDir: "/task", Filesystem: filesystem, Model: "provider-model",
				Environment:    map[string]string{"API_URL": "http://127.0.0.1:8766", "AHA2_AGENT_API_TOKEN": token},
				ReverseForward: &workspace.ReverseForward{EnvName: "API_URL"},
				MCPServers: []MCPServer{
					{Name: "aha2_core", Transport: "http", URLFromEnv: "API_URL", URLPath: "/mcp"},
					{Name: "stdio", Transport: "stdio", Command: "mcp"},
				},
				AllowedTools: []string{"mcp__aha2_core__inbox_wait"},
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
			if got := strings.Join(methods, " "); got != "initialize session/"+name+" session/set_mode session/set_model session/prompt" {
				t.Errorf("ACP methods = %s", got)
			}
			if got := strings.Join(permissions, " "); got != "a r" {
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
	for _, dirty := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		sawCancel := false
		runner := &agyTestRunner{dirty: dirty, run: func(ctx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
			var promptID json.RawMessage
			for line := range command.Input {
				var request agyWireMessage
				_ = json.Unmarshal([]byte(line), &request)
				var result any
				switch request.Method {
				case "initialize":
					result = map[string]any{"protocolVersion": 1}
				case "session/new":
					result = map[string]any{"sessionId": "s1", "modes": map[string]any{"availableModes": []map[string]string{{"id": "plan"}}}}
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
					agyTestEncode(t, onLine, agyRPCMessage{ID: promptID, Result: map[string]string{"stopReason": "cancelled"}})
					continue
				}
				agyTestEncode(t, onLine, agyRPCMessage{ID: request.ID, Result: result})
			}
			return workspace.Result{}, nil
		}}
		_, err := (Agy{}).Execute(ctx, Request{Runner: runner, WorkDir: "/task", Filesystem: "read-only"}, nil)
		cancel()
		if !sawCancel {
			t.Fatal("no ACP cancel notification was sent before shutting down")
		}
		if dirty {
			if err == nil || !strings.Contains(err.Error(), "workspace changed") {
				t.Errorf("expected workspace change failure, got %v", err)
			}
		} else if !errors.Is(err, context.Canceled) {
			t.Errorf("cancel error = %v", err)
		}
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
}

func TestAgyACPRejectsMCPRegistrationsWithCredentialsBeforeStarting(t *testing.T) {
	for _, server := range []MCPServer{
		{Name: "core", Transport: "http", BearerTokenEnv: "AHA2_AGENT_API_TOKEN"},
		{Name: "headers", Transport: "http", Headers: map[string]string{"Authorization": "synthetic"}},
		{Name: "stdio", Transport: "stdio", Env: map[string]string{"TOKEN": "synthetic"}},
	} {
		// The nil runner would fail a later transport check. The credential
		// guard must report the incompatibility before spawning any process.
		_, err := (Agy{}).Execute(context.Background(), Request{MCPServers: []MCPServer{server}}, nil)
		if err == nil || !strings.Contains(err.Error(), "MCP credentials are disabled") {
			t.Errorf("%s did not fail closed before startup: %v", server.Name, err)
		}
	}
}
