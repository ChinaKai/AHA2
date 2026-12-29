package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func (s *Store) migrateFeishuWebhookWake(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=211)").Scan(&applied); err != nil || applied {
		return err
	}
	if _, err = tx.ExecContext(ctx, `
 ALTER TABLE channel_feishu_webhooks ADD COLUMN wake_bot_id TEXT NOT NULL DEFAULT '';
 INSERT INTO schema_migrations(version,applied_at) VALUES(211,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}

// v211 stored a generic external ID, which could have been a user_id.
// Never infer Open ID provenance from an old string or restore an old wake.
func (s *Store) migrateFeishuWakeProof(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=212)").Scan(&applied); err != nil || applied {
		return err
	}
	if _, err = tx.ExecContext(ctx, `
 ALTER TABLE channel_feishu_webhooks ADD COLUMN wake_binding_id TEXT NOT NULL DEFAULT '';
 ALTER TABLE channel_conversation_members ADD COLUMN feishu_bot_app_id TEXT NOT NULL DEFAULT '';
 UPDATE channel_feishu_webhooks SET wake_bot_id='',wake_binding_id='',revision=lower(hex(randomblob(16))) WHERE wake_bot_id<>'';
 CREATE INDEX idx_feishu_group_message ON channel_inbox_dedup(instance_id,
    json_extract(normalized_payload_json,'$.external_chat_id'),
    json_extract(normalized_payload_json,'$.external_message_id'))
    WHERE event_type='message' AND json_extract(normalized_payload_json,'$.chat_type')='group';
 INSERT INTO schema_migrations(version,applied_at) VALUES(212,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}

type FeishuWakeBot struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// A provider directory sync omits bots. Only use actual observations from
// active conversations in this group, including earlier dual mentions.
const wakeCandidatesSQL = `SELECT DISTINCT l.external_user_id,l.display_name
 FROM channel_conversations c
 JOIN channel_endpoints e ON e.id=c.endpoint_id AND e.instance_id=c.instance_id AND e.kind='group_digital_human' AND e.enabled=1
 JOIN channel_conversation_members m ON m.conversation_id=c.id AND m.is_bot=1 AND m.source='observed' AND m.observed_at<>''
 JOIN channel_identity_links l ON l.id=m.identity_link_id AND l.instance_id=c.instance_id AND l.status='active' AND l.role='participant'
 WHERE c.instance_id=? AND c.external_chat_id=? AND c.status='active' AND l.external_user_id<>? AND m.feishu_bot_app_id=? `

func wakeScope(ctx context.Context, q rowQueryer, h FeishuWebhook) (string, bool, error) {
	var config string
	var receiving bool
	err := q.QueryRowContext(ctx, `SELECT i.config_json,EXISTS(
 SELECT 1 FROM channel_feishu_groups g WHERE g.instance_id=i.id AND g.chat_id=? AND g.receive_all_messages=1
 AND (g.provider_listed=1 OR NOT EXISTS(SELECT 1 FROM channel_plugin_commands WHERE instance_id=i.id AND kind=? AND state='completed')))
 FROM channel_instances i
 WHERE i.id=? AND i.app_id=? AND i.app_id<>'' AND i.retired_at='' AND i.status IN ('ready','degraded')
 AND i.credential_configured=1 AND i.credential_ref<>''
 AND EXISTS(SELECT 1 FROM channel_plugins p WHERE p.id=i.plugin_id AND p.provider_key='feishu' AND p.enabled=1)
 AND `+feishuBotBindingSQL,
		h.ChatID, FeishuGroupRefreshCommand, h.InstanceID, h.AppID).Scan(&config, &receiving)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	cfg := decodeJSON(config, map[string]any{})
	self, _ := cfg["runtime_bot_open_id"].(string)
	if !ValidFeishuOpenID(self) {
		return "", false, nil
	}
	return self, receiving && domain.FeishuFullGroupMessagesEnabled(cfg), nil
}

func (s *Store) loadWakeOptions(ctx context.Context, h *FeishuWebhook) error {
	self, receiving, err := wakeScope(ctx, s.db, *h)
	if err != nil || self == "" {
		return err
	}
	h.WakeAvailable = receiving && h.Configured && h.Verified && h.Mode != "app"
	rows, err := s.db.QueryContext(ctx, wakeCandidatesSQL+" ORDER BY l.display_name,l.external_user_id", h.InstanceID, h.ChatID, self, h.AppID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var bot FeishuWakeBot
		if err := rows.Scan(&bot.ID, &bot.Name); err != nil {
			return err
		}
		if ValidFeishuOpenID(bot.ID) {
			h.WakeBots = append(h.WakeBots, bot)
		}
	}
	return rows.Err()
}

func validWakeBinding(ctx context.Context, q rowQueryer, h FeishuWebhook) (bool, error) {
	if !ValidFeishuOpenID(h.WakeBotID) || !h.Verified || h.SecretRef == "" || h.Fingerprint == "" || (h.Mode != "auto" && h.Mode != "webhook") {
		return false, nil
	}
	self, ok, err := wakeScope(ctx, q, h)
	if err != nil || !ok {
		return false, err
	}
	var observed bool
	err = q.QueryRowContext(ctx, "SELECT EXISTS("+wakeCandidatesSQL+" AND l.external_user_id=?)", h.InstanceID, h.ChatID, self, h.AppID, h.WakeBotID).Scan(&observed)
	return observed, err
}

// These hints let the plugin retain attachments and quoted messages. They
// never grant access and are rechecked against current settings at ingress.
func (s *Store) FeishuWakeHints(ctx context.Context, i domain.ChannelInstance) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT w.chat_id,w.wake_bot_id FROM channel_feishu_webhooks w
 JOIN channel_feishu_groups g ON g.instance_id=w.instance_id AND g.chat_id=w.chat_id AND g.receive_all_messages=1
 WHERE w.instance_id=? AND w.app_id=? AND w.verified=1 AND w.mode<>'app' AND w.wake_bot_id<>'' AND w.wake_binding_id<>''`, i.ID, i.AppID)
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
		if ValidFeishuOpenID(id) {
			hints[chat] = id
		}
	}
	return hints, rows.Err()
}

func (s *Store) FeishuWakeHook(ctx context.Context, instance, chat, app, bot string) (FeishuWebhook, bool, error) {
	return feishuWakeHook(ctx, s.db, instance, chat, app, bot)
}

func feishuWakeHook(ctx context.Context, q rowQueryer, instance, chat, app, bot string) (FeishuWebhook, bool, error) {
	h, err := readHook(ctx, q, instance, chat)
	if err != nil || h.AppID != app || h.WakeBotID != bot || h.WakeBindingID == "" {
		return FeishuWebhook{}, false, err
	}
	ok, err := validWakeBinding(ctx, q, h)
	return h, ok, err
}

func checkFeishuWake(ctx context.Context, q rowQueryer, instance, chat, app, bot, binding string) error {
	h, ok, err := feishuWakeHook(ctx, q, instance, chat, app, bot)
	if err != nil {
		return err
	}
	if !ok || binding == "" || binding != h.WakeBindingID {
		return ErrChannelGroupNotAllowed
	}
	return nil
}

// Invalidate even if the owner later switches back to the old application.
func clearFeishuWakeBindings(ctx context.Context, tx *sql.Tx, instance string) error {
	_, err := tx.ExecContext(ctx, `UPDATE channel_feishu_webhooks SET wake_bot_id='',wake_binding_id='',revision=lower(hex(randomblob(16))) WHERE instance_id=? AND wake_bot_id<>''`, instance)
	return err
}

// A top-level host mention is an owner_message without a topic batch. Check
// its original receipt both at enqueue and at the actual claim (live or next
// Turn). A permission continuation only references the receipt for replies.
func checkHostWakeItem(ctx context.Context, tx *sql.Tx, item domain.AgentInboxItem) error {
	id := stringValue(item.Payload["channel_receipt_id"])
	if id == "" || item.MessageID == "" {
		return nil
	}
	return checkHostWakeReceipt(ctx, tx, id, item.MessageID)
}

func checkHostWakeReceipt(ctx context.Context, tx *sql.Tx, id, message string) error {
	var instance, chat, app, bot, binding, ownerID string
	err := tx.QueryRowContext(ctx, `SELECT instance_id,
 COALESCE(json_extract(normalized_payload_json,'$.external_chat_id'),''),
 COALESCE(json_extract(normalized_payload_json,'$.feishu_wake.app_id'),''),
 COALESCE(json_extract(normalized_payload_json,'$.feishu_wake.bot_id'),''),
 COALESCE(json_extract(normalized_payload_json,'$.feishu_wake.binding_id'),''),
 COALESCE(json_extract(normalized_payload_json,'$.owner_wake_id'),'')
 FROM channel_inbox_dedup WHERE id=? AND aha_message_id=?
 AND (json_type(normalized_payload_json,'$.feishu_wake')='object' OR json_extract(normalized_payload_json,'$.mentioned_owner')=1)`, id, message).Scan(&instance, &chat, &app, &bot, &binding, &ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if ownerID != "" {
		return checkFeishuOwnerWake(ctx, tx, instance, chat, ownerID)
	}
	return checkFeishuWake(ctx, tx, instance, chat, app, bot, binding)
}
