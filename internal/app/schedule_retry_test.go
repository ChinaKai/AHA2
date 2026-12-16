package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func waitScheduleRetriesEmpty(t *testing.T, service *Service, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		service.mu.Lock()
		remaining := len(service.scheduleRetries)
		service.mu.Unlock()
		if remaining == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("scheduleRetries still has %d entries after %s", remaining, timeout)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func handoffSetupCancelFaultAfterStop(t *testing.T, retryDelay time.Duration) (*handoffFixture, *handoffRun, func() int, func()) {
	t.Helper()
	var count atomic.Int32
	var armed atomic.Bool
	store.SetSQLQueryObserverForTest(func(query string) {
		if armed.Load() && strings.Contains(query, "SET status='cancelled'") && strings.Contains(query, "WHERE round_id=?") {
			count.Add(1)
		}
	})
	t.Cleanup(func() { store.SetSQLQueryObserverForTest(nil) })

	h := handoffStart(t, nil, "interruptTurn", "")
	h.service.scheduleRetryDelay = retryDelay
	if queued := h.submit(t, "queued input"); queued.ID != "" {
		t.Fatalf("queued input started Turn %s", queued.ID)
	}
	h.handoffLiveClaim(t, "queued input")
	interruptDone := make(chan error, 1)
	go func() { interruptDone <- h.service.InterruptRound(h.ctx, h.first.RoundID) }()
	h.gate.wait(t, "the stopped Turn's terminal write")
	nextRun := handoffNext(t, h.ex, "after stop reply", nil)
	if after := h.submit(t, "after stop"); after.ID != "" {
		t.Fatalf("input before terminal write started Turn %s", after.ID)
	}
	db := petWorkRaw(t, h.petDeskFixture)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`
		CREATE TRIGGER handoff_retry_cancel_fault BEFORE UPDATE OF status ON agent_inbox
		WHEN OLD.round_id='` + h.first.RoundID + `' AND OLD.status='pending' AND NEW.status='cancelled'
		BEGIN
			SELECT RAISE(ABORT,'transient cancel failure');
		END`); err != nil {
		t.Fatal(err)
	}
	armed.Store(true)
	attempts := func() int {
		return int(count.Load())
	}
	clearFault := func() {
		if _, err := db.Exec(`DROP TRIGGER IF EXISTS handoff_retry_cancel_fault`); err != nil {
			t.Fatal(err)
		}
	}
	h.gate.let()
	if err := <-interruptDone; err != nil {
		t.Fatal(err)
	}
	handoffCallbackDone(t, h.petDeskFixture, h.first.ID)
	return h, nextRun, attempts, clearFault
}

// When afterTurnTerminal's scheduleAgent call hits a transient error (here a
// failing closed-round leftover cancel), the bounded callback retry must pick
// up the queued input automatically once the fault clears—without any new user
// message, manual schedule call, or service restart—and execute it exactly once.
func TestSchedulingHandoffCallbackTransientErrorRecoversWithoutNewInput(t *testing.T) {
	h, nextRun, attempts, clearFault := handoffSetupCancelFaultAfterStop(t, 20*time.Millisecond)
	if got := attempts(); got < 1 {
		t.Fatalf("callback did not hit the injected cancel fault: attempts=%d", got)
	}
	// Clear the transient fault and do not submit another message or restart.
	clearFault()
	select {
	case id := <-nextRun.started:
		if id == "" {
			t.Fatal("empty Turn ID started by callback retry")
		}
		nextRun.finish()
		waitForTask(t, h.database, h.task.ID, domain.TaskWaitingUser)
		handoffCallbackDone(t, h.petDeskFixture, id)
	case <-time.After(3 * time.Second):
		t.Fatal("queued input did not recover after transient callback scheduling error cleared")
	}
	waitScheduleRetriesEmpty(t, h.service, 2*time.Second)
	handoffWant(t, h.petDeskFixture, h.task.ID, "recovered automatically after transient callback fault",
		"task=waiting_user", "main=idle",
		`round1=interrupted pending=""`,
		`round2=completed pending=""`,
		"turn1=interrupted round1",
		"turn2=succeeded round2",
		`inbox "first input"=cancelled round1 turn1`,
		`inbox "queued input"=cancelled round1 turn0`,
		`inbox "after stop"=processed round2 turn2`)
	if first, queued, next := h.executions("first input"), h.executions("queued input"), h.executions("after stop"); first != 1 || queued != 0 || next != 1 {
		t.Fatalf("executions first=%d queued=%d next=%d, want 1, 0 and 1", first, queued, next)
	}
}

// Under a persistent scheduling fault, callback retries must stop after the
// bounded attempt budget instead of spinning forever, and leave Shutdown clean.
func TestSchedulingHandoffCallbackRetryGivesUpAfterBoundedAttempts(t *testing.T) {
	h, _, attempts, clearFault := handoffSetupCancelFaultAfterStop(t, 10*time.Millisecond)
	defer clearFault()
	// Wait until the bounded retry budget (5 attempts) is exhausted and cleared.
	waitScheduleRetriesEmpty(t, h.service, 5*time.Second)
	totalAfterGiveUp := attempts()
	want := 1 + maxScheduleCallbackRetries
	if totalAfterGiveUp != want {
		t.Fatalf("fault attempts=%d after retry budget exhausted, want %d (1 callback + %d retries)",
			totalAfterGiveUp, want, maxScheduleCallbackRetries)
	}
	// Confirm no runaway timer keeps firing after giving up.
	time.Sleep(150 * time.Millisecond)
	if afterWait := attempts(); afterWait != totalAfterGiveUp {
		t.Fatalf("attempts kept growing after giving up: %d -> %d", totalAfterGiveUp, afterWait)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := h.service.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown after retry exhaustion: %v", err)
	}
}

// Concurrent scheduleCallbackRetry calls for the same (taskID, agentID) must
// coalesce into one bounded retry chain without duplicating timers or attempts.
func TestScheduleCallbackRetryDeduplicatesConcurrentCalls(t *testing.T) {
	h, _, attempts, clearFault := handoffSetupCancelFaultAfterStop(t, 15*time.Millisecond)
	defer clearFault()
	// Wait for the initial callback's retry chain to finish so we measure a clean burst.
	waitScheduleRetriesEmpty(t, h.service, 5*time.Second)
	before := attempts()

	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			h.service.scheduleCallbackRetry(h.task.ID, "main", errors.New("transient burst"))
		}()
	}
	close(start)
	wg.Wait()

	h.service.mu.Lock()
	activeEntries := len(h.service.scheduleRetries)
	h.service.mu.Unlock()
	if activeEntries > 1 {
		t.Fatalf("concurrent retries created %d entries for one (task, agent), want <= 1", activeEntries)
	}
	waitScheduleRetriesEmpty(t, h.service, 5*time.Second)
	delta := attempts() - before
	if delta != maxScheduleCallbackRetries {
		t.Fatalf("deduplicated burst ran %d retries, want %d", delta, maxScheduleCallbackRetries)
	}
}

// Armed retries must cancel promptly on Shutdown and exit immediately when the
// Task reaches a terminal status.
func TestScheduleCallbackRetryCancelsOnShutdownAndTerminalTask(t *testing.T) {
	t.Run("shutdown", func(t *testing.T) {
		h, _, _, clearFault := handoffSetupCancelFaultAfterStop(t, 10*time.Second)
		defer clearFault()
		h.service.mu.Lock()
		armed := len(h.service.scheduleRetries)
		h.service.mu.Unlock()
		if armed != 1 {
			t.Fatalf("armed retries=%d, want 1", armed)
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		startedAt := time.Now()
		if err := h.service.Shutdown(shutdownCtx); err != nil {
			t.Fatalf("Shutdown with armed schedule retry: %v", err)
		}
		if elapsed := time.Since(startedAt); elapsed > time.Second {
			t.Fatalf("Shutdown waited %s on an armed retry timer", elapsed)
		}
		h.service.mu.Lock()
		remaining := len(h.service.scheduleRetries)
		h.service.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("scheduleRetries not cleared on Shutdown: %d", remaining)
		}
		// Further calls after Shutdown must not arm new timers.
		h.service.scheduleCallbackRetry(h.task.ID, "main", errors.New("late error after shutdown"))
		h.service.mu.Lock()
		afterLate := len(h.service.scheduleRetries)
		h.service.mu.Unlock()
		if afterLate != 0 {
			t.Fatalf("armed %d retries after Shutdown", afterLate)
		}
	})

	t.Run("terminal-task", func(t *testing.T) {
		f := newPetDeskFixture(t)
		f.service.scheduleRetryDelay = 15 * time.Millisecond
		task := f.task("retry-terminal", domain.TaskWaitingUser, time.Hour)
		if err := f.service.CompleteTask(f.ctx, task.ID); err != nil {
			t.Fatal(err)
		}
		f.service.scheduleCallbackRetry(task.ID, "main", errors.New("stale error"))
		waitScheduleRetriesEmpty(t, f.service, 2*time.Second)
		if count, err := f.database.TaskTurnCount(f.ctx, task.ID); err != nil || count != 0 {
			t.Fatalf("terminal task started Turn on retry: count=%d err=%v", count, err)
		}
	})
}
