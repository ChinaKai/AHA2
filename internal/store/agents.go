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

const taskAgentFields = `
	a.task_id,a.agent_id,a.role,a.status,a.title,a.runtime_config_snapshot_id,a.inherit_main,
	a.created_at,a.updated_at`

const taskAgentColumns = taskAgentFields + `,
	(SELECT COUNT(*) FROM conversation_items c
	 WHERE c.task_id=a.task_id AND c.stream_agent_id=a.agent_id AND c.sequence>a.last_read_sequence)`

func scanTaskAgent(scanner interface{ Scan(...any) error }) (domain.TaskAgent, error) {
	var item domain.TaskAgent
	var inheritMain int
	var createdAt, updatedAt string
	err := scanner.Scan(
		&item.TaskID, &item.AgentID, &item.Role, &item.Status, &item.Title,
		&item.RuntimeConfigSnapshotID, &inheritMain, &createdAt, &updatedAt, &item.UnreadCount,
	)
	item.InheritMain = inheritMain != 0
	item.CreatedAt = parseTime(createdAt)
	item.UpdatedAt = parseTime(updatedAt)
	return item, err
}

func (s *Store) TaskAgent(ctx context.Context, taskID, agentID string) (domain.TaskAgent, error) {
	return scanTaskAgent(s.db.QueryRowContext(ctx, `
		SELECT `+taskAgentColumns+` FROM task_agents a
		WHERE a.task_id=? AND a.agent_id=?`,
		taskID, agentID,
	))
}

// SchedulingAgent omits the unread count. A send needs the current runtime
// and title even if the Agent has a long unread conversation.
func (s *Store) SchedulingAgent(ctx context.Context, taskID, agentID string) (domain.TaskAgent, error) {
	return scanTaskAgent(s.db.QueryRowContext(ctx, `
		SELECT `+taskAgentFields+`,0 FROM task_agents a
		WHERE a.task_id=? AND a.agent_id=?`, taskID, agentID))
}

func (s *Store) ListTaskAgents(ctx context.Context, taskID string) ([]domain.TaskAgent, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+taskAgentColumns+` FROM task_agents a
		WHERE a.task_id=?
		ORDER BY CASE WHEN a.agent_id='main' THEN 0 ELSE 1 END,a.created_at,a.agent_id`,
		taskID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.TaskAgent
	for rows.Next() {
		item, err := scanTaskAgent(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) TaskAgentCount(ctx context.Context, taskID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_agents WHERE task_id=?`, taskID).Scan(&count)
	return count, err
}

func (s *Store) UpsertTaskAgent(ctx context.Context, item domain.TaskAgent) (bool, error) {
	now := item.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO task_agents(
			task_id,agent_id,role,status,title,runtime_config_snapshot_id,inherit_main,last_read_sequence,created_at,updated_at
		) VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(task_id,agent_id) DO UPDATE SET
			role=excluded.role,title=excluded.title,runtime_config_snapshot_id=excluded.runtime_config_snapshot_id,
			inherit_main=excluded.inherit_main,updated_at=excluded.updated_at`,
		item.TaskID, item.AgentID, item.Role, item.Status, item.Title, item.RuntimeConfigSnapshotID,
		boolInt(item.InheritMain), 0, timeString(item.CreatedAt), timeString(now),
	)
	if err != nil {
		return false, err
	}
	count, _ := result.RowsAffected()
	return count > 0, nil
}

// TaskAgentCreateResult classifies the atomic agent creation. The zero value is
// deliberately unknown so a caller that ignores the error cannot mistake a
// failed call for a successful insert.
type TaskAgentCreateResult int

const (
	TaskAgentCreateUnknown TaskAgentCreateResult = iota
	TaskAgentCreated
	TaskAgentAlreadyExists
	TaskAgentLimitReached
)

// CreateTaskAgentWithinLimit inserts a new Task agent only while the Task is
// below its current Max Agents. The limit is read from the tasks table inside
// the same write transaction as the existence check, the agent count and the
// insert; the SQLite driver opens that transaction with BEGIN IMMEDIATE, so a
// concurrent downgrade either commits before this transaction starts (and this
// insert sees the new, smaller limit) or waits until it commits. A cached limit
// from the dispatching request can therefore never admit an agent past the
// Owner's current setting. The limit counts every agent row, including main,
// matching Dispatch's historical limit. An existing agent does not consume
// another slot and is reported separately so a concurrent creator can continue
// as the winner.
func (s *Store) CreateTaskAgentWithinLimit(ctx context.Context, item domain.TaskAgent) (TaskAgentCreateResult, error) {
	now := item.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TaskAgentCreateUnknown, err
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM task_agents WHERE task_id=? AND agent_id=?`,
		item.TaskID, item.AgentID,
	).Scan(&exists); err != nil {
		return TaskAgentCreateUnknown, err
	}
	if exists > 0 {
		return TaskAgentAlreadyExists, nil
	}
	var maxAgents int
	if err := tx.QueryRowContext(ctx,
		`SELECT max_agents FROM tasks WHERE id=?`, item.TaskID,
	).Scan(&maxAgents); err != nil {
		return TaskAgentCreateUnknown, err
	}
	var count int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM task_agents WHERE task_id=?`, item.TaskID,
	).Scan(&count); err != nil {
		return TaskAgentCreateUnknown, err
	}
	if count >= maxAgents {
		return TaskAgentLimitReached, nil
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO task_agents(
			task_id,agent_id,role,status,title,runtime_config_snapshot_id,inherit_main,last_read_sequence,created_at,updated_at
		) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		item.TaskID, item.AgentID, item.Role, item.Status, item.Title, item.RuntimeConfigSnapshotID,
		boolInt(item.InheritMain), 0, timeString(item.CreatedAt), timeString(now),
	); err != nil {
		return TaskAgentCreateUnknown, err
	}
	if err := tx.Commit(); err != nil {
		return TaskAgentCreateUnknown, err
	}
	return TaskAgentCreated, nil
}

func (s *Store) UpdateTaskAgentStatus(ctx context.Context, taskID, agentID, status string, updatedAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE task_agents SET status=?,updated_at=? WHERE task_id=? AND agent_id=?`,
		status, timeString(updatedAt), taskID, agentID,
	)
	return err
}

// UpdateTaskAgentStatusFromTurn stores the status a Turn leaves its Agent in
// when the Turn ends, and reports whether it was stored. The status belongs
// to the Agent's latest Turn in the Task: once a later Turn of the same Agent
// exists, the write changes nothing, whether that Turn is still running or
// has already ended. A Turn's terminal callback can run after the next Turn
// was created, and must not put idle, failed or interrupted over it.
//
// The check and the write are one statement, so no Turn can be created
// between them. Turns of other Agents and of other Tasks do not count, and a
// Turn that is not this Agent's own stores nothing.
func (s *Store) UpdateTaskAgentStatusFromTurn(ctx context.Context, turn domain.Turn, status string, updatedAt time.Time) (bool, error) {
	result, err := s.db.ExecContext(ctx, `
		UPDATE task_agents SET status=?,updated_at=?
		WHERE task_id=? AND agent_id=? AND EXISTS (
			SELECT 1 FROM turns own
			WHERE own.id=? AND own.task_id=task_agents.task_id AND own.agent_id=task_agents.agent_id
			  AND NOT EXISTS (
				SELECT 1 FROM turns newer
				WHERE newer.task_id=own.task_id AND newer.agent_id=own.agent_id AND newer.sequence>own.sequence
			  )
		)`,
		status, timeString(updatedAt), turn.TaskID, turn.AgentID, turn.ID,
	)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (s *Store) UpdateTaskAgentSnapshot(
	ctx context.Context,
	taskID string,
	agentID string,
	snapshotID string,
	inheritMain bool,
	updatedAt time.Time,
) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE task_agents
		SET runtime_config_snapshot_id=?,inherit_main=?,updated_at=?
		WHERE task_id=? AND agent_id=?`,
		snapshotID, boolInt(inheritMain), timeString(updatedAt), taskID, agentID,
	)
	return err
}

func (s *Store) UpdateInheritedTaskAgentSnapshots(ctx context.Context, taskID, snapshotID string, updatedAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE task_agents
		SET runtime_config_snapshot_id=?,updated_at=?
		WHERE task_id=? AND agent_id<>'main' AND inherit_main=1`,
		snapshotID, timeString(updatedAt), taskID,
	)
	return err
}

// ApplyTaskAgentSnapshot updates the Task and its inheriting agents together.
// Turn claims read the selected snapshot under the same database write lock.
// A claimed Turn keeps its own reference when this updates the agents.
// expectedMainSnapshotID guards edits made through the sub-agent model tools:
// the target must still be idle, and Main must still have the checked runtime.
func (s *Store) ApplyTaskAgentSnapshot(
	ctx context.Context, taskID, agentID, previousSnapshotID string, snapshot domain.RuntimeConfigSnapshot,
	insert, inheritMain bool, rotateAgents []string, updatedAt time.Time, expectedMainSnapshotID string,
) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var currentID, role string
	if err := tx.QueryRowContext(ctx, `SELECT runtime_config_snapshot_id,role FROM task_agents WHERE task_id=? AND agent_id=?`,
		taskID, agentID).Scan(&currentID, &role); err != nil {
		return err
	}
	if expectedMainSnapshotID != "" {
		if agentID == "main" || role != "sub" {
			return ErrRuntimeConfigChanged
		}
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM turns WHERE task_id=? AND agent_id=?
			AND status IN ('queued','preparing','starting','running','waiting')
		)`, taskID, agentID).Scan(&active); err != nil {
			return err
		}
		if active {
			return ErrActiveTurn
		}
	}
	if currentID != previousSnapshotID {
		return ErrRuntimeConfigChanged
	}
	if inheritMain {
		expectedMainSnapshotID = snapshot.ID
	}
	if expectedMainSnapshotID != "" {
		if err := tx.QueryRowContext(ctx, `SELECT runtime_config_snapshot_id FROM task_agents WHERE task_id=? AND agent_id='main'`,
			taskID).Scan(&currentID); err != nil {
			return err
		}
		if currentID != expectedMainSnapshotID {
			return ErrRuntimeConfigChanged
		}
	}
	if insert {
		if err := insertRuntimeSnapshot(ctx, tx, snapshot); err != nil {
			return err
		}
	}
	at := timeString(updatedAt)
	if _, err := tx.ExecContext(ctx, `UPDATE task_agents SET runtime_config_snapshot_id=?,inherit_main=?,updated_at=?
		WHERE task_id=? AND agent_id=?`, snapshot.ID, boolInt(inheritMain), at, taskID, agentID); err != nil {
		return err
	}
	if agentID == "main" {
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET runtime_config_snapshot_id=?,updated_at=? WHERE id=?`,
			snapshot.ID, at, taskID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE task_agents SET runtime_config_snapshot_id=?,updated_at=?
			WHERE task_id=? AND agent_id<>'main' AND inherit_main=1`, snapshot.ID, at, taskID); err != nil {
			return err
		}
	}
	for _, id := range rotateAgents {
		// A Turn may still be preparing to resume its previous session. Leave
		// that session available to it until finishTurn settles the old login.
		if _, err := tx.ExecContext(ctx, `UPDATE backend_sessions AS session SET status='superseded'
			WHERE task_id=? AND agent_id=? AND status='active'
			AND (?<>'main' OR agent_id='main' OR EXISTS (
				SELECT 1 FROM task_agents a WHERE a.task_id=session.task_id AND a.agent_id=session.agent_id AND a.inherit_main=1
			))
			AND NOT EXISTS (
				SELECT 1 FROM turns t
				JOIN runtime_config_snapshots frozen ON frozen.id=t.runtime_config_snapshot_id
				JOIN task_agents a ON a.task_id=t.task_id AND a.agent_id=t.agent_id
				JOIN runtime_config_snapshots configured ON configured.id=a.runtime_config_snapshot_id
				WHERE t.task_id=session.task_id AND t.agent_id=session.agent_id
				  AND t.status IN ('queued','preparing','starting','running','waiting')
				  AND (t.backend_session_id='' OR t.backend_session_id=session.id)
				  AND `+runtimeAccountIdentityChangedSQL+`
			)`, taskID, id, agentID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) MarkAgentConversationRead(ctx context.Context, taskID, agentID string) error {
	// Viewing the same conversation page again must not write: every open and
	// every incremental refresh used to commit an UPDATE of the same value.
	// This read decides the common no-op case; the UPDATE below re-reads
	// MAX(sequence) and keeps its own guard, so an item appended between the
	// two statements still advances the position and a concurrent request can
	// never move it backwards.
	var latest, lastRead int64
	if err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE((SELECT MAX(sequence) FROM conversation_items
			WHERE task_id=? AND stream_agent_id=?),0),
		       COALESCE((SELECT last_read_sequence FROM task_agents
			WHERE task_id=? AND agent_id=?),0)`,
		taskID, agentID, taskID, agentID,
	).Scan(&latest, &lastRead); err != nil {
		return err
	}
	if latest <= lastRead {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE task_agents
		SET last_read_sequence=COALESCE((
			SELECT MAX(sequence) FROM conversation_items
			WHERE task_id=? AND stream_agent_id=?
		),last_read_sequence)
		WHERE task_id=? AND agent_id=?
		  AND last_read_sequence<COALESCE((
			SELECT MAX(sequence) FROM conversation_items
			WHERE task_id=? AND stream_agent_id=?
		),last_read_sequence)`,
		taskID, agentID, taskID, agentID, taskID, agentID,
	)
	return err
}

func (s *Store) CloseBackendSessionsForAgent(ctx context.Context, taskID, agentID string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE backend_sessions SET status='superseded'
		WHERE task_id=? AND agent_id=? AND status='active'`,
		taskID, agentID,
	)
	return err
}

func (s *Store) RotateAgentBackendSession(
	ctx context.Context,
	taskID string,
	agentID string,
	status string,
	handoff *domain.AgentSessionHandoff,
) (domain.BackendSession, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.BackendSession{}, err
	}
	defer tx.Rollback()
	session, err := scanBackendSession(tx.QueryRowContext(ctx, `
		SELECT `+backendSessionColumns+` FROM backend_sessions
		WHERE task_id=? AND agent_id=? AND status='active'
		ORDER BY last_used_at DESC LIMIT 1`,
		taskID, agentID,
	))
	if err != nil {
		return domain.BackendSession{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE backend_sessions SET status=? WHERE id=? AND status='active'`,
		status, session.ID,
	); err != nil {
		return domain.BackendSession{}, err
	}
	if handoff != nil {
		handoff.SourceBackendSessionID = session.ID
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO agent_session_handoffs(
				id,task_id,agent_id,source_backend_session_id,mode,summary,status,created_at,consumed_at
			) VALUES(?,?,?,?,?,?,?,?,?)`,
			handoff.ID, handoff.TaskID, handoff.AgentID, handoff.SourceBackendSessionID,
			handoff.Mode, handoff.Summary, handoff.Status, timeString(handoff.CreatedAt), "",
		); err != nil {
			return domain.BackendSession{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return domain.BackendSession{}, err
	}
	session.Status = status
	return session, nil
}

func scanAgentSessionHandoff(scanner interface{ Scan(...any) error }) (domain.AgentSessionHandoff, error) {
	var item domain.AgentSessionHandoff
	var createdAt, consumedAt string
	err := scanner.Scan(
		&item.ID, &item.TaskID, &item.AgentID, &item.SourceBackendSessionID,
		&item.Mode, &item.Summary, &item.Status, &createdAt, &consumedAt,
	)
	item.CreatedAt = parseTime(createdAt)
	item.ConsumedAt = parseTime(consumedAt)
	return item, err
}

func (s *Store) PendingAgentSessionHandoff(ctx context.Context, taskID, agentID string) (domain.AgentSessionHandoff, error) {
	return scanAgentSessionHandoff(s.db.QueryRowContext(ctx, `
		SELECT id,task_id,agent_id,source_backend_session_id,mode,summary,status,created_at,consumed_at
		FROM agent_session_handoffs
		WHERE task_id=? AND agent_id=? AND status='pending'
		ORDER BY created_at DESC LIMIT 1`,
		taskID, agentID,
	))
}

func (s *Store) ConsumeAgentSessionHandoff(ctx context.Context, id string, consumedAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE agent_session_handoffs SET status='consumed',consumed_at=?
		WHERE id=? AND status='pending'`,
		timeString(consumedAt), id,
	)
	return err
}

func (s *Store) EnqueueOwnerMessage(
	ctx context.Context,
	message domain.Message,
	targetAgentID string,
	attachmentIDs []string,
) (domain.TaskRound, domain.AgentInboxItem, bool, error) {
	round, inbox, createdRound, _, _, _, err := s.enqueueUserMessage(ctx, message, targetAgentID, "owner", "owner_message", "owner_message", attachmentIDs, nil, domain.PetWake{}, "")
	return round, inbox, createdRound, err
}

// EnqueuePetWake identifies server-generated messages so disabling the pet
// can cancel queued wakes while leaving owner messages and history intact.
// A tracked wake with items is checked against the wakes already queued or
// running and the items' stored state in the enqueue transaction: covered
// items are dropped (Render rewrites the message), a wake with nothing left
// is not queued and returns ErrPetWakeCovered, and the pet Task is moved
// from waiting or failed to active in the same transaction.
func (s *Store) EnqueuePetWake(ctx context.Context, message domain.Message, targetAgentID string, wake domain.PetWake) (domain.TaskRound, domain.AgentInboxItem, bool, error) {
	if !domain.ValidPetWakeKind(wake.Kind) {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, fmt.Errorf("invalid pet wake kind")
	}
	if wake.Tracked && wake.ObservedSeq == 0 {
		// Items read for this wake without a number were read now.
		seq, err := s.NextPetWorkSeq(ctx)
		if err != nil {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, err
		}
		wake.ObservedSeq = seq
	}
	round, inbox, createdRound, _, _, _, err := s.enqueueUserMessage(ctx, message, targetAgentID, "aha", domain.PetWakeSourceKind, domain.PetWakeSourceKind, nil, nil, wake, "")
	return round, inbox, createdRound, err
}

// EnqueueLocalOwnerMessage writes an owner-role message with provenance from
// the local ingest bridge. A non-empty message.ClientRequestID makes the write
// idempotent: retries return the message written by the first call instead of
// inserting a second one. duplicate and messageID describe the committed
// message so the caller never reports a temporary ID or schedules a second
// Turn for a concurrent duplicate.
func (s *Store) EnqueueLocalOwnerMessage(
	ctx context.Context,
	message domain.Message,
	targetAgentID string,
	attachmentIDs []string,
) (round domain.TaskRound, inbox domain.AgentInboxItem, createdRound, inserted, duplicate bool, messageID string, err error) {
	return s.enqueueUserMessage(ctx, message, targetAgentID, "owner", "owner_message", "owner_message", attachmentIDs, nil, domain.PetWake{}, "")
}

// EnqueuePetDelegatedMessage keeps a pet-sent message distinct from the
// owner's own messages in both the target task conversation and its inbox.
// The target Agent can see it was sent by the pet and must not treat it as an
// owner identity or permission grant.
func (s *Store) EnqueuePetDelegatedMessage(
	ctx context.Context,
	message domain.Message,
	targetAgentID string,
	attachmentIDs []string,
	attachmentSource *TaskMessageAttachmentSource,
) (domain.TaskRound, domain.AgentInboxItem, bool, error) {
	return s.EnqueuePetDelegatedMessageAtHead(ctx, message, targetAgentID, attachmentIDs, attachmentSource, "")
}

// EnqueuePetDelegatedMessageAtHead stores the server-captured review baseline
// in the same transaction as the message, before a Turn can claim it.
func (s *Store) EnqueuePetDelegatedMessageAtHead(
	ctx context.Context, message domain.Message, targetAgentID string, attachmentIDs []string,
	attachmentSource *TaskMessageAttachmentSource, reviewHead string,
) (domain.TaskRound, domain.AgentInboxItem, bool, error) {
	round, inbox, createdRound, _, _, _, err := s.enqueueUserMessage(ctx, message, targetAgentID, "pet", "pet_delegate_message", "pet_delegate_message", attachmentIDs, attachmentSource, domain.PetWake{}, reviewHead)
	return round, inbox, createdRound, err
}

// EnqueuePeerTaskMessage keeps a Task-to-Task message distinct from the Owner
// in the target Task conversation and inbox. The source Task ID is provenance
// only: it is never an owner identity or a permission grant.
func (s *Store) EnqueuePeerTaskMessage(
	ctx context.Context,
	message domain.Message,
	targetAgentID, sourceTaskID string,
	attachmentIDs []string,
	attachmentSource *TaskMessageAttachmentSource,
) (domain.TaskRound, domain.AgentInboxItem, bool, error) {
	round, inbox, createdRound, _, _, _, err := s.enqueueUserMessage(
		ctx, message, targetAgentID, strings.TrimSpace(sourceTaskID),
		"peer_task_message", "peer_task_message", attachmentIDs, attachmentSource, domain.PetWake{}, "",
	)
	return round, inbox, createdRound, err
}

// activateMessageTaskTx puts a waiting or failed Task back to active in
// the enqueue transaction, so a wake dropped as covered leaves the Task as it
// was. It returns the status it moved from, if any.
func activateMessageTaskTx(ctx context.Context, tx *sql.Tx, taskID string, at time.Time, webOwner bool) (domain.TaskStatus, error) {
	var status domain.TaskStatus
	var interrupted bool
	if err := tx.QueryRowContext(ctx, `SELECT status,preparation_interrupted FROM tasks WHERE id=?`, taskID).Scan(&status, &interrupted); err != nil {
		return "", err
	}
	if webOwner && status == domain.TaskBlocked && interrupted {
		return "", nil
	}
	switch status {
	case domain.TaskCompleted, domain.TaskCancelled, domain.TaskBlocked, domain.TaskDraft:
		return "", fmt.Errorf("task is %s", status)
	case domain.TaskWaitingUser, domain.TaskFailed:
	default:
		return "", nil
	}
	if err := domain.ValidateTaskTransition(status, domain.TaskActive); err != nil {
		return "", err
	}
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET status=?,updated_at=?,completed_at='' WHERE id=? AND status=?`,
		domain.TaskActive, timeString(at), taskID, status)
	if err != nil {
		return "", err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return "", fmt.Errorf("task status changed concurrently")
	}
	return status, nil
}

func (s *Store) enqueueUserMessage(
	ctx context.Context,
	message domain.Message,
	targetAgentID, sourceAgentID, sourceKind, routeKind string,
	attachmentIDs []string,
	attachmentSource *TaskMessageAttachmentSource,
	wake domain.PetWake, reviewHead string,
) (domain.TaskRound, domain.AgentInboxItem, bool, bool, bool, string, error) {
	begin := time.Now()
	tx, err := s.db.BeginTx(ctx, nil)
	RecordReadTime(ctx, "enqueue_begin", begin)
	if err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
	}
	begin = time.Now()
	defer tx.Rollback()
	if message.ClientRequestID != "" {
		existing, found, lookupErr := localOwnerMessageByRequestID(ctx, tx, message.ClientRequestID)
		if lookupErr != nil {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", lookupErr
		}
		if found {
			if !localOwnerMessageMatchesRequest(existing, message) {
				return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", ErrLocalIngestRequestConflict
			}
			// The first call already queued this message. Return the committed
			// identity and an empty round/inbox so the caller reports the real
			// message and does not schedule a second Turn for this request.
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, true, existing.ID, tx.Commit()
		}
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM task_agents WHERE task_id=? AND agent_id=?)`,
		message.TaskID, targetAgentID,
	).Scan(&exists); err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
	}
	if !exists {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", sql.ErrNoRows
	}
	if wake.StatusRoundID != "" {
		// A racing recovery can prepare the same note. Exactly one writer
		// consumes the receipt, with either the inbox row or the coverage
		// decision. Any subsequent error rolls the receipt back.
		if sourceKind != domain.PetWakeSourceKind || wake.Kind != domain.PetWakeTaskStatus || message.TaskID != domain.PetTaskID {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", fmt.Errorf("invalid status notification")
		}
		won, err := consumeRoundNote(ctx, tx, wake.StatusRoundID, wake.EventSeq)
		if err != nil {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
		}
		if !won {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", ErrPetWakeCovered
		}
	}
	var activatedFrom domain.TaskStatus
	if sourceKind == domain.PetWakeSourceKind && wake.ChecksCoverage() {
		// Whether the items still need showing is decided in this
		// transaction, together with queuing them.
		kept, err := petWakeUncoveredTx(ctx, tx, message.TaskID, wake, message.CreatedAt)
		if err != nil {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
		}
		if len(kept) == 0 && !wake.KeepEmpty {
			// No message, no Turn; the observations stay recorded.
			if err := tx.Commit(); err != nil {
				return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
			}
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", ErrPetWakeCovered
		}
		if len(kept) < len(wake.Items) && wake.Render != nil {
			message.Content, wake.WorkFingerprint = wake.Render(kept)
			wake.Items = kept
		}
	}
	// Admission and publication are one write. An older settlement can win
	// before this transaction (reactivate here) or after it (newer Round).
	if message.ActivateTask || wake.ChecksCoverage() {
		if activatedFrom, err = activateMessageTaskTx(ctx, tx, message.TaskID, message.CreatedAt, sourceKind == "owner_message" && message.Source == domain.OwnerWebMessageSource); err != nil {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
		}
	}
	round, err := scanRound(tx.QueryRowContext(ctx, `
		SELECT `+roundColumns+` FROM task_rounds
		WHERE task_id=? AND status IN ('running','waiting')
		ORDER BY sequence DESC LIMIT 1`,
		message.TaskID,
	))
	createdRound := false
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO messages(id,task_id,turn_id,role,sender,content,source,client_request_id,created_at)
		VALUES(?,?,?,?,?,?,?,?,?)`,
		message.ID, message.TaskID, "", message.Role, message.Sender, message.Content,
		message.Source, message.ClientRequestID, timeString(message.CreatedAt),
	); err != nil {
		if message.ClientRequestID != "" && isClientRequestIDConflict(err) {
			// Another writer won the same idempotency key between our lookup and
			// insert. Roll back and report the committed message as a duplicate.
			_ = tx.Rollback()
			existing, found, lookupErr := localOwnerMessageByRequestID(ctx, s.db, message.ClientRequestID)
			if lookupErr != nil {
				return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", lookupErr
			}
			if !found {
				return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
			}
			if !localOwnerMessageMatchesRequest(existing, message) {
				return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", ErrLocalIngestRequestConflict
			}
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, true, existing.ID, nil
		}
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
	}
	attachments, err := s.bindTaskMessageAttachmentsTx(ctx, tx, message.TaskID, message.ID, attachmentIDs, attachmentSource, message.CreatedAt)
	if err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
	}
	payload := map[string]any{}
	if wake.Kind != "" {
		payload["wake_kind"] = wake.Kind
	}
	if reviewHead != "" {
		payload["pet_review_head"] = reviewHead
	}
	if len(attachments) > 0 {
		payload["attachments"] = attachments
	}
	if message.Source != "" {
		payload["source"] = message.Source
	}
	if errors.Is(err, sql.ErrNoRows) || round.ID == "" {
		round = domain.TaskRound{
			ID: domain.NewID("round"), TaskID: message.TaskID, InputMessageID: message.ID,
			Status: domain.RoundRunning, CreatedAt: message.CreatedAt, StartedAt: message.CreatedAt,
		}
		if err := tx.QueryRowContext(ctx, `
			SELECT COALESCE(MAX(sequence),0)+1 FROM task_rounds WHERE task_id=?`,
			message.TaskID,
		).Scan(&round.Sequence); err != nil {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO task_rounds(id,task_id,sequence,input_message_id,status,created_at,started_at,finished_at)
			VALUES(?,?,?,?,?,?,?,?)`,
			round.ID, round.TaskID, round.Sequence, round.InputMessageID, round.Status,
			timeString(round.CreatedAt), timeString(round.StartedAt), "",
		); err != nil {
			return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
		}
		createdRound = true
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO conversation_items(
			id,task_id,round_id,turn_id,agent_id,stream_agent_id,from_agent_id,to_agent_id,route_kind,
			category,kind,summary,payload_json,created_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		domain.NewID("conversation"), message.TaskID, round.ID, "", sourceAgentID, targetAgentID,
		sourceAgentID, targetAgentID, routeKind, "chat", "user_message", message.Content, encodeJSON(payload),
		timeString(message.CreatedAt),
	); err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
	}
	// Keep the delivery source on the inbox row only. A billing pause
	// can still return an unclaimed notification to its original Round.
	if wake.StatusRoundID != "" {
		payload["status_round_id"] = wake.StatusRoundID
		payload["status_receipt"] = roundNotifyKey(wake.EventSeq)
	}
	inbox := domain.AgentInboxItem{
		ID: domain.NewID("inbox"), TaskID: message.TaskID, RoundID: round.ID,
		TargetAgentID: targetAgentID, SourceAgentID: sourceAgentID, SourceKind: sourceKind,
		MessageID: message.ID, Content: message.Content, Payload: payload, Status: "pending", CreatedAt: message.CreatedAt,
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO agent_inbox(
			id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,message_id,
			content,payload_json,status,batch_id,created_at,claimed_at,processed_at,pet_work_fingerprint
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		inbox.ID, inbox.TaskID, inbox.RoundID, inbox.TargetAgentID, inbox.SourceAgentID, inbox.SourceKind,
		"", inbox.MessageID, inbox.Content, encodeJSON(inbox.Payload), inbox.Status, "", timeString(inbox.CreatedAt), "", "", wake.WorkFingerprint,
	)
	if err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
	}
	inbox.Sequence, err = result.LastInsertId()
	if err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
	}
	if wake.StatusRoundID != "" {
		delete(inbox.Payload, "status_round_id")
		delete(inbox.Payload, "status_receipt")
	}
	if err := insertPetWorkWakeTx(ctx, tx, inbox, wake); err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
	}
	if err := tx.Commit(); err != nil {
		return domain.TaskRound{}, domain.AgentInboxItem{}, false, false, false, "", err
	}
	RecordReadTime(ctx, "enqueue_tx", begin)
	s.reportActivation(ctx, message.TaskID, activatedFrom)
	return round, inbox, createdRound, true, false, message.ID, nil
}

func (s *Store) reportActivation(ctx context.Context, taskID string, activatedFrom domain.TaskStatus) {
	if activatedFrom != "" {
		s.statusMu.RLock()
		listener := s.statusListener
		s.statusMu.RUnlock()
		if listener != nil {
			listener(ctx, TaskStatusChange{TaskID: taskID, From: activatedFrom, To: domain.TaskActive, At: time.Now().UTC()})
		}
	}
}

type agentAssignmentQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// AgentAssignmentStateForTurn is the preflight for preparing an assignment.
// The sequence lets the write transaction detect a competing dispatch even
// if that dispatch has already finished and its result has been read.
func (s *Store) AgentAssignmentStateForTurn(ctx context.Context, taskID, agentID, sourceTurnID string) (int64, bool, error) {
	return agentAssignmentStateForTurn(ctx, s.db, taskID, agentID, sourceTurnID)
}

func agentAssignmentStateForTurn(ctx context.Context, db agentAssignmentQueryer, taskID, agentID, sourceTurnID string) (int64, bool, error) {
	var sequence int64
	var blocked bool
	err := db.QueryRowContext(ctx, `
		SELECT assignment.sequence, NOT EXISTS (
			SELECT 1 FROM turns child
			JOIN agent_inbox outcome ON outcome.source_turn_id=child.id
			 AND outcome.source_turn_id<>''
			 AND outcome.source_kind IN ('agent_result','agent_error')
			WHERE child.task_id=assignment.task_id AND child.agent_id=assignment.target_agent_id
			  AND child.status IN ('succeeded','failed','interrupted','blocked')
			  AND (child.id=member.child_turn_id OR (
				member.batch_id IS NULL AND assignment.batch_id<>'' AND child.inbox_batch_id=assignment.batch_id
			  ))
			  AND outcome.target_agent_id='main' AND outcome.status='processed'
		)
		FROM agent_inbox assignment
		LEFT JOIN collaboration_members member
		  ON member.batch_id=json_extract(assignment.payload_json,'$.collaboration_batch_id')
		 AND member.agent_id=assignment.target_agent_id
		WHERE assignment.task_id=? AND assignment.target_agent_id=?
		  AND assignment.source_turn_id=? AND assignment.source_kind='assignment'
		ORDER BY assignment.sequence DESC LIMIT 1`, taskID, agentID, sourceTurnID).Scan(&sequence, &blocked)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return sequence, blocked, err
}

func (s *Store) EnqueueAgentRoute(ctx context.Context, item domain.AgentInboxItem) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if item.SourceKind == "assignment" && item.SourceTurnID != "" {
		_, blocked, err := agentAssignmentStateForTurn(ctx, tx, item.TaskID, item.TargetAgentID, item.SourceTurnID)
		if err != nil || blocked {
			return false, err
		}
	}
	inserted, err := enqueueAgentRouteTx(ctx, tx, item)
	if err != nil {
		return false, err
	}
	return inserted, tx.Commit()
}

func enqueueAgentRouteTx(ctx context.Context, tx *sql.Tx, item domain.AgentInboxItem) (bool, error) {
	inserted, err := insertAgentRouteInboxTx(ctx, tx, item)
	if err != nil || !inserted {
		return false, err
	}
	category := "update"
	kind := "agent_result_routed"
	if item.SourceKind == "assignment" {
		kind = "agent_assignment"
	}
	if item.SourceKind == "main_followup" {
		kind = "agent_main_followup"
	}
	if item.SourceKind == "collaboration_fallback" {
		kind = "agent_collaboration_fallback"
	}
	if item.SourceKind == "agent_error" {
		category = "error"
		kind = "agent_error_routed"
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO conversation_items(
			id,task_id,round_id,turn_id,agent_id,stream_agent_id,from_agent_id,to_agent_id,route_kind,
			category,kind,summary,payload_json,created_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		domain.NewID("conversation"), item.TaskID, item.RoundID, item.SourceTurnID, item.SourceAgentID,
		item.TargetAgentID, item.SourceAgentID, item.TargetAgentID, item.SourceKind,
		category, kind, item.Content, encodeJSON(item.Payload), timeString(item.CreatedAt),
	)
	return err == nil, err
}

func insertAgentRouteInboxTx(ctx context.Context, tx *sql.Tx, item domain.AgentInboxItem) (bool, error) {
	status := item.Status
	if status == "" {
		status = "pending"
	}
	result, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO agent_inbox(
			id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,message_id,
			content,payload_json,status,batch_id,created_at,claimed_at,processed_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		item.ID, item.TaskID, item.RoundID, item.TargetAgentID, item.SourceAgentID, item.SourceKind,
		item.SourceTurnID, item.MessageID, item.Content, encodeJSON(item.Payload), status, "",
		timeString(item.CreatedAt), "", "",
	)
	if err != nil {
		return false, err
	}
	inserted, err := result.RowsAffected()
	return inserted == 1, err
}

func scanInbox(scanner interface{ Scan(...any) error }, extra ...any) (domain.AgentInboxItem, error) {
	var item domain.AgentInboxItem
	var payload, createdAt, claimedAt, processedAt string
	err := scanner.Scan(append([]any{
		&item.Sequence, &item.ID, &item.TaskID, &item.RoundID, &item.TargetAgentID,
		&item.SourceAgentID, &item.SourceKind, &item.SourceTurnID, &item.MessageID,
		&item.Content, &payload, &item.Status, &item.BatchID, &createdAt, &claimedAt, &processedAt,
	}, extra...)...)
	item.Payload = decodeJSON(payload, map[string]any{})
	if item.SourceKind == domain.PetWakeSourceKind {
		// Recovery metadata is private to the store, including on live input.
		delete(item.Payload, "status_round_id")
		delete(item.Payload, "status_receipt")
		delete(item.Payload, "cancel_on_rollback")
	}
	item.CreatedAt = parseTime(createdAt)
	item.ClaimedAt = parseTime(claimedAt)
	item.ProcessedAt = parseTime(processedAt)
	return item, err
}

const inboxColumns = `
	sequence,id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,message_id,
	content,payload_json,status,batch_id,created_at,claimed_at,processed_at`

func (s *Store) PendingAgentInbox(ctx context.Context, taskID, agentID string) ([]domain.AgentInboxItem, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+inboxColumns+` FROM agent_inbox
		WHERE task_id=? AND target_agent_id=? AND status='pending'
		ORDER BY sequence`,
		taskID, agentID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.AgentInboxItem
	for rows.Next() {
		item, err := scanInbox(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// ClaimOwnerInboxForTurn claims eligible messages, including sub-agent results,
// for inbox/wait. The cursor confirms earlier results and replays unconfirmed
// results above it within this Turn. Rows stay ordered by inbox sequence.
func (s *Store) ClaimOwnerInboxForTurn(
	ctx context.Context,
	taskID, agentID, roundID, turnID string,
	after int64,
	limit int,
) ([]domain.AgentInboxItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	return s.claimLiveInbox(ctx, taskID, agentID, roundID, turnID, after, limit, true)
}

const markLiveInboxProcessedSQL = `
	UPDATE agent_inbox SET status='processed',processed_at=?
	WHERE delivered_turn_id=? AND delivered_turn_id<>'' AND status='delivered_in_turn'
	  AND source_kind NOT IN (` + liveInboxResultSources + `)`

func (s *Store) MarkLiveInboxProcessedForTurn(ctx context.Context, turnID string, processedAt time.Time) error {
	if turnID == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, markLiveInboxProcessedSQL, timeString(processedAt), turnID)
	return err
}

const requeueClaimedInboxForTurnSQL = `
	UPDATE agent_inbox ` + requeueLiveInboxFields + `
	WHERE delivered_turn_id=? AND delivered_turn_id<>'' AND (
		status='claimed_in_turn' OR (status='delivered_in_turn' AND source_kind IN (` + liveInboxResultSources + `))
	) RETURNING status`

// RequeueClaimedInboxForTurn returns unconfirmed live-injection claims and
// inbox/wait results to their original delivery queues when a Turn ends.
func (s *Store) RequeueClaimedInboxForTurn(ctx context.Context, turnID string) (int, error) {
	if turnID == "" {
		return 0, nil
	}
	return countLiveRequeues(s.db.QueryWriteContext(ctx, requeueClaimedInboxForTurnSQL, turnID))
}

// ClaimOwnerInboxForLiveInjection reserves messages until the backend acks the steer.
func (s *Store) ClaimOwnerInboxForLiveInjection(
	ctx context.Context,
	taskID, agentID, roundID, turnID string,
	limit int,
) ([]domain.AgentInboxItem, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	return s.claimLiveInbox(ctx, taskID, agentID, roundID, turnID, 0, limit, false)
}

// AckLiveInboxForTurn confirms (delivered) or rolls back (failed) live-injection
// claims. An already-confirmed or already-rolled-back item is accepted on a
// retry so the plugin's at-least-once acknowledgement is idempotent.
func (s *Store) AckLiveInboxForTurn(
	ctx context.Context,
	taskID, agentID, turnID string,
	ids []string,
	delivered bool,
	at time.Time,
) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	args := make([]any, 0, len(ids)+3)
	args = append(args, taskID, agentID, turnID)
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id,status,delivered_turn_id FROM agent_inbox
		WHERE task_id=? AND target_agent_id=? AND delivered_turn_id=?
		  AND id IN (`+placeholders(len(ids))+`)`,
		args...,
	)
	if err != nil {
		return 0, err
	}
	statusByID := map[string]string{}
	for rows.Next() {
		var id, status, deliveredTurnID string
		if err := rows.Scan(&id, &status, &deliveredTurnID); err != nil {
			rows.Close()
			return 0, err
		}
		statusByID[id] = status
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if len(statusByID) != len(ids) {
		return 0, fmt.Errorf("live inbox acknowledgement referenced an unknown delivery")
	}
	for _, id := range ids {
		status := statusByID[id]
		if delivered {
			switch status {
			case "claimed_in_turn":
			case "delivered_in_turn":
				continue // idempotent retry
			default:
				return 0, fmt.Errorf("live inbox item %s is not a pending delivery", id)
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE agent_inbox
				SET status='delivered_in_turn',delivered_at=?,steered_at=?
				WHERE id=? AND status='claimed_in_turn'`,
				timeString(at), timeString(at), id,
			); err != nil {
				return 0, err
			}
			continue
		}
		switch status {
		case "claimed_in_turn":
		case "pending":
			continue // idempotent retry
		default:
			return 0, fmt.Errorf("live inbox item %s is not a pending claim", id)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE agent_inbox
			SET status=CASE WHEN `+cancelledLiveNoteSQL+` OR `+orphanSteeringSQL+` THEN 'cancelled' ELSE 'pending' END,
			    processed_at=CASE WHEN `+cancelledLiveNoteSQL+` OR `+orphanSteeringSQL+` THEN ? ELSE processed_at END,
			    batch_id='',claimed_at='',delivered_turn_id='',delivered_at='',recovery_attempts=recovery_attempts+1
			WHERE id=? AND status='claimed_in_turn'`,
			timeString(at), id,
		); err != nil {
			return 0, err
		}
	}
	if delivered {
		if err := markChannelTopicLiveHuman(ctx, tx, turnID); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(ids), nil
}

const (
	// Pin the sparse partial index idx_agent_inbox_pending_task (WHERE status='pending')
	// so scheduler polls do not scan historical processed/cancelled inbox rows in
	// idx_agent_inbox_pending.
	pendingInboxAgentsSQL = `
		SELECT DISTINCT target_agent_id FROM agent_inbox INDEXED BY idx_agent_inbox_pending_task
		WHERE task_id=? AND status='pending'
		ORDER BY target_agent_id`
	allPendingAgentsSQL = `
		SELECT DISTINCT task_id,target_agent_id FROM agent_inbox INDEXED BY idx_agent_inbox_pending_task
		WHERE status='pending'
		ORDER BY task_id,target_agent_id`
)

func (s *Store) PendingInboxAgents(ctx context.Context, taskID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, pendingInboxAgentsSQL, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var agentID string
		if err := rows.Scan(&agentID); err != nil {
			return nil, err
		}
		result = append(result, agentID)
	}
	return result, rows.Err()
}

type PendingAgent struct {
	TaskID  string
	AgentID string
}

func (s *Store) AllPendingAgents(ctx context.Context) ([]PendingAgent, error) {
	rows, err := s.db.QueryContext(ctx, allPendingAgentsSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []PendingAgent
	for rows.Next() {
		var item PendingAgent
		if err := rows.Scan(&item.TaskID, &item.AgentID); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

const pendingTaskInboxSQL = `SELECT COUNT(*) FROM agent_inbox WHERE task_id=? AND status='pending'`

func (s *Store) PendingInboxCount(ctx context.Context, taskID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, pendingTaskInboxSQL, taskID).Scan(&count)
	return count, err
}

func (s *Store) SubAgentFanInState(ctx context.Context, roundID string) (active int, terminalUnrouted int, err error) {
	err = s.db.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(CASE WHEN turn.status IN ('queued','preparing','starting','running','waiting') THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE
				WHEN turn.status IN ('succeeded','failed','interrupted','blocked')
				 AND NOT EXISTS (
					SELECT 1 FROM agent_inbox inbox
					WHERE inbox.source_turn_id=turn.id
					  AND inbox.target_agent_id='main'
					  AND inbox.source_kind IN ('agent_result','agent_error')
				 )
				 AND NOT EXISTS (
					SELECT 1 FROM collaboration_members member
					JOIN collaboration_events event ON event.batch_id=member.batch_id AND event.child_turn_id=member.child_turn_id
					WHERE member.child_turn_id=turn.id AND member.child_turn_id<>''
				 )
				THEN 1 ELSE 0 END),0)
		FROM turns turn
		WHERE turn.round_id=? AND turn.agent_id<>'main'
		  AND turn.sequence=(
			SELECT MAX(latest.sequence) FROM turns latest
			WHERE latest.round_id=turn.round_id AND latest.agent_id=turn.agent_id
		  )`,
		roundID,
	).Scan(&active, &terminalUnrouted)
	return active, terminalUnrouted, err
}

// An idle Agent has no matching row. Walking idx_turns_agent backwards
// would visit its entire history to prove that, including inside the claim
// transaction. Walk only the partial index of active Turns across Rounds.
// The index is unique per Round, so keep sequence ordering for recovery.
const activeAgentTurns = ` FROM turns INDEXED BY idx_turns_one_active_agent
	WHERE task_id=? AND agent_id=? AND status IN ('queued','preparing','starting','running','waiting')`
const latestActiveAgentTurn = activeAgentTurns + ` ORDER BY sequence DESC LIMIT 1`
const hasActiveAgentTurn = `SELECT EXISTS(SELECT 1` + activeAgentTurns + `)`

func (s *Store) HasActiveTurnForAgent(ctx context.Context, taskID, agentID string) (bool, error) {
	conn, release, err := s.acquireReader(ctx, "active")
	if err != nil {
		return false, err
	}
	defer release()
	var active bool
	err = conn.QueryRowContext(ctx, hasActiveAgentTurn, taskID, agentID).Scan(&active)
	return active, err
}

func (s *Store) ActiveTurnForAgent(ctx context.Context, taskID, agentID string) (domain.Turn, error) {
	return scanTurn(s.db.QueryRowContext(ctx, `SELECT `+turnColumns+latestActiveAgentTurn, taskID, agentID))
}

// LatestTurnForScheduling reads only the generation and the input to the
// image follow-up anchor. The previous prompt can span many overflow pages.
func (s *Store) LatestTurnForScheduling(ctx context.Context, taskID, agentID string) (domain.Turn, error) {
	var turn domain.Turn
	err := s.db.QueryRowContext(ctx, `
		SELECT generation,status,result FROM turns
		WHERE task_id=? AND agent_id=? ORDER BY sequence DESC LIMIT 1`, taskID, agentID).
		Scan(&turn.Generation, &turn.Status, &turn.Result)
	return turn, err
}

func (s *Store) LatestTurnForAgent(ctx context.Context, taskID, agentID string) (domain.Turn, error) {
	return scanTurn(s.db.QueryRowContext(ctx, `
		SELECT `+turnColumns+` FROM turns
		WHERE task_id=? AND agent_id=?
		ORDER BY sequence DESC LIMIT 1`,
		taskID, agentID,
	))
}

// LatestSucceededTurnForAgent selects the last completed successful result
// for a settled Agent, including after failed or interrupted follow-ups.
func (s *Store) LatestSucceededTurnForAgent(ctx context.Context, taskID, agentID string) (domain.Turn, error) {
	return scanTurn(s.db.QueryRowContext(ctx, `
		SELECT `+turnColumns+` FROM turns
		WHERE task_id=? AND agent_id=? AND status='succeeded'
		AND NOT EXISTS (
			SELECT 1 FROM turns active
			WHERE active.task_id=? AND active.agent_id=?
			AND active.status IN ('queued','preparing','starting','running','waiting')
		)
		ORDER BY sequence DESC LIMIT 1`,
		taskID, agentID, taskID, agentID,
	))
}

// ClaimInboxAndCreateTurn claims the still-pending subset of items and creates
// the Turn that processes them. Items are re-read inside the claim transaction:
// one that the running Turn's live inbox (or the model-driven wait path)
// delivered after the caller took its PendingAgentInbox snapshot is skipped
// instead of failing the submit, while any other state change stays a
// conflict. render rebuilds the Turn from the items actually claimed, so a
// snapshot item that was already delivered is never repeated in the new Turn.
// An empty claim can mean live delivery, suppressed channel input, or a Task
// that is not ready for a Turn yet.
func (s *Store) ClaimInboxAndCreateTurn(
	ctx context.Context,
	turn domain.Turn,
	items []domain.AgentInboxItem,
	render func([]domain.AgentInboxItem) (domain.Turn, error),
) (domain.Turn, []domain.AgentInboxItem, error) {
	if len(items) == 0 || turn.InboxBatchID == "" {
		return domain.Turn{}, nil, fmt.Errorf("inbox batch is required")
	}
	begin := time.Now()
	tx, err := s.db.BeginTx(ctx, nil)
	RecordReadTime(ctx, "claim_begin", begin)
	if err != nil {
		return domain.Turn{}, nil, err
	}
	defer RecordReadTime(ctx, "claim_tx", time.Now())
	defer tx.Rollback()
	// Status is read after BEGIN IMMEDIATE acquired the write lock. A concurrent
	// CompleteTask/Cancel/Block therefore either commits before this check and
	// refuses the Turn, or waits for this claim and sees the new active Turn.
	var taskStatus string
	var interrupted bool
	if err := tx.QueryRowContext(ctx, `SELECT status,preparation_interrupted FROM tasks WHERE id=?`, turn.TaskID).Scan(&taskStatus, &interrupted); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Turn{}, nil, ErrTaskNotRunnable
		}
		return domain.Turn{}, nil, err
	}
	if domain.TaskStatus(taskStatus) == domain.TaskBlocked && interrupted {
		return domain.Turn{}, nil, nil
	}
	switch domain.TaskStatus(taskStatus) {
	case domain.TaskPreparing:
		// The input is durable. Preparation publishes the workspace before
		// activating the Task and draining pending agents. No Turn may use
		// the unfinished workspace, including a concurrent startup sweep.
		return domain.Turn{}, nil, nil
	case domain.TaskCompleted, domain.TaskCancelled, domain.TaskBlocked:
		return domain.Turn{}, nil, ErrTaskNotRunnable
	}
	var active bool
	if err := tx.QueryRowContext(ctx, hasActiveAgentTurn, turn.TaskID, turn.AgentID).Scan(&active); err != nil {
		return domain.Turn{}, nil, err
	}
	if active {
		return domain.Turn{}, nil, ErrActiveTurn
	}
	items, topic, err := prepareChannelTopicTurn(ctx, tx, items, turn)
	if err != nil {
		return domain.Turn{}, nil, err
	}
	if len(items) == 0 {
		return domain.Turn{}, nil, tx.Commit()
	}
	claimedAt := timeString(turn.QueuedAt)
	claimed := make([]domain.AgentInboxItem, 0, len(items))
	for _, item := range items {
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_inbox
			SET status='claimed',batch_id=?,claimed_at=?
			WHERE id=? AND task_id=? AND target_agent_id=? AND status='pending'`,
			turn.InboxBatchID, claimedAt, item.ID, turn.TaskID, turn.AgentID,
		)
		if err != nil {
			return domain.Turn{}, nil, err
		}
		count, _ := result.RowsAffected()
		if count == 1 {
			claimed = append(claimed, item)
			continue
		}
		delivered, err := inboxItemDeliveredByLiveInboxTx(ctx, tx, turn.TaskID, turn.AgentID, item.ID)
		if err != nil {
			return domain.Turn{}, nil, err
		}
		if !delivered {
			return domain.Turn{}, nil, fmt.Errorf("inbox item changed concurrently")
		}
	}
	if len(claimed) == 0 {
		// Valid items may already have been claimed live. Keep any stale
		// channel rows suppressed in this transaction.
		return domain.Turn{}, nil, tx.Commit()
	}
	if render != nil {
		turn, err = render(claimed)
		if err != nil {
			return domain.Turn{}, nil, err
		}
	}
	// An edit may have committed after the scheduler loaded the agent but
	// before this transaction claimed its next Turn.
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(
		(SELECT runtime_config_snapshot_id FROM task_agents WHERE task_id=? AND agent_id=?), ?)`,
		turn.TaskID, turn.AgentID, turn.RuntimeConfigSnapshotID).Scan(&turn.RuntimeConfigSnapshotID); err != nil {
		return domain.Turn{}, nil, err
	}
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(sequence),0)+1 FROM turns WHERE task_id=?`,
		turn.TaskID,
	).Scan(&turn.Sequence); err != nil {
		return domain.Turn{}, nil, err
	}
	if err := insertTurnTx(ctx, tx, turn); err != nil {
		return domain.Turn{}, nil, err
	}
	if topic.conversationID != "" {
		if err := insertChannelTopicTurn(ctx, tx, turn, topic); err != nil {
			return domain.Turn{}, nil, err
		}
	}
	for _, item := range claimed {
		if item.MessageID != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE messages SET turn_id=? WHERE id=?`, turn.ID, item.MessageID); err != nil {
				return domain.Turn{}, nil, err
			}
		}
		batchID := strings.TrimSpace(fmt.Sprint(item.Payload["collaboration_batch_id"]))
		if batchID == "" || batchID == "<nil>" {
			continue
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE collaboration_members
			SET child_turn_id=?,status=?,updated_at=?
			WHERE batch_id=? AND agent_id=? AND child_turn_id=''`,
			turn.ID, domain.CollaborationMemberRunning, claimedAt, batchID, turn.AgentID,
		)
		if err != nil {
			return domain.Turn{}, nil, err
		}
		linked, _ := result.RowsAffected()
		if linked != 1 {
			return domain.Turn{}, nil, fmt.Errorf("collaboration member %s/%s is missing or already linked", batchID, turn.AgentID)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE task_agents SET status='queued',updated_at=?
		WHERE task_id=? AND agent_id=?`,
		claimedAt, turn.TaskID, turn.AgentID,
	); err != nil {
		return domain.Turn{}, nil, err
	}
	return turn, claimed, tx.Commit()
}

// inboxItemDeliveredByLiveInboxTx reports whether an item that was pending in
// the caller's snapshot has since been delivered to a running Turn. Both the
// live-injection claim (claimed_in_turn -> delivered_in_turn) and the
// model-driven wait claim (delivered_in_turn) write delivered_turn_id; the
// scheduler's own claim does not. A missing row or any other state is not a
// delivery and must remain a conflict for the caller.
func inboxItemDeliveredByLiveInboxTx(
	ctx context.Context,
	tx *sql.Tx,
	taskID, agentID, id string,
) (bool, error) {
	var status, deliveredTurnID string
	err := tx.QueryRowContext(ctx, `
		SELECT status,delivered_turn_id FROM agent_inbox
		WHERE id=? AND task_id=? AND target_agent_id=?`,
		id, taskID, agentID,
	).Scan(&status, &deliveredTurnID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if deliveredTurnID == "" {
		return false, nil
	}
	switch status {
	case "claimed_in_turn", "delivered_in_turn", "processed":
		return true, nil
	}
	return false, nil
}

func (s *Store) MarkInboxBatchProcessed(ctx context.Context, batchID string, processedAt time.Time) error {
	if batchID == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE agent_inbox SET status='processed',processed_at=?
		WHERE batch_id=? AND status='claimed'`,
		timeString(processedAt), batchID,
	)
	return err
}

// ClaimedUserConversationItemIDs maps each inbox batch to the user
// conversation items that batch claimed. Owner and channel messages are
// written with an empty conversation_items.turn_id, so the batch plus the
// message content and creation time is the stable link for rows written by
// both the current and the previous store versions.
//
// The plan must start from the few inbox rows of the given batches and look
// each one up in idx_conversation_user_claims (task, round, created_at). Left
// to itself, SQLite without table statistics drives the join from
// idx_conversation_category because that index already yields item.sequence
// order, and then reads every chat item of the Task: seconds on a long-lived
// Task. CROSS JOIN fixes the inbox as the outer loop; the ORDER BY then sorts
// the handful of matches.
func (s *Store) ClaimedUserConversationItemIDs(ctx context.Context, taskID string, batchIDs []string) (map[string][]string, error) {
	result := map[string][]string{}
	if taskID == "" || len(batchIDs) == 0 {
		return result, nil
	}
	query := claimedUserConversationItemsQuery(len(batchIDs))
	args := make([]any, 0, len(batchIDs)+1)
	args = append(args, taskID)
	for _, batchID := range batchIDs {
		args = append(args, batchID)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]map[string]bool{}
	for rows.Next() {
		var batchID, itemID string
		if err := rows.Scan(&batchID, &itemID); err != nil {
			return nil, err
		}
		if seen[batchID] == nil {
			seen[batchID] = map[string]bool{}
		}
		if seen[batchID][itemID] {
			continue
		}
		seen[batchID][itemID] = true
		result[batchID] = append(result[batchID], itemID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// claimedUserConversationItemsQuery takes the Task ID followed by the batch IDs.
func claimedUserConversationItemsQuery(batches int) string {
	return `
		SELECT inbox.batch_id,item.id
		FROM agent_inbox inbox
		CROSS JOIN conversation_items item
		  ON item.task_id=inbox.task_id
		 AND item.round_id=inbox.round_id
		 AND item.category='chat'
		 AND item.kind='user_message'
		 AND item.summary=inbox.content
		 AND item.created_at=inbox.created_at
		WHERE inbox.task_id=? AND inbox.batch_id<>'' AND inbox.message_id<>''
		  AND inbox.batch_id IN (` + placeholders(batches) + `)
		ORDER BY item.sequence`
}

func (s *Store) CancelPendingInboxForRound(ctx context.Context, roundID string, cancelledAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE agent_inbox
		SET status='cancelled',processed_at=?
		WHERE round_id=? AND status IN ('pending','claimed','pending_collaboration')`,
		timeString(cancelledAt), roundID,
	)
	return err
}

// CancelPendingPetWakes drops ordinary automatic wakes on a billing pause.
// Pending Round notifications return to their source. Owner messages can
// still start an explicit Turn.
func (s *Store) CancelPendingPetWakes(ctx context.Context, taskID, agentID string, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Billing suspension is temporary. Return only undelivered status
	// notifications to their original receipt before cancelling the queue
	// entries. Never resurrect a claimed, delivered or explicitly cancelled
	// message, or overwrite a newer receipt.
	if taskID == domain.PetTaskID && agentID == "main" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE task_rounds SET pending_task_status=held.receipt
			FROM (SELECT json_extract(payload_json,'$.status_round_id') AS rid,
			     json_extract(payload_json,'$.status_receipt') AS receipt
			     FROM agent_inbox WHERE task_id=? AND target_agent_id=? AND source_kind=?
			     AND status='pending' AND json_extract(payload_json,'$.wake_kind')=?) AS held
			WHERE task_rounds.id=held.rid AND task_rounds.pending_task_status=''
			  AND held.receipt LIKE 'notify:%'`, taskID, agentID, domain.PetWakeSourceKind, domain.PetWakeTaskStatus); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE agent_inbox SET status='cancelled',processed_at=?
		WHERE task_id=? AND target_agent_id=? AND source_kind=? AND status='pending'`,
		timeString(at), taskID, agentID, domain.PetWakeSourceKind); err != nil {
		return err
	}
	return tx.Commit()
}

// LatestBackendTurnResult ignores interruptions, which do not clear a
// previous provider failure.
func (s *Store) LatestBackendTurnResult(ctx context.Context, taskID, agentID string) (domain.Turn, error) {
	var turn domain.Turn
	var finished string
	err := s.db.QueryRowContext(ctx, `
		SELECT status,error,waiting_reason,runtime_config_snapshot_id,backend_session_id,finished_at
		FROM turns WHERE task_id=? AND agent_id=? AND status IN ('succeeded','failed')
		ORDER BY sequence DESC LIMIT 1`, taskID, agentID).
		Scan(&turn.Status, &turn.Error, &turn.WaitingReason, &turn.RuntimeConfigSnapshotID, &turn.BackendSessionID, &finished)
	turn.FinishedAt = parseTime(finished)
	return turn, err
}

// RecentBackendTurnResults returns an Agent's latest finished backend results,
// newest first. Like LatestBackendTurnResult it ignores interruptions, and it
// loads only the fields needed to tell which runtime a Turn ran on and how it
// ended. The limit keeps the read bounded on a long-lived Task.
func (s *Store) RecentBackendTurnResults(ctx context.Context, taskID, agentID string, limit int) ([]domain.Turn, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id,status,error,runtime_config_snapshot_id,finished_at
		FROM turns WHERE task_id=? AND agent_id=? AND status IN ('succeeded','failed')
		ORDER BY sequence DESC LIMIT ?`, taskID, agentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.Turn
	for rows.Next() {
		var turn domain.Turn
		var finished string
		if err := rows.Scan(&turn.ID, &turn.Status, &turn.Error, &turn.RuntimeConfigSnapshotID, &finished); err != nil {
			return nil, err
		}
		turn.FinishedAt = parseTime(finished)
		result = append(result, turn)
	}
	return result, rows.Err()
}

// ExplicitOwnerMessageAfter checks direct Owner messages and authenticated
// Owner channel messages. Other participants and automatic wakes cannot reset
// a billing pause. Dropping the UTC suffix keeps fractional timestamps ordered.
func (s *Store) ExplicitOwnerMessageAfter(ctx context.Context, taskID, agentID string, at time.Time) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM agent_inbox
		WHERE task_id=? AND target_agent_id=? AND status<>'cancelled'
		  AND rtrim(created_at,'Z') > rtrim(?,'Z')
		  AND ((source_kind='owner_message' AND source_agent_id='owner'
		        AND json_type(payload_json,'$.channel_context') IS NULL)
		       OR (source_kind IN ('owner_message','channel_group_message')
		           AND json_extract(payload_json,'$.channel_context.actor.role')='owner')))`,
		taskID, agentID, timeString(at)).Scan(&exists)
	return exists, err
}
