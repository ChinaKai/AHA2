package execution

import (
	"context"
	"fmt"
	"maps"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

type BackendSettingsProvider interface {
	BackendSettings(context.Context) (domain.BackendSettings, error)
}

// AdapterConfig is resolved for one call. Factories must return an adapter
// for that call, without mutating state shared with other Turns.
type AdapterConfig struct {
	Binary      string
	IdleTimeout time.Duration
	Timeout     time.Duration
}

// Registration adds a backend using the standard single-reply request and result.
type Registration struct {
	ID     string
	Binary string
	New    func(AdapterConfig) backend.Adapter
}

type Executor struct {
	Codex    backend.Codex
	Claude   backend.Claude
	DSH      backend.DSH
	Agy      backend.Agy
	Settings BackendSettingsProvider
	extra    map[string]binding
}

type binding struct {
	binary string
	build  func(AdapterConfig) backend.Adapter
	run    func(context.Context, backend.Adapter, app.ExecutionRequest, func(app.ExecutionEvent)) (app.ExecutionResult, error)
}

// WithAdapters returns a copy. It never extends the receiver's map in place,
// so independent services and in-flight Turns keep their original bindings.
func (executor Executor) WithAdapters(entries ...Registration) (Executor, error) {
	if len(entries) == 0 {
		return executor, nil
	}
	bindings := make(map[string]binding, len(executor.extra)+len(entries))
	maps.Copy(bindings, executor.extra)
	executor.extra = bindings
	for _, entry := range entries {
		if entry.ID == "" || strings.TrimSpace(entry.ID) != entry.ID || entry.New == nil {
			return Executor{}, fmt.Errorf("invalid backend registration %q", entry.ID)
		}
		if _, exists := executor.lookup(entry.ID); exists {
			return Executor{}, fmt.Errorf("duplicate backend registration %q", entry.ID)
		}
		bindings[entry.ID] = binding{strings.TrimSpace(entry.Binary), entry.New, runStandard}
	}
	return executor, nil
}

// Keep the four built-ins available on the zero value. Each factory copies its
// template before setting the two timeouts, retaining adapter-specific options.
func (executor Executor) lookup(id string) (binding, bool) {
	switch id {
	case "codex":
		template := executor.Codex
		return binding{template.Binary, func(c AdapterConfig) backend.Adapter {
			a := template
			a.IdleTimeout, a.Timeout = c.IdleTimeout, c.Timeout
			return a
		}, runCodex}, true
	case "claude":
		template := executor.Claude
		return binding{template.Binary, func(c AdapterConfig) backend.Adapter {
			a := template
			a.IdleTimeout, a.Timeout = c.IdleTimeout, c.Timeout
			return a
		}, runClaude}, true
	case "dsh":
		template := executor.DSH
		return binding{template.Binary, func(c AdapterConfig) backend.Adapter {
			a := template
			a.IdleTimeout, a.Timeout = c.IdleTimeout, c.Timeout
			return a
		}, runStandard}, true
	case "agy":
		template := executor.Agy
		return binding{template.Binary, func(c AdapterConfig) backend.Adapter {
			a := template
			a.IdleTimeout, a.Timeout = c.IdleTimeout, c.Timeout
			return a
		}, runAgy}, true
	}
	b, ok := executor.extra[id]
	return b, ok
}

// BackendBinary reports the configured command to the SSH stdio helper.
// An empty command leaves discovery to PATH. Lookup never reads settings.
func (executor Executor) BackendBinary(name string) string {
	b, _ := executor.lookup(name)
	return strings.TrimSpace(b.binary)
}

func (executor Executor) configuredAdapter(ctx context.Context, id string) (binding, backend.Adapter, error) {
	// A settings read failure takes precedence even for an unknown ID.
	settings := domain.BackendSettings{
		IdleTimeoutSeconds: domain.DefaultBackendIdleTimeoutSeconds,
		TurnTimeoutSeconds: domain.DefaultBackendTurnTimeoutSeconds,
	}
	if executor.Settings != nil {
		var err error
		settings, err = executor.Settings.BackendSettings(ctx)
		if err != nil {
			return binding{}, nil, fmt.Errorf("read backend timeout settings: %w", err)
		}
	}
	b, ok := executor.lookup(id)
	if !ok {
		return binding{}, nil, fmt.Errorf("unsupported backend %q", id)
	}
	adapter := b.build(AdapterConfig{
		Binary:      b.binary,
		IdleTimeout: time.Duration(settings.IdleTimeoutSeconds) * time.Second,
		Timeout:     time.Duration(settings.TurnTimeoutSeconds) * time.Second,
	})
	if adapter == nil {
		return binding{}, nil, fmt.Errorf("backend %q returned a nil adapter", id)
	}
	return b, adapter, nil
}

func (executor Executor) Execute(ctx context.Context, request app.ExecutionRequest, emit func(app.ExecutionEvent)) (app.ExecutionResult, error) {
	b, adapter, err := executor.configuredAdapter(ctx, request.Snapshot.Backend)
	if err != nil {
		return app.ExecutionResult{}, err
	}
	ctx = workspace.WithTurnProcessScope(ctx, request.Task.ID, request.Turn.AgentID, taskWorkDir(request))
	return b.run(ctx, adapter, request, emit)
}

// newBackendRequest fills the fields every backend shares.
//
// Separate builders once dropped Claude's Agent API forward, leaving remote
// Turns with an address reachable only through a tunnel that never opened.
func newBackendRequest(request app.ExecutionRequest, model string, environment map[string]string) backend.Request {
	return backend.Request{
		Runner:  workspace.RunnerFor(request.Workspace),
		WorkDir: taskWorkDir(request),
		Model:   model, WireAPI: request.Model.WireAPI, ContextWindow: request.Model.ContextWindow,
		AutoCompactWindow:  request.Model.AutoCompactWindow,
		ReasoningEffort:    request.Snapshot.ReasoningEffort,
		SupportsImageInput: modelSupportsImageInput(request.Model),
		FastMode:           request.Snapshot.FastMode && modelOffersFastMode(request.Model),
		Environment:        environment,
		Prompt:             request.Prompt, ProviderSessionID: request.ProviderSessionID,
		Filesystem: request.Filesystem, Approval: request.Approval,
		MCPServers: request.MCPServers, AllowedTools: request.AllowedTools, ReverseForward: request.AgentAPIForward,
		LiveInbox: request.LiveInbox,
	}
}

// modelOffersFastMode is false only when the model's catalog explicitly lists
// no Fast tier, so a Task saved with Fast does not send service_tier=priority
// to a model that cannot take it. Unknown keeps the stored choice.
func modelOffersFastMode(model domain.Model) bool {
	value, declared := model.Capabilities["supports_fast_mode"].(bool)
	return !declared || value
}

// modelSupportsImageInput resolves the model's input capability. The editor
// leaves the key unset for a new model because image input is the default;
// only an explicit false turns it off. A malformed value keeps the default.
func modelSupportsImageInput(model domain.Model) bool {
	value, declared := model.Capabilities["supports_image_input"].(bool)
	if !declared {
		return true
	}
	return value
}

func runAgy(ctx context.Context, adapter backend.Adapter, request app.ExecutionRequest, emit func(app.ExecutionEvent)) (app.ExecutionResult, error) {
	environment := make(map[string]string, len(request.Environment)+1)
	for name, value := range request.Environment {
		environment[name] = value
	}
	if request.BackendSessionID != "" {
		environment[backend.AgyRunSessionEnv] = request.BackendSessionID
	}
	backendRequest := newBackendRequest(request, request.Snapshot.WireModel, environment)
	backendRequest.MCPProxyExpose = request.MCPProxyExpose
	backendRequest.AgyWorkspaceRoot = request.Workspace.RootPath
	backendRequest.AgyProfileDir = request.AgyProfileDir
	if request.Workspace.ReadOnly || request.Task.ReadOnly {
		backendRequest.Filesystem = "read-only"
	}
	if request.Task.Isolation == "inplace" {
		taskPath, rootPath := request.Task.TaskWorkspacePath, request.Workspace.RootPath
		if workspace.IsWindowsRunner(backendRequest.Runner) {
			taskPath = strings.ReplaceAll(taskPath, `\`, "/")
			rootPath = strings.ReplaceAll(rootPath, `\`, "/")
		}
		if taskPath != "" && path.Clean(taskPath) != path.Clean(rootPath) {
			return app.ExecutionResult{}, fmt.Errorf("agy inplace Task workspace path does not match the Workspace root")
		}
		backendRequest.WorkDir = request.Workspace.RootPath
		backendRequest.AgyInplace = true
	} else if backendRequest.Filesystem != "read-only" &&
		(request.Task.Isolation != "worktree" || request.Task.TaskWorkspacePath == "") {
		return app.ExecutionResult{}, fmt.Errorf("agy write Turn has no prepared worktree for this Task isolation")
	}
	result, err := adapter.Execute(ctx, backendRequest, func(event backend.Event) {
		emit(app.ExecutionEvent{Type: event.Type, Data: event.Data})
	})
	return app.ExecutionResult{
		Reply: result.Reply, ExitCode: result.ExitCode, ProviderSessionID: result.ProviderSessionID,
		AgyShutdownUnconfirmed: result.AgyShutdownUnconfirmed,
	}, err
}

func runStandard(ctx context.Context, adapter backend.Adapter, request app.ExecutionRequest, emit func(app.ExecutionEvent)) (app.ExecutionResult, error) {
	return executeAdapter(ctx, adapter, newBackendRequest(request, request.Model.WireModel, request.Environment), emit)
}

func executeAdapter(ctx context.Context, adapter backend.Adapter, request backend.Request, emit func(app.ExecutionEvent)) (app.ExecutionResult, error) {
	result, err := adapter.Execute(ctx, request, func(event backend.Event) {
		emit(app.ExecutionEvent{Type: event.Type, Data: event.Data})
	})
	return app.ExecutionResult{
		Reply: result.Reply, ExitCode: result.ExitCode, ProviderSessionID: result.ProviderSessionID,
	}, err
}

func runCodex(ctx context.Context, adapter backend.Adapter, request app.ExecutionRequest, emit func(app.ExecutionEvent)) (app.ExecutionResult, error) {
	backendRequest := newBackendRequest(request, request.Model.WireModel, request.Environment)
	backendRequest.CodexWorkspaceLogin = request.Snapshot.UsesWorkspaceCodexLogin()
	if backendRequest.CodexWorkspaceLogin && backendRequest.Model == domain.CodexDefaultWireModel {
		backendRequest.Model = ""
	}
	backendRequest.StreamIdleTimeoutMS = request.Snapshot.StreamIdleTimeoutMS
	backendRequest.StreamMaxRetries = request.Snapshot.StreamMaxRetries
	return executeAdapter(ctx, adapter, backendRequest, emit)
}

func runClaude(ctx context.Context, adapter backend.Adapter, request app.ExecutionRequest, emit func(app.ExecutionEvent)) (app.ExecutionResult, error) {
	environment, model := claudeExecutionRuntime(request)
	environment = lendNativeClaudeCredential(ctx, request, environment)
	if request.Model.ContextWindow > 0 && environment["CLAUDE_CODE_MAX_CONTEXT_TOKENS"] == "" {
		environment["CLAUDE_CODE_MAX_CONTEXT_TOKENS"] = strconv.FormatInt(request.Model.ContextWindow, 10)
	}
	if request.Model.AutoCompactWindow > 0 && environment["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] == "" {
		environment["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] = strconv.FormatInt(request.Model.AutoCompactWindow, 10)
	}
	workDir := taskWorkDir(request)
	home, _ := workspace.SessionHomeFor(workspace.SessionHomeInput{
		Backend: "claude", Workspace: request.Workspace, WorkDir: workDir,
		SessionID: request.BackendSessionID, EnvGroupID: request.Snapshot.EnvGroupID, ClaudeAccountID: request.Snapshot.ClaudeAccountID,
	})
	configDir := home.Dir
	if request.Snapshot.ClaudeAccountID != "" {
		workspace.ManagedClaudeEnvironment(environment)
		environment["CLAUDE_CONFIG_DIR"] = home.Dir
	} else if home.EnvName != "" {
		runner := workspace.RunnerFor(request.Workspace)
		// A session can only be resumed from the config directory that holds its
		// transcript. Sessions created before this isolation existed live in the
		// backend's own default directory, so continue those there instead of
		// pointing --resume at an empty directory and failing the turn.
		//
		// That default directory belongs to the workspace host, whose home is not
		// necessarily the control plane's: a WSL workspace keeps its transcripts in
		// the distro's home. Asking for the control plane's home instead would look
		// in a directory that does not exist on the host, so the transcript would
		// never be found and the turn would fail with "No conversation found".
		if request.ProviderSessionID != "" {
			if defaults := workspace.ClaudeDefaultConfigDirOn(ctx, runner); defaults != "" &&
				workspace.ClaudeTranscriptExists(ctx, runner, defaults, workDir, request.ProviderSessionID) {
				configDir = defaults
			}
		} else if err := workspace.EnsureClaudeConfigDir(ctx, request.Workspace, runner, home.Dir); err != nil {
			return app.ExecutionResult{}, fmt.Errorf("prepare Claude config dir: %w", err)
		}
		environment[home.EnvName] = configDir
	}
	backendRequest := newBackendRequest(request, model, environment)
	backendRequest.ClaudeConfigDir = configDir
	backendRequest.ClaudeManagedAccount = request.Snapshot.ClaudeAccountID != ""
	return executeAdapter(ctx, adapter, backendRequest, emit)
}

// lendNativeClaudeCredential adds the operator's borrowed Claude credential to a
// native-source run.
//
// The native source is meant to use the operator's own Claude login. A machine
// that holds that login in a shell profile has none as far as this
// non-interactive channel is concerned, so the workspace probe reports "not
// logged in" while the operator's own claude works. Lending the same value here
// that detection lends is what keeps "detection said logged in" true when the
// Turn actually runs; without it, detection would pass and the Turn would fail
// to authenticate, moving the failure from a visible result to an obscure one.
//
// Non-native sources carry their own credentials and are left untouched.
func lendNativeClaudeCredential(ctx context.Context, request app.ExecutionRequest, environment map[string]string) map[string]string {
	if request.Snapshot.EnvGroupID != domain.ClaudeNativeEnvGroupID || request.Snapshot.ClaudeAccountID != "" {
		return environment
	}
	runner := workspace.RunnerFor(request.Workspace)
	for key, value := range workspace.ClaudeCredentialEnvironment(ctx, runner, request.Workspace) {
		environment[key] = value
	}
	return environment
}

// claudeExecutionRuntime returns the environment overrides and --model a
// Claude run starts with. app.ResolveClaudeRun decides both, including the
// "[1m]" marker a gateway model declared at 1M or more receives; the marker
// goes on this run's copy only, never onto the stored model or env group.
func claudeExecutionRuntime(request app.ExecutionRequest) (map[string]string, string) {
	run := app.ResolveClaudeRun(request.Snapshot, request.Model, request.Workspace, request.Environment)
	return run.Environment, run.Model
}

func taskWorkDir(request app.ExecutionRequest) string {
	if request.Task.TaskWorkspacePath != "" {
		return request.Task.TaskWorkspacePath
	}
	return request.Workspace.RootPath
}
