package app

import (
	"context"
	"errors"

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

// ErrFirstMessageNotRunnable reports a first message that is queued but whose
// Task can no longer take a Turn (it was finished, cancelled or blocked since).
var ErrFirstMessageNotRunnable = errors.New("task cannot start: it is no longer active")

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
	key := firstMessageKey(taskID)
	existing, found, err := s.store.LocalOwnerMessageByClientRequestID(ctx, key)
	if err != nil {
		return FirstMessageStart{}, err
	}
	if found && existing.TaskID != taskID {
		return FirstMessageStart{}, store.ErrLocalIngestRequestConflict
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
		existing.ID = submitted.MessageID
	}
	result := FirstMessageStart{MessageID: existing.ID, Duplicate: true}
	task, err := s.store.Task(ctx, taskID)
	if err != nil {
		return result, err
	}
	switch task.Status {
	case domain.TaskDraft, domain.TaskCompleted, domain.TaskCancelled, domain.TaskBlocked:
		// Never schedule for a Task that has ended since; it started if
		// it has a Turn, otherwise its first message can no longer run.
		result, err = s.firstMessageStarted(ctx, taskID, result)
		if err == nil && !result.Started {
			err = ErrFirstMessageNotRunnable
		}
		return result, err
	}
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
