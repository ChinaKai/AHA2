package app

import (
	"slices"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestAgyMessagesPersistAsUpdatesAndOneFinalReply(t *testing.T) {
	ctx, database, service, task, _ := newStreamCompatFixture(t)
	now := time.Now().UTC()
	turn := domain.Turn{ID: "agy-message-turn", TaskID: task.ID, AgentID: "main"}
	update := func(text string) {
		service.recordExecutionEvent(ctx, turn, ExecutionEvent{
			Type: "agent_message", Data: map[string]any{"text": text, "intermediate": true},
		})
	}
	update("已检查。")
	update("已检查。") // Independent messages can intentionally repeat the same text.
	const reply = "最终答复。\n\n第二段。"
	service.recordExecutionEvent(ctx, turn, ExecutionEvent{
		Type: "agent_message", Data: map[string]any{"text": reply, "final": true},
	})
	if _, err := database.FinalizeTurnReply(ctx, domain.Message{
		ID: "agy-message", TaskID: task.ID, TurnID: turn.ID, Role: "assistant",
		Sender: "main", Content: reply, CreatedAt: now,
	}, domain.ConversationItem{
		ID: "agy-final", TaskID: task.ID, TurnID: turn.ID, AgentID: "main",
		Category: "chat", Kind: "agent_message", Summary: reply, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	page, err := database.ConversationPageForAgent(ctx, task.ID, "main", 0, 0, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, item := range page.Items {
		if item.TurnID == turn.ID {
			got = append(got, item.RouteKind, item.Summary)
		}
	}
	want := []string{"agent_progress", "已检查。", "agent_progress", "已检查。", "turn_result", reply}
	if !slices.Equal(got, want) {
		t.Fatalf("conversation items = %q, want %q", got, want)
	}
}
