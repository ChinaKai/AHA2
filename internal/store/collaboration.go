package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func (s *Store) CreateCollaborationBatch(ctx context.Context, batch domain.CollaborationBatch, members []domain.CollaborationMember) error {
	if strings.TrimSpace(batch.ID) == "" || strings.TrimSpace(batch.TaskID) == "" ||
		strings.TrimSpace(batch.RoundID) == "" || strings.TrimSpace(batch.ParentTurnID) == "" {
		return fmt.Errorf("collaboration batch identity is required")
	}
	if len(members) == 0 {
		return fmt.Errorf("collaboration batch requires members")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := insertCollaborationBatchTx(ctx, tx, batch, false); err != nil {
		return err
	}
	for _, member := range members {
		if err := insertCollaborationMemberTx(ctx, tx, batch.ID, member); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type PreparedCollaborationAssignment struct {
	Item                  domain.AgentInboxItem
	PreviousAssignmentSeq int64
}

// EnqueueCollaborationBatch commits the batch, accepted assignments and their
// members together. BEGIN IMMEDIATE serializes the preflight recheck and all
// writes, including against live result claims and other submissions.
func (s *Store) EnqueueCollaborationBatch(ctx context.Context, batch domain.CollaborationBatch, assignments []PreparedCollaborationAssignment) (accepted, duplicates []string, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	var parentActive bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM turns parent JOIN task_rounds round ON round.id=parent.round_id
			WHERE parent.id=? AND parent.task_id=? AND parent.agent_id='main' AND parent.round_id=?
			  AND parent.status IN ('starting','running','waiting') AND parent.backend_finished_at=''
			  AND round.status IN ('running','waiting')
		)`, batch.ParentTurnID, batch.TaskID, batch.RoundID).Scan(&parentActive); err != nil {
		return nil, nil, err
	}
	if !parentActive {
		return nil, nil, ErrRoundTerminal
	}
	for _, assignment := range assignments {
		item := assignment.Item
		sequence, blocked, err := agentAssignmentStateForTurn(ctx, tx, item.TaskID, item.TargetAgentID, item.SourceTurnID)
		if err != nil {
			return nil, nil, err
		}
		if blocked || sequence != assignment.PreviousAssignmentSeq {
			duplicates = append(duplicates, item.TargetAgentID)
			continue
		}
		if len(accepted) == 0 {
			if err := insertCollaborationBatchTx(ctx, tx, batch, true); err != nil {
				return nil, nil, err
			}
		}
		inserted, err := enqueueAgentRouteTx(ctx, tx, item)
		if err != nil {
			return nil, nil, err
		}
		if !inserted {
			return nil, nil, fmt.Errorf("collaboration assignment %s was not inserted", item.ID)
		}
		if err := insertCollaborationMemberTx(ctx, tx, batch.ID, domain.CollaborationMember{
			AgentID: item.TargetAgentID, Required: true, CreatedAt: item.CreatedAt, UpdatedAt: item.CreatedAt,
		}); err != nil {
			return nil, nil, err
		}
		accepted = append(accepted, item.TargetAgentID)
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return accepted, duplicates, nil
}

func insertCollaborationBatchTx(ctx context.Context, tx *sql.Tx, batch domain.CollaborationBatch, liveResults bool) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO collaboration_batches(
			id,task_id,round_id,parent_turn_id,integration_instructions,
			status,delivered_cursor,created_at,updated_at,consumed_at,live_result_delivery
		) VALUES(?,?,?,?,?,?,?,?,?,'',?)`,
		batch.ID, batch.TaskID, batch.RoundID, batch.ParentTurnID, batch.IntegrationInstructions,
		domain.CollaborationBatchPending, batch.DeliveredCursor,
		timeString(batch.CreatedAt), timeString(batch.UpdatedAt), boolInt(liveResults),
	)
	return err
}

func insertCollaborationMemberTx(ctx context.Context, tx *sql.Tx, batchID string, member domain.CollaborationMember) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO collaboration_members(
			batch_id,agent_id,required,child_turn_id,status,created_at,updated_at
		) VALUES(?,?,?,?,?,?,?)`,
		batchID, member.AgentID, boolInt(member.Required), member.ChildTurnID,
		domain.CollaborationMemberQueued, timeString(member.CreatedAt), timeString(member.UpdatedAt),
	)
	return err
}

func (s *Store) CollaborationBatch(ctx context.Context, id string) (domain.CollaborationBatch, error) {
	var item domain.CollaborationBatch
	var createdAt, updatedAt, consumedAt string
	err := s.db.QueryRowContext(ctx, `
		SELECT id,task_id,round_id,parent_turn_id,integration_instructions,status,
		       delivered_cursor,created_at,updated_at,consumed_at
		FROM collaboration_batches WHERE id=?`, id).Scan(
		&item.ID, &item.TaskID, &item.RoundID, &item.ParentTurnID,
		&item.IntegrationInstructions, &item.Status, &item.DeliveredCursor,
		&createdAt, &updatedAt, &consumedAt,
	)
	item.CreatedAt = parseTime(createdAt)
	item.UpdatedAt = parseTime(updatedAt)
	item.ConsumedAt = parseTime(consumedAt)
	return item, err
}

func (s *Store) CollaborationMembers(ctx context.Context, batchID string) ([]domain.CollaborationMember, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT batch_id,agent_id,required,child_turn_id,status,created_at,updated_at
		FROM collaboration_members WHERE batch_id=? ORDER BY agent_id`,
		batchID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.CollaborationMember
	for rows.Next() {
		var item domain.CollaborationMember
		var required int
		var createdAt, updatedAt string
		if err := rows.Scan(
			&item.BatchID, &item.AgentID, &required, &item.ChildTurnID,
			&item.Status, &createdAt, &updatedAt,
		); err != nil {
			return nil, err
		}
		item.Required = required != 0
		item.CreatedAt = parseTime(createdAt)
		item.UpdatedAt = parseTime(updatedAt)
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) LinkCollaborationMemberTurn(ctx context.Context, batchID, agentID, childTurnID string, updatedAt time.Time) error {
	if batchID == "" || agentID == "" || childTurnID == "" {
		return nil
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE collaboration_members
		SET child_turn_id=?,status=?,updated_at=?
		WHERE batch_id=? AND agent_id=? AND child_turn_id=''`,
		childTurnID, domain.CollaborationMemberRunning, timeString(updatedAt),
		batchID, agentID,
	)
	if err != nil {
		return err
	}
	affected, _ := result.RowsAffected()
	if affected != 1 {
		return fmt.Errorf("collaboration member %s/%s is missing or already linked", batchID, agentID)
	}
	return nil
}

// CollaborationAssignmentRecovery records how one pending assignment Inbox
// item was reconciled when its collaboration member was already linked to a
// child Turn. Restart recovery requeues claimed Inbox items indiscriminately,
// but a collaboration member link still owns the assignment that created it.
type CollaborationAssignmentRecovery struct {
	InboxID     string
	BatchID     string
	AgentID     string
	ChildTurnID string
	ChildStatus string
	Action      string
	Reason      string
}

const (
	// The batch's fallback owns delivery after the parent Turn ends. Keeping
	// these rows out of the normal pending queue prevents a second Main Turn
	// from being scheduled for the same result.
	inboxPendingCollaboration = "pending_collaboration"

	// CollaborationRecoveryReusedActive keeps the assignment with the child
	// Turn that is still active and closes the duplicate pending Inbox item.
	CollaborationRecoveryReusedActive = "reused_active"
	// CollaborationRecoveryReclaimedTerminal closes an assignment whose child
	// Turn already reached a terminal state and can no longer produce a result.
	CollaborationRecoveryReclaimedTerminal = "reclaimed_terminal"
	// CollaborationRecoveryUnresolved leaves the Inbox item pending because the
	// linked member or child Turn cannot be read.
	CollaborationRecoveryUnresolved = "unresolved"
	// CollaborationRecoveryEventBackfilled records a terminal child Turn that
	// had no collaboration event, typically because the service restarted
	// between claim processing and result routing.
	CollaborationRecoveryEventBackfilled = "event_backfilled"
)

// CollaborationBatchRecovery reports a member whose terminal child Turn had no
// collaboration event and was backfilled during recovery.
type CollaborationBatchRecovery struct {
	BatchID     string
	AgentID     string
	ChildTurnID string
	ChildStatus string
	Action      string
	Reason      string
}

func collaborationTurnActive(status domain.TurnStatus) bool {
	switch status {
	case domain.TurnQueued, domain.TurnPreparing, domain.TurnStarting, domain.TurnRunning, domain.TurnWaiting:
		return true
	}
	return false
}

func collaborationMemberStatusForTurn(status domain.TurnStatus) string {
	switch status {
	case domain.TurnSucceeded:
		return domain.CollaborationMemberSucceeded
	case domain.TurnInterrupted:
		return domain.CollaborationMemberInterrupted
	case domain.TurnBlocked:
		return domain.CollaborationMemberBlocked
	default:
		return domain.CollaborationMemberFailed
	}
}

func updateCollaborationBatchStatusTx(ctx context.Context, tx *sql.Tx, batchID string, now time.Time) error {
	var pending int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM collaboration_members member
		WHERE member.batch_id=? AND (
			member.status IN ('queued','running')
			OR NOT EXISTS (
				SELECT 1 FROM collaboration_events event
				WHERE event.batch_id=member.batch_id AND event.child_turn_id=member.child_turn_id
			)
		)`,
		batchID,
	).Scan(&pending); err != nil {
		return err
	}
	batchStatus := domain.CollaborationBatchPending
	if pending == 0 {
		batchStatus = domain.CollaborationBatchComplete
	}
	// Fallback and consumed are delivery states, not progress states: a
	// recovery scan that runs after finalize must not reopen them.
	_, err := tx.ExecContext(ctx, `
		UPDATE collaboration_batches SET status=?,updated_at=?
		WHERE id=? AND status NOT IN (?,?)`,
		batchStatus, timeString(now), batchID,
		domain.CollaborationBatchConsumed, domain.CollaborationBatchFallback,
	)
	return err
}

// recordRecoveredCollaborationResultTx records the result of a terminal child
// Turn whose result routing never ran, using the same event and conversation
// shape as RecordCollaborationResult so the Web timeline stays consistent. It
// is idempotent: an existing event suppresses the conversation insert too.
func recordRecoveredCollaborationResultTx(
	ctx context.Context,
	tx *sql.Tx,
	turn domain.Turn,
	batchID string,
	historyOnly bool,
	now time.Time,
) (bool, error) {
	content := strings.TrimSpace(turn.Result)
	if turn.Status != domain.TurnSucceeded {
		content = strings.TrimSpace(turn.Error)
		if content == "" {
			content = fmt.Sprintf("%s ended with status %s", turn.AgentID, turn.Status)
		}
	}
	content = fmt.Sprintf("%s [%s, attempt %d]\n%s", turn.AgentID, turn.Status, turn.Attempt, content)
	content, err := undeliveredSteeringNote(ctx, tx, turn, content)
	if err != nil {
		return false, err
	}
	return recordCollaborationResultTx(ctx, tx, turn, batchID, string(turn.Status), content, true, historyOnly, now)
}

func recordCollaborationResultTx(
	ctx context.Context, tx *sql.Tx, turn domain.Turn, batchID, status, content string, recovered, historyOnly bool, now time.Time,
) (bool, error) {
	result, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO collaboration_events(
			id,batch_id,child_turn_id,agent_id,status,content,created_at
		) VALUES(?,?,?,?,?,?,?)`,
		"collaboration_event_"+turn.ID, batchID, turn.ID, turn.AgentID,
		status, content, timeString(now),
	)
	if err != nil {
		return false, err
	}
	inserted, _ := result.RowsAffected()
	if inserted != 1 || turn.TaskID == "" || turn.RoundID == "" {
		return inserted == 1, nil
	}
	var parentTurnID string
	var roundOpen bool
	if err := tx.QueryRowContext(ctx, `
		SELECT batch.parent_turn_id, COALESCE(round.status IN ('running','waiting'),0)
		FROM collaboration_batches batch LEFT JOIN task_rounds round ON round.id=batch.round_id WHERE batch.id=?`, batchID).
		Scan(&parentTurnID, &roundOpen); err != nil {
		return false, err
	}
	category, kind, sourceKind := "update", "collaboration_result_routed", "agent_result"
	if status != string(domain.TurnSucceeded) {
		category, kind, sourceKind = "error", "collaboration_error_routed", "agent_error"
	}
	payload := map[string]any{
		"batch_id": batchID, "parent_turn_id": parentTurnID, "child_turn_id": turn.ID,
		"agent_id": turn.AgentID, "status": status, "attempt": turn.Attempt,
		"result": turn.Result, "error": turn.Error,
	}
	if recovered {
		payload["recovered_after_restart"] = true
	}
	streamAgentID := "main"
	if historyOnly {
		streamAgentID = turn.AgentID
	} else if roundOpen {
		parent, err := readLiveInboxTurn(ctx, tx, turn.TaskID, "main", parentTurnID)
		if err != nil {
			return false, err
		}
		if parent.deferReason() == "" || parent.state() == "waiting" {
			if _, err := insertAgentRouteInboxTx(ctx, tx, domain.AgentInboxItem{
				ID: domain.NewID("inbox"), TaskID: turn.TaskID, RoundID: turn.RoundID,
				TargetAgentID: "main", SourceAgentID: turn.AgentID, SourceKind: sourceKind,
				SourceTurnID: turn.ID, Content: content, Payload: payload, Status: inboxPendingCollaboration, CreatedAt: now,
			}); err != nil {
				return false, err
			}
		}
	}
	conversationID := domain.CollaborationResultConversationID(turn.ID)
	var existing int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM conversation_items WHERE id=?`, conversationID,
	).Scan(&existing); err != nil {
		return false, err
	}
	if existing == 0 {
		if _, err := insertConversationItem(ctx, tx, domain.ConversationItem{
			ID:     conversationID,
			TaskID: turn.TaskID, RoundID: turn.RoundID, TurnID: turn.ID,
			AgentID: turn.AgentID, StreamAgentID: streamAgentID, FromAgentID: turn.AgentID, ToAgentID: streamAgentID,
			RouteKind: "collaboration_result", Category: category, Kind: kind, Summary: content,
			Payload:   payload,
			CreatedAt: now,
		}); err != nil {
			return false, err
		}
	}
	return true, nil
}

type collaborationRecoveryBatch struct {
	id                  string
	status              string
	superseded          bool
	roundOpen           bool
	outstandingDelivery bool
	archiveFailures     bool
}

const outstandingFallbackWake = `EXISTS (
	SELECT 1 FROM agent_inbox wake
	WHERE wake.task_id=batch.task_id AND wake.round_id=batch.round_id
	  AND wake.target_agent_id='main' AND wake.source_kind='collaboration_fallback'
	  AND wake.source_turn_id=batch.parent_turn_id AND wake.status IN ('pending','claimed')
)`

const collaborationResultInboxForBatch = `inbox.task_id=batch.task_id AND inbox.target_agent_id='main'
	AND inbox.source_kind IN (` + liveInboxResultSources + `)
	AND (json_extract(inbox.payload_json,'$.batch_id')=batch.id OR EXISTS (
		SELECT 1 FROM collaboration_members member
		WHERE member.batch_id=batch.id AND member.child_turn_id<>'' AND member.child_turn_id=inbox.source_turn_id
	))`

const outstandingCollaborationResult = `EXISTS (
	SELECT 1 FROM collaboration_events event` + collaborationResultInboxJoin + `
	WHERE event.batch_id=batch.id AND event.sequence>batch.delivered_cursor AND inbox.id IS NULL
) OR EXISTS (
	SELECT 1 FROM agent_inbox inbox WHERE ` + collaborationResultInboxForBatch + `
	  AND inbox.status IN ('pending','claimed','pending_collaboration','claimed_in_turn','delivered_in_turn')
)`

// A fallback wake continues its dispatching Main's work. The inbox identifies
// it even when another item in the same claim set ParentTurnID. After a
// restart, a requeued wake no longer carries the former Turn's batch ID, so
// its pending delivery must also keep the collaboration recoverable.
const collaborationRecoveryBatchQuery = `
	SELECT batch.id,batch.status,CASE WHEN batch.status='fallback' THEN (
		round.id IS NULL OR round.status NOT IN ('running','waiting')
		OR (batch.live_result_delivery=0 AND NOT ` + outstandingFallbackWake + ` AND (
			parent.id IS NULL OR parent.status='interrupted' OR EXISTS (
				SELECT 1 FROM turns later
				WHERE later.task_id=parent.task_id AND later.agent_id='main' AND later.sequence>parent.sequence
				  AND later.parent_turn_id<>parent.id
				  AND NOT EXISTS (
					SELECT 1 FROM agent_inbox wake
					WHERE wake.task_id=later.task_id AND wake.target_agent_id='main'
					  AND wake.batch_id=later.inbox_batch_id AND wake.batch_id<>''
					  AND wake.source_kind='collaboration_fallback'
				  )
			)
		))
	) ELSE 0 END, COALESCE(round.status IN ('running','waiting'),0),
	(` + outstandingFallbackWake + ` OR ` + outstandingCollaborationResult + `)
	FROM collaboration_batches batch
	LEFT JOIN turns parent ON parent.id=batch.parent_turn_id
	LEFT JOIN task_rounds round ON round.id=batch.round_id`

// An idle Round can archive missing failures once the fallback has no work
// left to deliver. A fresh interruption still needs normal fallback delivery.
func prepareFallbackRecoveryTx(ctx context.Context, tx *sql.Tx, batch *collaborationRecoveryBatch) error {
	if batch.status != domain.CollaborationBatchFallback || batch.superseded || batch.outstandingDelivery {
		return nil
	}
	return tx.QueryRowContext(ctx, `
		SELECT COALESCE(parent.status IN ('succeeded','failed','interrupted','blocked'),0) AND NOT EXISTS (
				SELECT 1 FROM turns active WHERE active.round_id=batch.round_id
				  AND active.status IN ('queued','preparing','starting','running','waiting')
		) AND NOT EXISTS (
			SELECT 1 FROM collaboration_members member LEFT JOIN turns child ON child.id=member.child_turn_id
			WHERE member.batch_id=batch.id AND (
				child.id IS NULL OR child.status NOT IN ('succeeded','failed','interrupted','blocked') OR (
					child.status IN ('succeeded','interrupted') AND NOT EXISTS (
						SELECT 1 FROM collaboration_events event
						WHERE event.batch_id=batch.id AND event.child_turn_id=child.id
					)
				)
			)
		) FROM collaboration_batches batch LEFT JOIN turns parent ON parent.id=batch.parent_turn_id
		WHERE batch.id=?`, batch.id).Scan(&batch.archiveFailures)
}

func reconcileTerminalCollaborationMemberTx(
	ctx context.Context, tx *sql.Tx, batch collaborationRecoveryBatch, turn domain.Turn, now time.Time,
) (inserted, changed bool, err error) {
	if batch.status == domain.CollaborationBatchConsumed {
		return false, false, nil
	}
	status := collaborationMemberStatusForTurn(turn.Status)
	result, err := tx.ExecContext(ctx, `
		UPDATE collaboration_members SET status=?,updated_at=?
		WHERE batch_id=? AND agent_id=? AND child_turn_id=? AND status<>?`,
		status, timeString(now), batch.id, turn.AgentID, turn.ID, status,
	)
	if err != nil {
		return false, false, err
	}
	updated, _ := result.RowsAffected()
	if batch.superseded && !batch.roundOpen {
		return false, updated != 0, nil
	}
	inserted, err = recordRecoveredCollaborationResultTx(ctx, tx, turn, batch.id, batch.superseded || batch.archiveFailures, now)
	return inserted, inserted || updated != 0, err
}

const retireSupersededCollaborationInboxSQL = `
	UPDATE agent_inbox AS inbox SET status='processed',processed_at=?
	WHERE inbox.task_id=(SELECT task_id FROM collaboration_batches WHERE id=?)
	  AND inbox.target_agent_id='main' AND inbox.status='pending_collaboration'
	  AND EXISTS (
		SELECT 1 FROM collaboration_batches batch WHERE batch.id=? AND ` + collaborationResultInboxForBatch + `
	)`

func finishRecoveredFallbackTx(ctx context.Context, tx *sql.Tx, batch collaborationRecoveryBatch, now time.Time) error {
	at := timeString(now)
	if batch.superseded {
		// Retire the old result's delivery even if recovery found an Inbox row
		// without an event. Keep both existing rows and backfilled history.
		if _, err := tx.ExecContext(ctx, retireSupersededCollaborationInboxSQL, at, batch.id, batch.id); err != nil {
			return err
		}
	}
	if batch.superseded || batch.archiveFailures {
		// Superseded events are historical. For other batches the preparation
		// check guarantees that only backfilled history remains to acknowledge.
		if _, err := tx.ExecContext(ctx, `
			UPDATE collaboration_batches SET delivered_cursor=MAX(delivered_cursor,COALESCE(
				(SELECT MAX(sequence) FROM collaboration_events WHERE batch_id=?),0))
			WHERE id=? AND status='fallback' AND delivered_cursor<COALESCE(
				(SELECT MAX(sequence) FROM collaboration_events WHERE batch_id=?),0)`,
			batch.id, batch.id, batch.id); err != nil {
			return err
		}
	}
	// The cursor advances when a wake is enqueued, before Main has processed
	// it. Keep the batch open if the wake still needs to run.
	_, err := tx.ExecContext(ctx, `
		UPDATE collaboration_batches AS batch SET status='consumed',consumed_at=?,updated_at=?
		WHERE id=? AND status='fallback' AND (? OR NOT `+outstandingFallbackWake+`)
		AND NOT (`+outstandingCollaborationResult+`) AND NOT EXISTS (
			SELECT 1 FROM collaboration_members member LEFT JOIN turns child ON child.id=member.child_turn_id
			WHERE member.batch_id=batch.id AND (
			  child.id IS NULL OR child.status NOT IN ('succeeded','failed','interrupted','blocked')
			  OR member.status IN ('queued','running') OR (NOT ? AND NOT EXISTS (
				SELECT 1 FROM collaboration_events event
				WHERE event.batch_id=batch.id AND event.child_turn_id=member.child_turn_id
			  )))
		)`, at, at, batch.id, !batch.roundOpen, !batch.roundOpen)
	return err
}

// ReconcileInterruptedCollaboration backfills results for members whose child
// Turn is terminal but has no collaboration event. This covers restarts between
// Inbox processing and routeAgentOutcome, and historical repairs that changed
// only member and batch rows. A fallback whose Main was superseded still
// needs to settle its members, even though its results no longer need delivery.
func (s *Store) ReconcileInterruptedCollaboration(
	ctx context.Context,
	now time.Time,
) ([]CollaborationBatchRecovery, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, collaborationRecoveryBatchQuery+
		` WHERE batch.status<>? ORDER BY batch.created_at,batch.id`, domain.CollaborationBatchConsumed)
	if err != nil {
		return nil, err
	}
	var batches []collaborationRecoveryBatch
	for rows.Next() {
		var batch collaborationRecoveryBatch
		if err := rows.Scan(&batch.id, &batch.status, &batch.superseded, &batch.roundOpen, &batch.outstandingDelivery); err != nil {
			rows.Close()
			return nil, err
		}
		batches = append(batches, batch)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	type linkedMember struct {
		agentID     string
		childTurnID string
	}
	var recoveries []CollaborationBatchRecovery
	for _, batch := range batches {
		if err := prepareFallbackRecoveryTx(ctx, tx, &batch); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT agent_id,child_turn_id FROM collaboration_members
			WHERE batch_id=? AND child_turn_id<>'' ORDER BY agent_id`,
			batch.id,
		)
		if err != nil {
			return nil, err
		}
		var members []linkedMember
		for rows.Next() {
			var member linkedMember
			if err := rows.Scan(&member.agentID, &member.childTurnID); err != nil {
				rows.Close()
				return nil, err
			}
			members = append(members, member)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		memberChanged := false
		for _, member := range members {
			turn, err := scanTurn(tx.QueryRowContext(ctx,
				`SELECT `+turnColumns+` FROM turns WHERE id=?`, member.childTurnID,
			))
			if err != nil {
				if err == sql.ErrNoRows {
					recoveries = append(recoveries, CollaborationBatchRecovery{
						BatchID: batch.id, AgentID: member.agentID, ChildTurnID: member.childTurnID,
						Action: CollaborationRecoveryUnresolved,
						Reason: "linked child turn is missing",
					})
					continue
				}
				return nil, err
			}
			if !turn.Status.Terminal() {
				continue
			}
			inserted, changed, err := reconcileTerminalCollaborationMemberTx(ctx, tx, batch, turn, now)
			if err != nil {
				return nil, err
			}
			memberChanged = memberChanged || changed
			if !inserted {
				continue
			}
			recoveries = append(recoveries, CollaborationBatchRecovery{
				BatchID: batch.id, AgentID: member.agentID, ChildTurnID: turn.ID,
				ChildStatus: string(turn.Status),
				Action:      CollaborationRecoveryEventBackfilled,
			})
		}
		if batch.status == domain.CollaborationBatchFallback {
			if err := finishRecoveredFallbackTx(ctx, tx, batch, now); err != nil {
				return nil, err
			}
		} else if memberChanged {
			if err := updateCollaborationBatchStatusTx(ctx, tx, batch.id, now); err != nil {
				return nil, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return recoveries, nil
}

// CollaborationBatchesForRoundWithTerminalParent returns unconsumed batches of
// a Round whose parent Turn has already ended. A resumed main Turn is often not
// the batch's parent, so finalize needs Round scope to close old batches.
func (s *Store) CollaborationBatchesForRoundWithTerminalParent(ctx context.Context, roundID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT batch.id
		FROM collaboration_batches batch
		JOIN turns parent ON parent.id=batch.parent_turn_id
		WHERE batch.round_id=? AND batch.status<>?
		  AND parent.status IN (?,?,?,?)
		ORDER BY batch.created_at,batch.id`,
		roundID, domain.CollaborationBatchConsumed,
		domain.TurnSucceeded, domain.TurnFailed, domain.TurnInterrupted, domain.TurnBlocked,
	)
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

// ReconcilePendingCollaborationAssignments inspects pending assignment Inbox
// items for one Agent. When the collaboration member is already linked to a
// child Turn, a new Turn must not be created for that item: the member link is
// authoritative, and the original claim was only requeued because the service
// restarted. An active child Turn keeps its assignment; a terminal child Turn
// is reclaimed so the batch can finish instead of failing service startup.
func (s *Store) ReconcilePendingCollaborationAssignments(
	ctx context.Context,
	taskID, agentID string,
	now time.Time,
) ([]CollaborationAssignmentRecovery, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `
		SELECT id,payload_json FROM agent_inbox
		WHERE task_id=? AND target_agent_id=? AND status='pending' AND source_kind='assignment'
		ORDER BY sequence`,
		taskID, agentID,
	)
	if err != nil {
		return nil, err
	}
	type pendingAssignment struct {
		id      string
		payload map[string]any
	}
	var pending []pendingAssignment
	for rows.Next() {
		var id, payload string
		if err := rows.Scan(&id, &payload); err != nil {
			rows.Close()
			return nil, err
		}
		pending = append(pending, pendingAssignment{id: id, payload: decodeJSON(payload, map[string]any{})})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	recordedAt := timeString(now)
	var recoveries []CollaborationAssignmentRecovery
	for _, item := range pending {
		batchID := strings.TrimSpace(fmt.Sprint(item.payload["collaboration_batch_id"]))
		if batchID == "" || batchID == "<nil>" {
			continue
		}
		var childTurnID string
		if err := tx.QueryRowContext(ctx, `
			SELECT child_turn_id FROM collaboration_members WHERE batch_id=? AND agent_id=?`,
			batchID, agentID,
		).Scan(&childTurnID); err != nil {
			if err == sql.ErrNoRows {
				recoveries = append(recoveries, CollaborationAssignmentRecovery{
					InboxID: item.id, BatchID: batchID, AgentID: agentID,
					Action: CollaborationRecoveryUnresolved,
					Reason: "collaboration member is missing",
				})
				continue
			}
			return nil, err
		}
		childTurnID = strings.TrimSpace(childTurnID)
		if childTurnID == "" {
			// Normal path: the member is not linked yet, so a Turn may be created.
			continue
		}
		turn, err := scanTurn(tx.QueryRowContext(ctx, `SELECT `+turnColumns+` FROM turns WHERE id=?`, childTurnID))
		if err != nil {
			if err == sql.ErrNoRows {
				recoveries = append(recoveries, CollaborationAssignmentRecovery{
					InboxID: item.id, BatchID: batchID, AgentID: agentID,
					ChildTurnID: childTurnID,
					Action:      CollaborationRecoveryUnresolved,
					Reason:      "linked child turn is missing",
				})
				continue
			}
			return nil, err
		}
		status := turn.Status
		switch {
		case status.Terminal():
			var batch collaborationRecoveryBatch
			if err := tx.QueryRowContext(ctx, collaborationRecoveryBatchQuery+` WHERE batch.id=?`, batchID).
				Scan(&batch.id, &batch.status, &batch.superseded, &batch.roundOpen, &batch.outstandingDelivery); err != nil {
				return nil, err
			}
			if err := prepareFallbackRecoveryTx(ctx, tx, &batch); err != nil {
				return nil, err
			}
			_, changed, err := reconcileTerminalCollaborationMemberTx(ctx, tx, batch, turn, now)
			if err != nil {
				return nil, err
			}
			if batch.status == domain.CollaborationBatchFallback {
				if err := finishRecoveredFallbackTx(ctx, tx, batch, now); err != nil {
					return nil, err
				}
			} else if changed {
				if err := updateCollaborationBatchStatusTx(ctx, tx, batchID, now); err != nil {
					return nil, err
				}
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE agent_inbox SET status='processed',processed_at=?
				WHERE id=? AND status='pending'`,
				recordedAt, item.id,
			); err != nil {
				return nil, err
			}
			recoveries = append(recoveries, CollaborationAssignmentRecovery{
				InboxID: item.id, BatchID: batchID, AgentID: agentID,
				ChildTurnID: childTurnID, ChildStatus: string(status),
				Action: CollaborationRecoveryReclaimedTerminal,
			})
		case collaborationTurnActive(status):
			if _, err := tx.ExecContext(ctx, `
				UPDATE agent_inbox SET status='processed',processed_at=?
				WHERE id=? AND status='pending'`,
				recordedAt, item.id,
			); err != nil {
				return nil, err
			}
			recoveries = append(recoveries, CollaborationAssignmentRecovery{
				InboxID: item.id, BatchID: batchID, AgentID: agentID,
				ChildTurnID: childTurnID, ChildStatus: string(status),
				Action: CollaborationRecoveryReusedActive,
			})
		default:
			recoveries = append(recoveries, CollaborationAssignmentRecovery{
				InboxID: item.id, BatchID: batchID, AgentID: agentID,
				ChildTurnID: childTurnID, ChildStatus: string(status),
				Action: CollaborationRecoveryUnresolved,
				Reason: "child turn status is unknown",
			})
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return recoveries, nil
}

func (s *Store) RecordCollaborationResult(ctx context.Context, turn domain.Turn, status, content string) (string, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	var batchID, agentID string
	if err := tx.QueryRowContext(ctx, `
		SELECT batch_id,agent_id FROM collaboration_members WHERE child_turn_id=?`,
		turn.ID,
	).Scan(&batchID, &agentID); err != nil {
		if err == sql.ErrNoRows {
			return "", false, nil
		}
		return "", false, err
	}
	now := time.Now().UTC()
	inserted, err := recordCollaborationResultTx(ctx, tx, turn, batchID, status, content, false, false, now)
	if err != nil {
		return batchID, false, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE collaboration_members SET status=?,updated_at=?
		WHERE batch_id=? AND agent_id=?`,
		status, timeString(now), batchID, agentID,
	); err != nil {
		return "", false, err
	}
	if err := updateCollaborationBatchStatusTx(ctx, tx, batchID, now); err != nil {
		return "", false, err
	}
	if err := tx.Commit(); err != nil {
		return "", false, err
	}
	return batchID, inserted, nil
}

type collaborationResultSelection int

const (
	allCollaborationResults collaborationResultSelection = iota
	unreadCollaborationResults
	collaborationWaitResults
)

func (s *Store) CollaborationProgress(ctx context.Context, batchID string, after int64) (domain.CollaborationProgress, error) {
	return s.readCollaborationProgress(ctx, batchID, after, allCollaborationResults)
}

func (s *Store) UnreadCollaborationProgress(ctx context.Context, batchID string) (domain.CollaborationProgress, error) {
	return s.readCollaborationProgress(ctx, batchID, 0, unreadCollaborationResults)
}

func (s *Store) readCollaborationProgress(ctx context.Context, batchID string, after int64, selection collaborationResultSelection) (domain.CollaborationProgress, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return domain.CollaborationProgress{}, err
	}
	defer tx.Rollback()
	progress, err := collaborationProgressTx(ctx, tx, batchID, after, selection)
	if err != nil {
		return domain.CollaborationProgress{}, err
	}
	return progress, tx.Commit()
}

// ClaimCollaborationProgress reads and acknowledges collaboration results
// under the same write lock used by inbox_wait. It preserves a caller's batch
// cursor, while results already delivered through the live inbox are omitted.
func (s *Store) ClaimCollaborationProgress(ctx context.Context, batch domain.CollaborationBatch, turnID string, after int64, now time.Time) (domain.CollaborationProgress, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.CollaborationProgress{}, err
	}
	defer tx.Rollback()
	turn, err := readLiveInboxTurn(ctx, tx, batch.TaskID, "main", turnID)
	if err != nil {
		return domain.CollaborationProgress{}, err
	}
	if turn.deferReason() != "" || turn.roundID != batch.RoundID {
		return domain.CollaborationProgress{}, ErrActiveTurn
	}
	progress, err := collaborationProgressTx(ctx, tx, batch.ID, after, collaborationWaitResults)
	if err != nil {
		return domain.CollaborationProgress{}, err
	}
	if len(progress.Results) > 0 {
		if err := markCollaborationResultRowsProcessedTx(ctx, tx, batch.ID, after, progress.NextCursor, now); err != nil {
			return domain.CollaborationProgress{}, err
		}
		if err := advanceCollaborationCursorTx(ctx, tx, batch.ID, progress.NextCursor, now); err != nil {
			return domain.CollaborationProgress{}, err
		}
		progress.DeliveredCursor = max(progress.DeliveredCursor, progress.NextCursor)
	}
	return progress, tx.Commit()
}

func collaborationProgressTx(ctx context.Context, tx *sql.Tx, batchID string, after int64, selection collaborationResultSelection) (domain.CollaborationProgress, error) {
	var batch domain.CollaborationBatch
	var createdAt, updatedAt, consumedAt string
	if err := tx.QueryRowContext(ctx, `
		SELECT id,task_id,round_id,parent_turn_id,integration_instructions,status,
		       delivered_cursor,created_at,updated_at,consumed_at
		FROM collaboration_batches WHERE id=?`, batchID).Scan(
		&batch.ID, &batch.TaskID, &batch.RoundID, &batch.ParentTurnID,
		&batch.IntegrationInstructions, &batch.Status, &batch.DeliveredCursor,
		&createdAt, &updatedAt, &consumedAt,
	); err != nil {
		return domain.CollaborationProgress{}, err
	}
	batch.CreatedAt = parseTime(createdAt)
	batch.UpdatedAt = parseTime(updatedAt)
	batch.ConsumedAt = parseTime(consumedAt)
	query := `
		SELECT event.sequence,event.id,event.batch_id,event.child_turn_id,event.agent_id,event.status,event.content,event.created_at
		FROM collaboration_events event`
	args := []any{batchID, after}
	switch selection {
	case unreadCollaborationResults:
		query += collaborationResultInboxJoin + `
			WHERE event.batch_id=? AND (inbox.status='pending_collaboration' OR (inbox.id IS NULL AND event.sequence>?))`
		after = batch.DeliveredCursor
		args[1] = after
	case collaborationWaitResults:
		query += collaborationResultInboxJoin + `
			WHERE event.batch_id=? AND event.sequence>? AND COALESCE(inbox.delivered_turn_id,'')=''`
	default:
		query += ` WHERE event.batch_id=? AND event.sequence>?`
	}
	rows, err := tx.QueryContext(ctx, query+` ORDER BY event.sequence`, args...)
	if err != nil {
		return domain.CollaborationProgress{}, err
	}
	progress := domain.CollaborationProgress{
		BatchID: batch.ID, RoundID: batch.RoundID, ParentTurnID: batch.ParentTurnID,
		Instructions: batch.IntegrationInstructions, Status: batch.Status,
		DeliveredCursor: batch.DeliveredCursor, NextCursor: after,
		Results: []domain.CollaborationEvent{}, PendingAgentIDs: []string{},
	}
	for rows.Next() {
		var event domain.CollaborationEvent
		var createdAt string
		if err := rows.Scan(
			&event.Sequence, &event.ID, &event.BatchID, &event.ChildTurnID,
			&event.AgentID, &event.Status, &event.Content, &createdAt,
		); err != nil {
			return domain.CollaborationProgress{}, err
		}
		event.CreatedAt = parseTime(createdAt)
		progress.Results = append(progress.Results, event)
		if event.Sequence > progress.NextCursor {
			progress.NextCursor = event.Sequence
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return domain.CollaborationProgress{}, err
	}
	if err := rows.Close(); err != nil {
		return domain.CollaborationProgress{}, err
	}
	// A recovered fallback can have terminal members whose superseded
	// outcomes were intentionally omitted. Other batches still require an
	// event before treating a result as complete.
	pendingRows, err := tx.QueryContext(ctx, `
		SELECT member.agent_id FROM collaboration_members member
		WHERE member.batch_id=? AND (
			member.status IN ('queued','running')
			OR (? NOT IN ('fallback','consumed') AND NOT EXISTS (
				SELECT 1 FROM collaboration_events event
				WHERE event.batch_id=member.batch_id AND event.child_turn_id=member.child_turn_id
			))
		) ORDER BY member.agent_id`,
		batchID, batch.Status,
	)
	if err != nil {
		return domain.CollaborationProgress{}, err
	}
	defer pendingRows.Close()
	for pendingRows.Next() {
		var agentID string
		if err := pendingRows.Scan(&agentID); err != nil {
			return domain.CollaborationProgress{}, err
		}
		progress.PendingAgentIDs = append(progress.PendingAgentIDs, agentID)
	}
	if err := pendingRows.Err(); err != nil {
		return domain.CollaborationProgress{}, err
	}
	if err := pendingRows.Close(); err != nil {
		return domain.CollaborationProgress{}, err
	}
	progress.Complete = len(progress.PendingAgentIDs) == 0
	if batch.Status == domain.CollaborationBatchFallback || batch.Status == domain.CollaborationBatchConsumed {
		progress.Status = batch.Status
	} else if progress.Complete {
		progress.Status = domain.CollaborationBatchComplete
	} else {
		progress.Status = domain.CollaborationBatchPending
	}
	return progress, nil
}

const collaborationResultInboxJoin = `
	LEFT JOIN agent_inbox inbox ON inbox.source_turn_id=event.child_turn_id AND inbox.source_turn_id<>''
	 AND inbox.source_kind IN ('agent_result','agent_error') AND inbox.target_agent_id='main'
	 AND json_extract(inbox.payload_json,'$.batch_id')=event.batch_id`

func advanceCollaborationCursorForLiveClaimTx(ctx context.Context, tx *sql.Tx, batchID string, now time.Time) error {
	// Inbox and batch cursors are independent. An inbox caller can start above
	// an unread result, so only advance the batch cursor through a contiguous
	// prefix of acknowledged events.
	var cursor int64
	err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(event.sequence),0) FROM collaboration_events event
		WHERE event.batch_id=? AND event.sequence < COALESCE((
			SELECT MIN(event.sequence) FROM collaboration_events event`+collaborationResultInboxJoin+`
			JOIN collaboration_batches batch ON batch.id=event.batch_id
			WHERE batch.id=? AND (inbox.status='pending_collaboration'
				OR (inbox.id IS NULL AND event.sequence>batch.delivered_cursor))
		), 9223372036854775807)`, batchID, batchID).Scan(&cursor)
	if err != nil {
		return err
	}
	return advanceCollaborationCursorTx(ctx, tx, batchID, cursor, now)
}

func advanceCollaborationCursorTx(ctx context.Context, tx *sql.Tx, batchID string, cursor int64, now time.Time) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE collaboration_batches SET delivered_cursor=?,updated_at=?
		WHERE id=? AND delivered_cursor<? AND status<>'consumed'`, cursor, timeString(now), batchID, cursor)
	return err
}

func markCollaborationResultRowsProcessedTx(ctx context.Context, tx *sql.Tx, batchID string, after, through int64, now time.Time) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE agent_inbox SET status='processed',processed_at=?
		WHERE status='pending_collaboration' AND target_agent_id='main'
		  AND source_turn_id<>'' AND source_kind IN ('agent_result','agent_error')
		  AND json_extract(payload_json,'$.batch_id')=? AND source_turn_id IN (
			SELECT child_turn_id FROM collaboration_events WHERE batch_id=? AND sequence>? AND sequence<=?
		)`, timeString(now), batchID, batchID, after, through)
	return err
}

func (s *Store) MarkCollaborationDelivered(ctx context.Context, batchID string, cursor int64, status string, updatedAt time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := markCollaborationDeliveredTx(ctx, tx, batchID, cursor, status, updatedAt); err != nil {
		return err
	}
	return tx.Commit()
}

func markCollaborationDeliveredTx(ctx context.Context, tx *sql.Tx, batchID string, cursor int64, status string, updatedAt time.Time) error {
	if err := markCollaborationResultRowsProcessedTx(ctx, tx, batchID, 0, cursor, updatedAt); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE collaboration_batches
		SET delivered_cursor=CASE WHEN delivered_cursor<? THEN ? ELSE delivered_cursor END,
		    status=?,updated_at=?
		WHERE id=? AND status<>?`,
		cursor, cursor, status, timeString(updatedAt), batchID, domain.CollaborationBatchConsumed,
	)
	return err
}

type CollaborationWakeCursor struct {
	BatchID   string
	Delivered int64
	Through   int64
	Unread    int
}

// EnqueueCollaborationFallback records the wake and its delivery cursors
// together. Recovery can requeue the durable wake without rebuilding it from
// outcome rows that were already consumed into the wake.
func (s *Store) EnqueueCollaborationFallback(ctx context.Context, wake domain.AgentInboxItem, cursors []CollaborationWakeCursor) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var busy bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM turns WHERE task_id=? AND agent_id='main'
			  AND status IN ('queued','preparing','starting','running','waiting')
		) OR EXISTS (
			SELECT 1 FROM agent_inbox WHERE task_id=? AND target_agent_id='main'
			  AND source_turn_id=? AND source_kind='collaboration_fallback' AND status='pending'
		) OR NOT EXISTS (
			SELECT 1 FROM task_rounds WHERE id=? AND status IN ('running','waiting')
		)`, wake.TaskID, wake.TaskID, wake.SourceTurnID, wake.RoundID).Scan(&busy); err != nil || busy {
		return false, err
	}
	for _, cursor := range cursors {
		var delivered int64
		var unread int
		err := tx.QueryRowContext(ctx, `
			SELECT batch.delivered_cursor, (
				SELECT COUNT(*) FROM collaboration_events event`+collaborationResultInboxJoin+`
				WHERE event.batch_id=batch.id AND event.sequence<=?
				  AND (inbox.status='pending_collaboration' OR (inbox.id IS NULL AND event.sequence>batch.delivered_cursor))
			) FROM collaboration_batches batch WHERE id=? AND status<>'consumed'`, cursor.Through, cursor.BatchID).Scan(&delivered, &unread)
		if err == sql.ErrNoRows || err == nil && (delivered != cursor.Delivered || unread != cursor.Unread) {
			return false, fmt.Errorf("collaboration batch %s changed while preparing its wake", cursor.BatchID)
		}
		if err != nil {
			return false, err
		}
	}
	inserted, err := enqueueAgentRouteTx(ctx, tx, wake)
	if err != nil || !inserted {
		return false, err
	}
	for _, cursor := range cursors {
		if err := markCollaborationDeliveredTx(ctx, tx, cursor.BatchID, cursor.Through, domain.CollaborationBatchFallback, wake.CreatedAt); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

func (s *Store) CollaborationBatchesForParentTurn(ctx context.Context, parentTurnID string) ([]domain.CollaborationBatch, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM collaboration_batches
		WHERE parent_turn_id=? AND status<>? ORDER BY created_at,id`,
		parentTurnID, domain.CollaborationBatchConsumed,
	)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var result []domain.CollaborationBatch
	for _, id := range ids {
		item, err := s.CollaborationBatch(ctx, id)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, nil
}

func (s *Store) OpenCollaborationBatchIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM collaboration_batches
		WHERE status<>? ORDER BY created_at,id`,
		domain.CollaborationBatchConsumed,
	)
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

func (s *Store) OpenCollaborationBatchCountForRound(ctx context.Context, roundID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM collaboration_batches
		WHERE round_id=? AND status<>?`,
		roundID, domain.CollaborationBatchConsumed,
	).Scan(&count)
	return count, err
}

// RoundsWithConsumedCollaboration returns open Rounds that may settle without
// another Main Turn, including after a crash between consuming and settling.
func (s *Store) RoundsWithConsumedCollaboration(ctx context.Context) ([]domain.TaskRound, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+roundColumns+` FROM task_rounds round WHERE status IN ('running','waiting')
			AND EXISTS (SELECT 1 FROM collaboration_batches WHERE round_id=round.id AND status='consumed')
			AND NOT EXISTS (SELECT 1 FROM collaboration_batches WHERE round_id=round.id AND status<>'consumed')
		ORDER BY round.task_id,round.sequence`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rounds []domain.TaskRound
	for rows.Next() {
		round, err := scanRound(rows)
		if err != nil {
			return nil, err
		}
		rounds = append(rounds, round)
	}
	return rounds, rows.Err()
}

func (s *Store) MarkCollaborationConsumed(ctx context.Context, batchID string, consumedAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE collaboration_batches
		SET status=?,consumed_at=?,updated_at=? WHERE id=?`,
		domain.CollaborationBatchConsumed, timeString(consumedAt), timeString(consumedAt), batchID,
	)
	return err
}

func (s *Store) MarkCollaborationFallback(ctx context.Context, batchID string, updatedAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE collaboration_batches SET status=?,updated_at=? WHERE id=? AND status<>?`,
		domain.CollaborationBatchFallback, timeString(updatedAt), batchID, domain.CollaborationBatchConsumed,
	)
	return err
}

func (s *Store) CollaborationBatchIDsForInbox(ctx context.Context, inboxBatchID string) ([]string, error) {
	if inboxBatchID == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT payload_json FROM agent_inbox
		WHERE batch_id=? AND source_kind='collaboration_fallback'`,
		inboxBatchID,
	)
	if err != nil {
		return nil, err
	}
	var batchIDs []string
	seen := map[string]bool{}
	for rows.Next() {
		var payloadJSON string
		if err := rows.Scan(&payloadJSON); err != nil {
			rows.Close()
			return nil, err
		}
		payload := decodeJSON(payloadJSON, map[string]any{})
		if rawBatchIDs, ok := payload["batch_ids"].([]any); ok {
			for _, rawBatchID := range rawBatchIDs {
				batchID := strings.TrimSpace(fmt.Sprint(rawBatchID))
				if batchID != "" && batchID != "<nil>" && !seen[batchID] {
					seen[batchID] = true
					batchIDs = append(batchIDs, batchID)
				}
			}
		}
		if batchID := strings.TrimSpace(fmt.Sprint(payload["batch_id"])); batchID != "" && batchID != "<nil>" && !seen[batchID] {
			batchIDs = append(batchIDs, batchID)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return batchIDs, nil
}
