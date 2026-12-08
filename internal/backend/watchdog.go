package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	defaultBackendTurnTimeout = 10 * time.Hour
	defaultBackendIdleTimeout = 10 * time.Minute
	defaultBackendIdleWarning = 90 * time.Second
	defaultBackendHeartbeat   = time.Minute
)

var ErrBackendIdleTimeout = errors.New("backend produced no activity before the idle timeout")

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
	tools        map[string]struct{}
}

func newBackendActivity() *backendActivity {
	return &backendActivity{lastActivity: time.Now(), lastEvent: "backend_start", tools: make(map[string]struct{})}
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
	if final, _ := event.Data["final"].(bool); final {
		clear(a.tools)
	}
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
			a.tools[id] = struct{}{}
		}
		return
	}
}

func (a *backendActivity) snapshot() (time.Time, string, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastActivity, a.lastEvent, len(a.tools)
}

func (a *backendActivity) idleAt(now time.Time, timeout time.Duration) (time.Duration, string, bool) {
	last, event, tools := a.snapshot()
	idle := now.Sub(last)
	// Tools can be silent for the rest of the configured Turn deadline.
	// The command/Turn deadline still applies while any tool is outstanding.
	if tools > 0 {
		return 0, event, false
	}
	return idle, event, idle >= timeout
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
			idle, lastEvent, timedOut := activity.idleAt(now, timeout)
			if timedOut {
				emit(Event{Type: "agent_idle_timeout", Data: map[string]any{
					"message": "Backend idle timeout", "timeout_reason": "model_silence",
					"active_tool_count": 0, "idle_ms": idle.Milliseconds(), "last_event_type": lastEvent,
				}})
				cancel(ErrBackendIdleTimeout)
				return
			}
			if idle < warning {
				if stalled {
					emit(Event{Type: "agent_resumed", Data: map[string]any{"message": "Backend activity resumed", "last_event_type": lastEvent}})
					stalled = false
				}
				continue
			}
			if !stalled {
				stalled, lastHeartbeat = true, now
				emit(Event{Type: "agent_stalled", Data: map[string]any{"message": "Backend has produced no activity", "idle_ms": idle.Milliseconds(), "last_event_type": lastEvent}})
				continue
			}
			if now.Sub(lastHeartbeat) >= heartbeat {
				lastHeartbeat = now
				emit(Event{Type: "agent_heartbeat", Data: map[string]any{"message": "Backend is still stalled", "idle_ms": idle.Milliseconds(), "last_event_type": lastEvent}})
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
