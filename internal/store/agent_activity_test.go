package store

import (
	"database/sql"
	"reflect"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestAgentActivitySkipsTerminalHistory(t *testing.T) {
	f := newHistoryFixture(t)
	for _, query := range []string{hasActiveAgentTurn, "SELECT " + turnColumns + latestActiveAgentTurn} {
		plan := strings.Join(explainQueryPlan(t, f.database, query, f.task.ID, "main"), "\n")
		if !strings.Contains(plan, "idx_turns_one_active_agent") {
			t.Errorf("active check visits terminal history: %s", plan)
		}
	}
	plan := strings.Join(explainQueryPlan(t, f.database, liveInboxPreviewSQL, f.task.ID, "main"), "\n")
	if !strings.Contains(plan, "idx_agent_inbox_pending (task_id=? AND target_agent_id=? AND status=?)") {
		t.Errorf("preview visits processed history: %s", plan)
	}

	// Imported or recovering tasks may have several open Rounds and a
	// newer terminal Turn. A different Agent must not affect the answer.
	check := func(want domain.Turn) {
		t.Helper()
		has, err := f.database.HasActiveTurnForAgent(f.ctx, f.task.ID, "main")
		if err != nil || has != (want.ID != "") {
			t.Fatalf("active=%v, err=%v, want %q", has, err, want.ID)
		}
		got, err := f.database.ActiveTurnForAgent(f.ctx, f.task.ID, "main")
		status := string(want.Status)
		if want.ID == "" {
			status = "idle"
			if err != sql.ErrNoRows {
				t.Fatalf("idle lookup: %v", err)
			}
		} else if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("active Turn=%q, err=%v, want %q with all fields", got.ID, err, want.ID)
		}
		snapshot, err := f.database.AgentLiveInboxSnapshot(f.ctx, f.task.ID, "main")
		if err != nil || snapshot.TurnStatus != status {
			t.Fatalf("snapshot status=%q, err=%v, want %q", snapshot.TurnStatus, err, status)
		}
	}
	f.turn("other", "sub-001", "a", domain.TurnRunning, nil)
	f.turn("old", "main", "old", domain.TurnSucceeded, nil)
	check(domain.Turn{})
	for _, status := range []domain.TurnStatus{domain.TurnQueued, domain.TurnPreparing, domain.TurnStarting, domain.TurnRunning, domain.TurnWaiting} {
		name := string(status)
		active := f.turn(name, "main", "round-"+name, status, nil)
		latest := f.turn("last-"+name, "main", "done-"+name, domain.TurnSucceeded, func(item *domain.Turn) { item.Generation = 12 })
		check(active)
		scheduled, err := f.database.LatestTurnForScheduling(f.ctx, f.task.ID, "main")
		if err != nil || scheduled.Generation != latest.Generation || scheduled.Status != latest.Status || scheduled.Result != latest.Result || scheduled.PromptSnapshot != "" {
			t.Fatalf("incorrect scheduling projection for %q: %v", latest.ID, err)
		}
	}
}
