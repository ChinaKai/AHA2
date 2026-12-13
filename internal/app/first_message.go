package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// FirstMessageStart is the outcome of StartTaskFirstMessage. Started is true
// when the Task has a Turn, made now (Turn is set) or by an earlier attempt.
// Duplicate is true when an earlier attempt had already queued the message.
type FirstMessageStart struct {
	Turn      domain.Turn
	MessageID string
	Duplicate bool
	Started   bool
}

// ErrFirstMessageNotRunnable reports a Task that can no longer take its first
// Turn: its workspace preparation failed (blocked), or it was finished or
// cancelled. The returned error names the status.
var ErrFirstMessageNotRunnable = errors.New("任务已不能启动首轮")

// ErrTaskPreparing reports a Task whose workspace is still being prepared
// (by this or another process): nothing is sent until that ends.
var ErrTaskPreparing = errors.New("任务的工作区还在准备")

// ErrFirstMessageUnknown matches an error that leaves it unknown whether the
// Task's first Turn started: its Turns could not be read. It is never a
// failure to start, and a later check reads it again without sending.
var ErrFirstMessageUnknown = errors.New("首轮是否已启动暂时无法确认")

// startUnknownError keeps the cause's text and matches ErrFirstMessageUnknown.
type startUnknownError struct{ err error }

func (e startUnknownError) Error() string        { return e.err.Error() }
func (e startUnknownError) Unwrap() error        { return e.err }
func (e startUnknownError) Is(target error) bool { return target == ErrFirstMessageUnknown }

// firstMessageKey is the idempotency key of a Task's first owner message. The
// messages table keeps client_request_id unique, so every attempt (another
// request, another process on the same database) queues the message once.
func firstMessageKey(taskID string) string {
	return "task_first_message:" + taskID
}

// StartTaskFirstMessage sends content as the Task's first owner message at
// most once and starts its Turn. Every way of starting a Task's first message
// (the Start action, a guide create or its recovery) goes through it, so they
// share one key and one message. An attempt that finds the message already
// queued (an earlier one wrote it and then failed, or is still running)
// resumes its delivery instead of writing a second message; the Turn claim is
// atomic in the store, so concurrent attempts start one Turn. It only covers
// the first message: later owner input goes through SubmitMessage.
func (s *Service) StartTaskFirstMessage(ctx context.Context, taskID, content string) (FirstMessageStart, error) {
	// A Task record exists before its workspace is ready. Only the stored
	// status counts: while it is preparing nothing is queued or scheduled;
	// it moves on to active (prepared) or blocked (failed), never back.
	current, err := s.store.Task(ctx, taskID)
	if err != nil {
		return FirstMessageStart{}, err
	}
	if current.Status == domain.TaskPreparing {
		return FirstMessageStart{}, ErrTaskPreparing
	}
	s.firstMessageMu.Lock()
	defer s.firstMessageMu.Unlock()
	key := firstMessageKey(taskID)
	existing, found, err := s.store.LocalOwnerMessageByClientRequestID(ctx, key)
	if err != nil {
		return FirstMessageStart{}, err
	}
	if found && existing.TaskID != taskID {
		return FirstMessageStart{}, store.ErrLocalIngestRequestConflict
	}
	result := FirstMessageStart{MessageID: existing.ID, Duplicate: found}
	switch current.Status {
	case domain.TaskDraft, domain.TaskCompleted, domain.TaskCancelled, domain.TaskBlocked:
		// Never queue or schedule for a Task that is not started, whose
		// preparation failed, or that has ended; it started if it has a
		// Turn, otherwise its first message can no longer run.
		result, err = s.firstMessageStarted(ctx, taskID, result)
		if err == nil && !result.Started {
			err = fmt.Errorf("%w（状态：%s）", ErrFirstMessageNotRunnable, current.Status)
		}
		return result, err
	}
	if !found {
		// A Task that already has a Turn started by another way (a pet
		// starting the draft, for one): its first message was sent.
		turns, err := s.store.TaskTurnCount(ctx, taskID)
		if err != nil {
			return result, startUnknownError{err}
		}
		if turns > 0 {
			result.Started = true
			return result, nil
		}
		// Or that way saved its message and has not made the Turn yet (or
		// could not): that is the first message, resumed below, not sent
		// again.
		sent, err := s.store.TaskHasUserMessage(ctx, taskID)
		if err != nil {
			return result, startUnknownError{err}
		}
		if sent {
			result.Duplicate = true
		} else {
			submitted, err := s.submitMessageWithSourceResult(ctx, taskID, "main", content, nil, "", "", "", nil,
				"owner", "owner_message", false, &localOwnerMessageMeta{ClientRequestID: key}, nil, domain.PetWake{}, "")
			if err != nil {
				return s.startAttemptFailed(ctx, taskID, FirstMessageStart{MessageID: submitted.MessageID}, err)
			}
			if !submitted.Duplicate {
				return s.firstMessageStarted(ctx, taskID, FirstMessageStart{Turn: submitted.Turn, MessageID: submitted.MessageID})
			}
			result = FirstMessageStart{MessageID: submitted.MessageID, Duplicate: true}
		}
	}
	// The message is queued by an earlier (or concurrent) attempt, or by
	// another way of starting: resume its delivery. scheduleAgent claims the inbox atomically, so this
	// starts at most one Turn.
	turn, started, err := s.scheduleAgent(ctx, taskID, "main")
	if err != nil {
		return s.startAttemptFailed(ctx, taskID, result, err)
	}
	if started {
		result.Turn = turn
	}
	return s.firstMessageStarted(ctx, taskID, result)
}

func (s *Service) firstMessageStarted(ctx context.Context, taskID string, result FirstMessageStart) (FirstMessageStart, error) {
	if result.Turn.ID != "" {
		result.Started = true
		return result, nil
	}
	turns, err := s.store.TaskTurnCount(ctx, taskID)
	if err != nil {
		return result, startUnknownError{err}
	}
	result.Started = turns > 0
	return result, nil
}

// startAttemptFailed settles an attempt that failed to queue or schedule the
// first message. A Turn that exists (made by an earlier or concurrent
// attempt) means it started; Turns that cannot be read leave it unknown;
// only no Turn at all keeps the failure.
func (s *Service) startAttemptFailed(ctx context.Context, taskID string, result FirstMessageStart, cause error) (FirstMessageStart, error) {
	checked, err := s.firstMessageStarted(ctx, taskID, result)
	if err != nil {
		return result, err
	}
	if checked.Started {
		return checked, nil
	}
	return result, cause
}
