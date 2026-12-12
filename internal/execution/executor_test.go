package execution

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

type staticBackendSettings struct {
	value domain.BackendSettings
}

func (settings staticBackendSettings) BackendSettings(context.Context) (domain.BackendSettings, error) {
	return settings.value, nil
}

func TestConfiguredAdaptersUsePersistedTimeouts(t *testing.T) {
	t.Parallel()
	executor := Executor{Settings: staticBackendSettings{value: domain.BackendSettings{
		IdleTimeoutSeconds: 17 * 60,
		TurnTimeoutSeconds: 11 * 60 * 60,
	}}}
	codex, claude, dsh, agy, err := executor.configuredAdapters(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if codex.IdleTimeout != 17*time.Minute || claude.IdleTimeout != 17*time.Minute || dsh.IdleTimeout != 17*time.Minute || agy.IdleTimeout != 17*time.Minute {
		t.Fatalf("idle timeouts differ: codex=%s claude=%s dsh=%s agy=%s", codex.IdleTimeout, claude.IdleTimeout, dsh.IdleTimeout, agy.IdleTimeout)
	}
	if codex.Timeout != 11*time.Hour || claude.Timeout != 11*time.Hour || dsh.Timeout != 11*time.Hour || agy.Timeout != 11*time.Hour {
		t.Fatalf("turn timeouts differ: codex=%s claude=%s dsh=%s agy=%s", codex.Timeout, claude.Timeout, dsh.Timeout, agy.Timeout)
	}
}

func TestConfiguredAdaptersUseTenMinuteAndTenHourDefaults(t *testing.T) {
	t.Parallel()
	codex, claude, dsh, agy, err := (Executor{}).configuredAdapters(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if codex.IdleTimeout != 10*time.Minute || claude.IdleTimeout != 10*time.Minute || dsh.IdleTimeout != 10*time.Minute || agy.IdleTimeout != 10*time.Minute ||
		codex.Timeout != 10*time.Hour || claude.Timeout != 10*time.Hour || dsh.Timeout != 10*time.Hour || agy.Timeout != 10*time.Hour {
		t.Fatalf("unexpected defaults: codex=%#v claude=%#v dsh=%#v agy=%#v", codex, claude, dsh, agy)
	}
}

// Owner decision (task-1096): an inplace Task may write with agy in the main
// checkout. The workspace checks pass for both a Git checkout and a plain
// folder, so the Turn reaches ACP startup (here a missing binary).
func TestAgyInplaceWorkspaceWritePassesWorkspaceChecks(t *testing.T) {
	shell := "bash"
	if runtime.GOOS == "windows" {
		shell = "powershell.exe"
	}
	for _, executable := range []string{shell, "git"} {
		if _, err := exec.LookPath(executable); err != nil {
			t.Skipf("agy workspace checks require %s", executable)
		}
	}
	for _, kind := range []string{"git", "folder"} {
		t.Run(kind, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if kind == "git" {
				if output, err := exec.CommandContext(t.Context(), "git", "init", "-q", root).CombinedOutput(); err != nil {
					t.Fatalf("git init: %v\n%s", err, output)
				}
			}
			executor := Executor{Agy: backend.Agy{Binary: filepath.Join(root, "missing-agy")}}
			request := app.ExecutionRequest{
				Snapshot:   domain.RuntimeConfigSnapshot{Backend: "agy"},
				Task:       domain.Task{Isolation: "inplace"},
				Workspace:  domain.Workspace{RootPath: root},
				Filesystem: "workspace-write",
				Approval:   "never",
			}
			for _, taskPath := range []string{"", root + "/."} {
				request.Task.TaskWorkspacePath = taskPath
				_, err := executor.Execute(context.Background(), request, func(app.ExecutionEvent) {})
				if err == nil || !strings.Contains(err.Error(), "agy ACP initialize") {
					t.Fatalf("task path %q: inplace workspace-write did not reach ACP startup: %v", taskPath, err)
				}
			}
		})
	}
}

func TestAgyRejectsUnpreparedWriteTurns(t *testing.T) {
	root := t.TempDir()
	executor := Executor{Agy: backend.Agy{Binary: filepath.Join(root, "missing-agy")}}
	for _, tc := range []struct{ name, isolation, taskPath string }{
		{"empty isolation", "", root},
		{"unknown isolation", "unknown", root},
		{"worktree without path", "worktree", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := app.ExecutionRequest{
				Snapshot:   domain.RuntimeConfigSnapshot{Backend: "agy"},
				Task:       domain.Task{Isolation: tc.isolation, TaskWorkspacePath: tc.taskPath},
				Workspace:  domain.Workspace{RootPath: root},
				Filesystem: "workspace-write",
				Approval:   "never",
			}
			_, err := executor.Execute(context.Background(), request, func(app.ExecutionEvent) {})
			if err == nil || !strings.Contains(err.Error(), "no prepared worktree") {
				t.Fatalf("expected an unprepared worktree error, got %v", err)
			}
		})
	}
}

func TestAgyInplaceRejectsMismatchedTaskPath(t *testing.T) {
	root := t.TempDir()
	executor := Executor{Agy: backend.Agy{Binary: filepath.Join(root, "missing-agy")}}
	for _, filesystem := range []string{"workspace-write", "read-only"} {
		t.Run(filesystem, func(t *testing.T) {
			request := app.ExecutionRequest{
				Snapshot: domain.RuntimeConfigSnapshot{Backend: "agy"},
				Task: domain.Task{
					Isolation:         "inplace",
					TaskWorkspacePath: filepath.Join(root, "task-worktree"),
				},
				Workspace:  domain.Workspace{RootPath: filepath.Join(root, "checkout")},
				Filesystem: filesystem,
				Approval:   "never",
			}
			_, err := executor.Execute(context.Background(), request, func(app.ExecutionEvent) {})
			if err == nil || !strings.Contains(err.Error(), "workspace path does not match the Workspace root") {
				t.Fatalf("expected a mismatched workspace path error, got %v", err)
			}
		})
	}
}

func TestClaudeNativeRuntimeUsesCLIAccountAndDefaultModel(t *testing.T) {
	t.Parallel()
	environment, model := claudeExecutionRuntime(app.ExecutionRequest{
		Snapshot: domain.RuntimeConfigSnapshot{EnvGroupID: domain.ClaudeNativeEnvGroupID},
		Model:    domain.Model{WireModel: "default"},
		Environment: map[string]string{
			"ANTHROPIC_API_KEY":  "must-clear",
			"ANTHROPIC_BASE_URL": "https://must-clear.example",
		},
	})
	if model != "" {
		t.Fatalf("native default model = %q, want CLI default", model)
	}
	for _, key := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_MODEL"} {
		if environment[key] != "" {
			t.Fatalf("%s must be cleared for native account: %#v", key, environment)
		}
	}
}

// A profile-only login is invisible to the non-interactive channel the backend
// runs in, so the execution side has to lend the same credential the probe did.
// Otherwise detection reports "logged in" and the Turn then fails to
// authenticate: the failure merely moves from a visible result to an obscure one.
func TestClaudeNativeExecutionBorrowsProfileCredential(t *testing.T) {
	const token = "sk-ant-oat01-EXAMPLE-NOT-REAL"
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, ".profile"), []byte("export CLAUDE_CODE_OAUTH_TOKEN="+token+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	local := domain.Workspace{ID: "ws", Locality: "local", Transport: "native"}

	borrowed := lendNativeClaudeCredential(context.Background(), app.ExecutionRequest{
		Snapshot:  domain.RuntimeConfigSnapshot{EnvGroupID: domain.ClaudeNativeEnvGroupID},
		Workspace: local,
	}, map[string]string{})

	if got := borrowed[workspace.ClaudeCodeOAuthTokenEnv]; got != token {
		t.Fatalf("native execution credential = %q, want the profile's token", got)
	}
}

// A non-native source authenticates with the credentials its env group supplies,
// so the operator's profile login must not be mixed in behind its back.
func TestNonNativeExecutionKeepsItsOwnCredentials(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, ".profile"), []byte("export CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-EXAMPLE-NOT-REAL\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := map[string]string{"ANTHROPIC_API_KEY": "env-group-key"}

	after := lendNativeClaudeCredential(context.Background(), app.ExecutionRequest{
		Snapshot:  domain.RuntimeConfigSnapshot{EnvGroupID: "env-some-other-group"},
		Workspace: domain.Workspace{ID: "ws", Locality: "local", Transport: "native"},
	}, before)

	if _, present := after[workspace.ClaudeCodeOAuthTokenEnv]; present {
		t.Fatalf("non-native run was given the operator's profile login: %#v", after)
	}
	if after["ANTHROPIC_API_KEY"] != "env-group-key" {
		t.Fatalf("non-native credentials were altered: %#v", after)
	}
}

// Image input is the model default, so only an explicit false may turn it off.
func TestBackendRequestResolvesImageInputDefault(t *testing.T) {
	t.Parallel()
	defaulted := app.ExecutionRequest{Model: domain.Model{}}
	if got := newBackendRequest(defaulted, "default-model", nil); !got.SupportsImageInput {
		t.Fatal("undeclared image capability did not default to enabled")
	}
	disabled := app.ExecutionRequest{Model: domain.Model{
		Capabilities: map[string]any{"supports_image_input": false},
	}}
	if got := newBackendRequest(disabled, "text-model", nil); got.SupportsImageInput {
		t.Fatal("explicitly disabled image capability was treated as enabled")
	}
}
