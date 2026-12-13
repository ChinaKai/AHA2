package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// A created Task answers what happened to its first Turn in start_state, and
// start_message says it in words, so the page reports exactly that and never
// reads "started" from a 2xx status or a status other than draft:
//
//	draft          created by hand, not started (start_mode manual)
//	started        its first Turn exists
//	preparing      its workspace is still being prepared; nothing was sent
//	start_failed   it did not start (preparation failed, the Task ended, or
//	               its queued first message could not be scheduled)
//	start_unknown  whether it started could not be read
//
// A guide create in any state but started keeps a way back: retrying the
// same operation, or POST /api/v1/tasks/{id}/onboarding-start, starts or
// resumes the one first message.
const (
	taskStartDraft     = "draft"
	taskStarted        = "started"
	taskStartPreparing = "preparing"
	taskStartFailed    = "start_failed"
	taskStartUnknown   = "start_unknown"
)

const guideTaskStartPoll = 100 * time.Millisecond

// setTaskStart writes the start fields of a created Task's answer.
func setTaskStart(body map[string]any, state string, turn domain.Turn, startErr error) {
	body["start_state"] = state
	body["started"] = state == taskStarted
	if turn.ID != "" {
		body["turn"] = turn
	}
	message := map[string]string{
		taskStartDraft:     "任务草稿已创建，可先完成配置",
		taskStarted:        "任务已创建并启动",
		taskStartPreparing: "任务已创建，工作区还在准备，首轮还没开始；稍后可重新核实",
		taskStartFailed:    "任务已创建，但首轮未能启动",
		taskStartUnknown:   "任务已创建，首轮是否已启动暂时无法确认",
	}[state]
	if startErr != nil {
		body["start_error"] = startErr.Error()
		message += "：" + startErr.Error()
	}
	body["start_message"] = message
}

// startGuideTask starts (or resumes) a guide Task's first message once its
// workspace is prepared, waiting a bounded time while another attempt (this
// or another process) is still preparing it. It writes the start fields and
// returns the HTTP status for a replay: 202 while still preparing.
func (s *Server) startGuideTask(ctx context.Context, body map[string]any, task domain.Task) int {
	if task.Status == domain.TaskDraft {
		setTaskStart(body, taskStartDraft, domain.Turn{}, nil)
		return http.StatusOK
	}
	wait := s.onboardingCreates.wait
	if wait <= 0 {
		wait = onboardingCreateWait
	}
	deadline := time.Now().Add(wait)
	for {
		start, err := s.app.StartTaskFirstMessage(ctx, task.ID, task.OriginalRequest)
		switch {
		case err == nil && start.Started:
			setTaskStart(body, taskStarted, start.Turn, nil)
			return http.StatusOK
		case err == nil:
			// Queued, but no Turn came of it (and none exists).
			setTaskStart(body, taskStartUnknown, domain.Turn{}, nil)
			return http.StatusOK
		case errors.Is(err, app.ErrTaskPreparing):
			if remaining := time.Until(deadline); remaining > 0 {
				timer := time.NewTimer(min(guideTaskStartPoll, remaining))
				select {
				case <-timer.C:
					continue
				case <-ctx.Done():
					timer.Stop()
				}
			}
			setTaskStart(body, taskStartPreparing, domain.Turn{}, nil)
			return http.StatusAccepted
		case errors.Is(err, app.ErrFirstMessageUnknown):
			// Its Turns could not be read: it may well have started.
			setTaskStart(body, taskStartUnknown, domain.Turn{}, err)
			return http.StatusOK
		case errors.Is(err, app.ErrFirstMessageNotRunnable) || start.MessageID != "" || errors.Is(err, store.ErrTaskNotRunnable):
			// Definitely not started: the Task cannot run, or its queued
			// message could not be scheduled (a retry resumes it).
			setTaskStart(body, taskStartFailed, domain.Turn{}, err)
			return http.StatusOK
		default:
			setTaskStart(body, taskStartUnknown, domain.Turn{}, err)
			return http.StatusOK
		}
	}
}
