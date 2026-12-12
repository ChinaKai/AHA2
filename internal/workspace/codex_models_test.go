package workspace

import (
	"context"
	"encoding/json"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const codexModelCatalogFixture = `{"models":[
	{"slug":"later","visibility":"list","supported_in_api":true,"priority":10,"context_window":200000,"additional_speed_tiers":["fast"]},
	{"slug":"first","visibility":"list","supported_in_api":true,"priority":4,"display_name":"Duplicate"},
	{"slug":"hidden","visibility":"hide","supported_in_api":true,"priority":0},
	{"slug":"no-api","visibility":"list","supported_in_api":false,"priority":0},
	{"slug":"unknown-api","visibility":"list","priority":0},
	{"slug":"","visibility":"list","supported_in_api":true,"priority":0},
	{"slug":"default","visibility":"list","supported_in_api":true,"priority":0},
	{"slug":"first","visibility":"list","supported_in_api":true,"priority":1,"display_name":"First model",
	 "context_window":300000,"max_context_window":500000,"default_reasoning_level":"medium",
	 "supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"max"},{"effort":""}],
	 "service_tiers":[]}
]}`

func TestParseCodexModelCatalog(t *testing.T) {
	models, err := parseCodexModelCatalog(codexModelCatalogFixture)
	want := []domain.CodexModelOption{
		{WireModel: "first", DisplayName: "First model", ContextWindow: 300000, MaxContextWindow: 500000,
			DefaultEffort: "medium", ReasoningEfforts: []string{"low", "medium", "max"}, ServiceTiers: []domain.CodexServiceTier{}},
		{WireModel: "later", DisplayName: "later", ContextWindow: 200000,
			ServiceTiers: []domain.CodexServiceTier{{ID: domain.CodexFastServiceTier, Name: "Fast"}}},
	}
	if err != nil || !reflect.DeepEqual(models, want) {
		t.Fatalf("parsed models = %#v, err = %v", models, err)
	}
}

func TestDetectCodexModelCatalog(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result Result
		runErr error
		reason string
	}{
		{name: "ready", result: Result{Stdout: codexModelCatalogFixture}},
		{name: "missing", runErr: exec.ErrNotFound, reason: "找不到"},
		{name: "unsupported", result: Result{ExitCode: 2, Stderr: "unexpected subcommand"}, reason: "退出码 2"},
		{name: "timeout", runErr: context.DeadlineExceeded, reason: "超时"},
		{name: "malformed", result: Result{Stdout: "{bad json"}, reason: "无法解析"},
		{name: "missing array", result: Result{Stdout: "{}"}, reason: "无法解析"},
		{name: "empty", result: Result{Stdout: `{"models":[]}`}, reason: "没有可选模型"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := domain.Workspace{RootPath: "/srv/project", Transport: "ssh"}
			checkedVersion := false
			checkedAuth := false
			detected, err := (Detector{}).detectWithRunner(t.Context(), item, detectRunnerFunc(func(command Command) (Result, error) {
				switch command.Executable {
				case "pwd":
					return Result{Stdout: item.RootPath}, nil
				case "uname":
					return Result{Stdout: "Linux"}, nil
				case "git":
					return Result{ExitCode: 128, Stderr: "not a git repository"}, nil
				case "codex":
					if slices.Equal(command.Args, []string{"--version"}) {
						checkedVersion = true
						return Result{Stdout: "codex-cli 0.168.0"}, nil
					}
					if slices.Equal(command.Args, []string{"login", "status"}) {
						if !checkedVersion || command.Dir != item.RootPath || command.Timeout <= 0 {
							t.Fatalf("unexpected Codex auth probe: %#v", command)
						}
						checkedAuth = true
						return Result{Stdout: "Logged in as secret-account@example.com"}, nil
					}
					if !checkedAuth || !slices.Equal(command.Args, []string{"debug", "models", "--bundled"}) ||
						command.Dir != item.RootPath || command.Timeout <= 0 {
						t.Fatalf("unexpected Codex model probe: %#v", command)
					}
					return tc.result, tc.runErr
				default:
					return Result{}, exec.ErrNotFound
				}
			}))
			probe := detected.Capabilities["codex"].(map[string]any)
			if err != nil || detected.Health != "ready" || probe["status"] != "ready" ||
				probe["version"] != "codex-cli 0.168.0" || probe["auth_status"] != CodexAuthStatusLoggedIn ||
				probe["auth_error"] != nil {
				t.Fatalf("detection health = %q, Codex = %#v, err = %v", detected.Health, probe, err)
			}
			encoded, err := json.Marshal(detected.Capabilities)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), "secret-account@example.com") {
				t.Fatalf("login status stdout leaked into capabilities: %s", encoded)
			}
			if tc.reason != "" {
				message, _ := probe["models_error"].(string)
				if !strings.Contains(message, tc.reason) || probe["models"] != nil || probe["models_updated_at"] != nil {
					t.Fatalf("unexpected failed model probe: %#v", probe)
				}
				return
			}
			if updated, ok := probe["models_updated_at"].(time.Time); !ok || updated.IsZero() || probe["models_error"] != nil {
				t.Fatalf("unexpected successful model probe: %#v", probe)
			}
			var stored map[string]any
			if err := json.Unmarshal(encoded, &stored); err != nil {
				t.Fatal(err)
			}
			models := CodexModelsFromCapabilities(stored)
			if len(models) != 2 || models[0].WireModel != "first" || models[1].WireModel != "later" {
				t.Fatalf("persisted catalog = %#v", models)
			}
		})
	}
}

func TestDetectCodexAuthStatusGatesModelProbe(t *testing.T) {
	for _, tc := range []struct {
		name       string
		authResult Result
		authErr    error
		wantAuth   string
		wantErr    string
		secret     string
	}{
		{
			name:       "not logged in",
			authResult: Result{ExitCode: 1, Stderr: "Not logged in\naccount-leak@example.com"},
			wantAuth:   CodexAuthStatusNotLoggedIn,
			secret:     "account-leak@example.com",
		},
		{
			name:       "timeout",
			authResult: Result{Stdout: "partial-account-secret"},
			authErr:    context.DeadlineExceeded,
			wantAuth:   CodexAuthStatusUnknown,
			wantErr:    "超时",
			secret:     "partial-account-secret",
		},
		{
			name:       "command unavailable",
			authResult: Result{ExitCode: 127, Stderr: "codex: command not found secret-token"},
			authErr:    exec.ErrNotFound,
			wantAuth:   CodexAuthStatusUnknown,
			wantErr:    "找不到",
			secret:     "secret-token",
		},
		{
			name:       "unsupported subcommand",
			authResult: Result{ExitCode: 2, Stderr: "error: unrecognized subcommand 'status' user@example.com"},
			wantAuth:   CodexAuthStatusUnknown,
			wantErr:    "退出码 2",
			secret:     "user@example.com",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := domain.Workspace{
				RootPath:    "/srv/project",
				Transport:   "ssh",
				SSHPassword: "ssh-secret-password",
				Capabilities: map[string]any{"codex": map[string]any{
					"status": "ready",
					"models": []domain.CodexModelOption{{WireModel: "stale-model", DisplayName: "Stale"}},
				}},
			}
			modelProbeRan := false
			detected, err := (Detector{}).detectWithRunner(t.Context(), item, detectRunnerFunc(func(command Command) (Result, error) {
				switch command.Executable {
				case "pwd":
					return Result{Stdout: item.RootPath}, nil
				case "uname":
					return Result{Stdout: "Linux"}, nil
				case "git":
					return Result{ExitCode: 128, Stderr: "not a git repository"}, nil
				case "codex":
					if slices.Equal(command.Args, []string{"--version"}) {
						return Result{Stdout: "codex-cli 0.168.0"}, nil
					}
					if slices.Equal(command.Args, []string{"login", "status"}) {
						return tc.authResult, tc.authErr
					}
					if slices.Equal(command.Args, []string{"debug", "models", "--bundled"}) {
						modelProbeRan = true
						return Result{Stdout: codexModelCatalogFixture}, nil
					}
					t.Fatalf("unexpected Codex command: %#v", command)
					return Result{}, nil
				default:
					return Result{}, exec.ErrNotFound
				}
			}))
			if err != nil {
				t.Fatal(err)
			}
			if modelProbeRan {
				t.Fatal("model probe must not run when Codex auth_status is not logged_in")
			}
			if detected.Health != "ready" {
				t.Fatalf("Workspace health = %q, want ready (not degraded)", detected.Health)
			}
			probe := detected.Capabilities["codex"].(map[string]any)
			if probe["status"] != probeReady || probe["auth_status"] != tc.wantAuth {
				t.Fatalf("Codex probe = %#v, want status=ready auth_status=%q", probe, tc.wantAuth)
			}
			if probe["models"] != nil || probe["models_updated_at"] != nil || probe["models_error"] != nil {
				t.Fatalf("models must not be populated when unauthenticated: %#v", probe)
			}
			if tc.wantErr == "" {
				if probe["auth_error"] != nil {
					t.Fatalf("unexpected auth_error for %s: %#v", tc.name, probe["auth_error"])
				}
			} else {
				authErr, _ := probe["auth_error"].(string)
				if !strings.Contains(authErr, tc.wantErr) {
					t.Fatalf("auth_error = %q, want substring %q", authErr, tc.wantErr)
				}
			}
			encoded, err := json.Marshal(detected.Capabilities)
			if err != nil {
				t.Fatal(err)
			}
			if tc.secret != "" && strings.Contains(string(encoded), tc.secret) {
				t.Fatalf("login status output leaked into capabilities: %s", encoded)
			}
			if strings.Contains(string(encoded), "stale-model") {
				t.Fatalf("stale models carried into fresh capabilities: %s", encoded)
			}
		})
	}
}

func TestCodexModelsFromCapabilitiesRequiresLoggedIn(t *testing.T) {
	option := domain.CodexModelOption{WireModel: "gpt-detected", DisplayName: "Detected"}
	for _, tc := range []struct {
		name         string
		capabilities map[string]any
		wantCount    int
	}{
		{name: "missing codex", capabilities: map[string]any{}, wantCount: 0},
		{name: "missing auth_status", capabilities: map[string]any{"codex": map[string]any{"status": "ready", "models": []domain.CodexModelOption{option}}}, wantCount: 0},
		{name: "not logged in", capabilities: map[string]any{"codex": map[string]any{"status": "ready", "auth_status": CodexAuthStatusNotLoggedIn, "models": []domain.CodexModelOption{option}}}, wantCount: 0},
		{name: "unknown", capabilities: map[string]any{"codex": map[string]any{"status": "ready", "auth_status": CodexAuthStatusUnknown, "models": []domain.CodexModelOption{option}}}, wantCount: 0},
		{name: "not ready", capabilities: map[string]any{"codex": map[string]any{"status": "execution_failed", "auth_status": CodexAuthStatusLoggedIn, "models": []domain.CodexModelOption{option}}}, wantCount: 0},
		{name: "logged in", capabilities: map[string]any{"codex": map[string]any{"status": "ready", "auth_status": CodexAuthStatusLoggedIn, "models": []domain.CodexModelOption{option}}}, wantCount: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CodexModelsFromCapabilities(tc.capabilities); len(got) != tc.wantCount {
				t.Fatalf("CodexModelsFromCapabilities() = %#v, want len %d", got, tc.wantCount)
			}
		})
	}
}
