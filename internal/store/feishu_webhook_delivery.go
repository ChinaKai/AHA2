package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// A webhook never receives a plugin-supplied destination, payload or secret.
// Reconstruct the authorized text from this lease and the original source.
type FeishuHookDelivery struct {
	Hook                       FeishuWebhook
	ID, LeaseID, Text, Failure string
	Question                   *domain.ChannelInboundEnvelope
	MentionIDs                 []string
}

func (s *Store) PrepareFeishuHook(ctx context.Context, instance, id, lease string, monthly bool, requestID string, now time.Time) (*FeishuHookDelivery, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var i domain.ChannelInstance
	var revision, chat, endpoint, transport, kind, source, task, round, conversation, route, payload string
	var attempts int
	err = tx.QueryRowContext(ctx, `SELECT i.id,i.app_id,i.provider_tenant_id,c.external_chat_id,e.kind,a.transport,a.hook_revision,
   src.event_type,src.semantic_payload_json,src.task_id,src.round_id,c.id,COALESCE(sub.route_id,''),d.semantic_payload_json,d.attempts
 FROM channel_delivery_outbox d
 JOIN channel_delivery_attempts a ON a.delivery_id=d.id AND a.lease_id=d.lease_id
 JOIN channel_instances i ON i.id=d.instance_id
 JOIN channel_plugins p ON p.id=i.plugin_id AND p.provider_key='feishu'
 JOIN channel_conversations c ON c.id=d.conversation_id AND c.instance_id=i.id
 JOIN channel_endpoints e ON e.id=c.endpoint_id AND e.instance_id=i.id
 JOIN channel_source_events src ON src.sequence=d.source_event_sequence
 LEFT JOIN channel_subscriptions sub ON sub.id=d.subscription_id
 WHERE d.id=? AND d.instance_id=? AND d.state='leased' AND d.lease_id=? AND d.lease_until>?`,
		id, instance, lease, timeString(now)).Scan(&i.ID, &i.AppID, &i.ProviderTenantID, &chat, &endpoint, &transport, &revision, &kind, &source, &task, &round, &conversation, &route, &payload, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if transport != "" {
		return nil, ErrChannelRevision
	}
	scope, month := quotaScope(i), feishuMonth(now)
	if monthly {
		if _, err = tx.ExecContext(ctx, `INSERT INTO channel_feishu_quota VALUES(?,?) ON CONFLICT(scope) DO UPDATE SET month=excluded.month`, scope, month); err != nil {
			return nil, err
		}
	}
	if endpoint != domain.ChannelEndpointGroupDigitalHuman || (kind != "agent_reply" && kind != "agent_outreach") {
		return nil, tx.Commit()
	}
	h, err := readHook(ctx, tx, instance, chat)
	if err != nil {
		return nil, err
	}
	if h.Mode == "app" || h.Revision != revision {
		return nil, tx.Commit()
	}
	if h.Mode == "auto" && !monthly {
		var limited bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM channel_feishu_quota WHERE scope=? AND month=?)`, scope, month).Scan(&limited); err != nil {
			return nil, err
		}
		if !limited {
			return nil, tx.Commit()
		}
	}
	message, original := decodeJSON(payload, map[string]any{}), decodeJSON(source, map[string]any{})
	text, _ := message["text"].(string)
	// Even a text part of a mixed delivery must not turn an attachment into an apparent success.
	if (message["kind"] != kind && !(kind == "agent_reply" && message["kind"] == nil && route == "")) ||
		original["attachments"] != nil || message["image_attachments"] != nil || message["attachments"] != nil ||
		strings.TrimSpace(text) == "" || original["text"] != text || task == "" || message["task_id"] != task {
		return nil, tx.Commit()
	}
	plan := &FeishuHookDelivery{Hook: h, ID: id, LeaseID: lease, Text: text}
	if !h.Verified || h.AppID != i.AppID || !h.Configured {
		plan.Failure = "feishu_webhook_unverified"
	}
	// Any earlier missing result (including a crashed plugin lease or legacy
	// attempt without certainty) pins the entire delivery to the original API.
	if attempts > 1 {
		var safe int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_delivery_attempts
   WHERE delivery_id=? AND attempt_no<? AND certainty='confirmed_failure' AND finished_at<>''`, id, attempts).Scan(&safe); err != nil {
			return nil, err
		}
		if safe != attempts-1 {
			if h.Mode == "auto" && !monthly {
				return nil, tx.Commit()
			}
			plan.Failure = "feishu_webhook_prior_unknown"
		}
	}
	receipt := stringValue(original["reply_to_receipt_id"])
	if kind == "agent_reply" && receipt == "" && route == "" {
		// A host answer without an explicit receipt is safe only for a single
		// inbound question. Never guess based on the latest message in a group.
		err = tx.QueryRowContext(ctx, `SELECT CASE WHEN COUNT(DISTINCT r.id)=1 THEN MIN(r.id) ELSE '' END
   FROM conversation_items m JOIN channel_inbox_dedup r ON r.id=json_extract(m.payload_json,'$.channel_receipt_id')
   WHERE m.task_id=? AND m.round_id=? AND m.kind='user_message' AND r.instance_id=? AND r.conversation_id=? AND r.state='processed'`, task, round, instance, conversation).Scan(&receipt)
		if err != nil {
			return nil, err
		}
	}
	if kind == "agent_reply" && receipt == "" {
		plan.Failure = "feishu_webhook_receipt_missing"
	}
	if receipt != "" {
		q, err := hookQuestion(ctx, tx, i.ID, chat, conversation, task, route, receipt)
		if err != nil {
			return nil, err
		}
		if q == nil || (kind == "agent_outreach" && q.ThreadID == "") {
			plan.Failure = "feishu_webhook_receipt_invalid"
		} else if q.ThreadID != "" && !h.Topics {
			if h.Mode == "auto" {
				return nil, tx.Commit()
			}
			plan.Failure = "feishu_webhook_topic_disabled"
		} else {
			plan.Question = q
		}
	}
	if kind == "agent_outreach" {
		plan.MentionIDs, err = hookContacts(ctx, tx, conversation, instance, original)
		if err != nil {
			return nil, err
		}
	}
	appError := ""
	if monthly {
		appError = FeishuMonthLimit
	}
	// Commit a send fence BEFORE starting HTTP. Neither lease expiry nor another
	// NACK can cause the non-idempotent POST to be issued a second time.
	_, err = tx.ExecContext(ctx, `UPDATE channel_delivery_attempts SET transport='feishu_webhook',app_error=?,provider_request_id=?,feishu_thread_id=''
 WHERE delivery_id=? AND lease_id=?`, appError, requestID, id, lease)
	if err != nil {
		return nil, err
	}
	return plan, tx.Commit()
}

func hookQuestion(ctx context.Context, tx *sql.Tx, instance, chat, conversation, task, route, receipt string) (*domain.ChannelInboundEnvelope, error) {
	var raw, thread string
	// Unbound, top-level mentions use the host inbox without group metadata.
	// Require the actual inbound Task message in this case. A routed reply or a
	// topic must still have its exact group receipt and thread.
	err := tx.QueryRowContext(ctx, `SELECT r.normalized_payload_json,COALESCE(g.thread_id,'')
 FROM channel_inbox_dedup r LEFT JOIN channel_group_receipts g ON g.receipt_id=r.id
 WHERE r.instance_id=? AND r.conversation_id=? AND r.id=? AND r.state='processed' AND r.event_type='message'
 AND r.outcome<>'listening_only' AND (
    (g.conversation_id=r.conversation_id AND g.target_task_id=? AND COALESCE(g.route_id,'')=?)
    OR (g.receipt_id IS NULL AND ?='' AND EXISTS(SELECT 1 FROM messages m WHERE m.id=r.aha_message_id AND m.task_id=? AND m.role='user'))
 )`, instance, conversation, receipt, task, route, route, task).Scan(&raw, &thread)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var q domain.ChannelInboundEnvelope
	if json.Unmarshal([]byte(raw), &q) != nil || q.ChatType != "group" || q.ExternalChatID != chat || q.InstanceID != instance || q.ThreadID != thread {
		return nil, nil
	}
	if route != "" {
		err = checkTaskReceiptBindingTx(ctx, tx, task, receipt, domain.ChannelTaskRoute{ID: route})
		if errors.Is(err, errReceiptFromEarlierBinding) || errors.Is(err, errReceiptBindingUnknown) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	return &q, nil
}

// Only approved, current human members can receive outreach notifications.
func hookContacts(ctx context.Context, tx *sql.Tx, conversation, instance string, payload map[string]any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT i.external_user_id FROM json_each(?) j
 JOIN channel_identity_links i ON i.id=j.value AND i.instance_id=? AND i.status='active' AND i.role IN ('participant','owner')
 JOIN channel_conversation_members m ON m.identity_link_id=i.id AND m.conversation_id=? AND m.is_bot=0
 JOIN channel_conversations c ON c.id=m.conversation_id
 WHERE m.provider_active=1 OR (c.members_synced_at='' AND m.observed_at<>'')`, encodeJSON(payload["mention_identity_link_ids"]), instance, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func validHookLease(ctx context.Context, tx *sql.Tx, h FeishuWebhook, id, lease string, now time.Time) error {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM channel_delivery_outbox d
 JOIN channel_conversations c ON c.id=d.conversation_id AND c.status='active' AND c.instance_id=d.instance_id
 JOIN channel_endpoints e ON e.id=c.endpoint_id AND e.kind='group_digital_human' AND e.enabled=1
 JOIN channel_source_events src ON src.sequence=d.source_event_sequence
 JOIN channel_subscriptions s ON s.id=d.subscription_id AND s.instance_id=d.instance_id AND s.conversation_id=c.id AND s.source_task_id=src.task_id
 JOIN channel_delivery_attempts a ON a.delivery_id=d.id AND a.lease_id=d.lease_id AND a.transport='feishu_webhook'
 WHERE d.instance_id=? AND c.external_chat_id=? AND d.id=? AND d.lease_id=? AND d.state='leased' AND d.lease_until>? AND a.hook_revision=?
 AND s.state<>'revoked' AND s.id NOT IN (`+staleRouteSubscriptions+`)
 AND ((s.kind='task_route' AND EXISTS(SELECT 1 FROM channel_task_routes r WHERE r.id=s.route_id AND r.conversation_id=c.id AND r.instance_id=d.instance_id AND r.target_task_id=src.task_id))
 OR (s.kind='conversation_host' AND s.state='active' AND c.host_task_id=src.task_id AND NOT EXISTS(SELECT 1 FROM channel_task_routes WHERE conversation_id=c.id AND state='active'))))`,
		h.InstanceID, h.ChatID, id, lease, timeString(now), h.Revision).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrChannelRevision
	}
	return nil
}

func (s *Store) FinishFeishuHook(ctx context.Context, p *FeishuHookDelivery, code string, unknown bool, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	state, outcome, certainty, delivered := "dead_letter", "dead_letter", "confirmed_failure", ""
	if unknown {
		certainty = "unknown"
	}
	if code == "" {
		state, outcome, certainty, delivered = "delivered", "provider_accepted", "provider_accepted", timeString(at)
	}
	result, err := tx.ExecContext(ctx, `UPDATE channel_delivery_outbox SET state=?,last_error_code=?,outcome_certainty=?,delivered_at=?,updated_at=?,lease_id='',lease_until=''
 WHERE id=? AND instance_id=? AND state='leased' AND lease_id=?`, state, code, certainty, delivered, timeString(at), p.ID, p.Hook.InstanceID, p.LeaseID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrChannelRevision
	}
	result, err = tx.ExecContext(ctx, `UPDATE channel_delivery_attempts SET outcome=?,certainty=?,error_code=?,finished_at=?
 WHERE delivery_id=? AND lease_id=? AND transport='feishu_webhook' AND hook_revision=?`, outcome, certainty, code, timeString(at), p.ID, p.LeaseID, p.Hook.Revision)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrChannelRevision
	}
	_, err = tx.ExecContext(ctx, `UPDATE channel_feishu_webhooks SET last_result=?,last_at=?,last_failure=CASE WHEN ?='' THEN last_failure ELSE ? END WHERE instance_id=? AND chat_id=? AND revision=?`, certainty, timeString(at), code, code, p.Hook.InstanceID, p.Hook.ChatID, p.Hook.Revision)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// A crash after reserving a POST leaves no reliable way to tell if Feishu
// accepted it. Release the stream but never enqueue that delivery again.
func expireHookLeases(ctx context.Context, tx *sql.Tx, instance string, at time.Time) error {
	result, err := tx.ExecContext(ctx, `UPDATE channel_delivery_outbox SET state='dead_letter',outcome_certainty='unknown',
 last_error_code='feishu_webhook_unknown',updated_at=? WHERE instance_id=? AND state='leased' AND lease_until<=?
 AND EXISTS(SELECT 1 FROM channel_delivery_attempts a WHERE a.delivery_id=channel_delivery_outbox.id AND a.lease_id=channel_delivery_outbox.lease_id AND a.transport='feishu_webhook')`,
		timeString(at), instance, timeString(at))
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return nil
	}
	if _, err = tx.ExecContext(ctx, `UPDATE channel_feishu_webhooks SET last_failure='feishu_webhook_unknown',last_result='unknown',last_at=?
 WHERE instance_id=? AND chat_id IN (SELECT c.external_chat_id FROM channel_delivery_outbox d JOIN channel_conversations c ON c.id=d.conversation_id
 JOIN channel_delivery_attempts a ON a.delivery_id=d.id AND a.lease_id=d.lease_id
 WHERE d.instance_id=? AND d.state='dead_letter' AND d.lease_id<>'' AND a.hook_revision=channel_feishu_webhooks.revision)`, timeString(at), instance, instance); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE channel_delivery_attempts SET outcome='dead_letter',certainty='unknown',error_code='feishu_webhook_unknown',finished_at=?
 WHERE transport='feishu_webhook' AND finished_at='' AND lease_id IN (SELECT lease_id FROM channel_delivery_outbox WHERE instance_id=? AND state='dead_letter' AND lease_id<>'')`, timeString(at), instance)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE channel_delivery_outbox SET lease_id='',lease_until='' WHERE instance_id=? AND state='dead_letter' AND lease_id<>''`, instance)
	return err
}
