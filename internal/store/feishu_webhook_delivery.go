package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// A webhook never receives a plugin-supplied destination, payload or secret.
// Reconstruct the authorized message from this lease and the original source.
type FeishuHookDelivery struct {
	Hook                             FeishuWebhook
	ID, LeaseID, Text, Failure       string
	Question                         *domain.ChannelInboundEnvelope
	MentionIDs, ImageKeys, UploadIDs []string
	Attachment                       bool
	task, conversation, sender       string
	links                            []string
}

// Only split Feishu group messages depend on a body. An attachment can
// follow other attachments. Replays keep the original stream sequence, so
// inspect the newest generation of the body, not the previous queue row.
func feishuAttachmentBlocked(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	var blocked bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM channel_delivery_outbox a
		JOIN channel_instances i ON i.id=a.instance_id
		JOIN channel_plugins p ON p.id=i.plugin_id AND p.provider_key='feishu'
		JOIN channel_conversations c ON c.id=a.conversation_id AND c.instance_id=i.id
		JOIN channel_endpoints e ON e.id=c.endpoint_id AND e.kind='group_digital_human'
		JOIN channel_source_events src ON src.sequence=a.source_event_sequence
		WHERE a.id=? AND src.event_type IN ('agent_reply','agent_outreach')
		  AND trim(COALESCE(json_extract(src.semantic_payload_json,'$.text'),''))<>''
		  AND NOT COALESCE((
			SELECT b.state='delivered' AND b.outcome_certainty='provider_accepted'
			       AND json_extract(b.semantic_payload_json,'$.text')=json_extract(src.semantic_payload_json,'$.text')
			FROM channel_delivery_outbox b
			WHERE b.instance_id=a.instance_id AND b.conversation_id=a.conversation_id
			  AND b.subscription_id=a.subscription_id AND b.source_event_sequence=a.source_event_sequence
			  AND b.stream_sequence<a.stream_sequence
			  AND COALESCE(json_extract(b.semantic_payload_json,'$.kind'),src.event_type)=src.event_type
			ORDER BY b.stream_sequence DESC,b.replay_generation DESC LIMIT 1
		  ),0)
	)`, id).Scan(&blocked)
	return blocked, err
}

func (s *Store) PrepareFeishuHook(ctx context.Context, instance, id, lease string, monthly bool, requestID string, now time.Time) (*FeishuHookDelivery, error) {
	return s.prepareFeishuHook(ctx, instance, id, lease, monthly, requestID, false, now)
}

// Resume only a lease that the core explicitly assigned for upload. The
// plugin supplies neither a destination nor a message in the completion.
func (s *Store) ResumeFeishuHook(ctx context.Context, instance, id, lease string, now time.Time) (*FeishuHookDelivery, error) {
	return s.prepareFeishuHook(ctx, instance, id, lease, false, "", true, now)
}

const feishuHostReceiptSQL = `
	SELECT CASE WHEN COUNT(DISTINCT r.id)=1 THEN MIN(r.id) ELSE '' END
	FROM conversation_items m
	JOIN channel_inbox_dedup r ON r.id=json_extract(m.payload_json,'$.channel_receipt_id')
	WHERE m.task_id=? AND m.round_id=? AND m.category='chat' AND m.kind='user_message'
	  AND r.instance_id=? AND r.conversation_id=? AND r.state='processed'
	  AND ` + channelHostReceiptOpenSQL

func (s *Store) prepareFeishuHook(ctx context.Context, instance, id, lease string, monthly bool, requestID string, uploaded bool, now time.Time) (*FeishuHookDelivery, error) {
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
	if (uploaded && transport != "feishu_webhook_upload") || (!uploaded && transport != "") {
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
	attachment := message["kind"] == "attachment"
	if task == "" || message["task_id"] != task || original["task_id"] != task ||
		(original["kind"] != kind && !(kind == "agent_reply" && original["kind"] == nil && route == "")) ||
		(!attachment && (message["kind"] != original["kind"] || strings.TrimSpace(text) == "" || original["text"] != text)) {
		return nil, tx.Commit()
	}
	plan := &FeishuHookDelivery{Hook: h, ID: id, LeaseID: lease, Text: text, task: task, conversation: conversation, Attachment: attachment}
	if !plan.media(ctx, tx, original, message) {
		plan.Failure = "feishu_webhook_media_invalid"
	}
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
		receipt = channelHostReplyReceipt(original, conversation)
	}
	if kind == "agent_reply" && receipt == "" && route == "" {
		// A legacy host answer without a pinned receipt is safe only for a single
		// inbound question. Never guess based on the latest message in a group.
		err = tx.QueryRowContext(ctx, feishuHostReceiptSQL, task, round, instance, conversation).Scan(&receipt)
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
	if plan.Failure == "" {
		if err = plan.resolveMentions(ctx, tx, kind, original["mention_identity_link_ids"]); errors.Is(err, sql.ErrNoRows) {
			plan.Failure = "feishu_webhook_mention_unavailable"
		} else if err != nil {
			return nil, err
		}
	}
	// A callback may belong to a lease issued before the claim-time
	// check was introduced. Recheck before switching or resuming it.
	if attachment && plan.Failure == "" && (monthly || uploaded) {
		blocked, err := feishuAttachmentBlocked(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if blocked {
			plan.Failure = "feishu_webhook_body_unconfirmed"
		}
	}
	transport = "feishu_webhook"
	if plan.Failure == "" && len(plan.UploadIDs) > 0 {
		if monthly || uploaded {
			plan.Failure = "feishu_webhook_image_unavailable"
		} else if err = validHookLease(ctx, tx, h, id, lease, "", now); errors.Is(err, ErrChannelRevision) {
			plan.Failure = "feishu_webhook_binding_changed"
		} else if err != nil {
			return nil, err
		} else {
			transport = "feishu_webhook_upload"
		}
	}
	appError := ""
	if monthly {
		appError = FeishuMonthLimit
	}
	// Commit a send fence BEFORE starting HTTP. Neither lease expiry nor another
	// NACK can cause the non-idempotent POST to be issued a second time.
	_, err = tx.ExecContext(ctx, `UPDATE channel_delivery_attempts SET transport=?,app_error=?,provider_request_id=?,feishu_thread_id=''
 WHERE delivery_id=? AND lease_id=?`, transport, appError, requestID, id, lease)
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

var feishuOpenID = regexp.MustCompile(`^ou_[a-zA-Z0-9_-]{1,125}$`)

func ValidFeishuOpenID(id string) bool { return feishuOpenID.MatchString(id) }

func (p *FeishuHookDelivery) resolveMentions(ctx context.Context, tx *sql.Tx, kind string, requested any) error {
	raw, _ := json.Marshal(requested)
	if json.Unmarshal(raw, &p.links) != nil {
		return sql.ErrNoRows
	}
	if kind == "agent_reply" {
		// Host replies have no explicit list. The verified receipt is the
		// sole exception to the Task contact requirement, even for bots.
		p.sender = p.Question.ExternalSenderID
		var actor string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM channel_identity_links WHERE instance_id=? AND external_user_id=? AND status='active'`, p.Hook.InstanceID, p.sender).Scan(&actor); err != nil {
			return err
		}
		p.links = append([]string{actor}, p.links...)
	}
	var err error
	p.MentionIDs, err = p.contacts(ctx, tx)
	return err
}

// A missing or revoked target fails the entire message before HTTP.
// Never silently turn a targeted message into a group announcement.
func (p *FeishuHookDelivery) contacts(ctx context.Context, tx *sql.Tx) ([]string, error) {
	var ids []string
	for _, link := range p.links {
		id, _, err := channelMentionMember(ctx, tx, p.conversation, p.Hook.InstanceID, strings.TrimSpace(link), p.task, p.sender)
		if err != nil {
			return nil, err
		}
		if !ValidFeishuOpenID(id) {
			return nil, sql.ErrNoRows
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

var hookImageKey = regexp.MustCompile(`^img_[a-zA-Z0-9_-]{1,250}$`)

// Use only keys recorded for this exact delivery, in source order. Reply
// images have their own lease. Outreach images share the text lease.
func (p *FeishuHookDelivery) media(ctx context.Context, tx *sql.Tx, source, msg map[string]any) bool {
	var atts []domain.Attachment
	if source["provider_image_keys"] != nil || source["provider_resource_key"] != nil || source["image_attachments"] != nil {
		return false
	}
	if raw, _ := json.Marshal(source["attachments"]); json.Unmarshal(raw, &atts) != nil || msg["attachments"] != nil {
		return false
	}
	inline := channelDeliveryParts(source)[0]["image_attachments"]
	if !p.Attachment && encodeJSON(inline) != encodeJSON(msg["image_attachments"]) {
		return false
	}
	keys, _ := msg["provider_image_keys"].(map[string]any)
	for _, a := range atts {
		if a.ID == "" || a.TaskID != p.task {
			return false
		}
		if p.Attachment && msg["attachment_id"] != a.ID {
			continue
		}
		image := channelDeliveryImage(a.MediaType)
		if !p.Attachment && (source["kind"] != "agent_outreach" || !image) {
			continue
		}
		stored, err := taskAttachment(ctx, tx, p.task, a.ID)
		if err != nil || stored.MessageID == "" || stored.MessageID != a.MessageID || stored.MediaType != a.MediaType || stored.SHA256 != a.SHA256 || stored.Size != a.Size {
			return false
		}
		if !image {
			p.Failure = "feishu_webhook_file_unsupported"
			return true
		}
		if a.Size <= 0 || a.Size > 10_000_000 {
			p.Failure = "feishu_webhook_image_too_large"
			return true
		}
		id, key := a.ID, stringValue(keys[a.ID])
		if p.Attachment {
			if source["kind"] == "agent_outreach" {
				return false
			}
			id, key = "", stringValue(msg["provider_resource_key"])
			if key != "" && msg["provider_resource_type"] != "image" {
				return false
			}
		}
		if key == "" {
			p.UploadIDs = append(p.UploadIDs, id)
		} else if hookImageKey.MatchString(key) {
			p.ImageKeys = append(p.ImageKeys, key)
		} else {
			return false
		}
	}
	return !p.Attachment || len(p.UploadIDs)+len(p.ImageKeys) == 1
}

var ErrFeishuHookLeaseExpired = errors.New("feishu webhook lease expired or no longer held")

func validHookLease(ctx context.Context, tx *sql.Tx, h FeishuWebhook, id, lease, transport string, now time.Time) error {
	var until string
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT d.lease_until, EXISTS(SELECT 1 FROM channel_conversations c
 JOIN channel_endpoints e ON e.id=c.endpoint_id AND e.kind='group_digital_human' AND e.enabled=1
 JOIN channel_source_events src ON src.sequence=d.source_event_sequence
 JOIN channel_subscriptions s ON s.id=d.subscription_id AND s.instance_id=d.instance_id AND s.conversation_id=c.id AND s.source_task_id=src.task_id
 JOIN channel_delivery_attempts a ON a.delivery_id=d.id AND a.lease_id=d.lease_id AND a.transport=?
 WHERE c.id=d.conversation_id AND c.status='active' AND c.instance_id=d.instance_id AND c.external_chat_id=? AND a.hook_revision=?
 AND s.state<>'revoked' AND s.id NOT IN (`+staleRouteSubscriptions+`)
 AND ((s.kind='task_route' AND EXISTS(SELECT 1 FROM channel_task_routes r WHERE r.id=s.route_id AND r.conversation_id=c.id AND r.instance_id=d.instance_id AND r.target_task_id=src.task_id))
 OR (s.kind='conversation_host' AND s.state='active' AND c.host_task_id=src.task_id AND NOT EXISTS(SELECT 1 FROM channel_task_routes WHERE conversation_id=c.id AND state='active'))))
 FROM channel_delivery_outbox d WHERE d.instance_id=? AND d.id=? AND d.lease_id=? AND d.state='leased'`,
		transport, h.ChatID, h.Revision, h.InstanceID, id, lease).Scan(&until, &ok)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrFeishuHookLeaseExpired
	}
	if err != nil {
		return err
	}
	if !parseTime(until).After(now) {
		return ErrFeishuHookLeaseExpired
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
	if err = finishFeishuHookTx(ctx, tx, p, "feishu_webhook", code, unknown, at); err != nil {
		return err
	}
	return tx.Commit()
}

func finishFeishuHookTx(ctx context.Context, tx *sql.Tx, p *FeishuHookDelivery, transport, code string, unknown bool, at time.Time) error {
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
 WHERE delivery_id=? AND lease_id=? AND transport=? AND hook_revision=?`, outcome, certainty, code, timeString(at), p.ID, p.LeaseID, transport, p.Hook.Revision)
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
	return nil
}

const expireHookLeasesSQL = `SELECT d.id,d.lease_id,c.external_chat_id,a.hook_revision,a.transport
 FROM channel_delivery_outbox d
 JOIN channel_conversations c ON c.id=d.conversation_id
 JOIN channel_delivery_attempts a ON a.delivery_id=d.id AND a.lease_id=d.lease_id
 WHERE d.instance_id=? AND d.state='leased' AND d.lease_until<=?
 AND a.transport IN ('feishu_webhook','feishu_webhook_upload')`

// Only the core can issue the POST. An expired upload job therefore
// failed before sending. After reserving HTTP we must assume it may
// have been accepted. Neither lease is safe to reassign as a native send.
func expireHookLeases(ctx context.Context, tx *sql.Tx, instance string, at time.Time) error {
	rows, err := tx.QueryContext(ctx, expireHookLeasesSQL, instance, timeString(at))
	if err != nil {
		return err
	}
	defer rows.Close()
	type expired struct {
		plan      FeishuHookDelivery
		transport string
	}
	var pending []expired
	for rows.Next() {
		var row expired
		p := &row.plan
		p.Hook.InstanceID = instance
		if err = rows.Scan(&p.ID, &p.LeaseID, &p.Hook.ChatID, &p.Hook.Revision, &row.transport); err != nil {
			return err
		}
		pending = append(pending, row)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, row := range pending {
		unknown := row.transport == "feishu_webhook"
		code := "feishu_webhook_image_unavailable"
		if unknown {
			code = "feishu_webhook_unknown"
		}
		if err = finishFeishuHookTx(ctx, tx, &row.plan, row.transport, code, unknown, at); err != nil {
			return err
		}
	}
	return nil
}
