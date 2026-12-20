package store

import (
	"context"
	"database/sql"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// TaskResourceReleaser runs after commit, independently of pet status notifications.
// Deleted grants are supplied because their rows cascade with the task.
type TaskResourceReleaser func(ctx context.Context, taskID string, deletedGrants []domain.BrowserTaskGrant)

func (s *Store) SetTaskResourceReleaser(release TaskResourceReleaser) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.releaseTaskResources = release
}

func (s *Store) releaseResources(ctx context.Context, taskID string, deletedGrants []domain.BrowserTaskGrant) {
	s.statusMu.RLock()
	release := s.releaseTaskResources
	s.statusMu.RUnlock()
	if release != nil {
		release(context.WithoutCancel(ctx), taskID, deletedGrants)
	}
}

// Keep only the leases that may still have a corresponding host fence/window.
// Never call a resource manager while holding the SQLite writer.
func (s *Store) UnrevokedBrowserTaskGrants(ctx context.Context, id string) ([]domain.BrowserTaskGrant, error) {
	return unrevokedBrowserTaskGrants(ctx, s.db, id)
}

func unrevokedBrowserTaskGrants(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, id string) ([]domain.BrowserTaskGrant, error) {
	rows, err := db.QueryContext(ctx, "SELECT "+browserGrantColumns+" FROM browser_task_grants WHERE task_id=? AND revoked_at=''", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grants := []domain.BrowserTaskGrant{}
	for rows.Next() {
		grant, err := scanBrowserGrant(rows)
		if err != nil {
			return nil, err
		}
		grants = append(grants, grant)
	}
	return grants, rows.Err()
}

// Capture leases inside the same transaction as the cascade. Discard the
// batch on rollback so rejected deletes never interrupt live sessions.
type deletedTaskResources map[string][]domain.BrowserTaskGrant

func (batch deletedTaskResources) capture(ctx context.Context, tx *sql.Tx, id string) error {
	grants, err := unrevokedBrowserTaskGrants(ctx, tx, id)
	if err != nil {
		return err
	}
	batch[id] = grants
	return nil
}

func (batch deletedTaskResources) release(ctx context.Context, s *Store) {
	for id, grants := range batch {
		s.releaseResources(ctx, id, grants)
	}
}

func projectTaskIDsTx(ctx context.Context, tx *sql.Tx, projectID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id FROM tasks WHERE project_id=?", projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// TaskResourceState reads eligibility and public display fields in one snapshot.
type TaskResourceState struct {
	Code    string
	Title   string
	Status  domain.TaskStatus
	Retired bool
}

func (s *Store) TaskResourceState(ctx context.Context, taskID string) (TaskResourceState, error) {
	var state TaskResourceState
	err := s.db.QueryRowContext(ctx, `SELECT code,title,status,EXISTS(
		SELECT 1 FROM channel_instances WHERE host_project_id=tasks.project_id AND retired_at<>'')
		FROM tasks WHERE id=?`, taskID).Scan(&state.Code, &state.Title, &state.Status, &state.Retired)
	return state, err
}
