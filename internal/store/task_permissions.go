package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

var ErrTaskPermissionPending = errors.New("task already has a pending permission request")

const taskPermissionRequestColumns = `id,task_id,turn_id,inbound_receipt_id,channel_instance_id,channel_conversation_id,channel_action_id,applicant_identity_link_id,applicant_name,applicant_is_bot,action,scope,reason,risk,status,decider_identity_link_id,decider_name,decision_reason,created_at,updated_at,decided_at,expires_at`

func scanTaskPermissionRequest(scanner interface{ Scan(...any) error }) (domain.TaskPermissionRequest, error) {
	var item domain.TaskPermissionRequest
	var created, updated, decided, expires string
	err := scanner.Scan(
		&item.ID, &item.TaskID, &item.TurnID, &item.InboundReceiptID, &item.ChannelInstanceID,
		&item.ChannelConversationID, &item.ChannelActionID, &item.ApplicantIdentityLinkID,
		&item.ApplicantName, &item.ApplicantIsBot, &item.Action, &item.Scope, &item.Reason,
		&item.Risk, &item.Status, &item.DeciderIdentityLinkID, &item.DeciderName,
		&item.DecisionReason, &created, &updated, &decided, &expires,
	)
	item.CreatedAt, item.UpdatedAt = parseTime(created), parseTime(updated)
	if decided != "" {
		item.DecidedAt = parseTime(decided)
	}
	item.ExpiresAt = parseTime(expires)
	return item, err
}

func (s *Store) CreateTaskPermissionRequest(ctx context.Context, item domain.TaskPermissionRequest) error {
	// Check for a pending request in the insert so concurrent callers cannot
	// create two pending requests for the same Task.
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO task_permission_requests(`+taskPermissionRequestColumns+`)
		SELECT ?,?,?,?,?,?,?,
		       ?,?,?,?,?,?,?,
		       ?,?,?,?,?,?,?,''
		WHERE ? <> 'pending' OR NOT EXISTS (
			SELECT 1 FROM task_permission_requests WHERE task_id=? AND status='pending'
		)`,
		item.ID, item.TaskID, item.TurnID, item.InboundReceiptID, item.ChannelInstanceID,
		item.ChannelConversationID, item.ChannelActionID, item.ApplicantIdentityLinkID,
		item.ApplicantName, item.ApplicantIsBot, item.Action, item.Scope, item.Reason,
		item.Risk, item.Status, item.DeciderIdentityLinkID, item.DeciderName,
		item.DecisionReason, timeString(item.CreatedAt), timeString(item.UpdatedAt),
		timeString(item.DecidedAt), item.Status, item.TaskID,
	)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrTaskPermissionPending
	}
	return nil
}

func (s *Store) TaskPermissionRequest(ctx context.Context, id string) (domain.TaskPermissionRequest, error) {
	return scanTaskPermissionRequest(s.db.QueryRowContext(ctx,
		`SELECT `+taskPermissionRequestColumns+` FROM task_permission_requests WHERE id=?`, id))
}

func (s *Store) ListTaskPermissionRequests(ctx context.Context, taskID string, limit int) ([]domain.TaskPermissionRequest, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+taskPermissionRequestColumns+` FROM task_permission_requests
		WHERE task_id=?
		ORDER BY CASE status WHEN 'pending' THEN 0 ELSE 1 END, created_at DESC
		LIMIT ?`, taskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.TaskPermissionRequest{}
	for rows.Next() {
		item, scanErr := scanTaskPermissionRequest(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) SetTaskPermissionRequestChannelAction(ctx context.Context, id, actionID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE task_permission_requests SET channel_action_id=?,updated_at=? WHERE id=?`,
		actionID, timeString(at), id)
	return err
}

// ResolveTaskPermissionRequest consumes one pending request. It returns false
// when the stored request is no longer pending.
func (s *Store) ResolveTaskPermissionRequest(
	ctx context.Context,
	id, decision, deciderIdentityLinkID, deciderName, reason string,
	at time.Time,
) (domain.TaskPermissionRequest, bool, error) {
	if decision != "approved" && decision != "rejected" {
		return domain.TaskPermissionRequest{}, false, sql.ErrNoRows
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE task_permission_requests
		SET status=?,decider_identity_link_id=?,decider_name=?,decision_reason=?,decided_at=?,updated_at=?
		WHERE id=? AND status='pending'`,
		decision, deciderIdentityLinkID, deciderName, reason, timeString(at), timeString(at), id)
	if err != nil {
		return domain.TaskPermissionRequest{}, false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return domain.TaskPermissionRequest{}, false, err
	}
	item, err := s.TaskPermissionRequest(ctx, id)
	if err != nil {
		return domain.TaskPermissionRequest{}, false, err
	}
	return item, affected == 1, nil
}

// The group no longer routes to the request's Task, or its receipt does not
// prove it was raised under the group's current binding: a card approval is
// refused and the request stays pending.
var (
	ErrTaskPermissionGroupRebound = &ChannelRouteError{
		Code:    ChannelRouteErrorRouteChanged,
		Message: "这个群已不再绑定该任务，原权限申请不能批准；请在当前绑定下重新申请",
	}
	ErrTaskPermissionBindingUnproven = &ChannelRouteError{
		Code:    ChannelRouteErrorRouteChanged,
		Message: "无法确认这条权限申请属于该群的当前绑定，不能批准；请在当前绑定下重新申请",
	}
)

// ChannelTaskPermissionApproval is the outcome of a group card approval.
type ChannelTaskPermissionApproval struct {
	Request domain.TaskPermissionRequest
	// Changed is false when the request was no longer pending; nothing was
	// written then.
	Changed bool
	// Continues reports that the Task takes a continuation for the approval;
	// a Task that cannot (a terminal one) only has the decision recorded.
	Continues bool
	// Route is the binding the request was proven on, set when Continues.
	Route domain.ChannelTaskRoute
}

// ApproveChannelTaskPermissionRequest approves a pending request from the
// group card of conversationID. The Task's state, and for a Task that
// continues the group's current binding and the request's receipt on it, are
// read in the transaction that writes the approval, so a rebind or takeover
// that commits first leaves the request pending and nothing to continue. A
// Task that cannot be read refuses the approval. continues says whether a
// Task in that state takes a continuation.
func (s *Store) ApproveChannelTaskPermissionRequest(
	ctx context.Context,
	id, conversationID, deciderIdentityLinkID, deciderName, reason string,
	continues func(domain.TaskStatus) bool,
	at time.Time,
) (ChannelTaskPermissionApproval, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ChannelTaskPermissionApproval{}, err
	}
	defer tx.Rollback()
	request, err := scanTaskPermissionRequest(tx.QueryRowContext(ctx,
		`SELECT `+taskPermissionRequestColumns+` FROM task_permission_requests WHERE id=?`, id))
	if err != nil {
		return ChannelTaskPermissionApproval{}, err
	}
	if request.Status != "pending" {
		return ChannelTaskPermissionApproval{Request: request}, nil
	}
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id=?`, request.TaskID).Scan(&status); err != nil {
		return ChannelTaskPermissionApproval{}, err
	}
	result := ChannelTaskPermissionApproval{Continues: continues(domain.TaskStatus(status))}
	if result.Continues {
		route, err := activeChannelTaskRouteTx(ctx, tx, conversationID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && route.TargetTaskID != request.TaskID) {
			return ChannelTaskPermissionApproval{}, ErrTaskPermissionGroupRebound
		}
		if err != nil {
			return ChannelTaskPermissionApproval{}, err
		}
		if err := checkTaskReceiptBindingTx(ctx, tx, request.TaskID, request.InboundReceiptID, route); err != nil {
			if errors.Is(err, errReceiptFromEarlierBinding) || errors.Is(err, errReceiptBindingUnknown) {
				return ChannelTaskPermissionApproval{}, ErrTaskPermissionBindingUnproven
			}
			return ChannelTaskPermissionApproval{}, err
		}
		result.Route = route
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE task_permission_requests
		SET status='approved',decider_identity_link_id=?,decider_name=?,decision_reason=?,decided_at=?,updated_at=?
		WHERE id=? AND status='pending'`,
		deciderIdentityLinkID, deciderName, reason, timeString(at), timeString(at), id); err != nil {
		return ChannelTaskPermissionApproval{}, err
	}
	if result.Request, err = scanTaskPermissionRequest(tx.QueryRowContext(ctx,
		`SELECT `+taskPermissionRequestColumns+` FROM task_permission_requests WHERE id=?`, id)); err != nil {
		return ChannelTaskPermissionApproval{}, err
	}
	if err := tx.Commit(); err != nil {
		return ChannelTaskPermissionApproval{}, err
	}
	result.Changed = true
	return result, nil
}
