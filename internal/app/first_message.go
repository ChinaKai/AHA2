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

// firstMessageKey is the idempotency key of a Task's first owner message. The
// messages table keeps client_request_id unique, so every attempt (another
// request, another process on the same database) queues the message once.
func firstMessageKey(taskID string) string {
	return "task_first_message:" + taskID
}

// StartTaskFirstMessage sends content as the Task's first owner message at
// most once and starts its Turn. An attempt that finds the message already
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
		submitted, err := s.submitMessageWithSourceResult(ctx, taskID, "main", content, nil, "", "", "", nil,
			"owner", "owner_message", false, &localOwnerMessageMeta{ClientRequestID: key}, nil, domain.PetWake{}, "")
		if err != nil {
			return FirstMessageStart{MessageID: submitted.MessageID}, err
		}
		if !submitted.Duplicate {
			return s.firstMessageStarted(ctx, taskID, FirstMessageStart{Turn: submitted.Turn, MessageID: submitted.MessageID})
		}
		result = FirstMessageStart{MessageID: submitted.MessageID, Duplicate: true}
	}
	// The message is queued by an earlier (or concurrent) attempt: resume
	// its delivery. scheduleAgent claims the inbox atomically, so this
	// starts at most one Turn.
	turn, started, err := s.scheduleAgent(ctx, taskID, "main")
	if err != nil {
		return result, err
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
		return result, err
	}
	result.Started = turns > 0
	return result, nil
}
