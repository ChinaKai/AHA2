package httpapi

import (
	"encoding/json"
	"testing"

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
