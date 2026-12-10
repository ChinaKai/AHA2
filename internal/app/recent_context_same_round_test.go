package app

import (
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/prompt"
)

// A failed Turn's user messages are stored with an empty
// conversation_items.turn_id, so recent-context must resolve the failed Turn's
// inbox batch to the items it actually claimed. This walks the real
// Enqueue -> Claim -> fail -> same-Round append -> Claim -> Build path.
func TestRecentContextSameRoundFailedTurnUsesInboxClaims(t *testing.T) {
	t.Parallel()
	ctx, database, service, task, model := newStreamCompatFixture(t)
	now := time.Now().UTC()
	original := domain.Message{
		ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "owner",
		Content: "t1-original-instruction", CreatedAt: now,
	}
	round, _, created, err := database.EnqueueOwnerMessage(ctx, original, "main", nil)
	if err != nil || !created {
		t.Fatalf("enqueue original: round=%#v created=%v err=%v", round, created, err)
	}
	firstItems, err := database.PendingAgentInbox(ctx, task.ID, "main")
	if err != nil || len(firstItems) != 1 {
		t.Fatalf("first pending inbox=%#v err=%v", firstItems, err)
	}
	t1 := domain.Turn{
		ID: domain.NewID("turn"), TaskID: task.ID, RoundID: round.ID, AgentID: "main",
		InputMessageID: original.ID, RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID,
		Status: domain.TurnRunning, InboxBatchID: domain.NewID("inbox_batch"), QueuedAt: now,
	}
	t1, claimed, err := database.ClaimInboxAndCreateTurn(ctx, t1, firstItems, func([]domain.AgentInboxItem) (domain.Turn, error) { return t1, nil })
	if err != nil || len(claimed) != 1 || t1.InboxBatchID == "" {
		t.Fatalf("claim t1: claimed=%d turn=%#v err=%v", len(claimed), t1, err)
	}

	// The Owner appends while t1 is still running; the Round stays open.
	appended := domain.Message{
		ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "owner",
		Content: "A-ONLY-current-inbox", CreatedAt: now.Add(time.Second),
	}
	appendedRound, _, _, err := database.EnqueueOwnerMessage(ctx, appended, "main", nil)
	if err != nil || appendedRound.ID != round.ID {
		t.Fatalf("same-round append: round=%#v want=%s err=%v", appendedRound, round.ID, err)
	}

	t1.Status = domain.TurnFailed
	t1.Error = "You've hit your usage limit."
	t1.FinishedAt = now.Add(2 * time.Second)
	session := domain.BackendSession{
		ID: "session-t1", TaskID: task.ID, AgentID: "main", WorkspaceID: task.WorkspaceID,
		Backend: model.Backend, ModelID: model.ID, EnvGroupRevision: 1,
		Status: "active", CreatedAt: now, LastUsedAt: now.Add(2 * time.Second),
	}
	t1.BackendSessionID = session.ID
	if err := database.FinishTurn(ctx, t1, domain.TurnRunning, session, false); err != nil {
		t.Fatalf("fail t1: %v", err)
	}
	if err := database.MarkInboxBatchProcessed(ctx, t1.InboxBatchID, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}

	pending, err := database.PendingAgentInbox(ctx, task.ID, "main")
	if err != nil || len(pending) != 1 || pending[0].Content != appended.Content {
		t.Fatalf("pending after failure=%#v err=%v", pending, err)
	}
	t2 := domain.Turn{
		ID: domain.NewID("turn"), TaskID: task.ID, RoundID: round.ID, AgentID: "main",
		InputMessageID: appended.ID, RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID,
		Status: domain.TurnPreparing, InboxBatchID: domain.NewID("inbox_batch"), QueuedAt: now.Add(3 * time.Second),
	}
	t2, claimed, err = database.ClaimInboxAndCreateTurn(ctx, t2, pending, func([]domain.AgentInboxItem) (domain.Turn, error) { return t2, nil })
	if err != nil || len(claimed) != 1 || t2.ID == "" {
		t.Fatalf("claim t2: claimed=%d turn=%#v err=%v", len(claimed), t2, err)
	}

	page, err := database.ConversationPageForAgent(ctx, task.ID, "main", 0, 0, 200, []string{"chat"})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		if item.Kind == "user_message" && item.TurnID != "" {
			t.Fatalf("fixture is not production-shaped: user item has TurnID %q", item.TurnID)
		}
	}
	allTurns, err := database.ListTurns(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := service.recentContextClaims(ctx, t2, allTurns)
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 1 || claims[0].TurnID != t1.ID || len(claims[0].ItemIDs) != 1 {
		t.Fatalf("inbox claims did not resolve to t1's user item: %#v", claims)
	}

	project, err := database.Project(ctx, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := database.Workspace(ctx, task.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := database.TaskAgent(ctx, task.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.prompts.Build(ctx, prompt.BuildInput{
		Project: project, Workspace: workspace, Task: task, Agent: agent,
		Snapshot:             domain.RuntimeConfigSnapshot{Backend: "claude"},
		Conversation:         page.Items,
		Turns:                allTurns,
		RecentContextClaims:  claims,
		UserMessage:          appended.Content,
		CurrentTurnID:        t2.ID,
		CurrentRoundID:       t2.RoundID,
		IncludeRecentContext: true,
		Language:             domain.LanguageSimplified,
	})
	if err != nil {
		t.Fatal(err)
	}
	var recent string
	for _, resource := range result.ContextManifest {
		if resource.ID == "recent-context" {
			recent = resource.Content
			break
		}
	}
	if recent == "" {
		t.Fatalf("same-round failed Turn was dropped from recent-context; manifest=%#v", result.ContextManifest)
	}
	for _, expected := range []string{"t1-original-instruction", "本轮未完成（failed）", "usage limit"} {
		if !strings.Contains(recent, expected) {
			t.Fatalf("recent-context missing %q:\n%s", expected, recent)
		}
	}
	if strings.Contains(recent, appended.Content) {
		t.Fatalf("current inbox message was duplicated into recent-context:\n%s", recent)
	}
}
