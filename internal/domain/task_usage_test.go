package domain

import (
	"math"
	"testing"
	"time"
)

func TestTaskUsageModelSwitchAndRates(t *testing.T) {
	var history TaskUsageAccumulator
	start := time.Unix(100, 0)
	turn := Turn{ID: "1", AgentID: "main", StartedAt: start, FirstEventAt: start.Add(time.Second), BackendFinishedAt: start.Add(5 * time.Second),
		Usage: map[string]any{"input_tokens": 80, "cached_input_tokens": 50, "output_tokens": 20, "reasoning_output_tokens": 6, "total_tokens": 99000}}
	p := turn.FinalThroughput()
	if p.Basis != "effective" || p.EffectiveTPS != 5 || p.ModelTPS != 0 {
		t.Fatal(p)
	}
	history.Add(turn, UsageModel{Backend: "codex", ModelID: "old"})
	turn.ID, turn.AgentID = "2", "sub"
	turn.Usage = map[string]any{"input_tokens": 30, "cache_read_input_tokens": 10, "cache_creation_input_tokens": 20, "output_tokens": 40,
		"duration_api_ms": 2000, "model_active_ms": 2500, "tool_wait_ms": 1500, "longest_tool": "inbox_wait (ignored)", "longest_tool_ms": 1300,
		"model_usage": map[string]any{
			"alpha": map[string]any{"input_tokens": 30, "output_tokens": 20, "cache_read_input_tokens": 10, "cache_creation_input_tokens": 20},
			"beta":  map[string]any{"output_tokens": 20},
		}}
	p = turn.FinalThroughput()
	if p.Basis != "model" || p.ModelTPS != 20 || p.EffectiveTPS != 10 || p.ToolWaitMS != 1500 {
		t.Fatal(p)
	}
	history.Add(turn, UsageModel{Backend: "claude", ModelID: "new", WireModel: "alpha"})
	s := history.Summary()
	if s.LongestTool != "inbox_wait" || s.LongestToolMS != 1300 {
		t.Fatalf("longest wait %+v", s.Throughput)
	}
	if s.Total != 200 || s.UncachedInput != 60 || s.CacheRead != 60 || s.CacheWrite != 20 || s.Output != 60 || s.Reasoning != 6 || s.CacheHitRatio != 60.0/140 ||
		s.ModelTPS != 20 || s.EffectiveTPS != 7.5 || s.StartupMS != 2000 || s.Basis != "model" {
		t.Fatalf("totals=%+v", s)
	}
	if len(s.ByModel) != 3 || s.ByModel[0].ModelID != "old" || s.ByModel[1].ModelID != "new" || s.ByModel[2].WireModel != "beta" || s.ByModel[2].Total != 20 ||
		len(s.ByAgent) != 2 || s.ByAgent[1].AgentID != "sub" || s.ByAgent[1].Share != 0.5 {
		t.Fatalf("groups=%+v", s)
	}
	for _, groups := range [][]*UsageGroup{s.ByModel, s.ByAgent} {
		sum := 0.0
		for _, g := range groups {
			sum += g.Share
			if g.TurnCount != 1 {
				t.Fatal(g)
			}
		}
		if math.Abs(sum-1) > 1e-9 {
			t.Fatalf("share sum=%v", sum)
		}
	}
}

func TestThroughputEmptyAndLive(t *testing.T) {
	p := Turn{Usage: map[string]any{"output_tokens": 30}}.FinalThroughput()
	if p.Basis != "" || p.EffectiveTPS != 0 || p.Estimated {
		t.Fatal(p)
	}
	if p := LiveThroughput(0, 100, 10); !p.Estimated || p.ModelTPS != 0 || p.Basis != "" {
		t.Fatal(p)
	}
	if p := LiveThroughput(2000, 100, 15); !p.Estimated || p.ModelTPS != 7.5 || p.EffectiveMS != 2100 || p.Basis != "model" {
		t.Fatal(p)
	}
}

func TestTaskUsageRejectsNegativeReasoningRemainder(t *testing.T) {
	model := UsageModel{Backend: "claude", ModelID: "default"}
	usage := map[string]any{"output_tokens": 10, "reasoning_output_tokens": 1, "model_usage": map[string]any{"other": map[string]any{"output_tokens": 8, "reasoning_output_tokens": 2}}}
	counters := ReadTokenUsage(usage)
	if parts := splitModelUsage(usage, model, counters); len(parts) != 1 || parts[model] != counters {
		t.Fatalf("parts=%v", parts)
	}
}

func TestSnapshotUsageRetryWithPartialTiming(t *testing.T) {
	// The first 50 tokens were generated before retry, with no model clock.
	// The retry reports all 100 since the original session baseline.
	var observed UsageObservations
	observed.Observe(Turn{ID: "failed", Status: TurnFailed, Usage: map[string]any{"output_tokens": 50}})
	observed.Observe(Turn{ID: "retry", Status: TurnSucceeded, Usage: map[string]any{"output_tokens": 100, "model_active_ms": 1000}})
	var a TaskUsageAccumulator
	a.AddUsage(Turn{AgentID: "main", Usage: map[string]any{"output_tokens": 100}}, UsageModel{Backend: "codex"}, observed)
	s := a.Summary()
	if s.Output != 100 || s.ModelTPS != 50 || s.ModelActiveMS != 1000 || s.ByAgent[0].TurnCount != 2 {
		t.Fatalf("summary=%+v", s)
	}
}
