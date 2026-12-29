package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func (s *Store) migrateFeishuWebhooks(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=197)`).Scan(&applied); err != nil || applied {
		return err
	}
	_, err = tx.ExecContext(ctx, `
 CREATE TABLE channel_feishu_webhooks(
   instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
   chat_id TEXT NOT NULL, app_id TEXT NOT NULL, revision TEXT NOT NULL,
   mode TEXT NOT NULL CHECK(mode IN ('app','auto','webhook')), topics INTEGER NOT NULL,
   secret_ref TEXT NOT NULL, fingerprint TEXT NOT NULL, signed INTEGER NOT NULL,
   verified INTEGER NOT NULL, challenge TEXT NOT NULL, expires_ms INTEGER NOT NULL,
   last_result TEXT NOT NULL, last_failure TEXT NOT NULL, last_at TEXT NOT NULL,
   PRIMARY KEY(instance_id,chat_id)
 );
 CREATE UNIQUE INDEX idx_feishu_hook_binding ON channel_feishu_webhooks(instance_id,fingerprint) WHERE fingerprint<>'';
 CREATE TABLE channel_feishu_quota(scope TEXT PRIMARY KEY, month TEXT NOT NULL);
 CREATE TABLE channel_feishu_hook_rate(fingerprint TEXT PRIMARY KEY, next_ms INTEGER NOT NULL);
 ALTER TABLE channel_delivery_attempts ADD COLUMN hook_revision TEXT NOT NULL DEFAULT '';
 ALTER TABLE channel_delivery_attempts ADD COLUMN transport TEXT NOT NULL DEFAULT '';
 ALTER TABLE channel_delivery_attempts ADD COLUMN app_error TEXT NOT NULL DEFAULT '';
 ALTER TABLE channel_delivery_attempts ADD COLUMN certainty TEXT NOT NULL DEFAULT '';
 INSERT INTO schema_migrations(version,applied_at) VALUES(197,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`)
	if err != nil {
		return err
	}
	return tx.Commit()
}

const FeishuMonthLimit = "feishu_monthly_quota_exceeded"

// Only an authoritative provider tenant ID permits sharing the signal between
// instances. Scanner IDs, brand names and group IDs are not tenant IDs.
func quotaScope(i domain.ChannelInstance) string {
	if i.ProviderTenantID != "" {
		return "tenant:" + i.ProviderTenantID
	}
	return "instance:" + i.ID + ":" + i.AppID
}

func feishuMonth(now time.Time) string {
	return now.In(time.FixedZone("CST", 8*3600)).Format("2006-01")
}

type FeishuWebhook struct {
	WakeBindingID string          `json:"-"`
	WakeBotID     string          `json:"wake_bot_id"`
	WakeAvailable bool            `json:"wake_available"`
	WakeBots      []FeishuWakeBot `json:"wake_bots,omitempty"`

	Mode         string `json:"mode"`
	Topics       bool   `json:"topics"`
	Revision     string `json:"revision"`
	Configured   bool   `json:"configured"`
	Signed       bool   `json:"signed"`
	Verified     bool   `json:"verified"`
	AwaitingCode bool   `json:"awaiting_code"`
	Limited      bool   `json:"limited"`
	Shared       bool   `json:"shared"`
	Ready        bool   `json:"ready"`
	LastResult   string `json:"last_result"`
	LastFailure  string `json:"last_failure"`
	LastAt       string `json:"last_at"`
	InstanceID   string `json:"-"`
	ChatID       string `json:"-"`
	AppID        string `json:"-"`
	SecretRef    string `json:"-"`
	Fingerprint  string `json:"-"`
	Challenge    string `json:"-"`
	ExpiresMS    int64  `json:"-"`

	CleanupFailed bool `json:"cleanup_failed,omitempty"` // Save response only, never persisted.
}

func readHook(ctx context.Context, q rowQueryer, instance, chat string) (FeishuWebhook, error) {
	h := FeishuWebhook{InstanceID: instance, ChatID: chat, Mode: "app"}
	err := q.QueryRowContext(ctx, `SELECT app_id,revision,mode,topics,secret_ref,fingerprint,signed,verified,challenge,expires_ms,last_result,last_failure,last_at,wake_bot_id,wake_binding_id
 FROM channel_feishu_webhooks WHERE instance_id=? AND chat_id=?`, instance, chat).Scan(&h.AppID, &h.Revision, &h.Mode, &h.Topics, &h.SecretRef, &h.Fingerprint, &h.Signed, &h.Verified, &h.Challenge, &h.ExpiresMS, &h.LastResult, &h.LastFailure, &h.LastAt, &h.WakeBotID, &h.WakeBindingID)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	h.Configured = h.SecretRef != ""
	return h, err
}

func ownerHookInstance(ctx context.Context, q rowQueryer, owner, instance, chat string) (domain.ChannelInstance, error) {
	var i domain.ChannelInstance
	err := q.QueryRowContext(ctx, `SELECT i.id,i.app_id,i.provider_tenant_id,i.status FROM channel_instances i
 JOIN channel_plugins p ON p.id=i.plugin_id AND p.provider_key='feishu'
 WHERE i.id=? AND i.owner_id=? AND i.retired_at='' AND (
 EXISTS(SELECT 1 FROM channel_feishu_groups WHERE instance_id=i.id AND chat_id=? AND provider_listed=1)
 OR EXISTS(SELECT 1 FROM channel_conversations c JOIN channel_endpoints e ON e.id=c.endpoint_id WHERE c.instance_id=i.id AND c.external_chat_id=? AND c.status='active' AND e.kind='group_digital_human')
 OR EXISTS(SELECT 1 FROM channel_feishu_webhooks WHERE instance_id=i.id AND chat_id=?))`, instance, owner, chat, chat, chat).Scan(&i.ID, &i.AppID, &i.ProviderTenantID, &i.Status)
	return i, err
}

// OwnerFeishuLimited uses the existing verified quota scope without
// exposing webhook configuration or assuming a fallback is available.
func (s *Store) OwnerFeishuLimited(ctx context.Context, owner, instance string, now time.Time) (bool, error) {
	var i domain.ChannelInstance
	err := s.db.QueryRowContext(ctx, `SELECT i.id,i.app_id,i.provider_tenant_id FROM channel_instances i
 JOIN channel_plugins p ON p.id=i.plugin_id AND p.provider_key='feishu'
 WHERE i.id=? AND i.owner_id=? AND i.retired_at=''`, instance, owner).Scan(&i.ID, &i.AppID, &i.ProviderTenantID)
	if err != nil {
		return false, err
	}
	var limited bool
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM channel_feishu_quota WHERE scope=? AND month=?)`, quotaScope(i), feishuMonth(now)).Scan(&limited)
	return limited, err
}

func (s *Store) OwnerFeishuWebhook(ctx context.Context, owner, instance, chat string, now time.Time) (FeishuWebhook, error) {
	i, err := ownerHookInstance(ctx, s.db, owner, instance, chat)
	if err != nil {
		return FeishuWebhook{}, err
	}
	h, err := readHook(ctx, s.db, instance, chat)
	if err != nil {
		return h, err
	}
	if h.AppID != i.AppID {
		h.Verified = false
		h.WakeBotID = ""
		h.Challenge = ""
	}
	h.AppID = i.AppID
	h.AwaitingCode = h.Challenge != "" && h.ExpiresMS > now.UnixMilli()
	h.Shared = i.ProviderTenantID != ""
	if err := s.loadWakeOptions(ctx, &h); err != nil {
		return FeishuWebhook{}, err
	}
	h.Ready = i.Status == "ready" || i.Status == "degraded"
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM channel_feishu_quota WHERE scope=? AND month=?)`, quotaScope(i), feishuMonth(now)).Scan(&h.Limited)
	return h, err
}

// A random revision also protects a newly recreated binding from an old
// confirmation dialog. Credentials are immutable references, swapped by CAS.
func (s *Store) SaveFeishuWebhook(ctx context.Context, owner string, h *FeishuWebhook, reset bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	i, err := ownerHookInstance(ctx, tx, owner, h.InstanceID, h.ChatID)
	if err != nil {
		return err
	}
	old, err := readHook(ctx, tx, h.InstanceID, h.ChatID)
	if err != nil {
		return err
	}
	if old.Revision != h.Revision || i.AppID != h.AppID {
		return ErrChannelRevision
	}
	if reset {
		if _, err = tx.ExecContext(ctx, `DELETE FROM channel_feishu_quota WHERE scope=?`, quotaScope(i)); err != nil {
			return err
		}
		return tx.Commit()
	}
	if !h.Verified || old.SecretRef != h.SecretRef || old.AppID != h.AppID || h.Mode == "app" {
		h.WakeBotID = ""
	} else if h.WakeBotID != "" {
		ok, err := validWakeBinding(ctx, tx, *h)
		if err != nil {
			return err
		}
		if !ok || !old.Verified {
			return ErrChannelRevision
		}
	}
	// Keep the wake lifetime independent of outbound settings revisions.
	h.WakeBindingID = old.WakeBindingID
	if h.WakeBotID == "" {
		h.WakeBindingID = ""
	} else if old.WakeBotID != h.WakeBotID || old.WakeBindingID == "" {
		h.WakeBindingID = domain.NewID("wake")
	}
	h.Revision = domain.NewID("hook")
	_, err = tx.ExecContext(ctx, `INSERT INTO channel_feishu_webhooks(instance_id,chat_id,app_id,revision,mode,topics,secret_ref,fingerprint,signed,verified,challenge,expires_ms,last_result,last_failure,last_at,wake_bot_id,wake_binding_id)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(instance_id,chat_id) DO UPDATE SET
 app_id=excluded.app_id,revision=excluded.revision,mode=excluded.mode,topics=excluded.topics,secret_ref=excluded.secret_ref,
 fingerprint=excluded.fingerprint,signed=excluded.signed,verified=excluded.verified,challenge=excluded.challenge,expires_ms=excluded.expires_ms,
 last_result=excluded.last_result,last_failure=excluded.last_failure,last_at=excluded.last_at,wake_bot_id=excluded.wake_bot_id,wake_binding_id=excluded.wake_binding_id`,
		h.InstanceID, h.ChatID, h.AppID, h.Revision, h.Mode, h.Topics, h.SecretRef, h.Fingerprint, h.Signed, h.Verified, h.Challenge, h.ExpiresMS, h.LastResult, h.LastFailure, h.LastAt, h.WakeBotID, h.WakeBindingID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// Rate reservations survive restarts and include owner tests and deliveries.
// One request per 610ms stays below both 5/s and 100/min even across instances.
func (s *Store) ReserveFeishuHookPost(ctx context.Context, p *FeishuHookDelivery, at time.Time) (time.Duration, error) {
	return s.ReserveFeishuHookPostWithClock(ctx, p, func() time.Time { return at })
}

// ReserveFeishuHookPostWithClock checks the lease and rate window after
// waiting for the writer, just before the non-idempotent POST.
func (s *Store) ReserveFeishuHookPostWithClock(ctx context.Context, p *FeishuHookDelivery, clock func() time.Time) (time.Duration, error) {
	h, id, lease := p.Hook, p.ID, p.LeaseID
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var valid bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM channel_feishu_webhooks w
 JOIN channel_instances i ON i.id=w.instance_id AND i.app_id=w.app_id AND i.retired_at='' AND i.status IN ('ready','degraded')
 JOIN channel_plugins p ON p.id=i.plugin_id AND p.enabled=1
 WHERE w.instance_id=? AND w.chat_id=? AND w.revision=? AND w.fingerprint=? AND w.mode<>'app' AND (?='' OR w.verified=1)
 AND NOT EXISTS(SELECT 1 FROM channel_plugin_commands WHERE instance_id=i.id AND kind=? AND state='completed'
 AND NOT EXISTS(SELECT 1 FROM channel_feishu_groups g WHERE g.instance_id=i.id AND g.chat_id=w.chat_id AND g.provider_listed=1)))`,
		h.InstanceID, h.ChatID, h.Revision, h.Fingerprint, id, FeishuGroupRefreshCommand).Scan(&valid); err != nil {
		return 0, err
	}
	if !valid {
		return 0, ErrChannelRevision
	}
	at := clock().UTC()
	if id != "" {
		if err = validHookLease(ctx, tx, h, id, lease, "feishu_webhook", at); err != nil {
			return 0, err
		}
		ids, err := p.contacts(ctx, tx)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		if errors.Is(err, sql.ErrNoRows) || !slices.Equal(ids, p.MentionIDs) {
			return 0, ErrChannelRevision
		}
	}
	var next int64
	err = tx.QueryRowContext(ctx, `SELECT next_ms FROM channel_feishu_hook_rate WHERE fingerprint=?`, h.Fingerprint).Scan(&next)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if delay := next - at.UnixMilli(); delay > 0 {
		return time.Duration(delay) * time.Millisecond, nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO channel_feishu_hook_rate VALUES(?,?) ON CONFLICT(fingerprint) DO UPDATE SET next_ms=excluded.next_ms`, h.Fingerprint, at.UnixMilli()+610)
	if err != nil {
		return 0, err
	}
	return 0, tx.Commit()
}
