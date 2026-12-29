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

var (
	ErrChannelBotDialogueEnded = errors.New("bot dialogue reply is blocked by an end decision")
	ErrChannelReplyEnded       = errors.New("channel reply is blocked by an end decision")
)

func (s *Store) CreateChannelCapability(ctx context.Context, item domain.ChannelServiceCapability) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO channel_service_capabilities(id,plugin_id,instance_id,token_hash,token_secret_ref,scopes_json,status,issued_at,expires_at,ttl_seconds,last_used_at,revoked_at,rotated_from_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		item.ID, item.PluginID, item.InstanceID, item.TokenHash, item.TokenSecretRef, encodeJSON(item.Scopes), item.Status,
		timeString(item.IssuedAt), timeString(item.ExpiresAt), item.TTLSeconds, timeString(item.LastUsedAt), timeString(item.RevokedAt), nullableString(item.RotatedFromID))
	return err
}

func scanChannelCapability(scanner interface{ Scan(...any) error }) (domain.ChannelServiceCapability, error) {
	var item domain.ChannelServiceCapability
	var scopes, issued, expires, lastUsed, revoked string
	var rotated sql.NullString
	err := scanner.Scan(&item.ID, &item.PluginID, &item.InstanceID, &item.TokenHash, &item.TokenSecretRef, &scopes, &item.Status, &issued, &expires, &item.TTLSeconds, &lastUsed, &revoked, &rotated)
	item.Scopes = decodeJSON(scopes, []string{})
	item.IssuedAt, item.ExpiresAt, item.LastUsedAt, item.RevokedAt = parseTime(issued), parseTime(expires), parseTime(lastUsed), parseTime(revoked)
	if rotated.Valid {
		item.RotatedFromID = rotated.String
	}
	return item, err
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func (s *Store) ChannelCapabilityByHash(ctx context.Context, tokenHash string) (domain.ChannelServiceCapability, error) {
	item, err := scanChannelCapability(s.db.QueryRowContext(ctx, `SELECT id,plugin_id,instance_id,token_hash,token_secret_ref,scopes_json,status,issued_at,expires_at,ttl_seconds,last_used_at,revoked_at,rotated_from_id FROM channel_service_capabilities WHERE token_hash=?`, tokenHash))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return item, fmt.Errorf("%w: lookup channel capability: %w", ErrDatabaseUnavailable, err)
	}
	return item, err
}

// TouchChannelCapability records use and slides the expiry forward. A live
// plugin polls the runtime continuously, so its capability stays valid without
// a token rotation endpoint; an idle capability still expires.
func (s *Store) TouchChannelCapability(ctx context.Context, id string, at, expiresAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE channel_service_capabilities SET last_used_at=?,expires_at=? WHERE id=? AND status='active'`,
		timeString(at), timeString(expiresAt), id)
	return err
}

func (s *Store) RevokeChannelCapabilities(ctx context.Context, instanceID string, at time.Time) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT token_secret_ref FROM channel_service_capabilities WHERE instance_id=? AND status='active'`, instanceID)
	if err != nil {
		return nil, err
	}
	refs := []string{}
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			rows.Close()
			return nil, err
		}
		refs = append(refs, ref)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_service_capabilities SET status='revoked',revoked_at=? WHERE instance_id=? AND status='active'`, timeString(at), instanceID); err != nil {
		return nil, err
	}
	return refs, tx.Commit()
}

const channelCommandColumns = `id,instance_id,kind,idempotency_key,payload_json,progress_json,state,attempts,available_at,lease_id,lease_until,result_json,last_error_code,created_at,completed_at`

func scanChannelCommand(scanner interface{ Scan(...any) error }) (domain.ChannelPluginCommand, error) {
	var item domain.ChannelPluginCommand
	var payload, progress, result, available, leaseUntil, created, completed string
	err := scanner.Scan(&item.ID, &item.InstanceID, &item.Kind, &item.IdempotencyKey, &payload, &progress, &item.State, &item.Attempts,
		&available, &item.LeaseID, &leaseUntil, &result, &item.LastErrorCode, &created, &completed)
	item.Payload = decodeJSON(payload, map[string]any{})
	item.Progress = decodeJSON(progress, map[string]any{})
	item.Result = decodeJSON(result, map[string]any{})
	item.AvailableAt, item.LeaseUntil, item.CreatedAt, item.CompletedAt = parseTime(available), parseTime(leaseUntil), parseTime(created), parseTime(completed)
	return item, err
}

func (s *Store) EnqueueChannelCommand(ctx context.Context, item domain.ChannelPluginCommand) (domain.ChannelPluginCommand, error) {
	_, err := s.db.ExecContext(ctx, `INSERT INTO channel_plugin_commands(id,instance_id,kind,idempotency_key,payload_json,progress_json,state,attempts,available_at,lease_id,lease_until,result_json,last_error_code,created_at,completed_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(instance_id,idempotency_key) DO NOTHING`,
		item.ID, item.InstanceID, item.Kind, item.IdempotencyKey, encodeJSON(item.Payload), encodeJSON(item.Progress), item.State, item.Attempts,
		timeString(item.AvailableAt), item.LeaseID, timeString(item.LeaseUntil), encodeJSON(item.Result), item.LastErrorCode, timeString(item.CreatedAt), timeString(item.CompletedAt))
	if err != nil {
		return domain.ChannelPluginCommand{}, err
	}
	existing, err := scanChannelCommand(s.db.QueryRowContext(ctx, `SELECT `+channelCommandColumns+` FROM channel_plugin_commands WHERE instance_id=? AND idempotency_key=?`, item.InstanceID, item.IdempotencyKey))
	if err != nil {
		return domain.ChannelPluginCommand{}, err
	}
	if existing.Kind != item.Kind || encodeJSON(existing.Payload) != encodeJSON(item.Payload) {
		return domain.ChannelPluginCommand{}, fmt.Errorf("channel command idempotency payload conflict")
	}
	return existing, nil
}

func (s *Store) ClaimChannelCommands(ctx context.Context, instanceID string, limit int, now time.Time, leaseDuration time.Duration) ([]domain.ChannelPluginCommand, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE channel_plugin_commands SET state='pending',lease_id='',lease_until='' WHERE instance_id=? AND state='leased' AND lease_until<>'' AND lease_until<=?`, instanceID, timeString(now)); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM channel_plugin_commands WHERE instance_id=? AND state='pending' AND available_at<=? ORDER BY created_at,id LIMIT ?`, instanceID, timeString(now), limit)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	claimed := []domain.ChannelPluginCommand{}
	for _, id := range ids {
		leaseID := domain.NewID("channel_command_lease")
		result, err := tx.ExecContext(ctx, `UPDATE channel_plugin_commands SET state='leased',attempts=attempts+1,lease_id=?,lease_until=? WHERE id=? AND state='pending'`, leaseID, timeString(now.Add(leaseDuration)), id)
		if err != nil {
			return nil, err
		}
		if affected, _ := result.RowsAffected(); affected != 1 {
			continue
		}
		item, err := scanChannelCommand(tx.QueryRowContext(ctx, `SELECT `+channelCommandColumns+` FROM channel_plugin_commands WHERE id=?`, id))
		if err != nil {
			return nil, err
		}
		claimed = append(claimed, item)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return claimed, nil
}

func (s *Store) UpdateChannelCommandProgress(ctx context.Context, instanceID, id, leaseID string, progress map[string]any, leaseUntil time.Time) error {
	result, err := s.db.ExecContext(ctx, `UPDATE channel_plugin_commands SET progress_json=?,lease_until=? WHERE id=? AND instance_id=? AND state='leased' AND lease_id=?`, encodeJSON(progress), timeString(leaseUntil), id, instanceID, leaseID)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return ErrChannelRevision
	}
	return nil
}

func (s *Store) CompleteChannelCommand(ctx context.Context, instanceID, id, leaseID string, success bool, result map[string]any, errorCode string, at time.Time) error {
	state := "completed"
	if !success {
		state = "failed"
	}
	updated, err := s.db.ExecContext(ctx, `UPDATE channel_plugin_commands SET state=?,result_json=?,last_error_code=?,lease_id='',lease_until='',completed_at=? WHERE id=? AND instance_id=? AND state='leased' AND lease_id=?`,
		state, encodeJSON(result), errorCode, timeString(at), id, instanceID, leaseID)
	if err != nil {
		return err
	}
	if affected, _ := updated.RowsAffected(); affected != 1 {
		existing, lookupErr := scanChannelCommand(s.db.QueryRowContext(ctx, `SELECT `+channelCommandColumns+` FROM channel_plugin_commands WHERE id=? AND instance_id=?`, id, instanceID))
		if lookupErr == nil && existing.State == state && encodeJSON(existing.Result) == encodeJSON(result) && existing.LastErrorCode == errorCode {
			return nil
		}
		return ErrChannelRevision
	}
	if !success {
		_, _ = s.db.ExecContext(ctx, `UPDATE channel_onboarding_sessions SET status='failed',step=?,updated_at=? WHERE registration_command_id=? AND status IN ('pending','qr_ready')`, errorCode, timeString(at), id)
	}
	return nil
}

const channelDeliveryColumns = `id,instance_id,conversation_id,subscription_id,source_event_sequence,stream_sequence,replay_generation,replay_of_id,idempotency_key,coalesce_key,payload_version,semantic_payload_json,state,attempts,first_attempt_at,available_at,lease_id,lease_until,provider_message_id,last_error_code,outcome_certainty,created_at,updated_at,delivered_at`

func scanChannelDelivery(scanner interface{ Scan(...any) error }) (domain.ChannelDelivery, error) {
	var item domain.ChannelDelivery
	var subscription, replayOf sql.NullString
	var payload, firstAttempt, available, leaseUntil, created, updated, delivered string
	err := scanner.Scan(&item.ID, &item.InstanceID, &item.ConversationID, &subscription, &item.SourceEventSequence, &item.StreamSequence,
		&item.ReplayGeneration, &replayOf, &item.IdempotencyKey, &item.CoalesceKey, &item.PayloadVersion, &payload, &item.State,
		&item.Attempts, &firstAttempt, &available, &item.LeaseID, &leaseUntil, &item.ProviderMessageID, &item.LastErrorCode,
		&item.OutcomeCertainty, &created, &updated, &delivered)
	if subscription.Valid {
		item.SubscriptionID = subscription.String
	}
	if replayOf.Valid {
		item.ReplayOfID = replayOf.String
	}
	item.SemanticPayload = decodeJSON(payload, map[string]any{})
	item.FirstAttemptAt, item.AvailableAt, item.LeaseUntil = parseTime(firstAttempt), parseTime(available), parseTime(leaseUntil)
	item.CreatedAt, item.UpdatedAt, item.DeliveredAt = parseTime(created), parseTime(updated), parseTime(delivered)
	return item, err
}

func (s *Store) EnqueueChannelDelivery(ctx context.Context, item domain.ChannelDelivery) (domain.ChannelDelivery, error) {
	_, err := s.db.ExecContext(ctx, `INSERT INTO channel_delivery_outbox(id,instance_id,conversation_id,subscription_id,source_event_sequence,stream_sequence,replay_generation,replay_of_id,idempotency_key,coalesce_key,payload_version,semantic_payload_json,state,attempts,first_attempt_at,available_at,lease_id,lease_until,provider_message_id,last_error_code,outcome_certainty,created_at,updated_at,delivered_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(idempotency_key) DO NOTHING`,
		item.ID, item.InstanceID, item.ConversationID, nullableString(item.SubscriptionID), item.SourceEventSequence, item.StreamSequence,
		item.ReplayGeneration, nullableString(item.ReplayOfID), item.IdempotencyKey, item.CoalesceKey, item.PayloadVersion, encodeJSON(item.SemanticPayload), item.State,
		item.Attempts, timeString(item.FirstAttemptAt), timeString(item.AvailableAt), item.LeaseID, timeString(item.LeaseUntil), item.ProviderMessageID,
		item.LastErrorCode, item.OutcomeCertainty, timeString(item.CreatedAt), timeString(item.UpdatedAt), timeString(item.DeliveredAt))
	if err != nil {
		return domain.ChannelDelivery{}, err
	}
	return scanChannelDelivery(s.db.QueryRowContext(ctx, `SELECT `+channelDeliveryColumns+` FROM channel_delivery_outbox WHERE idempotency_key=?`, item.IdempotencyKey))
}

// staleRouteSubscriptions selects Task route subscriptions whose binding was
// unbound, taken over or replaced. Their unsent messages belong to a binding
// that no longer exists and must not reach the group under the new one. A
// route released because its Task finished is not stale, so the Task's last
// replies still go out, until an explicit new binding of the group revokes
// that subscription (a continuation of the finished Task does not).
const staleRouteSubscriptions = `
	SELECT sub.id FROM channel_subscriptions sub
	JOIN channel_task_routes route ON route.id=sub.route_id
	WHERE sub.kind='task_route' AND route.state<>'active'
	  AND (sub.state='revoked' OR NOT (route.state='exited' AND route.exit_reason='` + channelTerminalRouteExitReason + `'))`

func (s *Store) ClaimChannelDeliveries(ctx context.Context, instanceID string, limit int, now time.Time, leaseDuration time.Duration) ([]domain.ChannelDelivery, error) {
	return s.ClaimChannelDeliveriesWithClock(ctx, instanceID, limit, func() time.Time { return now }, leaseDuration)
}

// ClaimChannelDeliveriesWithClock samples the clock after BEGIN IMMEDIATE
// acquires the writer. Time queued behind other writes must not age a lease.
func (s *Store) ClaimChannelDeliveriesWithClock(ctx context.Context, instanceID string, limit int, clock func() time.Time, leaseDuration time.Duration) ([]domain.ChannelDelivery, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := clock().UTC()
	if err := expireHookLeases(ctx, tx, instanceID, now); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_delivery_outbox SET state='pending',lease_id='',lease_until='',updated_at=? WHERE instance_id=? AND state='leased' AND lease_until<>'' AND lease_until<=?`, timeString(now), instanceID, timeString(now)); err != nil {
		return nil, err
	}
	// Checked at every claim, so a retry or an expired lease is re-checked too.
	if _, err := tx.ExecContext(ctx, `UPDATE channel_delivery_outbox SET state='skipped',lease_id='',lease_until='',last_error_code='channel_route_changed',updated_at=?
		WHERE instance_id=? AND state='pending' AND subscription_id IN (`+staleRouteSubscriptions+`)`, timeString(now), instanceID); err != nil {
		return nil, err
	}
	// Only in-flight rows (pending for backoff and leased for an active
	// attempt) preserve per-conversation ordering. Terminal rows must never
	// block later stream sequences: a dead letter is explicitly replayable or
	// skippable, and treating it as a head-of-line blocker strands every later
	// message forever with attempts=0.
	// The Feishu plugin drains a batch sequentially. Once a hook is enabled,
	// lease one at a time so a monthly rejection affects the very next claim
	// and waiting for HTTP cannot consume the rest of a batch's leases.
	rows, err := tx.QueryContext(ctx, `
		SELECT d.id,COALESCE(w.revision,'') FROM channel_delivery_outbox d
		JOIN channel_conversations c ON c.id=d.conversation_id
		LEFT JOIN channel_feishu_webhooks w ON w.instance_id=d.instance_id AND w.chat_id=c.external_chat_id AND w.mode<>'app'
		WHERE d.instance_id=? AND d.state='pending' AND d.available_at<=?
		  AND NOT EXISTS(
		    SELECT 1 FROM channel_delivery_outbox prior
		    WHERE prior.conversation_id=d.conversation_id
		      AND prior.state IN ('pending','leased')
		      AND (prior.stream_sequence<d.stream_sequence OR (prior.stream_sequence=d.stream_sequence AND prior.replay_generation<d.replay_generation))
		  )
		ORDER BY d.available_at,d.conversation_id,d.stream_sequence,d.replay_generation
		LIMIT CASE WHEN EXISTS(SELECT 1 FROM channel_feishu_webhooks WHERE instance_id=? AND mode<>'app') THEN 1 ELSE ? END`, instanceID, timeString(now), instanceID, limit)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	revisions := map[string]string{}
	for rows.Next() {
		var id, revision string
		if err := rows.Scan(&id, &revision); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
		revisions[id] = revision
	}
	rows.Close()
	claimed := []domain.ChannelDelivery{}
	for _, id := range ids {
		// Cleanup and candidate selection can themselves take time.
		now := clock().UTC()
		leaseID := domain.NewID("channel_delivery_lease")
		result, err := tx.ExecContext(ctx, `UPDATE channel_delivery_outbox SET state='leased',attempts=attempts+1,first_attempt_at=CASE WHEN first_attempt_at='' THEN ? ELSE first_attempt_at END,lease_id=?,lease_until=?,updated_at=? WHERE id=? AND state='pending'`,
			timeString(now), leaseID, timeString(now.Add(leaseDuration)), timeString(now), id)
		if err != nil {
			return nil, err
		}
		if affected, _ := result.RowsAffected(); affected != 1 {
			continue
		}
		item, err := scanChannelDelivery(tx.QueryRowContext(ctx, `SELECT `+channelDeliveryColumns+` FROM channel_delivery_outbox WHERE id=?`, id))
		if err != nil {
			return nil, err
		}
		item.CheckFeishuWebhook = revisions[id] != ""
		item.Target, _ = channelDeliveryTarget(ctx, tx, item.ConversationID, item.SourceEventSequence)
		if item.SemanticPayload["kind"] == "action_result" && item.Target != nil {
			actionID := strings.TrimSpace(fmt.Sprint(item.SemanticPayload["action_id"]))
			var messageID string
			if err := tx.QueryRowContext(ctx, `SELECT provider_message_id FROM channel_pending_actions
				WHERE id=? AND instance_id=?`, actionID, instanceID).Scan(&messageID); err == nil && messageID != "" {
				item.Target["update_message_id"] = messageID
				delete(item.Target, "reply_message_id")
			}
		}
		threadID := item.Target["thread_id"]
		if item.Target["update_message_id"] != "" {
			threadID = ""
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO channel_delivery_attempts(id,delivery_id,attempt_no,lease_id,outcome,error_code,retry_after_ms,provider_request_id,started_at,finished_at,feishu_thread_id,hook_revision) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			domain.NewID("channel_delivery_attempt"), item.ID, item.Attempts, leaseID, "leased", "", 0, "", timeString(now), "", threadID, revisions[id]); err != nil {
			return nil, err
		}
		// Decide before handing the lease to either transport. Mode, quota
		// and even the existence of a webhook can change between parts.
		if item.SemanticPayload["kind"] == "attachment" {
			blocked, err := feishuAttachmentBlocked(ctx, tx, id)
			if err != nil {
				return nil, err
			}
			if blocked {
				if err := nackChannelDeliveryTx(ctx, tx, instanceID, id, leaseID, "feishu_webhook_body_unconfirmed", "confirmed_failure", 0, true, "", now); err != nil {
					return nil, err
				}
				continue
			}
		}
		claimed = append(claimed, item)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return claimed, nil
}

// Once a non-idempotent webhook POST has been reserved, only the core
// may finish the lease. A duplicate runtime callback cannot put it back.
const appDeliveryLease = ` AND NOT EXISTS(
 SELECT 1 FROM channel_delivery_attempts a WHERE a.delivery_id=channel_delivery_outbox.id
 AND a.lease_id=channel_delivery_outbox.lease_id AND a.transport='feishu_webhook')`

// AckChannelDelivery records that the provider accepted the outbound request
// and assigned a provider message ID. It does not prove the message reached or
// was rendered on the recipient's device; the certainty is therefore
// "provider_accepted", never "confirmed".
func (s *Store) AckChannelDelivery(ctx context.Context, instanceID, id, leaseID, providerMessageID, providerRequestID string, providerThreadID *string, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE channel_delivery_outbox SET state='delivered',provider_message_id=?,outcome_certainty='provider_accepted',lease_id='',lease_until='',updated_at=?,delivered_at=? WHERE id=? AND instance_id=? AND state='leased' AND lease_id=?`+appDeliveryLease+` AND NOT EXISTS(
 SELECT 1 FROM channel_delivery_attempts a WHERE a.delivery_id=channel_delivery_outbox.id
 AND a.lease_id=channel_delivery_outbox.lease_id AND a.transport='feishu_webhook_upload')`,
		providerMessageID, timeString(at), timeString(at), id, instanceID, leaseID)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		var state, messageID string
		lookupErr := tx.QueryRowContext(ctx, `SELECT state,provider_message_id FROM channel_delivery_outbox WHERE id=? AND instance_id=?`, id, instanceID).Scan(&state, &messageID)
		if lookupErr == nil && state == "delivered" && messageID == providerMessageID {
			return nil
		}
		return ErrChannelRevision
	}
	var semanticJSON, conversationID string
	if err := tx.QueryRowContext(ctx, `SELECT semantic_payload_json,conversation_id FROM channel_delivery_outbox WHERE id=?`, id).Scan(&semanticJSON, &conversationID); err != nil {
		return err
	}
	semantic := decodeJSON(semanticJSON, map[string]any{})
	if semantic["kind"] == "confirmation" {
		actionID := fmt.Sprint(semantic["action_id"])
		binding, err := tx.ExecContext(ctx, `UPDATE channel_pending_actions SET provider_message_id=? WHERE id=? AND instance_id=? AND conversation_id=? AND status='pending' AND (provider_message_id='' OR provider_message_id=?)`, providerMessageID, actionID, instanceID, conversationID, providerMessageID)
		if err != nil {
			return err
		}
		if affected, _ := binding.RowsAffected(); affected != 1 {
			var status, boundMessage string
			lookupErr := tx.QueryRowContext(ctx, `SELECT status,provider_message_id FROM channel_pending_actions WHERE id=?`, actionID).Scan(&status, &boundMessage)
			if lookupErr != nil || (status == "pending" && boundMessage != providerMessageID) {
				return fmt.Errorf("pending action provider message binding conflict")
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE channel_delivery_attempts
		SET outcome='provider_accepted',provider_request_id=?,finished_at=?,
		    feishu_thread_id=COALESCE(NULLIF(?,''),feishu_thread_id)
		WHERE delivery_id=? AND lease_id=?`, providerRequestID, timeString(at), providerThreadID, id, leaseID); err != nil {
		return err
	}
	if providerMessageID != "" {
		if err := recordFeishuTopicParticipation(ctx, tx, instanceID, conversationID, id, leaseID, providerThreadID, at); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) NackChannelDelivery(ctx context.Context, instanceID, id, leaseID, errorCode, certainty string, retryAfter time.Duration, permanent bool, providerRequestID string, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := nackChannelDeliveryTx(ctx, tx, instanceID, id, leaseID, errorCode, certainty, retryAfter, permanent, providerRequestID, at); err != nil {
		return err
	}
	return tx.Commit()
}

func nackChannelDeliveryTx(ctx context.Context, tx *sql.Tx, instanceID, id, leaseID, errorCode, certainty string, retryAfter time.Duration, permanent bool, providerRequestID string, at time.Time) error {
	state := "pending"
	available := at.Add(retryAfter)
	if permanent {
		state = "dead_letter"
		available = at
	}
	result, err := tx.ExecContext(ctx, `UPDATE channel_delivery_outbox SET state=?,available_at=?,lease_id='',lease_until='',last_error_code=?,outcome_certainty=?,updated_at=? WHERE id=? AND instance_id=? AND state='leased' AND lease_id=?`+appDeliveryLease,
		state, timeString(available), errorCode, certainty, timeString(at), id, instanceID, leaseID)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		var exists bool
		lookupErr := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM channel_delivery_attempts WHERE delivery_id=? AND lease_id=? AND finished_at<>'')`, id, leaseID).Scan(&exists)
		if lookupErr == nil && exists {
			return nil
		}
		return ErrChannelRevision
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_delivery_attempts SET outcome=?,error_code=?,retry_after_ms=?,provider_request_id=?,finished_at=?,certainty=? WHERE delivery_id=? AND lease_id=?`,
		state, errorCode, retryAfter.Milliseconds(), providerRequestID, timeString(at), certainty, id, leaseID); err != nil {
		return err
	}
	return nil
}

func (s *Store) ReplayChannelDelivery(ctx context.Context, id, ownerInstanceID string, at time.Time) (domain.ChannelDelivery, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.ChannelDelivery{}, err
	}
	defer tx.Rollback()
	original, err := scanChannelDelivery(tx.QueryRowContext(ctx, `SELECT `+channelDeliveryColumns+` FROM channel_delivery_outbox WHERE id=? AND instance_id=?`, id, ownerInstanceID))
	if err != nil {
		return domain.ChannelDelivery{}, err
	}
	if original.State != "dead_letter" {
		return domain.ChannelDelivery{}, fmt.Errorf("delivery is not a dead letter")
	}
	if original.SubscriptionID != "" {
		var stale bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(`+staleRouteSubscriptions+` AND sub.id=?)`, original.SubscriptionID).Scan(&stale); err != nil {
			return domain.ChannelDelivery{}, err
		}
		if stale {
			return domain.ChannelDelivery{}, &ChannelRouteError{Code: ChannelRouteErrorRouteChanged, Message: "这条消息所属的群绑定已解除或被接管，不能在新绑定上重发"}
		}
	}
	var generation int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(replay_generation),0)+1 FROM channel_delivery_outbox WHERE conversation_id=? AND stream_sequence=?`, original.ConversationID, original.StreamSequence).Scan(&generation); err != nil {
		return domain.ChannelDelivery{}, err
	}
	replay := original
	replay.ID = domain.NewID("channel_delivery")
	replay.ReplayGeneration, replay.ReplayOfID = generation, original.ID
	replay.IdempotencyKey = original.IdempotencyKey + ":replay:" + fmt.Sprint(generation)
	replay.State, replay.Attempts, replay.ProviderMessageID, replay.LastErrorCode, replay.OutcomeCertainty = "pending", 0, "", "", ""
	replay.FirstAttemptAt, replay.AvailableAt, replay.LeaseUntil, replay.DeliveredAt = time.Time{}, at, time.Time{}, time.Time{}
	replay.LeaseID, replay.CreatedAt, replay.UpdatedAt = "", at, at
	if _, err := tx.ExecContext(ctx, `UPDATE channel_delivery_outbox SET state='replayed',updated_at=? WHERE id=? AND state='dead_letter'`, timeString(at), original.ID); err != nil {
		return domain.ChannelDelivery{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_delivery_outbox(id,instance_id,conversation_id,subscription_id,source_event_sequence,stream_sequence,replay_generation,replay_of_id,idempotency_key,coalesce_key,payload_version,semantic_payload_json,state,attempts,first_attempt_at,available_at,lease_id,lease_until,provider_message_id,last_error_code,outcome_certainty,created_at,updated_at,delivered_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		replay.ID, replay.InstanceID, replay.ConversationID, nullableString(replay.SubscriptionID), replay.SourceEventSequence, replay.StreamSequence,
		replay.ReplayGeneration, replay.ReplayOfID, replay.IdempotencyKey, replay.CoalesceKey, replay.PayloadVersion, encodeJSON(replay.SemanticPayload), replay.State, 0,
		"", timeString(at), "", "", "", "", "", timeString(at), timeString(at), ""); err != nil {
		return domain.ChannelDelivery{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.ChannelDelivery{}, err
	}
	return replay, nil
}

func (s *Store) SkipChannelDelivery(ctx context.Context, id, instanceID string, at time.Time) error {
	result, err := s.db.ExecContext(ctx, `UPDATE channel_delivery_outbox SET state='skipped',updated_at=? WHERE id=? AND instance_id=? AND state='dead_letter'`, timeString(at), id, instanceID)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return ErrChannelRevision
	}
	return nil
}

// channelOutboxHealthQuery forces the v117 partial indexes. The outer read is
// a bounded SCAN of idx_channel_delivery_health, which contains only
// pending/leased/dead_letter rows (never terminal history); the correlated
// last-error lookup is a SEARCH of idx_channel_delivery_health_error.
// queued_unattempted marks an attempts=0 pending row that is behind an earlier
// pending/leased row in the same conversation. ClaimChannelDeliveries will not
// claim it yet, so it must not use the never-claimed 5-minute threshold.
// See TestChannelOutboxHealthQueryUsesPartialIndex.
const channelOutboxHealthQuery = `
	SELECT x.instance_id,
	       SUM(CASE WHEN x.state='pending' THEN 1 ELSE 0 END),
	       SUM(CASE WHEN x.state='pending' AND x.attempts=0 AND x.queued_unattempted=0 THEN 1 ELSE 0 END),
	       SUM(CASE WHEN x.state='pending' AND x.attempts=0 AND x.queued_unattempted=1 THEN 1 ELSE 0 END),
	       SUM(CASE WHEN x.state='pending' AND x.attempts>0 THEN 1 ELSE 0 END),
	       MIN(CASE WHEN x.state='pending' THEN x.created_at END),
	       MIN(CASE WHEN x.state='pending' AND x.attempts=0 AND x.queued_unattempted=0 THEN x.created_at END),
	       MIN(CASE WHEN x.state='pending' AND x.attempts=0 AND x.queued_unattempted=1 THEN x.created_at END),
	       MIN(CASE WHEN x.state='pending' AND x.attempts>0 THEN x.created_at END),
	       SUM(CASE WHEN x.state='dead_letter' THEN 1 ELSE 0 END),
	       SUM(CASE WHEN x.state='leased' AND x.lease_until<>'' AND x.lease_until<=? THEN 1 ELSE 0 END),
	       MIN(CASE WHEN x.state='leased' AND x.lease_until<>'' AND x.lease_until<=? THEN x.lease_until END),
	       COALESCE((
	         SELECT e.last_error_code FROM channel_delivery_outbox e INDEXED BY idx_channel_delivery_health_error
	         WHERE e.instance_id=x.instance_id
	           AND e.state IN ('pending','leased','dead_letter')
	           AND e.last_error_code<>''
	         ORDER BY e.updated_at DESC, e.id DESC LIMIT 1
	       ),'')
	FROM (
	  SELECT o.instance_id, o.state, o.attempts, o.created_at, o.lease_until,
	         CASE WHEN o.state='pending' AND o.attempts=0 AND EXISTS (
	           SELECT 1 FROM channel_delivery_outbox prior INDEXED BY idx_channel_delivery_blocking
	           WHERE prior.conversation_id=o.conversation_id
	             AND prior.state IN ('pending','leased')
	             AND (prior.stream_sequence<o.stream_sequence
	                  OR (prior.stream_sequence=o.stream_sequence AND prior.replay_generation<o.replay_generation))
	         ) THEN 1 ELSE 0 END AS queued_unattempted
	  FROM channel_delivery_outbox o INDEXED BY idx_channel_delivery_health
	  WHERE o.state IN ('pending','leased','dead_letter')
	) x
	GROUP BY x.instance_id
	ORDER BY x.instance_id`

// channelOutboxHealthFallbackQuery is channelOutboxHealthQuery without the
// INDEXED BY hints. The hints only steer the planner toward the v117/v118
// partial indexes; a database that lost them must still report the same
// counters instead of failing with "no such index".
const channelOutboxHealthFallbackQuery = `
	SELECT x.instance_id,
	       SUM(CASE WHEN x.state='pending' THEN 1 ELSE 0 END),
	       SUM(CASE WHEN x.state='pending' AND x.attempts=0 AND x.queued_unattempted=0 THEN 1 ELSE 0 END),
	       SUM(CASE WHEN x.state='pending' AND x.attempts=0 AND x.queued_unattempted=1 THEN 1 ELSE 0 END),
	       SUM(CASE WHEN x.state='pending' AND x.attempts>0 THEN 1 ELSE 0 END),
	       MIN(CASE WHEN x.state='pending' THEN x.created_at END),
	       MIN(CASE WHEN x.state='pending' AND x.attempts=0 AND x.queued_unattempted=0 THEN x.created_at END),
	       MIN(CASE WHEN x.state='pending' AND x.attempts=0 AND x.queued_unattempted=1 THEN x.created_at END),
	       MIN(CASE WHEN x.state='pending' AND x.attempts>0 THEN x.created_at END),
	       SUM(CASE WHEN x.state='dead_letter' THEN 1 ELSE 0 END),
	       SUM(CASE WHEN x.state='leased' AND x.lease_until<>'' AND x.lease_until<=? THEN 1 ELSE 0 END),
	       MIN(CASE WHEN x.state='leased' AND x.lease_until<>'' AND x.lease_until<=? THEN x.lease_until END),
	       COALESCE((
	         SELECT e.last_error_code FROM channel_delivery_outbox e
	         WHERE e.instance_id=x.instance_id
	           AND e.state IN ('pending','leased','dead_letter')
	           AND e.last_error_code<>''
	         ORDER BY e.updated_at DESC, e.id DESC LIMIT 1
	       ),'')
	FROM (
	  SELECT o.instance_id, o.state, o.attempts, o.created_at, o.lease_until,
	         CASE WHEN o.state='pending' AND o.attempts=0 AND EXISTS (
	           SELECT 1 FROM channel_delivery_outbox prior
	           WHERE prior.conversation_id=o.conversation_id
	             AND prior.state IN ('pending','leased')
	             AND (prior.stream_sequence<o.stream_sequence
	                  OR (prior.stream_sequence=o.stream_sequence AND prior.replay_generation<o.replay_generation))
	         ) THEN 1 ELSE 0 END AS queued_unattempted
	  FROM channel_delivery_outbox o
	  WHERE o.state IN ('pending','leased','dead_letter')
	) x
	GROUP BY x.instance_id
	ORDER BY x.instance_id`

// ChannelOutboxHealth aggregates the non-terminal outbound queue per instance.
// It reads counters, timestamps and error codes only. There is intentionally
// no row LIMIT: every instance with non-terminal work is returned, so a
// truncated result can never make an unchecked channel look healthy.
func (s *Store) ChannelOutboxHealth(ctx context.Context, now time.Time) (map[string]domain.ChannelOutboxHealth, error) {
	rows, err := s.queryWithIndexFallback(ctx, channelOutboxHealthQuery, channelOutboxHealthFallbackQuery, timeString(now), timeString(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]domain.ChannelOutboxHealth{}
	for rows.Next() {
		var item domain.ChannelOutboxHealth
		var oldest, oldestStuck, oldestQueued, oldestAttempted, oldestExpiredLease sql.NullString
		if err := rows.Scan(
			&item.InstanceID, &item.Pending, &item.StuckPending, &item.QueuedPending, &item.AttemptedPending,
			&oldest, &oldestStuck, &oldestQueued, &oldestAttempted, &item.DeadLetter,
			&item.ExpiredLeases, &oldestExpiredLease, &item.LastErrorCode,
		); err != nil {
			return nil, err
		}
		if oldest.Valid {
			item.OldestPendingAt = parseTime(oldest.String)
		}
		if oldestStuck.Valid {
			item.OldestUnattemptedPendingAt = parseTime(oldestStuck.String)
		}
		if oldestQueued.Valid {
			item.OldestQueuedPendingAt = parseTime(oldestQueued.String)
		}
		if oldestAttempted.Valid {
			item.OldestAttemptedPendingAt = parseTime(oldestAttempted.String)
		}
		if oldestExpiredLease.Valid {
			item.OldestExpiredLeaseAt = parseTime(oldestExpiredLease.String)
		}
		result[item.InstanceID] = item
	}
	return result, rows.Err()
}

func (s *Store) ChannelDeliveries(ctx context.Context, instanceID string, limit int) ([]domain.ChannelDelivery, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+channelDeliveryColumns+` FROM channel_delivery_outbox WHERE instance_id=? ORDER BY created_at DESC LIMIT ?`, instanceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.ChannelDelivery{}
	for rows.Next() {
		item, err := scanChannelDelivery(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) ChannelDelivery(ctx context.Context, id string) (domain.ChannelDelivery, error) {
	return scanChannelDelivery(s.db.QueryRowContext(ctx, `SELECT `+channelDeliveryColumns+` FROM channel_delivery_outbox WHERE id=?`, id))
}

// ChannelDeliveryAttempts returns the sanitized audit trail for one delivery,
// oldest attempt first. Provider request IDs are retained so a failed send can
// be traced with the provider without persisting raw responses.
func (s *Store) ChannelDeliveryAttempts(ctx context.Context, deliveryID string) ([]domain.ChannelDeliveryAttempt, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,delivery_id,attempt_no,lease_id,outcome,error_code,retry_after_ms,provider_request_id,started_at,finished_at,transport,app_error FROM channel_delivery_attempts WHERE delivery_id=? ORDER BY attempt_no`, deliveryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.ChannelDeliveryAttempt{}
	for rows.Next() {
		var item domain.ChannelDeliveryAttempt
		var started, finished string
		if err := rows.Scan(&item.ID, &item.DeliveryID, &item.AttemptNo, &item.LeaseID, &item.Outcome, &item.ErrorCode, &item.RetryAfterMS, &item.ProviderRequestID, &started, &finished, &item.Transport, &item.AppError); err != nil {
			return nil, err
		}
		item.StartedAt, item.FinishedAt = parseTime(started), parseTime(finished)
		result = append(result, item)
	}
	return result, rows.Err()
}

func setChannelReplyTarget(target map[string]string, normalizedPayloadJSON string, requireThread bool) {
	payload := decodeJSON(normalizedPayloadJSON, map[string]any{})
	messageID, threadID := stringValue(payload["external_message_id"]), stringValue(payload["thread_id"])
	rootID := stringValue(payload["root_id"])
	if requireThread {
		target["thread_reply_required"] = "true"
	} else if messageID == "" && threadID == "" {
		return
	}
	target["reply_message_id"] = messageID
	target["thread_id"] = threadID
	target["root_id"] = rootID
}

func (s *Store) ChannelDeliveryTarget(ctx context.Context, conversationID string, sourceEventSequence int64) (map[string]string, error) {
	return channelDeliveryTarget(ctx, s.db, conversationID, sourceEventSequence)
}

// As in channelGroupReplyStateSQL, +sequence keeps LIMIT 1 from choosing
// a scan of the Task's chat history over a round lookup.
const channelRoundTargetSQL = `
	SELECT r.normalized_payload_json,COALESCE(json_extract(i.payload_json,'$.channel_context.actor.identity_link_id'),'')
	FROM conversation_items i
	JOIN channel_inbox_dedup r ON r.id=json_extract(i.payload_json,'$.channel_receipt_id')
	WHERE i.task_id=? AND i.round_id=? AND i.category='chat' AND i.kind='user_message' AND r.conversation_id=?
	  AND r.state='processed' AND r.outcome<>'listening_only'
	  AND (?4='' OR r.id=?4) AND ` + channelHostReceiptOpenSQL + `
	ORDER BY +i.sequence DESC LIMIT 1`

func channelHostReplyReceipt(payload map[string]any, conversationID string) string {
	receipts, _ := payload["host_reply_receipts"].(map[string]any)
	return stringValue(receipts[conversationID])
}

func channelDeliveryTarget(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, conversationID string, sourceEventSequence int64) (map[string]string, error) {
	var chatID, senderID, instanceID string
	if err := db.QueryRowContext(ctx, `SELECT external_chat_id,external_sender_id,instance_id FROM channel_conversations WHERE id=? AND status='active'`, conversationID).Scan(&chatID, &senderID, &instanceID); err != nil {
		return nil, err
	}
	target := map[string]string{"sender_id": senderID}
	if strings.HasPrefix(chatID, "open_id:") {
		target["receive_id_type"] = "open_id"
		target["receive_id"] = strings.TrimPrefix(chatID, "open_id:")
	} else {
		target["receive_id_type"] = "chat_id"
		target["receive_id"] = chatID
		target["chat_id"] = chatID
	}
	var taskID, roundID, sourcePayloadJSON string
	if sourceEventSequence > 0 {
		if err := db.QueryRowContext(ctx, `SELECT task_id,round_id,semantic_payload_json FROM channel_source_events WHERE sequence=?`, sourceEventSequence).
			Scan(&taskID, &roundID, &sourcePayloadJSON); err != nil {
			return nil, err
		}
	}
	sourcePayload := decodeJSON(sourcePayloadJSON, map[string]any{})
	replyReceiptID := strings.TrimSpace(fmt.Sprint(sourcePayload["reply_to_receipt_id"]))
	if replyReceiptID != "" && replyReceiptID != "<nil>" {
		var normalizedPayloadJSON string
		if err := db.QueryRowContext(ctx, `
			SELECT normalized_payload_json FROM channel_inbox_dedup
			WHERE id=? AND conversation_id=? AND state='processed'`,
			replyReceiptID, conversationID,
		).Scan(&normalizedPayloadJSON); err != nil {
			return nil, err
		}
		setChannelReplyTarget(target, normalizedPayloadJSON, sourcePayload["kind"] == "agent_outreach")
	} else if taskID != "" && roundID != "" {
		var receiptPayload, actorID string
		pinned := channelHostReplyReceipt(sourcePayload, conversationID)
		err := db.QueryRowContext(ctx, channelRoundTargetSQL, taskID, roundID, conversationID, pinned).Scan(&receiptPayload, &actorID)
		if err != nil && (pinned != "" || !errors.Is(err, sql.ErrNoRows)) {
			return nil, err
		}
		if err == nil {
			setChannelReplyTarget(target, receiptPayload, false)
			if target["reply_message_id"] != "" {
				var userID, name string
				err = db.QueryRowContext(ctx, `
					SELECT external_user_id,display_name FROM channel_identity_links
					WHERE id=? AND instance_id=? AND status='active'`, actorID, instanceID).Scan(&userID, &name)
				if err == nil && userID != "" {
					target["mention_user_ids"] = encodeJSON([]string{userID})
					target["mention_names"] = encodeJSON([]string{name})
				}
			}
		}
	}
	// The Owner is a real member of their own group and can be the actor whose
	// message a Task reply answers. Resolving only participant links silently
	// dropped the @ from those replies, so owner links stay mentionable too.
	if rawMentionIDs, ok := sourcePayload["mention_identity_link_ids"]; ok {
		raw, _ := json.Marshal(rawMentionIDs)
		var identityIDs []string
		if json.Unmarshal(raw, &identityIDs) == nil {
			userIDs, names := []string{}, []string{}
			seen := map[string]bool{}
			for _, identityID := range identityIDs {
				identityID = strings.TrimSpace(identityID)
				if identityID == "" || seen[identityID] {
					continue
				}
				externalUserID, displayName, err := channelMentionMember(ctx, db, conversationID, instanceID, identityID, "", "")
				if err != nil || externalUserID == "" {
					continue
				}
				seen[identityID] = true
				userIDs = append(userIDs, externalUserID)
				names = append(names, displayName)
			}
			if len(userIDs) > 0 {
				rawIDs, _ := json.Marshal(userIDs)
				rawNames, _ := json.Marshal(names)
				target["mention_user_ids"] = string(rawIDs)
				target["mention_names"] = string(rawNames)
			}
		}
	}
	if target["reply_message_id"] == "" && roundID == "" && strings.TrimSpace(fmt.Sprint(sourcePayload["kind"])) != "agent_outreach" {
		var payloadJSON string
		if err := db.QueryRowContext(ctx, `SELECT normalized_payload_json FROM channel_inbox_dedup WHERE conversation_id=? AND state='processed' AND outcome<>'listening_only'
			ORDER BY received_at DESC,rowid DESC LIMIT 1`, conversationID).Scan(&payloadJSON); err == nil {
			setChannelReplyTarget(target, payloadJSON, false)
		}
	}
	return target, nil
}

// Both transports resolve the same current group identities. A fallback
// rechecks Task approval at send time, except for the actual reply sender.
func channelMentionMember(ctx context.Context, db rowQueryer, conversation, instance, identity, task, sender string) (string, string, error) {
	var id, name string
	err := db.QueryRowContext(ctx, `SELECT i.external_user_id,i.display_name
 FROM channel_identity_links i
 JOIN channel_conversation_members m ON m.identity_link_id=i.id AND m.conversation_id=?
 JOIN channel_conversations c ON c.id=m.conversation_id AND c.instance_id=i.instance_id
 JOIN channel_instances app ON app.id=i.instance_id
 WHERE i.id=? AND i.instance_id=? AND i.status='active' AND i.role IN ('participant','owner')
 AND i.external_user_id<>COALESCE(json_extract(app.config_json,'$.runtime_bot_open_id'),'')
 AND (m.provider_active=1 OR (m.is_bot=1 AND m.observed_at<>'') OR (c.members_synced_at='' AND m.observed_at<>''))
 AND (?='' OR i.external_user_id=? OR EXISTS(
 SELECT 1 FROM channel_task_contacts t WHERE t.task_id=? AND t.conversation_id=c.id AND t.identity_link_id=i.id))`,
		conversation, identity, instance, task, sender, task).Scan(&id, &name)
	return id, name, err
}

func validateChannelOutreachThreadAnchor(ctx context.Context, tx *sql.Tx, route domain.ChannelTaskRoute, receiptID string) error {
	var state, conversationID, payloadJSON, receiptTaskID, routeTaskID, messageTaskID string
	err := tx.QueryRowContext(ctx, `
		SELECT receipt.state,COALESCE(receipt.conversation_id,''),receipt.normalized_payload_json,
		       COALESCE(group_receipt.target_task_id,''),COALESCE(receipt_route.target_task_id,''),COALESCE(message.task_id,'')
		FROM channel_inbox_dedup receipt
		LEFT JOIN channel_group_receipts group_receipt ON group_receipt.receipt_id=receipt.id
		LEFT JOIN channel_task_routes receipt_route ON receipt_route.id=group_receipt.route_id
		LEFT JOIN messages message ON message.id=receipt.aha_message_id
		WHERE receipt.id=?`, receiptID,
	).Scan(&state, &conversationID, &payloadJSON, &receiptTaskID, &routeTaskID, &messageTaskID)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("thread anchor receipt does not exist")
	}
	if err != nil {
		return err
	}
	if state != "processed" {
		return errors.New("thread anchor receipt has not been processed")
	}
	if conversationID != route.ConversationID {
		return errors.New("thread anchor receipt belongs to a different conversation")
	}
	for _, targetTaskID := range []string{receiptTaskID, routeTaskID, messageTaskID} {
		if targetTaskID != "" && targetTaskID != route.TargetTaskID {
			return errors.New("thread anchor receipt belongs to a different Task")
		}
	}
	// The anchor must come from the current binding: an anchor from before the
	// group was unbound and bound again to the same Task does not qualify.
	if err := checkTaskReceiptBindingTx(ctx, tx, route.TargetTaskID, receiptID, route); err != nil {
		return err
	}
	payload := decodeJSON(payloadJSON, map[string]any{})
	if stringValue(payload["thread_id"]) == "" {
		return errors.New("thread anchor receipt is not in a topic. A thread_id is required. Ordinary quoted replies do not qualify. Use channel_outreach without thread_anchor_receipt_id to post to the group")
	}
	return nil
}

// TaskChannelOutreachRequest is a send without an inbound receipt. When the
// Task has several routes ConversationID must name one; ExpectedRouteID pins
// an approved send to the binding the Owner saw.
type TaskChannelOutreachRequest struct {
	TaskID, TurnID, RequestID, Purpose, Message string
	ThreadAnchorReceiptID                       string
	ConversationID                              string
	ExpectedRouteID                             string
	IdentityIDs, AttachmentIDs                  []string
	At                                          time.Time
}

func (s *Store) EnqueueTaskChannelOutreach(ctx context.Context, taskID, turnID, requestID, purpose, message, threadAnchorReceiptID string, identityIDs, attachmentIDs []string, at time.Time) (domain.ChannelDelivery, string, bool, error) {
	return s.EnqueueTaskChannelOutreachTo(ctx, TaskChannelOutreachRequest{
		TaskID: taskID, TurnID: turnID, RequestID: requestID, Purpose: purpose, Message: message,
		ThreadAnchorReceiptID: threadAnchorReceiptID, IdentityIDs: identityIDs, AttachmentIDs: attachmentIDs, At: at,
	})
}

func (s *Store) EnqueueTaskChannelOutreachTo(ctx context.Context, request TaskChannelOutreachRequest) (domain.ChannelDelivery, string, bool, error) {
	taskID, turnID, requestID, purpose, message := request.TaskID, request.TurnID, request.RequestID, request.Purpose, request.Message
	threadAnchorReceiptID, identityIDs, attachmentIDs, at := request.ThreadAnchorReceiptID, request.IdentityIDs, request.AttachmentIDs, request.At
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	defer tx.Rollback()
	threadAnchorReceiptID = strings.TrimSpace(threadAnchorReceiptID)
	if threadAnchorReceiptID != "" && purpose != domain.ChannelOutreachOwnerRequest {
		return domain.ChannelDelivery{}, "", false, errors.New("thread_anchor_receipt_id requires owner-requested channel outreach in a Web Turn")
	}
	if purpose == domain.ChannelOutreachOwnerRequest {
		turn := domain.Turn{ID: turnID, TaskID: taskID, AgentID: "main"}
		if err := tx.QueryRowContext(ctx, `
			SELECT turns.inbox_batch_id FROM turns JOIN tasks ON tasks.id=turns.task_id
			WHERE turns.id=? AND turns.task_id=? AND turns.agent_id='main'
			  AND turns.status IN ('starting','running')
			  AND tasks.status NOT IN ('completed','failed','cancelled')
		`, turnID, taskID).Scan(&turn.InboxBatchID); err != nil {
			return domain.ChannelDelivery{}, "", false, err
		}
		ok, err := ownerWebTurnOnly(ctx, tx, turn)
		if err != nil || !ok {
			return domain.ChannelDelivery{}, "", false, errors.New("channel outreach requires an Owner Web Turn")
		}
	}
	route, _, err := resolveTaskChannelRoute(ctx, tx, taskID, request.ConversationID, true)
	if err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	if request.ExpectedRouteID != "" && route.ID != request.ExpectedRouteID {
		return domain.ChannelDelivery{}, "", false, &ChannelRouteError{
			Code:    ChannelRouteErrorRouteChanged,
			Message: "审批时的群聊绑定已变化，消息未发送；请重新申请",
		}
	}
	var endpointKind, conversationStatus, conversationName, instanceStatus, instanceName string
	if err := tx.QueryRowContext(ctx, `
		SELECT endpoint.kind,conversation.status,conversation.display_name,instance.status,instance.name
		FROM channel_conversations conversation
		JOIN channel_endpoints endpoint ON endpoint.id=conversation.endpoint_id
		JOIN channel_instances instance ON instance.id=conversation.instance_id
		WHERE conversation.id=? AND conversation.instance_id=?
		  AND (?<>? OR (endpoint.enabled=1 AND endpoint.instance_id=conversation.instance_id))
		`, route.ConversationID, route.InstanceID, purpose, domain.ChannelOutreachOwnerRequest).
		Scan(&endpointKind, &conversationStatus, &conversationName, &instanceStatus, &instanceName); err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	if endpointKind != domain.ChannelEndpointGroupDigitalHuman || conversationStatus != "active" || (instanceStatus != "ready" && instanceStatus != "degraded") {
		return domain.ChannelDelivery{}, "", false, errors.New("primary channel is not available for outreach")
	}
	recipients := make([]map[string]any, 0, len(identityIDs))
	for _, identityID := range identityIDs {
		var displayName, collaborationRole string
		var isBot bool
		if err := tx.QueryRowContext(ctx, `
			SELECT identity.display_name,contact.collaboration_role,member.is_bot
			FROM channel_task_contacts contact
			JOIN channel_conversation_members member
			  ON member.conversation_id=contact.conversation_id
			 AND member.identity_link_id=contact.identity_link_id
			JOIN channel_conversations conversation ON conversation.id=member.conversation_id
			JOIN channel_identity_links identity ON identity.id=member.identity_link_id
			WHERE contact.task_id=? AND contact.conversation_id=? AND contact.identity_link_id=?
			  AND identity.instance_id=? AND identity.role IN ('participant','owner') AND identity.status='active'
			  AND (
					member.provider_active=1
					OR (member.is_bot=1 AND member.observed_at<>'')
					OR (conversation.members_synced_at='' AND member.observed_at<>'')
			  )`,
			taskID, route.ConversationID, identityID, route.InstanceID).
			Scan(&displayName, &collaborationRole, &isBot); err != nil {
			return domain.ChannelDelivery{}, "", false, errors.New("channel contact is no longer available")
		}
		recipients = append(recipients, map[string]any{
			"identity_link_id": identityID, "display_name": displayName,
			"collaboration_role": collaborationRole, "is_bot": isBot,
		})
	}
	sourceKind, cardKind := "agent-channel-outreach", "conversation_channel_outreach"
	if purpose == domain.ChannelOutreachOwnerRequest {
		// Independent keys keep the HTTP blocker endpoint from replaying a Web send.
		sourceKind, cardKind = "owner-channel-outreach", "conversation_owner_channel_outreach"
	}
	sourceKey := sourceKind + ":" + taskID + ":" + turnID + ":" + requestID
	conversationItemID := stableStoreID(cardKind, taskID, turnID, requestID)
	idempotencyKey := "channel-outreach:" + sourceKey
	if item, lookupErr := scanChannelDelivery(tx.QueryRowContext(ctx, `SELECT `+channelDeliveryColumns+` FROM channel_delivery_outbox WHERE idempotency_key=?`, idempotencyKey)); lookupErr == nil {
		if item.ConversationID != route.ConversationID {
			// A retry keeps its first target. Reusing the request ID for
			// another group would otherwise report the old delivery as if it
			// had gone to the new one.
			return domain.ChannelDelivery{}, "", false, errors.New("request_id was already used for a different group in this Turn")
		}
		return item, conversationItemID, false, tx.Commit()
	} else if lookupErr != sql.ErrNoRows {
		return domain.ChannelDelivery{}, "", false, lookupErr
	}
	payload := map[string]any{
		"kind": "agent_outreach", "purpose": purpose, "task_id": taskID, "text": message,
		"mention_identity_link_ids": identityIDs,
	}
	if threadAnchorReceiptID != "" {
		if err := validateChannelOutreachThreadAnchor(ctx, tx, route, threadAnchorReceiptID); err != nil {
			return domain.ChannelDelivery{}, "", false, err
		}
		payload["reply_to_receipt_id"] = threadAnchorReceiptID
	}
	outreachThreadID := ""
	if threadAnchorReceiptID != "" {
		var anchorPayload string
		if err := tx.QueryRowContext(ctx, `SELECT normalized_payload_json FROM channel_inbox_dedup WHERE id=?`, threadAnchorReceiptID).Scan(&anchorPayload); err == nil {
			outreachThreadID = stringValue(decodeJSON(anchorPayload, map[string]any{})["thread_id"])
		}
	}
	attachments, err := s.bindAttachmentsTx(ctx, tx, taskID, conversationItemID, attachmentIDs)
	if err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	if purpose == domain.ChannelOutreachOwnerRequest {
		for _, attachment := range attachments {
			var uploaded bool
			err := tx.QueryRowContext(ctx, `
				SELECT EXISTS(SELECT 1 FROM audit_events
				WHERE action='agent.attachment.upload' AND owner_id='agent:main'
				  AND resource_type='attachment' AND resource_id=?
				  AND json_extract(data_json,'$.task_id')=? AND json_extract(data_json,'$.turn_id')=?)
			`, attachment.ID, taskID, turnID).Scan(&uploaded)
			if err != nil {
				return domain.ChannelDelivery{}, "", false, err
			}
			if !uploaded {
				return domain.ChannelDelivery{}, "", false, errors.New("attachments must be uploaded by Main in this Turn")
			}
		}
	}
	if len(attachments) > 0 {
		payload["attachments"] = attachments
	}
	sourceID := domain.NewID("channel_source_event")
	result, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO channel_source_events(id,source_key,source_revision,task_id,round_id,turn_id,conversation_item_id,event_class,event_type,semantic_payload_json,occurred_at) VALUES(?,?,1,?,'',?,?, 'message','agent_outreach',?,?)`,
		sourceID, sourceKey, taskID, turnID, conversationItemID, encodeJSON(payload), timeString(at))
	if err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	if inserted, _ := result.RowsAffected(); inserted == 0 {
		item, lookupErr := scanChannelDelivery(tx.QueryRowContext(ctx, `SELECT `+channelDeliveryColumns+` FROM channel_delivery_outbox WHERE idempotency_key=?`, idempotencyKey))
		if lookupErr != nil {
			return domain.ChannelDelivery{}, "", false, lookupErr
		}
		return item, conversationItemID, false, tx.Commit()
	}
	var sourceSequence, streamSequence int64
	if err := tx.QueryRowContext(ctx, `SELECT sequence FROM channel_source_events WHERE id=?`, sourceID).Scan(&sourceSequence); err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(stream_sequence),0)+1 FROM channel_delivery_outbox WHERE conversation_id=?`, route.ConversationID).Scan(&streamSequence); err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	var subscriptionID string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM channel_subscriptions WHERE route_id=? AND kind='task_route' AND state='active'`, route.ID).Scan(&subscriptionID); err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	deliveryID := ""
	for partIndex, part := range channelDeliveryParts(payload) {
		partID := domain.NewID("channel_delivery")
		partKey := idempotencyKey
		if partIndex > 0 {
			partKey += ":attachment:" + fmt.Sprint(part["attachment_id"])
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO channel_delivery_outbox(id,instance_id,conversation_id,subscription_id,source_event_sequence,stream_sequence,replay_generation,replay_of_id,idempotency_key,coalesce_key,payload_version,semantic_payload_json,state,attempts,first_attempt_at,available_at,lease_id,lease_until,provider_message_id,last_error_code,outcome_certainty,created_at,updated_at,delivered_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			partID, route.InstanceID, route.ConversationID, subscriptionID, sourceSequence, streamSequence+int64(partIndex), 0, nil,
			partKey, "", 1, encodeJSON(part), "pending", 0, "", timeString(at), "", "", "", "", "", timeString(at), timeString(at), ""); err != nil {
			return domain.ChannelDelivery{}, "", false, err
		}
		if partIndex == 0 {
			deliveryID = partID
		}
	}
	// An Agent outreach comes from a live Turn of this Task. An owner-approved
	// pet send has no Agent Turn behind it (its turn ID only keys the request),
	// so its card carries no round instead of failing the approved send.
	var roundID string
	if err := tx.QueryRowContext(ctx, `SELECT round_id FROM turns WHERE id=? AND task_id=?`, turnID, taskID).Scan(&roundID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.ChannelDelivery{}, "", false, err
	}
	summary := fmt.Sprintf("AHA 已向 %d 位联调人主动路由阻塞协调消息", len(recipients))
	if purpose == domain.ChannelOutreachOwnerRequest {
		summary = "AHA 已按 Owner 要求将消息加入群聊发送队列"
		auditData := map[string]any{
			"turn_id": turnID, "purpose": purpose, "delivery_id": deliveryID,
			"mentions": len(identityIDs), "attachments": len(attachmentIDs),
		}
		if threadAnchorReceiptID != "" {
			auditData["anchor_receipt_id"] = threadAnchorReceiptID
		}
		if err := appendAudit(ctx, tx, "agent:main", "agent.channel.outreach", "task", taskID, auditData, timeString(at)); err != nil {
			return domain.ChannelDelivery{}, "", false, err
		}
	}
	card := normalizeConversationItem(domain.ConversationItem{
		ID: conversationItemID, TaskID: taskID, RoundID: roundID, TurnID: turnID,
		AgentID: "aha", StreamAgentID: "main", FromAgentID: "aha", ToAgentID: "main",
		RouteKind: "channel_outreach", Category: "update", Kind: "agent_channel_outreach",
		Summary: summary,
		Payload: map[string]any{
			"purpose": purpose, "message": message, "delivery_id": deliveryID, "delivery_state": "pending",
			"channel": map[string]any{
				"conversation_id": route.ConversationID, "display_name": conversationName,
				"instance_name": instanceName, "endpoint_kind": endpointKind,
				"thread_id": outreachThreadID,
			},
			"recipients": recipients,
		},
		CreatedAt: at,
	})
	if _, err := insertConversationItem(ctx, tx, card); err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	item, err := scanChannelDelivery(tx.QueryRowContext(ctx, `SELECT `+channelDeliveryColumns+` FROM channel_delivery_outbox WHERE id=?`, deliveryID))
	if err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	return item, conversationItemID, true, tx.Commit()
}

func (s *Store) EnqueueAgentChannelReply(
	ctx context.Context,
	taskID, turnID, requestID, inboundReceiptID, message string,
	attachmentIDs []string,
	at time.Time,
) (domain.ChannelDelivery, string, bool, error) {
	return s.EnqueueAgentChannelReplyWithMentions(ctx, taskID, turnID, requestID, inboundReceiptID, message, nil, attachmentIDs, at)
}

// EnqueueAgentChannelReplyWithMentions is EnqueueAgentChannelReply plus extra
// people to @ in a group reply. The message's sender is always mentioned first;
// extraMentionIDs are identity link IDs the caller has already checked against
// the Task's channel contacts. Typing "@name" in the text notifies nobody, so
// this is the only way a reply can summon someone other than the sender. Extra
// mentions are ignored outside a group, where there is nobody else to mention.
// The reply comes from the HTTP API: requestID is the caller's own token.
func (s *Store) EnqueueAgentChannelReplyWithMentions(
	ctx context.Context,
	taskID, turnID, requestID, inboundReceiptID, message string,
	extraMentionIDs, attachmentIDs []string,
	at time.Time,
) (domain.ChannelDelivery, string, bool, error) {
	return s.EnqueueAgentChannelReplyFrom(ctx, ChannelReplyFromHTTP, taskID, turnID, requestID, inboundReceiptID, message, extraMentionIDs, attachmentIDs, at)
}

const channelReplyInboxSQL = `
	SELECT status,batch_id,delivered_turn_id,content,payload_json FROM agent_inbox
	WHERE task_id=? AND target_agent_id='main' AND ` + channelInboxReceiptFilter + `
	ORDER BY sequence DESC LIMIT 1`

const channelReplyEndedPredicate = `(json_extract(payload_json,'$.status_reason')='reply_decision_end'
 OR json_extract(payload_json,'$.receipt_reply_end') IS NOT NULL)`

const channelReplyEndedSQL = `
	SELECT EXISTS(
		SELECT 1 FROM conversation_items
		WHERE task_id=? AND ` + channelStatusReceiptFilter + `
		  AND ` + channelReplyEndedPredicate + `
	)`

// EnqueueAgentChannelReplyFrom is EnqueueAgentChannelReplyWithMentions for a
// reply that came in through origin. The caller says which endpoint it
// serves; nothing in the request decides it. An MCP reply's request ID lives
// in its own key space, so it can never be an HTTP caller's request_id (or
// the other way round) whatever the two look like, and only an MCP reply is
// matched against earlier MCP answers that say the same.
//
// message is the text as the endpoint received it. The reply is stored and
// sent trimmed; the text as received is only used to recognise an answer an
// older version queued, whose request ID hashed it whitespace and all.
func (s *Store) EnqueueAgentChannelReplyFrom(
	ctx context.Context,
	origin ChannelReplyOrigin,
	taskID, turnID, requestID, inboundReceiptID, message string,
	extraMentionIDs, attachmentIDs []string,
	at time.Time,
) (domain.ChannelDelivery, string, bool, error) {
	received := message
	message = strings.TrimSpace(message)
	requestKey, err := origin.requestKey(requestID)
	if err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	defer tx.Rollback()

	var roundID, turnInboxBatchID string
	if err := tx.QueryRowContext(ctx, `
		SELECT round_id,inbox_batch_id FROM turns
		WHERE id=? AND task_id=? AND status IN ('starting','running')`,
		turnID, taskID,
	).Scan(&roundID, &turnInboxBatchID); err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	var inboxStatus, inboxBatchID, deliveredTurnID, inboxContent, inboxPayloadJSON string
	if err := tx.QueryRowContext(ctx, channelReplyInboxSQL,
		taskID, inboundReceiptID,
	).Scan(&inboxStatus, &inboxBatchID, &deliveredTurnID, &inboxContent, &inboxPayloadJSON); err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	authorized := inboxStatus == "delivered_in_turn" && deliveredTurnID == turnID ||
		inboxStatus == "claimed_in_turn" && deliveredTurnID == turnID ||
		inboxStatus == "claimed" && inboxBatchID == turnInboxBatchID
	if !authorized {
		return domain.ChannelDelivery{}, "", false, errors.New("channel receipt is not owned by this Turn")
	}
	inboxPayload := decodeJSON(inboxPayloadJSON, map[string]any{})
	channelContext, _ := inboxPayload["channel_context"].(map[string]any)
	routeContext, _ := channelContext["route"].(map[string]any)
	// An Owner decision on a permission card is a normal inbound receipt but
	// not a bot mention. The following Turn must still be able to answer the
	// group: it resumes the applicant's request rather than replying to a new
	// group message.
	permissionContext, _ := channelContext["permission_request"].(map[string]any)
	permissionApproved := stringValue(permissionContext["decision"]) == "approved"
	if strings.TrimSpace(fmt.Sprint(routeContext["mode"])) != "task_route" {
		return domain.ChannelDelivery{}, "", false, errors.New("channel receipt is not routed to this Task")
	}
	conversationID := strings.TrimSpace(fmt.Sprint(channelContext["conversation_id"]))
	instanceID := strings.TrimSpace(fmt.Sprint(channelContext["instance_id"]))
	actor, _ := channelContext["actor"].(map[string]any)
	actorID := strings.TrimSpace(fmt.Sprint(actor["identity_link_id"]))
	actorName := strings.TrimSpace(fmt.Sprint(actor["display_name"]))
	actorIsBot, _ := actor["is_bot"].(bool)

	route, err := scanChannelTaskRoute(tx.QueryRowContext(ctx, `
		SELECT id,instance_id,conversation_id,target_task_id,state,revision,pending_action_id,activated_at,exited_at,exit_reason
		FROM channel_task_routes
		WHERE target_task_id=? AND conversation_id=? AND instance_id=? AND state='active'`,
		taskID, conversationID, instanceID,
	))
	if err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	// A receipt that arrived under an earlier binding of this conversation
	// (unbound and bound again, or taken over and returned) is not answered on
	// the new binding.
	if err := checkReceiptBindingTx(ctx, tx, inboundReceiptID, stringValue(routeContext["route_id"]), route); err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	var endpointKind, conversationStatus, conversationName, instanceStatus, instanceName string
	if err := tx.QueryRowContext(ctx, `
		SELECT endpoint.kind,conversation.status,conversation.display_name,instance.status,instance.name
		FROM channel_conversations conversation
		JOIN channel_endpoints endpoint ON endpoint.id=conversation.endpoint_id
		JOIN channel_instances instance ON instance.id=conversation.instance_id
		WHERE conversation.id=? AND conversation.instance_id=?`,
		conversationID, instanceID,
	).Scan(&endpointKind, &conversationStatus, &conversationName, &instanceStatus, &instanceName); err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	if conversationStatus != "active" || (instanceStatus != "ready" && instanceStatus != "degraded") {
		return domain.ChannelDelivery{}, "", false, errors.New("task channel is unavailable")
	}
	var receiptState string
	if err := tx.QueryRowContext(ctx, `
		SELECT state FROM channel_inbox_dedup WHERE id=? AND conversation_id=?`,
		inboundReceiptID, conversationID,
	).Scan(&receiptState); err != nil || receiptState != "processed" {
		if err == nil {
			err = errors.New("channel receipt is not processed")
		}
		return domain.ChannelDelivery{}, "", false, err
	}
	var replyEnded bool
	if err := tx.QueryRowContext(ctx, channelReplyEndedSQL,
		taskID, inboundReceiptID,
	).Scan(&replyEnded); err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	if replyEnded {
		return domain.ChannelDelivery{}, "", false, ErrChannelReplyEnded
	}
	if endpointKind == domain.ChannelEndpointGroupDigitalHuman && !permissionApproved {
		state, stateErr := channelGroupReplyStateTx(ctx, tx, taskID, roundID, turnID, conversationID, inboundReceiptID)
		if stateErr != nil {
			return domain.ChannelDelivery{}, "", false, stateErr
		}
		if !state.matches {
			return domain.ChannelDelivery{}, "", false, errors.New("group receipt is not eligible for a Task reply")
		}
		if state.decision == "end" && (state.isBot || state.topicScoped) {
			return domain.ChannelDelivery{}, "", false, ErrChannelBotDialogueEnded
		}
		if state.isBot && state.decision == "" {
			if state.topicScoped {
				if err := setChannelTopicReplyDecision(ctx, tx, turnID, conversationID, state.threadID, "continue", ""); err != nil {
					return domain.ChannelDelivery{}, "", false, err
				}
			} else if _, err := tx.ExecContext(ctx, `
				UPDATE turns SET channel_reply_decision='continue'
				WHERE id=? AND task_id=? AND COALESCE(channel_reply_decision,'')=''`,
				turnID, taskID,
			); err != nil {
				return domain.ChannelDelivery{}, "", false, err
			}
		}
	}

	sourceKey := "agent-channel-reply:" + taskID + ":" + inboundReceiptID + ":" + requestKey
	conversationItemID := stableStoreID("conversation_channel_reply", taskID, turnID, inboundReceiptID, requestKey)
	idempotencyKey := "channel-reply:" + sourceKey
	if item, lookupErr := scanChannelDelivery(tx.QueryRowContext(ctx, `SELECT `+channelDeliveryColumns+` FROM channel_delivery_outbox WHERE idempotency_key=?`, idempotencyKey)); lookupErr == nil {
		return item, conversationItemID, false, tx.Commit()
	} else if lookupErr != sql.ErrNoRows {
		return domain.ChannelDelivery{}, "", false, lookupErr
	}

	replyToReceiptID := inboundReceiptID
	recipientID, recipientName, recipientIsBot := actorID, actorName, actorIsBot
	if permissionApproved {
		// Quote the applicant's original request and notify them, instead of
		// answering the Owner's card click with an @ to the Owner.
		if applicantReceiptID := stringValue(permissionContext["applicant_receipt_id"]); applicantReceiptID != "" {
			replyToReceiptID = applicantReceiptID
		}
		if applicantID := stringValue(permissionContext["applicant_identity_link_id"]); applicantID != "" {
			recipientID = applicantID
			recipientName = stringValue(permissionContext["applicant_name"])
			recipientIsBot = boolValue(permissionContext["applicant_is_bot"])
		}
	}
	payload := map[string]any{
		"kind": "agent_reply", "task_id": taskID, "text": message,
		"reply_to_receipt_id": replyToReceiptID,
	}
	if endpointKind == domain.ChannelEndpointGroupDigitalHuman {
		mentionIDs := make([]string, 0, len(extraMentionIDs)+1)
		seenMention := map[string]bool{}
		for _, identityID := range append([]string{recipientID}, extraMentionIDs...) {
			identityID = strings.TrimSpace(identityID)
			if identityID == "" || seenMention[identityID] {
				continue
			}
			seenMention[identityID] = true
			mentionIDs = append(mentionIDs, identityID)
		}
		if len(mentionIDs) > 0 {
			payload["mention_identity_link_ids"] = mentionIDs
		}
	}
	if origin == ChannelReplyFromMCP {
		item, found, err := equivalentChannelMCPReplyTx(ctx, tx, taskID, inboundReceiptID, received, payload["mention_identity_link_ids"], attachmentIDs)
		if err != nil {
			return domain.ChannelDelivery{}, "", false, err
		}
		if found {
			return item, conversationItemID, false, tx.Commit()
		}
	}
	attachments, err := s.bindAttachmentsTx(ctx, tx, taskID, conversationItemID, attachmentIDs)
	if err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	if len(attachments) > 0 {
		payload["attachments"] = attachments
	}
	sourceID := domain.NewID("channel_source_event")
	result, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO channel_source_events(
			id,source_key,source_revision,task_id,round_id,turn_id,conversation_item_id,
			event_class,event_type,semantic_payload_json,occurred_at
		) VALUES(?,?,1,?,?,?,?, 'message','agent_reply',?,?)`,
		sourceID, sourceKey, taskID, roundID, turnID, conversationItemID, encodeJSON(origin.sourcePayload(payload)), timeString(at),
	)
	if err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	if inserted, _ := result.RowsAffected(); inserted == 0 {
		item, lookupErr := scanChannelDelivery(tx.QueryRowContext(ctx,
			`SELECT `+channelDeliveryColumns+` FROM channel_delivery_outbox WHERE idempotency_key=?`, idempotencyKey,
		))
		if lookupErr != nil {
			return domain.ChannelDelivery{}, "", false, lookupErr
		}
		return item, conversationItemID, false, tx.Commit()
	}
	var sourceSequence, streamSequence int64
	if err := tx.QueryRowContext(ctx, `SELECT sequence FROM channel_source_events WHERE id=?`, sourceID).Scan(&sourceSequence); err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(stream_sequence),0)+1
		FROM channel_delivery_outbox WHERE conversation_id=?`, conversationID,
	).Scan(&streamSequence); err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	var subscriptionID string
	if err := tx.QueryRowContext(ctx, `
		SELECT id FROM channel_subscriptions
		WHERE route_id=? AND kind='task_route' AND state='active'`, route.ID,
	).Scan(&subscriptionID); err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	deliveryID := ""
	for partIndex, part := range channelDeliveryParts(payload) {
		partID := domain.NewID("channel_delivery")
		partKey := idempotencyKey
		if partIndex > 0 {
			partKey += ":attachment:" + fmt.Sprint(part["attachment_id"])
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO channel_delivery_outbox(
				id,instance_id,conversation_id,subscription_id,source_event_sequence,
				stream_sequence,replay_generation,replay_of_id,idempotency_key,coalesce_key,
				payload_version,semantic_payload_json,state,attempts,first_attempt_at,
				available_at,lease_id,lease_until,provider_message_id,last_error_code,
				outcome_certainty,created_at,updated_at,delivered_at
			) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			partID, instanceID, conversationID, subscriptionID, sourceSequence,
			streamSequence+int64(partIndex), 0, nil, partKey, "", 1, encodeJSON(part),
			"pending", 0, "", timeString(at), "", "", "", "", "", timeString(at), timeString(at), "",
		); err != nil {
			return domain.ChannelDelivery{}, "", false, err
		}
		if partIndex == 0 {
			deliveryID = partID
		}
	}
	card := normalizeConversationItem(domain.ConversationItem{
		ID: conversationItemID, TaskID: taskID, RoundID: roundID, TurnID: turnID,
		AgentID: "aha", StreamAgentID: "main", FromAgentID: "aha", ToAgentID: "main",
		RouteKind: "channel_route", Category: "update", Kind: "agent_channel_route",
		Summary: "AHA 已回复渠道消息：" + compactChannelReply(message),
		Payload: map[string]any{
			"status_card": true, "message_status": "replied", "status_reason": "",
			"message": message, "inbound_message": compactChannelReply(inboxContent),
			"reply_message": message, "delivery_id": deliveryID, "delivery_state": "pending",
			"inbound_receipt_id": inboundReceiptID,
			"channel": map[string]any{
				"conversation_id": conversationID, "display_name": conversationName,
				"instance_name": instanceName, "endpoint_kind": endpointKind,
				"thread_id": stringValue(channelContext["thread_id"]),
			},
			"recipient": map[string]any{
				"identity_link_id": recipientID, "display_name": recipientName, "is_bot": recipientIsBot,
			},
		},
		CreatedAt: at,
	})
	if _, err := insertConversationItem(ctx, tx, card); err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	item, err := scanChannelDelivery(tx.QueryRowContext(ctx,
		`SELECT `+channelDeliveryColumns+` FROM channel_delivery_outbox WHERE id=?`, deliveryID,
	))
	if err != nil {
		return domain.ChannelDelivery{}, "", false, err
	}
	return item, conversationItemID, true, tx.Commit()
}

func compactChannelReply(message string) string {
	text := strings.Join(strings.Fields(message), " ")
	runes := []rune(text)
	if len(runes) > 120 {
		return string(runes[:119]) + "…"
	}
	return text
}

func isNoRows(err error) bool { return errors.Is(err, sql.ErrNoRows) }

var errReceiptFromEarlierBinding = &ChannelRouteError{
	Code:    ChannelRouteErrorRouteChanged,
	Message: "这条消息来自该群之前的一次绑定，绑定已变化，不在新绑定上回复",
}

// errReceiptBindingUnknown refuses a record that never named its binding
// (written before bindings were recorded). Time order, the number of bound
// groups or the Task alone cannot prove which binding it came from.
var errReceiptBindingUnknown = &ChannelRouteError{
	Code:    ChannelRouteErrorRouteChanged,
	Message: "无法确认这条记录属于该群的当前绑定（旧记录没有记下绑定），不在当前绑定上处理；请在当前绑定下重新发送或重新申请",
}

type rowQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const channelReceiptContextRouteSQL = `
	SELECT json_extract(payload_json,'$.channel_context.route.route_id') FROM agent_inbox
	WHERE task_id=? AND ` + channelInboxReceiptFilter + `
	  AND json_type(payload_json,'$.channel_context.permission_request') IS NULL
	ORDER BY sequence ASC LIMIT 1`

// channelReceiptContextRouteTx returns the binding recorded on the Task inbox
// row the receipt was first delivered as (not a later approval continuation
// that reuses the receipt ID).
func channelReceiptContextRouteTx(ctx context.Context, q rowQueryer, taskID, receiptID string) (string, error) {
	var routeID sql.NullString
	err := q.QueryRowContext(ctx, channelReceiptContextRouteSQL, taskID, receiptID).Scan(&routeID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return strings.TrimSpace(routeID.String), err
}

// channelReceiptRouteTx returns the binding a receipt arrived under: the
// route_id its own message context recorded, or else the one on its group
// receipt row. "" means the binding cannot be proven.
func channelReceiptRouteTx(ctx context.Context, q rowQueryer, receiptID, contextRouteID string) (string, error) {
	if routeID := strings.TrimSpace(contextRouteID); routeID != "" {
		return routeID, nil
	}
	var routeID sql.NullString
	err := q.QueryRowContext(ctx, `SELECT route_id FROM channel_group_receipts WHERE receipt_id=?`, receiptID).Scan(&routeID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return strings.TrimSpace(routeID.String), err
}

// checkReceiptBindingTx confirms a receipt belongs to the binding it would be
// answered on. Only a recorded route ID proves it: from the message context,
// or else from the group receipt row. A receipt that names neither is refused.
func checkReceiptBindingTx(ctx context.Context, q rowQueryer, receiptID, contextRouteID string, route domain.ChannelTaskRoute) error {
	routeID, err := channelReceiptRouteTx(ctx, q, receiptID, contextRouteID)
	if err != nil {
		return err
	}
	switch routeID {
	case "":
		return errReceiptBindingUnknown
	case route.ID:
		return nil
	}
	return errReceiptFromEarlierBinding
}

// checkTaskReceiptBindingTx is checkReceiptBindingTx for a receipt the caller
// only knows by ID: the route comes from the Task's own inbox row for it.
func checkTaskReceiptBindingTx(ctx context.Context, q rowQueryer, taskID, receiptID string, route domain.ChannelTaskRoute) error {
	contextRouteID, err := channelReceiptContextRouteTx(ctx, q, taskID, receiptID)
	if err != nil {
		return err
	}
	return checkReceiptBindingTx(ctx, q, receiptID, contextRouteID, route)
}

// ChannelReceiptOnRoute reports whether a Task's inbound receipt arrived under
// the given binding, by the same rules a reply follows. Owner-approved
// permission continuations use it so an approval made after the group was
// unbound and bound again does not carry over to the new binding.
func (s *Store) ChannelReceiptOnRoute(ctx context.Context, taskID, receiptID, routeID string) (bool, error) {
	err := checkTaskReceiptBindingTx(ctx, s.db, taskID, receiptID, domain.ChannelTaskRoute{ID: routeID})
	if errors.Is(err, errReceiptFromEarlierBinding) || errors.Is(err, errReceiptBindingUnknown) {
		return false, nil
	}
	return err == nil, err
}
