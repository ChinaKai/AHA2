package domain

import (
	"testing"
	"time"
)

func TestMemoryProjectionTurnBoundaries(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	task := Task{ID: "fixture", Status: TaskActive}
	last := Turn{ID: "done", AgentID: "main", Status: TurnSucceeded, Sequence: 1, FinishedAt: at}
	turns := []Turn{last,
		{ID: "sub", AgentID: "sub-001", Status: TurnSucceeded, Sequence: 2, FinishedAt: at},
		{ID: "invalid", AgentID: "main", Status: TurnFailed, Sequence: 3},
		{ID: "active", AgentID: "main", Status: TurnRunning, Sequence: 4, FinishedAt: at},
		{ID: "other", TaskID: "other", AgentID: "main", Status: TurnSucceeded, Sequence: 5, FinishedAt: at}}
	for _, tc := range []struct {
		writer, state string
		stale         bool
	}{
		{"done", MemoryCurrent, false}, {"active", MemoryCurrent, false}, {"older", MemoryReviewNeeded, true},
	} {
		w := &MemoryWrite{TurnID: tc.writer, At: at}
		m := TaskMemory{NextSteps: []string{"step"}, Writes: MemoryWrites{Last: w, NextSteps: w}}
		v := m.Project(task, turns, MemoryFacts{}).View
		if v.LastMain == nil || v.LastMain.ID != "done" || v.CurrentMain == nil || v.CurrentMain.ID != "active" || v.NextSteps != tc.state || v.Stale != tc.stale {
			t.Fatalf("writer %s: %+v", tc.writer, v)
		}
	}
	for _, status := range []TurnStatus{TurnInterrupted, TurnFailed, TurnBlocked} {
		last.Status = status
		w := &MemoryWrite{TurnID: last.ID, At: at}
		m := TaskMemory{Writes: MemoryWrites{Last: w, OpenQuestions: w}, OpenQuestions: []string{"still open?"}}
		v := m.Project(task, []Turn{last}, MemoryFacts{}).View
		if v.Stale || v.OpenQuestions != MemoryReviewNeeded || v.LastMain.Status != status {
			t.Fatalf("%s: %+v", status, v)
		}
	}
	v := TaskMemory{}.Project(task, []Turn{last}, MemoryFacts{}).View
	if !v.Stale || v.Status != MemoryMissing || v.NextSteps != MemoryMissing {
		t.Fatalf("unwritten card: %+v", v)
	}
}

func TestMemoryProjectionLegacyAndMirror(t *testing.T) {
	at := time.Now().UTC()
	card := TaskMemory{
		CurrentGoal: "old v1", Status: "v2 tested", StatusTurnID: "old", StatusUpdatedAt: at,
		NextSteps: []string{"ship"}, Constraints: []TaskMemoryNote{{Text: "keep this"}},
		View: &MemoryView{MemoryFacts: MemoryFacts{Merge: &MemoryMerge{Commits: 8}}},
	}
	task := Task{ID: PetTaskID, Status: TaskActive, CurrentGoal: "custom v1", ReadOnly: true}
	got := card.Project(task, nil, MemoryFacts{})
	if got.CurrentGoal != "custom v1" || !got.View.PetGoal || got.View.Merge != nil || got.View.NextSteps != MemoryUnknown || got.View.Status != MemoryUnknown || got.Writes.Status != nil {
		t.Fatalf("fabricated provenance or goal: %+v %+v", got, got.View)
	}
	card.GoalHistory = make([]TaskGoalChange, 20)
	got = card.Project(task, nil, MemoryFacts{})
	if got.View.NextSteps != MemoryHistory || len(got.Constraints) != 1 || got.Constraints[0].Text != "keep this" || !got.Constraints[0].CreatedAt.IsZero() {
		t.Fatal("truncated mirror lost constraints or restored actions")
	}
	card.GoalHistory = nil
	for _, status := range []TaskStatus{TaskCompleted, TaskCancelled} {
		task.Status = status
		got = card.Project(task, nil, MemoryFacts{})
		if got.View.NextSteps != MemoryHistory || len(got.NextSteps) != 1 || got.View.Merge != nil || got.View.Review != nil {
			t.Fatal("closure fabricated evidence or lost history")
		}
	}
}

func TestMemoryProjectionEvidenceDoesNotResolveAnUnlinkedStep(t *testing.T) {
	at := time.Now().UTC()
	w := &MemoryWrite{TurnID: "turn", At: at}
	m := TaskMemory{NextSteps: []string{"review next"}, Writes: MemoryWrites{NextSteps: w, Last: w}}
	turn := Turn{ID: w.TurnID, AgentID: "main", Status: TurnSucceeded, FinishedAt: at}
	facts := MemoryFacts{Review: &MemoryReview{TaskID: "linked", Verdict: "APPROVE", At: at.Add(time.Minute)}}
	got := m.Project(Task{Status: TaskActive}, []Turn{turn}, facts)
	if got.View.NextSteps != MemoryReviewNeeded || len(got.NextSteps) != 1 || got.View.Merge != nil {
		t.Fatalf("unexpected resolution: %+v", got)
	}
}
