package backend

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	defaultBackendTurnTimeout = 10 * time.Hour
	defaultBackendIdleTimeout = 10 * time.Minute
	defaultBackendIdleWarning = 90 * time.Second
	defaultBackendHeartbeat   = time.Minute
	// defaultBackendToolIdleTimeout bounds how long every outstanding tool may
	// stay completely silent. Normal builds and tests stream output or finish
	// well within it; a background command that never exits does not.
	defaultBackendToolIdleTimeout = 30 * time.Minute
	// Stall heartbeats while tools are running repeat less often than model
	// silence heartbeats: a long build is expected to be quiet.
	backendToolHeartbeatFactor = 5
)

var ErrBackendIdleTimeout = errors.New("backend produced no activity before the idle timeout")

// ErrBackendToolIdleTimeout ends a Turn whose outstanding tools produced no
// event for the tool idle limit. It is deliberately distinct from
// ErrBackendIdleTimeout: an automatic Main retry would only hang again on the
// same stuck command.
var ErrBackendToolIdleTimeout = errors.New("backend tools produced no activity before the tool idle timeout")

// backendWatchdogError maps a run context cause to the watchdog error it
// carries, or nil when the watchdog did not end the run.
func backendWatchdogError(cause error) error {
	switch {
	case errors.Is(cause, ErrBackendToolIdleTimeout):
		return ErrBackendToolIdleTimeout
	case errors.Is(cause, ErrBackendIdleTimeout):
		return ErrBackendIdleTimeout
	default:
		return nil
	}
}

// ErrCodexIdleTimeout is kept as an alias for callers compiled against the
// original Codex-only watchdog. The watchdog now applies to every backend.
var ErrCodexIdleTimeout = ErrBackendIdleTimeout

func backendWatchdogDurations(warning, timeout, heartbeat time.Duration) (time.Duration, time.Duration, time.Duration) {
	if timeout <= 0 {
		timeout = defaultBackendIdleTimeout
	}
	if warning <= 0 {
		warning = defaultBackendIdleWarning
	}
	if warning >= timeout {
		warning = timeout / 2
	}
	if warning <= 0 {
		warning = time.Millisecond
	}
	if heartbeat <= 0 {
		heartbeat = defaultBackendHeartbeat
	}
	if heartbeat >= timeout {
		heartbeat = timeout / 2
	}
	if heartbeat <= 0 {
		heartbeat = time.Millisecond
	}
	return warning, timeout, heartbeat
}

// backendActivity records protocol transitions synchronously. The watchdog samples
// this state, so a burst of parallel tool starts or results cannot drop an update.
type backendActivity struct {
	mu           sync.Mutex
	lastActivity time.Time
	lastEvent    string
	tools        map[string]string
	replied      bool
	finalizing   bool // Claude has a separate bounded replay/exit timer.
	// toolIdleTimeout is the silence limit while any tool is outstanding.
	// Zero uses defaultBackendToolIdleTimeout; tests inject milliseconds.
	toolIdleTimeout time.Duration
}

func newBackendActivity() *backendActivity {
	return &backendActivity{lastActivity: time.Now(), lastEvent: "backend_start", tools: make(map[string]string)}
}

// withToolIdleTimeout sets the outstanding-tool silence limit when positive.
func (a *backendActivity) withToolIdleTimeout(timeout time.Duration) *backendActivity {
	if timeout > 0 {
		a.toolIdleTimeout = timeout
	}
	return a
}

func (a *backendActivity) observe(event Event) {
	a.observeAt(event, time.Now())
}

func (a *backendActivity) observeAt(event Event, now time.Time) {
	if !backendEventResetsIdle(event.Type) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lastActivity, a.lastEvent = now, event.Type
	if event.Type == "agent_message" || event.Type == "agent_message_chunk" {
		a.replied = true
	}
	// A final answer does not close outstanding tools. Codex can report a
	// final_answer while a command it started never reports completion; the
	// tool stays counted until agent_command_finished or the end of the run,
	// so the silence is bounded by the tool idle limit, not model_silence.
	if event.Type != "agent_command_started" && event.Type != "agent_command_finished" {
		return
	}
	for _, key := range []string{"tool_call_id", "tool_use_id", "item_id"} {
		id, _ := event.Data[key].(string)
		if id == "" {
			continue
		}
		if event.Type == "agent_command_finished" {
			delete(a.tools, id)
		} else {
			name, _ := event.Data["tool_name"].(string)
			if name = strings.TrimSpace(name); name == "" {
				name = a.tools[id]
			}
			a.tools[id] = name
		}
		return
	}
}

func (a *backendActivity) snapshot() (time.Time, string, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastActivity, a.lastEvent, len(a.tools)
}

// backendIdleState is one watchdog sample.
type backendIdleState struct {
	idle      time.Duration
	lastEvent string
	toolCount int
	toolNames []string
	replied   bool
	timedOut  bool
	// reason is the timeout_reason a timeout reports: model_silence without
	// outstanding tools, active_tool_idle_timeout with them.
	reason string
}

func (a *backendActivity) sample(now time.Time, timeout time.Duration) backendIdleState {
	a.mu.Lock()
	if a.finalizing {
		a.mu.Unlock()
		return backendIdleState{}
	}
	state := backendIdleState{
		idle: now.Sub(a.lastActivity), lastEvent: a.lastEvent,
		toolCount: len(a.tools), replied: a.replied,
	}
	toolTimeout := a.toolIdleTimeout
	seen := make(map[string]struct{}, len(a.tools))
	for _, name := range a.tools {
		if name == "" {
			continue
		}
		if _, ok := seen[name]; !ok {
			seen[name] = struct{}{}
			state.toolNames = append(state.toolNames, name)
		}
	}
	a.mu.Unlock()
	sort.Strings(state.toolNames)
	if toolTimeout <= 0 {
		toolTimeout = defaultBackendToolIdleTimeout
	}
	// An outstanding tool never trips the model silence timeout: a build or
	// test run can legitimately stay quiet for longer. It has its own,
	// much longer limit so a command that never exits cannot hold the Turn
	// until the Turn deadline.
	if state.toolCount > 0 {
		state.reason, state.timedOut = "active_tool_idle_timeout", state.idle >= toolTimeout
	} else {
		state.reason, state.timedOut = "model_silence", state.idle >= timeout
	}
	return state
}

func (a *backendActivity) idleAt(now time.Time, timeout time.Duration) (time.Duration, string, bool) {
	state := a.sample(now, timeout)
	return state.idle, state.lastEvent, state.timedOut
}

// data returns the payload fields every watchdog event shares.
func (state backendIdleState) data(message string) map[string]any {
	data := map[string]any{
		"message": message, "idle_ms": state.idle.Milliseconds(), "last_event_type": state.lastEvent,
		"active_tool_count": state.toolCount, "reply_produced": state.replied,
	}
	if state.toolCount > 0 {
		names := append([]string(nil), state.toolNames...)
		data["active_tools"] = names
		if len(names) > 0 {
			data["tool_name"] = names[0]
		}
	}
	return data
}

func (state backendIdleState) toolLabel() string {
	if len(state.toolNames) == 0 {
		return fmt.Sprintf("%d tool(s)", state.toolCount)
	}
	return strings.Join(state.toolNames, ", ")
}

func (a *backendActivity) reportDeadline(err error, emit func(Event)) error {
	if !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	last, event, tools := a.snapshot()
	reason, message := "turn_deadline", "Backend exceeded the Turn deadline"
	if tools > 0 {
		reason, message = "active_tool_turn_deadline", "Backend exceeded the Turn deadline with tools still running"
	}
	emit(Event{Type: "agent_turn_timeout", Data: map[string]any{
		"message": message, "timeout_reason": reason, "active_tool_count": tools,
		"idle_ms": time.Since(last).Milliseconds(), "last_event_type": event,
	}})
	return fmt.Errorf("%s: %w", message, err)
}

func monitorBackendActivity(
	ctx context.Context,
	warning, timeout, heartbeat time.Duration,
	activity *backendActivity,
	emit func(Event),
	cancel context.CancelCauseFunc,
	done chan<- struct{},
) {
	defer close(done)
	interval := warning / 4
	if interval <= 0 || interval > time.Second {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	stalled := false
	lastHeartbeat := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			state := activity.sample(now, timeout)
			if state.timedOut {
				message, cause := "Backend idle timeout", ErrBackendIdleTimeout
				if state.toolCount > 0 {
					message = fmt.Sprintf("Backend tools produced no activity for %s; cancelling the Turn (waiting on %s)", state.idle.Round(time.Second), state.toolLabel())
					cause = ErrBackendToolIdleTimeout
				}
				data := state.data(message)
				data["timeout_reason"] = state.reason
				emit(Event{Type: "agent_idle_timeout", Data: data})
				cancel(cause)
				return
			}
			if state.idle < warning {
				if stalled {
					emit(Event{Type: "agent_resumed", Data: map[string]any{"message": "Backend activity resumed", "last_event_type": state.lastEvent}})
					stalled = false
				}
				continue
			}
			if !stalled {
				stalled, lastHeartbeat = true, now
				message := "Backend has produced no activity"
				if state.toolCount > 0 {
					message = "Backend is waiting on tools that have not exited: " + state.toolLabel()
				}
				emit(Event{Type: "agent_stalled", Data: state.data(message)})
				continue
			}
			interval := heartbeat
			if state.toolCount > 0 {
				interval = heartbeat * backendToolHeartbeatFactor
			}
			if now.Sub(lastHeartbeat) >= interval {
				lastHeartbeat = now
				message := "Backend is still stalled"
				if state.toolCount > 0 {
					message = "Backend is still waiting on tools that have not exited: " + state.toolLabel()
				}
				emit(Event{Type: "agent_heartbeat", Data: state.data(message)})
			}
		}
	}
}

func backendEventResetsIdle(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "", "agent_error", "agent_stalled", "agent_heartbeat", "agent_idle_timeout", "agent_turn_timeout":
		return false
	default:
		return true
	}
}
