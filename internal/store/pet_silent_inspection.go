package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const (
	// This stream shares the conversation sequence allocator, but belongs
	// only to the owner view. Agent history and unread counts use "main".
	petInspectionStream      = domain.ConversationKindPetSilentInspection
	PetSilentInspectionEvent = "pet_silent_inspection"
)

func (s *Store) migratePetWakeMode(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=170)`).Scan(&applied); err != nil || applied {
		return err
	}
	columns, err := tableColumnsTx(ctx, tx, "owner_assistants")
	if err != nil {
		return err
	}
	if !columns["pet_wake_mode"] {
		if _, err := tx.ExecContext(ctx, `
			ALTER TABLE owner_assistants ADD COLUMN pet_wake_mode TEXT NOT NULL DEFAULT 'auto'
				CHECK(pet_wake_mode IN ('auto','scheduled'))`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_pet_silent_inspection_at ON events(rtrim(occurred_at,'Z'))
			WHERE type='pet_silent_inspection';
		INSERT INTO schema_migrations(version,applied_at) VALUES(170,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}

// PetSilentInspection holds just the snapshot fields shown on the owner card.
type PetSilentInspection struct {
	Health               string `json:"health"`
	TasksTotal           int    `json:"tasks_total"`
	ChannelsTotal        int    `json:"channels_total"`
	DegradedChannelCount int    `json:"degraded_channel_count"`
	Version              string `json:"version,omitempty"`
}

type petInspectionCard struct {
	PetSilentInspection
	StartedAt     time.Time `json:"started_at"`
	LastCheckedAt time.Time `json:"last_checked_at"`
	SkipCount     int       `json:"skip_count"`
	TurnSequence  int       `json:"turn_sequence"`
}

// RecordPetSilentInspection merges a check only when the timeline and the
// latest Turn still match the previous check. The event commits with the card
// so each recorded check can be replayed and counted in an exact time window.
// A zero event means a concurrent poll already recorded the check.
func (s *Store) RecordPetSilentInspection(ctx context.Context, taskID string, now time.Time, dedupe time.Duration, snapshot PetSilentInspection, noopTurnID string) (domain.Event, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Event{}, err
	}
	defer tx.Rollback()

	var busy bool
	var lastTurn int
	var lastConversation int64
	err = tx.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM turns WHERE task_id=? AND status IN ('queued','preparing','starting','running','waiting'))
			OR EXISTS(SELECT 1 FROM agent_inbox WHERE task_id=? AND status='pending'),
		COALESCE((SELECT MAX(sequence) FROM turns WHERE task_id=?),0),
		COALESCE((SELECT MAX(sequence) FROM conversation_items WHERE task_id=? AND stream_agent_id='main'),0)`,
		taskID, taskID, taskID, taskID).Scan(&busy, &lastTurn, &lastConversation)
	if err != nil {
		return domain.Event{}, err
	}
	if busy {
		return domain.Event{}, ErrActiveTurn
	}
	// An owner message or a new wake can win after the caller's preflight.
	if noopTurnID != "" {
		wake, err := latestPetWorkWake(ctx, tx, taskID)
		if err != nil {
			return domain.Event{}, err
		}
		if wake.TurnID != noopTurnID {
			return domain.Event{}, ErrActiveTurn
		}
	}
	var sequence int64
	var id, data string
	err = tx.QueryRowContext(ctx, `SELECT sequence,id,payload_json FROM conversation_items
		WHERE task_id=? AND stream_agent_id=? ORDER BY sequence DESC LIMIT 1`, taskID, petInspectionStream).Scan(&sequence, &id, &data)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.Event{}, err
	}
	var previous petInspectionCard
	if err == nil {
		if err = json.Unmarshal([]byte(data), &previous); err != nil {
			return domain.Event{}, err
		}
		if now.Sub(previous.LastCheckedAt) < dedupe {
			return domain.Event{}, nil
		}
	}
	card := petInspectionCard{
		PetSilentInspection: snapshot, StartedAt: now, LastCheckedAt: now, SkipCount: 1, TurnSequence: lastTurn,
	}
	if sequence > lastConversation && previous.TurnSequence == lastTurn {
		card.StartedAt = previous.StartedAt
		card.SkipCount += previous.SkipCount
		if _, err := tx.ExecContext(ctx, `UPDATE conversation_items SET payload_json=? WHERE sequence=?`, encodeJSON(card), sequence); err != nil {
			return domain.Event{}, err
		}
	} else {
		id = domain.NewID("pet_inspection")
		payload := decodeJSON(encodeJSON(card), map[string]any{})
		if _, err := insertConversationItem(ctx, tx, domain.ConversationItem{
			ID: id, TaskID: taskID, StreamAgentID: petInspectionStream,
			Category: "chat", Kind: domain.ConversationKindPetSilentInspection, Payload: payload, CreatedAt: now,
		}); err != nil {
			return domain.Event{}, err
		}
	}
	event := domain.Event{
		ID: domain.NewID("event"), AggregateType: "task", AggregateID: taskID,
		Type: PetSilentInspectionEvent, Data: map[string]any{"conversation_item_id": id}, OccurredAt: now,
	}
	event.Sequence, err = appendEvent(ctx, tx, event)
	if err != nil {
		return domain.Event{}, err
	}
	return event, tx.Commit()
}

const petSilentInspectionCountFilter = `
	AND rtrim(occurred_at,'Z')>=rtrim(?,'Z') AND rtrim(occurred_at,'Z')<rtrim(?,'Z')`

// Pin the partial index so a database without statistics cannot choose the
// much larger aggregate history. In the fallback, unary + excludes the
// aggregate filters from index selection so SQLite can use the v170 index.
const (
	petSilentInspectionCountQuery = `SELECT COUNT(*) FROM events INDEXED BY idx_pet_silent_inspection_task_at
		WHERE type='pet_silent_inspection' AND aggregate_type='task' AND aggregate_id=?` + petSilentInspectionCountFilter
	petSilentInspectionCountFallback = `SELECT COUNT(*) FROM events
		WHERE type='pet_silent_inspection' AND +aggregate_type='task' AND +aggregate_id=?` + petSilentInspectionCountFilter
)

func (s *Store) CountPetSilentInspections(ctx context.Context, taskID string, from, to time.Time) (int, error) {
	args := []any{taskID, timeString(from), timeString(to)}
	var count int
	err := s.db.QueryRowContext(ctx, petSilentInspectionCountQuery, args...).Scan(&count)
	if isMissingIndexError(err) {
		err = s.db.QueryRowContext(ctx, petSilentInspectionCountFallback, args...).Scan(&count)
	}
	return count, err
}
