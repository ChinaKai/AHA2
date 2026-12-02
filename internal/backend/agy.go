package backend

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

// Agy runs Google Antigravity CLI over ACP. The process uses the workspace
// user's existing login and session store.
type Agy struct {
	Binary      string
	Timeout     time.Duration
	IdleTimeout time.Duration
}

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
	case "read-only":
		mode = "plan"
	case "workspace-write", "danger-full-access":
		if request.Approval != "never" && request.Approval != "auto" {
			request.Filesystem = "read-only"
			mode = "plan"
		}
	case "":
	default:
		return Result{}, errors.New("agy ACP: unsupported filesystem policy")
	}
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

	var writeScope *agyWriteScope
	if mode == "plan" {
		before, err := checkAgyWorkspace(ctx, request, "read")
		if err != nil {
			return Result{}, err
		}
		defer func() {
			checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			after, err := checkAgyWorkspace(checkCtx, request, "read")
			if err == nil && after != before {
				err = errors.New("agy read-only workspace changed during the Turn")
			}
			if err != nil {
				result.ExitCode = 1
				turnErr = err
			}
		}()
	} else if request.Filesystem == "workspace-write" {
		rootRequest := request
		rootRequest.WorkDir = request.AgyWorkspaceRoot
		root, err := checkAgyWorkspace(ctx, rootRequest, "root")
		if err != nil {
			return Result{}, err
		}
		if request.AgyInplace {
			request.WorkDir = root
		} else {
			request.WorkDir, err = checkAgyWorkspace(ctx, request, "write")
			if err != nil {
				return Result{}, err
			}
		}
		writeScope = &agyWriteScope{runner: request.Runner, workDir: request.WorkDir, root: root}
	}

	servers, allowed, proxy, err := agyMCPRegistrations(ctx, request)
	if err != nil {
		return Result{}, err
	}
	defer proxy.close()

	binary := strings.TrimSpace(adapter.Binary)
	if binary == "" {
		binary = "agy"
	}
	command := workspace.Command{
		Executable: binary, Args: workspace.AgyACPArgs(workspace.IsWindowsRunner(request.Runner)),
		Dir: request.WorkDir, Env: agyProcessEnvironment(request, proxy != nil), KillTree: true, OutputLimit: 4096,
	}

	rpc := startAgyRPC(ctx, request.Runner, command)
	defer func() {
		if err := rpc.close(); err != nil && turnErr == nil {
			result.ExitCode, turnErr = 1, err
		}
	}()
	turn := &agyTurn{
		rpc: rpc, emit: emit, sessionID: request.ProviderSessionID,
		writeScope: writeScope, fullAccess: request.Filesystem == "danger-full-access",
	}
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
	turn.allowedTools = allowed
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
	turn.sendEvent("agent_session", map[string]any{"provider_session_id": turn.sessionID})
	return turn.prompt(ctx, request.Prompt, adapter.IdleTimeout)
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
	rpc          *agyRPC
	emit         func(Event)
	emitMu       sync.Mutex
	sessionID    string
	prompting    bool
	allowedTools map[string]bool
	writeScope   *agyWriteScope
	fullAccess   bool
	agentToken   string
	reply        strings.Builder
	textTail     string
	thoughtTail  string
	activity     chan string
	contextUsed  int64
	contextSize  int64
	tools        map[string]*agyToolActivity
	toolOrder    []string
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

func (turn *agyTurn) prompt(ctx context.Context, prompt string, idleTimeout time.Duration) (Result, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	warning, idle, heartbeat := backendWatchdogDurations(0, idleTimeout, 0)
	turn.activity = make(chan string, 1)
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
		"sessionId": turn.sessionID, "prompt": []map[string]string{{"type": "text", "text": prompt}},
	})
	if err == nil {
		err = turn.rpc.receive(ctx, id, &response)
		if ctx.Err() != nil {
			turn.cancelPrompt(ctx, id)
			err = context.Cause(ctx)
		}
	}
	turn.prompting = false
	turn.flushText()
	result := Result{Reply: strings.TrimSpace(turn.reply.String()), ProviderSessionID: turn.sessionID}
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
				turn.sendEvent("agent_message", map[string]any{"text": summary})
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
