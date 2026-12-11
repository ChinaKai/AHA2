package execution

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// gatewayClaudeRequest is a Claude run through a third-party gateway: its own
// env group with ANTHROPIC_BASE_URL and a provider-backed model.
func gatewayClaudeRequest(wireModel, envModel string, window int64) app.ExecutionRequest {
	environment := map[string]string{"ANTHROPIC_BASE_URL": "https://gateway.example"}
	if envModel != "" {
		environment["ANTHROPIC_MODEL"] = envModel
	}
	return app.ExecutionRequest{
		Snapshot: domain.RuntimeConfigSnapshot{Backend: "claude", EnvGroupID: "env-gateway", WireModel: wireModel},
		Model: domain.Model{
			ID: "model-gateway", ProviderID: "provider-gateway", Source: domain.ModelSourceProvider,
			Backend: "claude", WireModel: wireModel, ContextWindow: window,
		},
		Environment: environment,
	}
}

func TestClaudeGatewayRuntimeMarksOneMillionModels(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name               string
		wireModel, envName string
		window             int64
		wantModel, wantEnv string
	}{
		{"1M window marks both", "glm-5.4", "glm-5.4", 1_000_000, "glm-5.4[1m]", "glm-5.4[1m]"},
		{"above 1M marks both", "glm-5.4", "glm-5.4", 2_000_000, "glm-5.4[1m]", "glm-5.4[1m]"},
		{"200K is left alone", "glm-5.4", "glm-5.4", 200_000, "glm-5.4", "glm-5.4"},
		{"just under 1M is left alone", "glm-5.4", "glm-5.4", 999_999, "glm-5.4", "glm-5.4"},
		{"unknown window is left alone", "glm-5.4", "glm-5.4", 0, "glm-5.4", "glm-5.4"},
		{"wire model already marked", "glm-5.4[1m]", "glm-5.4[1m]", 1_000_000, "glm-5.4[1m]", "glm-5.4[1m]"},
		{"upper-case marker is not doubled", "glm-5.4[1M]", "glm-5.4[1M]", 1_000_000, "glm-5.4[1M]", "glm-5.4[1M]"},
		{"env group marked by hand", "glm-5.4", "glm-5.4[1m]", 1_000_000, "glm-5.4[1m]", "glm-5.4[1m]"},
		{"no ANTHROPIC_MODEL stays absent", "glm-5.4", "", 1_000_000, "glm-5.4[1m]", ""},
		{"a different ANTHROPIC_MODEL is not touched", "glm-5.4", "other-model", 1_000_000, "glm-5.4[1m]", "other-model"},
		{"empty model stays empty", "", "", 1_000_000, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request := gatewayClaudeRequest(tc.wireModel, tc.envName, tc.window)
			environment, model := claudeExecutionRuntime(request)
			if model != tc.wantModel {
				t.Fatalf("--model = %q, want %q", model, tc.wantModel)
			}
			if got := environment["ANTHROPIC_MODEL"]; got != tc.wantEnv {
				t.Fatalf("ANTHROPIC_MODEL = %q, want %q", got, tc.wantEnv)
			}
			if _, present := environment["ANTHROPIC_MODEL"]; present != (tc.envName != "") {
				t.Fatalf("ANTHROPIC_MODEL presence changed: %#v", environment)
			}
			// The stored values are never rewritten: only this run's copy is.
			if request.Model.WireModel != tc.wireModel || request.Snapshot.WireModel != tc.wireModel {
				t.Fatalf("stored wire model changed: model=%q snapshot=%q", request.Model.WireModel, request.Snapshot.WireModel)
			}
			if tc.envName != "" && request.Environment["ANTHROPIC_MODEL"] != tc.envName {
				t.Fatalf("env group environment changed: %#v", request.Environment)
			}
		})
	}
}

// The adapter reads variables case-insensitively, so a lower-case key must be
// marked in place rather than gaining a second, upper-case spelling.
func TestClaudeGatewayRuntimeMarksLowerCaseModelVariable(t *testing.T) {
	t.Parallel()
	request := gatewayClaudeRequest("glm-5.4", "", 1_000_000)
	request.Environment = map[string]string{"anthropic_base_url": "https://gateway.example", "anthropic_model": "glm-5.4"}
	environment, model := claudeExecutionRuntime(request)
	if model != "glm-5.4[1m]" || environment["anthropic_model"] != "glm-5.4[1m]" {
		t.Fatalf("model=%q environment=%#v", model, environment)
	}
	if _, duplicated := environment["ANTHROPIC_MODEL"]; duplicated {
		t.Fatalf("a second spelling was added: %#v", environment)
	}
}

// A provider-backed model is a gateway run even when the base URL is supplied
// elsewhere (for example through a secret or the inherited process env).
func TestClaudeProviderModelWithoutBaseURLIsStillMarked(t *testing.T) {
	t.Parallel()
	request := gatewayClaudeRequest("glm-5.4", "", 1_000_000)
	request.Environment = map[string]string{}
	if _, model := claudeExecutionRuntime(request); model != "glm-5.4[1m]" {
		t.Fatalf("--model = %q, want the marked name", model)
	}
}

// Official Claude runs are budgeted by Claude Code at their native window, and
// their aliases ("default", "opus", "fable") must reach the CLI untouched.
func TestClaudeOfficialRuntimesAreNeverMarked(t *testing.T) {
	t.Parallel()
	cases := map[string]app.ExecutionRequest{
		"native env group": {
			Snapshot: domain.RuntimeConfigSnapshot{Backend: "claude", EnvGroupID: domain.ClaudeNativeEnvGroupID},
			Model:    domain.Model{WireModel: "opus", Source: domain.ModelSourceClaudeNative, ContextWindow: 1_000_000},
			Environment: map[string]string{
				"ANTHROPIC_BASE_URL": "https://inherited-gateway.example", "ANTHROPIC_MODEL": "opus",
			},
		},
		"managed Claude account": {
			Snapshot: domain.RuntimeConfigSnapshot{Backend: "claude", EnvGroupID: domain.ClaudeNativeEnvGroupID, ClaudeAccountID: "claude-account"},
			Model:    domain.Model{WireModel: "fable", Source: domain.ModelSourceClaudeNative, ContextWindow: 1_000_000},
		},
		"managed account on a non-native group": {
			Snapshot: domain.RuntimeConfigSnapshot{Backend: "claude", EnvGroupID: "env-other", ClaudeAccountID: "claude-account"},
			Model:    domain.Model{WireModel: "sonnet", ProviderID: "provider-gateway", ContextWindow: 1_000_000},
			Environment: map[string]string{
				"ANTHROPIC_BASE_URL": "https://gateway.example", "ANTHROPIC_MODEL": "sonnet",
			},
		},
		"claude native model source": {
			Snapshot:    domain.RuntimeConfigSnapshot{Backend: "claude", EnvGroupID: "env-other"},
			Model:       domain.Model{WireModel: "default", Source: domain.ModelSourceClaudeNative, ContextWindow: 1_000_000},
			Environment: map[string]string{"ANTHROPIC_BASE_URL": "https://gateway.example"},
		},
		"official provider without a gateway": {
			Snapshot: domain.RuntimeConfigSnapshot{Backend: "claude", EnvGroupID: "env-official"},
			Model:    domain.Model{WireModel: "opus", ProviderID: domain.OfficialClaudeProviderID, ContextWindow: 1_000_000},
		},
	}
	for name, request := range cases {
		t.Run(name, func(t *testing.T) {
			environment, model := claudeExecutionRuntime(request)
			if strings.Contains(strings.ToLower(model), "[1m]") {
				t.Fatalf("--model = %q, official runs must not be marked", model)
			}
			if strings.Contains(strings.ToLower(environment["ANTHROPIC_MODEL"]), "[1m]") {
				t.Fatalf("ANTHROPIC_MODEL = %q, official runs must not be marked", environment["ANTHROPIC_MODEL"])
			}
		})
	}
}

// End to end through the adapter: the marker reaches the CLI as --model and as
// ANTHROPIC_MODEL, for Claude only. Codex receives the same model untouched.
func TestClaudeGatewayRunPassesMarkedModelToCLI(t *testing.T) {
	workDir := t.TempDir()
	record := filepath.Join(workDir, "invocation.txt")
	binary := filepath.Join(workDir, "fake-claude")
	script := "#!/bin/sh\n" +
		"{ for arg in \"$@\"; do printf 'arg=%s\\n' \"$arg\"; done; printf 'env=%s\\n' \"$ANTHROPIC_MODEL\"; } > '" + record + "'\n" +
		"printf '%s\\n' '{\"type\":\"result\",\"subtype\":\"success\",\"result\":\"ok\",\"session_id\":\"s-1\"}'\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	request := gatewayClaudeRequest("glm-5.4", "glm-5.4", 1_000_000)
	request.Task = domain.Task{ID: "task-1m", TaskWorkspacePath: workDir}
	request.Turn = domain.Turn{AgentID: "main"}
	request.Workspace = domain.Workspace{Transport: "native", RootPath: workDir}
	request.Prompt = "hi"
	executor := Executor{Claude: backend.Claude{Binary: binary}}
	if _, err := executor.Execute(ctx, request, func(app.ExecutionEvent) {}); err != nil {
		t.Logf("execute: %v", err)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("fake claude did not run: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	modelArg := ""
	for index, line := range lines {
		if line == "arg=--model" && index+1 < len(lines) {
			modelArg = strings.TrimPrefix(lines[index+1], "arg=")
		}
	}
	if modelArg != "glm-5.4[1m]" {
		t.Fatalf("--model = %q, want glm-5.4[1m]\n%s", modelArg, data)
	}
	if !strings.Contains(string(data), "env=glm-5.4[1m]\n") {
		t.Fatalf("ANTHROPIC_MODEL was not marked:\n%s", data)
	}
	if request.Model.WireModel != "glm-5.4" || request.Environment["ANTHROPIC_MODEL"] != "glm-5.4" {
		t.Fatalf("request was mutated: model=%q env=%#v", request.Model.WireModel, request.Environment)
	}
}
