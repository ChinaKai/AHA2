package store

import (
	"context"
	"strings"
	"time"
)

type TaskPetApprovalState struct {
	PendingID  string
	Unresolved bool
}

// TaskPetApprovalStates includes approvals outside the paginated histories.
func (s *Store) TaskPetApprovalStates(ctx context.Context, taskIDs []string) (map[string]TaskPetApprovalState, error) {
	result := make(map[string]TaskPetApprovalState)
	err := petTaskIDBatches(taskIDs, func(args []any) error {
		rows, err := s.db.QueryContext(ctx, `
			SELECT target,id,status FROM (
				SELECT `+petApprovalTargetSQL+` AS target,id,status,created_at
				FROM pet_approvals WHERE status IN ('pending','executing')
			) WHERE target IN (`+placeholders(len(args))+`)
			ORDER BY rtrim(created_at,'Z') DESC,id DESC`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var taskID, id, status string
			if err := rows.Scan(&taskID, &id, &status); err != nil {
				return err
			}
			state := result[taskID]
			state.Unresolved = true
			if status == "pending" && state.PendingID == "" {
				state.PendingID = id
			}
			result[taskID] = state
		}
		return rows.Err()
	})
	return result, err
}

// LatestPetDelegatedMessageTimes uses inbox provenance. The visible sender
// label alone could also be supplied by a channel actor named "pet".
func (s *Store) LatestPetDelegatedMessageTimes(ctx context.Context, taskIDs []string) (map[string]time.Time, error) {
	result := make(map[string]time.Time)
	err := petTaskIDBatches(taskIDs, func(args []any) error {
		rows, err := s.db.QueryContext(ctx, `
			SELECT task_id,MAX(rtrim(created_at,'Z'))
			FROM agent_inbox WHERE source_kind='pet_delegate_message'
			  AND source_agent_id='pet' AND target_agent_id='main'
			  AND task_id IN (`+placeholders(len(args))+`)
			GROUP BY task_id`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var taskID, at string
			if err := rows.Scan(&taskID, &at); err != nil {
				return err
			}
			result[taskID] = parseTime(at + "Z")
		}
		return rows.Err()
	})
	return result, err
}

func petTaskIDBatches(ids []string, read func([]any) error) error {
	for start := 0; start < len(ids); start += petDeskBatchSize {
		batch := ids[start:min(start+petDeskBatchSize, len(ids))]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		if err := read(args); err != nil {
			return err
		}
	}
	return nil
}

// PendingOwnerDecisionPayloads supplies the visible desk approvals that are
// outside the approval-history page. Only the pending owner-decision rows
// with a recommendation are relevant to this lookup.
func (s *Store) PendingOwnerDecisionPayloads(ctx context.Context, ids []string) (map[string]string, error) {
	result := make(map[string]string)
	err := petTaskIDBatches(ids, func(args []any) error {
		rows, err := s.db.QueryContext(ctx, `
			SELECT id,payload_json FROM pet_approvals
			WHERE status='pending' AND kind='owner_decision'
			  AND id IN (`+placeholders(len(args))+`)`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, payload string
			if err := rows.Scan(&id, &payload); err != nil {
				return err
			}
			if strings.TrimSpace(payload) != "" {
				result[id] = payload
			}
		}
		return rows.Err()
	})
	return result, err
}
