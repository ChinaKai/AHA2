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
	{"slug":"later","visibility":"list","supported_in_api":true,"priority":10,"context_window":200000},
	{"slug":"first","visibility":"list","supported_in_api":true,"priority":4,"display_name":"Duplicate"},
	{"slug":"hidden","visibility":"hide","supported_in_api":true,"priority":0},
	{"slug":"no-api","visibility":"list","supported_in_api":false,"priority":0},
	{"slug":"unknown-api","visibility":"list","priority":0},
	{"slug":"","visibility":"list","supported_in_api":true,"priority":0},
	{"slug":"default","visibility":"list","supported_in_api":true,"priority":0},
	{"slug":"first","visibility":"list","supported_in_api":true,"priority":1,"display_name":"First model",
	 "context_window":300000,"max_context_window":500000,"default_reasoning_level":"medium",
	 "supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"max"},{"effort":""}]}
]}`

func TestParseCodexModelCatalog(t *testing.T) {
	models, err := parseCodexModelCatalog(codexModelCatalogFixture)
	want := []domain.CodexModelOption{
		{WireModel: "first", DisplayName: "First model", ContextWindow: 300000, MaxContextWindow: 500000,
			DefaultEffort: "medium", ReasoningEfforts: []string{"low", "medium", "max"}},
		{WireModel: "later", DisplayName: "later", ContextWindow: 200000},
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
					if !checkedVersion || !slices.Equal(command.Args, []string{"debug", "models", "--bundled"}) ||
						command.Dir != item.RootPath || command.Timeout <= 0 {
						t.Fatalf("unexpected Codex model probe: %#v", command)
					}
					return tc.result, tc.runErr
				default:
					return Result{}, exec.ErrNotFound
				}
			}))
			probe := detected.Capabilities["codex"].(map[string]any)
			if err != nil || detected.Health != "ready" || probe["status"] != "ready" || probe["version"] != "codex-cli 0.168.0" {
				t.Fatalf("detection health = %q, Codex = %#v, err = %v", detected.Health, probe, err)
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
			data, err := json.Marshal(detected.Capabilities)
			if err != nil {
				t.Fatal(err)
			}
			var stored map[string]any
			if err := json.Unmarshal(data, &stored); err != nil {
				t.Fatal(err)
			}
			models := CodexModelsFromCapabilities(stored)
			if len(models) != 2 || models[0].WireModel != "first" || models[1].WireModel != "later" {
				t.Fatalf("persisted catalog = %#v", models)
			}
		})
	}
}
