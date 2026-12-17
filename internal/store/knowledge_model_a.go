package store

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func knowledgeStateOrDefault(state string) string {
	switch strings.TrimSpace(state) {
	case domain.KnowledgeStateInitializing, domain.KnowledgeStateReady, domain.KnowledgeStateError:
		return strings.TrimSpace(state)
	default:
		return domain.KnowledgeStateUninitialized
	}
}

// SetProjectKnowledgeState records a space lifecycle transition. The state is
// owned by the project row in model A; there is no separate spaces table.
func (s *Store) SetProjectKnowledgeState(ctx context.Context, projectID, state string) error {
	state = knowledgeStateOrDefault(state)
	result, err := s.db.ExecContext(ctx,
		`UPDATE projects SET knowledge_state=?,updated_at=? WHERE id=?`,
		state, timeString(time.Now().UTC()), strings.TrimSpace(projectID))
	if err != nil {
		return err
	}
	if affected, affectedErr := result.RowsAffected(); affectedErr == nil && affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ProjectsWithKnowledgeState lists projects in one lifecycle state. Startup
// reconciliation uses it to retry only the spaces that are not ready.
func (s *Store) ProjectsWithKnowledgeState(ctx context.Context, state string) ([]domain.Project, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id,name,description,project_type,repository_identity,default_workspace_id,default_branch,knowledge_policy,knowledge_revision,knowledge_state,created_at,updated_at
		 FROM projects WHERE knowledge_state=? ORDER BY created_at,id`, knowledgeStateOrDefault(state))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.Project{}
	for rows.Next() {
		var item domain.Project
		var createdAt, updatedAt string
		if err := rows.Scan(&item.ID, &item.Name, &item.Description, &item.ProjectType, &item.RepositoryIdentity, &item.DefaultWorkspaceID, &item.DefaultBranch, &item.KnowledgePolicy, &item.KnowledgeRevision, &item.KnowledgeState, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		item.CreatedAt, item.UpdatedAt = parseTime(createdAt), parseTime(updatedAt)
		result = append(result, item)
	}
	return result, rows.Err()
}
