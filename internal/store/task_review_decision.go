package store

import (
	"context"
	"fmt"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Keep historical Tasks undecided; a completion declaration is never inferred.
func (s *Store) migrateTaskReviewDecision(ctx context.Context) error {
	var applied bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=127)`).Scan(&applied); err != nil {
		return err
	}
	if applied {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `ALTER TABLE tasks ADD COLUMN review_decision_json TEXT NOT NULL DEFAULT '{}'`); err != nil {
		return fmt.Errorf("apply schema v127 review decision: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(127,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	return tx.Commit()
}

// CompleteTaskWithReviewDecision writes the completion and its audit declaration
// in the same status update. Owner completion (nil) clears any old declaration.
// The update is guarded in the same statement by NOT EXISTS(active turn) and
// no runnable pending input in an open Round, so completion cannot race a
// scheduler creating a Turn or leave queued input stranded on a completed Task.
func (s *Store) CompleteTaskWithReviewDecision(ctx context.Context, id string, from domain.TaskStatus, at string, decision *domain.TaskReviewDecision) error {
	return s.CompleteTaskWithSource(ctx, id, from, at, decision, TaskStatusSourceDefault)
}

// CompleteTaskWithSource carries the source on the resulting status event.
func (s *Store) CompleteTaskWithSource(ctx context.Context, id string, from domain.TaskStatus, at string, decision *domain.TaskReviewDecision, source TaskStatusSource) error {
	return s.CompleteTaskWithChannel(ctx, id, from, at, decision, source, nil)
}

func (s *Store) CompleteTaskWithChannel(ctx context.Context, id string, from domain.TaskStatus, at string, decision *domain.TaskReviewDecision, source TaskStatusSource, projection *ChannelProjection) error {
	return s.updateTaskStatus(ctx, id, from, domain.TaskCompleted, at, at, decision, nil, true, source, projection)
}
