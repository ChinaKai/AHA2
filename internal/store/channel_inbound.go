package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const channelInboxColumns = `id,instance_id,external_event_id,event_type,payload_digest,normalized_payload_json,state,lease_id,lease_until,conversation_id,aha_message_id,outcome,occurred_at,received_at,processed_at`

func scanChannelInbox(scanner interface{ Scan(...any) error }) (domain.ChannelInboxReceipt, error) {
	var item domain.ChannelInboxReceipt
	var payload, leaseUntil, occurred, received, processed string
	var conversationID sql.NullString
	err := scanner.Scan(&item.ID, &item.InstanceID, &item.ExternalEventID, &item.EventType, &item.PayloadDigest, &payload,
		&item.State, &item.LeaseID, &leaseUntil, &conversationID, &item.AHAMessageID, &item.Outcome, &occurred, &received, &processed)
	item.NormalizedPayload = decodeJSON(payload, map[string]any{})
	if conversationID.Valid {
		item.ConversationID = conversationID.String
	}
	item.LeaseUntil, item.OccurredAt, item.ReceivedAt, item.ProcessedAt = parseTime(leaseUntil), parseTime(occurred), parseTime(received), parseTime(processed)
	return item, err
}

func (s *Store) ReceiveChannelInbox(ctx context.Context, item domain.ChannelInboxReceipt) (domain.ChannelInboxReceipt, bool, error) {
	if !isFeishuTopicMention(item) && item.NormalizedPayload["mentioned_owner"] != true && item.NormalizedPayload["feishu_wake"] == nil {
		return receiveChannelInbox(ctx, s.db, item)
	}
	return s.ReceiveFeishuHostMention(ctx, item, "", "")
}

// ReceiveFeishuHostMention preserves the original non-batched host route,
// including the fallback when a bound route disappears during ingress.
func (s *Store) ReceiveFeishuHostMention(ctx context.Context, item domain.ChannelInboxReceipt, chat, message string) (domain.ChannelInboxReceipt, bool, error) {
	// The group route can disappear between lookup and ingress. Keep mention
	// restoration atomic with the fallback receipt as well.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.ChannelInboxReceipt{}, false, err
	}
	defer tx.Rollback()
	if message != "" {
		existing, err := existingFeishuGroupMessage(ctx, tx, item.InstanceID, chat, message)
		if err == nil {
			return existing, true, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return domain.ChannelInboxReceipt{}, false, err
		}
	}
	stored, duplicate, err := receiveChannelInbox(ctx, tx, item)
	if err != nil || duplicate {
		return stored, duplicate, err
	}
	if err := restoreFeishuTopicOnMention(ctx, tx, stored); err != nil {
		return domain.ChannelInboxReceipt{}, false, err
	}
	return stored, false, tx.Commit()
}

func receiveChannelInbox(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, item domain.ChannelInboxReceipt) (domain.ChannelInboxReceipt, bool, error) {
	// Both routed and host receipts must still be eligible under the write lock.
	if item.NormalizedPayload["mentioned_owner"] == true {
		if err := checkFeishuOwnerWake(ctx, db, item.InstanceID, stringValue(item.NormalizedPayload["external_chat_id"]), stringValue(item.NormalizedPayload["owner_wake_id"])); err != nil {
			return domain.ChannelInboxReceipt{}, false, err
		}
	}
	if wake, ok := item.NormalizedPayload["feishu_wake"].(map[string]any); ok {
		chat, _ := item.NormalizedPayload["external_chat_id"].(string)
		app, _ := wake["app_id"].(string)
		bot, _ := wake["bot_id"].(string)
		if err := checkFeishuWake(ctx, db, item.InstanceID, chat, app, bot, stringValue(wake["binding_id"])); err != nil {
			return domain.ChannelInboxReceipt{}, false, err
		}
	}
	result, err := db.ExecContext(ctx, `INSERT INTO channel_inbox_dedup(id,instance_id,external_event_id,event_type,payload_digest,normalized_payload_json,state,lease_id,lease_until,conversation_id,aha_message_id,outcome,occurred_at,received_at,processed_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(instance_id,external_event_id) DO NOTHING`,
		item.ID, item.InstanceID, item.ExternalEventID, item.EventType, item.PayloadDigest, encodeJSON(item.NormalizedPayload), item.State,
		item.LeaseID, timeString(item.LeaseUntil), nullableString(item.ConversationID), item.AHAMessageID, item.Outcome,
		timeString(item.OccurredAt), timeString(item.ReceivedAt), timeString(item.ProcessedAt))
	if err != nil {
		return domain.ChannelInboxReceipt{}, false, err
	}
	inserted, _ := result.RowsAffected()
	existing, err := scanChannelInbox(db.QueryRowContext(ctx, `SELECT `+channelInboxColumns+` FROM channel_inbox_dedup WHERE instance_id=? AND external_event_id=?`, item.InstanceID, item.ExternalEventID))
	if err != nil {
		return domain.ChannelInboxReceipt{}, false, err
	}
	if existing.PayloadDigest != item.PayloadDigest {
		return domain.ChannelInboxReceipt{}, false, ErrChannelInboxDigest
	}
	return existing, inserted == 0, nil
}

const (
	// Bound ClaimChannelInbox by channel_instances (enforced by FK) so both
	// polling statements seek idx_channel_inbox_claim(instance_id,state,...)
	// instead of full-scanning channel_inbox_dedup inside the writer lock.
	claimChannelInboxReclaimSQL = `UPDATE channel_inbox_dedup SET state='received',lease_id='',lease_until=''
		WHERE instance_id IN (SELECT id FROM channel_instances)
		  AND state='processing' AND lease_until>'' AND lease_until<=?`
	claimChannelInboxSelectSQL = `SELECT id FROM channel_inbox_dedup
		WHERE instance_id IN (SELECT id FROM channel_instances)
		  AND state='received' ORDER BY received_at,rowid LIMIT ?`
)

func (s *Store) ClaimChannelInbox(ctx context.Context, limit int, now time.Time, leaseDuration time.Duration) ([]domain.ChannelInboxReceipt, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, claimChannelInboxReclaimSQL, timeString(now)); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, claimChannelInboxSelectSQL, limit)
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
	items := []domain.ChannelInboxReceipt{}
	for _, id := range ids {
		leaseID := domain.NewID("channel_inbox_lease")
		result, err := tx.ExecContext(ctx, `UPDATE channel_inbox_dedup SET state='processing',lease_id=?,lease_until=? WHERE id=? AND state='received'`, leaseID, timeString(now.Add(leaseDuration)), id)
		if err != nil {
			return nil, err
		}
		if affected, _ := result.RowsAffected(); affected != 1 {
			continue
		}
		item, err := scanChannelInbox(tx.QueryRowContext(ctx, `SELECT `+channelInboxColumns+` FROM channel_inbox_dedup WHERE id=?`, id))
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Store) FinishChannelInbox(ctx context.Context, id, leaseID, state, conversationID, messageID, outcome string, at time.Time) error {
	result, err := s.db.ExecContext(ctx, `UPDATE channel_inbox_dedup SET state=?,conversation_id=?,aha_message_id=?,outcome=?,lease_id='',lease_until='',processed_at=? WHERE id=? AND state='processing' AND lease_id=?`,
		state, nullableString(conversationID), messageID, outcome, timeString(at), id, leaseID)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		var existingState, existingOutcome string
		lookupErr := s.db.QueryRowContext(ctx, `SELECT state,outcome FROM channel_inbox_dedup WHERE id=?`, id).Scan(&existingState, &existingOutcome)
		if lookupErr == nil && existingState == state && existingOutcome == outcome {
			return nil
		}
		return ErrChannelRevision
	}
	return nil
}

func (s *Store) ChannelOwnerIdentity(ctx context.Context, instanceID string) (domain.ChannelIdentityLink, error) {
	return scanChannelIdentity(s.db.QueryRowContext(ctx, `SELECT id,instance_id,owner_id,provider_tenant_id,external_user_id,union_id,role,display_name,status,linked_at,revoked_at FROM channel_identity_links WHERE instance_id=? AND role='owner' AND status='active'`, instanceID))
}

func (s *Store) RevokeChannelOwnerIdentity(ctx context.Context, instanceID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE channel_identity_links SET status='revoked',revoked_at=? WHERE instance_id=? AND role='owner' AND status='active'`, timeString(at), instanceID)
	return err
}

func (s *Store) ResetChannelExternalBinding(ctx context.Context, instanceID string, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE channel_instances SET config_json=`+clearBotIdentitySQL+` WHERE id=?`, instanceID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_feishu_webhooks SET verified=0,wake_bot_id='',wake_binding_id='',challenge='',revision=lower(hex(randomblob(16))) WHERE instance_id=?`, instanceID); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `UPDATE channel_identity_links SET status='revoked',revoked_at=? WHERE instance_id=? AND status='active'`, timeString(at), instanceID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_task_routes SET state='revoked',exited_at=?,exit_reason='channel application changed' WHERE instance_id=? AND state='active'`, timeString(at), instanceID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_subscriptions SET state='revoked',updated_at=? WHERE instance_id=? AND state='active'`, timeString(at), instanceID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_sessions SET status='closed',closed_at=? WHERE status='active' AND conversation_id IN (SELECT id FROM channel_conversations WHERE instance_id=?)`, timeString(at), instanceID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_conversations SET status='closed',updated_at=? WHERE instance_id=? AND status='active'`, timeString(at), instanceID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_handoffs SET owner_conversation_id=NULL,updated_at=? WHERE instance_id=? AND state IN ('pending_owner','accepted_todo')`, timeString(at), instanceID); err != nil {
		return err
	}
	return tx.Commit()
}

func scanChannelIdentity(scanner interface{ Scan(...any) error }) (domain.ChannelIdentityLink, error) {
	var item domain.ChannelIdentityLink
	var ownerID sql.NullString
	var linked, revoked string
	err := scanner.Scan(&item.ID, &item.InstanceID, &ownerID, &item.ProviderTenantID, &item.ExternalUserID, &item.UnionID, &item.Role, &item.DisplayName, &item.Status, &linked, &revoked)
	if ownerID.Valid {
		item.OwnerID = ownerID.String
	}
	item.LinkedAt, item.RevokedAt = parseTime(linked), parseTime(revoked)
	return item, err
}

func (s *Store) BindChannelOwnerIdentity(ctx context.Context, item domain.ChannelIdentityLink) (domain.ChannelIdentityLink, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.ChannelIdentityLink{}, err
	}
	defer tx.Rollback()
	existing, err := scanChannelIdentity(tx.QueryRowContext(ctx, `SELECT id,instance_id,owner_id,provider_tenant_id,external_user_id,union_id,role,display_name,status,linked_at,revoked_at FROM channel_identity_links WHERE instance_id=? AND role='owner' AND status='active'`, item.InstanceID))
	if err == nil && existing.ExternalUserID != item.ExternalUserID {
		return domain.ChannelIdentityLink{}, errors.New("channel instance already has an owner")
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.ChannelIdentityLink{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_identity_links(id,instance_id,owner_id,provider_tenant_id,external_user_id,union_id,role,display_name,status,linked_at,revoked_at) VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(instance_id,external_user_id) DO UPDATE SET owner_id=excluded.owner_id,provider_tenant_id=excluded.provider_tenant_id,union_id=excluded.union_id,role='owner',display_name=excluded.display_name,status='active',linked_at=excluded.linked_at,revoked_at=''`,
		item.ID, item.InstanceID, item.OwnerID, item.ProviderTenantID, item.ExternalUserID, item.UnionID, "owner", item.DisplayName, "active", timeString(item.LinkedAt), ""); err != nil {
		return domain.ChannelIdentityLink{}, err
	}
	bound, err := scanChannelIdentity(tx.QueryRowContext(ctx, `SELECT id,instance_id,owner_id,provider_tenant_id,external_user_id,union_id,role,display_name,status,linked_at,revoked_at FROM channel_identity_links WHERE instance_id=? AND external_user_id=?`, item.InstanceID, item.ExternalUserID))
	if err != nil {
		return domain.ChannelIdentityLink{}, err
	}
	return bound, tx.Commit()
}

func (s *Store) UpsertChannelParticipant(ctx context.Context, item domain.ChannelIdentityLink) (domain.ChannelIdentityLink, error) {
	return s.upsertChannelParticipant(ctx, item, false)
}

// UpsertObservedChannelParticipant keeps a previously resolved display name
// when a later provider event omits it or only carries one of AHA's own
// placeholder names. The fallback is only used for a new identity that has
// never had a real name; any later real name still replaces a stored
// placeholder.
func (s *Store) UpsertObservedChannelParticipant(ctx context.Context, item domain.ChannelIdentityLink, fallbackDisplayName string) (domain.ChannelIdentityLink, error) {
	name := strings.TrimSpace(item.DisplayName)
	preserveDisplayName := name == "" || domain.IsChannelFallbackDisplayName(name, item.InstanceID, item.ExternalUserID)
	if preserveDisplayName {
		item.DisplayName = strings.TrimSpace(fallbackDisplayName)
		if item.DisplayName == "" {
			item.DisplayName = name
		}
	}
	return s.upsertChannelParticipant(ctx, item, preserveDisplayName)
}

func (s *Store) upsertChannelParticipant(ctx context.Context, item domain.ChannelIdentityLink, preserveDisplayName bool) (domain.ChannelIdentityLink, error) {
	_, err := s.db.ExecContext(ctx, `INSERT INTO channel_identity_links(id,instance_id,owner_id,provider_tenant_id,external_user_id,union_id,role,display_name,status,linked_at,revoked_at) VALUES(?,?,NULL,?,?,?,?,?,?,?,?) ON CONFLICT(instance_id,external_user_id) DO UPDATE SET provider_tenant_id=excluded.provider_tenant_id,union_id=excluded.union_id,display_name=CASE WHEN ? AND TRIM(channel_identity_links.display_name)<>'' THEN channel_identity_links.display_name ELSE excluded.display_name END,status=CASE WHEN channel_identity_links.role='owner' THEN channel_identity_links.status ELSE 'active' END,linked_at=CASE WHEN channel_identity_links.role='owner' THEN channel_identity_links.linked_at ELSE excluded.linked_at END,revoked_at=CASE WHEN channel_identity_links.role='owner' THEN channel_identity_links.revoked_at ELSE '' END`,
		item.ID, item.InstanceID, item.ProviderTenantID, item.ExternalUserID, item.UnionID, "participant", item.DisplayName, "active", timeString(item.LinkedAt), "", preserveDisplayName)
	if err != nil {
		return domain.ChannelIdentityLink{}, err
	}
	return scanChannelIdentity(s.db.QueryRowContext(ctx, `SELECT id,instance_id,owner_id,provider_tenant_id,external_user_id,union_id,role,display_name,status,linked_at,revoked_at FROM channel_identity_links WHERE instance_id=? AND external_user_id=?`, item.InstanceID, item.ExternalUserID))
}

func (s *Store) ChannelEndpoint(ctx context.Context, instanceID, kind string) (domain.ChannelEndpoint, error) {
	var item domain.ChannelEndpoint
	var config, created, updated string
	err := s.db.QueryRowContext(ctx, `SELECT id,instance_id,kind,enabled,config_json,created_at,updated_at FROM channel_endpoints WHERE instance_id=? AND kind=?`, instanceID, kind).
		Scan(&item.ID, &item.InstanceID, &item.Kind, &item.Enabled, &config, &created, &updated)
	item.Config = decodeJSON(config, map[string]any{})
	item.CreatedAt, item.UpdatedAt = parseTime(created), parseTime(updated)
	return item, err
}

func scanChannelConversation(scanner interface{ Scan(...any) error }) (domain.ChannelConversation, error) {
	var item domain.ChannelConversation
	var ownerIdentity, hostTask sql.NullString
	var created, updated string
	err := scanner.Scan(&item.ID, &item.InstanceID, &item.EndpointID, &item.ScopeKeyVersion, &item.ScopeKey, &item.ExternalChatID, &item.ExternalSenderID, &item.DisplayName, &ownerIdentity, &hostTask, &item.Status, &created, &updated)
	if ownerIdentity.Valid {
		item.OwnerIdentityLinkID = ownerIdentity.String
	}
	if hostTask.Valid {
		item.HostTaskID = hostTask.String
	}
	item.CreatedAt, item.UpdatedAt = parseTime(created), parseTime(updated)
	return item, err
}

func (s *Store) ChannelConversationByScope(ctx context.Context, endpointID string, scopeVersion int, scopeKey string) (domain.ChannelConversation, error) {
	return scanChannelConversation(s.db.QueryRowContext(ctx, `SELECT id,instance_id,endpoint_id,scope_key_version,scope_key,external_chat_id,external_sender_id,display_name,owner_identity_link_id,host_task_id,status,created_at,updated_at FROM channel_conversations WHERE endpoint_id=? AND scope_key_version=? AND scope_key=?`, endpointID, scopeVersion, scopeKey))
}

func (s *Store) ChannelConversation(ctx context.Context, id string) (domain.ChannelConversation, error) {
	return scanChannelConversation(s.db.QueryRowContext(ctx, `SELECT id,instance_id,endpoint_id,scope_key_version,scope_key,external_chat_id,external_sender_id,display_name,owner_identity_link_id,host_task_id,status,created_at,updated_at FROM channel_conversations WHERE id=?`, id))
}

func (s *Store) PreferredChannelGroupConversation(ctx context.Context, endpointID, externalChatID string) (domain.ChannelConversation, error) {
	return scanChannelConversation(s.db.QueryRowContext(ctx, `
		SELECT c.id,c.instance_id,c.endpoint_id,c.scope_key_version,c.scope_key,c.external_chat_id,c.external_sender_id,
		       c.display_name,c.owner_identity_link_id,c.host_task_id,c.status,c.created_at,c.updated_at
		FROM channel_conversations c
		WHERE c.endpoint_id=? AND c.external_chat_id=? AND c.status='active'
		ORDER BY CASE WHEN EXISTS(
		             SELECT 1 FROM channel_task_routes route
		             WHERE route.conversation_id=c.id AND route.state='active'
		         ) THEN 0 ELSE 1 END,
		         c.scope_key_version DESC,c.updated_at DESC,c.id DESC
		LIMIT 1`, endpointID, externalChatID))
}

func (s *Store) PromoteChannelConversationScope(ctx context.Context, id string, scopeVersion int, scopeKey, displayName string, at time.Time) error {
	// A placeholder name must not replace the name the group already has.
	displayName = strings.TrimSpace(displayName)
	if name := displayName; name != "" {
		var instanceID, chatID string
		if err := s.db.QueryRowContext(ctx, `SELECT instance_id,external_chat_id FROM channel_conversations WHERE id=?`, id).Scan(&instanceID, &chatID); err == nil &&
			domain.IsChannelFallbackDisplayName(name, instanceID, chatID) {
			displayName = ""
		}
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE channel_conversations
		SET scope_key_version=?,scope_key=?,
		    display_name=CASE WHEN TRIM(?)<>'' THEN ? ELSE display_name END,
		    updated_at=?
		WHERE id=? AND status='active'`,
		scopeVersion, scopeKey, displayName, displayName, timeString(at), id)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return ErrChannelRevision
	}
	return nil
}

func (s *Store) OwnerChannelConversation(ctx context.Context, instanceID string) (domain.ChannelConversation, error) {
	return scanChannelConversation(s.db.QueryRowContext(ctx, `SELECT c.id,c.instance_id,c.endpoint_id,c.scope_key_version,c.scope_key,c.external_chat_id,c.external_sender_id,c.display_name,c.owner_identity_link_id,c.host_task_id,c.status,c.created_at,c.updated_at FROM channel_conversations c JOIN channel_endpoints e ON e.id=c.endpoint_id WHERE c.instance_id=? AND e.kind='assistant_dm' AND c.status='active'`, instanceID))
}

func (s *Store) CreateChannelConversation(ctx context.Context, item domain.ChannelConversation, session domain.ChannelSession) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_conversations(id,instance_id,endpoint_id,scope_key_version,scope_key,external_chat_id,external_sender_id,display_name,owner_identity_link_id,host_task_id,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		item.ID, item.InstanceID, item.EndpointID, item.ScopeKeyVersion, item.ScopeKey, item.ExternalChatID, item.ExternalSenderID, item.DisplayName, nullableString(item.OwnerIdentityLinkID), nullableString(item.HostTaskID), item.Status, timeString(item.CreatedAt), timeString(item.UpdatedAt)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_sessions(id,conversation_id,generation,mode,status,inbound_cursor,outbound_cursor,started_at,closed_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		session.ID, item.ID, session.Generation, session.Mode, session.Status, session.InboundCursor, session.OutboundCursor, timeString(session.StartedAt), timeString(session.ClosedAt)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) UpdateChannelConversationDisplayName(ctx context.Context, id, displayName string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE channel_conversations SET display_name=?,updated_at=? WHERE id=?`, displayName, timeString(at), id)
	return err
}

func (s *Store) ActiveChannelTaskRoute(ctx context.Context, conversationID string) (domain.ChannelTaskRoute, error) {
	return activeChannelTaskRouteTx(ctx, s.db, conversationID)
}

func activeChannelTaskRouteTx(ctx context.Context, q rowQueryer, conversationID string) (domain.ChannelTaskRoute, error) {
	var item domain.ChannelTaskRoute
	var pendingAction sql.NullString
	var activated, exited string
	err := q.QueryRowContext(ctx, `SELECT id,instance_id,conversation_id,target_task_id,state,revision,pending_action_id,activated_at,exited_at,exit_reason FROM channel_task_routes WHERE conversation_id=? AND state='active'`, conversationID).
		Scan(&item.ID, &item.InstanceID, &item.ConversationID, &item.TargetTaskID, &item.State, &item.Revision, &pendingAction, &activated, &exited, &item.ExitReason)
	if pendingAction.Valid {
		item.PendingActionID = pendingAction.String
	}
	item.ActivatedAt, item.ExitedAt = parseTime(activated), parseTime(exited)
	return item, err
}

func (s *Store) EnsureChannelKnowledgePolicies(ctx context.Context, instanceID, fixedIndexID string, at time.Time) error {
	endpoints, err := s.ChannelEndpoints(ctx, instanceID)
	if err != nil {
		return err
	}
	for _, endpoint := range endpoints {
		visibility := "conversation_only"
		_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO channel_knowledge_policies(id,instance_id,endpoint_id,fixed_index_entry_id,default_visibility,scope_mode,revision,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`,
			domain.NewID("channel_knowledge_policy"), instanceID, endpoint.ID, fixedIndexID, visibility, "all", 1, timeString(at), timeString(at))
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) EnqueueChannelOwnerMessage(
	ctx context.Context,
	receiptID, leaseID, conversationID string,
	message domain.Message,
	targetAgentID string,
	provenance map[string]any,
	attachmentIDs ...string,
) (domain.TaskRound, domain.AgentInboxItem, bool, bool, error) {
	return s.enqueueChannelMessage(ctx, receiptID, leaseID, conversationID, message, targetAgentID, provenance, true, attachmentIDs...)
}

// EnqueueChannelContinuationMessage resumes a channel-originated request after
// an Owner decision made outside the channel, such as a permission approval in
// AHA Web. The original receipt is already processed, so it is referenced for
// reply routing only: it is not claimed or marked processed again.
func (s *Store) EnqueueChannelContinuationMessage(
	ctx context.Context,
	receiptID, conversationID string,
	message domain.Message,
	targetAgentID string,
	provenance map[string]any,
	attachmentIDs ...string,
) (domain.TaskRound, domain.AgentInboxItem, bool, error) {
	round, inbox, createdRound, _, err := s.enqueueChannelMessage(
		ctx, receiptID, "", conversationID, message, targetAgentID, provenance, false, attachmentIDs...,
	)
	return round, inbox, createdRound, err
}

func (s *Store) enqueueChannelMessage(
	ctx context.Context,
	receiptID, leaseID, conversationID string,
	message domain.Message,
	targetAgentID string,
	provenance map[string]any,
	claimReceipt bool,
	attachmentIDs ...string,
) (domain.TaskRound, domain.AgentInboxItem, bool, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
	}
	defer tx.Rollback()
	if claimReceipt {
		var receiptState, existingMessageID string
		if err := tx.QueryRowContext(ctx, `SELECT state,aha_message_id FROM channel_inbox_dedup WHERE id=? AND lease_id=?`, receiptID, leaseID).Scan(&receiptState, &existingMessageID); err != nil {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
		}
		if existingMessageID != "" {
			inbox, err := scanInbox(tx.QueryRowContext(ctx, `SELECT `+inboxColumns+` FROM agent_inbox WHERE message_id=? ORDER BY sequence LIMIT 1`, existingMessageID))
			if err != nil {
				return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
			}
			round, err := scanRound(tx.QueryRowContext(ctx, `SELECT `+roundColumns+` FROM task_rounds WHERE id=?`, inbox.RoundID))
			if err != nil {
				return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
			}
			return round, inbox, false, false, tx.Commit()
		}
		if receiptState != "processing" {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, ErrChannelRevision
		}
		if stringValue(provenance["group_batch_id"]) != "" {
			// The first non-@ topic message may have arrived before the host existed.
			if _, err := tx.ExecContext(ctx, `UPDATE channel_group_receipts SET target_task_id=?
				WHERE receipt_id=? AND conversation_id=? AND route_id IS NULL AND target_task_id=''`,
				message.TaskID, receiptID, conversationID); err != nil {
				return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
			}
			if err := checkGroupInboxRoute(ctx, tx, receiptID, message.TaskID); err != nil {
				return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
			}
		} else if err := checkHostWakeReceipt(ctx, tx, receiptID, ""); err != nil {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
		}
	} else {
		var receiptState, receiptConversationID string
		if err := tx.QueryRowContext(ctx, `SELECT state,COALESCE(conversation_id,'') FROM channel_inbox_dedup WHERE id=?`, receiptID).Scan(&receiptState, &receiptConversationID); err != nil {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
		}
		if receiptState != "processed" || receiptConversationID != conversationID {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, ErrChannelRevision
		}
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_agents WHERE task_id=? AND agent_id=?)`, message.TaskID, targetAgentID).Scan(&exists); err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
	}
	if !exists {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, sql.ErrNoRows
	}
	var activatedFrom domain.TaskStatus
	if message.ActivateTask {
		activatedFrom, err = activateMessageTaskTx(ctx, tx, message.TaskID, message.CreatedAt, false)
		if err != nil {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
		}
	}
	round, err := scanRound(tx.QueryRowContext(ctx, `SELECT `+roundColumns+` FROM task_rounds WHERE task_id=? AND status IN ('running','waiting') ORDER BY sequence DESC LIMIT 1`, message.TaskID))
	createdRound := false
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO messages(id,task_id,turn_id,role,sender,content,created_at) VALUES(?,?,?,?,?,?,?)`,
		message.ID, message.TaskID, "", message.Role, message.Sender, message.Content, timeString(message.CreatedAt)); err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
	}
	if errors.Is(err, sql.ErrNoRows) || round.ID == "" {
		round = domain.TaskRound{ID: domain.NewID("round"), TaskID: message.TaskID, InputMessageID: message.ID, Status: domain.RoundRunning, CreatedAt: message.CreatedAt, StartedAt: message.CreatedAt}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence),0)+1 FROM task_rounds WHERE task_id=?`, message.TaskID).Scan(&round.Sequence); err != nil {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_rounds(id,task_id,sequence,input_message_id,status,created_at,started_at,finished_at) VALUES(?,?,?,?,?,?,?,?)`,
			round.ID, round.TaskID, round.Sequence, round.InputMessageID, round.Status, timeString(round.CreatedAt), timeString(round.StartedAt), ""); err != nil {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
		}
		createdRound = true
	}
	payload := map[string]any{"channel_receipt_id": receiptID, "channel_context": provenance}
	attachments, err := s.bindAttachmentsTx(ctx, tx, message.TaskID, message.ID, attachmentIDs)
	if err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
	}
	if len(attachments) > 0 {
		payload["attachments"] = attachments
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_items(id,task_id,round_id,turn_id,agent_id,stream_agent_id,from_agent_id,to_agent_id,route_kind,category,kind,summary,payload_json,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		domain.NewID("conversation"), message.TaskID, round.ID, "", "owner", targetAgentID, "owner", targetAgentID, "owner_message", "chat", "user_message", message.Content, encodeJSON(payload), timeString(message.CreatedAt)); err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
	}
	inbox := domain.AgentInboxItem{
		ID: domain.NewID("inbox"), TaskID: message.TaskID, RoundID: round.ID, TargetAgentID: targetAgentID,
		SourceAgentID: "owner", SourceKind: "owner_message", MessageID: message.ID, Content: message.Content,
		Payload: payload, Status: "pending", CreatedAt: message.CreatedAt,
	}
	if stringValue(provenance["group_batch_id"]) != "" {
		inbox.SourceKind = "channel_group_message"
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO agent_inbox(id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,message_id,content,payload_json,status,batch_id,created_at,claimed_at,processed_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		inbox.ID, inbox.TaskID, inbox.RoundID, inbox.TargetAgentID, inbox.SourceAgentID, inbox.SourceKind, "", inbox.MessageID,
		inbox.Content, encodeJSON(inbox.Payload), inbox.Status, "", timeString(inbox.CreatedAt), "", "")
	if err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
	}
	inbox.Sequence, err = result.LastInsertId()
	if err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
	}
	if claimReceipt {
		result, err = tx.ExecContext(ctx, `UPDATE channel_inbox_dedup SET state='processed',conversation_id=?,aha_message_id=?,outcome='delivered_to_task',lease_id='',lease_until='',processed_at=? WHERE id=? AND state='processing' AND lease_id=? AND aha_message_id=''`,
			conversationID, message.ID, timeString(message.CreatedAt), receiptID, leaseID)
		if err != nil {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
		}
		if affected, _ := result.RowsAffected(); affected != 1 {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, ErrChannelRevision
		}
	}
	if err := tx.Commit(); err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, err
	}
	s.reportActivation(ctx, message.TaskID, activatedFrom)
	return round, inbox, createdRound, true, nil
}

// InboxBatchChannelInput classifies the channel input of a starting batch for
// the knowledge and workspace domain gate. channel reports that any message
// carries a channel context; hosted reports that one of them came through a
// hosted conversation, meaning its route mode is anything other than
// task_route (a context without a mode counts as hosted).
//
// It answers a different question than ChannelContextForInboxBatch, which
// requires every message to share one channel context and returns
// sql.ErrNoRows as soon as a plain message appears: a batch that mixes a plain
// message with a hosted one must still be seen. Malformed payloads are an error
// so callers fail closed instead of silently classifying the batch as plain.
func (s *Store) InboxBatchChannelInput(ctx context.Context, batchID string) (channel, hosted bool, err error) {
	if batchID == "" {
		return false, false, nil
	}
	var invalid, channelRows, hostedRows int64
	err = s.db.QueryRowContext(ctx, `
SELECT COALESCE(SUM(CASE WHEN json_valid(payload_json) AND json_type(payload_json)='object' THEN 0 ELSE 1 END),0),
       COALESCE(SUM(CASE WHEN json_valid(payload_json) AND json_type(payload_json)='object'
                          AND json_type(payload_json,'$.channel_context') IS NOT NULL THEN 1 ELSE 0 END),0),
       COALESCE(SUM(CASE WHEN json_valid(payload_json) AND json_type(payload_json)='object'
                          AND json_type(payload_json,'$.channel_context') IS NOT NULL
                          AND TRIM(COALESCE(json_extract(payload_json,'$.channel_context.route.mode'),''))<>'task_route' THEN 1 ELSE 0 END),0)
FROM agent_inbox WHERE batch_id=?`, batchID).Scan(&invalid, &channelRows, &hostedRows)
	if err != nil {
		return false, false, err
	}
	if invalid > 0 {
		return false, false, errors.New("inbox batch contains a malformed payload")
	}
	return channelRows > 0, hostedRows > 0, nil
}

// OwnerWebTurnOnly requires an authenticated Owner Web message in the starting
// batch and excludes Turns that also received messages from other sources.
func (s *Store) OwnerWebTurnOnly(ctx context.Context, turn domain.Turn) (bool, error) {
	return ownerWebTurnOnly(ctx, s.db, turn)
}

var ownerWebTurnInboxQuery = `
		SELECT COALESCE(SUM(CASE WHEN batch_id=?3 THEN 1 ELSE 0 END),0),
		       COALESCE(SUM(CASE WHEN source_kind='owner_message' AND source_agent_id='owner'
		           AND json_valid(payload_json) AND json_extract(payload_json,'$.source')=?5
		           AND json_type(payload_json,'$.channel_context') IS NULL
		           AND json_type(payload_json,'$.channel_receipt_id') IS NULL
		         THEN 0 ELSE 1 END),0)
		FROM agent_inbox WHERE sequence IN (` + turnInboxScope + `)`

func ownerWebTurnOnly(ctx context.Context, db attachmentQueryer, turn domain.Turn) (bool, error) {
	if turn.InboxBatchID == "" {
		return false, nil
	}
	var initial, other int
	err := db.QueryRowContext(ctx, ownerWebTurnInboxQuery,
		turn.TaskID, turn.AgentID, turn.InboxBatchID, turn.ID, domain.OwnerWebMessageSource).Scan(&initial, &other)
	return err == nil && initial > 0 && other == 0, err
}

const channelContextForInboxBatchQuery = `SELECT payload_json FROM agent_inbox WHERE batch_id=? ORDER BY sequence`

func (s *Store) ChannelContextForInboxBatch(ctx context.Context, batchID string) (map[string]any, error) {
	if batchID == "" {
		return nil, sql.ErrNoRows
	}
	rows, err := s.db.QueryContext(ctx, channelContextForInboxBatchQuery, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result map[string]any
	var latest map[string]any
	for rows.Next() {
		var payloadJSON string
		if err := rows.Scan(&payloadJSON); err != nil {
			return nil, err
		}
		payload := decodeJSON(payloadJSON, map[string]any{})
		value, ok := payload["channel_context"].(map[string]any)
		if !ok || len(value) == 0 {
			return nil, sql.ErrNoRows
		}
		stable := map[string]any{}
		for _, key := range []string{"schema", "instance_id", "provider", "endpoint", "conversation_id", "chat_id", "route"} {
			if child, exists := value[key]; exists {
				stable[key] = child
			}
		}
		latest = value
		if result == nil {
			result = stable
			continue
		}
		if encodeJSON(result) != encodeJSON(stable) {
			return nil, errors.New("mixed channel contexts in one inbox batch")
		}
	}
	if result == nil {
		return nil, sql.ErrNoRows
	}
	if latest != nil {
		for _, key := range []string{"actor", "mentions", "inbound_receipt_id", "chat_display_name", "reply_context", "thread_id", "root_id", "group_batch_id", "mentioned_owner", "mentioned_bot"} {
			if child, exists := latest[key]; exists {
				result[key] = child
			}
		}
		// Legacy group Turns carry the consecutive-message count from their
		// receipt. Topic batches have their own accounting.
		if stringValue(latest["group_batch_id"]) == "" {
			if dialogue, exists := latest["bot_dialogue"]; exists {
				result["bot_dialogue"] = dialogue
			}
		}
	}
	return result, rows.Err()
}
