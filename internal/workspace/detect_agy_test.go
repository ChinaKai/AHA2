package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type agyDetectRunner func(Command, LineHandler) (Result, error)

func (run agyDetectRunner) Run(_ context.Context, command Command, onLine LineHandler) (Result, error) {
	return run(command, onLine)
}

func TestDetectAgyOnSSHWorkspace(t *testing.T) {
	for _, test := range []struct {
		name, status, health string
	}{
		{"ready", probeReady, "ready"},
		{"missing CLI", probeNotInstalled, "ready"},
		{"version failure", probeExecutionFailed, "degraded"},
		{"missing sandbox", probeExecutionFailed, "degraded"},
		{"login required", probeExecutionFailed, "degraded"},
		{"timeout", probeExecutionFailed, "degraded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			const rawError = "private-cli-diagnostic"
			item := domain.Workspace{Transport: "ssh", Locality: "remote", RootPath: "/srv/remote project"}
			if _, ok := RunnerFor(item).(*SSHRunner); !ok {
				t.Fatal("SSH detection must select the SSH runner")
			}
			var probes []string
			runner := agyDetectRunner(func(command Command, onLine LineHandler) (Result, error) {
				switch command.Executable {
				case "pwd":
					return Result{Stdout: item.RootPath}, nil
				case "uname":
					return Result{Stdout: "Linux"}, nil
				case "git":
					return Result{ExitCode: 128, Stderr: "not a git repository"}, nil
				case "codex", "claude", "dsh":
					return Result{}, exec.ErrNotFound
				case "/remote/bin/agy":
					probes = append(probes, "version")
					if command.Dir != item.RootPath || !reflect.DeepEqual(command.Args, []string{"--version"}) || command.Timeout <= 0 {
						t.Fatalf("invalid remote version probe: %#v", command)
					}
					switch test.name {
					case "missing CLI":
						return Result{}, exec.ErrNotFound
					case "version failure":
						return Result{ExitCode: 1, Stderr: rawError}, nil
					}
					return Result{Stdout: "1.5.20\n"}, nil
				case "bwrap":
					probes = append(probes, "ACP")
					if command.Dir != item.RootPath || command.Timeout <= 0 || command.Input == nil ||
						!strings.Contains(strings.Join(command.Args, " "), "--ro-bind / /") ||
						!strings.Contains(strings.Join(command.Args, " "), "-- /remote/bin/agy acp") {
						t.Fatalf("invalid remote ACP probe: %#v", command)
					}
					if test.name == "missing sandbox" {
						return Result{ExitCode: 127, Stderr: rawError}, nil
					}
					if test.name == "timeout" {
						return Result{}, context.DeadlineExceeded
					}
					expectAgyProbeRequest(t, command.Input, "initialize", "")
					onLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`)
					expectAgyProbeRequest(t, command.Input, "session/new", item.RootPath)
					if test.name == "login required" {
						onLine(`{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"` + rawError + `"}}`)
					} else {
						onLine(`{"jsonrpc":"2.0","id":2,"result":{"models":{"currentModelId":"current-id","availableModels":[{"modelId":"current-id"},{"modelId":"selected-id"},{"modelId":"selected-id"}]}}}`)
					}
					select {
					case _, open := <-command.Input:
						if open {
							t.Fatal("detection sent another ACP request")
						}
					default:
						t.Fatal("detection left ACP stdin open")
					}
					return Result{}, nil
				default:
					return Result{}, errors.New("unexpected command")
				}
			})
			detected, err := (Detector{AgyBinary: "/remote/bin/agy"}).detectWithRunner(context.Background(), item, runner)
			if err != nil || detected.Health != test.health {
				t.Fatalf("health = %q, err = %v", detected.Health, err)
			}
			agy := detected.Capabilities["agy"].(map[string]any)
			if agy["status"] != test.status {
				t.Fatalf("unexpected agy capability: %#v", agy)
			}
			if test.status == probeReady {
				if agy["version"] != "1.5.20" || agy["current_model_id"] != "current-id" ||
					!reflect.DeepEqual(agy["model_ids"], []string{"current-id", "selected-id"}) {
					t.Fatalf("unexpected agy catalog: %#v", agy)
				}
			} else if agy["error"] == nil || strings.Contains(agy["error"].(string), rawError) {
				t.Fatal("agy probe failed to report a safe reason")
			}
			wantProbes := []string{"version", "ACP"}
			if test.name == "missing CLI" || test.name == "version failure" {
				wantProbes = []string{"version"}
			}
			if !reflect.DeepEqual(probes, wantProbes) {
				t.Fatalf("probe commands = %v, want %v", probes, wantProbes)
			}
		})
	}
}

func expectAgyProbeRequest(t *testing.T, input <-chan string, method, cwd string) {
	t.Helper()
	var line string
	select {
	case line = <-input:
	default:
		t.Fatalf("ACP method %s was not sent", method)
	}
	var request struct {
		Method string `json:"method"`
		Params struct {
			CWD        string `json:"cwd"`
			MCPServers []any  `json:"mcpServers"`
		} `json:"params"`
	}
	if json.Unmarshal([]byte(line), &request) != nil || request.Method != method || request.Params.CWD != cwd ||
		(method == "session/new" && (request.Params.MCPServers == nil || len(request.Params.MCPServers) != 0)) {
		t.Fatalf("unexpected ACP request for %s", method)
	}
}

func TestDetectAgyReal(t *testing.T) {
	if os.Getenv("AHA2_TEST_AGY") != "1" || runtime.GOOS != "linux" {
		t.Skip("set AHA2_TEST_AGY=1 on a Linux host with agy and bwrap")
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	item := domain.Workspace{RootPath: root, Platform: runtime.GOOS}
	probe, failed := probeAgyBackend(context.Background(), LocalRunner{}, item, os.Getenv("AHA2_AGY_BIN"))
	if failed || probe["status"] != probeReady {
		t.Fatalf("agy probe failed: %#v", probe)
	}
	t.Logf("agy --version=%s current_model_id=%s model_ids=%v", probe["version"], probe["current_model_id"], probe["model_ids"])
}
