package execution

import (
	"context"
	"fmt"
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

type Executor struct {
	Codex    backend.Codex
	Claude   backend.Claude
	DSH      backend.DSH
	Agy      backend.Agy
	Settings BackendSettingsProvider
}

func (executor Executor) Execute(ctx context.Context, request app.ExecutionRequest, emit func(app.ExecutionEvent)) (app.ExecutionResult, error) {
	codex, claude, dsh, agy, err := executor.configuredAdapters(ctx)
	if err != nil {
		return app.ExecutionResult{}, err
	}
	ctx = workspace.WithTurnProcessScope(ctx, request.Task.ID, request.Turn.AgentID, taskWorkDir(request))
	switch request.Snapshot.Backend {
	case "codex":
		return executor.runCodex(ctx, codex, request, emit)
	case "claude":
		return executor.runClaude(ctx, claude, request, emit)
	case "dsh":
		return executor.runDSH(ctx, dsh, request, emit)
	case "agy":
		return executor.runAgy(ctx, agy, request, emit)
	default:
		return app.ExecutionResult{}, fmt.Errorf("unsupported backend %q", request.Snapshot.Backend)
	}
}

// BackendBinary reports the configured command for a backend, or an empty
// string when the adapter was left at its PATH default. It satisfies the app's
// BackendBinaryResolver so the SSH stdio helper can check a Node backend
// script's shebang instead of assuming where node lives.
func (executor Executor) BackendBinary(name string) string {
	switch name {
	case "codex":
		return strings.TrimSpace(executor.Codex.Binary)
	case "claude":
		return strings.TrimSpace(executor.Claude.Binary)
	case "dsh":
		return strings.TrimSpace(executor.DSH.Binary)
	case "agy":
		return strings.TrimSpace(executor.Agy.Binary)
	default:
		return ""
	}
}

func (executor Executor) configuredAdapters(ctx context.Context) (backend.Codex, backend.Claude, backend.DSH, backend.Agy, error) {
	settings := domain.BackendSettings{
		IdleTimeoutSeconds: domain.DefaultBackendIdleTimeoutSeconds,
		TurnTimeoutSeconds: domain.DefaultBackendTurnTimeoutSeconds,
	}
	if executor.Settings != nil {
		var err error
		settings, err = executor.Settings.BackendSettings(ctx)
		if err != nil {
			return backend.Codex{}, backend.Claude{}, backend.DSH{}, backend.Agy{}, fmt.Errorf("read backend timeout settings: %w", err)
		}
	}
	codex := executor.Codex
	codex.IdleTimeout = time.Duration(settings.IdleTimeoutSeconds) * time.Second
	codex.Timeout = time.Duration(settings.TurnTimeoutSeconds) * time.Second
	claude := executor.Claude
	claude.IdleTimeout = time.Duration(settings.IdleTimeoutSeconds) * time.Second
	claude.Timeout = time.Duration(settings.TurnTimeoutSeconds) * time.Second
	dsh := executor.DSH
	dsh.IdleTimeout = time.Duration(settings.IdleTimeoutSeconds) * time.Second
	dsh.Timeout = time.Duration(settings.TurnTimeoutSeconds) * time.Second
	agy := executor.Agy
	agy.IdleTimeout = time.Duration(settings.IdleTimeoutSeconds) * time.Second
	agy.Timeout = time.Duration(settings.TurnTimeoutSeconds) * time.Second
	return codex, claude, dsh, agy, nil
}

// newBackendRequest fills the fields every backend shares.
//
// Both backends need the same set, and building them independently is how one
// path silently loses a field: Claude was left without the Agent API forward, so
// its Turns ran against an address only reachable through a tunnel that was never
// established. Sharing the construction makes that class of omission impossible
// rather than merely fixed.
func newBackendRequest(request app.ExecutionRequest, model string, environment map[string]string) backend.Request {
	return backend.Request{
		Runner:  workspace.RunnerFor(request.Workspace),
		WorkDir: taskWorkDir(request),
		Model:   model, WireAPI: request.Model.WireAPI, ContextWindow: request.Model.ContextWindow,
		AutoCompactWindow:  request.Model.AutoCompactWindow,
		ReasoningEffort:    request.Snapshot.ReasoningEffort,
		SupportsImageInput: modelSupportsImageInput(request.Model),
		FastMode:           request.Snapshot.FastMode,
		Environment:        environment,
		Prompt:             request.Prompt, ProviderSessionID: request.ProviderSessionID,
		Filesystem: request.Filesystem, Approval: request.Approval,
		MCPServers: request.MCPServers, AllowedTools: request.AllowedTools, ReverseForward: request.AgentAPIForward,
		LiveInbox: request.LiveInbox,
	}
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

func (executor Executor) runAgy(ctx context.Context, adapter backend.Agy, request app.ExecutionRequest, emit func(app.ExecutionEvent)) (app.ExecutionResult, error) {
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

func (executor Executor) runDSH(ctx context.Context, adapter backend.DSH, request app.ExecutionRequest, emit func(app.ExecutionEvent)) (app.ExecutionResult, error) {
	result, err := adapter.Execute(ctx, newBackendRequest(request, request.Model.WireModel, request.Environment), func(event backend.Event) {
		emit(app.ExecutionEvent{Type: event.Type, Data: event.Data})
	})
	return app.ExecutionResult{
		Reply: result.Reply, ExitCode: result.ExitCode, ProviderSessionID: result.ProviderSessionID,
	}, err
}

func (executor Executor) runCodex(ctx context.Context, adapter backend.Codex, request app.ExecutionRequest, emit func(app.ExecutionEvent)) (app.ExecutionResult, error) {
	backendRequest := newBackendRequest(request, request.Model.WireModel, request.Environment)
	backendRequest.CodexWorkspaceLogin = request.Snapshot.UsesWorkspaceCodexLogin()
	if backendRequest.CodexWorkspaceLogin && backendRequest.Model == domain.CodexDefaultWireModel {
		backendRequest.Model = ""
	}
	backendRequest.StreamIdleTimeoutMS = request.Snapshot.StreamIdleTimeoutMS
	backendRequest.StreamMaxRetries = request.Snapshot.StreamMaxRetries
	result, err := adapter.Execute(ctx, backendRequest, func(event backend.Event) {
		emit(app.ExecutionEvent{Type: event.Type, Data: event.Data})
	})
	return app.ExecutionResult{
		Reply: result.Reply, ExitCode: result.ExitCode, ProviderSessionID: result.ProviderSessionID,
	}, err
}

func (executor Executor) runClaude(ctx context.Context, adapter backend.Claude, request app.ExecutionRequest, emit func(app.ExecutionEvent)) (app.ExecutionResult, error) {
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
	result, err := adapter.Execute(ctx, backendRequest, func(event backend.Event) {
		emit(app.ExecutionEvent{Type: event.Type, Data: event.Data})
	})
	return app.ExecutionResult{
		Reply: result.Reply, ExitCode: result.ExitCode, ProviderSessionID: result.ProviderSessionID,
	}, err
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

func claudeExecutionRuntime(request app.ExecutionRequest) (map[string]string, string) {
	environment := make(map[string]string, len(request.Environment)+1)
	for key, value := range request.Environment {
		environment[key] = value
	}
	model := request.Model.WireModel
	if request.Snapshot.EnvGroupID == domain.ClaudeNativeEnvGroupID {
		// The native source must use Claude Code's own logged-in account,
		// even when AHA itself was launched with ANTHROPIC_* variables set.
		environment["ANTHROPIC_API_KEY"] = ""
		environment["ANTHROPIC_AUTH_TOKEN"] = ""
		environment["ANTHROPIC_BASE_URL"] = ""
		environment["ANTHROPIC_MODEL"] = ""
		if model == "default" {
			model = ""
		}
	}
	if claudeRoutedThroughGateway(request, environment) {
		model = withClaudeOneMillionMarker(request, environment, model)
	}
	return environment, model
}

// claudeRoutedThroughGateway reports whether this Claude run reaches a
// third-party endpoint rather than Anthropic on the operator's own login or a
// managed Claude account. Only such runs need the "[1m]" marker: Claude Code
// already budgets the official models at their native window.
func claudeRoutedThroughGateway(request app.ExecutionRequest, environment map[string]string) bool {
	if request.Snapshot.EnvGroupID == domain.ClaudeNativeEnvGroupID || request.Snapshot.ClaudeAccountID != "" {
		return false
	}
	if request.Model.Source == domain.ModelSourceClaudeNative {
		return false
	}
	if _, baseURL := environmentValue(environment, "ANTHROPIC_BASE_URL"); strings.TrimSpace(baseURL) != "" {
		return true
	}
	provider := strings.TrimSpace(request.Model.ProviderID)
	return provider != "" && provider != domain.OfficialClaudeProviderID
}

// withClaudeOneMillionMarker adds Claude Code's "[1m]" marker to a gateway run
// whose model declares a window of at least 1M. Through a gateway the CLI
// budgets an unmarked model at its 200K fallback, so without the marker a 1M
// model would compact long before its window is used.
//
// The marker is a CLI convention, so it is applied to this run's arguments and
// environment copy only; the stored wire model and env group stay clean, and
// health checks keep sending the gateway's real id. ANTHROPIC_MODEL is marked
// only when it names the same model, so the two never disagree about which
// variant runs.
func withClaudeOneMillionMarker(request app.ExecutionRequest, environment map[string]string, model string) string {
	window := request.Model.ContextWindow
	marked := domain.ClaudeOneMillionModel(model, window)
	if key, named := environmentValue(environment, "ANTHROPIC_MODEL"); strings.TrimSpace(named) != "" &&
		strings.EqualFold(domain.StripClaudeOneMillionMarker(named), domain.StripClaudeOneMillionMarker(model)) {
		environment[key] = domain.ClaudeOneMillionModel(named, window)
	}
	return marked
}

// environmentValue looks a variable up the way the Claude adapter filters it:
// by name, ignoring case. It returns the key actually present so an update
// replaces that entry instead of adding a second spelling.
func environmentValue(environment map[string]string, name string) (string, string) {
	if value, ok := environment[name]; ok {
		return name, value
	}
	for key, value := range environment {
		if strings.EqualFold(key, name) {
			return key, value
		}
	}
	return name, ""
}

func taskWorkDir(request app.ExecutionRequest) string {
	if request.Task.TaskWorkspacePath != "" {
		return request.Task.TaskWorkspacePath
	}
	return request.Workspace.RootPath
}
