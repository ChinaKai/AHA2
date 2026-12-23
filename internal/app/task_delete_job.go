package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// TaskDeleteJobEvent tells open pages that the batch delete job moved.
const TaskDeleteJobEvent = "task_delete_job"

const (
	// One Task is one transaction; this only bounds a stuck database.
	taskDeleteTxTimeout      = 5 * time.Minute
	taskDeleteCleanupTimeout = 30 * time.Second
	// A workspace whose cleanup keeps failing (an unreachable SSH host) is
	// skipped for the rest of the job instead of timing out once per Task.
	taskDeleteCleanupGiveUp = 3
	taskDeleteBusyAttempts  = 3
	// The pause between two Tasks lets queued writes and other processes take
	// the SQLite writer. It grows with the time the last transaction held it.
	taskDeleteMinPause = 10 * time.Millisecond
	taskDeleteMaxPause = 500 * time.Millisecond
	taskDeletePublish  = 500 * time.Millisecond
)

// taskDeleteRun is the in-memory half of the running job. The counters live in
// the database, committed with each deletion.
type taskDeleteRun struct {
	jobID         string
	cancel        context.CancelFunc
	currentTaskID string
	currentCode   string
	cleanupFailed int
}

type taskDeleteWork struct {
	ownerID    string
	scope      store.TaskDeleteScope
	targets    []store.TaskDeleteTarget
	codes      map[string]string
	workspaces []domain.Workspace
}

// StartTaskDeleteJob validates the whole selection, records a job and deletes
// its Tasks in the background. The job belongs to the service: the request that
// started it may end at any time. While one job runs, another is refused and
// the running one is returned with store.ErrTaskDeleteJobRunning.
func (s *Service) StartTaskDeleteJob(ctx context.Context, ownerID string, scope store.TaskDeleteScope, targets []store.TaskDeleteTarget) (domain.TaskDeleteJob, error) {
	current, err := s.TaskDeleteJob(ctx, ownerID)
	if err == nil && current.Status == "running" {
		return current, store.ErrTaskDeleteJobRunning
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.TaskDeleteJob{}, fmt.Errorf("read task delete job: %w", err)
	}
	codes, err := s.store.CheckTaskDeleteSelection(ctx, ownerID, scope, targets)
	if err != nil {
		return domain.TaskDeleteJob{}, fmt.Errorf("check task selection: %w", err)
	}
	workspaces, err := s.store.ListWorkspaces(ctx, scope.ProjectID)
	if err != nil {
		return domain.TaskDeleteJob{}, fmt.Errorf("list workspaces: %w", err)
	}

	s.taskDeleteMu.Lock()
	defer s.taskDeleteMu.Unlock()
	if s.taskDeleteRun != nil {
		return domain.TaskDeleteJob{}, store.ErrTaskDeleteJobRunning
	}
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return domain.TaskDeleteJob{}, errors.New("service is shutting down")
	}
	runContext := s.runContext
	s.runWG.Add(1)
	s.mu.Unlock()

	now := s.now().UTC()
	job := domain.TaskDeleteJob{
		ID: domain.NewID("task_delete_job"), ProjectID: scope.ProjectID, Status: "running", Total: len(targets),
		Failures: []domain.TaskDeleteFailure{}, StartedAt: now, UpdatedAt: now,
	}
	// A disconnect from here on must not leave a row without its worker.
	createContext, cancelCreate := context.WithTimeout(context.WithoutCancel(ctx), taskDeleteTxTimeout)
	defer cancelCreate()
	if err := s.store.CreateTaskDeleteJob(createContext, ownerID, job); err != nil {
		s.runWG.Done()
		return domain.TaskDeleteJob{}, fmt.Errorf("create task delete job: %w", err)
	}
	jobContext, cancel := context.WithCancel(runContext)
	run := &taskDeleteRun{jobID: job.ID, cancel: cancel}
	s.taskDeleteRun = run
	work := taskDeleteWork{ownerID: ownerID, scope: scope, targets: append([]store.TaskDeleteTarget(nil), targets...), codes: codes, workspaces: workspaces}
	log.Printf("task batch delete: job=%s started project=%s total=%d", job.ID, scope.ProjectID, job.Total)
	go s.runTaskDeleteJob(jobContext, run, work)
	return job, nil
}

// TaskDeleteJob returns the running or not yet dismissed job, or sql.ErrNoRows.
func (s *Service) TaskDeleteJob(ctx context.Context, ownerID string) (domain.TaskDeleteJob, error) {
	job, err := s.store.LatestTaskDeleteJob(ctx, ownerID)
	if err != nil || job.Status != "running" {
		return job, err
	}
	s.taskDeleteMu.Lock()
	defer s.taskDeleteMu.Unlock()
	if run := s.taskDeleteRun; run != nil && run.jobID == job.ID {
		job.CurrentTaskID, job.CurrentCode, job.CleanupFailed = run.currentTaskID, run.currentCode, run.cleanupFailed
		return job, nil
	}
	// No worker owns this row: it finished just now, or its final write was
	// lost. It must not stay running.
	if s.taskDeleteRun == nil {
		if _, err := s.store.FailInterruptedTaskDeleteJobs(ctx); err != nil {
			return job, err
		}
	}
	return s.store.LatestTaskDeleteJob(ctx, ownerID)
}

// DismissTaskDeleteJob removes a finished job's result.
func (s *Service) DismissTaskDeleteJob(ctx context.Context, ownerID, jobID string) error {
	if err := s.store.DismissTaskDeleteJob(ctx, ownerID, jobID); err != nil {
		return err
	}
	s.publishTaskDeleteJob(jobID)
	return nil
}

func (s *Service) publishTaskDeleteJob(jobID string) {
	s.hub.Publish(jobID, domain.Event{
		ID: domain.NewID("event"), AggregateType: TaskDeleteJobEvent, AggregateID: jobID,
		Type: TaskDeleteJobEvent, OccurredAt: s.now().UTC(),
	})
}

func (s *Service) stopTaskDeleteJob() {
	s.taskDeleteMu.Lock()
	defer s.taskDeleteMu.Unlock()
	if s.taskDeleteRun != nil {
		s.taskDeleteRun.cancel()
	}
}

func (s *Service) runTaskDeleteJob(ctx context.Context, run *taskDeleteRun, work taskDeleteWork) {
	defer s.runWG.Done()
	defer run.cancel()
	reason := ""
	defer func() {
		if panicked := recover(); panicked != nil {
			log.Printf("task batch delete: job=%s panic: %v", run.jobID, panicked)
			reason = "internal"
		}
		s.finishTaskDeleteJob(run, reason)
	}()

	workspaces := make(map[string]domain.Workspace, len(work.workspaces))
	for _, item := range work.workspaces {
		workspaces[item.ID] = item
	}
	cleanupErrors := map[string]int{}
	var published time.Time
	for _, target := range work.targets {
		if ctx.Err() != nil {
			reason = "interrupted"
			return
		}
		code := work.codes[target.ID]
		s.taskDeleteMu.Lock()
		run.currentTaskID, run.currentCode = target.ID, code
		s.taskDeleteMu.Unlock()
		if time.Since(published) >= taskDeletePublish {
			published = time.Now()
			s.publishTaskDeleteJob(run.jobID)
		}

		started := time.Now()
		task, err := s.deleteTaskForJob(ctx, run.jobID, work, target)
		elapsed := time.Since(started)
		if err != nil {
			failure := taskDeleteFailure(target.ID, code, err)
			log.Printf("task batch delete: job=%s task=%s code=%s reason=%s after=%s error=%v",
				run.jobID, target.ID, code, failure.Reason, elapsed.Round(time.Millisecond), err)
			recordContext, cancel := context.WithTimeout(context.Background(), taskDeleteTxTimeout)
			err = s.store.AddTaskDeleteFailure(recordContext, run.jobID, failure)
			cancel()
			if err != nil {
				log.Printf("task batch delete: job=%s stopped, cannot record failure: %v", run.jobID, err)
				reason = "internal"
				return
			}
		} else {
			s.cleanupDeletedTask(ctx, run, task, workspaces, cleanupErrors)
		}

		select {
		case <-ctx.Done():
		case <-time.After(min(max(elapsed/2, taskDeleteMinPause), taskDeleteMaxPause)):
		}
	}
}

func (s *Service) deleteTaskForJob(ctx context.Context, jobID string, work taskDeleteWork, target store.TaskDeleteTarget) (domain.Task, error) {
	for attempt := 1; ; attempt++ {
		// Shutdown stops the job between Tasks, not inside a transaction.
		txContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskDeleteTxTimeout)
		task, err := s.store.DeleteTaskForJob(txContext, work.ownerID, jobID, work.scope, target)
		cancel()
		if err == nil || attempt >= taskDeleteBusyAttempts || !store.IsSQLiteBusy(err) || ctx.Err() != nil {
			return task, err
		}
		time.Sleep(taskDeleteMaxPause)
	}
}

func taskDeleteFailure(taskID, code string, err error) domain.TaskDeleteFailure {
	failure := domain.TaskDeleteFailure{TaskID: taskID, Code: code, Reason: "error", Message: err.Error()}
	switch {
	case errors.Is(err, store.ErrTaskDeleteConflict), errors.Is(err, store.ErrActiveTurn):
		failure.Reason = "changed"
	case store.IsSQLiteBusy(err), errors.Is(err, context.DeadlineExceeded):
		failure.Reason = "busy"
	}
	if message := []rune(failure.Message); len(message) > 300 {
		failure.Message = string(message[:300])
	}
	return failure
}

// cleanupDeletedTask removes the host scratch directory of a Task whose rows
// are already gone. A failure does not undo the deletion; it is counted.
func (s *Service) cleanupDeletedTask(ctx context.Context, run *taskDeleteRun, task domain.Task, workspaces map[string]domain.Workspace, failures map[string]int) {
	var err error
	workspace, ok := workspaces[task.WorkspaceID]
	switch {
	case !ok:
		err = fmt.Errorf("workspace %s is not loaded", task.WorkspaceID)
	case failures[task.WorkspaceID] >= taskDeleteCleanupGiveUp:
		err = errors.New("skipped after repeated cleanup failures in this workspace")
	default:
		cleanupContext, cancel := context.WithTimeout(ctx, taskDeleteCleanupTimeout)
		err = s.CleanupTaskScratchIn(cleanupContext, workspace, task)
		cancel()
		if err != nil {
			failures[task.WorkspaceID]++
		} else {
			failures[task.WorkspaceID] = 0
		}
	}
	if err == nil {
		return
	}
	log.Printf("task batch delete: job=%s cleanup task scratch task=%s workspace=%s: %v", run.jobID, task.ID, task.WorkspaceID, err)
	s.taskDeleteMu.Lock()
	run.cleanupFailed++
	s.taskDeleteMu.Unlock()
}

func (s *Service) finishTaskDeleteJob(run *taskDeleteRun, reason string) {
	s.taskDeleteMu.Lock()
	cleanupFailed := run.cleanupFailed
	s.taskDeleteMu.Unlock()
	var err error
	for attempt := 1; attempt <= taskDeleteBusyAttempts; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), terminalWriteTimeout)
		err = s.store.FinishTaskDeleteJob(ctx, run.jobID, reason, cleanupFailed)
		cancel()
		if err == nil {
			break
		}
		log.Printf("task batch delete: job=%s cannot record the result (attempt %d): %v", run.jobID, attempt, err)
	}
	s.taskDeleteMu.Lock()
	s.taskDeleteRun = nil
	s.taskDeleteMu.Unlock()
	log.Printf("task batch delete: job=%s finished reason=%q cleanup_failed=%d", run.jobID, reason, cleanupFailed)
	s.publishTaskDeleteJob(run.jobID)
}
