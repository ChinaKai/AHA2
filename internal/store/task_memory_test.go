package store

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestMemoryBoundarySurvivesHistoryWindow(t *testing.T) {
	f := newHistoryFixture(t)
	ctx, db, task := f.ctx, f.database, f.task
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	old := f.turn("old", "main", "r1", domain.TurnSucceeded, nil)
	patch := makeLinePatch("qa")
	patch.Plan = stringPtr("old-plan")
	must(db.UpdateTaskMemory(ctx, task.ID, old, now, []domain.TaskLinePatch{patch}, func(m *domain.TaskMemory) (*domain.TaskGoalChange, error) {
		m.NextSteps = []string{"old-step"}
		m.OpenQuestions = []string{"old-question"}
		m.Constraints = []domain.TaskMemoryNote{{Text: "standing"}}
		m.Writes.NextSteps = &domain.MemoryWrite{TurnID: old.ID, At: now}
		return nil, nil
	}))
	must(db.CompleteTaskWithReviewDecision(ctx, task.ID, domain.TaskActive, timeString(now), nil))
	task, err := db.Task(ctx, task.ID)
	must(err)
	cards, err := db.HandoffCard(ctx, task)
	must(err)
	if len(cards.NextSteps)+len(cards.Lines) != 0 {
		t.Fatal("completed summary restored actions")
	}
	must(db.ReopenTaskWithWorkspace(ctx, task, nil, timeString(now), TaskStatusSourceDefault))
	task, err = db.Task(ctx, task.ID)
	must(err)
	for i := range 22 {
		must(db.UpdateTaskGoalWithEvent(ctx, domain.TaskGoalChange{TaskID: task.ID, TurnID: old.ID, GoalAfter: fmt.Sprint("g", i), ChangeType: "revise", Reason: "edit", CreatedAt: now}))
	}
	current := f.turn("new", "main", "r2", domain.TurnRunning, nil)
	must(db.UpdateTaskMemory(ctx, task.ID, current, now, nil, func(m *domain.TaskMemory) (*domain.TaskGoalChange, error) {
		m.NextSteps = []string{"new-step"}
		m.Writes.Last = &domain.MemoryWrite{TurnID: current.ID, At: now, Epoch: m.Epoch}
		m.Writes.NextSteps = m.Writes.Last
		return nil, nil
	}))
	m, err := db.TaskMemory(ctx, task.ID)
	must(err)
	v := m.Project(task, []domain.Turn{old, current}, domain.MemoryFacts{}).View
	if m.Epoch == 0 || len(m.GoalHistory) != 20 || v.OpenQuestions != "history" || v.NextSteps != "current" || v.Lines["qa"] != "history" || len(m.Constraints) != 1 || v.Stale {
		t.Fatalf("projection: %+v", v)
	}
	cards, err = db.HandoffCard(ctx, task)
	must(err)
	if c := cards; len(c.Lines) != 0 || len(c.NextSteps) != 1 || len(c.OpenQuestions) != 0 {
		t.Fatalf("summary: %+v", c)
	}
	must(db.UpdateTaskMemory(ctx, task.ID, current, now, []domain.TaskLinePatch{{ID: "qa", State: stringPtr("open")}}, keepTaskMemory))
	m, err = db.TaskMemory(ctx, task.ID)
	must(err)
	if m.Lines[0].Epoch != m.Epoch || m.Lines[0].Plan != "" {
		t.Fatalf("reaffirmed line unexpectedly inherited plan: %+v", m.Lines)
	}
	history, err := db.TaskLineEvents(ctx, task.ID)
	must(err)
	if len(history) != 2 || history[0].After.Plan != "old-plan" {
		t.Fatal("lost line history")
	}
}

func TestMemoryTurnIndexAndMergeEvidence(t *testing.T) {
	f := newHistoryFixture(t)
	db, ctx, id := f.database, f.ctx, f.task.ID
	f.turn("valid", "main", "a", domain.TurnInterrupted, nil)
	f.turn("zero", "main", "b", domain.TurnSucceeded, func(turn *domain.Turn) { turn.FinishedAt = time.Time{} })
	f.turn("current", "main", "c", domain.TurnQueued, func(turn *domain.Turn) { turn.FinishedAt = time.Now().UTC() })
	turns, err := db.MemoryMainTurns(ctx, id)
	if err != nil || len(turns) != 2 || turns[0].ID != "current" || turns[1].ID != "valid" {
		t.Fatalf("turns %+v %v", turns, err)
	}
	for index, query := range map[string]string{"idx_memory_finished": memoryTurnsSQL, "idx_memory_finalize": memoryFinalizeSQL, "idx_memory_epoch": "SELECT " + memoryEpochSQL + " FROM task_memory WHERE task_id=?"} {
		if plan := petInsightsPlan(t, db, query, id); !strings.Contains(plan, index) {
			t.Fatalf("want %s: %s", index, plan)
		}
	}
	audit := map[string]any{"source_head": strings.Repeat("a", 40), "target_head_before": strings.Repeat("b", 40), "target_head_after": strings.Repeat("c", 40), "merge_strategy": "merge_commit", "commits": 1}
	appendAudit := func(task string) {
		if err := db.AppendAudit(ctx, "", "pet.worktree.finalize", "task", task, audit, timeString(time.Now().UTC())); err != nil {
			t.Fatal(err)
		}
	}
	appendAudit("another-task")
	if db.MemoryMerge(ctx, id) != nil {
		t.Fatal("foreign merge")
	}
	appendAudit(id)
	if m := db.MemoryMerge(ctx, id); m == nil || m.Commits != 1 {
		t.Fatalf("missing audit: %+v", m)
	}
	for _, strategy := range []string{"none", "fast_forward", "unknown"} {
		audit["merge_strategy"] = strategy
		appendAudit(id)
		if db.MemoryMerge(ctx, id) != nil {
			t.Fatal("invalid merge audit", strategy)
		}
	}
}

func TestCurrentTaskStateCardsEmptyLegacyGoalTime(t *testing.T) {
	f := newHistoryFixture(t)
	db, ctx := f.database, f.ctx
	turn := f.turn("current", "main", "round", domain.TurnSucceeded, nil)
	now := time.Now().UTC()
	if err := db.UpdateTaskMemory(ctx, f.task.ID, turn, now, nil, func(m *domain.TaskMemory) (*domain.TaskGoalChange, error) {
		m.OpenQuestions = []string{"A decision before the edit"}
		m.Writes.OpenQuestions = &domain.MemoryWrite{TurnID: turn.ID, At: now}
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, created := range []string{timeString(now.Add(time.Minute)), ""} {
		if _, err := db.db.ExecContext(ctx, `INSERT INTO task_goal_events(id,task_id,turn_id,goal_after,change_type,reason,created_at) VALUES(?,?,?,?,?,?,?)`, domain.NewID("goal"), f.task.ID, turn.ID, "revision", "revise", "fixture", created); err != nil {
			t.Fatal(err)
		}
	}
	full, err := db.TaskMemory(ctx, f.task.ID)
	if err != nil || full.Project(f.task, []domain.Turn{turn}, domain.MemoryFacts{}).View.OpenQuestions != domain.MemoryReviewNeeded {
		t.Fatal("expected review", err)
	}
	cards, err := db.CurrentTaskStateCards(ctx, []string{f.task.ID}, nil)
	if err != nil || len(cards) != 1 || cards[f.task.ID].NeedsDecision() {
		t.Fatalf("lost valid revision: %+v %v", cards, err)
	}
}
