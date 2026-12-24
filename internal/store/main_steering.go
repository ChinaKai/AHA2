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

// Main steering is a short mid-Turn correction from Main to one sub-agent. The
// row is bound to the Turn that was open when Main sent it. It reaches that
// Turn through the live inbox or not at all: the scheduler never builds a Turn
// from it, and it is cancelled once the bound Turn can no longer take it.

var (
	ErrSteeringAgentUnknown   = errors.New("steering target is not a sub-agent of this task")
	ErrSteeringTurnInactive   = errors.New("target sub-agent has no open turn in this round")
	ErrSteeringTurnFinalizing = errors.New("target sub-agent turn is finalizing")
)

// orphanSteeringSQL matches a steering row whose bound Turn has ended.
const orphanSteeringSQL = `agent_inbox.source_kind='` + domain.MainSteeringSourceKind + `' AND NOT EXISTS (
	SELECT 1 FROM turns bound WHERE bound.id=json_extract(agent_inbox.payload_json,'$.target_turn_id')
	  AND bound.status IN ('queued','preparing','starting','running','waiting'))`

type MainSteering struct {
	TaskID, RoundID, ParentTurnID, TargetAgentID, Content string
	CreatedAt                                             time.Time
}

// EnqueueMainSteering checks both Turns and writes the inbox row and its
// conversation item in one write transaction. A Turn that ends first is
// refused here; one that ends later cancels the row when it is settled.
func (s *Store) EnqueueMainSteering(ctx context.Context, input MainSteering) (domain.AgentInboxItem, domain.Turn, error) {
	var item domain.AgentInboxItem
	var target domain.Turn
	if strings.TrimSpace(input.Content) == "" || input.TargetAgentID == "" || input.ParentTurnID == "" {
		return item, target, fmt.Errorf("main steering identity and content are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return item, target, err
	}
	defer tx.Rollback()
	var parentActive, targetKnown bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM turns parent JOIN task_rounds round ON round.id=parent.round_id
			WHERE parent.id=? AND parent.task_id=? AND parent.agent_id='main' AND parent.round_id=?
			  AND parent.status IN ('starting','running','waiting') AND parent.backend_finished_at=''
			  AND round.status IN ('running','waiting')
		)`, input.ParentTurnID, input.TaskID, input.RoundID).Scan(&parentActive); err != nil {
		return item, target, err
	}
	if !parentActive {
		return item, target, ErrRoundTerminal
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM task_agents WHERE task_id=? AND agent_id=? AND agent_id<>'main')`,
		input.TaskID, input.TargetAgentID).Scan(&targetKnown); err != nil {
		return item, target, err
	}
	if !targetKnown {
		return item, target, ErrSteeringAgentUnknown
	}
	turn, err := readLiveInboxTurn(ctx, tx, input.TaskID, input.TargetAgentID, "")
	if err != nil {
		return item, target, err
	}
	if turn.id == "" || turn.roundID != input.RoundID {
		return item, target, ErrSteeringTurnInactive
	}
	if turn.backendFinishedAt != "" {
		return item, target, ErrSteeringTurnFinalizing
	}
	switch domain.TurnStatus(turn.status) {
	case domain.TurnQueued, domain.TurnPreparing, domain.TurnStarting, domain.TurnRunning:
		// A Turn that is not running yet claims the message once it is.
	default:
		return item, target, ErrSteeringTurnInactive
	}
	target = domain.Turn{ID: turn.id, AgentID: input.TargetAgentID, RoundID: turn.roundID, Status: domain.TurnStatus(turn.status)}
	// source_turn_id stays empty: it is unique per target and source kind, and
	// Main may steer the same sub-agent several times from one Turn.
	item = domain.AgentInboxItem{
		ID: domain.NewID("inbox"), TaskID: input.TaskID, RoundID: input.RoundID,
		TargetAgentID: input.TargetAgentID, SourceAgentID: "main", SourceKind: domain.MainSteeringSourceKind,
		Content: input.Content, Status: "pending", CreatedAt: input.CreatedAt,
		Payload: map[string]any{"target_turn_id": turn.id, "parent_turn_id": input.ParentTurnID},
	}
	if _, err := insertAgentRouteInboxTx(ctx, tx, item); err != nil {
		return item, target, err
	}
	if _, err := insertConversationItem(ctx, tx, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: input.TaskID, RoundID: input.RoundID, TurnID: input.ParentTurnID,
		AgentID: "main", StreamAgentID: input.TargetAgentID, FromAgentID: "main", ToAgentID: input.TargetAgentID,
		RouteKind: domain.MainSteeringSourceKind, Category: "update", Kind: "agent_main_steering",
		Summary: input.Content, CreatedAt: input.CreatedAt,
		Payload: map[string]any{"inbox_id": item.ID, "target_turn_id": turn.id},
	}); err != nil {
		return item, target, err
	}
	return item, target, tx.Commit()
}

// cancelTurnSteeringTx retires the steering a finished Turn never claimed, in
// the transaction that finishes it. An unconfirmed claim keeps its row until
// the backend acknowledges it or the Turn's requeue cancels it.
func cancelTurnSteeringTx(ctx context.Context, tx *sql.Tx, turnID string, at time.Time) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE agent_inbox SET status='cancelled',processed_at=?
		WHERE (task_id,target_agent_id)=(SELECT task_id,agent_id FROM turns WHERE id=?)
		  AND status='pending' AND source_kind=? AND json_extract(payload_json,'$.target_turn_id')=?`,
		timeString(at), turnID, domain.MainSteeringSourceKind, turnID)
	return err
}

// CancelOrphanSteering is the scheduler's guard: whatever left a steering row
// pending after its Turn ended, it is retired rather than scheduled.
func (s *Store) CancelOrphanSteering(ctx context.Context, taskID, agentID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE agent_inbox SET status='cancelled',processed_at=?
		WHERE task_id=? AND target_agent_id=? AND status='pending' AND `+orphanSteeringSQL,
		timeString(at), taskID, agentID)
	return err
}

// carryMainSteeringTx moves the steering a failed Turn never received to the
// automatic retry of the same work, in the transaction that creates the retry.
func carryMainSteeringTx(ctx context.Context, tx *sql.Tx, retry domain.Turn) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE agent_inbox SET status='pending',batch_id='',claimed_at='',processed_at='',
			delivered_turn_id='',delivered_at='',payload_json=json_set(payload_json,'$.target_turn_id',?)
		WHERE task_id=? AND target_agent_id=? AND status='cancelled' AND source_kind=?
		  AND json_extract(payload_json,'$.target_turn_id')=?`,
		retry.ID, retry.TaskID, retry.AgentID, domain.MainSteeringSourceKind, retry.ParentTurnID)
	return err
}

// UndeliveredSteeringNote appends what Main sent that the Turn never received,
// so Main does not integrate the result as if the correction had arrived.
func (s *Store) UndeliveredSteeringNote(ctx context.Context, turn domain.Turn, content string) (string, error) {
	return undeliveredSteeringNote(ctx, s.db, turn, content)
}

func undeliveredSteeringNote(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, turn domain.Turn, content string) (string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT content FROM agent_inbox
		WHERE task_id=? AND target_agent_id=? AND status='cancelled' AND source_kind=?
		  AND json_extract(payload_json,'$.target_turn_id')=?
		ORDER BY sequence`,
		turn.TaskID, turn.AgentID, domain.MainSteeringSourceKind, turn.ID)
	if err != nil {
		return content, err
	}
	defer rows.Close()
	var missed []string
	for rows.Next() {
		var message string
		if err := rows.Scan(&message); err != nil {
			return content, err
		}
		runes := []rune(strings.Join(strings.Fields(message), " "))
		if len(runes) > 200 {
			runes = append(runes[:199], '…')
		}
		missed = append(missed, "- "+string(runes))
	}
	if err := rows.Err(); err != nil || len(missed) == 0 {
		return content, err
	}
	return fmt.Sprintf("%s\n\n[AHA] Not delivered: this Turn ended before it received %d mid-Turn message(s) from Main. The result above does not account for them.\n%s",
		content, len(missed), strings.Join(missed, "\n")), nil
}
