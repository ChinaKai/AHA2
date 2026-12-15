package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// The pet's autonomous inspection is scheduled per work item. pet_work_items
// keeps, for each stable item key, the version last observed, the version a
// successful wake confirmed, how it was handled and when to look again.
// pet_work_events keeps the latest watched transition even without an item.
// pet_work_wakes is the snapshot a wake carried; it is written in the same
// transaction as the inbox row, so a wake is never confirmed for a version it
// did not show. pet_work_rechecks holds the rechecks the pet asked for during
// a wake Turn; they take effect only when that Turn settles cleanly.
// pet_task_handbacks records the Tasks whose follow-up was handed back: they
// keep their creator and watch, but stop producing items.
//
// Every observation (an inspection's read, a status note's read) and every
// reclaim gets the next number of one sequence, and the app hands it out
// together with the read under one lock, so the numbers follow the order in
// which the Task state was read. All "which is newer" decisions compare
// these numbers, never wall-clock times: an observation with a lower number
// never replaces what a higher one recorded, whatever the order in which they
// are written, queued or settled, and two observations never tie.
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
			seen_seq INTEGER NOT NULL DEFAULT 0,
			handled_seq INTEGER NOT NULL DEFAULT 0,
			next_check_seq INTEGER NOT NULL DEFAULT 0,
			failed_seq INTEGER NOT NULL DEFAULT 0,
			changed_seq INTEGER NOT NULL DEFAULT 0,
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
			observed_seq INTEGER NOT NULL DEFAULT 0,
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
			inbox_id TEXT NOT NULL DEFAULT '',
			observed_seq INTEGER NOT NULL DEFAULT 0,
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
	// SeenSeq is the observation that last recorded the item's version or
	// its absence; HandledSeq the observation whose version is confirmed;
	// NextCheckSeq the observation (or reclaim) that set the next check;
	// FailedSeq the observation whose failed wake set Failures last.
	SeenSeq, HandledSeq, NextCheckSeq, FailedSeq int64
	// ChangedSeq is where the current occurrence of Fingerprint begins: the
	// first observation number that may have seen it (zero when no earlier
	// occurrence is known). One fingerprint can stand for two different
	// changes: a Task that returns to a state the pet confirmed before
	// (reopened, followed again, back from another version) is news again.
	// Only a wake that read the item at or after ChangedSeq can confirm,
	// defer or back off this occurrence; failures from before it belong to
	// an earlier one.
	ChangedSeq int64
	// EventSeq is the most recent watched change, even if it arrived before
	// this item existed. Only strictly later reads can cover the change.
	EventSeq int64
}

// Confirmed reports whether a wake confirmed the current occurrence of the
// item's version.
func (item PetWorkItem) Confirmed() bool {
	return item.HandledFingerprint != "" && item.HandledFingerprint == item.Fingerprint && item.HandledSeq >= item.ChangedSeq
}

// confirms reports whether fingerprint counts as confirmed: the current
// version only for its current occurrence, an older version whenever a wake
// confirmed it.
func (item PetWorkItem) confirms(fingerprint string) bool {
	if fingerprint == item.Fingerprint {
		return item.Confirmed()
	}
	return fingerprint != "" && item.HandledFingerprint == fingerprint
}

const petWorkItemColumns = `item_key,kind,subject_id,label,reasons,fingerprint,first_seen_at,last_seen_at,absent_since,
	handled_fingerprint,handled_at,handled_turn_id,disposition,next_check_at,next_check_source,next_check_set_at,failures,retry_at,
	changed_at,hold_fingerprint,seen_seq,handled_seq,next_check_seq,failed_seq,changed_seq,
	COALESCE((SELECT event_seq FROM pet_work_events WHERE item_key=pet_work_items.item_key),0)`

func scanPetWorkItem(scanner interface{ Scan(...any) error }) (PetWorkItem, error) {
	var item PetWorkItem
	var first, last, absent, handled, next, nextSet, retry, changed string
	err := scanner.Scan(&item.Key, &item.Kind, &item.Subject, &item.Label, &item.Reasons, &item.Fingerprint,
		&first, &last, &absent, &item.HandledFingerprint, &handled, &item.HandledTurnID, &item.Disposition,
		&next, &item.NextCheckSource, &nextSet, &item.Failures, &retry, &changed, &item.HoldFingerprint,
		&item.SeenSeq, &item.HandledSeq, &item.NextCheckSeq, &item.FailedSeq, &item.ChangedSeq, &item.EventSeq)
	item.FirstSeenAt, item.LastSeenAt, item.AbsentSince = parseTime(first), parseTime(last), parseTime(absent)
	item.HandledAt, item.NextCheckAt, item.NextCheckSetAt, item.RetryAt = parseTime(handled), parseTime(next), parseTime(nextSet), parseTime(retry)
	item.ChangedAt = parseTime(changed)
	if item.ChangedAt.IsZero() {
		item.ChangedAt = item.FirstSeenAt
	}
	if item.EventSeq > 0 && item.EventSeq >= item.ChangedSeq {
		item.ChangedSeq = item.EventSeq + 1
		if item.FailedSeq < item.ChangedSeq {
			item.Failures = 0
			item.RetryAt = time.Time{}
		}
		if item.HandledSeq < item.ChangedSeq {
			item.HoldFingerprint = ""
		}
	}
	return item, err
}

// petWorkSeqAllocator hands out observation numbers. It starts above every
// number already stored, so the order survives a restart.
type petWorkSeqAllocator struct {
	mu     sync.Mutex
	seeded bool
	last   int64
}

// NextPetWorkSeq returns the next observation number. The caller takes it
// together with the read it numbers, under the same lock as every other
// observation and reclaim, so the numbers follow the order of the reads.
func (s *Store) NextPetWorkSeq(ctx context.Context) (int64, error) {
	a := s.petWorkSeq
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.nextLocked(ctx, s.db)
}

func (a *petWorkSeqAllocator) nextLocked(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (int64, error) {
	if !a.seeded {
		var last int64
		if err := db.QueryRowContext(ctx, `SELECT MAX(
			(SELECT COALESCE(MAX(event_seq),0) FROM pet_work_events),
			(SELECT COALESCE(MAX(MAX(seen_seq,handled_seq,next_check_seq,failed_seq,changed_seq)),0) FROM pet_work_items),
			(SELECT COALESCE(MAX(observed_seq),0) FROM pet_work_wakes),
			(SELECT COALESCE(MAX(observed_seq),0) FROM pet_work_rechecks))`).Scan(&last); err != nil {
			return 0, err
		}
		a.last, a.seeded = last, true
	}
	a.last++
	return a.last, nil
}

func (s *Store) petWorkSeqOrNext(ctx context.Context, seq int64) (int64, error) {
	if seq > 0 {
		return seq, nil
	}
	return s.NextPetWorkSeq(ctx)
}

// upsertPetWorkItemTx records one observation, numbered seq and read at
// observedAt. An observation numbered lower than the one that last recorded
// the item is ignored: a status note read before the inspection and queued
// after it, or an inspection that read the Task before a note did and
// finished after it, must not roll the item back, clear the newer version's
// backoff or bring back an item a newer read found gone. A different
// fingerprint is a new version: it gets a new changed_at and clears the old
// version's failures and retry time, so a backoff never holds back a new
// situation. keepHold leaves the hold baseline alone (a wake snapshot does
// not know it). Otherwise the baseline is the confirmed version when a hold
// begins, and empty when there is none; it is cleared when the hold ends.
// It reports whether the observation was recorded.
//
// A new version starts a new occurrence right after the last observation
// that recorded the old one (or the item's absence): a read numbered after
// that may already have seen the new version, one numbered before it saw an
// earlier occurrence. A first sighting has no earlier occurrence. An older
// observation that saw another version than the stored one still tells
// something: the stored version was not there at seq, so its current
// occurrence began after it.
func upsertPetWorkItemTx(ctx context.Context, tx *sql.Tx, item PetWorkObservation, observedAt time.Time, seq int64, keepHold bool) (bool, error) {
	rows, err := petWorkItemsTx(ctx, tx, ` WHERE item_key=?`, item.Key)
	if err != nil {
		return false, err
	}
	current, exists := rows[item.Key]
	if exists && current.SeenSeq > seq {
		if current.Fingerprint != item.Fingerprint && current.ChangedSeq <= seq {
			if err := startPetWorkOccurrenceTx(ctx, tx, item.Key, current.Fingerprint, seq, time.Time{}); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	// A late read can be the first to populate a key. Preserve the boundary
	// even then. Reading it and updating the item share the writer transaction.
	if !exists {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT event_seq+1 FROM pet_work_events WHERE item_key=?),0)`, item.Key).Scan(&current.ChangedSeq); err != nil {
			return false, err
		}
	}
	changed := current.ChangedSeq
	if exists && current.Fingerprint != item.Fingerprint {
		changed = max(changed, current.SeenSeq+1)
	}
	hold := ""
	if current.Fingerprint == item.Fingerprint && current.Confirmed() {
		if keepHold {
			hold = current.HoldFingerprint
		} else if item.Hold {
			hold = current.HandledFingerprint
		}
	}
	stamp := timeString(observedAt)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO pet_work_items(item_key,kind,subject_id,label,reasons,fingerprint,first_seen_at,last_seen_at,changed_at,updated_at,seen_seq,changed_seq,hold_fingerprint)
		VALUES(?1,?2,?3,?4,?5,?6,?7,?7,?7,?7,?8,?9,?10)
		ON CONFLICT(item_key) DO UPDATE SET kind=excluded.kind,subject_id=excluded.subject_id,label=excluded.label,
			reasons=excluded.reasons,
			failures=CASE WHEN fingerprint<>excluded.fingerprint OR failed_seq<excluded.changed_seq THEN 0 ELSE failures END,
			retry_at=CASE WHEN fingerprint<>excluded.fingerprint OR failed_seq<excluded.changed_seq THEN '' ELSE retry_at END,
			changed_at=CASE WHEN fingerprint<>excluded.fingerprint OR changed_at='' OR changed_seq<excluded.changed_seq THEN excluded.changed_at ELSE changed_at END,
			changed_seq=excluded.changed_seq,hold_fingerprint=excluded.hold_fingerprint,
			fingerprint=excluded.fingerprint,last_seen_at=excluded.last_seen_at,absent_since='',updated_at=excluded.updated_at,
			seen_seq=excluded.seen_seq`,
		item.Key, item.Kind, item.Subject, item.Label, item.Reasons, item.Fingerprint, stamp, seq, changed, hold)
	return err == nil, err
}

// startPetWorkOccurrenceTx records that the stored version of key, still
// fingerprint (any stored version when fingerprint is empty), began a new
// occurrence after observation after: a wake that read it at or before
// after saw an earlier occurrence, so its confirmation, recheck or failure
// does not count for this one. Failures counted before belong to the
// earlier occurrence and are cleared. at, when set, is when the new
// occurrence was first seen.
func startPetWorkOccurrenceTx(ctx context.Context, tx petWorkItemExecer, key, fingerprint string, after int64, at time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE pet_work_items SET changed_seq=?3,
			hold_fingerprint=CASE WHEN handled_seq<?3 THEN '' ELSE hold_fingerprint END,
			changed_at=CASE WHEN ?4<>'' THEN ?4 ELSE changed_at END,
			failures=CASE WHEN failed_seq<?3 THEN 0 ELSE failures END,
			retry_at=CASE WHEN failed_seq<?3 THEN '' ELSE retry_at END
		WHERE item_key=?1 AND (?2='' OR fingerprint=?2) AND changed_seq<?3`,
		key, fingerprint, after+1, timeString(at))
	return err
}

type petWorkItemExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// StartPetWorkOccurrence records a change of key's subject that observation
// after was numbered for (a followed Task's status change): whatever is
// stored for key, it is a new occurrence from then on, whether or not a
// read lists it yet. Nothing confirmed, rechecked or failed before the
// change covers it, so a version equal to one confirmed earlier is still
// owed. The boundary survives even when there is no item row yet.
func (s *Store) StartPetWorkOccurrence(ctx context.Context, key string, after int64, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := recordPetWorkEventTx(ctx, tx, key, after); err != nil {
		return err
	}
	if err := startPetWorkOccurrenceTx(ctx, tx, key, "", after, at); err != nil {
		return err
	}
	return tx.Commit()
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
// Callers must only sync a complete, successfully read inspection. seq is
// the inspection's observation number (zero takes the next one): an item a
// later observation recorded keeps that record, present or absent.
func (s *Store) SyncPetWorkItems(ctx context.Context, now time.Time, seq int64, observed []PetWorkObservation, forgetAfter time.Duration) (map[string]PetWorkItem, error) {
	seq, err := s.petWorkSeqOrNext(ctx, seq)
	if err != nil {
		return nil, err
	}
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
		if _, err := upsertPetWorkItemTx(ctx, tx, item, now, seq, false); err != nil {
			return nil, err
		}
	}
	for key, item := range existing {
		// An item a later status note saw is not gone because this read
		// missed it.
		if seen[key] || item.SeenSeq > seq {
			continue
		}
		if item.AbsentSince.IsZero() {
			if _, err := tx.ExecContext(ctx, `UPDATE pet_work_items SET absent_since=?,updated_at=?,seen_seq=? WHERE item_key=?`, stamp, stamp, seq, key); err != nil {
				return nil, err
			}
			continue
		}
		// Still gone: this read is now the latest word on the item, so a
		// note read before it cannot bring it back. The absence keeps its
		// first time, which decides when the item is forgotten.
		if item.SeenSeq < seq {
			if _, err := tx.ExecContext(ctx, `UPDATE pet_work_items SET seen_seq=? WHERE item_key=?`, seq, key); err != nil {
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
func (s *Store) ObservePetWorkItem(ctx context.Context, now time.Time, seq int64, item PetWorkObservation) (PetWorkItem, error) {
	seq, err := s.petWorkSeqOrNext(ctx, seq)
	if err != nil {
		return PetWorkItem{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PetWorkItem{}, err
	}
	defer tx.Rollback()
	if _, err := upsertPetWorkItemTx(ctx, tx, item, now, seq, false); err != nil {
		return PetWorkItem{}, err
	}
	items, err := petWorkItemsTx(ctx, tx, ` WHERE item_key=?`, item.Key)
	if err != nil {
		return PetWorkItem{}, err
	}
	return items[item.Key], tx.Commit()
}

// Reasons an item is due. The inspection and the enqueue check share them.
const (
	PetWorkReasonNew     = "new"
	PetWorkReasonChanged = "changed"
	PetWorkReasonDue     = "due"
	PetWorkReasonRetry   = "retry"
	PetWorkReasonReclaim = "reclaimed"
)

// PetWorkDueInput is what the due rule needs to know about the version to
// show besides its stored state.
type PetWorkDueInput struct {
	Fingerprint string
	Hold        bool          // an approval is pending
	Cooling     bool          // the Task was messaged within the cooldown
	Recheck     time.Duration // fallback after a confirmation; zero for none
}

// PetWorkDueReason reports why a present item at in.Fingerprint should wake
// the pet now, or "" when it should not.
//
// A version the pet has not confirmed is due (new, changed, or a retry once
// its backoff for that same version has passed), with one exception: under
// an approval hold, the version the hold began at waits for the result
// event. Any other version is an independent change and wakes the pet even
// under a hold or the message cooldown; the wake marks the hold so the pet
// does not repeat the nudge or the approval. Confirmed means confirmed for
// the current occurrence: a Task back at a version the pet confirmed before
// it changed is unconfirmed again (see ChangedSeq).
//
// A confirmed version is due again only at its next check, and not while an
// approval is pending or the Task was messaged within the hour.
//
// A backoff holds the version back until its retry time, except for the one
// look a reclaim owes: a reclaim numbered after the failure that set the
// backoff was not answered by that failure, so it is due at once, whichever
// was settled first. A failure of that look backs off as usual.
func PetWorkDueReason(stored PetWorkItem, in PetWorkDueInput, now time.Time) string {
	current := stored.Fingerprint == in.Fingerprint
	reclaimOwed := current && stored.NextCheckSource == PetWorkNextCheckReclaim && stored.NextCheckSeq > stored.FailedSeq
	backingOff := current && stored.Failures > 0 && now.Before(stored.RetryAt)
	if backingOff && !reclaimOwed {
		return ""
	}
	if !stored.confirms(in.Fingerprint) {
		if in.Hold && in.Fingerprint == stored.HoldFingerprint && stored.HandledSeq >= stored.ChangedSeq {
			return ""
		}
		switch {
		case backingOff:
			return PetWorkReasonReclaim
		case stored.Failures > 0 && current:
			return PetWorkReasonRetry
		case stored.HandledFingerprint == "":
			return PetWorkReasonNew
		default:
			return PetWorkReasonChanged
		}
	}
	if in.Hold || in.Cooling {
		return ""
	}
	next := time.Time{}
	switch {
	case stored.NextCheckSource == PetWorkNextCheckAgent || stored.NextCheckSource == PetWorkNextCheckReclaim:
		next = stored.NextCheckAt
	case in.Recheck > 0 && !stored.HandledAt.IsZero():
		// The policy is read now, so an item that became work to push
		// after it was confirmed still gets its fallback.
		next = stored.HandledAt.Add(in.Recheck)
	}
	if next.IsZero() || now.Before(next) {
		return ""
	}
	if stored.Failures > 0 && !reclaimOwed {
		return PetWorkReasonRetry
	}
	if stored.NextCheckSource == PetWorkNextCheckReclaim {
		return PetWorkReasonReclaim
	}
	return PetWorkReasonDue
}

// ErrPetWakeCovered is returned, with nothing queued, when every item a wake
// would list is already listed by a wake still queued or running, or is
// settled at the listed version (confirmed with no look due, backing off,
// or held for an approval). The wake's observations are still recorded.
var ErrPetWakeCovered = errors.New("pet wake: every listed item is already being shown or settled at that version")

// petWakeDueInput reads the due inputs back from a listed item.
func petWakeDueInput(item domain.PetWakeItem) PetWorkDueInput {
	return PetWorkDueInput{
		Fingerprint: item.Fingerprint,
		Hold:        item.Hold == domain.PetWakeHoldApproval,
		Cooling:     item.Hold == domain.PetWakeHoldCooldown,
		Recheck:     time.Duration(item.RecheckSeconds) * time.Second,
	}
}

// petWakeUncoveredTx records what a tracked wake observed and returns the
// items it still has to show. It runs in the enqueue transaction, so the
// decision and the queuing are one step: a status note and an inspection
// that read the same version, in either order and whichever is slower to
// queue, never both wake the pet for it. A status note reports a change, so
// only what was read after the change covers it (wake.EventSeq): a Task
// that returns to a version the pet confirmed before (reopened, followed
// again) is still news. An item is dropped when
//   - a wake still queued or running (not cancelled, not yet settled) lists
//     the same key at the same version; or
//   - its stored version is this version and the due rule says it is not
//     due now (confirmed with no look due, still backing off after a failed
//     wake, or held for an approval), the same rule the inspection uses; or
//   - it is an older version than the stored one that a wake already
//     confirmed.
//
// Everything else is kept: a new or changed version, an older version the
// pet never confirmed (a real notification it has not seen), a look that
// fell due, a retry after its backoff, and the one look after a reclaim.
// Nothing is remembered by key or fingerprint alone: once the covering wake
// settles, the stored state decides again.
//
// A status note's change also starts a new occurrence of the stored version
// when the note shows that version: a confirmation, recheck or failure from
// a read before the change is about an earlier occurrence, so until a wake
// that read the item after the change settles cleanly, the change stays
// owed, whether the note's own Turn fails, takes Owner input or is
// cancelled, and across a restart.
func petWakeUncoveredTx(ctx context.Context, tx *sql.Tx, taskID string, wake domain.PetWake, now time.Time) ([]domain.PetWakeItem, error) {
	observedAt := wake.ObservedAt
	if observedAt.IsZero() {
		observedAt = now
	}
	// Every item a wake shows exists from this moment, so even the first
	// status wake about a Task can be rechecked, backed off and confirmed.
	// A snapshot older than what is stored only adds a missing item.
	for _, item := range wake.Items {
		if item.Key == "" || item.Fingerprint == "" {
			continue
		}
		if _, err := upsertPetWorkItemTx(ctx, tx, PetWorkObservation{
			Key: item.Key, Kind: item.Kind, Subject: item.Subject, Label: item.Label, Reasons: item.Detail, Fingerprint: item.Fingerprint,
		}, observedAt, wake.ObservedSeq, true); err != nil {
			return nil, err
		}
		if wake.EventSeq > 0 {
			if err := startPetWorkOccurrenceTx(ctx, tx, item.Key, item.Fingerprint, wake.EventSeq, observedAt); err != nil {
				return nil, err
			}
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT w.items_json,w.observed_seq FROM pet_work_wakes w JOIN agent_inbox i ON i.id=w.inbox_id
		WHERE w.task_id=? AND w.status='queued' AND i.status<>'cancelled'`, taskID)
	if err != nil {
		return nil, err
	}
	// showing maps each listed version to the newest observation listing it.
	showing := map[[2]string]int64{}
	for rows.Next() {
		var itemsJSON string
		var seq int64
		var listed []domain.PetWakeItem
		if err := rows.Scan(&itemsJSON, &seq); err != nil {
			rows.Close()
			return nil, err
		}
		if err := json.Unmarshal([]byte(itemsJSON), &listed); err != nil {
			rows.Close()
			return nil, err
		}
		for _, item := range listed {
			version := [2]string{item.Key, item.Fingerprint}
			if current, ok := showing[version]; !ok || seq > current {
				showing[version] = seq
			}
		}
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	kept := make([]domain.PetWakeItem, 0, len(wake.Items))
	for _, item := range wake.Items {
		if item.Key == "" || item.Fingerprint == "" {
			kept = append(kept, item)
			continue
		}
		stored, err := petWorkItemsTx(ctx, tx, ` WHERE item_key=?`, item.Key)
		if err != nil {
			return nil, err
		}
		row := stored[item.Key]
		if wake.Kind == domain.PetWakeAutonomous && row.EventSeq > 0 && wake.ObservedSeq <= row.EventSeq {
			continue
		}
		// A queued wake for a previous occurrence cannot hide a retry after a
		// reopen, even when this inspection has no EventSeq of its own.
		coveredAfter := wake.EventSeq
		if wake.ObservedSeq >= row.ChangedSeq {
			coveredAfter = max(coveredAfter, row.ChangedSeq-1)
		}
		if seq, ok := showing[[2]string{item.Key, item.Fingerprint}]; ok && seq > coveredAfter {
			continue
		}
		if row.Key != "" {
			// A change is settled only by what was read after it.
			settledAfter := row.HandledSeq > wake.EventSeq || row.FailedSeq > wake.EventSeq
			if row.Fingerprint == item.Fingerprint && settledAfter && PetWorkDueReason(row, petWakeDueInput(item), now) == "" {
				continue
			}
			if row.Fingerprint != item.Fingerprint && row.HandledFingerprint == item.Fingerprint && row.HandledSeq > wake.EventSeq {
				continue
			}
		}
		kept = append(kept, item)
	}
	return kept, nil
}

// activatePetWakeTaskTx puts a waiting or failed pet Task back to active in
// the enqueue transaction, so a wake dropped as covered leaves the Task as it
// was. It returns the status it moved from, if any.
func activatePetWakeTaskTx(ctx context.Context, tx *sql.Tx, taskID string, at time.Time) (domain.TaskStatus, error) {
	var status domain.TaskStatus
	if err := tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status); err != nil {
		return "", err
	}
	switch status {
	case domain.TaskCompleted, domain.TaskCancelled, domain.TaskBlocked, domain.TaskDraft:
		return "", fmt.Errorf("task is %s", status)
	case domain.TaskWaitingUser, domain.TaskFailed:
	default:
		return "", nil
	}
	if err := domain.ValidateTaskTransition(status, domain.TaskActive); err != nil {
		return "", err
	}
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET status=?,updated_at=?,completed_at='' WHERE id=? AND status=?`,
		domain.TaskActive, timeString(at), taskID, status)
	if err != nil {
		return "", err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return "", fmt.Errorf("task status changed concurrently")
	}
	return status, nil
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

// petDeliveredWake is a tracked wake a Turn actually received.
type petDeliveredWake struct {
	inboxID string
	items   []domain.PetWakeItem
	seq     int64
}

// petWakesDeliveredTx lists the tracked wakes a Turn actually received: the
// batch it was started with, and wakes injected while it ran once the
// backend confirmed the injection (delivered_in_turn, then processed when
// the Turn ended). A wake that was only claimed for injection, or claimed
// and rolled back, was not delivered, even though the claim names the Turn.
func petWakesDeliveredTx(ctx context.Context, tx *sql.Tx, taskID, batchID, turnID string) ([]petDeliveredWake, error) {
	rows, err := tx.QueryContext(ctx, `SELECT w.inbox_id,w.items_json,w.observed_seq FROM pet_work_wakes w JOIN agent_inbox i ON i.id=w.inbox_id
		WHERE i.task_id=?1 AND ((?2<>'' AND i.batch_id=?2 AND i.status IN ('claimed','processed'))
			OR (?3<>'' AND i.delivered_turn_id=?3 AND i.status IN ('delivered_in_turn','processed')))`,
		taskID, batchID, turnID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var wakes []petDeliveredWake
	for rows.Next() {
		var wake petDeliveredWake
		var itemsJSON string
		if err := rows.Scan(&wake.inboxID, &itemsJSON, &wake.seq); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(itemsJSON), &wake.items); err != nil {
			return nil, err
		}
		wakes = append(wakes, wake)
	}
	return wakes, rows.Err()
}

// petShownVersion is the newest version of key among delivered wakes.
func petShownVersion(wakes []petDeliveredWake, key string) (domain.PetWakeItem, petDeliveredWake, bool) {
	var shown domain.PetWakeItem
	var from petDeliveredWake
	found := false
	for _, wake := range wakes {
		for _, item := range wake.items {
			if item.Key == key && item.Fingerprint != "" && (!found || wake.seq > from.seq) {
				shown, from, found = item, wake, true
			}
		}
	}
	return shown, from, found
}

// petWakeShowed reports whether the delivered wake inboxID, numbered seq,
// listed key at fingerprint.
func petWakeShowed(wakes []petDeliveredWake, inboxID string, seq int64, key, fingerprint string) bool {
	for _, wake := range wakes {
		if wake.inboxID != inboxID || wake.seq != seq {
			continue
		}
		for _, item := range wake.items {
			if item.Key == key && item.Fingerprint == fingerprint {
				return true
			}
		}
	}
	return false
}

// RegisterPetWorkRecheck records the pet's "look at this again at `at`",
// bound to the running Turn, to the wake that delivered the item to it and
// to the version that wake showed. The item must be listed by a wake this
// Turn received (not one merely claimed for injection) and still be at that
// version. Nothing changes until the Turn ends: if it succeeds with nothing
// but server wakes as input and that wake still counts as delivered, the
// version counts as handled until `at`; otherwise the request is dropped.
// sql.ErrNoRows means the item is not present.
func (s *Store) RegisterPetWorkRecheck(ctx context.Context, turnID, key string, at, now time.Time) (PetWorkItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PetWorkItem{}, err
	}
	defer tx.Rollback()
	var taskID, batchID, status string
	if err := tx.QueryRowContext(ctx, `SELECT task_id,inbox_batch_id,status FROM turns WHERE id=?`, turnID).Scan(&taskID, &batchID, &status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return PetWorkItem{}, ErrPetRecheckOutsideWake
		}
		return PetWorkItem{}, err
	}
	if domain.TurnStatus(status).Terminal() {
		return PetWorkItem{}, ErrPetRecheckOutsideWake
	}
	wakes, err := petWakesDeliveredTx(ctx, tx, taskID, batchID, turnID)
	if err != nil {
		return PetWorkItem{}, err
	}
	if len(wakes) == 0 {
		return PetWorkItem{}, ErrPetRecheckOutsideWake
	}
	shown, from, found := petShownVersion(wakes, key)
	items, err := petWorkItemsTx(ctx, tx, ` WHERE item_key=? AND absent_since=''`, key)
	if err != nil {
		return PetWorkItem{}, err
	}
	item, ok := items[key]
	switch {
	case !found:
		return PetWorkItem{}, ErrPetRecheckNotShown
	case !ok:
		return PetWorkItem{}, sql.ErrNoRows
	case item.Fingerprint != shown.Fingerprint || item.ChangedSeq > from.seq:
		// Changed since, or changed and back: the wake showed an earlier
		// occurrence of this version.
		return PetWorkItem{}, ErrPetRecheckStale
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO pet_work_rechecks(turn_id,item_key,fingerprint,inbox_id,observed_seq,next_check_at,created_at) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(turn_id,item_key) DO UPDATE SET fingerprint=excluded.fingerprint,inbox_id=excluded.inbox_id,
			observed_seq=excluded.observed_seq,next_check_at=excluded.next_check_at,created_at=excluded.created_at`,
		turnID, key, shown.Fingerprint, from.inboxID, from.seq, timeString(at), timeString(now)); err != nil {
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
	// The items were recorded by petWakeUncoveredTx before the inbox row.
	_, err = tx.ExecContext(ctx, `
		INSERT INTO pet_work_wakes(inbox_id,task_id,wake_kind,items_json,status,observed_at,observed_seq,created_at)
		VALUES(?,?,?,?,?,?,?,?)`, inbox.ID, inbox.TaskID, wake.Kind, string(data), PetWorkWakeQueued, timeString(observedAt), wake.ObservedSeq,
		timeString(inbox.CreatedAt))
	return err
}

// PetWorkWakeResult is the settled outcome of one tracked wake.
type PetWorkWakeResult struct {
	InboxID, Kind, Status, TurnID     string
	Items                             []domain.PetWakeItem
	Actions                           int
	CreatedAt, ObservedAt, ResolvedAt time.Time
	ObservedSeq                       int64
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
		type recheck struct {
			key, fingerprint, inboxID, at string
			seq                           int64
		}
		rows, err := tx.QueryContext(ctx, `SELECT item_key,fingerprint,inbox_id,observed_seq,next_check_at FROM pet_work_rechecks WHERE turn_id=?`, turnID)
		if err != nil {
			return err
		}
		var rechecks []recheck
		for rows.Next() {
			var item recheck
			if err := rows.Scan(&item.key, &item.fingerprint, &item.inboxID, &item.seq, &item.at); err != nil {
				rows.Close()
				return err
			}
			rechecks = append(rechecks, item)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		// The evidence is checked again now: a wake rolled back or moved to
		// another Turn after the recheck was registered no longer counts.
		delivered, err := petWakesDeliveredTx(ctx, tx, taskID, batchID, turnID)
		if err != nil {
			return err
		}
		handledAt := parseTime(finished)
		for _, item := range rechecks {
			if !petWakeShowed(delivered, item.inboxID, item.seq, item.key, item.fingerprint) {
				continue
			}
			current, err := petWorkItemsTx(ctx, tx, ` WHERE item_key=?`, item.key)
			if err != nil {
				return err
			}
			row, exists := current[item.key]
			if !exists || row.HandledSeq > item.seq {
				continue // a later observation's version is confirmed
			}
			if row.EventSeq > 0 && row.EventSeq >= item.seq || row.Fingerprint == item.fingerprint && row.ChangedSeq > item.seq {
				continue // asked about an earlier occurrence of this version
			}
			next, source, nextSet, nextSeq := item.at, PetWorkNextCheckAgent, timeString(handledAt), item.seq
			if row.NextCheckSource == PetWorkNextCheckReclaim && row.NextCheckSeq > item.seq {
				// Reclaimed after the wake was read: the one look is still
				// owed, whatever this Turn decided about the older version.
				next, source, nextSet, nextSeq = timeString(row.NextCheckAt), row.NextCheckSource, timeString(row.NextCheckSetAt), row.NextCheckSeq
			}
			// The failures belong to the current version; only clear them
			// when that is the version being deferred and no later
			// observation's failure set them.
			if _, err := tx.ExecContext(ctx, `
				UPDATE pet_work_items SET handled_fingerprint=?1,handled_at=?2,handled_turn_id=?3,disposition=?4,
					next_check_at=?5,next_check_source=?6,next_check_set_at=?7,handled_seq=?8,next_check_seq=?9,
					failures=CASE WHEN fingerprint=?1 AND failed_seq<=?8 THEN 0 ELSE failures END,
					retry_at=CASE WHEN fingerprint=?1 AND failed_seq<=?8 THEN '' ELSE retry_at END,updated_at=?2
				WHERE item_key=?10`, item.fingerprint, timeString(handledAt), turnID, PetWorkDispositionDeferred,
				next, source, nextSet, item.seq, nextSeq, item.key); err != nil {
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
	err = tx.QueryRowContext(ctx, `SELECT inbox_id,wake_kind,items_json,status,observed_at,observed_seq,created_at FROM pet_work_wakes WHERE inbox_id=?`, inboxID).
		Scan(&result.InboxID, &result.Kind, &itemsJSON, &status, &observed, &result.ObservedSeq, &created)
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
	case turn.inboxStatus == "claimed_in_turn":
		// Claimed for injection but never confirmed: the Turn did not
		// receive it. It returns to the queue when that Turn ends, and the
		// Turn that does receive it settles it.
		return PetWorkWakeResult{}, false, nil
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
			if err := backOffPetWorkItemsTx(ctx, tx, result.Items, result.ObservedSeq, turn.finished); err != nil {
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

// acknowledgePetWorkItemsTx confirms the versions the wake showed. Which
// decision wins is decided by observation numbers, not by the order wakes
// settle in: a confirmation of a later observation is never replaced; a
// recheck the pet asked for about this same observation (or a later one)
// keeps its time; a reclaim made after this wake's read keeps its one look.
// A wake that read an earlier occurrence of the current version records its
// confirmation, which does not confirm the current occurrence (Confirmed).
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
		if exists && (current.HandledSeq > wake.ObservedSeq || current.EventSeq > 0 && current.EventSeq >= wake.ObservedSeq) {
			continue
		}
		if exists && current.NextCheckSource == PetWorkNextCheckAgent && current.HandledSeq >= wake.ObservedSeq &&
			current.HandledFingerprint == item.Fingerprint {
			continue
		}
		disposition := PetWorkDispositionSeen
		if item.Subject != "" && targets[item.Subject] {
			disposition = PetWorkDispositionActed
		}
		next, source, nextSet, nextSeq := "", "", timeString(handledAt), wake.ObservedSeq
		if item.RecheckSeconds > 0 {
			next = timeString(handledAt.Add(time.Duration(item.RecheckSeconds) * time.Second))
			source = PetWorkNextCheckPolicy
		}
		if exists && current.NextCheckSource == PetWorkNextCheckReclaim && current.NextCheckSeq > wake.ObservedSeq {
			// Reclaimed after this wake read the item: it did not see the
			// reclaim, so the one look is still owed.
			next, source, nextSet, nextSeq = timeString(current.NextCheckAt), current.NextCheckSource, timeString(current.NextCheckSetAt), current.NextCheckSeq
		}
		stamp, seen := timeString(handledAt), timeString(wake.ObservedAt)
		if !exists {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO pet_work_items(item_key,kind,subject_id,label,reasons,fingerprint,first_seen_at,last_seen_at,changed_at,
					handled_fingerprint,handled_at,handled_turn_id,disposition,next_check_at,next_check_source,next_check_set_at,
					seen_seq,handled_seq,next_check_seq,updated_at,changed_seq)
				SELECT ?1,?2,?3,?4,?5,?6,?7,?7,?7,?6,?8,?9,?10,?11,?12,?8,?13,?13,?13,?8,boundary
				FROM (SELECT COALESCE((SELECT event_seq+1 FROM pet_work_events WHERE item_key=?1),0) AS boundary)
				WHERE boundary<=?13`,
				item.Key, item.Kind, item.Subject, item.Label, item.Reason, item.Fingerprint, seen,
				stamp, wake.TurnID, disposition, next, source, wake.ObservedSeq); err != nil {
				return err
			}
			continue
		}
		// The backoff belongs to the current version; a late confirmation
		// of an older one leaves it alone, and so does a confirmation of an
		// observation older than the failure that set it.
		if _, err := tx.ExecContext(ctx, `
			UPDATE pet_work_items SET handled_fingerprint=?1,handled_at=?2,handled_turn_id=?3,disposition=?4,
				next_check_at=?5,next_check_source=?6,next_check_set_at=?7,handled_seq=?10,next_check_seq=?11,
				failures=CASE WHEN fingerprint=?1 AND failed_seq<=?10 THEN 0 ELSE failures END,
				retry_at=CASE WHEN fingerprint=?1 AND failed_seq<=?10 THEN '' ELSE retry_at END,updated_at=?8
			WHERE item_key=?9`,
			item.Fingerprint, stamp, wake.TurnID, disposition, next, source, nextSet, stamp, item.Key, wake.ObservedSeq, nextSeq); err != nil {
			return err
		}
	}
	return nil
}

// backOffPetWorkItemsTx keeps the items pending but delays the retry, so a
// model that keeps failing does not burn the hourly budget on one item set.
// The backoff belongs to the version that failed: a failure that settles
// after the item already changed is not counted against the new version.
// It is also ordered by observation number, like confirmations: the failed
// wake (observation seq) adds no backoff once a later observation was
// confirmed or the Task was reclaimed after it (that look is owed now), or
// once a later observation's failure was counted. A wake that read an
// earlier occurrence of the same version (before ChangedSeq) did not show
// the current one, so its failure does not hold the current one back.
func backOffPetWorkItemsTx(ctx context.Context, tx *sql.Tx, items []domain.PetWakeItem, seq int64, finished time.Time) error {
	for _, item := range items {
		rows, err := petWorkItemsTx(ctx, tx, ` WHERE item_key=?`, item.Key)
		if err != nil {
			return err
		}
		current, exists := rows[item.Key]
		if !exists || current.Fingerprint != item.Fingerprint || current.ChangedSeq > seq || current.HandledSeq > seq || current.FailedSeq > seq ||
			current.NextCheckSource == PetWorkNextCheckReclaim && current.NextCheckSeq > seq {
			continue
		}
		failures := current.Failures + 1
		delay := petWorkRetryBase << min(failures-1, 4)
		if delay > petWorkRetryMax {
			delay = petWorkRetryMax
		}
		if _, err := tx.ExecContext(ctx, `UPDATE pet_work_items SET failures=?,retry_at=?,failed_seq=?,updated_at=? WHERE item_key=?`,
			failures, timeString(finished.Add(delay)), seq, timeString(finished), item.Key); err != nil {
			return err
		}
	}
	return nil
}

// PetWorkWakeForTurn returns the tracked wake a Turn answered, if any.
func (s *Store) PetWorkWakeForTurn(ctx context.Context, taskID, turnID, batchID string) (PetWorkWakeResult, error) {
	var result PetWorkWakeResult
	var itemsJSON, observed, created, resolved string
	err := s.db.QueryRowContext(ctx, `
		SELECT w.inbox_id,w.wake_kind,w.items_json,w.status,w.turn_id,w.actions,w.observed_at,w.observed_seq,w.created_at,w.resolved_at
		FROM pet_work_wakes w JOIN agent_inbox i ON i.id=w.inbox_id
		WHERE w.task_id=? AND i.task_id=? AND ((?<>'' AND i.batch_id=?) OR w.turn_id=?)
		ORDER BY w.created_at DESC LIMIT 1`, taskID, taskID, batchID, batchID, turnID).
		Scan(&result.InboxID, &result.Kind, &itemsJSON, &result.Status, &result.TurnID, &result.Actions, &observed, &result.ObservedSeq, &created, &resolved)
	if err != nil {
		return PetWorkWakeResult{}, err
	}
	result.CreatedAt, result.ObservedAt, result.ResolvedAt = parseTime(created), petWakeObservedAt(observed, created), parseTime(resolved)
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
// a forgotten one comes back as new anyway. seq numbers the reclaim among
// the observations (zero takes the next one): only a wake that read the item
// after it settles the look.
func (s *Store) ReclaimPetTask(ctx context.Context, taskID, itemKey, actor string, at time.Time, seq int64) (bool, error) {
	seq, err := s.petWorkSeqOrNext(ctx, seq)
	if err != nil {
		return false, err
	}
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
		if _, err := tx.ExecContext(ctx, `UPDATE pet_work_items SET next_check_at=?1,next_check_source=?2,next_check_set_at=?1,updated_at=?1,
			next_check_seq=?4 WHERE item_key=?3`, timeString(at), PetWorkNextCheckReclaim, itemKey, seq); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}
