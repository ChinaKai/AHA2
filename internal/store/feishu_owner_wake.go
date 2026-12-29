package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func (s *Store) migrateFeishuOwnerWake(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=220)`).Scan(&applied); err != nil || applied {
		return err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('channel_feishu_groups') WHERE name='wake_on_owner_mention')`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE channel_feishu_groups ADD COLUMN wake_on_owner_mention INTEGER NOT NULL DEFAULT 0 CHECK(wake_on_owner_mention IN (0,1))`); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `
 INSERT INTO schema_migrations(version,applied_at) VALUES(220,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}

// Use the same active identity and permission checks for bootstrap, ingress
// and queued receipts. Only a direct bot mention may bypass full reception.
const feishuOwnerWakeGroups = `
 FROM channel_feishu_groups g
 JOIN channel_instances i ON i.id=g.instance_id AND i.retired_at=''
 JOIN channel_plugins p ON p.id=i.plugin_id AND p.provider_key='feishu'
 JOIN channel_identity_links o ON o.instance_id=i.id AND o.owner_id=i.owner_id
   AND o.role='owner' AND o.status='active' AND trim(o.external_user_id)<>''
 WHERE g.instance_id=? AND g.receive_all_messages=1
 AND json_type(i.config_json,'$.channel_permission_ids')='array'
 AND EXISTS (SELECT 1 FROM json_each(i.config_json,'$.channel_permission_ids') WHERE value=?)`

func (s *Store) SetFeishuGroupOwnerWake(ctx context.Context, instance, owner, chat string, enabled bool, at time.Time) (domain.FeishuGroup, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.FeishuGroup{}, false, err
	}
	defer tx.Rollback()
	var previous bool
	if err := tx.QueryRowContext(ctx, `SELECT g.wake_on_owner_mention`+feishuOwnerWakeGroups+` AND g.chat_id=? AND i.owner_id=?`, instance, domain.FeishuFullGroupPermission, chat, owner).Scan(&previous); err != nil {
		return domain.FeishuGroup{}, false, err
	}
	if previous != enabled {
		if _, err := tx.ExecContext(ctx, `UPDATE channel_feishu_groups SET wake_on_owner_mention=?,updated_at=?,updated_by=? WHERE instance_id=? AND chat_id=?`, enabled, timeString(at), owner, instance, chat); err != nil {
			return domain.FeishuGroup{}, false, err
		}
	}
	group, err := scanFeishuGroup(tx.QueryRowContext(ctx, `SELECT `+feishuGroupColumns+` FROM channel_feishu_groups WHERE instance_id=? AND chat_id=?`, instance, chat))
	if err != nil {
		return domain.FeishuGroup{}, false, err
	}
	return group, previous != enabled, tx.Commit()
}

func (s *Store) FeishuOwnerWakeHints(ctx context.Context, instance string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT g.chat_id,o.external_user_id`+feishuOwnerWakeGroups+` AND g.wake_on_owner_mention=1`, instance, domain.FeishuFullGroupPermission)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hints := map[string]string{}
	for rows.Next() {
		var chat, id string
		if err := rows.Scan(&chat, &id); err != nil {
			return nil, err
		}
		hints[chat] = id
	}
	return hints, rows.Err()
}

func feishuWakeOwner(ctx context.Context, q rowQueryer, instance, chat string) (string, error) {
	var id string
	err := q.QueryRowContext(ctx, `SELECT o.external_user_id`+feishuOwnerWakeGroups+` AND g.wake_on_owner_mention=1 AND g.chat_id=?`, instance, domain.FeishuFullGroupPermission, chat).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func (s *Store) FeishuOwnerWakeEnabled(ctx context.Context, instance, chat string) bool {
	id, err := feishuWakeOwner(ctx, s.db, instance, chat)
	return err == nil && id != ""
}

func (s *Store) FeishuOwnerMention(ctx context.Context, e domain.ChannelInboundEnvelope) (string, error) {
	if e.MentionedBot || len(e.Mentions) == 0 {
		return "", nil
	}
	id, err := feishuWakeOwner(ctx, s.db, e.InstanceID, e.ExternalChatID)
	if err != nil || id == "" || id == "@all" || id == "@_all" {
		return "", err
	}
	for _, m := range e.Mentions {
		if !m.IsBot && m.FeishuBotAppID == "" && m.Key != "@_all" && m.Key != "@all" && m.ExternalUserID == id {
			return id, nil
		}
	}
	return "", nil
}

func checkFeishuOwnerWake(ctx context.Context, q rowQueryer, instance, chat, expected string) error {
	id, err := feishuWakeOwner(ctx, q, instance, chat)
	if err != nil {
		return err
	}
	if id == "" || id != expected {
		return ErrChannelGroupNotAllowed
	}
	return nil
}
