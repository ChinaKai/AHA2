package backend

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

// Agy runs Google Antigravity CLI over ACP using the selected profile or the
// workspace user's default login and session store.
type Agy struct {
	Binary      string
	Timeout     time.Duration
	IdleTimeout time.Duration
	// ToolIdleTimeout bounds silence while tools are outstanding; zero uses the default.
	ToolIdleTimeout time.Duration
	// MessageFlushDelay is how long assistant text may sit unseen after its
	// last chunk before it is shown as a stream placeholder. Zero uses
	// defaultAgyMessageFlushDelay; tests inject milliseconds.
	MessageFlushDelay time.Duration
}

// defaultAgyMessageFlushDelay shows buffered assistant text once agy pauses.
// A background command that never exits keeps session/prompt open long after
// the model wrote its reply; the text must not wait for end_turn.
const defaultAgyMessageFlushDelay = 2 * time.Second

// agyBackgroundTaskHint goes to agy as a separate prompt block. run_command
// moves a command to the background after at most 10 seconds, and one that
// never exits holds session/prompt open after the final reply.
const agyBackgroundTaskHint = "AHA 运行提示（agy）：命令超过等待时间会转入后台运行。给出最终回复前，先检查并结束本轮启动的、已不再需要或卡住的非 daemon 后台任务，不要带着孤儿后台命令结束本轮。"

// AgyRunSessionEnv identifies an agy process for AHA's interrupted-writer
// cleanup. The provider session ID only travels over ACP.
const AgyRunSessionEnv = "AHA2_AGY_BACKEND_SESSION_ID"

func (adapter Agy) Execute(ctx context.Context, request Request, emit func(Event)) (result Result, turnErr error) {
	if !workspace.StreamsInput(request.Runner) {
		return Result{}, errors.New("agy ACP requires a workspace transport with streaming stdin")
	}
	if request.WorkDir == "" {
		return Result{}, errors.New("agy ACP requires a task working directory")
	}
	mode := "default"
	switch request.Filesystem {
	case "", "read-only":
		mode = "plan"
	case "workspace-write", "danger-full-access":
		if request.Approval != "never" && request.Approval != "auto" {
			request.Filesystem = "read-only"
			mode = "plan"
		} else if request.Filesystem == "workspace-write" {
			mode = "accept-edits"
		}
	default:
		return Result{}, errors.New("agy ACP: unsupported filesystem policy")
	}
	fullAccess := request.Filesystem == "danger-full-access"
	timeout := adapter.Timeout
	if timeout <= 0 {
		timeout = defaultBackendTurnTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if ssh, ok := request.Runner.(*workspace.SSHRunner); ok {
		if _, err := ssh.ResolvePlatform(ctx); err != nil {
			return Result{}, err
		}
	}

	turn := &agyTurn{emit: emit, sessionID: request.ProviderSessionID, fullAccess: fullAccess, flushDelay: adapter.MessageFlushDelay}
	// Classify the reply after shutdown, proxy teardown, and workspace
	// verification. A rejected Turn keeps the received text as an update.
	defer func() {
		if turnErr == nil && ctx.Err() != nil {
			result.ExitCode, turnErr = 1, context.Cause(ctx)
		}
		turn.emitMessage(result.Reply, turnErr == nil)
	}()

	if mode != "default" {
		check, err := prepareAgyWorkspaceCheck(ctx, request, mode == "plan")
		if err != nil {
			return Result{}, err
		}
		request.WorkDir = check.metadata.Directory
		// Check the workspace after the shutdown attempt. An unconfirmed
		// termination keeps the Turn failed even if this snapshot matches.
		defer func() {
			if err := check.verify(ctx, request); err != nil {
				result.ExitCode, turnErr = 1, err
			}
		}()
	}

	servers, proxy, err := agyMCPRegistrations(ctx, request)
	if err != nil {
		return Result{}, err
	}
	defer proxy.close()

	binary := strings.TrimSpace(adapter.Binary)
	if binary == "" {
		binary = "agy"
	}
	windows := workspace.IsWindowsRunner(request.Runner)
	args := workspace.AgyACPArgs(windows)
	environment := agyProcessEnvironment(request, proxy != nil)
	if request.AgyProfileDir != "" {
		args = append(args, "--gemini-dir", request.AgyProfileDir)
		if windows {
			for name := range environment {
				if strings.EqualFold(name, "AGY_CLI_FORCE_FILE_TOKEN_STORAGE") {
					delete(environment, name)
				}
			}
			environment["AGY_CLI_FORCE_FILE_TOKEN_STORAGE"] = "1"
		}
	}
	if fullAccess {
		args = append(args, "--dangerously-skip-permissions")
	}
	command := workspace.Command{
		Executable: binary, Args: args,
		Dir: request.WorkDir, Env: environment, KillTree: true, OutputLimit: 4096,
	}

	rpc := startAgyRPC(ctx, request.Runner, command)
	turn.rpc = rpc
	defer func() {
		err := rpc.close(ctx, turnErr == nil)
		if err == errAgyShutdownTimeout && turnErr == nil {
			log.Printf("agy ACP: process exceeded %s shutdown grace after end_turn; runner confirmed tree termination", agyEndTurnGrace)
		}
		if errors.Is(err, errAgyCleanupUnconfirmed) {
			result.AgyShutdownUnconfirmed = true
			log.Print("agy ACP: process tree termination could not be confirmed")
		}
		if turnErr == nil && err != nil && err != errAgyShutdownTimeout {
			result.ExitCode, turnErr = 1, err
		}
	}()
	rpc.handle = turn.handleUpdate

	var initialize struct {
		ProtocolVersion   int `json:"protocolVersion"`
		AgentCapabilities struct {
			LoadSession bool `json:"loadSession"`
		} `json:"agentCapabilities"`
	}
	if err := rpc.call(ctx, "initialize", map[string]any{
		"protocolVersion": 1, "clientCapabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "aha2", "version": "1"},
	}, &initialize); err != nil {
		return Result{}, err
	}
	if initialize.ProtocolVersion != 1 {
		return Result{}, errors.New("agy ACP: unsupported protocol version")
	}
	turn.agentToken = request.Environment["AHA2_AGENT_API_TOKEN"]

	method := "session/new"
	params := map[string]any{"cwd": request.WorkDir, "mcpServers": servers}
	if turn.sessionID != "" {
		if !initialize.AgentCapabilities.LoadSession {
			return Result{}, errors.New("agy ACP: the workspace CLI does not support session/load")
		}
		method = "session/load"
		params["sessionId"] = turn.sessionID
	}
	var session agySessionState
	if err := rpc.call(ctx, method, params, &session); err != nil {
		return Result{}, err
	}
	if turn.sessionID != "" && session.ID != "" && session.ID != turn.sessionID {
		return Result{}, errors.New("agy ACP: loaded session ID did not match the requested session")
	}
	if turn.sessionID == "" {
		turn.sessionID = session.ID
	}
	if turn.sessionID == "" {
		return Result{}, errors.New("agy ACP: session/new did not return a session ID")
	}
	if err := turn.configure(ctx, session, mode, request.Model); err != nil {
		return Result{}, err
	}
	if err := proxy.waitForTools(ctx, agyMCPReadyTimeout); err != nil {
		return Result{}, err
	}
	turn.sendEvent("agent_session", map[string]any{"provider_session_id": turn.sessionID})
	return turn.prompt(ctx, request.Prompt, adapter.IdleTimeout, adapter.ToolIdleTimeout)
}

func agyProcessEnvironment(request Request, hasProxy bool) map[string]string {
	environment := maps.Clone(request.Environment)
	if environment == nil {
		environment = make(map[string]string)
	}
	// Empty overrides also clear credentials inherited by the native runner
	// from the AHA process. The proxy uses the original request in memory.
	environment["AHA2_AGENT_API_TOKEN"] = ""
	environment["AHA2_AGENT_API_URL"] = ""
	for _, server := range request.MCPServers {
		if name := server.BearerTokenEnv; name != "" {
			environment[name] = ""
		}
	}
	if hasProxy {
		for _, name := range []string{"NO_PROXY", "no_proxy"} {
			value, ok := environment[name]
			if !ok {
				value = os.Getenv(name)
			}
			environment[name] = strings.TrimRight("127.0.0.1,"+value, ",")
		}
	}
	return environment
}

type agyMode struct {
	ID string `json:"id"`
}

type agySessionState struct {
	ID     string `json:"sessionId"`
	Models struct {
		Current   string `json:"currentModelId"`
		Available []struct {
			ID string `json:"modelId"`
		} `json:"availableModels"`
	} `json:"models"`
	Modes struct {
		Available []agyMode `json:"availableModes"`
	} `json:"modes"`
}

type agyTurn struct {
	rpc        *agyRPC
	emit       func(Event)
	emitMu     sync.Mutex
	sessionID  string
	prompting  bool
	fullAccess bool
	agentToken string
	// messageMu orders the quiet-window flush timer against chunk appends
	// and segment ends, so a stale placeholder cannot follow the durable
	// message that replaced it.
	messageMu   sync.Mutex
	message     strings.Builder
	streamed    string
	flushTimer  *time.Timer
	flushDelay  time.Duration
	thoughtTail string
	activity    *backendActivity
	contextUsed int64
	contextSize int64
	tools       map[string]*agyToolActivity
	toolOrder   []string
}

func (turn *agyTurn) configure(ctx context.Context, session agySessionState, mode, model string) error {
	modeAvailable := false
	for _, entry := range session.Modes.Available {
		if entry.ID == mode {
			modeAvailable = true
			break
		}
	}
	if !modeAvailable {
		return fmt.Errorf("agy ACP: required mode %q is unavailable", mode)
	}
	var ignored map[string]any
	if err := turn.rpc.call(ctx, "session/set_mode", map[string]string{"sessionId": turn.sessionID, "modeId": mode}, &ignored); err != nil {
		return err
	}
	model = strings.TrimSpace(model)
	if model == "" || model == "default" {
		return nil
	}
	for _, entry := range session.Models.Available {
		if entry.ID == model {
			if model == session.Models.Current {
				return nil
			}
			return turn.rpc.call(ctx, "session/set_model", map[string]string{"sessionId": turn.sessionID, "modelId": model}, &ignored)
		}
	}
	return fmt.Errorf("agy ACP: configured model %q is unavailable on the workspace host", model)
}

func (turn *agyTurn) prompt(ctx context.Context, prompt string, idleTimeout, toolIdleTimeout time.Duration) (Result, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	warning, idle, heartbeat := backendWatchdogDurations(0, idleTimeout, 0)
	turn.activity = newBackendActivity().withToolIdleTimeout(toolIdleTimeout)
	monitorDone := make(chan struct{})
	go monitorBackendActivity(ctx, warning, idle, heartbeat, turn.activity, func(event Event) {
		turn.sendEvent(event.Type, event.Data)
	}, cancel, monitorDone)
	defer func() {
		cancel(nil)
		<-monitorDone
	}()
	turn.prompting = true
	var response agyPromptResult
	id, err := turn.rpc.start(ctx, "session/prompt", map[string]any{
		"sessionId": turn.sessionID, "prompt": []map[string]string{
			{"type": "text", "text": prompt},
			{"type": "text", "text": agyBackgroundTaskHint},
		},
	})
	if err == nil {
		err = turn.rpc.receive(ctx, id, &response)
		if ctx.Err() != nil {
			turn.cancelPrompt(ctx, id)
			err = turn.activity.reportDeadline(context.Cause(ctx), func(event Event) {
				turn.sendEvent(event.Type, event.Data)
			})
		}
	}
	turn.prompting = false
	turn.stopMessageFlush()
	turn.emitThought(turn.thoughtTail)
	result := Result{Reply: turn.takeMessage(), ProviderSessionID: turn.sessionID}
	if err == nil {
		turn.emitUsage(response.Usage)
		// agy 1.5.20 can finish with end_turn after a tool call without ever
		// sending an agent_message_chunk (for example when a permission is
		// denied). A silent end_turn only counts as a successful Turn when at
		// least one tool completed; otherwise the Turn still fails but keeps
		// the summary in the result for the Owner. Turns with no text and no
		// tool activity fail through the stop-reason check below.
		if response.StopReason == "end_turn" && result.Reply == "" {
			if summary := turn.toolActivitySummary(); summary != "" {
				result.Reply = summary
				if !turn.hasCompletedTool() {
					// The service records the error, not Result.Reply, when a
					// Turn fails. Keep the summary visible in both places.
					err = fmt.Errorf("agy returned no agent message and no tool completed: %s", summary)
				}
			}
		}
		if err == nil {
			err = agyStopError(response.StopReason, result.Reply)
		}
	}
	if err != nil {
		result.ExitCode = 1
		return result, fmt.Errorf("agy ACP session/prompt: %w", err)
	}
	return result, nil
}

func (turn *agyTurn) cancelPrompt(runCtx context.Context, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(runCtx), agyShutdownGrace)
	defer cancel()
	turn.prompting = false
	err := turn.rpc.send(ctx, agyRPCMessage{
		Method: "session/cancel", Params: map[string]string{"sessionId": turn.sessionID},
	})
	if err == nil {
		var ignored agyPromptResult
		_ = turn.rpc.receive(ctx, id, &ignored)
	}
}

func agyStopError(reason, reply string) error {
	switch reason {
	case "end_turn":
		if reply == "" {
			return errors.New("agy returned no agent message")
		}
		return nil
	case "cancelled":
		return errors.New("agy cancelled the prompt")
	case "max_tokens", "max_turn_requests", "refusal":
		return fmt.Errorf("agy stopped with reason %s", reason)
	default:
		return errors.New("agy returned an unknown or missing stop reason")
	}
}
