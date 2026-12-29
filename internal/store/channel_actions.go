package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const channelPendingActionColumns = `id,instance_id,conversation_id,actor_identity_link_id,operation,target_type,target_id,intent_json,preview_json,precondition_json,precondition_hash,status,provider_message_id,expires_at,consumed_at,created_at,updated_at`

func scanChannelPendingAction(scanner interface{ Scan(...any) error }) (domain.ChannelPendingAction, error) {
	var item domain.ChannelPendingAction
	var intent, preview, precondition, expires, consumed, created, updated string
	err := scanner.Scan(&item.ID, &item.InstanceID, &item.ConversationID, &item.ActorIdentityLinkID, &item.Operation, &item.TargetType,
		&item.TargetID, &intent, &preview, &precondition, &item.PreconditionHash, &item.Status, &item.ProviderMessageID,
		&expires, &consumed, &created, &updated)
	item.Intent = decodeJSON(intent, map[string]any{})
	item.Preview = decodeJSON(preview, map[string]any{})
	item.Precondition = decodeJSON(precondition, map[string]any{})
	item.ExpiresAt, item.ConsumedAt, item.CreatedAt, item.UpdatedAt = parseTime(expires), parseTime(consumed), parseTime(created), parseTime(updated)
	return item, err
}

func (s *Store) ChannelPendingAction(ctx context.Context, id string) (domain.ChannelPendingAction, error) {
	return scanChannelPendingAction(s.db.QueryRowContext(ctx, `SELECT `+channelPendingActionColumns+` FROM channel_pending_actions WHERE id=?`, id))
}

func (s *Store) CreateChannelPendingAction(ctx context.Context, item domain.ChannelPendingAction) (domain.ChannelPendingAction, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.ChannelPendingAction{}, err
	}
	defer tx.Rollback()
	if err := createChannelPendingActionTx(ctx, tx, item); err != nil {
		return domain.ChannelPendingAction{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.ChannelPendingAction{}, err
	}
	return item, nil
}

// ChannelReceiptBindingChangedMessage refuses an operation asked for on behalf
// of a channel message whose conversation is no longer bound to that Task on
// the binding the message arrived under.
const ChannelReceiptBindingChangedMessage = "这条渠道消息所属的绑定已变化（已解绑、换绑或转到其他任务），不能再按它操作，也不会生成确认卡；请在当前绑定的任务里处理"

// CreateChannelPendingActionForTaskRoute writes a pending action a Task's
// Turn asked for on behalf of one routed channel message (receiptID). In the
// same transaction as the write it checks that the message's conversation is
// still bound to taskID, on the binding the message arrived under, and that an
// exit card releases exactly that binding. When the binding moved (unbound,
// rebound, taken over or handed to another Task) nothing is written: no card,
// no delivery, and the pending action of whichever Task holds the
// conversation now stays as it is.
func (s *Store) CreateChannelPendingActionForTaskRoute(ctx context.Context, item domain.ChannelPendingAction, taskID, receiptID string) (domain.ChannelPendingAction, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.ChannelPendingAction{}, err
	}
	defer tx.Rollback()
	changed := &ChannelRouteError{
		Code: ChannelRouteErrorRouteChanged, Message: ChannelReceiptBindingChangedMessage,
		Targets: []ChannelRouteTarget{{ConversationID: item.ConversationID, ReceiptID: receiptID}},
	}
	route, err := scanChannelTaskRoute(tx.QueryRowContext(ctx, `
		SELECT id,instance_id,conversation_id,target_task_id,state,revision,pending_action_id,activated_at,exited_at,exit_reason
		FROM channel_task_routes
		WHERE conversation_id=? AND instance_id=? AND state='active'`,
		item.ConversationID, item.InstanceID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ChannelPendingAction{}, changed
	}
	if err != nil {
		return domain.ChannelPendingAction{}, err
	}
	if route.TargetTaskID != taskID {
		return domain.ChannelPendingAction{}, changed
	}
	if err := checkTaskReceiptBindingTx(ctx, tx, taskID, receiptID, route); err != nil {
		if errors.Is(err, errReceiptFromEarlierBinding) || errors.Is(err, errReceiptBindingUnknown) {
			return domain.ChannelPendingAction{}, changed
		}
		return domain.ChannelPendingAction{}, err
	}
	if item.Operation == "exit" && (stringValue(item.Precondition["route_id"]) != route.ID || item.TargetID != taskID) {
		return domain.ChannelPendingAction{}, changed
	}
	if err := createChannelPendingActionTx(ctx, tx, item); err != nil {
		return domain.ChannelPendingAction{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.ChannelPendingAction{}, err
	}
	return item, nil
}

func createChannelPendingActionTx(ctx context.Context, tx *sql.Tx, item domain.ChannelPendingAction) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE channel_pending_actions SET status='superseded',updated_at=?
		WHERE conversation_id=? AND status='pending' AND operation<>'task_permission'`,
		timeString(item.CreatedAt), item.ConversationID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_pending_actions(id,instance_id,conversation_id,actor_identity_link_id,operation,target_type,target_id,intent_json,preview_json,precondition_json,precondition_hash,status,provider_message_id,expires_at,consumed_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		item.ID, item.InstanceID, item.ConversationID, item.ActorIdentityLinkID, item.Operation, item.TargetType, item.TargetID,
		encodeJSON(item.Intent), encodeJSON(item.Preview), encodeJSON(item.Precondition), item.PreconditionHash, item.Status,
		item.ProviderMessageID, timeString(item.ExpiresAt), timeString(item.ConsumedAt), timeString(item.CreatedAt), timeString(item.UpdatedAt)); err != nil {
		return err
	}
	payload := map[string]any{"kind": "confirmation", "action_id": item.ID, "operation": item.Operation, "preview": item.Preview}
	if item.Operation != "task_permission" {
		payload["expires_at"] = timeString(item.ExpiresAt)
	}
	return enqueueChannelActionDeliveryTx(ctx, tx, item.InstanceID, item.ConversationID, item.ID+":preview", "action_preview", payload, item.CreatedAt)
}

// "+conversation_id" keeps SQLite on idx_channel_delivery_claim(instance_id,state,...)
// so skipping old menu cards only inspects pending/dead_letter rows instead of
// scanning the conversation's entire delivery history.
const skipConversationMenuCardsSQL = `UPDATE channel_delivery_outbox SET state='skipped',updated_at=?
	WHERE instance_id=? AND +conversation_id=? AND state IN ('pending','dead_letter')
	  AND json_extract(semantic_payload_json,'$.kind')='menu_card'`

func enqueueChannelActionDeliveryTx(ctx context.Context, tx *sql.Tx, instanceID, conversationID, sourceKey, eventType string, payload map[string]any, at time.Time) error {
	if payload["kind"] == "menu_card" {
		if _, err := tx.ExecContext(ctx, skipConversationMenuCardsSQL, timeString(at), instanceID, conversationID); err != nil {
			return err
		}
	}
	// A conversation can outlive the Task that hosted it: deleting that Task
	// detaches the host instead of deleting the channel history. Fall back to
	// the Task an active route points at, the same way media delivery does, and
	// refuse the delivery when nothing is left to deliver to.
	var taskID sql.NullString
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(
			(SELECT route.target_task_id FROM channel_task_routes route
			 WHERE route.conversation_id=? AND route.state='active' LIMIT 1),
			conversation.host_task_id)
		FROM channel_conversations conversation
		WHERE conversation.id=? AND conversation.instance_id=?`,
		conversationID, conversationID, instanceID).Scan(&taskID); err != nil {
		return err
	}
	if !taskID.Valid || taskID.String == "" {
		return errors.New("channel conversation has no task to deliver to")
	}
	sourceID := domain.NewID("channel_source_event")
	result, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO channel_source_events(id,source_key,source_revision,task_id,round_id,turn_id,conversation_item_id,event_class,event_type,semantic_payload_json,occurred_at) VALUES(?,?,1,?,'','','','channel_control',?,?,?)`,
		sourceID, sourceKey, taskID.String, eventType, encodeJSON(payload), timeString(at))
	if err != nil {
		return err
	}
	inserted, _ := result.RowsAffected()
	if inserted == 0 {
		return nil
	}
	var sourceSequence, streamSequence int64
	if err := tx.QueryRowContext(ctx, `SELECT sequence FROM channel_source_events WHERE id=?`, sourceID).Scan(&sourceSequence); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(stream_sequence),0)+1 FROM channel_delivery_outbox WHERE conversation_id=?`, conversationID).Scan(&streamSequence); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO channel_delivery_outbox(id,instance_id,conversation_id,subscription_id,source_event_sequence,stream_sequence,replay_generation,replay_of_id,idempotency_key,coalesce_key,payload_version,semantic_payload_json,state,attempts,first_attempt_at,available_at,lease_id,lease_until,provider_message_id,last_error_code,outcome_certainty,created_at,updated_at,delivered_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		domain.NewID("channel_delivery"), instanceID, conversationID, nil, sourceSequence, streamSequence, 0, nil,
		"channel-control:"+sourceKey, "", 1, encodeJSON(payload), "pending", 0, "", timeString(at), "", "", "", "", "", timeString(at), timeString(at), "")
	return err
}

func (s *Store) EnqueueChannelControlDelivery(ctx context.Context, instanceID, conversationID, sourceKey, eventType string, payload map[string]any, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := enqueueChannelActionDeliveryTx(ctx, tx, instanceID, conversationID, sourceKey, eventType, payload, at); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SkipEphemeralMenuCards(ctx context.Context, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE channel_delivery_outbox SET state='skipped',lease_id='',lease_until='',updated_at=? WHERE state IN ('pending','leased','dead_letter') AND json_extract(semantic_payload_json,'$.kind')='menu_card'`, timeString(at))
	return err
}

func (s *Store) BeginChannelPendingAction(ctx context.Context, id, instanceID, conversationID, actorIdentityID, providerMessageID string, at time.Time) (domain.ChannelPendingAction, bool, error) {
	result, err := s.db.ExecContext(ctx, `
		UPDATE channel_pending_actions SET status='executing',consumed_at=?,updated_at=?
		WHERE id=? AND instance_id=? AND conversation_id=? AND actor_identity_link_id=? AND provider_message_id=? AND status='pending'
		  AND CASE WHEN operation='task_permission' THEN EXISTS (
			SELECT 1 FROM task_permission_requests r
			WHERE r.id=channel_pending_actions.target_id AND r.status='pending'
			  AND r.channel_instance_id=channel_pending_actions.instance_id
			  AND r.channel_conversation_id=channel_pending_actions.conversation_id
			  AND (r.channel_action_id='' OR r.channel_action_id=channel_pending_actions.id)
		  ) ELSE expires_at>? END`,
		timeString(at), timeString(at), id, instanceID, conversationID, actorIdentityID, providerMessageID, timeString(at))
	if err != nil {
		return domain.ChannelPendingAction{}, false, err
	}
	action, lookupErr := s.ChannelPendingAction(ctx, id)
	if lookupErr != nil {
		return domain.ChannelPendingAction{}, false, lookupErr
	}
	if affected, _ := result.RowsAffected(); affected == 1 {
		return action, true, nil
	}
	if action.Status == "executing" && action.InstanceID == instanceID && action.ConversationID == conversationID && action.ActorIdentityLinkID == actorIdentityID && action.ProviderMessageID == providerMessageID {
		return action, true, nil
	}
	if action.Status == "succeeded" || action.Status == "cancelled" || action.Status == "failed" {
		return action, false, nil
	}
	return action, false, ErrChannelRevision
}

// FinishChannelPendingActionFromOwner finalizes a pending card after a Web
// Owner decision. Unlike the card-action path it does not require a provider
// message ID because the decision did not come from the chat provider.
func (s *Store) FinishChannelPendingActionFromOwner(ctx context.Context, id, targetID, status string, resultPayload map[string]any, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	action, err := scanChannelPendingAction(tx.QueryRowContext(ctx, `SELECT `+channelPendingActionColumns+` FROM channel_pending_actions WHERE id=?`, id))
	if err != nil {
		return err
	}
	if action.Status == status {
		return tx.Commit()
	}
	if action.Status != "pending" && action.Status != "executing" {
		return ErrChannelRevision
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_pending_actions SET target_id=?,status=?,consumed_at=?,updated_at=? WHERE id=? AND status IN ('pending','executing')`,
		targetID, status, timeString(at), timeString(at), id); err != nil {
		return err
	}
	payload := map[string]any{"kind": "action_result", "action_id": id, "operation": action.Operation, "status": status, "result": resultPayload, "preview": action.Preview}
	if err := enqueueChannelActionDeliveryTx(ctx, tx, action.InstanceID, action.ConversationID, id+":result:"+status, "action_result", payload, at); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) FinishChannelPendingAction(ctx context.Context, id, targetID, status string, resultPayload map[string]any, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	action, err := scanChannelPendingAction(tx.QueryRowContext(ctx, `SELECT `+channelPendingActionColumns+` FROM channel_pending_actions WHERE id=?`, id))
	if err != nil {
		return err
	}
	if action.Status == status {
		return tx.Commit()
	}
	if action.Status != "executing" {
		return ErrChannelRevision
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_pending_actions SET target_id=?,status=?,updated_at=? WHERE id=? AND status='executing'`, targetID, status, timeString(at), id); err != nil {
		return err
	}
	payload := map[string]any{"kind": "action_result", "action_id": id, "operation": action.Operation, "status": status, "result": resultPayload, "preview": action.Preview}
	if err := enqueueChannelActionDeliveryTx(ctx, tx, action.InstanceID, action.ConversationID, id+":result:"+status, "action_result", payload, at); err != nil {
		return err
	}
	return tx.Commit()
}

const privateTakeoverChangedMessage = "私聊的绑定在接管卡显示之后已有变化，这次确认没有移动任何绑定；请重新打开接管卡，按当前情况确认"

func (s *Store) ActivateChannelTaskRoute(ctx context.Context, action domain.ChannelPendingAction, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The card preview listed the routes the private chat replaces, so the
	// Owner's confirmation covers releasing exactly those. A card from before
	// the list was recorded confirms none, so any route to release refuses it.
	confirmed := []string{}
	if listed, ok := action.Precondition["release_route_ids"].([]any); ok {
		for _, id := range listed {
			confirmed = append(confirmed, fmt.Sprint(id))
		}
	}
	// The card also showed who held the private chat ("" when it was free).
	// That holder and the release list are checked here, in the transaction
	// that moves the bindings: if either changed, nothing moves and the Owner
	// confirms again. A card that never recorded the holder cannot be checked
	// and is refused the same way.
	shownOccupant, recorded := action.Precondition["occupant_route_id"].(string)
	occupant := ""
	if err := tx.QueryRowContext(ctx, `SELECT id FROM channel_task_routes WHERE conversation_id=? AND state='active'`,
		action.ConversationID).Scan(&occupant); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !recorded || occupant != shownOccupant {
		return &ChannelRouteError{Code: ChannelRouteErrorOccupantChanged, Message: privateTakeoverChangedMessage}
	}
	// The card also listed the target Task's conversations the private chat
	// would share the working context with. A card from before private chats
	// and groups could coexist listed none, so a Task that has gained another
	// conversation since refuses it the same way.
	shared := []string{}
	if listed, ok := action.Precondition["shared_route_ids"].([]any); ok {
		for _, id := range listed {
			shared = append(shared, fmt.Sprint(id))
		}
	}
	if _, err := activateChannelTaskRouteTx(ctx, tx, action.InstanceID, action.ConversationID, action.TargetID,
		channelRouteActivation{pendingActionID: action.ID, replaceExclusive: true, confirmedReleases: &confirmed, exactReleases: true, confirmedShared: &shared}, at); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_pending_actions SET status='succeeded',updated_at=? WHERE id=? AND status='executing'`, timeString(at), action.ID); err != nil {
		return err
	}
	payload := map[string]any{"kind": "action_result", "action_id": action.ID, "operation": "takeover", "status": "succeeded", "target_task_id": action.TargetID, "preview": action.Preview}
	if err := enqueueChannelActionDeliveryTx(ctx, tx, action.InstanceID, action.ConversationID, action.ID+":result:succeeded", "route_entered", payload, at); err != nil {
		return err
	}
	return tx.Commit()
}

// activateChannelTaskRouteTx routes one conversation to a Task. It supersedes
// the conversation's previous route (a takeover moves only this conversation)
// and keeps the Task's other routes. The one exception is a second Owner
// private chat: a Task holds at most one, so a new private chat releases only
// the Task's previous private chat, never a group.
func activateChannelTaskRouteTx(ctx context.Context, tx *sql.Tx, instanceID, conversationID, taskID string, opts channelRouteActivation, at time.Time) (channelRouteActivationResult, error) {
	var existing string
	err := tx.QueryRowContext(ctx, `SELECT id FROM channel_task_routes WHERE conversation_id=? AND target_task_id=? AND instance_id=? AND state='active'`,
		conversationID, taskID, instanceID).Scan(&existing)
	if err == nil {
		return channelRouteActivationResult{routeID: existing, unchanged: true}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return channelRouteActivationResult{}, err
	}
	kind, err := channelConversationEndpointKindTx(ctx, tx, instanceID, conversationID)
	if err != nil {
		return channelRouteActivationResult{}, err
	}
	others, err := activeChannelRoutesForTask(ctx, tx, taskID)
	if err != nil {
		return channelRouteActivationResult{}, err
	}
	// Only another Owner private chat conflicts: a Task has at most one, so
	// binding a private chat replaces the Task's current one (from any
	// instance) and nothing else. Groups and a private chat coexist.
	var conflicts, shared []channelRouteWithTarget
	for _, other := range others {
		if other.route.ConversationID == conversationID {
			continue
		}
		if kind == domain.ChannelEndpointAssistantDM && other.target.EndpointKind == domain.ChannelEndpointAssistantDM {
			conflicts = append(conflicts, other)
		} else {
			shared = append(shared, other)
		}
	}
	unconfirmed := len(conflicts) > 0 && !opts.replaceExclusive
	if len(conflicts) > 0 && opts.replaceExclusive && opts.confirmedReleases != nil {
		confirmed := make(map[string]bool, len(*opts.confirmedReleases))
		for _, id := range *opts.confirmedReleases {
			confirmed[strings.TrimSpace(id)] = true
		}
		for _, conflict := range conflicts {
			if !confirmed[conflict.route.ID] {
				unconfirmed = true
			}
		}
	}
	// A confirmation that must match what it showed also fails when a listed
	// route is gone or is no longer released by this bind (a card from before
	// private chats and groups could coexist listed the groups): the release it
	// described is no longer what would happen, so nothing moves.
	if opts.exactReleases && opts.confirmedReleases != nil && !unconfirmed {
		current := make(map[string]bool, len(conflicts))
		for _, conflict := range conflicts {
			current[conflict.route.ID] = true
		}
		for _, id := range *opts.confirmedReleases {
			if !current[strings.TrimSpace(id)] {
				return channelRouteActivationResult{}, &ChannelRouteError{Code: ChannelRouteErrorPrivateExclusive,
					Message: privateTakeoverChangedMessage, Targets: targetsOf(conflicts)}
			}
		}
	}
	if unconfirmed {
		message := "一个 Task 只能绑定一个 Owner 私聊；继续只会解除以下私聊，群聊绑定不变"
		if opts.replaceExclusive {
			message += "（确认之后绑定已有变化，请按当前列表重新确认）"
		}
		return channelRouteActivationResult{}, &ChannelRouteError{Code: ChannelRouteErrorPrivateExclusive, Message: message, Targets: targetsOf(conflicts)}
	}
	// Joining a Task that already has another conversation shares its working
	// context. The confirmation names the conversations it showed; one bound
	// after that is refused so the Owner confirms the current set.
	if len(shared) > 0 && opts.confirmedShared != nil {
		shown := make(map[string]bool, len(*opts.confirmedShared))
		for _, id := range *opts.confirmedShared {
			shown[strings.TrimSpace(id)] = true
		}
		for _, other := range shared {
			if !shown[other.route.ID] {
				return channelRouteActivationResult{}, &ChannelRouteError{Code: ChannelRouteErrorSharedContext,
					Message: privateTakeoverChangedMessage, Targets: targetsOf(shared)}
			}
		}
	} else if len(shared) > 0 && opts.requireSharedContextAck && !opts.sharedContextAck {
		return channelRouteActivationResult{}, &ChannelRouteError{Code: ChannelRouteErrorSharedContext, Message: ChannelSharedContextNotice, Targets: targetsOf(shared)}
	}
	// A route released because its Task finished keeps sending that Task's
	// last replies, but only until someone explicitly binds the group again.
	// A continuation of the finished Task keeps the exemption; any other new
	// binding withdraws it, so those replies never reach the group under it.
	if !opts.continuation {
		if _, err := tx.ExecContext(ctx, `
			UPDATE channel_subscriptions SET state='revoked',updated_at=?
			WHERE kind='task_route' AND state='closed' AND route_id IN (
				SELECT id FROM channel_task_routes WHERE conversation_id=? AND state='exited' AND exit_reason=?
			)`, timeString(at), conversationID, channelTerminalRouteExitReason); err != nil {
			return channelRouteActivationResult{}, err
		}
	}
	// A continuation can arrive before terminal cleanup has released the
	// finished Task's binding. It ends that binding the way cleanup would, so
	// the finished Task's queued last replies go out in either order.
	if opts.continuation {
		finished := `SELECT route.id FROM channel_task_routes route JOIN tasks task ON task.id=route.target_task_id
			WHERE route.state='active' AND route.conversation_id=? AND task.status IN (?,?)`
		if _, err := tx.ExecContext(ctx, `
			UPDATE channel_subscriptions SET state='closed',updated_at=?
			WHERE kind='task_route' AND state='active' AND route_id IN (`+finished+`)`,
			timeString(at), conversationID, domain.TaskCompleted, domain.TaskCancelled); err != nil {
			return channelRouteActivationResult{}, err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE channel_task_routes SET state='exited',revision=revision+1,exited_at=?,exit_reason=?
			WHERE id IN (`+finished+`)`,
			timeString(at), channelTerminalRouteExitReason, conversationID, domain.TaskCompleted, domain.TaskCancelled); err != nil {
			return channelRouteActivationResult{}, err
		}
	}
	// The conversation's previous Task loses only this conversation.
	if _, err := tx.ExecContext(ctx, `
		UPDATE channel_subscriptions SET state='closed',updated_at=?
		WHERE kind='task_route' AND state='active' AND route_id IN (
			SELECT id FROM channel_task_routes WHERE state='active' AND conversation_id=?
		)`, timeString(at), conversationID); err != nil {
		return channelRouteActivationResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE channel_task_routes
		SET state='superseded',revision=revision+1,exited_at=?,exit_reason='superseded by primary channel change'
		WHERE state='active' AND conversation_id=?`, timeString(at), conversationID); err != nil {
		return channelRouteActivationResult{}, err
	}
	result := channelRouteActivationResult{}
	for _, conflict := range conflicts {
		if _, err := tx.ExecContext(ctx, `UPDATE channel_subscriptions SET state='closed',updated_at=? WHERE route_id=? AND kind='task_route' AND state='active'`,
			timeString(at), conflict.route.ID); err != nil {
			return channelRouteActivationResult{}, err
		}
		updated, err := tx.ExecContext(ctx, `
			UPDATE channel_task_routes
			SET state='superseded',revision=revision+1,exited_at=?,exit_reason='superseded by private chat replacement'
			WHERE id=? AND state='active'`, timeString(at), conflict.route.ID)
		if err != nil {
			return channelRouteActivationResult{}, err
		}
		if affected, _ := updated.RowsAffected(); affected != 1 {
			return channelRouteActivationResult{}, ErrChannelRevision
		}
		if _, err := tx.ExecContext(ctx, `UPDATE channel_sessions SET mode=? WHERE conversation_id=? AND status='active'`,
			channelSessionDefaultMode(conflict.target.EndpointKind), conflict.route.ConversationID); err != nil {
			return channelRouteActivationResult{}, err
		}
		result.released = append(result.released, conflict.route)
	}
	routeID := domain.NewID("channel_route")
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_task_routes(id,instance_id,conversation_id,target_task_id,state,revision,pending_action_id,activated_at,exited_at,exit_reason) VALUES(?,?,?,?, 'active',1,?,?, '','')`,
		routeID, instanceID, conversationID, taskID, nullableString(opts.pendingActionID), timeString(at)); err != nil {
		return channelRouteActivationResult{}, err
	}
	var cursor int64
	_ = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence),0) FROM channel_source_events`).Scan(&cursor)
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_subscriptions(id,instance_id,conversation_id,route_id,source_task_id,kind,filter_version,filter_json,source_cursor,state,created_at,updated_at) VALUES(?,?,?,?,?,'task_route',1,'{}',?,'active',?,?)`,
		domain.NewID("channel_subscription"), instanceID, conversationID, routeID, taskID, cursor, timeString(at), timeString(at)); err != nil {
		return channelRouteActivationResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_sessions SET mode='task_route' WHERE conversation_id=? AND status='active'`, conversationID); err != nil {
		return channelRouteActivationResult{}, err
	}
	result.routeID = routeID
	return result, nil
}

func (s *Store) ExitChannelTaskRoute(ctx context.Context, action domain.ChannelPendingAction, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	route, err := scanChannelTaskRoute(tx.QueryRowContext(ctx, `
		SELECT id,instance_id,conversation_id,target_task_id,state,revision,pending_action_id,activated_at,exited_at,exit_reason
		FROM channel_task_routes WHERE conversation_id=? AND target_task_id=? AND state='active'`, action.ConversationID, action.TargetID))
	if err != nil {
		return errors.New("active channel route changed")
	}
	if err := exitChannelTaskRouteTx(ctx, tx, route, "owner confirmed exit", at); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_pending_actions SET status='succeeded',updated_at=? WHERE id=? AND status='executing'`, timeString(at), action.ID); err != nil {
		return err
	}
	payload := map[string]any{"kind": "action_result", "action_id": action.ID, "operation": "exit", "status": "succeeded", "preview": action.Preview}
	if err := enqueueChannelActionDeliveryTx(ctx, tx, action.InstanceID, action.ConversationID, action.ID+":result:succeeded", "route_exited", payload, at); err != nil {
		return err
	}
	return tx.Commit()
}

func exitChannelTaskRouteTx(ctx context.Context, tx *sql.Tx, route domain.ChannelTaskRoute, reason string, at time.Time) error {
	result, err := tx.ExecContext(ctx, `UPDATE channel_task_routes SET state='exited',revision=revision+1,exited_at=?,exit_reason=? WHERE id=? AND state='active'`, timeString(at), reason, route.ID)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return errors.New("active channel route changed")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_subscriptions SET state='closed',updated_at=? WHERE route_id=? AND kind='task_route' AND state='active'`, timeString(at), route.ID); err != nil {
		return err
	}
	mode := "assistant"
	var endpointKind string
	if err := tx.QueryRowContext(ctx, `SELECT e.kind FROM channel_conversations c JOIN channel_endpoints e ON e.id=c.endpoint_id WHERE c.id=?`, route.ConversationID).Scan(&endpointKind); err == nil && endpointKind == domain.ChannelEndpointGroupDigitalHuman {
		mode = "group_qa"
	}
	_, err = tx.ExecContext(ctx, `UPDATE channel_sessions SET mode=? WHERE conversation_id=? AND status='active'`, mode, route.ConversationID)
	return err
}

func (s *Store) BindChannelActionProviderMessage(ctx context.Context, actionID, instanceID, conversationID, providerMessageID string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE channel_pending_actions SET provider_message_id=? WHERE id=? AND instance_id=? AND conversation_id=? AND status='pending' AND (provider_message_id='' OR provider_message_id=?)`, providerMessageID, actionID, instanceID, conversationID, providerMessageID)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return fmt.Errorf("pending action provider message binding conflict")
	}
	return nil
}
