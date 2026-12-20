package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestTaskDetailIncludesLifetimeUsage(t *testing.T) {
	f := newTaskDetailFixture(t, true)
	sections := getTaskDetailSections(t, f)
	var task domain.Task
	if err := json.Unmarshal(sections["task"], &task); err != nil {
		t.Fatal(err)
	}
	var summary struct {
		Total  int `json:"total_tokens"`
		Models []struct {
			Name  string  `json:"model_name"`
			Share float64 `json:"share"`
		} `json:"by_model"`
		Agents []struct {
			ID string `json:"agent_id"`
		} `json:"by_agent"`
	}
	if err := json.Unmarshal(sections["usage_summary"], &summary); err != nil {
		t.Fatal(err)
	}
	if task.TotalTokens != 100 || summary.Total != 100 || len(summary.Models) != 1 || summary.Models[0].Name != "Model" || summary.Models[0].Share != 1 || len(summary.Agents) != 1 || summary.Agents[0].ID != "main" {
		t.Fatalf("total=%d summary=%+v", task.TotalTokens, summary)
	}
}

func TestAgyTaskTotalsAcrossTurns(t *testing.T) {
	var turns []domain.Turn
	for i, c := range [][3]int{{33417, 94419, 5008}, {35261, 536245, 8135}, {8909, 169416, 760}} {
		turns = append(turns, domain.Turn{BackendSessionID: "a", Sequence: i + 1, Usage: map[string]any{"input_tokens": c[0], "cached_input_tokens": c[1], "output_tokens": c[2]}})
	}
	if total := taskTotalTokens(turns, []domain.BackendSession{{ID: "a", Backend: "agy", ContextUsageJSON: `{"input_tokens":8909,"cached_input_tokens":169416,"output_tokens":760}`}}, nil); total != 891570 {
		t.Fatal(total)
	}
}

func TestTaskUsageCodexRetryMatchesContextAndList(t *testing.T) {
	f := newTaskDetailFixture(t, false)
	ctx := t.Context()
	snap, err := f.database.RuntimeSnapshot(ctx, f.task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	snap.ID, snap.Backend = "codex-snap", "codex"
	if err := f.database.CreateRuntimeSnapshot(ctx, snap); err != nil {
		t.Fatal(err)
	}
	session := domain.BackendSession{ID: "codex", TaskID: f.task.ID, AgentID: "main", WorkspaceID: f.task.WorkspaceID, ModelID: snap.ModelID, Backend: "codex", Status: "active"}
	for _, step := range []struct {
		status        domain.TurnStatus
		input, output int
		snapshot      string
	}{
		{domain.TurnSucceeded, 1000, 100, `{"input_tokens":1000,"output_tokens":100}`},
		{domain.TurnInterrupted, 500, 50, ""},
		{domain.TurnSucceeded, 1200, 100, `{"input_tokens":2200,"output_tokens":200}`},
	} {
		now := time.Now().UTC()
		msg := domain.Message{ID: domain.NewID("message"), TaskID: f.task.ID, Role: "user", Sender: "owner", Content: "sample", CreatedAt: now}
		round := domain.TaskRound{ID: domain.NewID("round"), TaskID: f.task.ID, InputMessageID: msg.ID, Status: domain.RoundCompleted, CreatedAt: now, StartedAt: now, FinishedAt: now}
		turn := domain.Turn{ID: domain.NewID("turn"), TaskID: f.task.ID, AgentID: "main", InputMessageID: msg.ID, Status: domain.TurnRunning, BackendSessionID: session.ID, RuntimeConfigSnapshotID: snap.ID, QueuedAt: now, StartedAt: now}
		_, turn, err = f.database.CreateMessageRoundAndTurn(ctx, msg, round, turn)
		if err != nil {
			t.Fatal(err)
		}
		turn.Status, turn.FinishedAt = step.status, now
		turn.Usage = map[string]any{"input_tokens": step.input, "output_tokens": step.output, "model_active_ms": 1000}
		if step.snapshot == "" {
			err = f.database.UpdateTurn(ctx, turn, domain.TurnRunning)
		} else {
			session.ContextUsageJSON = step.snapshot
			err = f.database.FinishTurn(ctx, turn, domain.TurnRunning, session, false)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	sections := getTaskDetailSections(t, f)
	var task domain.Task
	var summary domain.TaskUsageSummary
	if err := json.Unmarshal(sections["task"], &task); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(sections["usage_summary"], &summary); err != nil {
		t.Fatal(err)
	}
	totals, err := f.database.TaskListTokenTotals(ctx, []string{f.task.ID})
	if err != nil {
		t.Fatal(err)
	}
	response := requestJSON(t, f.client, http.MethodGet, f.server.URL+"/api/v1/tasks/"+f.task.ID+"/agents/main/context", nil, "")
	defer response.Body.Close()
	var panel struct {
		Context struct {
			Metrics domain.UsageTotals `json:"metrics"`
		} `json:"context"`
	}
	if err := json.NewDecoder(response.Body).Decode(&panel); err != nil {
		t.Fatal(err)
	}
	if task.TotalTokens != 2400 || summary.Total != 2400 || totals[f.task.ID] != 2400 || panel.Context.Metrics.Total != 2400 || summary.Output != 200 || summary.ModelTPS != 200.0/3 {
		t.Fatalf("detail=%d summary=%+v list=%v context=%+v", task.TotalTokens, summary, totals, panel.Context.Metrics)
	}
}
