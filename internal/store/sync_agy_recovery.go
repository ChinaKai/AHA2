package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// The old completion key only identified the scope. Bind it once to the
// settings present at upgrade. A later center or device gets its own walk.
func (s *Store) migrateAgyRecovery(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var done bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=217)").Scan(&done); err != nil || done {
		return err
	}
	_, err = tx.ExecContext(ctx, `
 CREATE TABLE IF NOT EXISTS sync_agy_recovery (
  id INTEGER PRIMARY KEY, scope TEXT NOT NULL, endpoint TEXT NOT NULL, device_id TEXT NOT NULL,
  through_seq INTEGER NOT NULL DEFAULT 0, after_seq INTEGER NOT NULL DEFAULT 0,
  page_size INTEGER NOT NULL DEFAULT 100, UNIQUE(scope,endpoint,device_id)
 );
 CREATE TABLE IF NOT EXISTS sync_agy_candidates (
  recovery_id INTEGER NOT NULL REFERENCES sync_agy_recovery(id) ON DELETE CASCADE,
  content_key TEXT NOT NULL, object_id TEXT NOT NULL, version INTEGER NOT NULL,
  ciphertext TEXT, attempted INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(recovery_id,content_key)
 );
 CREATE INDEX IF NOT EXISTS idx_agy_candidate_versions ON sync_agy_candidates(recovery_id,object_id,version);
 INSERT OR IGNORE INTO sync_agy_recovery(scope,endpoint,device_id)
 SELECT scope,endpoint,device_id FROM sync_settings AS s
 WHERE EXISTS (SELECT 1 FROM sync_applied WHERE scope=s.scope AND idempotency_key='local:agy-recovery:v1:'||s.scope);
 INSERT INTO schema_migrations(version,applied_at) VALUES(217,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`)
	if err != nil {
		return err
	}
	return tx.Commit()
}

type AgyRecovery struct {
	ID, After, Through int64
	PageSize           int
}

// Capture the last local receipt before ordinary sync installs any more.
// This rowid is used only within the run, never as a durable cursor.
func (s *Store) SyncAppliedWatermark(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(rowid),0) FROM sync_applied").Scan(&n)
	return n, err
}

func (s *Store) AgyRecovery(ctx context.Context, settings domain.SyncSettings) (AgyRecovery, error) {
	var p AgyRecovery
	err := s.db.QueryRowContext(ctx, `SELECT id,after_seq,through_seq,page_size FROM sync_agy_recovery WHERE scope=? AND endpoint=? AND device_id=?`, settings.Scope, settings.Endpoint, settings.DeviceID).Scan(&p.ID, &p.After, &p.Through, &p.PageSize)
	return p, err
}

func (s *Store) StartAgyRecovery(ctx context.Context, settings domain.SyncSettings, through, watermark int64, exclude map[string]bool) (AgyRecovery, error) {
	var p AgyRecovery
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO sync_agy_recovery(scope,endpoint,device_id,through_seq) VALUES(?,?,?,?)`, settings.Scope, settings.Endpoint, settings.DeviceID, through)
	if err != nil {
		return p, err
	}
	p.ID, err = result.LastInsertId()
	if err != nil {
		return p, err
	}
	p.Through, p.PageSize = through, 100
	if through > 0 {
		// The primary key prefix scan excludes delivery IDs and business rows.
		// A local upload ACK has no remote version. It cannot be an expired
		// remote grant consumed by an old handler.
		_, err = tx.ExecContext(ctx, `INSERT INTO sync_agy_candidates(recovery_id,content_key,object_id,version)
    SELECT ?,idempotency_key,object_id,CAST(remote_version AS INTEGER) FROM sync_applied
    WHERE idempotency_key GLOB 'secret_bundle:native-account-*' AND scope=? AND rowid<=?
    AND object_type='secret_bundle' AND CAST(remote_version AS INTEGER)>0`, p.ID, settings.Scope, watermark)
		if err != nil {
			return p, err
		}
		for id := range exclude {
			if _, err = tx.ExecContext(ctx, "DELETE FROM sync_agy_candidates WHERE recovery_id=? AND object_id=?", p.ID, id); err != nil {
				return p, err
			}
		}
	}
	return p, tx.Commit()
}

// Save encrypted matches and the read position together. A failed or stale
// writer cannot move the checkpoint past an uncommitted candidate.
func (s *Store) SaveAgyPage(ctx context.Context, p AgyRecovery, after int64, size int, matches []domain.SyncObject) (AgyRecovery, error) {
	old := p
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return old, err
	}
	defer tx.Rollback()
	for _, obj := range matches {
		// sync_applied keeps the first content key, but every delivery ID.
		// Another producer can publish identical content at a newer version.
		// Accept that version only with its own local delivery receipt.
		_, err = tx.ExecContext(ctx, `UPDATE sync_agy_candidates SET ciphertext=?1,version=?2
			WHERE recovery_id=?3 AND content_key=?4 AND object_id=?5
			AND ((version=?2 AND ciphertext IS NULL)
			  OR (version<?2 AND EXISTS (
			    SELECT 1 FROM sync_applied a JOIN sync_agy_recovery r ON r.scope=a.scope
			    WHERE r.id=?3 AND a.idempotency_key=?6 AND a.object_type='secret_bundle'
			    AND a.object_id=?5 AND a.remote_version=?2)))`,
			string(obj.Payload), obj.RemoteVersion, p.ID, obj.IdempotencyKey, obj.ID, obj.EventID)
		if err != nil {
			return old, err
		}
	}
	if err = p.advance(ctx, tx, after, size); err != nil {
		return old, err
	}
	if err = tx.Commit(); err != nil {
		return old, err
	}
	return p, nil
}

func (p *AgyRecovery) advance(ctx context.Context, tx *sql.Tx, after int64, size int) error {
	if after < p.After || after > p.Through || size < 1 || size > 100 {
		return errors.New("invalid recovery position")
	}
	res, err := tx.ExecContext(ctx, `UPDATE sync_agy_recovery SET after_seq=?,page_size=? WHERE id=? AND after_seq=? AND page_size=?`, after, size, p.ID, p.After, p.PageSize)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("recovery position changed")
	}
	p.After, p.PageSize = after, size
	return nil
}

// An encrypted deletion uses its own object ID. Consult the receipt too,
// even if an older handler did not leave a local row or alias.
func (s *Store) HasNativeReceipt(ctx context.Context, scope, id string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sync_applied WHERE idempotency_key GLOB ?
		AND scope=? AND object_type='secret_bundle' AND object_id=?)`, "secret_bundle:"+id+":*", scope, id).Scan(&found)
	return found, err
}

// Read at most two versions at a time. Incomplete groups cannot authorize a
// renewal. Failed groups go behind untried groups, including after a restart.
func (s *Store) AgyRecoveryBatch(ctx context.Context, id, started int64) ([]domain.SyncObject, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT object_id,content_key,version,ciphertext FROM sync_agy_candidates
 WHERE recovery_id=? AND object_id=(
  SELECT object_id FROM sync_agy_candidates WHERE recovery_id=? GROUP BY object_id
  HAVING count(*)=count(ciphertext) AND max(attempted)<?
  ORDER BY max(attempted),object_id LIMIT 1)
 ORDER BY version LIMIT 2`, id, id, started)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var objects []domain.SyncObject
	for rows.Next() {
		obj := domain.SyncObject{Type: "secret_bundle", Operation: "upsert"}
		var version int64
		var data string
		if err := rows.Scan(&obj.ID, &obj.IdempotencyKey, &version, &data); err != nil {
			return nil, err
		}
		obj.RemoteVersion = strconv.FormatInt(version, 10)
		obj.Payload = []byte(data)
		objects = append(objects, obj)
	}
	return objects, rows.Err()
}

// Retain the selected ciphertext with the highest conditional-write version.
// The other version can be discarded only after both have been authenticated.
func (s *Store) MergeAgyCandidates(ctx context.Context, id int64, keep, drop domain.SyncObject) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM sync_agy_candidates WHERE recovery_id=? AND content_key=? AND version=?`, id, drop.IdempotencyKey, drop.RemoteVersion)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("recovery candidate changed")
	}
	res, err = tx.ExecContext(ctx, `UPDATE sync_agy_candidates SET version=max(version,CAST(? AS INTEGER)) WHERE recovery_id=? AND content_key=? AND version=?`, drop.RemoteVersion, id, keep.IdempotencyKey, keep.RemoteVersion)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("recovery candidate changed")
	}
	return tx.Commit()
}

func (s *Store) FinishAgyCandidate(ctx context.Context, id int64, obj domain.SyncObject, retryAt int64) error {
	if retryAt != 0 {
		_, err := s.db.ExecContext(ctx, `UPDATE sync_agy_candidates SET attempted=? WHERE recovery_id=? AND object_id=?`, retryAt, id, obj.ID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM sync_agy_candidates WHERE recovery_id=? AND content_key=? AND version=?`, id, obj.IdempotencyKey, obj.RemoteVersion)
	return err
}

func (s *Store) AgyRecoveryRemaining(ctx context.Context, id int64) (pending, missing bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT count(*)>0,count(*)>count(ciphertext) FROM sync_agy_candidates WHERE recovery_id=?`, id).Scan(&pending, &missing)
	return
}
