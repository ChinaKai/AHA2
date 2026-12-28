package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Aliases keep existing task references stable when two devices imported the
// same login independently. An empty local ID remembers a delete seen first.
func (s *Store) migrateNativeAccountSync(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=216)").Scan(&applied); err != nil || applied {
		return err
	}
	for _, table := range []string{"agy_accounts", "claude_accounts"} {
		cols, err := tableColumnsTx(ctx, tx, table)
		if err != nil {
			return err
		}
		for _, col := range []string{"credential_at", "label_at"} {
			if !cols[col] {
				if _, err := tx.ExecContext(ctx, "ALTER TABLE "+table+" ADD COLUMN "+col+" TEXT NOT NULL DEFAULT ''"); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, "UPDATE "+table+" SET "+col+"=updated_at"); err != nil {
					return err
				}
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS sync_native_aliases (
		kind TEXT NOT NULL, remote_id TEXT NOT NULL, local_id TEXT NOT NULL,
		PRIMARY KEY(kind,remote_id));
		INSERT INTO schema_migrations(version,applied_at) VALUES(216,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	return tx.Commit()
}

// NativeAccount is a local projection. CredentialRef never crosses the wire.
type NativeAccount struct {
	Kind, ID, Email, Label, Status              string
	CredentialRef                               string `json:"-"`
	Configured, Pending                         bool
	CreatedAt, UpdatedAt, CredentialAt, LabelAt time.Time
}

func nativeTable(kind string) (string, error) {
	switch kind {
	case "agy", "claude":
		return kind + "_accounts", nil
	default:
		return "", fmt.Errorf("invalid native account kind")
	}
}

func (s *Store) NativeAccounts(ctx context.Context, kind string) ([]NativeAccount, error) {
	table, err := nativeTable(kind)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,email,label,status,credential_ref,credential_configured,deletion_pending,
		created_at,updated_at,COALESCE(NULLIF(credential_at,''),updated_at),COALESCE(NULLIF(label_at,''),updated_at) FROM `+table+` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []NativeAccount
	for rows.Next() {
		item := NativeAccount{Kind: kind}
		var created, updated, credential, label string
		if err := rows.Scan(&item.ID, &item.Email, &item.Label, &item.Status, &item.CredentialRef, &item.Configured, &item.Pending, &created, &updated, &credential, &label); err != nil {
			return nil, err
		}
		if kind == "claude" && item.Status == "deleted" {
			item.Email = strings.TrimPrefix(item.Email, item.ID+":")
		}
		item.CreatedAt, item.UpdatedAt = parseTime(created), parseTime(updated)
		item.CredentialAt, item.LabelAt = parseTime(credential), parseTime(label)
		result = append(result, item)
	}
	return result, rows.Err()
}

// In-place OAuth refreshes need their own version. Last use, renaming and
// quota checks can all change updated_at without rotating credentials.
func (s *Store) NoteNativeRefresh(ctx context.Context, kind, id, ref string, at time.Time) error {
	table, err := nativeTable(kind)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE `+table+` SET credential_at=? WHERE id=? AND credential_ref=? AND status<>'deleted' AND deletion_pending=0`, timeString(at), id, ref)
	return err
}

func (s *Store) NativeAlias(ctx context.Context, kind, remote string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT local_id FROM sync_native_aliases WHERE kind=? AND remote_id=?`, kind, remote).Scan(&id)
	if err == sql.ErrNoRows {
		return remote, nil
	}
	return id, err
}

// SaveNativeSync commits an alias and the corresponding catalog change
// together. A concurrent local edit must win over the stale read.
func (s *Store) SaveNativeSync(ctx context.Context, kind, remote, local string, previous, update *NativeAccount) error {
	table, err := nativeTable(kind)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if remote != local {
		_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO sync_native_aliases(kind,remote_id,local_id) VALUES(?,?,?)`, kind, remote, local)
		if err != nil {
			return err
		}
	}
	var target string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT local_id FROM sync_native_aliases WHERE kind=? AND remote_id=?),?)`, kind, remote, remote).Scan(&target); err != nil {
		return err
	}
	if target != local {
		return fmt.Errorf("native account identity changed")
	}
	if update == nil {
		return tx.Commit()
	}
	v := *update
	if previous == nil {
		extra, values := "", ""
		if kind == "claude" {
			extra = ",org_name,subscription_type"
			values = ",'',''"
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO `+table+`(id,label,email,status,credential_ref,credential_configured,created_at,updated_at,credential_at,label_at`+extra+`)
			VALUES(?,?,?,?,?,1,?,?,?,?`+values+`)`, local, v.Label, v.Email, v.Status, v.CredentialRef, timeString(v.CreatedAt), timeString(v.UpdatedAt), timeString(v.CredentialAt), timeString(v.LabelAt))
	} else {
		var result sql.Result
		result, err = tx.ExecContext(ctx, `UPDATE `+table+` SET label=?,status=?,credential_ref=?,credential_configured=1,updated_at=?,credential_at=?,label_at=?
			WHERE id=? AND email=? AND status<>'deleted' AND deletion_pending=0 AND credential_ref=? AND updated_at=? AND COALESCE(NULLIF(credential_at,''),updated_at)=?`,
			v.Label, v.Status, v.CredentialRef, timeString(v.UpdatedAt), timeString(v.CredentialAt), timeString(v.LabelAt), local, previous.Email, previous.CredentialRef, timeString(previous.UpdatedAt), timeString(previous.CredentialAt))
		if err == nil {
			var n int64
			n, err = result.RowsAffected()
			if err == nil && n != 1 {
				return sql.ErrNoRows
			}
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// Remember an opaque alias even before the other device has sent its row ID.
// It must outlive credential deletion and rotation. A deliberate new login
// can take over the alias from a deleted row.
func (s *Store) RememberClaudeIdentity(ctx context.Context, key, id string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sync_native_aliases(kind,remote_id,local_id)
		VALUES('claude',?,?) ON CONFLICT(kind,remote_id) DO UPDATE SET local_id=excluded.local_id
		WHERE local_id<>excluded.local_id AND EXISTS(SELECT 1 FROM claude_accounts WHERE id=local_id AND status='deleted')`, key, id)
	return err
}
