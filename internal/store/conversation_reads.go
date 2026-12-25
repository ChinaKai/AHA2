package store

import (
	"context"
	"log/slog"
	"sync"
)

// ConversationReadPosition verifies the agent and captures the stream head
// before paging. A delayed write must never acknowledge a subsequent reply.
func (s *Store) ConversationReadPosition(ctx context.Context, taskID, agentID string) (latest, lastRead int64, err error) {
	err = s.db.QueryRowContext(ctx, `
  SELECT COALESCE((SELECT MAX(sequence) FROM conversation_items
   WHERE task_id=a.task_id AND stream_agent_id=a.agent_id),0),a.last_read_sequence
  FROM task_agents a WHERE a.task_id=? AND a.agent_id=?`, taskID, agentID).Scan(&latest, &lastRead)
	return
}

type conversationStream struct{ task, agent string }

// At most one worker per Store. A burst during a long transaction costs one
// pending watermark per distinct stream, not a blocked goroutine per GET.
type conversationReadQueue struct {
	mu      sync.Mutex
	pending map[conversationStream]int64
	done    chan struct{}
	closed  bool
}

func (s *Store) QueueConversationRead(taskID, agentID string, through int64) {
	q := &s.conversationReads
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || through <= 0 {
		return
	}
	if q.done == nil {
		q.pending = make(map[conversationStream]int64)
		q.done = make(chan struct{})
		go s.flushConversationReads()
	}
	key := conversationStream{taskID, agentID}
	q.pending[key] = max(q.pending[key], through)
}

func (s *Store) flushConversationReads() {
	q := &s.conversationReads
	for {
		q.mu.Lock()
		if len(q.pending) == 0 {
			close(q.done)
			q.done = nil
			q.mu.Unlock()
			return
		}
		batch := q.pending
		q.pending = make(map[conversationStream]int64)
		q.mu.Unlock()
		for key, through := range batch {
			// Only the captured cursor survives the request. Close drains accepted
			// updates before closing the writer. Never keep request contexts alive.
			if _, err := s.db.ExecContext(context.Background(), `UPDATE task_agents
    SET last_read_sequence=? WHERE task_id=? AND agent_id=? AND last_read_sequence<?`,
				through, key.task, key.agent, through); err != nil {
				slog.Warn("failed to save conversation read position", "busy", IsSQLiteBusy(err))
			}
		}
	}
}

func (q *conversationReadQueue) close() {
	q.mu.Lock()
	q.closed = true
	done := q.done
	q.mu.Unlock()
	if done != nil {
		<-done
	}
}
