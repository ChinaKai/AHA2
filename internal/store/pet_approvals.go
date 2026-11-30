package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func (s *Store) CreatePetApproval(ctx context.Context, item domain.PetApproval) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO pet_approvals(id,task_id,kind,title,summary,risk,reason,payload_json,status,resolution,decision_reason,created_at,resolved_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		item.ID, item.TaskID, item.Kind, item.Title, item.Summary, item.Risk, item.Reason, item.Payload,
		item.Status, item.Resolution, item.DecisionReason, timeString(item.CreatedAt), timeString(item.ResolvedAt))
	return err
}

// CreatePetApprovalDeduped inserts item unless a pending approval already holds
// dedupeKey, and returns whichever row won. The partial unique index makes the
// check and insert one statement, so N concurrent submissions produce exactly
// one pending approval instead of a list-then-create race.
func (s *Store) CreatePetApprovalDeduped(ctx context.Context, item domain.PetApproval, dedupeKey string) (domain.PetApproval, error) {
	dedupeKey = strings.TrimSpace(dedupeKey)
	if dedupeKey == "" {
		return domain.PetApproval{}, fmt.Errorf("dedupe key is required")
	}
	// The loser of the race reads the winner. Retry only if the winning row was
	// resolved between the insert and the read, which is rare but possible.
	for attempt := 0; attempt < 3; attempt++ {
		result, err := s.db.ExecContext(ctx, `
			INSERT OR IGNORE INTO pet_approvals(id,task_id,kind,title,summary,risk,reason,payload_json,status,resolution,decision_reason,created_at,resolved_at,dedupe_key)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			item.ID, item.TaskID, item.Kind, item.Title, item.Summary, item.Risk, item.Reason, item.Payload,
			item.Status, item.Resolution, item.DecisionReason, timeString(item.CreatedAt), timeString(item.ResolvedAt), dedupeKey)
		if err != nil {
			return domain.PetApproval{}, err
		}
		if affected, err := result.RowsAffected(); err == nil && affected == 1 {
			return item, nil
		}
		existing, err := s.petApprovalByDedupeKey(ctx, dedupeKey)
		if err == nil {
			return existing, nil
		}
		if err != sql.ErrNoRows {
			return domain.PetApproval{}, err
		}
	}
	return domain.PetApproval{}, fmt.Errorf("批量删除审批提交冲突，请重试")
}

func (s *Store) petApprovalByDedupeKey(ctx context.Context, dedupeKey string) (domain.PetApproval, error) {
	var item domain.PetApproval
	var created, resolved string
	err := s.db.QueryRowContext(ctx, `
		SELECT id,task_id,kind,title,summary,risk,reason,payload_json,status,resolution,decision_reason,created_at,resolved_at
		FROM pet_approvals WHERE dedupe_key=? AND status='pending'
		ORDER BY created_at DESC LIMIT 1`, dedupeKey).
		Scan(&item.ID, &item.TaskID, &item.Kind, &item.Title, &item.Summary, &item.Risk, &item.Reason, &item.Payload,
			&item.Status, &item.Resolution, &item.DecisionReason, &created, &resolved)
	if err != nil {
		return domain.PetApproval{}, err
	}
	item.CreatedAt, item.ResolvedAt = parseTime(created), parseTime(resolved)
	return item, nil
}

func (s *Store) PetApproval(ctx context.Context, id string) (domain.PetApproval, error) {
	var item domain.PetApproval
	var created, resolved string
	err := s.db.QueryRowContext(ctx, `
		SELECT id,task_id,kind,title,summary,risk,reason,payload_json,status,resolution,decision_reason,created_at,resolved_at
		FROM pet_approvals WHERE id=?`, id).
		Scan(&item.ID, &item.TaskID, &item.Kind, &item.Title, &item.Summary, &item.Risk, &item.Reason, &item.Payload,
			&item.Status, &item.Resolution, &item.DecisionReason, &created, &resolved)
	if err != nil {
		return domain.PetApproval{}, err
	}
	item.CreatedAt, item.ResolvedAt = parseTime(created), parseTime(resolved)
	return item, nil
}

func (s *Store) ListPetApprovals(ctx context.Context, limit int) ([]domain.PetApproval, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id,task_id,kind,title,summary,risk,reason,payload_json,status,resolution,decision_reason,created_at,resolved_at
		FROM pet_approvals
		ORDER BY CASE status WHEN 'pending' THEN 0 WHEN 'executing' THEN 0 ELSE 1 END, created_at DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.PetApproval{}
	for rows.Next() {
		var item domain.PetApproval
		var created, resolved string
		if err := rows.Scan(&item.ID, &item.TaskID, &item.Kind, &item.Title, &item.Summary, &item.Risk, &item.Reason, &item.Payload,
			&item.Status, &item.Resolution, &item.DecisionReason, &created, &resolved); err != nil {
			return nil, err
		}
		item.CreatedAt, item.ResolvedAt = parseTime(created), parseTime(resolved)
		items = append(items, item)
	}
	return items, rows.Err()
}

// ListPendingPetApprovals returns a bounded list of the newest pending requests.
func (s *Store) ListPendingPetApprovals(ctx context.Context, limit int) ([]domain.PetApproval, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	return s.listPendingPetApprovals(ctx, limit)
}

// ListAllPendingPetApprovals supplies the complete workbench approval queue.
func (s *Store) ListAllPendingPetApprovals(ctx context.Context) ([]domain.PetApproval, error) {
	return s.listPendingPetApprovals(ctx, -1) // SQLite treats a negative LIMIT as unbounded.
}

func (s *Store) listPendingPetApprovals(ctx context.Context, limit int) ([]domain.PetApproval, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id,task_id,kind,title,summary,risk,reason,payload_json,status,resolution,decision_reason,created_at,resolved_at
		FROM pet_approvals WHERE status='pending'
		ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.PetApproval{}
	for rows.Next() {
		var item domain.PetApproval
		var created, resolved string
		if err := rows.Scan(&item.ID, &item.TaskID, &item.Kind, &item.Title, &item.Summary, &item.Risk, &item.Reason, &item.Payload,
			&item.Status, &item.Resolution, &item.DecisionReason, &created, &resolved); err != nil {
			return nil, err
		}
		item.CreatedAt, item.ResolvedAt = parseTime(created), parseTime(resolved)
		items = append(items, item)
	}
	return items, rows.Err()
}

// ListPendingPetApprovalsByKind returns the pending rows of one kind. Batch
// requests use it to reuse an identical approval instead of creating another.
func (s *Store) ListPendingPetApprovalsByKind(ctx context.Context, kind string) ([]domain.PetApproval, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id,task_id,kind,title,summary,risk,reason,payload_json,status,resolution,decision_reason,created_at,resolved_at
		FROM pet_approvals WHERE kind=? AND status='pending'
		ORDER BY created_at DESC`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.PetApproval{}
	for rows.Next() {
		var item domain.PetApproval
		var created, resolved string
		if err := rows.Scan(&item.ID, &item.TaskID, &item.Kind, &item.Title, &item.Summary, &item.Risk, &item.Reason, &item.Payload,
			&item.Status, &item.Resolution, &item.DecisionReason, &created, &resolved); err != nil {
			return nil, err
		}
		item.CreatedAt, item.ResolvedAt = parseTime(created), parseTime(resolved)
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) ListPetApprovalsWithTotal(ctx context.Context, limit int) ([]domain.PetApproval, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pet_approvals`).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id,task_id,kind,title,summary,risk,reason,payload_json,status,resolution,decision_reason,created_at,resolved_at
		FROM pet_approvals
		ORDER BY CASE status WHEN 'pending' THEN 0 WHEN 'executing' THEN 0 ELSE 1 END, created_at DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := []domain.PetApproval{}
	for rows.Next() {
		var item domain.PetApproval
		var created, resolved string
		if err := rows.Scan(&item.ID, &item.TaskID, &item.Kind, &item.Title, &item.Summary, &item.Risk, &item.Reason, &item.Payload,
			&item.Status, &item.Resolution, &item.DecisionReason, &created, &resolved); err != nil {
			return nil, 0, err
		}
		item.CreatedAt, item.ResolvedAt = parseTime(created), parseTime(resolved)
		items = append(items, item)
	}
	return items, total, rows.Err()
}

// PetWorkbenchActiveApprovals supplies the options for decisions on the desk
// without reading the settled approval history.
func (s *Store) PetWorkbenchActiveApprovals(ctx context.Context) ([]domain.PetApproval, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id,task_id,kind,title,summary,risk,reason,payload_json,status,resolution,decision_reason,created_at,resolved_at
		FROM pet_approvals WHERE status IN ('pending','executing')
		ORDER BY created_at DESC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.PetApproval{}
	for rows.Next() {
		var item domain.PetApproval
		var created, resolved string
		if err := rows.Scan(&item.ID, &item.TaskID, &item.Kind, &item.Title, &item.Summary, &item.Risk, &item.Reason, &item.Payload,
			&item.Status, &item.Resolution, &item.DecisionReason, &created, &resolved); err != nil {
			return nil, err
		}
		item.CreatedAt, item.ResolvedAt = parseTime(created), parseTime(resolved)
		items = append(items, item)
	}
	return items, rows.Err()
}

// PetApprovalCounts groups the whole approval table by kind and status. The
// workbench pages approvals in the database (pending first) but filters them in
// the browser, so it needs the untruncated per-kind/status totals to decide
// whether the current filter still has rows to load.
func (s *Store) PetApprovalCounts(ctx context.Context) ([]domain.PetApprovalCount, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT kind,status,COUNT(*) FROM pet_approvals
		GROUP BY kind,status ORDER BY kind,status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := []domain.PetApprovalCount{}
	for rows.Next() {
		var item domain.PetApprovalCount
		if err := rows.Scan(&item.Kind, &item.Status, &item.Count); err != nil {
			return nil, err
		}
		counts = append(counts, item)
	}
	return counts, rows.Err()
}

func (s *Store) ResolvePetApproval(ctx context.Context, id, status, resolution string, resolvedAt time.Time, decisionReason ...string) error {
	reason := strings.TrimSpace(resolution)
	if len(decisionReason) > 0 && strings.TrimSpace(decisionReason[0]) != "" {
		reason = strings.TrimSpace(decisionReason[0])
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE pet_approvals SET status=?,resolution=?,decision_reason=?,resolved_at=?
		WHERE id=? AND status='pending'`,
		status, resolution, reason, timeString(resolvedAt), id)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ClaimPetApprovalExecution atomically moves one pending approval to
// 'executing'. The conditional update is the concurrency guard: two owner
// clicks racing on the same approval produce exactly one claim, and the loser
// must be reported as already processed rather than running the action twice.
func (s *Store) ClaimPetApprovalExecution(ctx context.Context, id string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `
		UPDATE pet_approvals SET status='executing',resolution='',decision_reason='',resolved_at=''
		WHERE id=? AND status='pending'`, id)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected == 1, nil
}

// CompletePetApprovalExecution records the successful end of a heavy approval.
// Only a row still in 'executing' can be completed, so a stale recovery or a
// duplicate worker cannot overwrite an owner decision.
func (s *Store) CompletePetApprovalExecution(ctx context.Context, id, resolution string, resolvedAt time.Time) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE pet_approvals SET status='approved',resolution=?,decision_reason=?,resolved_at=?
		WHERE id=? AND status='executing'`,
		resolution, resolution, timeString(resolvedAt), id)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// FailPetApprovalExecution returns an executing approval to the pending queue
// after its transaction rolled back. The failure is stored in both reason
// columns so the owner sees why, and the row is retryable without a restart.
func (s *Store) FailPetApprovalExecution(ctx context.Context, id, failure string) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE pet_approvals SET status='pending',resolution=?,decision_reason=?,resolved_at=''
		WHERE id=? AND status='executing'`, failure, failure, id)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// CountPendingPetApprovals counts pending rows without loading approval payloads.
func (s *Store) CountPendingPetApprovals(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pet_approvals WHERE status='pending'`).Scan(&count)
	return count, err
}
