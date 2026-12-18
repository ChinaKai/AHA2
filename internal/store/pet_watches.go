package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const petTaskWatchColumns = `task_id,reason,created_at,updated_at,last_status,last_turn_id,last_notified_status,last_notified_turn_id,ignored_at`

func scanPetTaskWatch(scanner interface{ Scan(...any) error }) (domain.PetTaskWatch, error) {
	var item domain.PetTaskWatch
	var created, updated, ignoredAt string
	err := scanner.Scan(
		&item.TaskID, &item.Reason, &created, &updated, &item.LastStatus, &item.LastTurnID,
		&item.LastNotifiedStatus, &item.LastNotifiedTurnID, &ignoredAt,
	)
	item.CreatedAt, item.UpdatedAt = parseTime(created), parseTime(updated)
	if ignoredAt != "" {
		item.Ignored = true
		item.IgnoredAt = parseTime(ignoredAt)
	}
	return item, err
}

// UpsertPetTaskWatch creates or updates a real follow. Ignored rows are never
// overwritten: the conditional update closes the check-then-upsert race where a
// concurrent ignore could otherwise be turned into a follow (or vice versa).
// An Owner follow (reason "manual") keeps its reason when the pet later
// starts, messages or follows the same Task, so the follow source the pet
// reads back stays the Owner's.
func (s *Store) UpsertPetTaskWatch(ctx context.Context, taskID, reason string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO pet_task_watches(task_id,reason,created_at,updated_at)
		VALUES(?,?,?,?)
		ON CONFLICT(task_id) DO UPDATE SET
			reason=CASE WHEN pet_task_watches.reason=? THEN pet_task_watches.reason ELSE excluded.reason END,
			updated_at=excluded.updated_at
		WHERE pet_task_watches.ignored_at='' AND pet_task_watches.reason<>?`,
		taskID, reason, timeString(at), timeString(at), domain.PetWatchOwnerReason, domain.PetWatchIgnoredReason)
	return err
}

// FollowIgnoredPetTaskWatch applies an explicit Owner action to the ignore
// the caller observed. A newer ignore or cancellation invalidates that read.
func (s *Store) FollowIgnoredPetTaskWatch(ctx context.Context, taskID string, observedAt, now time.Time) (bool, error) {
	result, err := s.db.ExecContext(ctx, `
		UPDATE pet_task_watches
		SET reason='manual', ignored_at='', updated_at=?, last_notified_status='', last_notified_turn_id=''
		WHERE task_id=? AND updated_at=? AND (ignored_at<>'' OR reason=?)`,
		timeString(now), taskID, timeString(observedAt), domain.PetWatchIgnoredReason)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count != 0, err
}

func (s *Store) PetTaskWatch(ctx context.Context, taskID string) (domain.PetTaskWatch, error) {
	return scanPetTaskWatch(s.db.QueryRowContext(ctx,
		`SELECT `+petTaskWatchColumns+` FROM pet_task_watches WHERE task_id=?`, taskID))
}

func (s *Store) PetTaskWatches(ctx context.Context) ([]domain.PetTaskWatch, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+petTaskWatchColumns+` FROM pet_task_watches ORDER BY updated_at DESC,task_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.PetTaskWatch{}
	for rows.Next() {
		item, err := scanPetTaskWatch(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// A change of follow and cancellation of its already prepared notes are
// one decision. Restoring the follow cannot revive the old delivery.
func (s *Store) cancelFollow(ctx context.Context, taskID, query string, args ...any) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	if err := cancelRoundNotesTx(ctx, tx, &taskID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) DeletePetTaskWatch(ctx context.Context, taskID string) error {
	_, err := s.cancelFollow(ctx, taskID, `DELETE FROM pet_task_watches WHERE task_id=?`, taskID)
	return err
}

// IgnorePetTaskWatch replaces the follow source atomically with an ignore.
func (s *Store) IgnorePetTaskWatch(ctx context.Context, taskID, reason string, at time.Time) error {
	_, err := s.cancelFollow(ctx, taskID, `
		INSERT INTO pet_task_watches(task_id,reason,created_at,updated_at,ignored_at)
		VALUES(?,?,?,?,?)
		ON CONFLICT(task_id) DO UPDATE SET reason=excluded.reason,ignored_at=excluded.ignored_at,updated_at=excluded.updated_at`,
		taskID, reason, timeString(at), timeString(at), timeString(at))
	return err
}

// CancelPetTaskWatchIgnore deletes both legacy and new ignore rows. A newer
// follow, including one from another request, cannot match this predicate.
func (s *Store) CancelPetTaskWatchIgnore(ctx context.Context, taskID string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `
		DELETE FROM pet_task_watches WHERE task_id=? AND (ignored_at<>'' OR reason=?)`,
		taskID, domain.PetWatchIgnoredReason)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count != 0, err
}

// RemovePetTaskFollow leaves an ignore intact even when the unfollow request
// was sent before the ignore or from an old view of the watch list.
func (s *Store) RemovePetTaskFollow(ctx context.Context, taskID string) (bool, error) {
	return s.cancelFollow(ctx, taskID, `
		DELETE FROM pet_task_watches WHERE task_id=? AND ignored_at='' AND reason<>?`,
		taskID, domain.PetWatchIgnoredReason)
}

// A terminal callback can outlive an unfollow, reopen and new follow.
// The event sequence identifies this transition even when the Task later
// returns to the same status and Turn. Never cancel another Round's notes
// as a side effect of automatic cleanup.
const finalWatchCondition = `task_id=?1 AND ignored_at='' AND reason<>?2
	AND EXISTS(SELECT 1 FROM tasks WHERE id=?1 AND status=?3)
	AND COALESCE((SELECT event_seq FROM pet_work_events WHERE item_key='task:'||?1),0)=?5
	AND ((?5>0 AND last_notified_status=?3 AND last_notified_turn_id=?4)
	  OR (?5=0 AND last_notified_status='' AND last_notified_turn_id=''))`

func (s *Store) CurrentFinalWatch(ctx context.Context, taskID string, status domain.TaskStatus, turnID string, seq int64) (bool, error) {
	var current bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pet_task_watches WHERE `+finalWatchCondition+`)`, taskID, domain.PetWatchIgnoredReason, status, turnID, seq).Scan(&current)
	return current, err
}

func (s *Store) RemoveFinalWatch(ctx context.Context, taskID string, status domain.TaskStatus, turnID string, seq int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM pet_task_watches WHERE `+finalWatchCondition, taskID, domain.PetWatchIgnoredReason, status, turnID, seq)
	return err
}

func (s *Store) MarkPetTaskWatchNotified(ctx context.Context, taskID, status, turnID string, at time.Time) error {
	return markPetTaskWatchNotified(ctx, s.db, taskID, status, turnID, at)
}

func markPetTaskWatchNotified(ctx context.Context, db petWorkItemExecer, taskID, status, turnID string, at time.Time) error {
	result, err := db.ExecContext(ctx, `
		UPDATE pet_task_watches
		SET last_status=?,last_turn_id=?,last_notified_status=?,last_notified_turn_id=?,updated_at=?
		WHERE task_id=? AND ignored_at='' AND reason<>?`,
		status, turnID, status, turnID, timeString(at), taskID, domain.PetWatchIgnoredReason)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return sql.ErrNoRows
	}
	return nil
}
