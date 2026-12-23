package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

var ErrTaskDeleteJobRunning = errors.New("a task deletion job is already running")

// maxTaskDeleteFailures bounds the details kept on a job; Failed still counts
// every Task.
const maxTaskDeleteFailures = 50

// CreateTaskDeleteJob stores a new running job and drops older finished ones.
// Only one job runs at a time.
func (s *Store) CreateTaskDeleteJob(ctx context.Context, ownerID string, job domain.TaskDeleteJob) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var running bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_delete_jobs WHERE status='running')`).Scan(&running); err != nil {
		return err
	}
	if running {
		return ErrTaskDeleteJobRunning
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_delete_jobs`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_delete_jobs(id,owner_id,project_id,status,total,started_at,updated_at)
		VALUES(?,?,?,'running',?,?,?)`, job.ID, ownerID, job.ProjectID, job.Total, timeString(job.StartedAt), timeString(job.UpdatedAt)); err != nil {
		return err
	}
	return tx.Commit()
}

func updateRunningTaskDeleteJob(ctx context.Context, tx *sql.Tx, set, jobID string, args ...any) error {
	result, err := tx.ExecContext(ctx, `UPDATE task_delete_jobs SET `+set+` WHERE id=? AND status='running'`, append(args, jobID)...)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("task delete job %s is no longer running: %w", jobID, errors.Join(err, sql.ErrNoRows))
	}
	return nil
}

// AddTaskDeleteFailure counts one kept Task and records why.
func (s *Store) AddTaskDeleteFailure(ctx context.Context, jobID string, failure domain.TaskDeleteFailure) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT failures_json FROM task_delete_jobs WHERE id=?`, jobID).Scan(&raw); err != nil {
		return err
	}
	var failures []domain.TaskDeleteFailure
	if err := json.Unmarshal([]byte(raw), &failures); err != nil {
		return err
	}
	if len(failures) < maxTaskDeleteFailures {
		failures = append(failures, failure)
	}
	if err := updateRunningTaskDeleteJob(ctx, tx, `failed=failed+1,failures_json=?,updated_at=?`, jobID,
		encodeJSON(failures), timeString(time.Now().UTC())); err != nil {
		return err
	}
	return tx.Commit()
}

// FinishTaskDeleteJob moves a running job to its final state. reason is empty
// when every Task was attempted. A job with no deletion at all is failed.
func (s *Store) FinishTaskDeleteJob(ctx context.Context, jobID, reason string, cleanupFailed int) error {
	now := timeString(time.Now().UTC())
	_, err := s.db.ExecContext(ctx, `UPDATE task_delete_jobs
		SET status=CASE WHEN ?<>'' OR (deleted=0 AND failed>0) THEN 'failed' ELSE 'completed' END,
			error=?,cleanup_failed=?,updated_at=?,finished_at=?
		WHERE id=? AND status='running'`, reason, reason, cleanupFailed, now, now, jobID)
	return err
}

// FailInterruptedTaskDeleteJobs closes jobs whose process stopped. Tasks
// already deleted stay deleted and counted; the rest were not touched.
func (s *Store) FailInterruptedTaskDeleteJobs(ctx context.Context) (int, error) {
	now := timeString(time.Now().UTC())
	result, err := s.db.ExecContext(ctx, `UPDATE task_delete_jobs SET status='failed',error='interrupted',updated_at=?,finished_at=?
		WHERE status='running'`, now, now)
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	return int(n), err
}

// LatestTaskDeleteJob returns the Owner's running or not yet dismissed job, or
// sql.ErrNoRows.
func (s *Store) LatestTaskDeleteJob(ctx context.Context, ownerID string) (domain.TaskDeleteJob, error) {
	var job domain.TaskDeleteJob
	var failures, started, updated, finished string
	err := s.db.QueryRowContext(ctx, `SELECT id,project_id,status,total,deleted,failed,cleanup_failed,error,failures_json,started_at,updated_at,finished_at
		FROM task_delete_jobs WHERE owner_id=? ORDER BY started_at DESC LIMIT 1`, ownerID).Scan(&job.ID, &job.ProjectID, &job.Status,
		&job.Total, &job.Deleted, &job.Failed, &job.CleanupFailed, &job.Error, &failures, &started, &updated, &finished)
	if err != nil {
		return job, err
	}
	if err := json.Unmarshal([]byte(failures), &job.Failures); err != nil {
		return job, err
	}
	job.StartedAt, job.UpdatedAt, job.FinishedAt = parseTime(started), parseTime(updated), parseTime(finished)
	return job, nil
}

// DismissTaskDeleteJob forgets a finished job. Dismissing a job that is already
// gone succeeds; a running job cannot be dismissed.
func (s *Store) DismissTaskDeleteJob(ctx context.Context, ownerID, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM task_delete_jobs WHERE id=? AND owner_id=? AND status<>'running'`, id, ownerID); err != nil {
		return err
	}
	var running bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_delete_jobs WHERE id=? AND owner_id=?)`, id, ownerID).Scan(&running); err != nil {
		return err
	}
	if running {
		return ErrTaskDeleteJobRunning
	}
	return nil
}
