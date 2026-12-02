package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

const (
	agyHandshakeTimeout = 45 * time.Second
	agyShutdownGrace    = 2 * time.Second
	agyEndTurnGrace     = 8 * time.Second
	agyShutdownKillWait = 12 * time.Second
)

var (
	errAgyShutdownTimeout    = errors.New("agy process did not exit after ACP stdin closed")
	errAgyCleanupUnconfirmed = errors.New("agy process tree termination could not be confirmed")
)

type agyRPCMessage struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *agyRPCError    `json:"error,omitempty"`
}

type agyRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type agyWireMessage struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *agyRPCError    `json:"error"`
}

type agyProcessResult struct {
	status workspace.Result
	err    error
}

type agyRPC struct {
	input  chan string
	output chan string
	done   chan struct{}
	stop   context.CancelFunc
	exit   agyProcessResult
	nextID int

	handle func(context.Context, agyWireMessage) error
}

func startAgyRPC(ctx context.Context, runner workspace.Runner, command workspace.Command) *agyRPC {
	// Keep stdin alive long enough to send session/cancel when the Turn ends.
	processCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	rpc := &agyRPC{
		input: make(chan string, 8), output: make(chan string, 32),
		done: make(chan struct{}), stop: stop,
	}
	command.Input = rpc.input
	go func() {
		defer close(rpc.done)
		defer close(rpc.output)
		rpc.exit.status, rpc.exit.err = runner.Run(processCtx, command, func(line string) {
			select {
			case rpc.output <- line:
			case <-processCtx.Done():
			}
		})
	}()
	return rpc
}

func (rpc *agyRPC) send(ctx context.Context, message agyRPCMessage) error {
	message.Version = "2.0"
	data, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("agy ACP: cannot encode JSON-RPC message")
	}
	if err := ctx.Err(); err != nil {
		return context.Cause(ctx)
	}
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-rpc.done:
		return rpc.exitError()
	case rpc.input <- string(data) + "\n":
		return nil
	}
}

func (rpc *agyRPC) start(ctx context.Context, method string, params any) (string, error) {
	rpc.nextID++
	id := strconv.Itoa(rpc.nextID)
	return id, rpc.send(ctx, agyRPCMessage{ID: json.RawMessage(id), Method: method, Params: params})
}

func (rpc *agyRPC) call(ctx context.Context, method string, params, result any) error {
	ctx, cancel := context.WithTimeout(ctx, agyHandshakeTimeout)
	defer cancel()
	id, err := rpc.start(ctx, method, params)
	if err == nil {
		err = rpc.receive(ctx, id, result)
	}
	if err != nil {
		return fmt.Errorf("agy ACP %s: %w", method, err)
	}
	return nil
}

func (rpc *agyRPC) receive(ctx context.Context, id string, result any) error {
	for {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case line, ok := <-rpc.output:
			if !ok {
				<-rpc.done
				return rpc.exitError()
			}
			var message agyWireMessage
			if json.Unmarshal([]byte(line), &message) != nil || message.Version != "2.0" {
				return errors.New("invalid JSON-RPC message")
			}
			if message.Method != "" {
				if err := rpc.handle(ctx, message); err != nil {
					return err
				}
				continue
			}
			if string(message.ID) != id {
				return errors.New("unexpected JSON-RPC response ID")
			}
			if message.Error != nil {
				return mapAgyRPCError(message.Error)
			}
			if len(message.Result) == 0 || json.Unmarshal(message.Result, result) != nil {
				return errors.New("invalid JSON-RPC result")
			}
			return nil
		}
	}
}

func mapAgyRPCError(rpcErr *agyRPCError) error {
	// agy may echo request data, including MCP registration parameters.
	// Classify known failures without sending provider text to the Turn log.
	message := strings.ToLower(rpcErr.Message)
	switch {
	case strings.Contains(message, "context window exceeded"),
		strings.Contains(message, "maximum context length"),
		strings.Contains(message, "context_length_exceeded"):
		return fmt.Errorf("%w (ACP error %d)", ErrContextWindowExceeded, rpcErr.Code)
	case rpcErr.Code == -32000, strings.Contains(message, "not logged in"),
		strings.Contains(message, "authentication required"):
		return fmt.Errorf("authentication required on the workspace host (ACP error %d)", rpcErr.Code)
	default:
		return fmt.Errorf("JSON-RPC error %d", rpcErr.Code)
	}
}

func (rpc *agyRPC) exitError() error {
	switch {
	case errors.Is(rpc.exit.err, exec.ErrNotFound), rpc.exit.status.ExitCode == 127:
		return errors.New("agy executable was not found on the workspace host")
	case workspace.IsProcessOutputError(rpc.exit.err):
		return errors.New("agy process output exceeded the stream limit or could not be read")
	case rpc.exit.err != nil:
		return errors.New("could not start or communicate with the agy process")
	case rpc.exit.status.ExitCode != 0:
		return fmt.Errorf("agy process exited with code %d", rpc.exit.status.ExitCode)
	default:
		return errors.New("agy process exited before the ACP response")
	}
}

func (rpc *agyRPC) close(ctx context.Context, completed bool) error {
	defer rpc.stop()
	close(rpc.input)
	grace := agyShutdownGrace
	var cancelled <-chan struct{}
	if completed {
		grace = agyEndTurnGrace
		cancelled = ctx.Done()
	}
	deadline := time.NewTimer(grace)
	defer deadline.Stop()
	output := rpc.output
	for {
		select {
		case _, ok := <-output:
			if !ok {
				output = nil
			}
		case <-rpc.done:
			return rpc.shutdownExitError()
		case <-cancelled:
			return rpc.killAndWait(context.Cause(ctx))
		case <-deadline.C:
			select {
			case <-rpc.done:
				return rpc.shutdownExitError()
			default:
			}
			if completed && ctx.Err() != nil {
				return rpc.killAndWait(context.Cause(ctx))
			}
			return rpc.killAndWait(errAgyShutdownTimeout)
		}
	}
}

func (rpc *agyRPC) shutdownExitError() error {
	if rpc.exit.err != nil || rpc.exit.status.ExitCode != 0 {
		return rpc.exitError()
	}
	return nil
}

func (rpc *agyRPC) killAndWait(cause error) error {
	rpc.stop()
	deadline := time.NewTimer(agyShutdownKillWait)
	defer deadline.Stop()
	select {
	case <-rpc.done:
		// Preserve a clean or abnormal exit that raced the grace timer.
		if cause == errAgyShutdownTimeout && !errors.Is(rpc.exit.err, context.Canceled) {
			return rpc.shutdownExitError()
		}
		if errors.Is(rpc.exit.err, context.Canceled) && !rpc.exit.status.ProcessTreeStopped {
			return fmt.Errorf("%w: %w", cause, errAgyCleanupUnconfirmed)
		}
		return cause
	case <-deadline.C:
		return fmt.Errorf("%w: %w", cause, errAgyCleanupUnconfirmed)
	}
}
