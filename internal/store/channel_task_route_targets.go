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

// A Task can be bound to several group conversations and at most one Owner
// private chat at once. A conversation still routes to at most one Task
// (idx_channel_task_routes_one_active); binding a second private chat replaces
// only the Task's previous one. Everything that sends on the Task's behalf
// without an inbound receipt must therefore name one conversation when the
// Task has more than one route.

// ChannelSharedContextNotice is shown before a second or later group joins a
// Task. The server returns it with the acknowledgement error, so every client
// (Web, pet, API) surfaces the same boundary.
const ChannelSharedContextNotice = "同一任务的私聊和各群共享工作上下文：回复只发回来源会话，但不保证内容互不可见。保密范围不同请使用独立任务"

const (
	ChannelRouteErrorPrivateExclusive = "channel_route_private_exclusive"
	ChannelRouteErrorSharedContext    = "channel_route_shared_context_required"
	ChannelRouteErrorOccupantChanged  = "channel_route_occupant_changed"
	ChannelRouteErrorTargetRequired   = "channel_target_required"
	ChannelRouteErrorTargetInvalid    = "channel_target_invalid"
	ChannelRouteErrorRouteChanged     = "channel_route_changed"
	// ChannelRouteErrorReceiptRequired refuses a call that would default to
	// "the Turn's channel message" when the Turn has received messages from
	// more than one conversation or topic. Targets list each receipt.
	ChannelRouteErrorReceiptRequired = "channel_receipt_required"
)

// ChannelRouteTarget describes one bound conversation in errors and listings.
// It never carries provider chat or user IDs.
type ChannelRouteTarget struct {
	RouteID        string `json:"route_id"`
	ConversationID string `json:"conversation_id"`
	InstanceID     string `json:"instance_id"`
	InstanceName   string `json:"instance_name"`
	EndpointKind   string `json:"endpoint_kind"`
	DisplayName    string `json:"display_name"`
	// ReceiptID and ThreadID name one inbound message when a refusal lists
	// the messages a Turn received instead of bound conversations.
	ReceiptID string `json:"inbound_receipt_id,omitempty"`
	ThreadID  string `json:"thread_id,omitempty"`
}

func (target ChannelRouteTarget) Label() string {
	name := strings.TrimSpace(target.DisplayName)
	if name == "" {
		if target.EndpointKind == domain.ChannelEndpointAssistantDM {
			name = "Owner 私聊"
		} else {
			name = "未命名群聊"
		}
	}
	return strings.TrimSpace(target.InstanceName) + " · " + name
}

// ChannelRouteTargetLabels labels a Task's bound conversations for a
// channel-side card, keyed by conversation ID. Conversations that share an
// instance and a name get the tag the Web channel panel shows (# and the last
// six characters of the conversation ID), so the Owner can tell them apart;
// other labels are unchanged.
func ChannelRouteTargetLabels(targets []ChannelRouteTarget) map[string]string {
	conversations := map[string]map[string]bool{}
	for _, target := range targets {
		label := target.Label()
		if conversations[label] == nil {
			conversations[label] = map[string]bool{}
		}
		conversations[label][target.ConversationID] = true
	}
	labels := make(map[string]string, len(targets))
	for _, target := range targets {
		label := target.Label()
		if len(conversations[label]) > 1 {
			id := []rune(target.ConversationID)
			label += " #" + string(id[max(0, len(id)-6):])
		}
		labels[target.ConversationID] = label
	}
	return labels
}

// ChannelRouteError is a typed binding or targeting refusal. HTTP maps it to
// 409 (binding) or 400 (targeting) and passes Code, Message and Targets through.
type ChannelRouteError struct {
	Code           string
	Message        string
	Targets        []ChannelRouteTarget
	OccupantTaskID string
}

func (err *ChannelRouteError) Error() string {
	if len(err.Targets) == 0 {
		return err.Message
	}
	labels := make([]string, 0, len(err.Targets))
	for _, target := range err.Targets {
		label := fmt.Sprintf("%s (conversation_id=%s", target.Label(), target.ConversationID)
		if target.ThreadID != "" {
			label += ", thread_id=" + target.ThreadID
		}
		if target.ReceiptID != "" {
			label += ", inbound_receipt_id=" + target.ReceiptID
		}
		labels = append(labels, label+")")
	}
	return err.Message + "：" + strings.Join(labels, "；")
}

// IsChannelRouteError unwraps a typed route refusal.
func IsChannelRouteError(err error) (*ChannelRouteError, bool) {
	var routeErr *ChannelRouteError
	if errors.As(err, &routeErr) {
		return routeErr, true
	}
	return nil, false
}

// OwnerActiveChannelRouteTargetsByTask lists Tasks' active routes in binding
// order, keyed by Task ID, with the rule the Task's channel detail uses: a
// Task with any route on another Owner's instance (or on an instance that no
// longer exists) is left out entirely, so none of that Owner's group names or
// routes are returned.
func (s *Store) OwnerActiveChannelRouteTargetsByTask(ctx context.Context, ownerID string) (map[string][]ChannelRouteTarget, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+channelRouteTargetColumns+`,COALESCE(instance.owner_id,'')`+channelRouteTargetJoins+`
		WHERE route.state='active'
		ORDER BY route.target_task_id,route.activated_at,route.rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string][]ChannelRouteTarget{}
	foreign := map[string]bool{}
	for rows.Next() {
		var instanceOwner string
		item, err := scanChannelRouteWithTarget(trailingScanner{rows, []any{&instanceOwner}})
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(ownerID) == "" || instanceOwner != ownerID {
			foreign[item.route.TargetTaskID] = true
			continue
		}
		result[item.route.TargetTaskID] = append(result[item.route.TargetTaskID], item.target)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for taskID := range foreign {
		delete(result, taskID)
	}
	return result, nil
}

type routeQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const channelRouteTargetColumns = `
	route.id,route.instance_id,route.conversation_id,route.target_task_id,route.state,route.revision,
	route.pending_action_id,route.activated_at,route.exited_at,route.exit_reason,
	COALESCE(instance.name,''),COALESCE(endpoint.kind,''),COALESCE(conversation.display_name,'')`

const channelRouteTargetJoins = `
	FROM channel_task_routes route
	LEFT JOIN channel_instances instance ON instance.id=route.instance_id
	LEFT JOIN channel_conversations conversation ON conversation.id=route.conversation_id
	LEFT JOIN channel_endpoints endpoint ON endpoint.id=conversation.endpoint_id`

type channelRouteWithTarget struct {
	route  domain.ChannelTaskRoute
	target ChannelRouteTarget
}

// trailingScanner scans extra columns selected after the usual ones.
type trailingScanner struct {
	rows  *sql.Rows
	extra []any
}

func (t trailingScanner) Scan(dest ...any) error {
	return t.rows.Scan(append(dest, t.extra...)...)
}

func scanChannelRouteWithTarget(scanner interface{ Scan(...any) error }) (channelRouteWithTarget, error) {
	var item channelRouteWithTarget
	var pendingAction sql.NullString
	var activated, exited string
	err := scanner.Scan(
		&item.route.ID, &item.route.InstanceID, &item.route.ConversationID, &item.route.TargetTaskID, &item.route.State,
		&item.route.Revision, &pendingAction, &activated, &exited, &item.route.ExitReason,
		&item.target.InstanceName, &item.target.EndpointKind, &item.target.DisplayName,
	)
	if pendingAction.Valid {
		item.route.PendingActionID = pendingAction.String
	}
	item.route.ActivatedAt, item.route.ExitedAt = parseTime(activated), parseTime(exited)
	item.target.RouteID, item.target.ConversationID, item.target.InstanceID = item.route.ID, item.route.ConversationID, item.route.InstanceID
	return item, err
}

func activeChannelRoutesForTask(ctx context.Context, db routeQueryer, taskID string) ([]channelRouteWithTarget, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+channelRouteTargetColumns+channelRouteTargetJoins+`
		WHERE route.target_task_id=? AND route.state='active'
		ORDER BY route.activated_at,route.rowid`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []channelRouteWithTarget{}
	for rows.Next() {
		item, err := scanChannelRouteWithTarget(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// ActiveChannelTaskRoutesForTask lists every active route of a Task in binding
// order. The order is only for display; callers that send must still name a
// conversation when there is more than one.
func (s *Store) ActiveChannelTaskRoutesForTask(ctx context.Context, taskID string) ([]domain.ChannelTaskRoute, error) {
	items, err := activeChannelRoutesForTask(ctx, s.db, taskID)
	if err != nil {
		return nil, err
	}
	routes := make([]domain.ChannelTaskRoute, 0, len(items))
	for _, item := range items {
		routes = append(routes, item.route)
	}
	return routes, nil
}

// ActiveChannelRouteTargetsForTask returns the display targets of a Task's
// active routes, in binding order.
func (s *Store) ActiveChannelRouteTargetsForTask(ctx context.Context, taskID string) ([]ChannelRouteTarget, error) {
	items, err := activeChannelRoutesForTask(ctx, s.db, taskID)
	if err != nil {
		return nil, err
	}
	targets := make([]ChannelRouteTarget, 0, len(items))
	for _, item := range items {
		targets = append(targets, item.target)
	}
	return targets, nil
}

func targetsOf(items []channelRouteWithTarget) []ChannelRouteTarget {
	targets := make([]ChannelRouteTarget, 0, len(items))
	for _, item := range items {
		targets = append(targets, item.target)
	}
	return targets
}

// ActiveChannelTaskRouteForTaskConversation returns the Task's active route for
// one conversation, or sql.ErrNoRows.
func (s *Store) ActiveChannelTaskRouteForTaskConversation(ctx context.Context, taskID, conversationID string) (domain.ChannelTaskRoute, error) {
	return scanChannelTaskRoute(s.db.QueryRowContext(ctx, `
		SELECT id,instance_id,conversation_id,target_task_id,state,revision,pending_action_id,activated_at,exited_at,exit_reason
		FROM channel_task_routes WHERE target_task_id=? AND conversation_id=? AND state='active'`, taskID, conversationID))
}

// ResolveTaskChannelRoute picks the route a send without a receipt targets. An
// explicit conversation must be an active route of the Task. Without one, a
// single route is used for compatibility with clients that predate multi-group
// binding; several routes are refused instead of guessing the first or the most
// recently active one. groupOnly restricts both cases to group conversations.
func (s *Store) ResolveTaskChannelRoute(ctx context.Context, taskID, conversationID string, groupOnly bool) (domain.ChannelTaskRoute, ChannelRouteTarget, error) {
	return resolveTaskChannelRoute(ctx, s.db, taskID, conversationID, groupOnly)
}

func resolveTaskChannelRoute(ctx context.Context, db routeQueryer, taskID, conversationID string, groupOnly bool) (domain.ChannelTaskRoute, ChannelRouteTarget, error) {
	items, err := activeChannelRoutesForTask(ctx, db, taskID)
	if err != nil {
		return domain.ChannelTaskRoute{}, ChannelRouteTarget{}, err
	}
	conversationID = strings.TrimSpace(conversationID)
	var unsupported bool
	candidates := items[:0:0]
	for _, item := range items {
		if groupOnly && item.target.EndpointKind != domain.ChannelEndpointGroupDigitalHuman {
			unsupported = unsupported || conversationID != "" && item.route.ConversationID == conversationID
			continue
		}
		candidates = append(candidates, item)
	}
	if unsupported || groupOnly && len(items) > 0 && len(candidates) == 0 && conversationID == "" {
		return domain.ChannelTaskRoute{}, ChannelRouteTarget{}, &ChannelRouteError{
			Code: ChannelRouteErrorTargetInvalid, Message: "该会话已绑定，但主动发送仅支持群聊。私聊需通过收到的消息原路回复。", Targets: targetsOf(candidates),
		}
	}
	if conversationID != "" {
		for _, item := range candidates {
			if item.route.ConversationID == conversationID {
				return item.route, item.target, nil
			}
		}
		return domain.ChannelTaskRoute{}, ChannelRouteTarget{}, &ChannelRouteError{
			Code:    ChannelRouteErrorTargetInvalid,
			Message: "目标会话没有绑定到此 Task 或已解绑，请从当前绑定的会话中选择",
			Targets: targetsOf(candidates),
		}
	}
	switch len(candidates) {
	case 0:
		return domain.ChannelTaskRoute{}, ChannelRouteTarget{}, sql.ErrNoRows
	case 1:
		return candidates[0].route, candidates[0].target, nil
	}
	return domain.ChannelTaskRoute{}, ChannelRouteTarget{}, &ChannelRouteError{
		Code:    ChannelRouteErrorTargetRequired,
		Message: "此 Task 绑定了多个渠道会话，请用 conversation_id 指定一个目标会话",
		Targets: targetsOf(candidates),
	}
}

// ChannelRouteBindInput is an Owner (Web, pet or API) request to connect a
// conversation to a Task.
type ChannelRouteBindInput struct {
	OwnerID        string
	TaskID         string
	ConversationID string
	// ExpectedOccupantTaskID, when set, is the Task the caller saw on the
	// conversation ("" for free). A different occupant at commit time is a
	// concurrent change and the bind is refused. nil keeps the legacy
	// behaviour of older clients that confirmed a takeover in their own UI.
	ExpectedOccupantTaskID *string
	// ReplaceExclusive allows releasing this Task's previous Owner private
	// chat when another private chat is bound.
	ReplaceExclusive bool
	// ConfirmedReleaseRouteIDs lists the routes the confirmation showed. With
	// ReplaceExclusive, only these may be released; nil keeps the legacy
	// request that releases whatever conflicts at commit time.
	ConfirmedReleaseRouteIDs *[]string
	// SharedContextAcknowledged confirms the shared-context notice when the
	// Task already has another conversation (group or private chat).
	SharedContextAcknowledged bool
	// RequireSharedContextAck enforces the notice. Continuations and the
	// channel-side takeover card do not add a group to an existing set.
	RequireSharedContextAck bool
	// CopyContacts copies the previous occupant's contacts for this
	// conversation on takeover.
	CopyContacts bool
}

type ChannelRouteBindResult struct {
	Route domain.ChannelTaskRoute
	// PreviousTaskID is the Task that held the conversation before a takeover.
	PreviousTaskID string
	// Released lists this Task's previous private chat route when another
	// private chat replaced it.
	Released []domain.ChannelTaskRoute
	// Unchanged reports an idempotent repeat of an existing binding.
	Unchanged bool
}

// BindOwnerChannelTaskRoute connects one conversation to a Task in a single
// transaction. Only the named conversation moves on takeover; the previous
// Task keeps its other conversations and this Task keeps its other groups.
func (s *Store) BindOwnerChannelTaskRoute(ctx context.Context, input ChannelRouteBindInput, at time.Time) (ChannelRouteBindResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ChannelRouteBindResult{}, err
	}
	defer tx.Rollback()
	result, err := bindOwnerChannelTaskRouteTx(ctx, tx, input, at)
	if err != nil {
		return ChannelRouteBindResult{}, err
	}
	return result, tx.Commit()
}

func bindOwnerChannelTaskRouteTx(ctx context.Context, tx *sql.Tx, input ChannelRouteBindInput, at time.Time) (ChannelRouteBindResult, error) {
	var instanceID string
	err := tx.QueryRowContext(ctx, `
		SELECT conversation.instance_id
		FROM channel_conversations conversation
		JOIN channel_instances instance ON instance.id=conversation.instance_id
		WHERE conversation.id=? AND conversation.status='active' AND instance.owner_id=?`,
		input.ConversationID, input.OwnerID).Scan(&instanceID)
	if errors.Is(err, sql.ErrNoRows) {
		return ChannelRouteBindResult{}, errors.New("channel destination is not available")
	}
	if err != nil {
		return ChannelRouteBindResult{}, err
	}
	occupant := ""
	if err := tx.QueryRowContext(ctx, `SELECT target_task_id FROM channel_task_routes WHERE conversation_id=? AND state='active'`,
		input.ConversationID).Scan(&occupant); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ChannelRouteBindResult{}, err
	}
	if input.ExpectedOccupantTaskID != nil && strings.TrimSpace(*input.ExpectedOccupantTaskID) != occupant && occupant != input.TaskID {
		return ChannelRouteBindResult{}, &ChannelRouteError{
			Code:           ChannelRouteErrorOccupantChanged,
			Message:        "该渠道的绑定刚刚发生变化，请刷新后重新确认",
			OccupantTaskID: occupant,
		}
	}
	activation, err := activateChannelTaskRouteTx(ctx, tx, instanceID, input.ConversationID, input.TaskID, channelRouteActivation{
		replaceExclusive:        input.ReplaceExclusive,
		confirmedReleases:       input.ConfirmedReleaseRouteIDs,
		requireSharedContextAck: input.RequireSharedContextAck,
		sharedContextAck:        input.SharedContextAcknowledged,
	}, at)
	if err != nil {
		return ChannelRouteBindResult{}, err
	}
	result := ChannelRouteBindResult{Released: activation.released, Unchanged: activation.unchanged}
	if occupant != "" && occupant != input.TaskID {
		result.PreviousTaskID = occupant
		if input.CopyContacts {
			if _, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO channel_task_contacts(
					task_id,conversation_id,identity_link_id,collaboration_role,created_at,updated_at
				)
				SELECT ?,conversation_id,identity_link_id,collaboration_role,?,?
				FROM channel_task_contacts
				WHERE task_id=? AND conversation_id=?`,
				input.TaskID, timeString(at), timeString(at), occupant, input.ConversationID); err != nil {
				return ChannelRouteBindResult{}, err
			}
		}
	}
	result.Route, err = scanChannelTaskRoute(tx.QueryRowContext(ctx, `
		SELECT id,instance_id,conversation_id,target_task_id,state,revision,pending_action_id,activated_at,exited_at,exit_reason
		FROM channel_task_routes WHERE id=?`, activation.routeID))
	if err != nil {
		return ChannelRouteBindResult{}, err
	}
	return result, nil
}

type channelRouteActivation struct {
	pendingActionID  string
	replaceExclusive bool
	// confirmedReleases, when set, lists the routes the Owner saw would be
	// released. A route outside it (bound after the confirmation was shown)
	// is never released; the bind is refused with the current list instead.
	confirmedReleases *[]string
	// exactReleases also refuses when a listed route is no longer one this
	// bind would release, so the confirmation matches the current effect.
	exactReleases           bool
	requireSharedContextAck bool
	sharedContextAck        bool
	// confirmedShared, when set, lists the Task's other routes a confirmation
	// card showed as sharing the context. It replaces the acknowledgement: a
	// route outside it (bound after the card was shown) refuses the bind.
	confirmedShared *[]string
	// continuation marks the natural resume of a finished Task's binding; it
	// keeps that binding's terminal delivery exemption.
	continuation bool
}

type channelRouteActivationResult struct {
	routeID   string
	released  []domain.ChannelTaskRoute
	unchanged bool
}

func channelConversationEndpointKindTx(ctx context.Context, tx *sql.Tx, instanceID, conversationID string) (string, error) {
	var kind string
	err := tx.QueryRowContext(ctx, `
		SELECT endpoint.kind FROM channel_conversations conversation
		JOIN channel_endpoints endpoint ON endpoint.id=conversation.endpoint_id
		WHERE conversation.id=? AND conversation.instance_id=?`, conversationID, instanceID).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errors.New("channel conversation does not belong to the channel instance")
	}
	return kind, err
}

func channelSessionDefaultMode(endpointKind string) string {
	if endpointKind == domain.ChannelEndpointGroupDigitalHuman {
		return "group_qa"
	}
	return "assistant"
}

// migrateMultiGroupTaskRoutes lets one Task hold several active routes. The
// per-conversation unique index stays; the per-Task one from v55 goes. The
// one-private-chat-per-Task rule is kept by activateChannelTaskRouteTx: every
// route insert runs in a write transaction (_txlock=immediate), so the check
// and the insert cannot interleave with another writer. A cross-table trigger
// was considered and left out because it breaks later rebuilds of
// channel_conversations or channel_endpoints.
func (s *Store) migrateMultiGroupTaskRoutes(ctx context.Context) error {
	var applied bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=194)`).Scan(&applied); err != nil || applied {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		DROP INDEX IF EXISTS idx_channel_task_routes_one_active_task;
		CREATE UNIQUE INDEX IF NOT EXISTS idx_channel_task_routes_one_active
			ON channel_task_routes(conversation_id) WHERE state='active';
		CREATE INDEX IF NOT EXISTS idx_channel_task_routes_target ON channel_task_routes(target_task_id,state);
		INSERT OR IGNORE INTO schema_migrations(version,applied_at) VALUES(194,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}
