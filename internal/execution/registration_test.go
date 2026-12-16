package execution

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

type recordingAdapter struct {
	request backend.Request
}

func (a *recordingAdapter) Execute(_ context.Context, req backend.Request, _ func(backend.Event)) (backend.Result, error) {
	a.request = req
	return backend.Result{Reply: "answer", ProviderSessionID: "next", AgyShutdownUnconfirmed: true}, nil
}

// Substitute only the final adapter. Exercise the request builder selected
// by each real binding, without launching a CLI or reading a login profile.
func TestBuiltinAdapterBindings(t *testing.T) {
	for _, id := range []string{"codex", "claude", "dsh", "agy"} {
		t.Run(id, func(t *testing.T) {
			b, ok := (Executor{}).lookup(id)
			if !ok {
				t.Fatal("missing built-in")
			}
			req := app.ExecutionRequest{
				Workspace: domain.Workspace{RootPath: t.TempDir(), Transport: "native"},
				Task:      domain.Task{Isolation: "inplace", ReadOnly: true},
				Snapshot: domain.RuntimeConfigSnapshot{Backend: id, WireModel: "snapshot",
					StreamIdleTimeoutMS: 12345, StreamMaxRetries: 4},
				Model:       domain.Model{WireModel: "model", WireAPI: "responses", ContextWindow: 32768},
				Environment: map[string]string{"SAMPLE": "value"},
				Filesystem:  "workspace-write", Approval: "never",
				BackendSessionID: "session", ProviderSessionID: "prior", AgyProfileDir: "profile",
				MCPProxyExpose: func(context.Context, string) (string, io.Closer, error) { return "", nil, nil },
			}
			switch id {
			case "codex":
				req.Snapshot.EnvGroupID = domain.OfficialCodexEnvGroupID
				req.Snapshot.AccountMode = domain.AccountModeWorkspace
				req.Model.WireModel = domain.CodexDefaultWireModel
			case "claude":
				req.Snapshot.ClaudeAccountID = "synthetic"
			}
			a := &recordingAdapter{}
			result, err := b.run(t.Context(), a, req, func(app.ExecutionEvent) {})
			if err != nil || result.Reply != "answer" || result.ProviderSessionID != "next" || result.AgyShutdownUnconfirmed != (id == "agy") {
				t.Fatalf("result = %+v, err = %v", result, err)
			}
			got := a.request
			if got.ProviderSessionID != "prior" || got.Environment["SAMPLE"] != "value" || got.WorkDir != req.Workspace.RootPath {
				t.Fatal("lost common request fields")
			}
			switch id {
			case "codex":
				if !got.CodexWorkspaceLogin || got.Model != "" || got.StreamIdleTimeoutMS != 12345 || got.StreamMaxRetries != 4 {
					t.Fatal("lost workspace login, default model or provider stream settings")
				}
			case "claude":
				dir := workspace.ClaudeConfigDir(req.Workspace, req.Workspace.RootPath, "session")
				if !got.ClaudeManagedAccount || got.ClaudeConfigDir != dir || got.Environment["CLAUDE_CONFIG_DIR"] != dir ||
					got.Environment["CLAUDE_CODE_MAX_CONTEXT_TOKENS"] != "32768" || req.Environment["CLAUDE_CONFIG_DIR"] != "" {
					t.Fatal("managed Claude config was not isolated")
				}
			case "dsh":
				if got.Model != "model" || got.WireAPI != "responses" || got.StreamIdleTimeoutMS != 0 || got.ClaudeConfigDir != "" || got.LiveInbox != nil {
					t.Fatal("DSH did not receive the standard provider request")
				}
			case "agy":
				if got.Model != "snapshot" || got.Environment[backend.AgyRunSessionEnv] != "session" || req.Environment[backend.AgyRunSessionEnv] != "" ||
					got.Filesystem != "read-only" || !got.AgyInplace || got.AgyWorkspaceRoot != req.Workspace.RootPath ||
					got.AgyProfileDir != "profile" || got.MCPProxyExpose == nil {
					t.Fatal("lost agy session, proxy or workdir restrictions")
				}
			}
		})
	}
}

func TestAdapterRegistrationIsolation(t *testing.T) {
	makeAdapter := func(AdapterConfig) backend.Adapter { return &recordingAdapter{} }
	entry := Registration{ID: "one", Binary: "first", New: makeAdapter}
	base, err := (Executor{}).WithAdapters(entry)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", " spaced ", "codex", "claude", "dsh", "agy", "one"} {
		if _, err := base.WithAdapters(Registration{ID: id, New: makeAdapter}); err == nil {
			t.Errorf("accepted invalid or duplicate ID %q", id)
		}
	}
	if _, err := base.WithAdapters(Registration{ID: "missing"}); err == nil {
		t.Error("accepted a missing factory")
	}
	entry.ID, entry.Binary = "two", "second"
	if _, err := base.WithAdapters(entry, entry); err == nil {
		t.Error("accepted duplicate registrations")
	}
	extended, err := base.WithAdapters(entry)
	if err != nil {
		t.Fatal(err)
	}
	if base.BackendBinary("two") != "" || extended.BackendBinary("two") != "second" || extended.BackendBinary("one") != "first" {
		t.Fatal("extending a registry changed an existing binding")
	}
}

func TestAdapterFactoryFailure(t *testing.T) {
	e, err := (Executor{}).WithAdapters(Registration{
		ID: "empty", Binary: "  ", New: func(c AdapterConfig) backend.Adapter {
			if c.Binary != "" {
				t.Errorf("untrimmed command %q", c.Binary)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if e.BackendBinary("empty") != "" {
		t.Fatal("expected PATH default")
	}
	var req app.ExecutionRequest
	req.Snapshot.Backend = "empty"
	got, err := e.Execute(t.Context(), req, func(app.ExecutionEvent) { t.Error("unexpected event") })
	if err == nil || got != (app.ExecutionResult{}) {
		t.Fatalf("missing adapter returned %+v, %v", got, err)
	}
}

// Let parallel calls to the same executor observe distinct settings.
type timeoutKey struct{}
type contextSettings struct{}

func (contextSettings) BackendSettings(ctx context.Context) (domain.BackendSettings, error) {
	return ctx.Value(timeoutKey{}).(domain.BackendSettings), nil
}

type timeoutAdapter struct{ config AdapterConfig }

func (a timeoutAdapter) Execute(_ context.Context, _ backend.Request, _ func(backend.Event)) (backend.Result, error) {
	return backend.Result{Reply: a.config.IdleTimeout.String(), ProviderSessionID: a.config.Timeout.String()}, nil
}

func TestConcurrentAdapterConfiguration(t *testing.T) {
	executor, err := (Executor{Settings: contextSettings{}}).WithAdapters(Registration{
		ID: "concurrent", New: func(c AdapterConfig) backend.Adapter { return timeoutAdapter{c} },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{61, 120, 130, 200} {
		idle := time.Duration(n) * time.Second
		t.Run(idle.String(), func(t *testing.T) {
			t.Parallel()
			ctx := context.WithValue(t.Context(), timeoutKey{}, domain.BackendSettings{IdleTimeoutSeconds: n, TurnTimeoutSeconds: 2 * n})
			var req app.ExecutionRequest
			req.Snapshot.Backend = "concurrent"
			got, err := executor.Execute(ctx, req, func(app.ExecutionEvent) {})
			if err != nil || got.Reply != idle.String() || got.ProviderSessionID != (2*idle).String() {
				t.Fatalf("crossed timeout settings: %+v, %v", got, err)
			}
		})
	}
}
