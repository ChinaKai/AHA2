package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func scanChannelDestination(scanner interface{ Scan(...any) error }) (domain.ChannelDestination, error) {
	var item domain.ChannelDestination
	var routeID, targetTaskID, targetTaskCode, targetTaskName sql.NullString
	var updated string
	err := scanner.Scan(
		&item.ConversationID, &item.InstanceID, &item.InstanceName, &item.ProviderKey,
		&item.EndpointKind, &item.DisplayName, &item.Status,
		&routeID, &item.RouteRevision, &targetTaskID, &targetTaskCode, &targetTaskName, &updated, &item.ExternalChatID,
	)
	if routeID.Valid {
		item.RouteID = routeID.String
	}
	if targetTaskID.Valid {
		item.TargetTaskID = targetTaskID.String
	}
	if targetTaskCode.Valid {
		item.TargetTaskCode = targetTaskCode.String
	}
	if targetTaskName.Valid {
		item.TargetTaskName = targetTaskName.String
	}
	if strings.TrimSpace(item.DisplayName) == "" {
		if item.EndpointKind == domain.ChannelEndpointAssistantDM {
			item.DisplayName = "Owner 私聊"
		} else {
			item.DisplayName = "未命名群聊"
		}
	}
	item.UpdatedAt = parseTime(updated)
	return item, err
}

const channelDestinationQuery = `
	SELECT c.id,i.id,i.name,p.provider_key,e.kind,c.display_name,c.status,
	       r.id,COALESCE(r.revision,0),r.target_task_id,t.code,t.title,c.updated_at,c.external_chat_id
	FROM channel_conversations c
	JOIN channel_instances i ON i.id=c.instance_id
	JOIN channel_plugins p ON p.id=i.plugin_id
	JOIN channel_endpoints e ON e.id=c.endpoint_id
	LEFT JOIN channel_task_routes r ON r.conversation_id=c.id AND r.state='active'
	LEFT JOIN tasks t ON t.id=r.target_task_id
	WHERE i.owner_id=? AND i.retired_at='' AND i.status IN ('ready','degraded') AND c.status='active' AND e.enabled=1
	  AND (
	    e.kind<>'group_digital_human'
	    OR c.id=(
	      SELECT candidate.id
	      FROM channel_conversations candidate
	      WHERE candidate.endpoint_id=c.endpoint_id
	        AND candidate.external_chat_id=c.external_chat_id
	        AND candidate.status='active'
	      ORDER BY CASE WHEN EXISTS(
	                 SELECT 1 FROM channel_task_routes candidate_route
	                 WHERE candidate_route.conversation_id=candidate.id AND candidate_route.state='active'
	               ) THEN 0 ELSE 1 END,
	               candidate.scope_key_version DESC,candidate.updated_at DESC,candidate.id DESC
	      LIMIT 1
	    )
	  )`

func (s *Store) ChannelDestinations(ctx context.Context, ownerID string) ([]domain.ChannelDestination, error) {
	rows, err := s.db.QueryContext(ctx, channelDestinationQuery+` ORDER BY i.name,e.kind,c.display_name,c.updated_at DESC`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.ChannelDestination{}
	for rows.Next() {
		item, err := scanChannelDestination(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) ChannelDestination(ctx context.Context, ownerID, conversationID string) (domain.ChannelDestination, error) {
	return scanChannelDestination(s.db.QueryRowContext(ctx, channelDestinationQuery+` AND c.id=?`, ownerID, conversationID))
}

type ChannelConversationContact struct {
	domain.ChannelContact
	ProviderActive bool
}

func (s *Store) ChannelContactsForConversation(ctx context.Context, instanceID, conversationID string, limit int) ([]ChannelConversationContact, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	// Keep observed participants alongside the provider roster. The provider
	// flag indicates which contacts were present in the latest roster.
	// Trim the UTC suffix so timestamps within the same second sort correctly
	// with or without fractional seconds. Empty observation times sort last.
	rows, err := s.db.QueryContext(ctx, `
		SELECT identity.id,identity.display_name,identity.role,member.is_bot,member.provider_active,
		       member.observed_at
		FROM channel_conversation_members member
		JOIN channel_identity_links identity ON identity.id=member.identity_link_id
		WHERE member.conversation_id=? AND identity.instance_id=? AND identity.status='active' AND identity.role='participant'
		  AND (member.observed_at<>'' OR member.provider_active=1)
		ORDER BY rtrim(member.observed_at, 'Z') DESC,identity.display_name,identity.id
		LIMIT ?`, conversationID, instanceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ChannelConversationContact{}
	for rows.Next() {
		var item ChannelConversationContact
		var seenAt string
		if err := rows.Scan(&item.IdentityLinkID, &item.DisplayName, &item.Role, &item.IsBot, &item.ProviderActive, &seenAt); err != nil {
			return nil, err
		}
		item.DisplayName = strings.TrimSpace(item.DisplayName)
		if item.DisplayName == "" {
			item.DisplayName = domain.ChannelFallbackMember
		}
		item.LastSeenAt = parseTime(seenAt)
		items = append(items, item)
	}
	return items, rows.Err()
}

func scanChannelTaskRoute(scanner interface{ Scan(...any) error }) (domain.ChannelTaskRoute, error) {
	var item domain.ChannelTaskRoute
	var pendingAction sql.NullString
	var activated, exited string
	err := scanner.Scan(
		&item.ID, &item.InstanceID, &item.ConversationID, &item.TargetTaskID, &item.State,
		&item.Revision, &pendingAction, &activated, &exited, &item.ExitReason,
	)
	if pendingAction.Valid {
		item.PendingActionID = pendingAction.String
	}
	item.ActivatedAt, item.ExitedAt = parseTime(activated), parseTime(exited)
	return item, err
}

// ActiveChannelTaskRouteForTask returns the Task's only active route. A Task
// bound to several conversations has no single route: callers must name a
// conversation, so this reports a ChannelRouteError instead of picking one.
func (s *Store) ActiveChannelTaskRouteForTask(ctx context.Context, taskID string) (domain.ChannelTaskRoute, error) {
	route, _, err := s.ResolveTaskChannelRoute(ctx, taskID, "", false)
	return route, err
}

// ChannelRouteHandoff names one conversation of a handoff and the source
// route the Owner selected for it.
type ChannelRouteHandoff struct {
	ConversationID string
	RouteID        string
}

// TransferOwnerChannelTaskRoutes hands several conversations from the source
// Task to a new Task in one transaction: either every named conversation
// moves (with its contacts) or none does. Each item's selected route must
// still be the conversation's active route of the source Task; a group that
// changed hands, was bound again (even to the same Task) or that the target
// already held refuses the whole handoff with a route_changed error naming
// it, so a failure never leaves part of the selection moved.
func (s *Store) TransferOwnerChannelTaskRoutes(ctx context.Context, ownerID, sourceTaskID, targetTaskID string, items []ChannelRouteHandoff, at time.Time) ([]domain.ChannelTaskRoute, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	changed := func(conversationID string) error {
		return &ChannelRouteError{
			Code:    ChannelRouteErrorRouteChanged,
			Message: "交接期间渠道绑定已变化，没有转移任何渠道，请重新选择",
			Targets: []ChannelRouteTarget{{ConversationID: conversationID}},
		}
	}
	for _, item := range items {
		var current string
		err := tx.QueryRowContext(ctx, `SELECT id FROM channel_task_routes WHERE conversation_id=? AND target_task_id=? AND state='active'`,
			item.ConversationID, sourceTaskID).Scan(&current)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if strings.TrimSpace(item.RouteID) == "" || current != item.RouteID {
			return nil, changed(item.ConversationID)
		}
	}
	routes := make([]domain.ChannelTaskRoute, 0, len(items))
	for _, item := range items {
		source := sourceTaskID
		result, err := bindOwnerChannelTaskRouteTx(ctx, tx, ChannelRouteBindInput{
			OwnerID: ownerID, TaskID: targetTaskID, ConversationID: item.ConversationID,
			ExpectedOccupantTaskID: &source, SharedContextAcknowledged: true, CopyContacts: true,
		}, at)
		routeErr, typed := IsChannelRouteError(err)
		if (typed && routeErr.Code == ChannelRouteErrorOccupantChanged) || (err == nil && result.Unchanged) {
			return nil, changed(item.ConversationID)
		}
		if err != nil {
			return nil, err
		}
		routes = append(routes, result.Route)
	}
	return routes, tx.Commit()
}

// ActivateOwnerChannelTaskRoute connects a conversation to a Task without the
// Owner confirmations. Its only caller resumes a finished Task, so it counts
// as a continuation. It keeps the
// Task's other routes and refuses a second private chat.
func (s *Store) ActivateOwnerChannelTaskRoute(ctx context.Context, instanceID, conversationID, taskID string, at time.Time) (domain.ChannelTaskRoute, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.ChannelTaskRoute{}, err
	}
	defer tx.Rollback()
	activation, err := activateChannelTaskRouteTx(ctx, tx, instanceID, conversationID, taskID, channelRouteActivation{continuation: true}, at)
	if err != nil {
		return domain.ChannelTaskRoute{}, err
	}
	route, err := scanChannelTaskRoute(tx.QueryRowContext(ctx, `
		SELECT id,instance_id,conversation_id,target_task_id,state,revision,pending_action_id,activated_at,exited_at,exit_reason
		FROM channel_task_routes WHERE id=?`, activation.routeID))
	if err != nil {
		return domain.ChannelTaskRoute{}, err
	}
	return route, tx.Commit()
}

func (s *Store) ExitOwnerChannelTaskRoute(ctx context.Context, routeID, taskID string, at time.Time) error {
	return s.exitChannelTaskRoute(ctx, routeID, taskID, "owner disconnected task channel", at)
}

const channelTerminalRouteExitReason = "task reached terminal state"

func (s *Store) ExitTerminalChannelTaskRoute(ctx context.Context, routeID, taskID string, at time.Time) error {
	return s.exitChannelTaskRoute(ctx, routeID, taskID, channelTerminalRouteExitReason, at)
}

// ChannelTaskRouteForMention includes a route that the terminal reconciler
// just released. An explicit Owner unbind or a newer route ends that history.
func (s *Store) ChannelTaskRouteForMention(ctx context.Context, conversationID string) (domain.ChannelTaskRoute, error) {
	return channelTaskRouteForMention(ctx, s.db, conversationID)
}

func channelTaskRouteForMention(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, conversationID string) (domain.ChannelTaskRoute, error) {
	return scanChannelTaskRoute(db.QueryRowContext(ctx, `
		SELECT r.id,r.instance_id,r.conversation_id,r.target_task_id,r.state,r.revision,
		       r.pending_action_id,r.activated_at,r.exited_at,r.exit_reason
		FROM channel_task_routes r
		JOIN tasks t ON t.id=r.target_task_id
		WHERE r.id=(SELECT id FROM channel_task_routes WHERE conversation_id=? ORDER BY rowid DESC LIMIT 1)
		  AND (r.state='active' OR (r.state='exited' AND r.exit_reason=? AND t.status IN (?,?)))`,
		conversationID, channelTerminalRouteExitReason, domain.TaskCompleted, domain.TaskCancelled))
}

// ContinueChannelGroupTaskRoute changes the binding and the queued mention
// receipts together. Non-mentions retain their original route and cannot
// follow a terminal Task into a continuation. Mentions queued after terminal
// cleanup released the route were stored without one; they and the
// triggering receipt move too, so each anchors replies in its own topic.
func (s *Store) ContinueChannelGroupTaskRoute(ctx context.Context, previous domain.ChannelTaskRoute, taskID, triggerReceiptID string, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := channelTaskRouteForMention(ctx, tx, previous.ConversationID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (current.ID != previous.ID || current.TargetTaskID != previous.TargetTaskID)) {
		return ErrChannelRevision
	}
	if err != nil {
		return err
	}
	var status domain.TaskStatus
	if err := tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id=?`, current.TargetTaskID).Scan(&status); err != nil {
		return err
	}
	if status != domain.TaskCompleted && status != domain.TaskCancelled {
		return ErrChannelRevision
	}
	activation, err := activateChannelTaskRouteTx(ctx, tx, current.InstanceID, current.ConversationID, taskID, channelRouteActivation{continuation: true}, at)
	if err != nil {
		return err
	}
	routeID := activation.routeID
	if _, err := tx.ExecContext(ctx, `
		UPDATE channel_group_receipts SET route_id=?,target_task_id=?
		WHERE route_id=? AND target_task_id=? AND receipt_id IN (
		    SELECT id FROM channel_inbox_dedup WHERE conversation_id=?
		      AND state IN ('received','processing')
		      AND (json_extract(normalized_payload_json,'$.mentioned_bot')=1 OR json_extract(normalized_payload_json,'$.mentioned_owner')=1)
		)`, routeID, taskID, current.ID, current.TargetTaskID, current.ConversationID); err != nil {
		return err
	}
	// Mentions queued in this group after terminal cleanup were stored
	// without a route. They are all handed to the continuation, so they move
	// with it and each keeps its own topic. Other groups, processed receipts
	// and non-mentions stay where they are.
	if _, err := tx.ExecContext(ctx, `
		UPDATE channel_group_receipts SET route_id=?,target_task_id=?
		WHERE conversation_id=? AND route_id IS NULL AND receipt_id IN (
		    SELECT id FROM channel_inbox_dedup WHERE conversation_id=?
		      AND state IN ('received','processing')
		      AND (json_extract(normalized_payload_json,'$.mentioned_bot')=1 OR json_extract(normalized_payload_json,'$.mentioned_owner')=1)
		)`, routeID, taskID, current.ConversationID, current.ConversationID); err != nil {
		return err
	}
	if triggerReceiptID != "" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE channel_group_receipts SET route_id=?,target_task_id=?
			WHERE receipt_id=? AND conversation_id=?`, routeID, taskID, triggerReceiptID, current.ConversationID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) exitChannelTaskRoute(ctx context.Context, routeID, taskID, reason string, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	route, err := scanChannelTaskRoute(tx.QueryRowContext(ctx, `
		SELECT id,instance_id,conversation_id,target_task_id,state,revision,pending_action_id,activated_at,exited_at,exit_reason
		FROM channel_task_routes WHERE id=? AND target_task_id=? AND state='active'`, routeID, taskID))
	if err != nil {
		return err
	}
	if err := exitChannelTaskRouteTx(ctx, tx, route, reason, at); err != nil {
		return err
	}
	return tx.Commit()
}

// ChannelTaskHeldGroupWhenFinished reports whether the Task still held a group
// when it finished at finishedAt: a group binding that is active now, or that
// ended at or after that moment (terminal cleanup, a group continuation, or
// an Owner rebinding the group afterwards). A group the Owner unbound before
// the Task finished does not count.
func (s *Store) ChannelTaskHeldGroupWhenFinished(ctx context.Context, taskID string, finishedAt time.Time) (bool, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT route.state,route.exited_at FROM channel_task_routes route
		JOIN channel_conversations conversation ON conversation.id=route.conversation_id
		JOIN channel_endpoints endpoint ON endpoint.id=conversation.endpoint_id
		WHERE route.target_task_id=? AND endpoint.kind=? AND route.state IN ('active','exited','superseded')`,
		taskID, domain.ChannelEndpointGroupDigitalHuman)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	held := false
	for rows.Next() {
		var state, exitedAt string
		if err := rows.Scan(&state, &exitedAt); err != nil {
			return false, err
		}
		if state == "active" || (exitedAt != "" && !parseTime(exitedAt).Before(finishedAt)) {
			held = true
		}
	}
	return held, rows.Err()
}

func (s *Store) TerminalChannelTaskRoutes(ctx context.Context) ([]domain.ChannelTaskRoute, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT route.id,route.instance_id,route.conversation_id,route.target_task_id,route.state,
		       route.revision,route.pending_action_id,route.activated_at,route.exited_at,route.exit_reason
		FROM channel_task_routes route
		JOIN tasks task ON task.id=route.target_task_id
		WHERE route.state='active' AND task.status IN (?,?)
		ORDER BY route.id`, domain.TaskCompleted, domain.TaskCancelled)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	routes := []domain.ChannelTaskRoute{}
	for rows.Next() {
		route, err := scanChannelTaskRoute(rows)
		if err != nil {
			return nil, err
		}
		routes = append(routes, route)
	}
	return routes, rows.Err()
}

// LatestReusableChannelTask returns the most recently bound, non-terminal
// channel-owned Task for a conversation. Channel-owned means the Task lives in
// the instance's host Project/Workspace; ordinary Tasks the Owner bound to the
// conversation live in their own Project and are deliberately excluded. The
// caller passes the Task it just unbound so an unbind never immediately
// re-selects the same Task. completed/cancelled/blocked Tasks are not reusable
// because SubmitMessage rejects them. A group's channel-owned Task may sit in
// the group's read-only business Workspace (channel_group_access); it stays
// reusable there, and its next Turn moves it to whatever the group selects.
func (s *Store) LatestReusableChannelTask(ctx context.Context, conversationID, excludeTaskID string) (string, error) {
	var taskID string
	err := s.db.QueryRowContext(ctx, `
		WITH candidates(task_id, sort_at) AS (
			SELECT conversation.host_task_id, host_task.created_at
			FROM channel_conversations conversation
			JOIN tasks host_task ON host_task.id=conversation.host_task_id
			WHERE conversation.id=?
			UNION ALL
			SELECT route.target_task_id, route.activated_at
			FROM channel_task_routes route
			WHERE route.conversation_id=?
		)
		SELECT task.id
		FROM candidates
		JOIN tasks task ON task.id=candidates.task_id
		JOIN channel_conversations conversation ON conversation.id=?
		JOIN channel_instances instance ON instance.id=conversation.instance_id
		JOIN channel_endpoints endpoint ON endpoint.id=conversation.endpoint_id
		WHERE instance.retired_at=''
		  AND task.project_id=instance.host_project_id
		  AND (endpoint.kind='group_digital_human' OR task.workspace_id=COALESCE(instance.runtime_workspace_id,instance.host_workspace_id))
		  AND task.status IN (?,?,?,?)
		  AND task.id<>?
		GROUP BY task.id
		ORDER BY MAX(candidates.sort_at) DESC, task.updated_at DESC, task.id DESC
		LIMIT 1`,
		conversationID, conversationID, conversationID,
		domain.TaskPreparing, domain.TaskActive, domain.TaskWaitingUser, domain.TaskFailed,
		excludeTaskID,
	).Scan(&taskID)
	return taskID, err
}

// AdoptChannelConversationHost promotes an existing channel-owned Task to the
// conversation's default host Task. The next inbound message then routes to it
// in assistant/group_qa mode and keeps using the conversation_host mirror,
// instead of creating another continuation or requiring an explicit task_route.
func (s *Store) AdoptChannelConversationHost(ctx context.Context, conversationID, taskID string, at time.Time) error {
	if strings.TrimSpace(conversationID) == "" || strings.TrimSpace(taskID) == "" {
		return errors.New("conversation and task are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var instanceID, endpointKind string
	var currentHost sql.NullString
	if err := tx.QueryRowContext(ctx, `
		SELECT conversation.instance_id,conversation.host_task_id,endpoint.kind
		FROM channel_conversations conversation
		JOIN channel_endpoints endpoint ON endpoint.id=conversation.endpoint_id
		WHERE conversation.id=?`, conversationID,
	).Scan(&instanceID, &currentHost, &endpointKind); err != nil {
		return err
	}
	if currentHost.Valid && currentHost.String == taskID {
		return tx.Commit()
	}
	var reusable bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1
			FROM tasks task
			JOIN channel_instances instance ON instance.id=?
			WHERE task.id=? AND task.project_id=instance.host_project_id
			  AND (?='group_digital_human' OR task.workspace_id=COALESCE(instance.runtime_workspace_id,instance.host_workspace_id))
			  AND task.status IN (?,?,?,?)
		)`, instanceID, taskID, endpointKind,
		domain.TaskPreparing, domain.TaskActive, domain.TaskWaitingUser, domain.TaskFailed,
	).Scan(&reusable); err != nil {
		return err
	}
	if !reusable {
		return errors.New("channel fallback task is not reusable")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_conversations SET host_task_id=?,updated_at=? WHERE id=?`,
		taskID, timeString(at), conversationID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_subscriptions SET state='closed',updated_at=? WHERE conversation_id=? AND kind='conversation_host' AND state='active'`,
		timeString(at), conversationID); err != nil {
		return err
	}
	var cursor int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence),0) FROM channel_source_events`).Scan(&cursor); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_subscriptions(id,instance_id,conversation_id,route_id,source_task_id,kind,filter_version,filter_json,source_cursor,state,created_at,updated_at) VALUES(?,?,?,NULL,?,'conversation_host',1,'{}',?,'active',?,?)`,
		domain.NewID("channel_subscription"), instanceID, conversationID, taskID, cursor, timeString(at), timeString(at)); err != nil {
		return err
	}
	mode := "assistant"
	if endpointKind == domain.ChannelEndpointGroupDigitalHuman {
		mode = "group_qa"
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO channel_sessions(id,conversation_id,generation,mode,status,started_at)
		SELECT ?,?,(SELECT COALESCE(MAX(generation),0)+1 FROM channel_sessions WHERE conversation_id=?),?,'active',?
		WHERE NOT EXISTS(SELECT 1 FROM channel_sessions WHERE conversation_id=? AND status='active')`,
		domain.NewID("channel_session"), conversationID, conversationID, mode, timeString(at), conversationID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_sessions SET mode=? WHERE conversation_id=? AND status='active'`,
		mode, conversationID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ChannelConversationSummaries(ctx context.Context, ownerID string, instance domain.ChannelInstance) ([]domain.ChannelConversationSummary, error) {
	destinations, err := s.ChannelDestinations(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	result := []domain.ChannelConversationSummary{}
	var groups map[string]domain.FeishuGroup
	var refreshed bool
	if instance.ProviderKey == "feishu" && !instance.Retired {
		groups, refreshed, err = s.feishuConversationGroups(ctx, instance.ID)
		if err != nil {
			return nil, err
		}
	}
	for _, destination := range destinations {
		if destination.InstanceID != instance.ID {
			continue
		}
		summary := domain.ChannelConversationSummary{
			ID: destination.ConversationID, EndpointKind: destination.EndpointKind,
			DisplayName: destination.DisplayName, Status: destination.Status,
			BoundTaskID: destination.TargetTaskID, BoundTaskCode: destination.TargetTaskCode,
			BoundTaskTitle: destination.TargetTaskName,
		}
		if groups != nil && destination.EndpointKind == domain.ChannelEndpointGroupDigitalHuman {
			group, listed := groups[destination.ExternalChatID]
			if refreshed && !listed {
				// Keep unlisted local groups with reception enabled so the owner can turn it off.
				group, err = scanFeishuGroup(s.db.QueryRowContext(ctx, `SELECT `+feishuGroupColumns+`
					FROM channel_feishu_groups WHERE instance_id=? AND chat_id=? AND receive_all_messages=1`,
					instance.ID, destination.ExternalChatID))
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				if err != nil {
					return nil, err
				}
				summary.NotInBotGroupList = true
			}
			delete(groups, destination.ExternalChatID)
			group.ChatID = destination.ExternalChatID
			if group.TopicWakeMode == "" {
				group.TopicWakeMode = domain.FeishuTopicWakeFull
			}
			summary.Group = &group
			// The cached group name only replaces the conversation's own name
			// when it is a real one: a placeholder must not hide a resolved name.
			groupName := strings.TrimSpace(group.DisplayName)
			if groupName != "" && !(domain.IsChannelFallbackDisplayName(groupName, instance.ID, destination.ExternalChatID) &&
				strings.TrimSpace(summary.DisplayName) != "" &&
				!domain.IsChannelFallbackDisplayName(summary.DisplayName, instance.ID, destination.ExternalChatID)) {
				summary.DisplayName = group.DisplayName
			}
		}
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_inbox_dedup WHERE conversation_id=? AND outcome<>'listening_only'`, destination.ConversationID).Scan(&summary.InboundCount); err != nil {
			return nil, err
		}
		var receivedAt string
		if err := s.db.QueryRowContext(ctx, `SELECT state,outcome,received_at FROM channel_inbox_dedup WHERE conversation_id=? AND outcome<>'listening_only' ORDER BY received_at DESC,id DESC LIMIT 1`, destination.ConversationID).Scan(&summary.LastInboundState, &summary.LastInboundOutcome, &receivedAt); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		} else if err == nil {
			summary.LastInboundAt = receivedAt
		}
		if summary.Group != nil {
			if err := s.feishuConversationInbound(ctx, &summary); err != nil {
				return nil, err
			}
		}
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_delivery_outbox WHERE conversation_id=?`, destination.ConversationID).Scan(&summary.OutboundCount); err != nil {
			return nil, err
		}
		var updatedAt string
		if err := s.db.QueryRowContext(ctx, `SELECT state,last_error_code,updated_at FROM channel_delivery_outbox WHERE conversation_id=? ORDER BY updated_at DESC,id DESC LIMIT 1`, destination.ConversationID).Scan(&summary.LastOutboundState, &summary.LastOutboundError, &updatedAt); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		} else if err == nil {
			summary.LastOutboundAt = updatedAt
		}
		result = append(result, summary)
	}
	if refreshed {
		for _, group := range groups {
			result = append(result, domain.ChannelConversationSummary{
				ID: group.ChatID, EndpointKind: domain.ChannelEndpointGroupDigitalHuman, DisplayName: group.DisplayName,
				Status: "active", Group: &group,
			})
		}
		// Keep orphaned hooks reachable for removal, including groups which never
		// produced a local conversation before the app left.
		rows, err := s.db.QueryContext(ctx, `SELECT w.chat_id,COALESCE(g.display_name,'')
   FROM channel_feishu_webhooks w LEFT JOIN channel_feishu_groups g
    ON g.instance_id=w.instance_id AND g.chat_id=w.chat_id
   WHERE w.instance_id=? AND w.secret_ref<>'' AND COALESCE(g.provider_listed,0)=0 AND COALESCE(g.receive_all_messages,0)=0`, instance.ID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var group domain.FeishuGroup
			if err := rows.Scan(&group.ChatID, &group.DisplayName); err != nil {
				return nil, err
			}
			result = append(result, domain.ChannelConversationSummary{ID: group.ChatID, EndpointKind: domain.ChannelEndpointGroupDigitalHuman, DisplayName: group.DisplayName, Group: &group, NotInBotGroupList: true})
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		sort.SliceStable(result, func(i, j int) bool {
			if result[i].EndpointKind != result[j].EndpointKind {
				return result[i].EndpointKind < result[j].EndpointKind
			}
			if result[i].DisplayName != result[j].DisplayName {
				return result[i].DisplayName < result[j].DisplayName
			}
			return result[i].ID < result[j].ID
		})
	}
	return result, nil
}

func (s *Store) feishuConversationInbound(ctx context.Context, summary *domain.ChannelConversationSummary) error {
	var listeningCount int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_group_listening WHERE conversation_id=?`, summary.ID).Scan(&listeningCount); err != nil {
		return err
	}
	summary.InboundCount += listeningCount
	for _, mentioned := range []bool{true, false} {
		var latest domain.ChannelInboundSummary
		err := s.db.QueryRowContext(ctx, `
			SELECT received_at,state,outcome FROM channel_inbox_dedup
			WHERE conversation_id=? AND event_type='message'
			  AND outcome<>'listening_only'
			  AND (COALESCE(json_extract(normalized_payload_json,'$.mentioned_bot'),0) OR COALESCE(json_extract(normalized_payload_json,'$.mentioned_owner'),0))=?
			ORDER BY received_at DESC,id DESC LIMIT 1`, summary.ID, mentioned).Scan(&latest.At, &latest.State, &latest.Outcome)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if mentioned {
			if err == nil {
				summary.LastMentionInbound = &latest
			}
			continue
		}
		var receivedMS int64
		err = s.db.QueryRowContext(ctx, `SELECT received_ms FROM channel_group_listening
			WHERE conversation_id=? ORDER BY received_ms DESC,id DESC LIMIT 1`, summary.ID).Scan(&receivedMS)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && time.UnixMilli(receivedMS).After(parseTime(latest.At)) {
			latest = domain.ChannelInboundSummary{At: timeString(time.UnixMilli(receivedMS)), State: "listening", Outcome: "listening_only"}
		}
		if latest.At != "" {
			summary.LastNonMentionInbound = &latest
		}
	}
	return nil
}

func (s *Store) ChannelRouteOwnedBy(ctx context.Context, routeID, ownerID string) (domain.ChannelTaskRoute, error) {
	route, err := scanChannelTaskRoute(s.db.QueryRowContext(ctx, `
		SELECT r.id,r.instance_id,r.conversation_id,r.target_task_id,r.state,r.revision,r.pending_action_id,r.activated_at,r.exited_at,r.exit_reason
		FROM channel_task_routes r
		JOIN channel_instances i ON i.id=r.instance_id
		WHERE r.id=? AND i.owner_id=?`, routeID, ownerID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ChannelTaskRoute{}, sql.ErrNoRows
	}
	return route, err
}
