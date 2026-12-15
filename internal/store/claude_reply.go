package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// SaveClaudeReply commits one completed stream-json step while the CLI is
// still running. A later result has its own sequence in chat. Only the newest
// one is the Turn's result. No channel delivery is triggered here.
func (s *Store) SaveClaudeReply(ctx context.Context, turn domain.Turn, index int, item domain.ConversationItem, answered []string) (domain.ConversationItem, error) {
	if index <= 0 || turn.Status != domain.TurnRunning || turn.AgentID != "main" ||
		turn.TaskID != item.TaskID || turn.ID != item.TurnID || turn.AgentID != item.AgentID ||
		strings.TrimSpace(turn.Result) == "" || turn.Result != item.Summary {
		return domain.ConversationItem{}, fmt.Errorf("invalid Claude reply scope")
	}
	item = normalizeConversationItem(item)
	key := fmt.Sprintf("claude-%s-%d", turn.ID, index)
	item.ID, item.RouteKind = "conversation-"+key, "turn_result"
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.ConversationItem{}, err
	}
	defer tx.Rollback()
	created := timeString(item.CreatedAt)
	res, err := tx.ExecContext(ctx, `INSERT INTO messages(id,task_id,turn_id,role,sender,content,created_at)
		VALUES(?,?,?,'assistant',?,?,?) ON CONFLICT(id) DO NOTHING`,
		"message-"+key, turn.TaskID, turn.ID, turn.AgentID, turn.Result, created)
	if err != nil {
		return domain.ConversationItem{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return item, err
	}
	if err := writeTurn(ctx, tx, turn, turn.Status); err != nil {
		return domain.ConversationItem{}, err
	}
	if index > 1 {
		if _, err := tx.ExecContext(ctx, `UPDATE conversation_items SET route_kind='claude_step_result'
			WHERE task_id=? AND turn_id=? AND route_kind='turn_result'`, turn.TaskID, turn.ID); err != nil {
			return domain.ConversationItem{}, err
		}
	}
	item, err = insertConversationItem(ctx, tx, item)
	if err != nil {
		return domain.ConversationItem{}, err
	}
	// Recovery must not replay work whose answer is already durable. Written
	// but unreplayed claims and later inputs are deliberately left alone.
	if turn.InboxBatchID != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE agent_inbox SET status='processed',processed_at=?
			WHERE batch_id=? AND status='claimed'`, created, turn.InboxBatchID); err != nil {
			return domain.ConversationItem{}, err
		}
	}
	// A retry can run after a later replay. Settle only the steered
	// inputs covered by this result. Keep the inbox/wait path unchanged.
	if _, err := tx.ExecContext(ctx, markLiveInboxProcessedSQL+`
		AND (steered_at='' OR id IN (SELECT value FROM json_each(?)))`,
		created, turn.ID, encodeJSON(answered)); err != nil {
		return domain.ConversationItem{}, err
	}
	return item, tx.Commit()
}

// RequeueUnansweredClaudeInputs returns only inputs replayed after the last
// successful protocol result, even if persisting that result failed.
// Do not retry the original batch or touch inbox/wait.
func (s *Store) RequeueUnansweredClaudeInputs(ctx context.Context, turnID string, unanswered []string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE agent_inbox `+requeueLiveInboxFields+`,steered_at=''
		WHERE delivered_turn_id=? AND delivered_turn_id<>'' AND status='delivered_in_turn'
		  AND steered_at<>'' AND source_kind NOT IN (`+liveInboxResultSources+`)
		  AND NOT (`+confirmedLiveRoundNoteSQL+`)
		  AND id IN (SELECT value FROM json_each(?))`, turnID, encodeJSON(unanswered))
	return err
}
