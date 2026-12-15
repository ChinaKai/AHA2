package backend

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"
)

// Claude normally exits about a second after its last result. This limit
// applies to process teardown only, independently of model and tool silence.
const defaultClaudeExitGrace = 5 * time.Second

var errClaudeExitGrace = errors.New("Claude did not exit after its final result")

// One lock orders replay, result, tool transitions and the expiry callback.
// No inbox, runner or event sink is called with the lock held.
type claudeCompletion struct {
	mu        sync.Mutex
	live      *claudeLiveInput
	activity  *backendActivity
	cancel    context.CancelCauseFunc
	exitGrace time.Duration

	replayTimer, exitTimer *time.Timer
	stdinClosed            bool
	hasReply               bool
	finalizing             bool
	awaitingAnswer         bool
	unnamedTools           int
}

func (c *claudeCompletion) closeInput() {
	if c.live != nil && !c.stdinClosed {
		close(c.live.closeInput)
		c.stdinClosed = true
	}
}

// observe runs synchronously on the stdout reader. Replay means acceptance,
// not completion. The following result covers all inputs replayed since the
// previous result, including corrections incorporated in the initial step.
func (c *claudeCompletion) observe(ctx context.Context, payload map[string]any, events []Event, success bool) (finalizing, changed bool) {
	c.mu.Lock()
	var replay LiveBatch
	if c.live != nil && payload["type"] == "user" && payload["isReplay"] == true {
		id, _ := payload["uuid"].(string)
		if batch, ok := c.live.outstanding[id]; ok {
			delete(c.live.outstanding, id)
			replay = batch
			c.awaitingAnswer = true
			c.stopReplayTimer()
			c.activity.observe(Event{Type: "claude_input_replayed"})
		}
	}
	if payload["type"] == "result" {
		c.hasReply = c.hasReply || success
		if c.hasReply {
			// A later terminal failure also ends the step. Execute will
			// surface that failure even if we have to stop the process.
			c.awaitingAnswer = false
		}
		if c.live != nil {
			c.live.stopClaims()
			if len(c.live.outstanding) == 0 {
				c.closeInput()
			} else if !c.stdinClosed && c.replayTimer == nil {
				c.waitForReplay()
			}
		}
	}
	for _, event := range events {
		// An omitted tool ID must not turn an open command into model
		// silence or completed work. Keep fallback IDs local to the tracker.
		if event.Type == "agent_command_started" || event.Type == "agent_command_finished" {
			if id, _ := event.Data["tool_use_id"].(string); id == "" {
				if event.Type == "agent_command_started" {
					c.unnamedTools++
				}
				event.Data = map[string]any{"tool_use_id": "anonymous:" + strconv.Itoa(c.unnamedTools), "tool_name": event.Data["tool_name"]}
				if event.Type == "agent_command_finished" && c.unnamedTools > 0 {
					c.unnamedTools--
				}
			}
		}
		c.activity.observe(event)
	}
	_, _, tools := c.activity.snapshot()
	finalizing = c.hasReply && !c.awaitingAnswer && tools == 0
	changed = finalizing != c.finalizing
	if changed {
		c.finalizing = finalizing
		c.activity.mu.Lock()
		c.activity.finalizing = finalizing
		c.activity.mu.Unlock()
		if !finalizing {
			c.stopExitTimer()
		} else if c.replayTimer == nil {
			c.waitForExit()
		}
	}
	c.mu.Unlock()
	if len(replay.IDs) > 0 {
		_ = c.live.inbox.Ack(context.WithoutCancel(ctx), replay, true)
	}
	return finalizing, changed
}

// Closing stdin after a missed replay still allows late acknowledgment
// while the runner drains stdout. Timer identity fences stale callbacks.
func (c *claudeCompletion) waitForReplay() {
	var timer *time.Timer
	timer = time.AfterFunc(c.live.grace, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.replayTimer != timer {
			return
		}
		c.replayTimer = nil
		c.closeInput()
		if c.finalizing {
			c.waitForExit()
		}
	})
	c.replayTimer = timer
}

func (c *claudeCompletion) waitForExit() {
	var timer *time.Timer
	timer = time.AfterFunc(c.exitGrace, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.exitTimer == timer {
			c.cancel(errClaudeExitGrace)
		}
	})
	c.exitTimer = timer
}

func (c *claudeCompletion) stopReplayTimer() {
	if c.replayTimer != nil {
		c.replayTimer.Stop()
		c.replayTimer = nil
	}
}

func (c *claudeCompletion) stopExitTimer() {
	if c.exitTimer != nil {
		c.exitTimer.Stop()
		c.exitTimer = nil
	}
}

func (c *claudeCompletion) finish() (ready, unanswered bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopReplayTimer()
	c.stopExitTimer()
	return c.finalizing, c.awaitingAnswer
}
