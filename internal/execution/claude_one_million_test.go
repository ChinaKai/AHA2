package execution

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// gatewayClaudeRequest is a Claude run through a third-party gateway: its own
// env group with ANTHROPIC_BASE_URL and a provider-backed model. The workspace
// is remote so AHA's own process environment plays no part.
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
		Workspace:   domain.Workspace{Transport: "ssh", Locality: "remote"},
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
		// M1: the model is named only through the env group.
		{"model named only by ANTHROPIC_MODEL", "", "glm-5.4", 1_000_000, "", "glm-5.4[1m]"},
		{"ANTHROPIC_MODEL-only model below 1M", "", "glm-5.4", 200_000, "", "glm-5.4"},
		// S1: ids are compared exactly, so a case difference names another model.
		{"case-different ANTHROPIC_MODEL is another model", "GLM-5.4", "glm-5.4", 1_000_000, "GLM-5.4[1m]", "glm-5.4"},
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

// M2: an env group may spell a variable in several cases. The run copy keeps
// only the canonical key, chosen the same way every time, so the child cannot
// read an unmarked duplicate.
func TestClaudeGatewayRuntimeCollapsesVariableSpellings(t *testing.T) {
	t.Parallel()
	for range 100 {
		request := gatewayClaudeRequest("glm-5.4", "", 1_000_000)
		request.Environment = map[string]string{
			"anthropic_base_url": "https://gateway.example",
			"ANTHROPIC_MODEL":    "glm-5.4", "anthropic_model": "glm-5.4", "Anthropic_Model": "glm-5.4",
		}
		environment, model := claudeExecutionRuntime(request)
		if model != "glm-5.4[1m]" {
			t.Fatalf("--model = %q", model)
		}
		want := map[string]string{"ANTHROPIC_BASE_URL": "https://gateway.example", "ANTHROPIC_MODEL": "glm-5.4[1m]"}
		if len(environment) != len(want) {
			t.Fatalf("environment = %#v, want %#v", environment, want)
		}
		for key, value := range want {
			if environment[key] != value {
				t.Fatalf("environment = %#v, want %#v", environment, want)
			}
		}
		if len(request.Environment) != 4 {
			t.Fatalf("request environment was mutated: %#v", request.Environment)
		}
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
			Snapshot:  domain.RuntimeConfigSnapshot{Backend: "claude", EnvGroupID: "env-official"},
			Model:     domain.Model{WireModel: "opus", ProviderID: domain.OfficialClaudeProviderID, ContextWindow: 1_000_000},
			Workspace: domain.Workspace{Transport: "ssh"},
		},
		// M3: an explicit Anthropic endpoint is not a gateway, whatever its spelling.
		"explicit official endpoint": {
			Snapshot: domain.RuntimeConfigSnapshot{Backend: "claude", EnvGroupID: "env-provider"},
			Model:    domain.Model{WireModel: "claude-opus-4-8", ProviderID: "provider-anthropic-key", ContextWindow: 1_000_000},
			Environment: map[string]string{
				"anthropic_base_url": "HTTPS://API.ANTHROPIC.COM/", "ANTHROPIC_MODEL": "claude-opus-4-8",
			},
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

// writeRecordingClaude writes a stand-in claude that records its --model
// argument and the ANTHROPIC_MODEL it was started with.
func writeRecordingClaude(t *testing.T, workDir string) (binary, record string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in claude is a POSIX shell script")
	}
	record = filepath.Join(workDir, "invocation.txt")
	binary = filepath.Join(workDir, "fake-claude")
	script := "#!/bin/sh\n" +
		"{ for arg in \"$@\"; do printf 'arg=%s\\n' \"$arg\"; done; printf 'env=%s\\n' \"$ANTHROPIC_MODEL\"; } > '" + record + "'\n" +
		"printf '%s\\n' '{\"type\":\"result\",\"subtype\":\"success\",\"result\":\"ok\",\"session_id\":\"s-1\"}'\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return binary, record
}

// runRecordedClaude executes the request through the real Claude adapter and
// returns the --model argument and ANTHROPIC_MODEL the stand-in received.
func runRecordedClaude(t *testing.T, request app.ExecutionRequest) (string, string) {
	t.Helper()
	workDir := t.TempDir()
	binary, record := writeRecordingClaude(t, workDir)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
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
		t.Fatalf("stand-in claude did not run: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	modelArg, envModel := "", ""
	for index, line := range lines {
		if line == "arg=--model" && index+1 < len(lines) {
			modelArg = strings.TrimPrefix(lines[index+1], "arg=")
		}
		if value, ok := strings.CutPrefix(line, "env="); ok {
			envModel = value
		}
	}
	return modelArg, envModel
}

// End to end through the Claude adapter: the marker reaches the CLI both as
// --model and as ANTHROPIC_MODEL, and the request itself is not mutated.
func TestClaudeGatewayRunPassesMarkedModelToCLI(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "")
	request := gatewayClaudeRequest("glm-5.4", "glm-5.4", 1_000_000)
	modelArg, envModel := runRecordedClaude(t, request)
	if modelArg != "glm-5.4[1m]" {
		t.Fatalf("--model = %q, want glm-5.4[1m]", modelArg)
	}
	if envModel != "glm-5.4[1m]" {
		t.Fatalf("ANTHROPIC_MODEL = %q, want glm-5.4[1m]", envModel)
	}
	if request.Model.WireModel != "glm-5.4" || request.Environment["ANTHROPIC_MODEL"] != "glm-5.4" {
		t.Fatalf("request was mutated: model=%q env=%#v", request.Model.WireModel, request.Environment)
	}
}

// M2 end to end: with AHA's own environment carrying ANTHROPIC_MODEL, the
// runner merges each spelling onto the same inherited entry in map order.
// Duplicates in the env group used to let the child read an unmarked value at
// random; after normalisation it reads the marked one every time.
func TestClaudeGatewayRunWithDuplicateSpellingsAlwaysPassesMarker(t *testing.T) {
	t.Setenv("ANTHROPIC_MODEL", "inherited-model")
	t.Setenv("ANTHROPIC_BASE_URL", "")
	for attempt := range 20 {
		request := gatewayClaudeRequest("", "", 1_000_000)
		request.Environment = map[string]string{
			"ANTHROPIC_BASE_URL": "https://gateway.example",
			"ANTHROPIC_MODEL":    "glm-5.4", "anthropic_model": "glm-5.4", "Anthropic_model": "glm-5.4",
		}
		if _, envModel := runRecordedClaude(t, request); envModel != "glm-5.4[1m]" {
			t.Fatalf("attempt %d: child read ANTHROPIC_MODEL=%q, want glm-5.4[1m]", attempt, envModel)
		}
	}
}

// R2-M3 end to end: neither the wire model nor the env group names a model, so
// a local run inherits AHA's own ANTHROPIC_MODEL. For a 1M gateway model the
// child must read the marked name, not the bare inherited one.
func TestClaudeGatewayRunMarksInheritedModelForChild(t *testing.T) {
	t.Setenv("ANTHROPIC_MODEL", "glm-5.4")
	t.Setenv("ANTHROPIC_BASE_URL", "")
	request := gatewayClaudeRequest("", "", 1_000_000)
	modelArg, envModel := runRecordedClaude(t, request)
	if modelArg != "" {
		t.Fatalf("--model = %q, want none", modelArg)
	}
	if envModel != "glm-5.4[1m]" {
		t.Fatalf("child read ANTHROPIC_MODEL=%q, want glm-5.4[1m]", envModel)
	}
	// Below 1M the child keeps reading the inherited name unchanged.
	request = gatewayClaudeRequest("", "", 200_000)
	if _, envModel := runRecordedClaude(t, request); envModel != "glm-5.4" {
		t.Fatalf("child read ANTHROPIC_MODEL=%q, want the inherited glm-5.4", envModel)
	}
}
