package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type RemoteTaskMirror struct {
	Task         domain.Task
	Agents       []domain.TaskAgent
	Rounds       []domain.TaskRound
	Turns        []domain.Turn
	Conversation []domain.ConversationItem
	Memory       domain.TaskMemory
	Hardware     []domain.HardwareGroup
	SourceTaskID string
}

func remoteTaskPublicID(ownerDeviceID, sourceTaskID string) string {
	sum := sha256.Sum256([]byte(ownerDeviceID + "\x00" + sourceTaskID))
	return "remote_" + hex.EncodeToString(sum[:12])
}

// Both mirror list queries match the column order of the partial indexes
// created in schema v119. Keep them literal so tests can assert the plan.
const (
	remoteTaskMirrorsQuery          = `SELECT owner_device_id,task_id,payload_json FROM sync_remote_task_objects WHERE object_type='task' ORDER BY updated_at DESC,owner_device_id DESC,task_id DESC`
	remoteTaskMirrorsQueryByProject = `SELECT owner_device_id,task_id,payload_json FROM sync_remote_task_objects WHERE object_type='task' AND project_id=? ORDER BY updated_at DESC,owner_device_id DESC,task_id DESC`
)

func (s *Store) RemoteTaskMirrors(ctx context.Context, projectID string) ([]RemoteTaskMirror, error) {
	// Branch on the project filter instead of binding (?='' OR project_id=?).
	// The OR form hides the equality from SQLite, which then cannot use the
	// project index added in schema v119. Both branches keep the original
	// ordering and equality semantics.
	query := remoteTaskMirrorsQuery
	var args []any
	if projectID != "" {
		query = remoteTaskMirrorsQueryByProject
		args = append(args, projectID)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []RemoteTaskMirror
	for rows.Next() {
		var owner, sourceID, payload string
		if err := rows.Scan(&owner, &sourceID, &payload); err != nil {
			return nil, err
		}
		var task domain.Task
		if err := json.Unmarshal([]byte(payload), &task); err != nil {
			return nil, err
		}
		task.ID, task.OwnerDeviceID, task.ReadOnly = remoteTaskPublicID(owner, sourceID), owner, true
		result = append(result, RemoteTaskMirror{Task: task, SourceTaskID: sourceID})
	}
	return result, rows.Err()
}

func (s *Store) RemoteTaskMirror(ctx context.Context, publicID string) (RemoteTaskMirror, error) {
	return s.remoteTaskMirror(ctx, publicID, true)
}

// RemoteTaskDetailMirror materializes the read-only task detail graph without
// loading conversation payloads. Conversation history has its own paged path
// and can be much larger than the rest of a task graph.
func (s *Store) RemoteTaskDetailMirror(ctx context.Context, publicID string) (RemoteTaskMirror, error) {
	return s.remoteTaskMirror(ctx, publicID, false)
}

func (s *Store) remoteTaskMirror(ctx context.Context, publicID string, includeConversation bool) (RemoteTaskMirror, error) {
	mirrors, err := s.RemoteTaskMirrors(ctx, "")
	if err != nil {
		return RemoteTaskMirror{}, err
	}
	for _, mirror := range mirrors {
		if mirror.Task.ID != publicID {
			continue
		}
		objects, err := s.remoteTaskObjects(ctx, mirror.Task.OwnerDeviceID, mirror.SourceTaskID, includeConversation)
		if err != nil {
			return RemoteTaskMirror{}, err
		}
		for _, object := range objects {
			switch object.ObjectType {
			case "task_agent":
				var value domain.TaskAgent
				if json.Unmarshal(object.Payload, &value) == nil {
					value.TaskID = publicID
					mirror.Agents = append(mirror.Agents, value)
				}
			case "round":
				var value domain.TaskRound
				if json.Unmarshal(object.Payload, &value) == nil {
					value.TaskID = publicID
					mirror.Rounds = append(mirror.Rounds, value)
				}
			case "turn":
				var value domain.Turn
				if json.Unmarshal(object.Payload, &value) == nil {
					value.TaskID = publicID
					mirror.Turns = append(mirror.Turns, value)
				}
			case "conversation":
				var value domain.ConversationItem
				if json.Unmarshal(object.Payload, &value) == nil {
					value.TaskID = publicID
					value.Sequence = int64(len(mirror.Conversation) + 1)
					mirror.Conversation = append(mirror.Conversation, value)
				}
			case "task_memory":
				_ = json.Unmarshal(object.Payload, &mirror.Memory)
				mirror.Memory.TaskID = publicID
			case "hardware":
				var value domain.HardwareGroup
				if json.Unmarshal(object.Payload, &value) == nil {
					value.TaskID = publicID
					value.CredentialRef = ""
					value.Access = domain.HardwareAccessReadOnly
					mirror.Hardware = append(mirror.Hardware, value)
				}
			}
		}
		return mirror, nil
	}
	return RemoteTaskMirror{}, fmt.Errorf("remote task not found: %w", sql.ErrNoRows)
}

func (s *Store) RemoteConversationPageForAgent(
	ctx context.Context,
	publicID string,
	agentID string,
	before int64,
	after int64,
	limit int,
	categories []string,
) (domain.ConversationPage, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	mirrors, err := s.RemoteTaskMirrors(ctx, "")
	if err != nil {
		return domain.ConversationPage{}, err
	}
	var mirror *RemoteTaskMirror
	for index := range mirrors {
		if mirrors[index].Task.ID == publicID {
			mirror = &mirrors[index]
			break
		}
	}
	if mirror == nil {
		return domain.ConversationPage{}, fmt.Errorf("remote task not found: %w", sql.ErrNoRows)
	}

	baseWhere := []string{"owner_device_id=?", "task_id=?", "object_type='conversation'", "NOT (" + remoteStreamPlaceholder + ")"}
	baseArgs := []any{mirror.Task.OwnerDeviceID, mirror.SourceTaskID}
	if agentID != "main" {
		baseWhere = append(baseWhere, `(COALESCE(json_extract(payload_json,'$.agent_id'),'')=? OR COALESCE(json_extract(payload_json,'$.stream_agent_id'),'')=?)`)
		baseArgs = append(baseArgs, agentID, agentID)
	}
	outerWhere := []string{"1=1"}
	outerArgs := make([]any, 0, len(categories)+3)
	if before > 0 {
		outerWhere = append(outerWhere, "sequence<?")
		outerArgs = append(outerArgs, before)
	}
	if after > 0 {
		outerWhere = append(outerWhere, "sequence>?")
		outerArgs = append(outerArgs, after)
	}
	if clause, clauseArgs := conversationCategoryClause(categories, "category", "kind"); clause != "" {
		outerWhere = append(outerWhere, clause)
		outerArgs = append(outerArgs, clauseArgs...)
	}
	order := "DESC"
	if after > 0 {
		order = "ASC"
	}
	queryArgs := append(append([]any{}, baseArgs...), outerArgs...)
	queryArgs = append(queryArgs, limit+1)
	rows, err := s.db.QueryContext(ctx, `
		WITH ordered AS (
			SELECT ROW_NUMBER() OVER (ORDER BY COALESCE(json_extract(payload_json,'$.created_at'),created_at),object_id) AS sequence,
			       payload_json,
			       COALESCE(json_extract(payload_json,'$.category'),'') AS category,
			       COALESCE(json_extract(payload_json,'$.kind'),'') AS kind
			FROM sync_remote_task_objects
			WHERE `+strings.Join(baseWhere, " AND ")+`
		)
		SELECT sequence,payload_json FROM ordered
		WHERE `+strings.Join(outerWhere, " AND ")+`
		ORDER BY sequence `+order+` LIMIT ?`, queryArgs...)
	if err != nil {
		return domain.ConversationPage{}, err
	}
	defer rows.Close()
	items := make([]domain.ConversationItem, 0, limit+1)
	for rows.Next() {
		var item domain.ConversationItem
		var sequence int64
		var payload string
		if err := rows.Scan(&sequence, &payload); err != nil {
			return domain.ConversationPage{}, err
		}
		if err := json.Unmarshal([]byte(payload), &item); err != nil {
			return domain.ConversationPage{}, err
		}
		item.Sequence = sequence
		item.TaskID = publicID
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return domain.ConversationPage{}, err
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	if after == 0 {
		for left, right := 0, len(items)-1; left < right; left, right = left+1, right-1 {
			items[left], items[right] = items[right], items[left]
		}
	}
	page := domain.ConversationPage{Items: items, HasMore: hasMore}
	if len(items) > 0 {
		page.NextBefore = items[0].Sequence
	}
	if after > 0 {
		// An incremental read advances only through the rows it returned, like
		// the local store: a filtered page cut by LIMIT must leave the rest of
		// its range reachable by the next after-request.
		page.Latest = after
		for _, item := range items {
			if item.Sequence > page.Latest {
				page.Latest = item.Sequence
			}
		}
		return page, nil
	}
	// Only the newest page's Latest seeds incremental reads, and that page
	// already holds the newest matching rows, so the mirror length is safe.
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_remote_task_objects WHERE `+strings.Join(baseWhere, " AND "), baseArgs...).Scan(&page.Latest)
	return page, nil
}

type RemoteTaskObject struct {
	OwnerDeviceID string
	ObjectType    string
	ObjectID      string
	TaskID        string
	ProjectID     string
	Payload       json.RawMessage
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func (s *Store) ClaimLocalWorkspaces(ctx context.Context, deviceID string) error {
	if deviceID == "" {
		return fmt.Errorf("device id is required")
	}
	_, err := s.db.ExecContext(ctx, `UPDATE workspaces SET owner_device_id=? WHERE read_only=0 AND owner_device_id=''`, deviceID)
	return err
}

func (s *Store) PurgeOwnRemoteMirrors(ctx context.Context, deviceID string) error {
	if deviceID == "" {
		return fmt.Errorf("device id is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM sync_remote_task_objects WHERE owner_device_id=?`, deviceID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM mail_bindings WHERE scope_type='workspace'
		AND scope_id IN (SELECT id FROM workspaces WHERE read_only=1 AND owner_device_id=?)`, deviceID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM workspaces WHERE read_only=1 AND owner_device_id=?`, deviceID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) UpsertSyncedWorkspace(ctx context.Context, item domain.Workspace) error {
	return s.UpsertSyncedWorkspaceFromSource(ctx, item, "")
}

func (s *Store) UpsertSyncedWorkspaceFromSource(ctx context.Context, item domain.Workspace, sourceID string) error {
	wireID := ownedGraphObjectID(item.OwnerDeviceID, sourceID)
	_, err := s.db.ExecContext(ctx, `INSERT INTO workspaces(id,project_id,name,locality,transport,root_path,ssh_host,ssh_user,ssh_port,ssh_auth,ssh_credential_ref,ssh_password_configured,distro,platform,health,capabilities_json,repository_json,last_detected_at,created_at,updated_at,owner_device_id,read_only,source_workspace_id)
	SELECT ?,?,?,?,?,'',?,?,?,?,'',?,?,'','remote','{}','{}','',?,?,?,1,?
	WHERE NOT EXISTS(SELECT 1 FROM sync_tombstones WHERE object_type='workspace' AND object_id=?)
	  AND NOT EXISTS(SELECT 1 FROM retired_workspace_mirrors WHERE owner_device_id=? AND local_workspace_id=?)
	ON CONFLICT(id) DO UPDATE SET project_id=excluded.project_id,name=excluded.name,locality='remote',transport=excluded.transport,
		root_path='',ssh_host=excluded.ssh_host,ssh_user=excluded.ssh_user,ssh_port=excluded.ssh_port,ssh_auth=excluded.ssh_auth,
		ssh_credential_ref='',ssh_password_configured=excluded.ssh_password_configured,distro=excluded.distro,
		platform='',health='remote',capabilities_json='{}',repository_json='{}',last_detected_at='',updated_at=excluded.updated_at,
		owner_device_id=excluded.owner_device_id,read_only=1,source_workspace_id=excluded.source_workspace_id`,
		item.ID, item.ProjectID, item.Name, "remote", item.Transport, item.SSHHost, item.SSHUser, item.SSHPort,
		item.SSHAuth, boolInt(item.SSHPasswordConfigured), item.Distro,
		timeString(item.CreatedAt), timeString(item.UpdatedAt), item.OwnerDeviceID, sourceID, wireID, item.OwnerDeviceID, item.ID)
	return err
}

// remoteStreamPlaceholder matches a mirrored backend_stream placeholder. Since
// task-1098 senders never export them and receivers ignore them; a device that
// synced before the upgrade loses its leftovers once in schema v192, and
// readers still hide any as a defence.
const remoteStreamPlaceholder = `object_type='conversation' AND COALESCE(json_extract(payload_json,'$.route_kind'),'')='backend_stream'`

func (s *Store) UpsertRemoteTaskObject(ctx context.Context, item RemoteTaskObject) error {
	if item.CreatedAt.IsZero() {
		item.CreatedAt = time.Now().UTC()
	}
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = item.CreatedAt
	}
	wireTaskID := ownedGraphObjectID(item.OwnerDeviceID, item.TaskID)
	_, err := s.db.ExecContext(ctx, `INSERT INTO sync_remote_task_objects(owner_device_id,object_type,object_id,task_id,project_id,payload_json,created_at,updated_at)
		SELECT ?,?,?,?,?,?,?,? WHERE NOT EXISTS(SELECT 1 FROM sync_tombstones WHERE object_type='task' AND object_id=?)
		ON CONFLICT(owner_device_id,object_type,object_id) DO UPDATE SET task_id=excluded.task_id,project_id=excluded.project_id,payload_json=excluded.payload_json,updated_at=excluded.updated_at`, item.OwnerDeviceID, item.ObjectType, item.ObjectID, item.TaskID, item.ProjectID, string(item.Payload), timeString(item.CreatedAt), timeString(item.UpdatedAt), wireTaskID)
	return err
}

func (s *Store) RemoteTaskObjectExists(ctx context.Context, ownerDeviceID, objectType, objectID string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sync_remote_task_objects WHERE owner_device_id=? AND object_type=? AND object_id=?)`, ownerDeviceID, objectType, objectID).Scan(&found)
	return found, err
}

func (s *Store) RemoteTaskObjects(ctx context.Context, ownerDeviceID, taskID string) ([]RemoteTaskObject, error) {
	return s.remoteTaskObjects(ctx, ownerDeviceID, taskID, true)
}

func (s *Store) remoteTaskObjects(ctx context.Context, ownerDeviceID, taskID string, includeConversation bool) ([]RemoteTaskObject, error) {
	conversationFilter := " AND NOT (" + remoteStreamPlaceholder + ")"
	if !includeConversation {
		conversationFilter = " AND object_type<>'conversation'"
	}
	rows, err := s.db.QueryContext(ctx, `SELECT owner_device_id,object_type,object_id,task_id,project_id,payload_json,created_at,updated_at FROM sync_remote_task_objects WHERE owner_device_id=? AND (?='' OR task_id=?)`+conversationFilter+` ORDER BY CASE object_type WHEN 'task' THEN 1 WHEN 'task_agent' THEN 2 WHEN 'hardware' THEN 3 WHEN 'round' THEN 4 WHEN 'turn' THEN 5 WHEN 'conversation' THEN 6 WHEN 'task_memory' THEN 7 ELSE 9 END,created_at,object_id`, ownerDeviceID, taskID, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []RemoteTaskObject
	for rows.Next() {
		var item RemoteTaskObject
		var payload, created, updated string
		if err := rows.Scan(&item.OwnerDeviceID, &item.ObjectType, &item.ObjectID, &item.TaskID, &item.ProjectID, &payload, &created, &updated); err != nil {
			return nil, err
		}
		item.Payload = json.RawMessage(payload)
		item.CreatedAt = parseTime(created)
		item.UpdatedAt = parseTime(updated)
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) SyncRounds(ctx context.Context, taskID string) ([]domain.TaskRound, error) {
	return s.syncRounds(ctx, `WHERE task_id=? ORDER BY sequence`, taskID)
}

func (s *Store) SyncRoundsPage(ctx context.Context, taskID string, after int64, limit int) ([]domain.TaskRound, error) {
	return s.syncRounds(ctx, `WHERE task_id=? AND sequence>? ORDER BY sequence LIMIT ?`, taskID, after, limit)
}

func (s *Store) syncRounds(ctx context.Context, selection string, args ...any) ([]domain.TaskRound, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+roundColumns+` FROM task_rounds `+selection, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.TaskRound
	for rows.Next() {
		item, err := scanRound(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// syncTurnColumns omits the large runtime-only fields that the sync envelope
// always clears: prompt snapshots and instructions are the bulk of a turn row.
const syncTurnColumns = `id,task_id,agent_id,sequence,input_message_id,status,waiting_reason,queued_at,prepared_at,started_at,finished_at,exit_code,result,error,round_id,parent_turn_id,attempt,generation,required,title,context_window,prompt_chars,usage_json,channel_reply_decision,context_ready_at,session_ready_at,first_event_at,last_activity_at,stalled_at,backend_finished_at`

func scanSyncTurn(scanner interface{ Scan(...any) error }) (domain.Turn, error) {
	var item domain.Turn
	var queuedAt, preparedAt, startedAt, finishedAt string
	var contextReadyAt, sessionReadyAt, firstEventAt, lastActivityAt, stalledAt, backendFinishedAt string
	var exitCode sql.NullInt64
	var required int
	var usage string
	err := scanner.Scan(
		&item.ID, &item.TaskID, &item.AgentID, &item.Sequence, &item.InputMessageID, &item.Status,
		&item.WaitingReason, &queuedAt, &preparedAt, &startedAt, &finishedAt, &exitCode, &item.Result, &item.Error,
		&item.RoundID, &item.ParentTurnID, &item.Attempt, &item.Generation, &required, &item.Title,
		&item.ContextWindow, &item.PromptChars, &usage, &item.ChannelReplyDecision,
		&contextReadyAt, &sessionReadyAt, &firstEventAt, &lastActivityAt, &stalledAt, &backendFinishedAt,
	)
	item.QueuedAt, item.PreparedAt = parseTime(queuedAt), parseTime(preparedAt)
	item.StartedAt, item.FinishedAt = parseTime(startedAt), parseTime(finishedAt)
	item.ContextReadyAt, item.SessionReadyAt = parseTime(contextReadyAt), parseTime(sessionReadyAt)
	item.FirstEventAt, item.LastActivityAt = parseTime(firstEventAt), parseTime(lastActivityAt)
	item.StalledAt, item.BackendFinishedAt = parseTime(stalledAt), parseTime(backendFinishedAt)
	item.QueuedAtMS = unixMilli(item.QueuedAt)
	item.PreparedAtMS = unixMilli(item.PreparedAt)
	item.StartedAtMS = unixMilli(item.StartedAt)
	item.FinishedAtMS = unixMilli(item.FinishedAt)
	item.ContextReadyAtMS = unixMilli(item.ContextReadyAt)
	item.SessionReadyAtMS = unixMilli(item.SessionReadyAt)
	item.FirstEventAtMS = unixMilli(item.FirstEventAt)
	item.LastActivityAtMS = unixMilli(item.LastActivityAt)
	item.StalledAtMS = unixMilli(item.StalledAt)
	item.BackendFinishedAtMS = unixMilli(item.BackendFinishedAt)
	item.Required = required != 0
	item.Usage = decodeJSON(usage, map[string]any{})
	if exitCode.Valid {
		value := int(exitCode.Int64)
		item.ExitCode = &value
	}
	return item, err
}

func (s *Store) SyncTurns(ctx context.Context, taskID string) ([]domain.Turn, error) {
	return s.syncTurns(ctx, `WHERE task_id=? ORDER BY sequence`, taskID)
}

func (s *Store) SyncTurnsPage(ctx context.Context, taskID string, after int64, limit int) ([]domain.Turn, error) {
	return s.syncTurns(ctx, `WHERE task_id=? AND sequence>? ORDER BY sequence LIMIT ?`, taskID, after, limit)
}

func (s *Store) syncTurns(ctx context.Context, selection string, args ...any) ([]domain.Turn, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+syncTurnColumns+` FROM turns `+selection, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.Turn
	for rows.Next() {
		item, err := scanSyncTurn(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// SyncConversation exports the conversation metadata that Profile Sync carries.
// The per-item payload is deliberately not read: the sync envelope drops it,
// and loading it parses hundreds of megabytes on large histories only to throw
// the result away.
func (s *Store) SyncConversation(ctx context.Context, taskID string) ([]domain.ConversationItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sequence,id,task_id,round_id,turn_id,agent_id,stream_agent_id,from_agent_id,to_agent_id,route_kind,category,kind,summary,created_at FROM conversation_items WHERE task_id=? ORDER BY sequence`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.ConversationItem
	for rows.Next() {
		var item domain.ConversationItem
		var created string
		if err := rows.Scan(&item.Sequence, &item.ID, &item.TaskID, &item.RoundID, &item.TurnID, &item.AgentID, &item.StreamAgentID, &item.FromAgentID, &item.ToAgentID, &item.RouteKind, &item.Category, &item.Kind, &item.Summary, &created); err != nil {
			return nil, err
		}
		item.CreatedAt = parseTime(created)
		result = append(result, item)
	}
	return result, rows.Err()
}

// SyncConversationIdentityPage reads a finite ordered window without loading
// summaries or payloads. Callers fetch details only for unscheduled identities.
func (s *Store) SyncConversationIdentityPage(ctx context.Context, taskID string, after int64, limit int) ([]domain.ConversationItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sequence,id,created_at FROM conversation_items WHERE task_id=? AND sequence>? ORDER BY sequence LIMIT ?`, taskID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.ConversationItem
	for rows.Next() {
		var item domain.ConversationItem
		var created string
		if err := rows.Scan(&item.Sequence, &item.ID, &created); err != nil {
			return nil, err
		}
		item.CreatedAt = parseTime(created)
		result = append(result, item)
	}
	return result, rows.Err()
}

// ForEachConversationSyncIdentityForTasks walks the (id, created_at) identity
// of conversation items belonging to the given tasks. Those columns are part of
// the covering task index, so exporting an unchanged history reads little more
// than the index. created_at is included because the sync idempotency key
// carries its version.
func (s *Store) ForEachConversationSyncIdentityForTasks(ctx context.Context, taskIDs []string, visit func(id string, createdAt time.Time) error) error {
	for start := 0; start < len(taskIDs); start += conversationSummaryBatch {
		end := start + conversationSummaryBatch
		if end > len(taskIDs) {
			end = len(taskIDs)
		}
		chunk := taskIDs[start:end]
		placeholders := make([]byte, 0, len(chunk)*2)
		args := make([]any, len(chunk))
		for index, id := range chunk {
			if index > 0 {
				placeholders = append(placeholders, ',')
			}
			placeholders = append(placeholders, '?')
			args[index] = id
		}
		rows, err := s.db.QueryContext(ctx, `SELECT id,created_at FROM conversation_items WHERE task_id IN (`+string(placeholders)+`)`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, created string
			if err := rows.Scan(&id, &created); err != nil {
				rows.Close()
				return err
			}
			if err := visit(id, parseTime(created)); err != nil {
				rows.Close()
				return err
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	return nil
}

// ConversationItemsByID loads the exportable columns for a small set of
// conversation identities. It is used after the index-only scan has already
// identified the rows that are not applied yet.
func (s *Store) ConversationItemsByID(ctx context.Context, ids []string) ([]domain.ConversationItem, error) {
	result := make([]domain.ConversationItem, 0, len(ids))
	for start := 0; start < len(ids); start += conversationSummaryBatch {
		end := start + conversationSummaryBatch
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		placeholders := make([]byte, 0, len(chunk)*2)
		args := make([]any, len(chunk))
		for index, id := range chunk {
			if index > 0 {
				placeholders = append(placeholders, ',')
			}
			placeholders = append(placeholders, '?')
			args[index] = id
		}
		rows, err := s.db.QueryContext(ctx, `SELECT sequence,id,task_id,round_id,turn_id,agent_id,stream_agent_id,from_agent_id,to_agent_id,route_kind,category,kind,summary,created_at FROM conversation_items WHERE id IN (`+string(placeholders)+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var item domain.ConversationItem
			var created string
			if err := rows.Scan(&item.Sequence, &item.ID, &item.TaskID, &item.RoundID, &item.TurnID, &item.AgentID, &item.StreamAgentID, &item.FromAgentID, &item.ToAgentID, &item.RouteKind, &item.Category, &item.Kind, &item.Summary, &created); err != nil {
				rows.Close()
				return nil, err
			}
			item.CreatedAt = parseTime(created)
			result = append(result, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	sort.SliceStable(result, func(i, j int) bool { return result[i].Sequence < result[j].Sequence })
	return result, nil
}

// ForEachConversationMetadata walks the small conversation columns for every
// task in rowid order. A single sequential table scan avoids the random table
// lookups a per-task query would perform on a large history. The summary and
// payload text are not read.
func (s *Store) ForEachConversationMetadata(ctx context.Context, visit func(domain.ConversationItem) error) error {
	rows, err := s.db.QueryContext(ctx, `SELECT sequence,id,task_id,round_id,turn_id,agent_id,stream_agent_id,from_agent_id,to_agent_id,route_kind,category,kind,created_at FROM conversation_items ORDER BY sequence`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var item domain.ConversationItem
		var created string
		if err := rows.Scan(&item.Sequence, &item.ID, &item.TaskID, &item.RoundID, &item.TurnID, &item.AgentID, &item.StreamAgentID, &item.FromAgentID, &item.ToAgentID, &item.RouteKind, &item.Category, &item.Kind, &created); err != nil {
			return err
		}
		item.CreatedAt = parseTime(created)
		if err := visit(item); err != nil {
			return err
		}
	}
	return rows.Err()
}

const conversationSummaryBatch = 500

// SyncConversationSummaries loads summaries for the requested item IDs. The
// caller has already filtered out items whose sync identity was applied.
func (s *Store) SyncConversationSummaries(ctx context.Context, ids []string) (map[string]string, error) {
	result := make(map[string]string, len(ids))
	for start := 0; start < len(ids); start += conversationSummaryBatch {
		end := start + conversationSummaryBatch
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		placeholders := make([]byte, 0, len(chunk)*2)
		args := make([]any, len(chunk))
		for index, id := range chunk {
			if index > 0 {
				placeholders = append(placeholders, ',')
			}
			placeholders = append(placeholders, '?')
			args[index] = id
		}
		rows, err := s.db.QueryContext(ctx, `SELECT id,summary FROM conversation_items WHERE id IN (`+string(placeholders)+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, summary string
			if err := rows.Scan(&id, &summary); err != nil {
				rows.Close()
				return nil, err
			}
			result[id] = summary
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return result, nil
}

// migrateRemoteStreamPlaceholders removes backend_stream placeholders mirrored
// before task-1098 (schema v192). It scans the mirror once; afterwards the
// receive guard keeps new ones out, so mirror writes need no cleanup.
func (s *Store) migrateRemoteStreamPlaceholders(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=192)`).Scan(&applied); err != nil || applied {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sync_remote_task_objects WHERE `+remoteStreamPlaceholder); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(192,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	return tx.Commit()
}
