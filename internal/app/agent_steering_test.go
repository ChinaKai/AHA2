package app

import (
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// A steering row whose Turn is gone must never become a Turn of its own, even
// if something left it pending: the scheduler drops it and builds the next Turn
// from the real work only.
func TestSchedulerNeverBuildsATurnFromSteering(t *testing.T) {
	f := newCollaborationDuplicateFixture(t)
	ctx := t.Context()
	now := time.Now().UTC()
	if _, err := f.database.UpsertTaskAgent(ctx, domain.TaskAgent{
		TaskID: f.task.ID, AgentID: "sub-001", Role: "sub", Status: "idle",
		RuntimeConfigSnapshotID: f.task.RuntimeConfigSnapshotID, InheritMain: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	stranded := domain.AgentInboxItem{
		ID: domain.NewID("inbox"), TaskID: f.task.ID, RoundID: f.round.ID, TargetAgentID: "sub-001",
		SourceAgentID: "main", SourceKind: domain.MainSteeringSourceKind, Content: "stranded",
		Status: "pending", CreatedAt: now, Payload: map[string]any{"target_turn_id": "turn-gone"},
	}
	if _, err := f.database.EnqueueAgentRoute(ctx, stranded); err != nil {
		t.Fatal(err)
	}
	turn, started, err := f.service.scheduleAgent(ctx, f.task.ID, "sub-001")
	if err != nil || started || turn.ID != "" {
		t.Fatalf("turn=%#v started=%v err=%v", turn, started, err)
	}
	if turns := countAgentTurns(t, f.database, f.round.ID, "sub-001"); turns != 0 {
		t.Fatalf("steering started %d Turn(s)", turns)
	}
	pending, err := f.database.PendingAgentInbox(ctx, f.task.ID, "sub-001")
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending=%#v err=%v", pending, err)
	}
}

// Claude and Codex pull a sub-agent's live messages through turnLiveInbox
// while the Turn runs; Main's message arrives there with its own authority.
func TestStreamingBackendTakesSteeringForASubAgentTurn(t *testing.T) {
	f := newCollaborationDuplicateFixture(t)
	ctx := t.Context()
	now := time.Now().UTC()
	if _, err := f.database.UpsertTaskAgent(ctx, domain.TaskAgent{
		TaskID: f.task.ID, AgentID: "sub-001", Role: "sub", Status: "running",
		RuntimeConfigSnapshotID: f.task.RuntimeConfigSnapshotID, InheritMain: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	sub, err := f.database.CreateAgentTurn(ctx, domain.Turn{
		ID: domain.NewID("turn"), TaskID: f.task.ID, RoundID: f.round.ID, AgentID: "sub-001",
		InputMessageID: f.turn.InputMessageID, Status: domain.TurnRunning, Attempt: 1, Required: true,
		RuntimeConfigSnapshotID: f.task.RuntimeConfigSnapshotID, InboxBatchID: domain.NewID("batch"), QueuedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := f.service.SendAgentSteering(ctx, f.claims(), AgentSteeringInput{AgentID: " sub-001 ", Message: " narrow the scope "})
	if err != nil || sent.TurnID != sub.ID || sent.AgentID != "sub-001" || sent.TurnStatus != domain.TurnRunning {
		t.Fatalf("sent=%#v err=%v", sent, err)
	}
	inbox := turnLiveInbox{service: f.service, task: f.task, turn: sub}
	batch, err := inbox.Claim(ctx)
	if err != nil || len(batch.IDs) != 1 || batch.IDs[0] != sent.MessageID ||
		!strings.Contains(batch.Text, "narrow the scope") || !strings.Contains(batch.Text, "Main Agent (authority=main_agent") ||
		strings.Contains(batch.Text, "authority=owner") {
		t.Fatalf("batch=%#v err=%v", batch, err)
	}
	if err := inbox.Ack(ctx, batch, true); err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.database.AgentLiveInboxSnapshot(ctx, f.task.ID, "sub-001")
	if err != nil || snapshot.Count != 0 {
		t.Fatalf("snapshot=%#v err=%v", snapshot, err)
	}
	if again, err := inbox.Claim(ctx); err != nil || len(again.IDs) != 0 {
		t.Fatalf("redelivered=%#v err=%v", again, err)
	}
}
