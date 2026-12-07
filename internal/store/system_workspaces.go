package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

var (
	ErrBuiltInWorkspace        = errors.New("系统内置 Workspace 不能修改或删除")
	ErrActiveRuntimeWorkspace  = errors.New("该 Workspace 正在作为运行工作区使用，请先切换再删除")
	ErrInvalidRuntimeWorkspace = errors.New("请选择该项目下可写的运行工作区")
)

func (s *Store) migrateSystemRuntimeWorkspaces(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=171)`).Scan(&applied); err != nil || applied {
		return err
	}
	for _, change := range []struct{ table, column, statement string }{
		{"owner_assistants", "pet_workspace_id", `ALTER TABLE owner_assistants ADD COLUMN pet_workspace_id TEXT REFERENCES workspaces(id)`},
		{"channel_instances", "runtime_workspace_id", `ALTER TABLE channel_instances ADD COLUMN runtime_workspace_id TEXT REFERENCES workspaces(id)`},
	} {
		columns, err := tableColumnsTx(ctx, tx, change.table)
		if err != nil {
			return err
		}
		if !columns[change.column] {
			if _, err := tx.ExecContext(ctx, change.statement); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(171,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) WorkspaceRuntimeProtection(ctx context.Context, id string) (builtIn, active bool, err error) {
	return workspaceRuntimeProtection(ctx, s.db, id)
}

func workspaceRuntimeProtection(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (builtIn, active bool, err error) {
	err = db.QueryRowContext(ctx, `SELECT
		?='workspace_pet' OR EXISTS(SELECT 1 FROM channel_instances WHERE host_workspace_id=?),
		EXISTS(SELECT 1 FROM owner_assistants WHERE pet_workspace_id=?)
			OR EXISTS(SELECT 1 FROM channel_instances WHERE runtime_workspace_id=?)`, id, id, id, id).Scan(&builtIn, &active)
	return
}

func validateRuntimeWorkspaceTx(ctx context.Context, tx *sql.Tx, projectID, workspaceID string) error {
	var valid bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM workspaces WHERE id=? AND project_id=? AND read_only=0)`, workspaceID, projectID).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return ErrInvalidRuntimeWorkspace
	}
	return nil
}

// EnsurePetWorkspace creates the cold-start catalog entries together. Factory
// reset may remove the default workspace without removing the project.
func (s *Store) EnsurePetWorkspace(ctx context.Context, project domain.Project, workspace domain.Workspace) (domain.Workspace, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Workspace{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO projects(id,name,description,project_type,knowledge_policy,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?)`, project.ID, project.Name, project.Description, project.ProjectType, project.KnowledgePolicy,
		timeString(project.CreatedAt), timeString(project.UpdatedAt)); err != nil {
		return domain.Workspace{}, err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workspaces WHERE id=?)`, workspace.ID).Scan(&exists); err != nil {
		return domain.Workspace{}, err
	}
	if !exists {
		if err := insertWorkspace(ctx, tx, workspace); err != nil {
			return domain.Workspace{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return domain.Workspace{}, err
	}
	return s.Workspace(ctx, workspace.ID)
}

// movePetRuntimeWorkspaceTx must run in the settings transaction. A queued
// Turn already owns the old execution host even before its backend starts.
func movePetRuntimeWorkspaceTx(ctx context.Context, tx *sql.Tx, workspaceID string, disabling bool, at time.Time) error {
	if err := validateRuntimeWorkspaceTx(ctx, tx, "project_pet", workspaceID); err != nil {
		return err
	}
	var current, snapshotID string
	err := tx.QueryRowContext(ctx, `SELECT workspace_id,runtime_config_snapshot_id FROM tasks WHERE id='task_pet'`).Scan(&current, &snapshotID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && current == workspaceID) {
		return nil
	}
	if err != nil {
		return err
	}
	if disabling {
		if err := cancelQueuedPetWakeForWorkspaceSwitchTx(ctx, tx, at); err != nil {
			return err
		}
	}
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM turns WHERE task_id='task_pet'
		AND status IN ('queued','preparing','starting','running','waiting'))`).Scan(&active); err != nil {
		return err
	}
	if active {
		return ErrActiveTurn
	}
	// Clone the current runtime settings for the new host. Historical Turns
	// keep their original snapshots and chat items.
	newSnapshotID := domain.NewID("runtime")
	if err := copyRuntimeWorkspaceSnapshot(ctx, tx, snapshotID, newSnapshotID, workspaceID, at); err != nil {
		return err
	}
	var agentSnapshotID string
	err = tx.QueryRowContext(ctx, `SELECT runtime_config_snapshot_id FROM task_agents WHERE task_id='task_pet' AND agent_id='main'`).Scan(&agentSnapshotID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	newAgentSnapshotID := newSnapshotID
	if agentSnapshotID != "" && agentSnapshotID != snapshotID {
		newAgentSnapshotID = domain.NewID("runtime")
		if err := copyRuntimeWorkspaceSnapshot(ctx, tx, agentSnapshotID, newAgentSnapshotID, workspaceID, at); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET workspace_id=?,task_workspace_path='',runtime_config_snapshot_id=?,updated_at=? WHERE id='task_pet'`,
		workspaceID, newSnapshotID, timeString(at)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_agents SET runtime_config_snapshot_id=?,updated_at=? WHERE task_id='task_pet' AND agent_id='main'`,
		newAgentSnapshotID, timeString(at)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE backend_sessions SET status='reset' WHERE task_id='task_pet' AND status='active'`); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE agent_session_handoffs SET status='consumed',consumed_at=? WHERE task_id='task_pet' AND status='pending'`, timeString(at))
	return err
}

func copyRuntimeWorkspaceSnapshot(ctx context.Context, tx *sql.Tx, sourceID, id, workspaceID string, at time.Time) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO runtime_config_snapshots(id,workspace_id,backend,backend_version,model_id,wire_model,env_group_id,env_group_revision,codex_account_id,agy_account_id,claude_account_id,account_mode,
			proxy_enabled,reasoning_effort,fast_mode,stream_input,stream_idle_timeout_ms,stream_max_retries,permissions_json,created_at)
		SELECT ?,?,backend,'',model_id,wire_model,env_group_id,env_group_revision,codex_account_id,agy_account_id,claude_account_id,account_mode,
			proxy_enabled,reasoning_effort,fast_mode,stream_input,stream_idle_timeout_ms,stream_max_retries,permissions_json,?
		FROM runtime_config_snapshots WHERE id=?`, id, workspaceID, timeString(at), sourceID)
	return err
}

func resetManagedTasksAfterWorkspaceHostEditTx(ctx context.Context, tx *sql.Tx, workspace domain.Workspace, at time.Time) error {
	var projectType string
	if err := tx.QueryRowContext(ctx, `SELECT project_type FROM projects WHERE id=?`, workspace.ProjectID).Scan(&projectType); err != nil {
		return err
	}
	if !domain.IsSystemManagedProject(domain.Project{ProjectType: projectType}) {
		return nil
	}
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM turns JOIN tasks ON tasks.id=turns.task_id WHERE tasks.workspace_id=?
			AND turns.status IN ('queued','preparing','starting','running','waiting'))`, workspace.ID).Scan(&active); err != nil {
		return err
	}
	if active {
		return ErrWorkspaceHasActiveTurn
	}
	// System Tasks run in place. The next Turn must derive its directory and
	// backend session from the edited host, even though the Workspace ID matches.
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET task_workspace_path='',updated_at=? WHERE workspace_id=?`, timeString(at), workspace.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE backend_sessions SET status='reset' WHERE workspace_id=? AND status='active'`, workspace.ID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE agent_session_handoffs SET status='consumed',consumed_at=?
		WHERE status='pending' AND task_id IN (SELECT id FROM tasks WHERE workspace_id=?)`, timeString(at), workspace.ID)
	return err
}
