package workspace

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type detectRunnerFunc func(Command) (Result, error)

func (runner detectRunnerFunc) Run(_ context.Context, command Command, _ LineHandler) (Result, error) {
	return runner(command)
}

type windowsDetectRunner struct {
	commands []string
}

func (runner *windowsDetectRunner) Run(_ context.Context, command Command, onLine LineHandler) (Result, error) {
	runner.commands = append(runner.commands, command.Executable)
	switch command.Executable {
	case "powershell.exe":
		return Result{Stdout: `C:\workspace`}, nil
	case "agy":
		if command.Args[0] == "--version" {
			return Result{Stdout: "1.5.20\r\n"}, nil
		}
		<-command.Input
		onLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`)
		<-command.Input
		onLine(`{"jsonrpc":"2.0","id":2,"result":{"models":{"currentModelId":"win-model","availableModels":[{"modelId":"win-model"}]}}}`)
		return Result{}, nil
	case "git":
		return Result{ExitCode: 128, Stderr: "fatal: not a git repository"}, nil
	case "codex":
		return Result{Stdout: command.Executable + " 1.0"}, nil
	case "dsh":
		return Result{Stdout: "0.2.1-rc.2"}, nil
	case "claude":
		if len(command.Args) > 0 && command.Args[0] == "auth" {
			return Result{Stdout: `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty"}`}, nil
		}
		if containsString(command.Args, "--input-format") {
			return Result{Stdout: `{"type":"control_response","response":{"subtype":"success","request_id":"aha-claude-models","response":{"models":[{"value":"sonnet","resolvedModel":"claude-sonnet-5","displayName":"Sonnet","description":"Sonnet 5","supportsEffort":true,"supportedEffortLevels":["low","medium","high"]}]}}}` + "\n"}, nil
		}
		return Result{Stdout: "claude 1.0"}, nil
	default:
		return Result{}, errors.New("unexpected command")
	}
}

func (runner *windowsDetectRunner) DetectedPlatform() string { return "windows/amd64" }

func TestDetectUsesSSHRunnerTargetPlatformWithoutUnixProbe(t *testing.T) {
	runner := &windowsDetectRunner{}
	item := domain.Workspace{ID: "workspace-windows", Locality: "remote", Transport: "ssh", RootPath: `C:\workspace`}
	detected, err := (Detector{}).detectWithRunner(context.Background(), item, runner)
	if err != nil {
		t.Fatal(err)
	}
	if detected.Platform != "windows/amd64" || detected.Health != "ready" {
		t.Fatalf("unexpected Windows detection: %#v", detected)
	}
	if containsString(runner.commands, "uname") || containsString(runner.commands, "pwd") || containsString(runner.commands, "bwrap") {
		t.Fatalf("Windows target ran a Unix-only probe: %#v", runner.commands)
	}
	if probe := detected.Capabilities["agy"].(map[string]any); probe["status"] != probeReady || probe["version"] != "1.5.20" || probe["current_model_id"] != "win-model" {
		t.Fatalf("Windows agy probe: %#v", probe)
	}
}

func TestDetectClearsStaleStateBeforeWorkspaceAccessFailure(t *testing.T) {
	item := domain.Workspace{
		ID: "workspace-stale", Locality: "remote", Transport: "ssh", RootPath: "/missing",
		SSHPassword: "do-not-display", Platform: "old-platform", Health: "ready",
		Capabilities: map[string]any{"codex": map[string]any{"status": "ready"}},
		Repository:   map[string]any{"is_git": true, "branch": "old"},
	}
	detected, err := (Detector{}).detectWithRunner(context.Background(), item, detectRunnerFunc(func(command Command) (Result, error) {
		if command.Executable != "pwd" {
			t.Fatalf("probe %q ran after workspace access failed", command.Executable)
		}
		return Result{ExitCode: 2, Stderr: "cannot cd using do-not-display"}, nil
	}))
	if err == nil || DetectionErrorCode(err) != "workspace_unavailable" {
		t.Fatalf("unexpected error: %v (%s)", err, DetectionErrorCode(err))
	}
	if detected.Platform != "" || detected.Health != "error" || len(detected.Repository) != 0 {
		t.Fatalf("stale detection state survived: %#v", detected)
	}
	if _, exists := detected.Capabilities["codex"]; exists {
		t.Fatalf("stale backend capability survived: %#v", detected.Capabilities)
	}
	workspaceProbe := detected.Capabilities["workspace"].(map[string]any)
	if workspaceProbe["status"] != probeUnavailable || !strings.Contains(workspaceProbe["error"].(string), "[已隐藏]") || strings.Contains(workspaceProbe["error"].(string), item.SSHPassword) {
		t.Fatalf("workspace error was not safely preserved: %#v", workspaceProbe)
	}
}

func TestDetectDistinguishesRepositoryAndBackendResults(t *testing.T) {
	item := domain.Workspace{ID: "workspace-probes", Locality: "remote", Transport: "ssh", RootPath: "/srv/project"}
	detected, err := (Detector{}).detectWithRunner(context.Background(), item, detectRunnerFunc(func(command Command) (Result, error) {
		switch command.Executable {
		case "pwd":
			return Result{Stdout: "/srv/project\n"}, nil
		case "uname":
			return Result{Stdout: "Linux 6.8 x86_64\n"}, nil
		case "git":
			return Result{ExitCode: 128, Stderr: "fatal: not a git repository"}, nil
		case "codex":
			return Result{}, exec.ErrNotFound
		case "dsh":
			return Result{}, exec.ErrNotFound
		case "claude":
			return Result{ExitCode: 2, Stderr: "configuration invalid"}, nil
		default:
			return Result{}, errors.New("unexpected command")
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if detected.Platform != "Linux 6.8 x86_64" || detected.Health != "degraded" {
		t.Fatalf("unexpected workspace result: %#v", detected)
	}
	if detected.Repository["status"] != probeNotRepository || detected.Repository["is_git"] != false {
		t.Fatalf("Git non-repository was misclassified: %#v", detected.Repository)
	}
	codex := detected.Capabilities["codex"].(map[string]any)
	claude := detected.Capabilities["claude"].(map[string]any)
	if codex["status"] != probeNotInstalled || codex["error"] != nil {
		t.Fatalf("missing Codex was misclassified: %#v", codex)
	}
	if claude["status"] != probeExecutionFailed || !strings.Contains(claude["error"].(string), "configuration invalid") {
		t.Fatalf("failed Claude probe was misclassified: %#v", claude)
	}
}

func TestDetectReportsClaudeNativeLoginStatus(t *testing.T) {
	item := domain.Workspace{ID: "workspace-claude-native", Locality: "local", Transport: "wsl", RootPath: "/home/owner/project"}
	detected, err := (Detector{}).detectWithRunner(context.Background(), item, detectRunnerFunc(func(command Command) (Result, error) {
		switch command.Executable {
		case "pwd":
			return Result{Stdout: item.RootPath}, nil
		case "uname":
			return Result{Stdout: "Linux"}, nil
		case "git":
			return Result{ExitCode: 128, Stderr: "not a git repository"}, nil
		case "codex":
			return Result{}, exec.ErrNotFound
		case "dsh":
			return Result{}, exec.ErrNotFound
		case "claude":
			if len(command.Args) > 0 && command.Args[0] == "auth" {
				return Result{Stdout: `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty"}`}, nil
			}
			if containsString(command.Args, "--input-format") {
				return Result{Stdout: `{"type":"control_response","response":{"subtype":"success","request_id":"aha-claude-models","response":{"models":[{"value":"sonnet","resolvedModel":"claude-sonnet-5","displayName":"Sonnet","description":"Sonnet 5","supportsEffort":true,"supportedEffortLevels":["low","medium","high"]}]}}}` + "\n"}, nil
			}
			return Result{Stdout: "2.1.0 (Claude Code)"}, nil
		default:
			return Result{}, errors.New("unexpected command")
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	claude := detected.Capabilities["claude"].(map[string]any)
	if claude["status"] != probeReady || claude["auth_status"] != "logged_in" ||
		claude["auth_method"] != "claude.ai" || claude["api_provider"] != "firstParty" {
		t.Fatalf("unexpected Claude native probe: %#v", claude)
	}
	models, ok := claude["models"].([]domain.ClaudeModelOption)
	if !ok || len(models) != 1 || models[0].WireModel != "sonnet" || models[0].ResolvedModel != "claude-sonnet-5" {
		t.Fatalf("unexpected Claude model catalog: %#v", claude["models"])
	}
}

func TestParseClaudeModelResponse(t *testing.T) {
	models, err := parseClaudeModelResponse(`
{"type":"system","subtype":"init"}
{"type":"control_response","response":{"subtype":"success","request_id":"aha-claude-models","response":{"models":[{"value":"default","resolvedModel":"claude-opus-5","displayName":"Default","description":"Recommended","supportsEffort":true,"supportedEffortLevels":["low","medium","high","xhigh","max"],"supportsAdaptiveThinking":true,"supportsFastMode":true,"supportsAutoMode":true},{"value":"haiku","displayName":"Haiku"}]}}}
`)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].WireModel != "default" || models[0].ResolvedModel != "claude-opus-5" ||
		len(models[0].SupportedEffortLevels) != 5 || models[1].DisplayName != "Haiku" {
		t.Fatalf("unexpected models: %#v", models)
	}
}

func containsString(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func TestDetectDistinguishesGitExecutionFailure(t *testing.T) {
	item := domain.Workspace{ID: "workspace-git-error", Locality: "remote", Transport: "ssh", RootPath: "/srv/project"}
	detected, err := (Detector{}).detectWithRunner(context.Background(), item, detectRunnerFunc(func(command Command) (Result, error) {
		switch command.Executable {
		case "pwd":
			return Result{Stdout: item.RootPath}, nil
		case "uname":
			return Result{Stdout: "Linux"}, nil
		case "git":
			return Result{ExitCode: 2, Stderr: "permission denied while running git"}, nil
		case "codex", "claude", "dsh":
			return Result{Stdout: command.Executable + " 1.0"}, nil
		default:
			return Result{}, errors.New("unexpected command")
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if detected.Health != "degraded" || detected.Repository["status"] != probeExecutionFailed || !strings.Contains(detected.Repository["error"].(string), "permission denied") {
		t.Fatalf("Git execution failure was not retained: %#v", detected)
	}
}

func TestDetectRetriesOneTransientWSLDeadline(t *testing.T) {
	t.Parallel()
	item := domain.Workspace{ID: "workspace-wsl", Locality: "local", Transport: "wsl", RootPath: "/srv/project"}
	pwdCalls := 0
	detected, err := (Detector{}).detectWithRunner(context.Background(), item, detectRunnerFunc(func(command Command) (Result, error) {
		switch command.Executable {
		case "pwd":
			pwdCalls++
			if pwdCalls == 1 {
				return Result{}, context.DeadlineExceeded
			}
			return Result{Stdout: item.RootPath}, nil
		case "uname":
			return Result{Stdout: "Linux"}, nil
		case "git":
			return Result{ExitCode: 128, Stderr: "not a git repository"}, nil
		case "codex", "claude", "dsh", "agy":
			return Result{ExitCode: 127, Stderr: "command not found"}, nil
		default:
			return Result{}, errors.New("unexpected command")
		}
	}))
	if err != nil || detected.Health != "ready" || pwdCalls != 2 {
		t.Fatalf("detected=%#v err=%v pwd_calls=%d", detected, err, pwdCalls)
	}
}

func TestDetectionRetryDoesNotRepeatSSHOrCancelledWSL(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		item domain.Workspace
		ctx  context.Context
	}{
		{name: "ssh", item: domain.Workspace{Transport: "ssh"}, ctx: context.Background()},
		{name: "cancelled-wsl", item: domain.Workspace{Transport: "wsl"}, ctx: cancelledContext()},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			_, err := runDetectionCommand(test.ctx, test.item, detectRunnerFunc(func(Command) (Result, error) {
				calls++
				return Result{}, context.DeadlineExceeded
			}), Command{Executable: "pwd"})
			if !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
				t.Fatalf("err=%v calls=%d", err, calls)
			}
		})
	}
}

func cancelledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestSameWorkspaceRootRejectsNestedDirectory(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		item := domain.Workspace{RootPath: `E:\repo\nested`, Locality: "local", Transport: "native"}
		if sameWorkspaceRoot(item, `E:/repo`) {
			t.Fatal("nested directory was treated as repository root")
		}
		if !sameWorkspaceRoot(domain.Workspace{RootPath: `E:\repo`, Locality: "local"}, `E:/repo`) {
			t.Fatal("equivalent Windows roots did not match")
		}
		return
	}
	item := domain.Workspace{RootPath: "/repo/nested", Locality: "local", Transport: "native"}
	if sameWorkspaceRoot(item, "/repo") {
		t.Fatal("nested directory was treated as repository root")
	}
}

func TestSameWorkspaceRootRemote(t *testing.T) {
	t.Parallel()
	item := domain.Workspace{RootPath: "/srv/project", Locality: "remote", Transport: "ssh"}
	if !sameWorkspaceRoot(item, "/srv/project/") {
		t.Fatal("equivalent remote roots did not match")
	}
	if sameWorkspaceRoot(item, "/srv") {
		t.Fatal("remote parent repository was accepted")
	}
}

func TestSameWorkspaceRootRemoteWindowsIsCaseInsensitive(t *testing.T) {
	t.Parallel()
	item := domain.Workspace{RootPath: `C:\Work\Project`, Locality: "remote", Transport: "ssh", Platform: "windows/amd64"}
	if !sameWorkspaceRoot(item, `c:/work/project/`) {
		t.Fatal("equivalent remote Windows roots did not match")
	}
	if sameWorkspaceRoot(item, `C:\Work`) {
		t.Fatal("remote Windows parent was accepted")
	}
	unc := domain.Workspace{RootPath: `\\server\share\Project`, Locality: "remote", Transport: "ssh", Platform: "windows/amd64"}
	if !sameWorkspaceRoot(unc, `//SERVER/share/project/`) || !remotePathIsAbs(unc, unc.RootPath) {
		t.Fatal("equivalent remote Windows UNC roots did not match")
	}
}
