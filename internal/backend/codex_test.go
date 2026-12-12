package backend

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

type idleCodexRunner struct{}

func (idleCodexRunner) Run(ctx context.Context, _ workspace.Command, _ workspace.LineHandler) (workspace.Result, error) {
	<-ctx.Done()
	return workspace.Result{ExitCode: 1}, ctx.Err()
}

type codexCommandRunner struct{ command workspace.Command }

func (runner *codexCommandRunner) Run(_ context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
	runner.command = command
	onLine(`{"type":"thread.started","thread_id":"session-tree"}`)
	onLine(`{"type":"item.completed","item":{"type":"agent_message","text":"done"}}`)
	return workspace.Result{ExitCode: 0}, nil
}

type workspaceLoginCodexRunner struct {
	codexCommandRunner
	login workspace.Command
	code  int
}

func (runner *workspaceLoginCodexRunner) Run(ctx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
	if len(command.Args) == 2 && command.Args[0] == "login" && command.Args[1] == "status" {
		runner.login = command
		return workspace.Result{ExitCode: runner.code, Stderr: "synthetic internal login detail"}, nil
	}
	return runner.codexCommandRunner.Run(ctx, command, onLine)
}

func TestCodexWorkspaceLoginUsesHostEnvironmentAndChecksAuth(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		model    string
		exitCode int
	}{
		{name: "default"},
		{name: "detected model", model: "gpt-workspace"},
		{name: "login unavailable", exitCode: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &workspaceLoginCodexRunner{code: tc.exitCode}
			request := Request{
				Runner: runner, WorkDir: t.TempDir(), CodexWorkspaceLogin: true, Model: tc.model,
				Environment: map[string]string{"CODEX_HOME": "managed-profile", "OPENAI_API_KEY": "synthetic", "OPENAI_BASE_URL": "https://provider.test"},
				MCPServers: []MCPServer{
					{Name: "aha2", Transport: "http", URL: "https://mcp.test/tools", Headers: map[string]string{"X-Auth": "synthetic-header"}},
				},
			}
			result, err := (Codex{Binary: "codex-workspace"}).Execute(t.Context(), request, nil)
			if runner.login.Executable != "codex-workspace" || runner.login.Dir != request.WorkDir {
				t.Fatal("login probe did not use the Turn executable and working directory")
			}
			if tc.exitCode != 0 {
				if err != ErrWorkspaceLoginUnavailable || runner.command.Executable != "" {
					t.Fatal("failed login exposed probe details or tried to start the Turn")
				}
				return
			}
			if err != nil || result.Reply != "done" {
				t.Fatalf("CLI run did not succeed after login: %v", err)
			}
			for _, command := range []workspace.Command{runner.login, runner.command} {
				for _, name := range []string{"CODEX_HOME", "OPENAI_API_KEY", "OPENAI_BASE_URL"} {
					if _, exists := command.Env[name]; exists {
						t.Errorf("workspace login passed an override for %s", name)
					}
				}
			}
			args := strings.Join(runner.command.Args, " ")
			if !strings.Contains(args, "mcp_servers.aha2=") || !strings.Contains(args, "env_http_headers") ||
				strings.Contains(args, "synthetic-header") {
				t.Fatal("unexpected Workspace login arguments")
			}
			modelArg := slices.Index(runner.command.Args, "-m")
			if tc.model == "" && modelArg != -1 {
				t.Fatal("Workspace login overrode the default model")
			}
			if tc.model != "" && (modelArg < 0 || modelArg+1 >= len(runner.command.Args) || runner.command.Args[modelArg+1] != tc.model) {
				t.Fatal("Workspace login did not pass the selected model")
			}
		})
	}
}

type codexUnphasedMessageRunner struct{}

func (codexUnphasedMessageRunner) Run(_ context.Context, _ workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
	onLine(`{"type":"thread.started","thread_id":"session-unphased"}`)
	onLine(`{"type":"item.completed","item":{"type":"agent_message","text":"first update"}}`)
	onLine(`{"type":"item.started","item":{"id":"tool-1","type":"command_execution","command":"verify","status":"in_progress"}}`)
	onLine(`{"type":"item.completed","item":{"id":"tool-1","type":"command_execution","command":"verify","status":"completed","exit_code":0}}`)
	onLine(`{"type":"item.completed","item":{"type":"agent_message","text":"second update"}}`)
	onLine(`{"type":"item.completed","item":{"type":"agent_message","text":"done"}}`)
	onLine(`{"type":"turn.completed","usage":{}}`)
	return workspace.Result{ExitCode: 0}, nil
}

func TestCodexExecutionAlwaysOwnsTheBackendProcessTree(t *testing.T) {
	t.Parallel()
	runner := &codexCommandRunner{}
	if _, err := (Codex{}).Execute(context.Background(), Request{Runner: runner, WorkDir: t.TempDir()}, nil); err != nil {
		t.Fatal(err)
	}
	if !runner.command.KillTree {
		t.Fatal("Codex backend descendants would survive turn or service cancellation")
	}
}

func TestCodexExecutionClassifiesUnphasedMessagesByStreamPosition(t *testing.T) {
	t.Parallel()
	messages := []Event{}
	result, err := (Codex{}).Execute(
		context.Background(),
		Request{Runner: codexUnphasedMessageRunner{}, WorkDir: t.TempDir()},
		func(event Event) {
			if event.Type == "agent_message" {
				messages = append(messages, event)
			}
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reply != "done" || len(messages) != 3 {
		t.Fatalf("result=%#v messages=%#v", result, messages)
	}
	for index, message := range messages {
		wantIntermediate := index < 2
		if message.Data["intermediate"] != wantIntermediate || message.Data["final"] != !wantIntermediate {
			t.Fatalf("message %d classification=%#v", index, message.Data)
		}
	}
}

func TestCodexIdleWatchdogReportsAndCancels(t *testing.T) {
	events := []string{}
	_, err := (Codex{IdleWarning: 10 * time.Millisecond, IdleTimeout: 35 * time.Millisecond, Heartbeat: 10 * time.Millisecond}).Execute(
		context.Background(), Request{Runner: idleCodexRunner{}, WorkDir: t.TempDir()}, func(event Event) { events = append(events, event.Type) },
	)
	if !errors.Is(err, ErrCodexIdleTimeout) {
		t.Fatalf("idle error = %v", err)
	}
	joined := strings.Join(events, ",")
	if !strings.Contains(joined, "agent_stalled") || !strings.Contains(joined, "agent_idle_timeout") {
		t.Fatalf("watchdog events = %v", events)
	}
}

func TestCodexArgumentsResumeAndProvider(t *testing.T) {
	t.Parallel()
	args := codexArguments(Request{
		WorkDir: "/workspace", Model: "gpt-test", ContextWindow: 200000,
		ReasoningEffort: "high", ProviderSessionID: "session-1",
		Environment: map[string]string{
			"AHA_PROVIDER_ID": "internal", "OPENAI_BASE_URL": "https://example.test/v1",
			"CODEX_WIRE_API": "responses", "CODEX_ENV_KEY": "OPENAI_API_KEY",
		},
	}, "")
	joined := strings.Join(args, " ")
	for _, expected := range []string{
		"model_context_window=200000", "model_provider", "--disable multi_agent",
		"exec", "resume", "session-1", "--json",
	} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("arguments missing %q: %s", expected, joined)
		}
	}
}

// Codex's accelerated tier is requested by name. It must appear only when the
// Task asked for it: it is billed at a higher rate, so an accidental default
// would raise cost for every run.
func TestCodexArgumentsRequestTheFastTierOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	base := Request{
		WorkDir: "/workspace", Model: "gpt-test", ContextWindow: 200000,
		ReasoningEffort: "high",
		Environment: map[string]string{
			"AHA_PROVIDER_ID": "internal", "OPENAI_BASE_URL": "https://example.test/v1",
			"CODEX_WIRE_API": "responses", "CODEX_ENV_KEY": "OPENAI_API_KEY",
		},
	}
	off := strings.Join(codexArguments(base, ""), " ")
	if strings.Contains(off, "service_tier") {
		t.Fatalf("the accelerated tier was requested without being asked for: %s", off)
	}
	on := base
	on.FastMode = true
	joined := strings.Join(codexArguments(on, ""), " ")
	if !strings.Contains(joined, `service_tier="priority"`) {
		t.Fatalf("the accelerated tier was not requested: %s", joined)
	}
}

func TestCodexArgumentsInjectConfiguredStreamRecovery(t *testing.T) {
	t.Parallel()
	request := Request{
		WorkDir: "/workspace", Model: "gpt-test",
		StreamIdleTimeoutMS: 120000, StreamMaxRetries: 2,
		Environment: map[string]string{
			"AHA_PROVIDER_ID": "internal", "OPENAI_BASE_URL": "https://example.test/v1",
			"CODEX_WIRE_API": "responses", "CODEX_ENV_KEY": "OPENAI_API_KEY",
		},
	}
	joined := strings.Join(codexArguments(request, ""), " ")
	for _, expected := range []string{
		"model_providers.internal.stream_idle_timeout_ms=120000",
		"model_providers.internal.stream_max_retries=2",
	} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("arguments missing %q: %s", expected, joined)
		}
	}
	request.StreamIdleTimeoutMS = 0
	request.StreamMaxRetries = 0
	joined = strings.Join(codexArguments(request, ""), " ")
	if strings.Contains(joined, "stream_idle_timeout_ms") || strings.Contains(joined, "stream_max_retries") {
		t.Fatalf("zero stream settings must preserve Codex defaults: %s", joined)
	}
	request.StreamIdleTimeoutMS = 120000
	request.StreamMaxRetries = 2
	request.Environment = map[string]string{}
	joined = strings.Join(codexArguments(request, ""), " ")
	if strings.Contains(joined, "model_providers.openai") {
		t.Fatalf("official provider must not be overridden: %s", joined)
	}
	request.Environment = map[string]string{
		"AHA_PROVIDER_ID": "openai", "OPENAI_BASE_URL": "https://example.test/v1",
	}
	joined = strings.Join(codexArguments(request, ""), " ")
	for _, expected := range []string{
		"model_provider=\"openai-custom\"",
		"model_providers.openai-custom.stream_idle_timeout_ms=120000",
		"model_providers.openai-custom.stream_max_retries=2",
	} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("legacy reserved provider alias missing %q: %s", expected, joined)
		}
	}
}

type catalogRunner struct {
	cache       string
	writtenPath string
	writtenData string
}

func (runner *catalogRunner) Run(_ context.Context, command workspace.Command, _ workspace.LineHandler) (workspace.Result, error) {
	if len(command.Args) >= 2 && strings.Contains(command.Args[1], "models_cache.json") {
		return workspace.Result{Stdout: runner.cache, ExitCode: 0}, nil
	}
	if command.Executable == "sh" && len(command.Args) >= 4 && strings.Contains(command.Args[1], "cat >") {
		runner.writtenPath = command.Args[len(command.Args)-1]
		runner.writtenData = command.Stdin
		return workspace.Result{ExitCode: 0}, nil
	}
	return workspace.Result{ExitCode: 1}, nil
}

func TestCodexModelCatalogOverridesWindowForLocalAndRemoteRunners(t *testing.T) {
	t.Parallel()
	cache := testCodexModelsCache()
	localRoot := t.TempDir()
	cachePath := filepath.Join(localRoot, "models_cache.json")
	if err := os.WriteFile(cachePath, []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	request := Request{
		Runner: workspace.LocalRunner{}, WorkDir: localRoot,
		Model: "gpt-5.6-sol", ContextWindow: 1050000,
	}
	localPath := (Codex{ModelsCachePath: cachePath}).ensureModelCatalog(context.Background(), request)
	assertCodexCatalog(t, localPath)
	joined := strings.Join(codexArguments(request, localPath), " ")
	if !strings.Contains(joined, "model_catalog_json=") || strings.Contains(joined, "model_context_window=") {
		t.Fatalf("local catalog arguments = %s", joined)
	}

	remote := &catalogRunner{cache: cache}
	request.Runner = remote
	request.WorkDir = "/home/test/repo"
	remotePath := (Codex{}).ensureModelCatalog(context.Background(), request)
	if !strings.HasPrefix(remotePath, "/home/test/repo/.aha2-context/runtime/codex-models/") {
		t.Fatalf("remote catalog path = %q", remotePath)
	}
	if remote.writtenPath != remotePath || remote.writtenData == "" {
		t.Fatalf("remote catalog write = %q %d bytes", remote.writtenPath, len(remote.writtenData))
	}
	assertCodexCatalogJSON(t, []byte(remote.writtenData))
}

func assertCodexCatalog(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	assertCodexCatalogJSON(t, raw)
}

func assertCodexCatalogJSON(t *testing.T, raw []byte) {
	t.Helper()
	var payload struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Models) != 1 ||
		payload.Models[0]["slug"] != "gpt-5.6-sol" ||
		payload.Models[0]["context_window"] != float64(1050000) ||
		payload.Models[0]["max_context_window"] != float64(1050000) {
		t.Fatalf("catalog payload = %#v", payload)
	}
	if payload.Models[0]["effective_context_window_percent"] != float64(95) {
		t.Fatalf("effective percentage was not preserved: %#v", payload.Models[0])
	}
}

func testCodexModelsCache() string {
	return `{"models":[{
		"slug":"gpt-5.6-sol",
		"display_name":"GPT-5.6 Sol",
		"description":"test",
		"base_instructions":"test instructions",
		"supported_reasoning_levels":[],
		"default_reasoning_level":"medium",
		"shell_type":"shell_command",
		"visibility":"list",
		"supported_in_api":true,
		"priority":1,
		"context_window":272000,
		"max_context_window":272000,
		"effective_context_window_percent":95
	}]}`
}

func TestParseCodexReasoningItem(t *testing.T) {
	t.Parallel()
	// Legacy flat text.
	event, _, _ := parseCodexLine(`{"type":"item.completed","item":{"id":"r1","type":"reasoning","text":"先想一下"}}`)
	if event.Type != "agent_reasoning" || event.Data["text"] != "先想一下" || event.Data["reasoning"] != true {
		t.Fatalf("unexpected reasoning event: %#v", event)
	}
	// Real codex-cli 0.146 rollout shape: summary is empty, the text is in
	// content[] as a reasoning_text object.
	content, _, _ := parseCodexLine(`{"type":"item.completed","item":{"id":"r2","type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"再想一下"}]}}`)
	if content.Type != "agent_reasoning" || content.Data["text"] != "再想一下" {
		t.Fatalf("content reasoning event missing: %#v", content)
	}
	// App-server shape: plain string arrays.
	flat, _, _ := parseCodexLine(`{"type":"item.completed","item":{"id":"r3","type":"reasoning","summary":["摘要一"],"content":["正文二"]}}`)
	if flat.Type != "agent_reasoning" || flat.Data["text"] != "摘要一\n\n正文二" {
		t.Fatalf("flat reasoning event missing: %#v", flat)
	}
}

func TestParseCodexLine(t *testing.T) {
	t.Parallel()
	event, reply, session := parseCodexLine(`{"type":"thread.started","thread_id":"abc"}`)
	if event.Type != "agent_session" || session != "abc" {
		t.Fatalf("unexpected session event: %#v %q", event, session)
	}
	event, reply, _ = parseCodexLine(`{"type":"item.completed","item":{"type":"agent_message","text":"done"}}`)
	if event.Type != "agent_message" || reply != "done" {
		t.Fatalf("unexpected reply event: %#v %q", event, reply)
	}
	event, reply, _ = parseCodexLine(`{"type":"item.completed","item":{"type":"agent_message","text":"working","phase":"commentary"}}`)
	if event.Type != "agent_message" || reply != "working" || event.Data["intermediate"] != true || event.Data["phase"] != "commentary" {
		t.Fatalf("unexpected commentary event: %#v %q", event, reply)
	}
	event, reply, _ = parseCodexLine(`{"type":"item.completed","item":{"type":"agent_message","text":"done","phase":"final_answer"}}`)
	if event.Type != "agent_message" || reply != "done" || event.Data["final"] != true || event.Data["intermediate"] != false {
		t.Fatalf("unexpected final event: %#v %q", event, reply)
	}
	event, _, _ = parseCodexLine(`{"type":"item.started","item":{"id":"tool-1","type":"command_execution","command":"go test ./...","status":"in_progress"}}`)
	if event.Type != "agent_command_started" || event.Data["tool_call_id"] != "tool-1" {
		t.Fatalf("tool start lost lifecycle id: %#v", event)
	}
	event, _, _ = parseCodexLine(`{"type":"item.completed","item":{"id":"tool-1","type":"command_execution","command":"go test ./...","status":"completed","exit_code":0,"aggregated_output":"ok"}}`)
	if event.Type != "agent_command_finished" || event.Data["tool_call_id"] != "tool-1" || event.Data["output_tail"] != "ok" {
		t.Fatalf("tool completion lost lifecycle data: %#v", event)
	}
}

func TestFilterEnvironmentDropsUnknownSecrets(t *testing.T) {
	t.Parallel()
	filtered := filterEnvironment(map[string]string{
		"OPENAI_API_KEY":   "ok",
		"AHA2_SCRATCH_DIR": "/repo/.aha2-context/task-1/scratch/main",
		"GOTMPDIR":         "/repo/.aha2-context/task-1/scratch/main",
		"UNRELATED_SECRET": "drop",
	})
	if filtered["OPENAI_API_KEY"] != "ok" {
		t.Fatal("allowed key dropped")
	}
	if filtered["GOTMPDIR"] != "/repo/.aha2-context/task-1/scratch/main" {
		t.Fatalf("GOTMPDIR was filtered from the backend env: %#v", filtered)
	}
	if filtered["AHA2_SCRATCH_DIR"] != "/repo/.aha2-context/task-1/scratch/main" {
		t.Fatalf("scratch path was filtered from codex env: %#v", filtered)
	}
	if _, ok := filtered["UNRELATED_SECRET"]; ok {
		t.Fatal("unknown secret was forwarded")
	}
}

func TestFilterEnvironmentAllowsDeclaredCredentialKey(t *testing.T) {
	t.Parallel()
	filtered := filterEnvironment(map[string]string{
		"CODEX_ENV_KEY":       "INTERNAL_AUTH_TOKEN",
		"INTERNAL_AUTH_TOKEN": "ok",
		"PATH":                "drop",
	})
	if filtered["INTERNAL_AUTH_TOKEN"] != "ok" {
		t.Fatal("declared credential key was dropped")
	}
	if _, ok := filtered["PATH"]; ok {
		t.Fatal("dangerous environment variable was forwarded")
	}
}

type rolloutRunner struct {
	commands []workspace.Command
	tailOut  string
}

func (runner *rolloutRunner) Run(_ context.Context, command workspace.Command, _ workspace.LineHandler) (workspace.Result, error) {
	runner.commands = append(runner.commands, command)
	switch command.Executable {
	case "sh":
		return workspace.Result{ExitCode: 0, Stdout: "/home/u/.codex-env/sessions/2026/10/26/rollout-x-thread-r.jsonl\n"}, nil
	case "tail":
		return workspace.Result{ExitCode: 0, Stdout: runner.tailOut}, nil
	}
	return workspace.Result{ExitCode: 0}, nil
}

func TestCodexRolloutReadsThroughRunnerForWSLWorkspace(t *testing.T) {
	firstLine := `{"type":"response_item","payload":{"type":"reasoning","id":"r1","summary":[],"content":[{"type":"reasoning_text","text":"想一下"}]}}` + "\n"
	runner := &rolloutRunner{tailOut: firstLine}
	rollout := &codexRollout{home: "/home/u/.codex-env", thread: "thread-r", runner: runner}

	events := rollout.drain(context.Background(), true)
	if len(events) != 1 || events[0].Type != "agent_reasoning" || events[0].Data["text"] != "想一下" {
		t.Fatalf("runner drain: %#v", events)
	}
	if len(runner.commands) != 2 || runner.commands[0].Executable != "sh" || runner.commands[1].Executable != "tail" {
		t.Fatalf("expected discovery then tail, got %#v", runner.commands)
	}
	if got := runner.commands[1].Args; len(got) != 3 || got[0] != "-c" || got[1] != "+1" {
		t.Fatalf("unexpected tail args: %#v", got)
	}

	secondLine := `{"type":"response_item","payload":{"type":"reasoning","id":"r2","summary":[],"content":[{"type":"reasoning_text","text":"再想"}]}}` + "\n"
	runner.tailOut = secondLine
	events = rollout.drain(context.Background(), true)
	if len(events) != 1 || events[0].Data["text"] != "再想" {
		t.Fatalf("second runner drain: %#v", events)
	}
	runner.tailOut = ""
	_ = rollout.drain(context.Background(), true)
	last := runner.commands[len(runner.commands)-1]
	if last.Args[1] != "+"+strconv.Itoa(len(firstLine)+len(secondLine)+1) {
		t.Fatalf("tail must resume after the consumed bytes: %#v", last.Args)
	}
}

func TestCodexRolloutDrainsReasoningIncrementally(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "10", "26")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-10-26T13-00-00-thread-abc.jsonl")
	first := `{"type":"response_item","payload":{"type":"reasoning","id":"r1","summary":[],"content":[{"type":"reasoning_text","text":"先想一下"}]}}` + "\n"
	second := `{"type":"response_item","payload":{"type":"reasoning","id":"r2","summary":[],"content":[{"type":"reasoning_text","text":"再想一下"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(first), 0o644); err != nil {
		t.Fatal(err)
	}
	rollout := &codexRollout{home: home, thread: "thread-abc"}

	events := rollout.drain(context.Background(), true)
	if len(events) != 1 || events[0].Type != "agent_reasoning" || events[0].Data["text"] != "先想一下" {
		t.Fatalf("first drain: %#v", events)
	}
	if got := rollout.drain(context.Background(), true); len(got) != 0 {
		t.Fatalf("repeated drain must not repeat events: %#v", got)
	}

	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(second); err != nil {
		t.Fatal(err)
	}
	file.Close()
	events = rollout.drain(context.Background(), true)
	if len(events) != 1 || events[0].Data["text"] != "再想一下" {
		t.Fatalf("second drain: %#v", events)
	}
}

func TestCodexRolloutWaitsForCompleteLinesAndSkipsKnownText(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "10", "26")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-10-26T13-00-00-thread-part.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"response_item","payload":{"type":"reasoning","id":"r1","content":[{"type":"reasoning_text","text":"已知"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	rollout := &codexRollout{home: home, thread: "thread-part"}
	if events := rollout.drain(context.Background(), true); len(events) != 0 {
		t.Fatalf("partial line must not be read: %#v", events)
	}
	file, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	file.WriteString("}}]}}\n")
	file.Close()
	rollout.note("已知")
	if events := rollout.drain(context.Background(), true); len(events) != 0 {
		t.Fatalf("text already emitted from stdout must be skipped: %#v", events)
	}
}

func TestCodexMCPConfigDeduplicatesNormalizedNamespaces(t *testing.T) {
	t.Parallel()
	config := codexMCPConfigTOML([]MCPServer{
		{Name: "aha2_core", Transport: "http", URL: "http://core.example/mcp"},
		{Name: "aha2-core", Transport: "http", URL: "http://alias.example/mcp"},
		{Name: "AHA2-CORE", Transport: "http", URL: "http://case.example/mcp"},
	})
	if count := strings.Count(config, "[mcp_servers.aha2_core]"); count != 1 {
		t.Fatalf("normalized core table count=%d config:\n%s", count, config)
	}
	for _, collision := range []string{"http://alias.example/mcp", "http://case.example/mcp", "mcp_servers.AHA2_CORE"} {
		if strings.Contains(config, collision) {
			t.Fatalf("duplicate normalized MCP table leaked %q:\n%s", collision, config)
		}
	}
}

func TestCodexArgumentsKeepMCPOutOfArgv(t *testing.T) {
	t.Parallel()
	request := Request{
		Model: "gpt-test",
		MCPServers: []MCPServer{
			{
				Name: "aha2_channel", Transport: "http",
				URL:            "http://127.0.0.1:8766/api/v1/agent/channel/mcp",
				BearerTokenEnv: "AHA2_AGENT_API_TOKEN",
				Headers:        map[string]string{"X-Test": "yes"},
			},
			{
				Name: "mcp_local", Transport: "stdio", Command: "node",
				Args: []string{"server.mjs"}, Env: map[string]string{"MODE": "test"},
			},
			{
				Name: "aha2-pet", Transport: "http",
				URL: "http://127.0.0.1:8766/api/v1/pet/mcp",
			},
		},
	}
	joined := strings.Join(codexArguments(request, ""), "\n")
	if strings.Contains(joined, "mcp_servers.") {
		t.Fatalf("MCP configuration must not reach Codex argv:\n%s", joined)
	}
	config := codexMCPConfigTOML(request.MCPServers)
	for _, want := range []string{
		"[mcp_servers.aha2_channel]",
		`url = "http://127.0.0.1:8766/api/v1/agent/channel/mcp"`,
		`bearer_token_env_var = "AHA2_AGENT_API_TOKEN"`,
		"[mcp_servers.aha2_channel.http_headers]",
		`"X-Test" = "yes"`,
		"[mcp_servers.mcp_local]",
		`command = "node"`,
		`args = ["server.mjs"]`,
		"[mcp_servers.mcp_local.env]",
		`"MODE" = "test"`,
		"[mcp_servers.aha2_pet]",
		`url = "http://127.0.0.1:8766/api/v1/pet/mcp"`,
	} {
		if !strings.Contains(config, want) {
			t.Fatalf("missing %q in Codex config:\n%s", want, config)
		}
	}
	if strings.Contains(config, "Bearer ${") {
		t.Fatalf("codex must read the bearer token from the environment:\n%s", config)
	}
	if strings.Contains(config, "mcp_servers.aha2-pet") {
		t.Fatalf("hyphenated MCP key must be normalized:\n%s", config)
	}
}

func TestCodexNoAgentMessageRetainsToolPermissionDiagnostic(t *testing.T) {
	const line = `{"type":"item.completed","item":{"type":"mcp_tool_call","status":"failed","tool":"channel_reply","error":{"message":"permission denied"}}}`
	event, _, _ := parseCodexLine(line)
	denial, _ := event.Data["tool_permission_failure"].(string)
	err := codexNoAgentMessage(denial)
	if !errors.Is(err, ErrNoAgentMessage) || !strings.Contains(err.Error(), "工具权限被拒") || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("missing denial diagnostic: %v", err)
	}
}

type codexCommentaryOnlyRunner struct{}

func (codexCommentaryOnlyRunner) Run(_ context.Context, _ workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
	if onLine != nil {
		onLine(`{"type":"item.completed","item":{"type":"agent_message","text":"I will handle the channel","phase":"commentary"}}`)
		onLine(`{"type":"item.completed","item":{"type":"mcp_tool_call","status":"completed","tool":"channel_reply_decision"}}`)
		onLine(`{"type":"turn.completed"}`)
	}
	return workspace.Result{}, nil
}

func TestCodexCommentaryOnlyLeavesFinalMessageEmpty(t *testing.T) {
	result, err := (Codex{}).Execute(t.Context(), Request{Runner: codexCommentaryOnlyRunner{}, WorkDir: t.TempDir()}, nil)
	if result.Reply != "" || result.ExitCode != 0 || !errors.Is(err, ErrNoAgentMessage) {
		t.Fatalf("commentary was treated as final: result=%#v err=%v", result, err)
	}
}

// toolHangCodexRunner emits a started command and then a final answer, and
// never reports the command's completion before the watchdog ends the run.
type toolHangCodexRunner struct{}

func (toolHangCodexRunner) Run(ctx context.Context, _ workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
	onLine(`{"type":"thread.started","thread_id":"session-hang"}`)
	onLine(`{"type":"item.started","item":{"id":"cmd-hang","type":"command_execution","command":"sleep infinity","status":"in_progress"}}`)
	onLine(`{"type":"item.completed","item":{"type":"agent_message","text":"done","phase":"final_answer"}}`)
	<-ctx.Done()
	return workspace.Result{ExitCode: 1}, ctx.Err()
}

// task-1098 review M3: codex exec reports final_answer before an unfinished
// command; the command stays counted and the tool idle limit ends the run.
func TestCodexExecFinalAnswerKeepsAnUnfinishedToolCounted(t *testing.T) {
	var timeout map[string]any
	var mu sync.Mutex
	result, err := (Codex{IdleWarning: 20 * time.Millisecond, IdleTimeout: 150 * time.Millisecond, Heartbeat: 20 * time.Millisecond, ToolIdleTimeout: 900 * time.Millisecond}).Execute(
		context.Background(), Request{Runner: toolHangCodexRunner{}, WorkDir: t.TempDir()}, func(event Event) {
			if event.Type == "agent_idle_timeout" {
				mu.Lock()
				timeout = event.Data
				mu.Unlock()
			}
		},
	)
	if !errors.Is(err, ErrBackendToolIdleTimeout) || errors.Is(err, ErrBackendIdleTimeout) {
		t.Fatalf("err = %v", err)
	}
	if result.Reply != "done" {
		t.Fatalf("reply = %q", result.Reply)
	}
	mu.Lock()
	defer mu.Unlock()
	if timeout["timeout_reason"] != "active_tool_idle_timeout" || timeout["active_tool_count"] != 1 {
		t.Fatalf("timeout event = %#v", timeout)
	}
}
