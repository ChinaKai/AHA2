package app

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

const (
	defaultScheduleRetryBaseDelay = time.Second
	maxScheduleCallbackRetries    = 5
	maxScheduleRetryBackoff       = 16 * time.Second
	scheduleCallbackRetryTimeout  = 15 * time.Second
)

type scheduleRetryKey struct {
	taskID  string
	agentID string
}

type scheduleRetryState struct {
	timer    *time.Timer
	cancel   context.CancelFunc
	attempts int
	inFlight bool
}

func (s *Service) scheduleRetryBackoff(attempt int) time.Duration {
	delay := s.scheduleRetryDelay
	if delay <= 0 {
		delay = defaultScheduleRetryBaseDelay
	}
	for i := 1; i < attempt; i++ {
		if delay >= maxScheduleRetryBackoff/2 {
			return maxScheduleRetryBackoff
		}
		delay *= 2
	}
	if delay > maxScheduleRetryBackoff {
		return maxScheduleRetryBackoff
	}
	return delay
}

// scheduleCallbackRetry arms a bounded, deduplicated online retry for
// background terminal callbacks whose scheduleAgent call returned a transient
// error. Only one timer or in-flight retry may exist per (taskID, agentID).
func (s *Service) scheduleCallbackRetry(taskID, agentID string, cause error) {
	if cause == nil || taskID == "" || agentID == "" {
		return
	}
	if errors.Is(cause, store.ErrTaskNotRunnable) || errors.Is(cause, sql.ErrNoRows) || errors.Is(cause, context.Canceled) {
		return
	}
	key := scheduleRetryKey{taskID: taskID, agentID: agentID}
	s.mu.Lock()
	if s.closing || s.runContext != nil && s.runContext.Err() != nil {
		s.mu.Unlock()
		return
	}
	if existing := s.scheduleRetries[key]; existing != nil && (existing.timer != nil || existing.inFlight) {
		s.mu.Unlock()
		return
	}
	state := &scheduleRetryState{attempts: 1}
	delay := s.scheduleRetryBackoff(state.attempts)
	s.scheduleRetries[key] = state
	state.timer = time.AfterFunc(delay, func() {
		s.runScheduleCallbackRetry(key, state)
	})
	s.mu.Unlock()
	log.Printf("schedule callback retry %s/%s: armed attempt %d/%d in %s after error: %v",
		taskID, agentID, state.attempts, maxScheduleCallbackRetries, delay, cause)
}

func (s *Service) clearScheduleCallbackRetry(taskID, agentID string) {
	if taskID == "" || agentID == "" {
		return
	}
	key := scheduleRetryKey{taskID: taskID, agentID: agentID}
	s.mu.Lock()
	if state := s.scheduleRetries[key]; state != nil {
		if state.timer != nil {
			state.timer.Stop()
			state.timer = nil
		}
		delete(s.scheduleRetries, key)
	}
	s.mu.Unlock()
}

func (s *Service) runScheduleCallbackRetry(key scheduleRetryKey, state *scheduleRetryState) {
	s.mu.Lock()
	if s.closing || s.runContext != nil && s.runContext.Err() != nil || s.scheduleRetries[key] != state {
		if s.scheduleRetries[key] == state {
			delete(s.scheduleRetries, key)
		}
		s.mu.Unlock()
		return
	}
	baseCtx := s.runContext
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	retryCtx, cancel := context.WithTimeout(baseCtx, scheduleCallbackRetryTimeout)
	state.timer = nil
	state.inFlight = true
	state.cancel = cancel
	attempt := state.attempts
	s.runWG.Add(1)
	s.mu.Unlock()

	handedOff := false
	defer func() {
		cancel()
		if !handedOff {
			s.mu.Lock()
			state.inFlight = false
			state.cancel = nil
			s.mu.Unlock()
		}
		s.runWG.Done()
	}()

	stop, preErr := s.shouldStopScheduleRetry(retryCtx, key)
	if stop {
		s.dropScheduleRetryState(key, state)
		return
	}

	err := preErr
	if err == nil {
		_, _, err = s.scheduleAgent(retryCtx, key.taskID, key.agentID)
	}
	if err == nil {
		s.dropScheduleRetryState(key, state)
		return
	}
	if errors.Is(err, store.ErrTaskNotRunnable) || errors.Is(err, sql.ErrNoRows) || retryCtx.Err() != nil || s.runCanceled() {
		s.dropScheduleRetryState(key, state)
		return
	}

	s.mu.Lock()
	if s.closing || s.runContext != nil && s.runContext.Err() != nil || s.scheduleRetries[key] != state {
		if s.scheduleRetries[key] == state {
			delete(s.scheduleRetries, key)
		}
		s.mu.Unlock()
		return
	}
	if attempt >= maxScheduleCallbackRetries {
		delete(s.scheduleRetries, key)
		s.mu.Unlock()
		log.Printf("schedule callback retry %s/%s: giving up after %d attempts: %v",
			key.taskID, key.agentID, attempt, err)
		return
	}
	state.inFlight = false
	state.cancel = nil
	state.attempts = attempt + 1
	nextAttempt := state.attempts
	delay := s.scheduleRetryBackoff(nextAttempt)
	state.timer = time.AfterFunc(delay, func() {
		s.runScheduleCallbackRetry(key, state)
	})
	handedOff = true
	s.mu.Unlock()
	log.Printf("schedule callback retry %s/%s: attempt %d/%d failed, re-arming %d/%d in %s: %v",
		key.taskID, key.agentID, attempt, maxScheduleCallbackRetries, nextAttempt, maxScheduleCallbackRetries, delay, err)
}

func (s *Service) dropScheduleRetryState(key scheduleRetryKey, state *scheduleRetryState) {
	s.mu.Lock()
	if s.scheduleRetries[key] == state {
		if state.timer != nil {
			state.timer.Stop()
			state.timer = nil
		}
		delete(s.scheduleRetries, key)
	}
	s.mu.Unlock()
}

// shouldStopScheduleRetry checks terminal/idle exit conditions before calling
// scheduleAgent. Transient store read errors return (false, err) so the caller
// consumes a retry attempt rather than silently dropping the retry.
func (s *Service) shouldStopScheduleRetry(ctx context.Context, key scheduleRetryKey) (bool, error) {
	if ctx.Err() != nil || s.runCanceled() {
		return true, nil
	}
	task, err := s.store.Task(ctx, key.taskID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		return false, err
	}
	switch task.Status {
	case domain.TaskCompleted, domain.TaskCancelled, domain.TaskBlocked, domain.TaskDraft:
		return true, nil
	}
	if _, err := s.store.ActiveTurnForAgent(ctx, key.taskID, key.agentID); err == nil {
		return true, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	items, err := s.store.PendingAgentInbox(ctx, key.taskID, key.agentID)
	if err != nil {
		return false, err
	}
	if len(items) == 0 {
		return true, nil
	}
	return false, nil
}
