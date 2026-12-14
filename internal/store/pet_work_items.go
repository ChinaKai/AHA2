package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// The pet's autonomous inspection is scheduled per work item. pet_work_items
// keeps, for each stable item key, the version last observed, the version a
// successful wake confirmed, how it was handled and when to look again.
// pet_work_wakes is the snapshot a wake carried; it is written in the same
// transaction as the inbox row, so a wake is never confirmed for a version it
// did not show. pet_task_handbacks records the Tasks whose follow-up the pet
// handed back: they keep their creator and watch, but stop producing items.
const (
	PetWorkWakeQueued       = "queued"
	PetWorkWakeAcknowledged = "acknowledged"
	PetWorkWakeFailed       = "failed"
	PetWorkWakeMixed        = "mixed"
	PetWorkWakeDropped      = "dropped"

	PetWorkDispositionSeen     = "seen"
	PetWorkDispositionActed    = "acted"
	PetWorkDispositionDeferred = "deferred"

	petWorkRetryBase = 5 * time.Minute
	petWorkRetryMax  = time.Hour

	PetTaskHandedBackEvent = "task_handed_back"
	PetTaskReclaimedEvent  = "task_reclaimed"
)

func (s *Store) migratePetWorkItems(ctx context.Context) error {
	var applied bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=196)`).Scan(&applied); err != nil || applied {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS pet_work_items(
			item_key TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			subject_id TEXT NOT NULL DEFAULT '',
			label TEXT NOT NULL DEFAULT '',
			reasons TEXT NOT NULL DEFAULT '',
			fingerprint TEXT NOT NULL,
			first_seen_at TEXT NOT NULL,
			last_seen_at TEXT NOT NULL,
			absent_since TEXT NOT NULL DEFAULT '',
			handled_fingerprint TEXT NOT NULL DEFAULT '',
			handled_at TEXT NOT NULL DEFAULT '',
			handled_turn_id TEXT NOT NULL DEFAULT '',
			disposition TEXT NOT NULL DEFAULT '',
			next_check_at TEXT NOT NULL DEFAULT '',
			next_check_source TEXT NOT NULL DEFAULT '',
			next_check_set_at TEXT NOT NULL DEFAULT '',
			failures INTEGER NOT NULL DEFAULT 0,
			retry_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS pet_work_wakes(
			inbox_id TEXT PRIMARY KEY,
			task_id TEXT NOT NULL,
			wake_kind TEXT NOT NULL,
			items_json TEXT NOT NULL DEFAULT '[]',
			status TEXT NOT NULL DEFAULT 'queued'
				CHECK(status IN ('queued','acknowledged','failed','mixed','dropped')),
			turn_id TEXT NOT NULL DEFAULT '',
			actions INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			resolved_at TEXT NOT NULL DEFAULT ''
		);
		CREATE INDEX IF NOT EXISTS idx_pet_work_wakes_queued ON pet_work_wakes(task_id, created_at) WHERE status='queued';
		CREATE INDEX IF NOT EXISTS idx_pet_work_wakes_created ON pet_work_wakes(rtrim(created_at,'Z'));
		CREATE INDEX IF NOT EXISTS idx_pet_work_wakes_turn ON pet_work_wakes(turn_id) WHERE turn_id<>'';
		CREATE TABLE IF NOT EXISTS pet_task_handbacks(
			task_id TEXT PRIMARY KEY,
			actor TEXT NOT NULL,
			note TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		);`); err != nil {
		return err
	}
	if err := migrateUnwatchedPetTasksTx(ctx, tx, time.Now().UTC()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version,applied_at) VALUES(196,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	return tx.Commit()
}

// petMigrationHandbackNote marks rows written by the one-time upgrade, so the
// Owner can tell them from a hand-back the pet or the Owner chose later.
const petMigrationHandbackNote = "unwatched_before_handback"

// migrateUnwatchedPetTasksTx runs once with v196. Before hand-backs existed,
// the only way the pet could let go of a Task it created was to unwatch it,
// and the inspection kept nudging such a Task anyway. Exactly those Tasks are
// handed back: created or taken over by the pet, still open, and with no watch
// row at all. A followed or ignored Task, a Task the pet did not create and
// every terminal Task are left as they are. Each row also gets a pet event, so
// the Owner can see and undo the migration per Task.
func migrateUnwatchedPetTasksTx(ctx context.Context, tx *sql.Tx, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT t.id FROM tasks t
		WHERE t.id<>? AND t.status NOT IN ('completed','cancelled')
		  AND t.id IN (SELECT detail FROM pet_events WHERE detail<>'' AND (kind='task_created' OR (kind='task_takeover' AND actor='pet')))
		  AND NOT EXISTS (SELECT 1 FROM pet_task_watches w WHERE w.task_id=t.id)
		  AND NOT EXISTS (SELECT 1 FROM pet_task_handbacks h WHERE h.task_id=t.id)
		ORDER BY t.id`, domain.PetTaskID)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := handBackPetTaskTx(ctx, tx, id, "aha", petMigrationHandbackNote, now); err != nil {
			return err
		}
	}
	return nil
}

// PetWorkObservation is one item the inspection sees now.
type PetWorkObservation struct {
	Key, Kind, Subject, Label, Reasons, Fingerprint string
}

// PetWorkItem is the persisted state of one item.
type PetWorkItem struct {
	Key, Kind, Subject, Label, Reasons, Fingerprint string
	FirstSeenAt, LastSeenAt, AbsentSince            time.Time
	HandledFingerprint                              string
	HandledAt                                       time.Time
	HandledTurnID, Disposition                      string
	NextCheckAt                                     time.Time
	NextCheckSource                                 string
	NextCheckSetAt                                  time.Time
	Failures                                        int
	RetryAt                                         time.Time
}

const petWorkItemColumns = `item_key,kind,subject_id,label,reasons,fingerprint,first_seen_at,last_seen_at,absent_since,
	handled_fingerprint,handled_at,handled_turn_id,disposition,next_check_at,next_check_source,next_check_set_at,failures,retry_at`

func scanPetWorkItem(scanner interface{ Scan(...any) error }) (PetWorkItem, error) {
	var item PetWorkItem
	var first, last, absent, handled, next, nextSet, retry string
	err := scanner.Scan(&item.Key, &item.Kind, &item.Subject, &item.Label, &item.Reasons, &item.Fingerprint,
		&first, &last, &absent, &item.HandledFingerprint, &handled, &item.HandledTurnID, &item.Disposition,
		&next, &item.NextCheckSource, &nextSet, &item.Failures, &retry)
	item.FirstSeenAt, item.LastSeenAt, item.AbsentSince = parseTime(first), parseTime(last), parseTime(absent)
	item.HandledAt, item.NextCheckAt, item.NextCheckSetAt, item.RetryAt = parseTime(handled), parseTime(next), parseTime(nextSet), parseTime(retry)
	return item, err
}

type petWorkItemQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func petWorkItemsTx(ctx context.Context, db petWorkItemQueryer, where string, args ...any) (map[string]PetWorkItem, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+petWorkItemColumns+` FROM pet_work_items`+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := map[string]PetWorkItem{}
	for rows.Next() {
		item, err := scanPetWorkItem(rows)
		if err != nil {
			return nil, err
		}
		items[item.Key] = item
	}
	return items, rows.Err()
}

// PetWorkItems returns every remembered item, present or recently gone.
func (s *Store) PetWorkItems(ctx context.Context) (map[string]PetWorkItem, error) {
	return petWorkItemsTx(ctx, s.db, ``)
}

// SyncPetWorkItems records what the inspection sees now and returns the
// stored state of those items. A missing item is marked absent instead of
// being dropped, so a flapping threshold is not a new item every time; once it
// has been gone for forgetAfter it is forgotten and a return counts as new.
// Callers must only sync a complete, successfully read inspection.
func (s *Store) SyncPetWorkItems(ctx context.Context, now time.Time, observed []PetWorkObservation, forgetAfter time.Duration) (map[string]PetWorkItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	existing, err := petWorkItemsTx(ctx, tx, ``)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(observed))
	stamp := timeString(now)
	for _, item := range existing {
		if !item.AbsentSince.IsZero() && now.Sub(item.AbsentSince) >= forgetAfter {
			if _, err := tx.ExecContext(ctx, `DELETE FROM pet_work_items WHERE item_key=?`, item.Key); err != nil {
				return nil, err
			}
			delete(existing, item.Key)
		}
	}
	for _, item := range observed {
		if item.Key == "" || seen[item.Key] {
			continue
		}
		seen[item.Key] = true
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO pet_work_items(item_key,kind,subject_id,label,reasons,fingerprint,first_seen_at,last_seen_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?)
			ON CONFLICT(item_key) DO UPDATE SET kind=excluded.kind,subject_id=excluded.subject_id,label=excluded.label,
				reasons=excluded.reasons,fingerprint=excluded.fingerprint,last_seen_at=excluded.last_seen_at,
				absent_since='',updated_at=excluded.updated_at`,
			item.Key, item.Kind, item.Subject, item.Label, item.Reasons, item.Fingerprint, stamp, stamp, stamp); err != nil {
			return nil, err
		}
	}
	for key, item := range existing {
		if !seen[key] && item.AbsentSince.IsZero() {
			if _, err := tx.ExecContext(ctx, `UPDATE pet_work_items SET absent_since=?,updated_at=? WHERE item_key=?`, stamp, stamp, key); err != nil {
				return nil, err
			}
		}
	}
	current, err := petWorkItemsTx(ctx, tx, ` WHERE absent_since=''`)
	if err != nil {
		return nil, err
	}
	return current, tx.Commit()
}

// RecheckPetWorkItem is the pet's structured "look at this again later". It
// handles the version present now and schedules one more look at `at`. A
// change before then still wakes the pet. It reports whether the item exists.
func (s *Store) RecheckPetWorkItem(ctx context.Context, key string, at, now time.Time) (PetWorkItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PetWorkItem{}, err
	}
	defer tx.Rollback()
	items, err := petWorkItemsTx(ctx, tx, ` WHERE item_key=? AND absent_since=''`, key)
	if err != nil {
		return PetWorkItem{}, err
	}
	item, ok := items[key]
	if !ok {
		return PetWorkItem{}, sql.ErrNoRows
	}
	stamp := timeString(now)
	if _, err := tx.ExecContext(ctx, `
		UPDATE pet_work_items SET handled_fingerprint=fingerprint,handled_at=?,handled_turn_id='',disposition=?,
			next_check_at=?,next_check_source='agent',next_check_set_at=?,failures=0,retry_at='',updated_at=?
		WHERE item_key=?`, stamp, PetWorkDispositionDeferred, timeString(at), stamp, stamp, key); err != nil {
		return PetWorkItem{}, err
	}
	item.HandledFingerprint, item.HandledAt, item.HandledTurnID, item.Disposition = item.Fingerprint, now, "", PetWorkDispositionDeferred
	item.NextCheckAt, item.NextCheckSource, item.NextCheckSetAt, item.Failures, item.RetryAt = at, "agent", now, 0, time.Time{}
	return item, tx.Commit()
}

func insertPetWorkWakeTx(ctx context.Context, tx *sql.Tx, inbox domain.AgentInboxItem, wake domain.PetWake) error {
	if !wake.Tracked {
		return nil
	}
	items := wake.Items
	if items == nil {
		items = []domain.PetWakeItem{}
	}
	data, err := json.Marshal(items)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO pet_work_wakes(inbox_id,task_id,wake_kind,items_json,status,created_at)
		VALUES(?,?,?,?,?,?)`, inbox.ID, inbox.TaskID, wake.Kind, string(data), PetWorkWakeQueued, timeString(inbox.CreatedAt))
	return err
}

// PetWorkWakeResult is the settled outcome of one tracked wake.
type PetWorkWakeResult struct {
	InboxID, Kind, Status, TurnID string
	Items                         []domain.PetWakeItem
	Actions                       int
	CreatedAt, ResolvedAt         time.Time
}

// ReconcilePetWorkWakes settles every queued wake of a Task whose Turn has
// ended. Only a Turn that succeeded and whose batch and live deliveries hold
// nothing but server wakes confirms the snapshot it carried; a failure backs
// the items off for a retry, and a mixed or dropped wake leaves them pending.
// Settling is idempotent and may run after a restart.
// actionKinds lists the pet event kinds that count as an action.
func (s *Store) ReconcilePetWorkWakes(ctx context.Context, taskID string, now time.Time, actionKinds []string) ([]PetWorkWakeResult, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT inbox_id FROM pet_work_wakes WHERE task_id=? AND status='queued' ORDER BY created_at,inbox_id`, taskID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var settled []PetWorkWakeResult
	for _, id := range ids {
		result, done, err := s.settlePetWorkWake(ctx, id, now, actionKinds)
		if err != nil {
			return settled, err
		}
		if done {
			settled = append(settled, result)
		}
	}
	return settled, nil
}

// petWakeMixedInputQuery finds any input other than a server wake in the
// Turn's claimed batch or among the messages injected while it ran.
const petWakeMixedInputQuery = `SELECT
	EXISTS(SELECT 1 FROM agent_inbox WHERE task_id=? AND batch_id=? AND source_kind<>?)
	OR EXISTS(SELECT 1 FROM agent_inbox INDEXED BY idx_agent_inbox_live_delivery
		WHERE task_id=? AND delivered_turn_id=? AND delivered_turn_id<>'' AND source_kind<>?)`

type petWakeTurn struct {
	id, status, batchID  string
	started, finished    time.Time
	inboxStatus, liveTID string
}

func (s *Store) settlePetWorkWake(ctx context.Context, inboxID string, now time.Time, actionKinds []string) (PetWorkWakeResult, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PetWorkWakeResult{}, false, err
	}
	defer tx.Rollback()
	var result PetWorkWakeResult
	var itemsJSON, status, created string
	err = tx.QueryRowContext(ctx, `SELECT inbox_id,wake_kind,items_json,status,created_at FROM pet_work_wakes WHERE inbox_id=?`, inboxID).
		Scan(&result.InboxID, &result.Kind, &itemsJSON, &status, &created)
	if err != nil || status != PetWorkWakeQueued {
		return PetWorkWakeResult{}, false, err
	}
	result.CreatedAt = parseTime(created)
	if err := json.Unmarshal([]byte(itemsJSON), &result.Items); err != nil {
		return PetWorkWakeResult{}, false, fmt.Errorf("decode pet wake %s: %w", inboxID, err)
	}
	var turn petWakeTurn
	var taskID string
	err = tx.QueryRowContext(ctx, `SELECT task_id,status,batch_id,delivered_turn_id FROM agent_inbox WHERE id=?`, inboxID).
		Scan(&taskID, &turn.inboxStatus, &turn.batchID, &turn.liveTID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// Conversation cleanup can remove the row; nothing was confirmed.
		result.Status = PetWorkWakeDropped
	case err != nil:
		return PetWorkWakeResult{}, false, err
	case turn.inboxStatus == "cancelled":
		result.Status = PetWorkWakeDropped
	case turn.liveTID != "":
		// Injected into a Turn that started for some other input.
		var turnStatus string
		err := tx.QueryRowContext(ctx, `SELECT status FROM turns WHERE id=?`, turn.liveTID).Scan(&turnStatus)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return PetWorkWakeResult{}, false, err
		}
		if err == nil && !domain.TurnStatus(turnStatus).Terminal() {
			return PetWorkWakeResult{}, false, nil
		}
		result.Status, result.TurnID = PetWorkWakeMixed, turn.liveTID
	case turn.batchID == "":
		return PetWorkWakeResult{}, false, nil
	default:
		var started, finished string
		err := tx.QueryRowContext(ctx, `
			SELECT id,status,started_at,finished_at FROM turns
			WHERE task_id=? AND inbox_batch_id=? ORDER BY sequence DESC LIMIT 1`, taskID, turn.batchID).
			Scan(&turn.id, &turn.status, &started, &finished)
		if errors.Is(err, sql.ErrNoRows) {
			return PetWorkWakeResult{}, false, nil
		}
		if err != nil {
			return PetWorkWakeResult{}, false, err
		}
		if !domain.TurnStatus(turn.status).Terminal() {
			return PetWorkWakeResult{}, false, nil
		}
		turn.started, turn.finished = parseTime(started), parseTime(finished)
		result.TurnID = turn.id
		if turn.status != string(domain.TurnSucceeded) {
			result.Status = PetWorkWakeFailed
			break
		}
		var mixed bool
		if err := tx.QueryRowContext(ctx, petWakeMixedInputQuery,
			taskID, turn.batchID, domain.PetWakeSourceKind, taskID, turn.id, domain.PetWakeSourceKind).Scan(&mixed); err != nil {
			return PetWorkWakeResult{}, false, err
		}
		if mixed {
			result.Status = PetWorkWakeMixed
			break
		}
		result.Status = PetWorkWakeAcknowledged
	}
	if turn.finished.IsZero() {
		turn.finished = now
	}
	if turn.started.IsZero() {
		turn.started = turn.finished
	}
	result.ResolvedAt = now
	if result.TurnID != "" && result.Status != PetWorkWakeMixed {
		targets, actions, err := petTurnActionTargetsTx(ctx, tx, turn.started, turn.finished, actionKinds)
		if err != nil {
			return PetWorkWakeResult{}, false, err
		}
		result.Actions = actions
		switch result.Status {
		case PetWorkWakeAcknowledged:
			if err := acknowledgePetWorkItemsTx(ctx, tx, result, turn.finished, targets); err != nil {
				return PetWorkWakeResult{}, false, err
			}
		case PetWorkWakeFailed:
			if err := backOffPetWorkItemsTx(ctx, tx, result.Items, turn.finished); err != nil {
				return PetWorkWakeResult{}, false, err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE pet_work_wakes SET status=?,turn_id=?,actions=?,resolved_at=? WHERE inbox_id=? AND status='queued'`,
		result.Status, result.TurnID, result.Actions, timeString(now), inboxID); err != nil {
		return PetWorkWakeResult{}, false, err
	}
	return result, true, tx.Commit()
}

// petTurnActionTargetsTx counts the pet's recorded actions while a Turn ran:
// work events (task messages, Task creation, channel sends, ideas, ...) and
// approvals it filed. The targets are the IDs those actions name. Stored
// times are RFC 3339 with variable fractions, so the SQL bound is a second
// early and the exact window is applied after parsing.
func petTurnActionTargetsTx(ctx context.Context, tx *sql.Tx, started, finished time.Time, kinds []string) (map[string]bool, int, error) {
	targets := map[string]bool{}
	count := 0
	if len(kinds) == 0 {
		kinds = []string{""}
	}
	args := []any{timeString(started.Add(-time.Second))}
	for _, kind := range kinds {
		args = append(args, kind)
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT kind,detail,at FROM pet_events WHERE at>=? AND actor='pet' AND detail<>''
		  AND kind IN (`+placeholders(len(kinds))+`)`, args...)
	if err != nil {
		return nil, 0, err
	}
	for rows.Next() {
		var kind, detail, at string
		if err := rows.Scan(&kind, &detail, &at); err != nil {
			rows.Close()
			return nil, 0, err
		}
		when := parseTime(at)
		if when.Before(started) || when.After(finished) {
			continue
		}
		count++
		targets[strings.TrimSpace(detail)] = true
	}
	if err := rows.Close(); err != nil {
		return nil, 0, err
	}
	// Ideas are already counted through their idea_submitted event.
	rows, err = tx.QueryContext(ctx, `SELECT payload_json,created_at FROM pet_approvals WHERE created_at>=? AND kind<>'idea'`, timeString(started.Add(-time.Second)))
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var payload, at string
		if err := rows.Scan(&payload, &at); err != nil {
			return nil, 0, err
		}
		when := parseTime(at)
		if when.Before(started) || when.After(finished) {
			continue
		}
		count++
		var target struct {
			TaskID string `json:"task_id"`
		}
		if json.Unmarshal([]byte(payload), &target) == nil && strings.TrimSpace(target.TaskID) != "" {
			targets[strings.TrimSpace(target.TaskID)] = true
		}
	}
	return targets, count, rows.Err()
}

// acknowledgePetWorkItemsTx confirms the versions the wake showed. A later
// confirmation is never replaced by an earlier one, and a recheck the pet
// registered during this wake keeps both its version and its time.
func acknowledgePetWorkItemsTx(ctx context.Context, tx *sql.Tx, wake PetWorkWakeResult, handledAt time.Time, targets map[string]bool) error {
	for _, item := range wake.Items {
		if item.Key == "" || item.Fingerprint == "" {
			continue
		}
		rows, err := petWorkItemsTx(ctx, tx, ` WHERE item_key=?`, item.Key)
		if err != nil {
			return err
		}
		current, exists := rows[item.Key]
		if exists && current.HandledAt.After(handledAt) {
			continue
		}
		if exists && current.NextCheckSource == "agent" && !current.NextCheckSetAt.Before(wake.CreatedAt) {
			continue
		}
		disposition := PetWorkDispositionSeen
		if item.Subject != "" && targets[item.Subject] {
			disposition = PetWorkDispositionActed
		}
		next := ""
		if item.RecheckSeconds > 0 {
			next = timeString(handledAt.Add(time.Duration(item.RecheckSeconds) * time.Second))
		}
		stamp := timeString(handledAt)
		if !exists {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO pet_work_items(item_key,kind,subject_id,label,reasons,fingerprint,first_seen_at,last_seen_at,
					handled_fingerprint,handled_at,handled_turn_id,disposition,next_check_at,next_check_source,updated_at)
				VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				item.Key, item.Kind, item.Subject, item.Label, item.Reason, item.Fingerprint, timeString(wake.CreatedAt), timeString(wake.CreatedAt),
				item.Fingerprint, stamp, wake.TurnID, disposition, next, petNextCheckSource(next), stamp); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE pet_work_items SET handled_fingerprint=?,handled_at=?,handled_turn_id=?,disposition=?,
				next_check_at=?,next_check_source=?,next_check_set_at=?,failures=0,retry_at='',updated_at=?
			WHERE item_key=?`,
			item.Fingerprint, stamp, wake.TurnID, disposition, next, petNextCheckSource(next), stamp, stamp, item.Key); err != nil {
			return err
		}
	}
	return nil
}

func petNextCheckSource(next string) string {
	if next == "" {
		return ""
	}
	return "policy"
}

// backOffPetWorkItemsTx keeps the items pending but delays the retry, so a
// model that keeps failing does not burn the hourly budget on one item set.
func backOffPetWorkItemsTx(ctx context.Context, tx *sql.Tx, items []domain.PetWakeItem, finished time.Time) error {
	for _, item := range items {
		rows, err := petWorkItemsTx(ctx, tx, ` WHERE item_key=?`, item.Key)
		if err != nil {
			return err
		}
		current, exists := rows[item.Key]
		if !exists {
			continue
		}
		failures := current.Failures + 1
		delay := petWorkRetryBase << min(failures-1, 4)
		if delay > petWorkRetryMax {
			delay = petWorkRetryMax
		}
		if _, err := tx.ExecContext(ctx, `UPDATE pet_work_items SET failures=?,retry_at=?,updated_at=? WHERE item_key=?`,
			failures, timeString(finished.Add(delay)), timeString(finished), item.Key); err != nil {
			return err
		}
	}
	return nil
}

// PetWorkWakeForTurn returns the tracked wake a Turn answered, if any.
func (s *Store) PetWorkWakeForTurn(ctx context.Context, taskID, turnID, batchID string) (PetWorkWakeResult, error) {
	var result PetWorkWakeResult
	var itemsJSON, created, resolved string
	err := s.db.QueryRowContext(ctx, `
		SELECT w.inbox_id,w.wake_kind,w.items_json,w.status,w.turn_id,w.actions,w.created_at,w.resolved_at
		FROM pet_work_wakes w JOIN agent_inbox i ON i.id=w.inbox_id
		WHERE w.task_id=? AND i.task_id=? AND ((?<>'' AND i.batch_id=?) OR w.turn_id=?)
		ORDER BY w.created_at DESC LIMIT 1`, taskID, taskID, batchID, batchID, turnID).
		Scan(&result.InboxID, &result.Kind, &itemsJSON, &result.Status, &result.TurnID, &result.Actions, &created, &resolved)
	if err != nil {
		return PetWorkWakeResult{}, err
	}
	result.CreatedAt, result.ResolvedAt = parseTime(created), parseTime(resolved)
	_ = json.Unmarshal([]byte(itemsJSON), &result.Items)
	return result, nil
}

// FirstPetWorkWakeAt is when structured wakes began. Reply text before it is
// legacy data whose NOOP prefix is still honoured for display and counts.
func (s *Store) FirstPetWorkWakeAt(ctx context.Context, taskID string) (time.Time, error) {
	var created sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT MIN(created_at) FROM pet_work_wakes WHERE task_id=?`, taskID).Scan(&created)
	if err != nil || !created.Valid {
		return time.Time{}, err
	}
	return parseTime(created.String), nil
}

// PetWorkWakeCounts summarizes tracked wakes created in [from, to).
type PetWorkWakeCounts struct {
	Total, Acknowledged, NoAction, Failed int
}

const petWorkWakeWindowQuery = `SELECT COUNT(*),
	COALESCE(SUM(status='acknowledged'),0),
	COALESCE(SUM(status='acknowledged' AND actions=0),0),
	COALESCE(SUM(status='failed'),0)
	FROM pet_work_wakes INDEXED BY idx_pet_work_wakes_created
	WHERE rtrim(created_at,'Z')>=rtrim(?,'Z') AND rtrim(created_at,'Z')<rtrim(?,'Z') AND task_id=?`

func (s *Store) PetWorkWakeCountsInWindow(ctx context.Context, taskID string, from, to time.Time) (PetWorkWakeCounts, error) {
	var counts PetWorkWakeCounts
	err := s.db.QueryRowContext(ctx, petWorkWakeWindowQuery, timeString(from), timeString(to), taskID).
		Scan(&counts.Total, &counts.Acknowledged, &counts.NoAction, &counts.Failed)
	return counts, err
}

// PetTaskHandbacks returns every Task whose follow-up was handed back.
func (s *Store) PetTaskHandbacks(ctx context.Context) (map[string]domain.PetTaskHandback, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT task_id,actor,note,created_at FROM pet_task_handbacks`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]domain.PetTaskHandback{}
	for rows.Next() {
		var item domain.PetTaskHandback
		var created string
		if err := rows.Scan(&item.TaskID, &item.Actor, &item.Note, &created); err != nil {
			return nil, err
		}
		item.CreatedAt = parseTime(created)
		result[item.TaskID] = item
	}
	return result, rows.Err()
}

// HandBackPetTask records that the pet no longer follows the Task up. The
// Task, its watch, channels, hardware and Turns are not touched. It reports
// false when the Task was already handed back.
func (s *Store) HandBackPetTask(ctx context.Context, taskID, actor, note string, at time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	changed, err := handBackPetTaskTx(ctx, tx, taskID, actor, note, at)
	if err != nil {
		return false, err
	}
	return changed, tx.Commit()
}

func handBackPetTaskTx(ctx context.Context, tx *sql.Tx, taskID, actor, note string, at time.Time) (bool, error) {
	result, err := tx.ExecContext(ctx, `INSERT INTO pet_task_handbacks(task_id,actor,note,created_at) VALUES(?,?,?,?)
		ON CONFLICT(task_id) DO NOTHING`, taskID, actor, note, timeString(at))
	if err != nil {
		return false, err
	}
	if count, err := result.RowsAffected(); err != nil || count == 0 {
		return false, err
	}
	status := actor
	if note == petMigrationHandbackNote {
		status = "migrated"
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO pet_events(id,at,actor,kind,detail,status) VALUES(?,?,?,?,?,?)`,
		domain.NewID("pet_event"), timeString(at), actor, PetTaskHandedBackEvent, taskID, status)
	return err == nil, err
}

// ReclaimPetTask returns a handed-back Task to the pet's follow-up.
func (s *Store) ReclaimPetTask(ctx context.Context, taskID, actor string, at time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `DELETE FROM pet_task_handbacks WHERE task_id=?`, taskID)
	if err != nil {
		return false, err
	}
	if count, err := result.RowsAffected(); err != nil || count == 0 {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO pet_events(id,at,actor,kind,detail,status) VALUES(?,?,?,?,?,?)`,
		domain.NewID("pet_event"), timeString(at), actor, PetTaskReclaimedEvent, taskID, actor); err != nil {
		return false, err
	}
	return true, tx.Commit()
}
