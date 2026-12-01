package backend

import (
	"context"
	"errors"
	"fmt"
	"maps"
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
	if err := validateAgyMCPCredentials(request.MCPServers); err != nil {
		return Result{}, err
	}
	if !workspace.StreamsInput(request.Runner) {
		return Result{}, errors.New("agy ACP requires a workspace transport with streaming stdin")
	}
	if workspace.IsWindowsRunner(request.Runner) {
		return Result{}, errors.New("agy ACP requires a Unix workspace host")
	}
	if request.WorkDir == "" {
		return Result{}, errors.New("agy ACP requires a task working directory")
	}
	mode := "default"
	switch request.Filesystem {
	case "read-only":
		mode = "plan"
	case "", "workspace-write", "danger-full-access":
	default:
		return Result{}, errors.New("agy ACP: unsupported filesystem policy")
	}
	timeout := adapter.Timeout
	if timeout <= 0 {
		timeout = defaultBackendTurnTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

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
	} else if _, err := checkAgyWorkspace(ctx, request, "write"); err != nil {
		return Result{}, err
	}

	binary := strings.TrimSpace(adapter.Binary)
	if binary == "" {
		binary = "agy"
	}
	environment := maps.Clone(request.Environment)
	if environment == nil {
		environment = make(map[string]string)
	}
	command := workspace.Command{
		Executable: binary, Args: []string{"acp", "--log-file", "/dev/null", "--cli_log_file", "/dev/null"},
		Dir: request.WorkDir, Env: environment, KillTree: true, OutputLimit: 4096,
	}
	forwardURL := make(chan string, 1)
	if request.ReverseForward != nil {
		forward := *request.ReverseForward
		forward.OnResolved = func(url string) { forwardURL <- url }
		command.ReverseForward = &forward
	}

	rpc := startAgyRPC(ctx, request.Runner, command)
	defer func() {
		if err := rpc.close(); err != nil && turnErr == nil {
			result.ExitCode, turnErr = 1, err
		}
	}()
	turn := &agyTurn{rpc: rpc, emit: emit, sessionID: request.ProviderSessionID}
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
	// The runner resolves a reverse forward before it launches agy and sends
	// initialize. Resolve MCP URLs against the same endpoint the process uses.
	mcpEnvironment := maps.Clone(request.Environment)
	select {
	case url := <-forwardURL:
		if mcpEnvironment == nil {
			mcpEnvironment = make(map[string]string)
		}
		mcpEnvironment[request.ReverseForward.EnvName] = url
	default:
	}
	servers, allowed, err := agyMCPRegistrations(request, mcpEnvironment)
	if err != nil {
		return Result{}, err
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
	agentToken   string
	reply        strings.Builder
	textTail     string
	thoughtTail  string
	activity     chan string
	contextUsed  int64
	contextSize  int64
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
		err = agyStopError(response.StopReason, result.Reply)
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
