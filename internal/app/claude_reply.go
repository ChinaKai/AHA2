package app

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// One Claude process may produce several answers. Keep each uncommitted
// answer together with the inputs replayed before it, in protocol order.
type claudeTurnReplies struct {
	backend.LiveInbox
	replayed []string
	index    int
	latest   domain.ConversationItem
	pending  []pendingClaudeReply
}

type pendingClaudeReply struct {
	index    int
	item     domain.ConversationItem
	answered []string
}

// Claude acknowledges accepted batches synchronously on its stdout reader,
// before the following result. Rollbacks on the writer never enter this list.
func (r *claudeTurnReplies) Ack(ctx context.Context, batch backend.LiveBatch, delivered bool) error {
	err := r.LiveInbox.Ack(ctx, batch, delivered)
	if err == nil && delivered {
		r.replayed = append(r.replayed, batch.IDs...)
	}
	return err
}

func (r *claudeTurnReplies) record(s *Service, turn domain.Turn, index int, now time.Time) {
	ctx, cancel := terminalWriteContext()
	defer cancel()
	// Pending follow-ups do not demote an existing answer. Preserve the
	// collaboration route chosen at the time of the result, even on retry.
	category, kind := "chat", "agent_message"
	if s.mainHasConcurrentAgents(ctx, turn) {
		category, kind = "update", "agent_result"
	}
	r.index = index
	r.latest = domain.ConversationItem{
		TaskID: turn.TaskID, RoundID: turn.RoundID, TurnID: turn.ID, AgentID: turn.AgentID,
		Category: category, Kind: kind, Summary: turn.Result, CreatedAt: now,
		Payload: map[string]any{"attempt": turn.Attempt, "generation": turn.Generation, "claude_result_index": index},
	}
	r.pending = append(r.pending, pendingClaudeReply{index: index, item: r.latest, answered: r.replayed})
	r.replayed = nil
	r.flush(ctx, s, turn)
}

// Retry storage only. Emitting the earlier events again would also repeat
// channel delivery. Stop at the first failure so B can never overtake A.
func (r *claudeTurnReplies) flush(ctx context.Context, s *Service, turn domain.Turn) {
	for len(r.pending) > 0 {
		step := r.pending[0]
		turn.Result = step.item.Summary
		item, err := s.store.SaveClaudeReply(ctx, turn, step.index, step.item, step.answered)
		if err != nil {
			log.Printf("turn %s: store Claude reply %d: %v", turn.ID, step.index, err)
			return
		}
		if step.index == r.index {
			r.latest = item
		}
		r.pending = r.pending[1:]
	}
}

func (r *claudeTurnReplies) unsavedText() string {
	parts := make([]string, 0, len(r.pending))
	for _, step := range r.pending {
		parts = append(parts, step.item.Summary)
	}
	return strings.Join(parts, "\n\n")
}
