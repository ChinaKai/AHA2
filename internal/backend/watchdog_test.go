package backend

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestBackendErrorsAndUnknownOutputDoNotResetIdleTimeout(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(context.Canceled)
	activity := newBackendActivity()
	done := make(chan struct{})
	var mu sync.Mutex
	events := []string{}
	go monitorBackendActivity(ctx, 10*time.Millisecond, 45*time.Millisecond, 10*time.Millisecond, activity, func(event Event) {
		mu.Lock()
		events = append(events, event.Type)
		mu.Unlock()
	}, cancel, done)

	ticker := time.NewTicker(3 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(500 * time.Millisecond)
	defer timeout.Stop()
	for {
		select {
		case <-ticker.C:
			for _, eventType := range []string{"agent_error", ""} {
				activity.observe(Event{Type: eventType})
			}
		case <-done:
			if !errors.Is(context.Cause(ctx), ErrBackendIdleTimeout) {
				t.Fatalf("watchdog cause = %v", context.Cause(ctx))
			}
			mu.Lock()
			defer mu.Unlock()
			stalled, timedOut, resumed := false, false, false
			for _, eventType := range events {
				switch eventType {
				case "agent_stalled":
					stalled = true
				case "agent_idle_timeout":
					timedOut = true
				case "agent_resumed":
					resumed = true
				}
			}
			if !stalled || !timedOut || resumed {
				t.Fatalf("watchdog events = %v", events)
			}
			return
		case <-timeout.C:
			t.Fatal("repeated backend errors kept the watchdog alive")
		}
	}
}

func TestMeaningfulBackendActivityResetsIdleTimeout(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(context.Canceled)
	activity := newBackendActivity()
	done := make(chan struct{})
	events := make(chan Event, 8)
	go monitorBackendActivity(ctx, 10*time.Millisecond, 80*time.Millisecond, 10*time.Millisecond, activity, func(event Event) {
		events <- event
	}, cancel, done)

	deadline := time.NewTimer(500 * time.Millisecond)
	defer deadline.Stop()
	for {
		select {
		case event := <-events:
			if event.Type != "agent_stalled" {
				continue
			}
			activity.observe(Event{Type: "agent_message"})
			select {
			case resumed := <-events:
				if resumed.Type != "agent_resumed" {
					t.Fatalf("event after activity = %s", resumed.Type)
				}
				cancel(context.Canceled)
				<-done
				return
			case <-deadline.C:
				t.Fatal("meaningful activity did not resume the watchdog")
			}
		case <-deadline.C:
			t.Fatal("watchdog did not report a stall")
		}
	}
}

func TestBackendActivityTracksParallelToolsUntilTheirResults(t *testing.T) {
	a := newBackendActivity()
	start := time.Now()
	timeout := time.Second
	tool := func(kind, id string, at time.Time) {
		a.observeAt(Event{Type: kind, Data: map[string]any{"tool_use_id": id}}, at)
	}
	tool("agent_command_started", "a", start)
	tool("agent_command_started", "b", start)
	tool("agent_command_finished", "a", start.Add(time.Second))
	if _, _, timedOut := a.idleAt(start.Add(2*time.Minute), timeout); timedOut {
		t.Fatal("idle watchdog expired while the second tool was still running")
	}

	var deadline Event
	err := a.reportDeadline(context.DeadlineExceeded, func(event Event) { deadline = event })
	if !errors.Is(err, context.DeadlineExceeded) || deadline.Type != "agent_turn_timeout" ||
		deadline.Data["timeout_reason"] != "active_tool_turn_deadline" || deadline.Data["active_tool_count"] != 1 {
		t.Fatalf("hard deadline = %#v, err=%v", deadline, err)
	}

	finished := start.Add(2 * time.Minute)
	tool("agent_command_finished", "b", finished)
	if _, _, timedOut := a.idleAt(finished, timeout); timedOut {
		t.Fatal("tool result did not reset idle")
	}
	if _, event, timedOut := a.idleAt(finished.Add(timeout), timeout); !timedOut || event != "agent_command_finished" {
		t.Fatalf("idle after the last tool finished: timedOut=%t, event=%s", timedOut, event)
	}
}

func TestClaudeWatchdogTracksEveryToolResultInOneMessage(t *testing.T) {
	a := newBackendActivity()
	start := time.Now()
	starts, _, _ := parseClaudeLine(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a"},{"type":"tool_use","id":"b"}]}}`)
	results, _, _ := parseClaudeLine(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a"},{"type":"tool_result","tool_use_id":"b"}]}}`)
	for _, event := range starts {
		a.observeAt(event, start)
	}
	if _, _, count := a.snapshot(); count != 2 {
		t.Fatalf("active tools = %d, want 2", count)
	}
	for _, event := range results {
		a.observeAt(event, start.Add(time.Second))
	}
	if _, _, count := a.snapshot(); count != 0 {
		t.Fatalf("active tools = %d after both results", count)
	}
}
