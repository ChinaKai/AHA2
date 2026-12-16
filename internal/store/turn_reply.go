package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// TurnReplyIntent is only for a successful single-result Turn. The text,
// identity, attempt and timestamp already live on the Turn.
type TurnReplyIntent struct {
	WebOnly bool
}

// Freeze visibility while committing the terminal Turn. A later inbox sweep
// or a child finishing before restart must not promote an update into chat.
func queueTurnReply(ctx context.Context, tx *sql.Tx, turn domain.Turn, reply TurnReplyIntent) error {
	category := "update"
	if turn.AgentID == "main" {
		var pending int
		if err := tx.QueryRowContext(ctx, pendingTaskInboxSQL, turn.TaskID).Scan(&pending); err != nil {
			return err
		}
		if pending == 0 {
			concurrent, err := mainHasConcurrentAgents(ctx, tx, turn)
			if err != nil {
				return err
			}
			if !concurrent {
				category = "chat"
			}
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO pending_turn_replies(turn_id,category,web_only) VALUES(?,?,?)`,
		turn.ID, category, reply.WebOnly)
	return err
}

func (s *Store) MainHasConcurrentAgents(ctx context.Context, turn domain.Turn) (bool, error) {
	return mainHasConcurrentAgents(ctx, s.db, turn)
}

// Same ordering as latestTurnsByAgent. Avoid loading prompts, results and
// usage from the entire Round while holding the writer.
func mainHasConcurrentAgents(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, turn domain.Turn) (bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT agent_id,status,finished_at FROM turns
		WHERE round_id=? AND agent_id<>'main' AND id<>?
		ORDER BY agent_id,generation DESC,attempt DESC,sequence DESC`, turn.RoundID, turn.ID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var last string
	for rows.Next() {
		var agent, finished string
		var status domain.TurnStatus
		if err := rows.Scan(&agent, &status, &finished); err != nil {
			return false, err
		}
		if agent == last {
			continue
		}
		last = agent
		if !status.Terminal() || !turn.StartedAt.IsZero() && parseTime(finished).After(turn.StartedAt) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (s *Store) PendingTurnReplyIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT turn_id FROM pending_turn_replies ORDER BY rowid`)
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

// FinalizePendingTurnReply consumes the marker in the same transaction as
// both records. Only the caller that commits the write gets an item back.
func (s *Store) FinalizePendingTurnReply(ctx context.Context, turnID string) (domain.ConversationItem, error) {
	return s.FinalizeLiveTurnReply(ctx, turnID, nil)
}

// Only the live publisher supplies a projection. Repair of an uncommitted
// conversation item must never initiate a new channel publication.
func (s *Store) FinalizeLiveTurnReply(ctx context.Context, turnID string, projection *ChannelProjection) (domain.ConversationItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.ConversationItem{}, err
	}
	defer tx.Rollback()
	var turn domain.Turn
	var category, finished string
	var webOnly bool
	err = tx.QueryRowContext(ctx, `SELECT p.category,p.web_only,t.id,t.task_id,t.round_id,t.agent_id,
		t.attempt,t.generation,t.result,t.finished_at,t.status
		FROM pending_turn_replies p JOIN turns t ON t.id=p.turn_id WHERE p.turn_id=?`, turnID).
		Scan(&category, &webOnly, &turn.ID, &turn.TaskID, &turn.RoundID, &turn.AgentID,
			&turn.Attempt, &turn.Generation, &turn.Result, &finished, &turn.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ConversationItem{}, nil
	}
	if err != nil {
		return domain.ConversationItem{}, err
	}
	turn.FinishedAt = parseTime(finished)
	if turn.Status != domain.TurnSucceeded || turn.Result == "" || category == "chat" && turn.AgentID != "main" {
		return domain.ConversationItem{}, fmt.Errorf("invalid pending Turn reply")
	}
	message, item := TurnReplyRecords(turn, category == "chat", webOnly)
	item, err = finalizeTurnReplyTx(ctx, tx, message, item)
	if err != nil {
		return domain.ConversationItem{}, err
	}
	if category == "chat" && !webOnly && projection != nil {
		if projection.Source.TurnID != turnID || projection.Source.RoundID != turn.RoundID || projection.Source.EventType != "agent_reply" {
			return domain.ConversationItem{}, fmt.Errorf("channel reply does not match pending Turn")
		}
		if err := stageChannelTx(ctx, tx, turn.TaskID, projection); err != nil {
			return domain.ConversationItem{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM pending_turn_replies WHERE turn_id=?`, turnID); err != nil {
		return domain.ConversationItem{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.ConversationItem{}, err
	}
	return item, nil
}

func TurnReplyRecords(turn domain.Turn, chat, webOnly bool) (domain.Message, domain.ConversationItem) {
	message := domain.Message{
		ID: domain.NewID("message"), TaskID: turn.TaskID, TurnID: turn.ID, Role: "assistant",
		Sender: turn.AgentID, Content: turn.Result, CreatedAt: turn.FinishedAt,
	}
	category, kind := "update", "agent_result"
	if chat {
		category, kind = "chat", "agent_message"
	}
	payload := map[string]any{"attempt": turn.Attempt, "generation": turn.Generation}
	if webOnly {
		payload["web_only"] = true
	}
	return message, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: turn.TaskID, RoundID: turn.RoundID, TurnID: turn.ID,
		AgentID: turn.AgentID, Category: category, Kind: kind, Summary: turn.Result,
		Payload: payload, CreatedAt: turn.FinishedAt,
	}
}
