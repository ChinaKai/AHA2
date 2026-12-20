package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// A watch can change before its first inspection or while the item is absent.
// Keep one lower bound per key, independent of the lifetime of the item row.
func (s *Store) migratePetWorkEvents(ctx context.Context) error {
	var applied bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=198)").Scan(&applied); err != nil || applied {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS pet_work_events(
			item_key TEXT PRIMARY KEY,
			event_seq INTEGER NOT NULL
		);
		INSERT OR IGNORE INTO schema_migrations(version,applied_at) VALUES(198,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}

func recordPetWorkEventTx(ctx context.Context, tx *sql.Tx, key string, seq int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO pet_work_events(item_key,event_seq) VALUES(?,?)
		ON CONFLICT(item_key) DO UPDATE SET event_seq=excluded.event_seq
		WHERE excluded.event_seq>pet_work_events.event_seq`, key, seq)
	return err
}

// PetTaskEvent carries the origin of a watched transition across commit.
// For round settlement Turn is the Main Turn that determined the outcome.
type PetTaskEvent struct {
	Task          domain.Task
	Turn          domain.Turn
	Seq           int64
	StatusRoundID string
}

func (change TaskStatusChange) mayNotifyPet() bool {
	if change.TaskID == domain.PetTaskID || change.Source == TaskStatusSourcePetControl {
		return false
	}
	switch change.To {
	case domain.TaskCompleted, domain.TaskFailed, domain.TaskBlocked, domain.TaskWaitingUser, domain.TaskCancelled:
		return true
	}
	return false
}

// Commit the status, watch deduplication marker and event boundary together.
// An inspection allocated before this transaction might see either state.
// No observation numbered after the event may see the pre-commit state.
func (s *Store) writeTaskStatus(ctx context.Context, change *TaskStatusChange, watched, lifecycle bool, projection *ChannelProjection, query string, args ...any) (sql.Result, error) {
	// Use the allocator-before-connection order of NextPetWorkSeq, including
	// on a single-connection in-memory store during initial seeding.
	s.petWorkSeq.mu.Lock()
	defer s.petWorkSeq.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return result, nil
	}
	if lifecycle {
		if err := recordMemoryBoundaryTx(ctx, tx, change); err != nil {
			return nil, err
		}
	}
	if watched {
		if err := s.recordWatchedStatusTx(ctx, tx, change, nil); err != nil {
			return nil, err
		}
	}
	if err := stageChannelTx(ctx, tx, change.TaskID, projection); err != nil {
		return nil, err
	}
	return result, tx.Commit()
}

// Caller owns the writer transaction and sequence lock through commit.
func (s *Store) recordWatchedStatusTx(ctx context.Context, tx *sql.Tx, change *TaskStatusChange, origin *domain.Turn) error {
	watch, err := scanPetTaskWatch(tx.QueryRowContext(ctx, `SELECT `+petTaskWatchColumns+` FROM pet_task_watches WHERE task_id=?`, change.TaskID))
	if errors.Is(err, sql.ErrNoRows) || err == nil && watch.IsIgnored() {
		return nil
	}
	if err != nil {
		return err
	}
	event := &PetTaskEvent{}
	if origin != nil {
		event.Turn = *origin
	} else if event.Turn, err = latestPetMainTurnTx(ctx, tx, change.TaskID); err != nil {
		return err
	}
	// A silent completion by the pet can leave the same watch and
	// Turn ID in place. Reopening it is still a new change.
	if change.From != domain.TaskCompleted && watch.LastNotifiedStatus == string(change.To) && watch.LastNotifiedTurnID == event.Turn.ID {
		return nil
	}
	if event.Task, err = scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id=?`, change.TaskID)); err != nil {
		return err
	}
	if err := markPetTaskWatchNotified(ctx, tx, change.TaskID, string(change.To), event.Turn.ID, change.At); err != nil {
		return err
	}
	if event.Seq, err = s.petWorkSeq.nextLocked(ctx, tx); err != nil {
		return err
	}
	if err := recordPetWorkEventTx(ctx, tx, "task:"+change.TaskID, event.Seq); err != nil {
		return err
	}
	change.PetEvent = event
	return nil
}

func latestPetMainTurnTx(ctx context.Context, tx *sql.Tx, id string) (domain.Turn, error) {
	turn, err := scanTurn(tx.QueryRowContext(ctx, `SELECT `+turnColumns+` FROM turns WHERE task_id=? AND agent_id='main' ORDER BY sequence DESC LIMIT 1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Turn{}, nil
	}
	return turn, err
}

// PetTaskSnapshot reads Task, Main Turn and last watched transition from a
// single WAL snapshot. A note cannot bind a later Turn to an earlier Task.
func (s *Store) PetTaskSnapshot(ctx context.Context, id string) (PetTaskEvent, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return PetTaskEvent{}, err
	}
	defer tx.Rollback()
	var event PetTaskEvent
	if event.Task, err = scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id=?`, id)); err != nil {
		return event, err
	}
	if event.Turn, err = latestPetMainTurnTx(ctx, tx, id); err != nil {
		return event, err
	}
	err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT event_seq FROM pet_work_events WHERE item_key=?),0)`, "task:"+id).Scan(&event.Seq)
	return event, err
}

// ProjectPetWorkEvent updates the cached boundary immediately. The event is
// already durable. On failure, reads still apply it and the next upsert
// repairs the cache.
func (s *Store) ProjectPetWorkEvent(ctx context.Context, key string, after int64, at time.Time) error {
	return startPetWorkOccurrenceTx(ctx, s.db, key, "", after, at)
}

// Matches compares the event and the Task/Turn fields used in the note.
func (e PetTaskEvent) Matches(other PetTaskEvent) bool {
	return e.Seq == other.Seq && e.Task.ID == other.Task.ID && e.Task.Status == other.Task.Status && e.Task.Title == other.Task.Title && e.Task.Code == other.Task.Code && e.Task.UpdatedAt.Equal(other.Task.UpdatedAt) &&
		e.Turn.ID == other.Turn.ID && e.Turn.Status == other.Turn.Status && e.Turn.Error == other.Turn.Error && e.Turn.Result == other.Turn.Result
}
