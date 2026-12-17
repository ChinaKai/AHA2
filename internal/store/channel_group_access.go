package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// v206: per-group access for the group digital human. Each group chat picks at
// most one read-only business Workspace and, only with that Workspace, may
// turn on the knowledge of the Workspace's Project. No row is the default: no
// business Workspace and no knowledge.
//
// The instance-wide group knowledge selection (knowledge_bindings and
// knowledge_global_bindings rows owned by a channel consumer) is retired by
// the same migration. Those rows granted several project spaces and global
// knowledge to every group at once; they are deleted instead of being guessed
// into a per-group choice, so an upgrade only ever narrows what a group reads.
const migrateChannelGroupAccessSQL = `
CREATE TABLE IF NOT EXISTS channel_group_access (
    instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
    chat_id TEXT NOT NULL CHECK(chat_id <> ''),
    workspace_id TEXT NOT NULL DEFAULT '',
    knowledge_enabled INTEGER NOT NULL DEFAULT 0 CHECK(knowledge_enabled IN (0,1)),
    updated_at TEXT NOT NULL,
    updated_by TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(instance_id, chat_id),
    CHECK(knowledge_enabled = 0 OR workspace_id <> '')
);
CREATE INDEX IF NOT EXISTS idx_channel_group_access_workspace
ON channel_group_access(workspace_id) WHERE workspace_id <> '';
`

func (s *Store) migrateChannelGroupAccess(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=206)`).Scan(&applied); err != nil || applied {
		return err
	}
	if _, err := tx.ExecContext(ctx, migrateChannelGroupAccessSQL); err != nil {
		return err
	}
	for _, table := range []string{"knowledge_bindings", "knowledge_global_bindings"} {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)`, table).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE consumer_type IN (?,?)`,
			domain.KnowledgeBindingChannelInstance, domain.KnowledgeBindingChannelEndpoint); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(206,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	return tx.Commit()
}

// ErrChannelGroupUnknown reports a group the instance has never seen: it is
// neither in the provider's group directory nor an active local conversation.
var ErrChannelGroupUnknown = errors.New("channel group is unknown")

// ChannelGroupAccess is one group's stored access row. The zero value is the
// default: no business Workspace and knowledge off.
type ChannelGroupAccess struct {
	InstanceID       string
	ChatID           string
	WorkspaceID      string
	KnowledgeEnabled bool
	UpdatedAt        time.Time
	UpdatedBy        string
}

// ChannelGroupAccess returns the access row of one group, or the zero default
// when none was saved. A read error is returned so callers can fail closed.
func (s *Store) ChannelGroupAccess(ctx context.Context, instanceID, chatID string) (ChannelGroupAccess, error) {
	item := ChannelGroupAccess{InstanceID: strings.TrimSpace(instanceID), ChatID: strings.TrimSpace(chatID)}
	if item.InstanceID == "" || item.ChatID == "" {
		return item, nil
	}
	var updatedAt string
	err := s.db.QueryRowContext(ctx, `SELECT workspace_id,knowledge_enabled,updated_at,updated_by
		FROM channel_group_access WHERE instance_id=? AND chat_id=?`, item.InstanceID, item.ChatID).
		Scan(&item.WorkspaceID, &item.KnowledgeEnabled, &updatedAt, &item.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return item, nil
	}
	if err != nil {
		return ChannelGroupAccess{}, err
	}
	item.UpdatedAt = parseTime(updatedAt)
	return item, nil
}

// ChannelGroupAccessByChat lists the saved rows of one instance keyed by chat.
func (s *Store) ChannelGroupAccessByChat(ctx context.Context, instanceID string) (map[string]ChannelGroupAccess, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT chat_id,workspace_id,knowledge_enabled,updated_at,updated_by
		FROM channel_group_access WHERE instance_id=?`, instanceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]ChannelGroupAccess{}
	for rows.Next() {
		item := ChannelGroupAccess{InstanceID: instanceID}
		var updatedAt string
		if err := rows.Scan(&item.ChatID, &item.WorkspaceID, &item.KnowledgeEnabled, &updatedAt, &item.UpdatedBy); err != nil {
			return nil, err
		}
		item.UpdatedAt = parseTime(updatedAt)
		result[item.ChatID] = item
	}
	return result, rows.Err()
}

// channelGroupKnownSQL is true when chat ?3 of instance ?1 is in the
// provider's group directory or has an active group conversation.
const channelGroupKnownSQL = `
		EXISTS(SELECT 1 FROM channel_feishu_groups WHERE instance_id=?1 AND chat_id=?3)
		OR EXISTS(SELECT 1 FROM channel_conversations c JOIN channel_endpoints e ON e.id=c.endpoint_id
		          WHERE c.instance_id=?1 AND c.external_chat_id=?3 AND c.status='active' AND e.kind='group_digital_human')`

// ChannelGroupKnown reports whether the instance has seen the group, so a
// save for an unknown group is refused before any other check.
func (s *Store) ChannelGroupKnown(ctx context.Context, instanceID, chatID string) (bool, error) {
	var known bool
	err := s.db.QueryRowContext(ctx, `SELECT `+channelGroupKnownSQL, strings.TrimSpace(instanceID), "", strings.TrimSpace(chatID)).Scan(&known)
	return known, err
}

// SetChannelGroupAccess saves one group's access row. The group must already
// be known to the instance (the provider's group directory or an active group
// conversation), so access can be prepared before the first message. The
// caller validates the Workspace; the table CHECK still refuses knowledge
// without a Workspace.
func (s *Store) SetChannelGroupAccess(ctx context.Context, instanceID, ownerID, chatID, workspaceID string, knowledgeEnabled bool, at time.Time) (ChannelGroupAccess, error) {
	instanceID, chatID, workspaceID = strings.TrimSpace(instanceID), strings.TrimSpace(chatID), strings.TrimSpace(workspaceID)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ChannelGroupAccess{}, err
	}
	defer tx.Rollback()
	var owned, known bool
	if err := tx.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM channel_instances WHERE id=?1 AND owner_id=?2 AND retired_at=''),`+channelGroupKnownSQL,
		instanceID, ownerID, chatID).Scan(&owned, &known); err != nil {
		return ChannelGroupAccess{}, err
	}
	if !owned {
		return ChannelGroupAccess{}, sql.ErrNoRows
	}
	if !known {
		return ChannelGroupAccess{}, ErrChannelGroupUnknown
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO channel_group_access(instance_id,chat_id,workspace_id,knowledge_enabled,updated_at,updated_by)
		VALUES(?,?,?,?,?,?)
		ON CONFLICT(instance_id,chat_id) DO UPDATE SET workspace_id=excluded.workspace_id,
			knowledge_enabled=excluded.knowledge_enabled,updated_at=excluded.updated_at,updated_by=excluded.updated_by`,
		instanceID, chatID, workspaceID, knowledgeEnabled, timeString(at), ownerID); err != nil {
		return ChannelGroupAccess{}, err
	}
	if err := tx.Commit(); err != nil {
		return ChannelGroupAccess{}, err
	}
	return s.ChannelGroupAccess(ctx, instanceID, chatID)
}

// ChannelGroupHost identifies the group conversation a channel-owned Task
// answers. HostWorkspaceID is the instance's execution Workspace, the safe
// place the Task returns to when the group has no valid business Workspace.
type ChannelGroupHost struct {
	InstanceID      string
	ConversationID  string
	ChatID          string
	HostProjectID   string
	HostWorkspaceID string
}

// ChannelGroupHostForTask reports the group a channel-owned Task answers: the
// Task lives in the instance's channel host Project and is the host Task of, or the
// active route target of, exactly one active group conversation. A Task that
// also serves the private chat, or more than one group, is not a group host
// here and keeps its current Workspace (sql.ErrNoRows). Ordinary Tasks bound
// to a group live in their own Project and never match.
func (s *Store) ChannelGroupHostForTask(ctx context.Context, taskID string) (ChannelGroupHost, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return ChannelGroupHost{}, sql.ErrNoRows
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.id,c.instance_id,c.external_chat_id,e.kind,i.host_project_id,
		       COALESCE(i.runtime_workspace_id,i.host_workspace_id)
		FROM channel_conversations c
		JOIN channel_endpoints e ON e.id=c.endpoint_id
		JOIN channel_instances i ON i.id=c.instance_id AND i.retired_at=''
		JOIN tasks t ON t.id=?1 AND t.project_id=i.host_project_id
		JOIN projects p ON p.id=t.project_id AND p.project_type='channel'
		WHERE c.status='active' AND (c.host_task_id=?1 OR EXISTS(
			SELECT 1 FROM channel_task_routes r
			WHERE r.conversation_id=c.id AND r.state='active' AND r.target_task_id=?1))`, taskID)
	if err != nil {
		return ChannelGroupHost{}, err
	}
	defer rows.Close()
	var found []ChannelGroupHost
	for rows.Next() {
		var item ChannelGroupHost
		var kind string
		if err := rows.Scan(&item.ConversationID, &item.InstanceID, &item.ChatID, &kind, &item.HostProjectID, &item.HostWorkspaceID); err != nil {
			return ChannelGroupHost{}, err
		}
		if kind != domain.ChannelEndpointGroupDigitalHuman {
			return ChannelGroupHost{}, sql.ErrNoRows
		}
		found = append(found, item)
	}
	if err := rows.Err(); err != nil {
		return ChannelGroupHost{}, err
	}
	if len(found) != 1 || strings.TrimSpace(found[0].ChatID) == "" {
		return ChannelGroupHost{}, sql.ErrNoRows
	}
	return found[0], nil
}

// channelGroupHostPermissions is the only permission set a group host Task may
// run with, whatever Workspace it is in.
const channelGroupHostPermissions = `{"approval":"never","filesystem":"read-only"}`

// MoveChannelGroupHostWorkspace points a channel group host Task at
// workspaceID for the Turn that is starting and every later one. The Task's
// current snapshot, the main Agent snapshot and the starting Turn's snapshot
// are cloned onto the new Workspace with read-only/never permissions, the Task
// is forced to single-Agent collaboration, and when the Workspace changes the
// active backend sessions and pending handoffs are retired so no session
// carries the old directory into the new one. Historical Turns keep their own
// snapshots.
//
// turnID is the Turn being prepared; any other active Turn of the Task makes
// the move refuse with ErrActiveTurn, so a running Turn is never moved under
// its backend. It reports whether anything changed.
func (s *Store) MoveChannelGroupHostWorkspace(ctx context.Context, taskID, turnID, workspaceID string, at time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	changed, err := moveChannelGroupHostWorkspaceTx(ctx, tx, taskID, turnID, workspaceID, at)
	if err != nil || !changed {
		return false, err
	}
	return true, tx.Commit()
}

func moveChannelGroupHostWorkspaceTx(ctx context.Context, tx *sql.Tx, taskID, turnID, workspaceID string, at time.Time) (bool, error) {
	var currentWorkspace, taskSnapshot, collaboration string
	var maxAgents int
	if err := tx.QueryRowContext(ctx, `SELECT workspace_id,runtime_config_snapshot_id,collaboration_mode,max_agents FROM tasks WHERE id=?`, taskID).
		Scan(&currentWorkspace, &taskSnapshot, &collaboration, &maxAgents); err != nil {
		return false, err
	}
	var workspaceExists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workspaces WHERE id=?)`, workspaceID).Scan(&workspaceExists); err != nil {
		return false, err
	}
	if !workspaceExists {
		return false, ErrInvalidRuntimeWorkspace
	}
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM turns WHERE task_id=? AND id<>?
		AND status IN ('queued','preparing','starting','running','waiting'))`, taskID, turnID).Scan(&active); err != nil {
		return false, err
	}
	var agentSnapshot, turnSnapshot sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT runtime_config_snapshot_id FROM task_agents WHERE task_id=? AND agent_id='main'`, taskID).Scan(&agentSnapshot); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if turnID != "" {
		if err := tx.QueryRowContext(ctx, `SELECT runtime_config_snapshot_id FROM turns WHERE id=? AND task_id=?`, turnID, taskID).Scan(&turnSnapshot); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	}
	needs := func(snapshotID string) (bool, error) {
		if snapshotID == "" {
			return false, nil
		}
		var snapshotWorkspace, permissions string
		err := tx.QueryRowContext(ctx, `SELECT workspace_id,permissions_json FROM runtime_config_snapshots WHERE id=?`, snapshotID).Scan(&snapshotWorkspace, &permissions)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return snapshotWorkspace != workspaceID || !readOnlyNeverPermissions(permissions), nil
	}
	workspaceChanged := currentWorkspace != workspaceID
	changed := workspaceChanged || collaboration != "single" || maxAgents != 1
	for _, id := range []string{taskSnapshot, agentSnapshot.String, turnSnapshot.String} {
		need, err := needs(id)
		if err != nil {
			return false, err
		}
		changed = changed || need
	}
	if !changed {
		return false, nil
	}
	if active {
		return false, ErrActiveTurn
	}
	clones := map[string]string{}
	clone := func(sourceID string) (string, error) {
		if sourceID == "" {
			return "", nil
		}
		if id, ok := clones[sourceID]; ok {
			return id, nil
		}
		id := domain.NewID("runtime")
		if err := copyRuntimeWorkspaceSnapshot(ctx, tx, sourceID, id, workspaceID, at); err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE runtime_config_snapshots SET permissions_json=? WHERE id=?`, channelGroupHostPermissions, id); err != nil {
			return "", err
		}
		clones[sourceID] = id
		return id, nil
	}
	newTaskSnapshot, err := clone(taskSnapshot)
	if err != nil {
		return false, err
	}
	stamp := timeString(at)
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET workspace_id=?,task_workspace_path=CASE WHEN workspace_id=? THEN task_workspace_path ELSE '' END,
		runtime_config_snapshot_id=?,collaboration_mode='single',max_agents=1,updated_at=? WHERE id=?`,
		workspaceID, workspaceID, newTaskSnapshot, stamp, taskID); err != nil {
		return false, err
	}
	if agentSnapshot.String != "" {
		newAgentSnapshot, err := clone(agentSnapshot.String)
		if err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE task_agents SET runtime_config_snapshot_id=?,updated_at=? WHERE task_id=? AND agent_id='main'`,
			newAgentSnapshot, stamp, taskID); err != nil {
			return false, err
		}
	}
	if turnSnapshot.String != "" {
		newTurnSnapshot, err := clone(turnSnapshot.String)
		if err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE turns SET runtime_config_snapshot_id=? WHERE id=?`, newTurnSnapshot, turnID); err != nil {
			return false, err
		}
	}
	if workspaceChanged {
		if _, err := tx.ExecContext(ctx, `UPDATE backend_sessions SET status='reset' WHERE task_id=? AND status='active'`, taskID); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE agent_session_handoffs SET status='consumed',consumed_at=? WHERE task_id=? AND status='pending'`, stamp, taskID); err != nil {
			return false, err
		}
	}
	return true, nil
}

func readOnlyNeverPermissions(value string) bool {
	var payload map[string]any
	if json.Unmarshal([]byte(value), &payload) != nil {
		return false
	}
	return payload["filesystem"] == "read-only" && payload["approval"] == "never"
}

// releaseChannelGroupWorkspaceTx runs before a Workspace is deleted. Channel
// host Tasks that were reading it as a group's business Workspace move back to
// their instance's execution Workspace instead of being deleted with it, their
// historical Turn snapshots are re-anchored to where the Task now lives, and
// every group access row that selected it is reset to the default (no
// Workspace, knowledge off).
func releaseChannelGroupWorkspaceTx(ctx context.Context, tx *sql.Tx, workspaceID string, at time.Time) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT t.id,COALESCE(i.runtime_workspace_id,i.host_workspace_id)
		FROM tasks t
		JOIN projects p ON p.id=t.project_id AND p.project_type='channel'
		JOIN channel_instances i ON i.host_project_id=t.project_id
		JOIN workspaces w ON w.id=t.workspace_id AND w.project_id<>t.project_id
		WHERE t.workspace_id=?
		ORDER BY t.id`, workspaceID)
	if err != nil {
		return err
	}
	type move struct{ taskID, target string }
	var moves []move
	for rows.Next() {
		var item move
		if err := rows.Scan(&item.taskID, &item.target); err != nil {
			rows.Close()
			return err
		}
		moves = append(moves, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range moves {
		if item.target == "" || item.target == workspaceID {
			continue
		}
		if _, err := moveChannelGroupHostWorkspaceTx(ctx, tx, item.taskID, "", item.target, at); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE runtime_config_snapshots SET workspace_id=(
			SELECT t.workspace_id FROM turns tu JOIN tasks t ON t.id=tu.task_id
			JOIN projects p ON p.id=t.project_id AND p.project_type='channel'
			WHERE tu.runtime_config_snapshot_id=runtime_config_snapshots.id AND t.workspace_id<>?1 LIMIT 1)
		WHERE workspace_id=?1 AND EXISTS(
			SELECT 1 FROM turns tu JOIN tasks t ON t.id=tu.task_id
			JOIN projects p ON p.id=t.project_id AND p.project_type='channel'
			WHERE tu.runtime_config_snapshot_id=runtime_config_snapshots.id AND t.workspace_id<>?1)`, workspaceID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE channel_group_access SET workspace_id='',knowledge_enabled=0,updated_at=?
		WHERE workspace_id=?`, timeString(at), workspaceID)
	return err
}
