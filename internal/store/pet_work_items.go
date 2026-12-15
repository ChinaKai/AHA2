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
// did not show. pet_work_rechecks holds the rechecks the pet asked for during
// a wake Turn; they take effect only when that Turn settles cleanly.
// pet_task_handbacks records the Tasks whose follow-up was handed back: they
// keep their creator and watch, but stop producing items.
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

	// Sources of next_check_at: the item's own fallback, the pet's recheck,
	// and the one look after a reclaim.
	PetWorkNextCheckPolicy  = "policy"
	PetWorkNextCheckAgent   = "agent"
	PetWorkNextCheckReclaim = "reclaim"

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
			changed_at TEXT NOT NULL DEFAULT '',
			hold_fingerprint TEXT NOT NULL DEFAULT '',
			handled_seen_at TEXT NOT NULL DEFAULT '',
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
			observed_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			resolved_at TEXT NOT NULL DEFAULT ''
		);
		CREATE INDEX IF NOT EXISTS idx_pet_work_wakes_queued ON pet_work_wakes(task_id, created_at) WHERE status='queued';
		CREATE INDEX IF NOT EXISTS idx_pet_work_wakes_created ON pet_work_wakes(rtrim(created_at,'Z'));
		CREATE INDEX IF NOT EXISTS idx_pet_work_wakes_turn ON pet_work_wakes(turn_id) WHERE turn_id<>'';
		CREATE TABLE IF NOT EXISTS pet_work_rechecks(
			turn_id TEXT NOT NULL,
			item_key TEXT NOT NULL,
			fingerprint TEXT NOT NULL,
			observed_at TEXT NOT NULL DEFAULT '',
			next_check_at TEXT NOT NULL,
			created_at TEXT NOT NULL,
			PRIMARY KEY(turn_id,item_key)
		);
		CREATE TABLE IF NOT EXISTS pet_task_handbacks(
			task_id TEXT PRIMARY KEY,
			actor TEXT NOT NULL,
			note TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		);`); err != nil {
		return err
	}
	// No Task is handed back here. A missing watch row is no evidence that
	// the pet let go of a Task: auto-watch writes can fail, the Owner can
	// remove a follow, an ignore can be lifted, and completion drops the
	// watch before a reopen. Those Tasks keep the pet's follow-up; a
	// hand-back only comes from an explicit hand_back or the Owner.
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version,applied_at) VALUES(196,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	return tx.Commit()
}

// PetWorkObservation is one item as it was seen at one moment. Hold is set
// while the item waits for a result event (an approval). The hold only
// covers a version the pet confirmed before the hold began: with no such
// version nobody knows what the approval covers, so the item still wakes the
// pet once, marked so it does not file the approval again.
type PetWorkObservation struct {
	Key, Kind, Subject, Label, Reasons, Fingerprint string
	Hold                                            bool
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
	// Failures and RetryAt always belong to Fingerprint: a new version
	// clears them, and a failure of an older version is not counted.
	Failures int
	RetryAt  time.Time
	// ChangedAt is when the current version was first seen.
	ChangedAt       time.Time
	HoldFingerprint string
	// HandledSeenAt is when the confirmed version was observed. A wake or a
	// recheck that observed the item earlier never replaces it.
	HandledSeenAt time.Time
}

const petWorkItemColumns = `item_key,kind,subject_id,label,reasons,fingerprint,first_seen_at,last_seen_at,absent_since,
	handled_fingerprint,handled_at,handled_turn_id,disposition,next_check_at,next_check_source,next_check_set_at,failures,retry_at,
	changed_at,hold_fingerprint,handled_seen_at`

func scanPetWorkItem(scanner interface{ Scan(...any) error }) (PetWorkItem, error) {
	var item PetWorkItem
	var first, last, absent, handled, next, nextSet, retry, changed, handledSeen string
	err := scanner.Scan(&item.Key, &item.Kind, &item.Subject, &item.Label, &item.Reasons, &item.Fingerprint,
		&first, &last, &absent, &item.HandledFingerprint, &handled, &item.HandledTurnID, &item.Disposition,
		&next, &item.NextCheckSource, &nextSet, &item.Failures, &retry, &changed, &item.HoldFingerprint, &handledSeen)
	item.FirstSeenAt, item.LastSeenAt, item.AbsentSince = parseTime(first), parseTime(last), parseTime(absent)
	item.HandledAt, item.NextCheckAt, item.NextCheckSetAt, item.RetryAt = parseTime(handled), parseTime(next), parseTime(nextSet), parseTime(retry)
	item.ChangedAt, item.HandledSeenAt = parseTime(changed), parseTime(handledSeen)
	if item.ChangedAt.IsZero() {
		item.ChangedAt = item.FirstSeenAt
	}
	return item, err
}

// upsertPetWorkItemTx records one observation made at observedAt. An older
// observation than the one stored is ignored: a status note read before the
// inspection and delivered after it must not roll the item back, clear the
// newer version's backoff or bring an older version back. A different
// fingerprint is a new version: it gets a new changed_at and clears the old
// version's failures and retry time, so a backoff never holds back a new
// situation. keepHold leaves the hold baseline alone (a wake snapshot does
// not know it). Otherwise the baseline is the confirmed version when a hold
// begins, and empty when there is none; it is cleared when the hold ends.
// It reports whether the observation was recorded.
func upsertPetWorkItemTx(ctx context.Context, tx *sql.Tx, item PetWorkObservation, observedAt time.Time, keepHold bool) (bool, error) {
	rows, err := petWorkItemsTx(ctx, tx, ` WHERE item_key=?`, item.Key)
	if err != nil {
		return false, err
	}
	// An older read neither rolls back a newer version nor brings back an
	// item a newer read found gone.
	if current, exists := rows[item.Key]; exists && (current.LastSeenAt.After(observedAt) || current.AbsentSince.After(observedAt)) {
		return false, nil
	}
	stamp := timeString(observedAt)
	hold := 0
	if item.Hold {
		hold = 1
	}
	if keepHold {
		hold = -1
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO pet_work_items(item_key,kind,subject_id,label,reasons,fingerprint,first_seen_at,last_seen_at,changed_at,updated_at)
		VALUES(?1,?2,?3,?4,?5,?6,?7,?7,?7,?7)
		ON CONFLICT(item_key) DO UPDATE SET kind=excluded.kind,subject_id=excluded.subject_id,label=excluded.label,
			reasons=excluded.reasons,
			failures=CASE WHEN pet_work_items.fingerprint<>excluded.fingerprint THEN 0 ELSE pet_work_items.failures END,
			retry_at=CASE WHEN pet_work_items.fingerprint<>excluded.fingerprint THEN '' ELSE pet_work_items.retry_at END,
			changed_at=CASE WHEN pet_work_items.fingerprint<>excluded.fingerprint OR pet_work_items.changed_at='' THEN excluded.changed_at
				ELSE pet_work_items.changed_at END,
			hold_fingerprint=CASE
				WHEN ?8=-1 THEN pet_work_items.hold_fingerprint
				WHEN ?8=0 THEN ''
				WHEN pet_work_items.hold_fingerprint<>'' THEN pet_work_items.hold_fingerprint
				ELSE pet_work_items.handled_fingerprint END,
			fingerprint=excluded.fingerprint,last_seen_at=excluded.last_seen_at,absent_since='',updated_at=excluded.updated_at`,
		item.Key, item.Kind, item.Subject, item.Label, item.Reasons, item.Fingerprint, stamp, hold)
	return err == nil, err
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
		if _, err := upsertPetWorkItemTx(ctx, tx, item, now, false); err != nil {
			return nil, err
		}
	}
	for key, item := range existing {
		// An item a later status note saw is not gone because this read
		// missed it.
		if !seen[key] && item.AbsentSince.IsZero() && !item.LastSeenAt.After(now) {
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

// ObservePetWorkItem records a single item without touching the others. It
// is for an inspection that could not read its state: the items it would
// have listed keep their last known versions until a complete read.
func (s *Store) ObservePetWorkItem(ctx context.Context, now time.Time, item PetWorkObservation) (PetWorkItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PetWorkItem{}, err
	}
	defer tx.Rollback()
	if _, err := upsertPetWorkItemTx(ctx, tx, item, now, false); err != nil {
		return PetWorkItem{}, err
	}
	items, err := petWorkItemsTx(ctx, tx, ` WHERE item_key=?`, item.Key)
	if err != nil {
		return PetWorkItem{}, err
	}
	return items[item.Key], tx.Commit()
}

// ErrPetRecheckOutsideWake rejects a recheck asked for outside a Turn that
// answers a tracked wake: only such a Turn can settle it cleanly.
var ErrPetRecheckOutsideWake = errors.New("recheck outside an inspection wake")

// ErrPetRecheckNotShown rejects a recheck of an item the running Turn's
// wakes did not list. Knowing the key is not having seen its version.
var ErrPetRecheckNotShown = errors.New("recheck of an item this wake did not show")

// ErrPetRecheckStale rejects a recheck of an item that changed after the
// wake showed it; the newer version wakes the pet by the usual rules.
var ErrPetRecheckStale = errors.New("recheck of an item that changed after this wake showed it")

// RegisterPetWorkRecheck records the pet's "look at this again at `at`",
// bound to the running Turn and to the version that Turn's wakes showed.
// The item must be listed by a wake of this Turn and still be at that
// version. Nothing changes until the Turn ends: if it succeeds with nothing
// but server wakes as input, the version counts as handled until `at`;
// otherwise the request is dropped. sql.ErrNoRows means the item is not
// present.
func (s *Store) RegisterPetWorkRecheck(ctx context.Context, turnID, key string, at, now time.Time) (PetWorkItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PetWorkItem{}, err
	}
	defer tx.Rollback()
	var batchID, status string
	if err := tx.QueryRowContext(ctx, `SELECT inbox_batch_id,status FROM turns WHERE id=?`, turnID).Scan(&batchID, &status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return PetWorkItem{}, ErrPetRecheckOutsideWake
		}
		return PetWorkItem{}, err
	}
	if domain.TurnStatus(status).Terminal() {
		return PetWorkItem{}, ErrPetRecheckOutsideWake
	}
	rows, err := tx.QueryContext(ctx, `SELECT w.items_json,w.observed_at,w.created_at FROM pet_work_wakes w JOIN agent_inbox i ON i.id=w.inbox_id
		WHERE w.status='queued' AND ((?1<>'' AND i.batch_id=?1) OR (i.delivered_turn_id<>'' AND i.delivered_turn_id=?2))`,
		batchID, turnID)
	if err != nil {
		return PetWorkItem{}, err
	}
	tracked := false
	var shown domain.PetWakeItem
	var shownAt time.Time
	for rows.Next() {
		var itemsJSON, observed, created string
		if err := rows.Scan(&itemsJSON, &observed, &created); err != nil {
			rows.Close()
			return PetWorkItem{}, err
		}
		tracked = true
		var items []domain.PetWakeItem
		if err := json.Unmarshal([]byte(itemsJSON), &items); err != nil {
			rows.Close()
			return PetWorkItem{}, err
		}
		seenAt := petWakeObservedAt(observed, created)
		for _, item := range items {
			if item.Key == key && item.Fingerprint != "" && (shown.Key == "" || seenAt.After(shownAt)) {
				shown, shownAt = item, seenAt
			}
		}
	}
	if err := rows.Close(); err != nil {
		return PetWorkItem{}, err
	}
	if !tracked {
		return PetWorkItem{}, ErrPetRecheckOutsideWake
	}
	items, err := petWorkItemsTx(ctx, tx, ` WHERE item_key=? AND absent_since=''`, key)
	if err != nil {
		return PetWorkItem{}, err
	}
	item, ok := items[key]
	switch {
	case shown.Key == "":
		return PetWorkItem{}, ErrPetRecheckNotShown
	case !ok:
		return PetWorkItem{}, sql.ErrNoRows
	case item.Fingerprint != shown.Fingerprint:
		return PetWorkItem{}, ErrPetRecheckStale
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO pet_work_rechecks(turn_id,item_key,fingerprint,observed_at,next_check_at,created_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(turn_id,item_key) DO UPDATE SET fingerprint=excluded.fingerprint,observed_at=excluded.observed_at,
			next_check_at=excluded.next_check_at,created_at=excluded.created_at`,
		turnID, key, shown.Fingerprint, timeString(shownAt), timeString(at), timeString(now)); err != nil {
		return PetWorkItem{}, err
	}
	return item, tx.Commit()
}

// petWakeObservedAt is when a wake's items were read; wakes without the
// column value were read when they were queued.
func petWakeObservedAt(observed, created string) time.Time {
	if at := parseTime(observed); !at.IsZero() {
		return at
	}
	return parseTime(created)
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
	observedAt := wake.ObservedAt
	if observedAt.IsZero() {
		observedAt = inbox.CreatedAt
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO pet_work_wakes(inbox_id,task_id,wake_kind,items_json,status,observed_at,created_at)
		VALUES(?,?,?,?,?,?,?)`, inbox.ID, inbox.TaskID, wake.Kind, string(data), PetWorkWakeQueued, timeString(observedAt), timeString(inbox.CreatedAt)); err != nil {
		return err
	}
	// Every item a wake shows exists from this moment, so even the first
	// status wake about a Task can be rechecked, backed off and confirmed.
	// A snapshot older than what is stored only adds a missing item.
	for _, item := range items {
		if item.Key == "" || item.Fingerprint == "" {
			continue
		}
		if _, err := upsertPetWorkItemTx(ctx, tx, PetWorkObservation{
			Key: item.Key, Kind: item.Kind, Subject: item.Subject, Label: item.Label, Reasons: item.Detail, Fingerprint: item.Fingerprint,
		}, observedAt, true); err != nil {
			return err
		}
	}
	return nil
}

// PetWorkWakeResult is the settled outcome of one tracked wake.
type PetWorkWakeResult struct {
	InboxID, Kind, Status, TurnID     string
	Items                             []domain.PetWakeItem
	Actions                           int
	CreatedAt, ObservedAt, ResolvedAt time.Time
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
	return settled, s.settlePetWorkRechecks(ctx, taskID)
}

// settlePetWorkRechecks applies or drops the rechecks of Turns that ended.
// A recheck counts only when its Turn succeeded and took nothing but server
// wakes as input (its batch and anything injected while it ran), with at
// least one tracked wake among them. Then the version the pet saw when it
// asked counts as handled until the time it asked for. A failed,
// interrupted, cancelled or mixed Turn drops the request: the item stays as
// it was, and the earlier confirmation, if any, is untouched.
func (s *Store) settlePetWorkRechecks(ctx context.Context, taskID string) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT r.turn_id,COALESCE(t.status,'') FROM pet_work_rechecks r LEFT JOIN turns t ON t.id=r.turn_id
		WHERE t.id IS NULL OR t.task_id=?`, taskID)
	if err != nil {
		return err
	}
	var ended []string
	for rows.Next() {
		var turnID, status string
		if err := rows.Scan(&turnID, &status); err != nil {
			rows.Close()
			return err
		}
		if status == "" || domain.TurnStatus(status).Terminal() {
			ended = append(ended, turnID)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, turnID := range ended {
		if err := s.settlePetTurnRechecks(ctx, turnID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) settlePetTurnRechecks(ctx context.Context, turnID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var taskID, status, batchID, finished string
	err = tx.QueryRowContext(ctx, `SELECT task_id,status,inbox_batch_id,finished_at FROM turns WHERE id=?`, turnID).
		Scan(&taskID, &status, &batchID, &finished)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	clean := err == nil && status == string(domain.TurnSucceeded) && batchID != ""
	if clean {
		var mixed, tracked bool
		if err := tx.QueryRowContext(ctx, petWakeMixedInputQuery,
			taskID, batchID, domain.PetWakeSourceKind, taskID, turnID, domain.PetWakeSourceKind).Scan(&mixed); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pet_work_wakes w JOIN agent_inbox i ON i.id=w.inbox_id
			WHERE i.task_id=? AND i.batch_id=?)`, taskID, batchID).Scan(&tracked); err != nil {
			return err
		}
		clean = !mixed && tracked
	}
	if clean {
		type recheck struct{ key, fingerprint, observed, at string }
		rows, err := tx.QueryContext(ctx, `SELECT item_key,fingerprint,observed_at,next_check_at FROM pet_work_rechecks WHERE turn_id=?`, turnID)
		if err != nil {
			return err
		}
		var rechecks []recheck
		for rows.Next() {
			var item recheck
			if err := rows.Scan(&item.key, &item.fingerprint, &item.observed, &item.at); err != nil {
				rows.Close()
				return err
			}
			rechecks = append(rechecks, item)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		handledAt := parseTime(finished)
		for _, item := range rechecks {
			current, err := petWorkItemsTx(ctx, tx, ` WHERE item_key=?`, item.key)
			if err != nil {
				return err
			}
			row, exists := current[item.key]
			seenAt := parseTime(item.observed)
			if !exists || petWorkConfirmedLater(row, seenAt, handledAt) {
				continue
			}
			// The failures belong to the current version; only clear them
			// when that is the version being deferred.
			if _, err := tx.ExecContext(ctx, `
				UPDATE pet_work_items SET handled_fingerprint=?1,handled_at=?2,handled_turn_id=?3,disposition=?4,
					next_check_at=?5,next_check_source=?6,next_check_set_at=?2,handled_seen_at=?8,
					failures=CASE WHEN fingerprint=?1 THEN 0 ELSE failures END,
					retry_at=CASE WHEN fingerprint=?1 THEN '' ELSE retry_at END,updated_at=?2
				WHERE item_key=?7`, item.fingerprint, timeString(handledAt), turnID, PetWorkDispositionDeferred,
				item.at, PetWorkNextCheckAgent, item.key, timeString(seenAt)); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM pet_work_rechecks WHERE turn_id=?`, turnID); err != nil {
		return err
	}
	return tx.Commit()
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
	var itemsJSON, status, observed, created string
	err = tx.QueryRowContext(ctx, `SELECT inbox_id,wake_kind,items_json,status,observed_at,created_at FROM pet_work_wakes WHERE inbox_id=?`, inboxID).
		Scan(&result.InboxID, &result.Kind, &itemsJSON, &status, &observed, &created)
	if err != nil || status != PetWorkWakeQueued {
		return PetWorkWakeResult{}, false, err
	}
	result.CreatedAt, result.ObservedAt = parseTime(created), petWakeObservedAt(observed, created)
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

// petWorkConfirmedLater reports whether the item already holds a
// confirmation of a version observed after seenAt; an older wake or recheck
// must not replace it. Rows confirmed before the observation time was kept
// fall back to the confirmation time.
func petWorkConfirmedLater(current PetWorkItem, seenAt, handledAt time.Time) bool {
	if !current.HandledSeenAt.IsZero() {
		return current.HandledSeenAt.After(seenAt)
	}
	return current.HandledAt.After(handledAt)
}

// acknowledgePetWorkItemsTx confirms the versions the wake showed. A
// confirmation of a version observed later is never replaced by an earlier
// one. A recheck of the same version and a reclaim's one look that were set
// after this wake was queued keep their time.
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
		if exists && petWorkConfirmedLater(current, wake.ObservedAt, handledAt) {
			continue
		}
		// A recheck this Turn registered already settled the item.
		if exists && current.NextCheckSource == PetWorkNextCheckAgent && !current.NextCheckSetAt.Before(wake.CreatedAt) &&
			current.HandledFingerprint == item.Fingerprint {
			continue
		}
		disposition := PetWorkDispositionSeen
		if item.Subject != "" && targets[item.Subject] {
			disposition = PetWorkDispositionActed
		}
		next, source, nextSet := "", "", timeString(handledAt)
		if item.RecheckSeconds > 0 {
			next = timeString(handledAt.Add(time.Duration(item.RecheckSeconds) * time.Second))
			source = PetWorkNextCheckPolicy
		}
		if exists && current.NextCheckSource == PetWorkNextCheckReclaim && current.NextCheckSetAt.After(wake.ObservedAt) {
			// Reclaimed after this wake read the item: it did not see the
			// reclaim, so the one look is still owed.
			next, source, nextSet = timeString(current.NextCheckAt), current.NextCheckSource, timeString(current.NextCheckSetAt)
		}
		stamp, seen := timeString(handledAt), timeString(wake.ObservedAt)
		if !exists {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO pet_work_items(item_key,kind,subject_id,label,reasons,fingerprint,first_seen_at,last_seen_at,changed_at,
					handled_fingerprint,handled_at,handled_turn_id,disposition,next_check_at,next_check_source,next_check_set_at,
					handled_seen_at,updated_at)
				VALUES(?1,?2,?3,?4,?5,?6,?7,?7,?7,?6,?8,?9,?10,?11,?12,?8,?7,?8)`,
				item.Key, item.Kind, item.Subject, item.Label, item.Reason, item.Fingerprint, seen,
				stamp, wake.TurnID, disposition, next, source); err != nil {
				return err
			}
			continue
		}
		// The backoff belongs to the current version; a late confirmation
		// of an older one leaves it alone.
		if _, err := tx.ExecContext(ctx, `
			UPDATE pet_work_items SET handled_fingerprint=?1,handled_at=?2,handled_turn_id=?3,disposition=?4,
				next_check_at=?5,next_check_source=?6,next_check_set_at=?7,handled_seen_at=?10,
				failures=CASE WHEN fingerprint=?1 THEN 0 ELSE failures END,
				retry_at=CASE WHEN fingerprint=?1 THEN '' ELSE retry_at END,updated_at=?8
			WHERE item_key=?9`,
			item.Fingerprint, stamp, wake.TurnID, disposition, next, source, nextSet, stamp, item.Key, seen); err != nil {
			return err
		}
	}
	return nil
}

// backOffPetWorkItemsTx keeps the items pending but delays the retry, so a
// model that keeps failing does not burn the hourly budget on one item set.
// The backoff belongs to the version that failed: a failure that settles
// after the item already changed is not counted against the new version.
func backOffPetWorkItemsTx(ctx context.Context, tx *sql.Tx, items []domain.PetWakeItem, finished time.Time) error {
	for _, item := range items {
		rows, err := petWorkItemsTx(ctx, tx, ` WHERE item_key=?`, item.Key)
		if err != nil {
			return err
		}
		current, exists := rows[item.Key]
		if !exists || current.Fingerprint != item.Fingerprint {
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

// PetWorkLegacyBoundary is when this database started scheduling wakes per
// item: the time schema v196 was applied. A pet Turn that started before it
// is legacy data whose NOOP prefix still counts; nothing after it does, not
// even an Owner chat reply. A new database has no legacy Turns at all.
func (s *Store) PetWorkLegacyBoundary(ctx context.Context) (time.Time, error) {
	var applied string
	err := s.db.QueryRowContext(ctx, `SELECT applied_at FROM schema_migrations WHERE version=196`).Scan(&applied)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return parseTime(applied), err
}

// petMainTurnNoActionQuery counts the pet's Main Turns that started in the
// window and ended with nothing done. It counts Turns, like the wake count
// it is shown next to, so it can never exceed it: one Turn that answered
// several wakes is one Turn. Before the boundary a NOOP reply decides; after
// it, a Turn settled a tracked wake as acknowledged with no recorded action.
const petMainTurnNoActionQuery = `SELECT COUNT(*)` + petMainTurnWindowFilter + `
	AND CASE WHEN rtrim(started_at,'Z')<rtrim(?3,'Z') THEN ` + petMainTurnIsNoop + `
		ELSE EXISTS(SELECT 1 FROM pet_work_wakes w WHERE w.turn_id=turns.id AND w.turn_id<>''
			AND w.status='acknowledged' AND w.actions=0) END`

// PetMainTurnsWithNoActionInWindow counts the pet's Main Turns started in
// [from, to) that ended with nothing done; see petMainTurnNoActionQuery.
func (s *Store) PetMainTurnsWithNoActionInWindow(ctx context.Context, from, to, legacyBoundary time.Time) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, petMainTurnNoActionQuery, timeString(from), timeString(to), timeString(legacyBoundary)).Scan(&count)
	return count, err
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
	_, err = tx.ExecContext(ctx, `INSERT INTO pet_events(id,at,actor,kind,detail,status) VALUES(?,?,?,?,?,?)`,
		domain.NewID("pet_event"), timeString(at), actor, PetTaskHandedBackEvent, taskID, actor)
	return err == nil, err
}

// ReclaimPetTask returns a handed-back Task to the pet's follow-up. A
// remembered item of the Task (itemKey) is due once more right away, so the
// pet looks at it again even when nothing changed while it was handed back;
// a forgotten one comes back as new anyway.
func (s *Store) ReclaimPetTask(ctx context.Context, taskID, itemKey, actor string, at time.Time) (bool, error) {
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
	if itemKey != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE pet_work_items SET next_check_at=?1,next_check_source=?2,next_check_set_at=?1,updated_at=?1
			WHERE item_key=?3`, timeString(at), PetWorkNextCheckReclaim, itemKey); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}
