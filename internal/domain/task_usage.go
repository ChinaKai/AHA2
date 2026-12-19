package domain

import (
	"cmp"
	"slices"
	"time"
)

type UsageTotals struct {
	UncachedInput float64 `json:"uncached_input_tokens"`
	CacheRead     float64 `json:"cache_read_tokens"`
	CacheWrite    float64 `json:"cache_write_tokens"`
	Output        float64 `json:"output_tokens"`
	Reasoning     float64 `json:"reasoning_output_tokens"`
	Total         float64 `json:"total_tokens"`
}

func (u *UsageTotals) add(c TokenUsage, backend string) {
	u.UncachedInput += c.UncachedInput(backend)
	u.CacheRead += c.CacheReadTokens()
	u.CacheWrite += c.CacheWrite
	u.Output += c.Output
	u.Reasoning += c.Reasoning
	u.Total += c.Total(backend)
}

type UsageModel struct {
	Backend   string `json:"backend"`
	ModelID   string `json:"model_id"`
	ModelName string `json:"model_name"`
	WireModel string `json:"wire_model"`
}

type UsageGroup struct {
	UsageTotals
	*UsageModel
	AgentID   string  `json:"agent_id,omitempty"`
	TurnCount int     `json:"turn_count"`
	Share     float64 `json:"share"`
}

type Throughput struct {
	StartupMS     int64   `json:"startup_ms"`
	ModelActiveMS int64   `json:"model_active_ms"`
	ToolWaitMS    int64   `json:"tool_wait_ms"`
	EffectiveMS   int64   `json:"effective_ms"`
	ModelTPS      float64 `json:"model_tps"`
	EffectiveTPS  float64 `json:"effective_tps"`
	Basis         string  `json:"basis,omitempty"`
	Estimated     bool    `json:"estimated,omitempty"`
}

func spanMS(start, end time.Time) int64 {
	if start.IsZero() || end.IsZero() {
		return 0
	}
	return max(0, end.Sub(start).Milliseconds())
}

func (p *Throughput) rates(modelOutput, effectiveOutput float64) {
	if p.EffectiveMS > 0 && effectiveOutput > 0 {
		p.EffectiveTPS = 1000 * effectiveOutput / float64(p.EffectiveMS)
		p.Basis = "effective"
	}
	if p.ModelActiveMS > 0 && modelOutput > 0 {
		p.ModelTPS = 1000 * modelOutput / float64(p.ModelActiveMS)
		p.Basis = "model"
	}
}

func (turn Turn) FinalThroughput() Throughput {
	p := Throughput{
		StartupMS:     spanMS(turn.StartedAt, turn.FirstEventAt),
		ModelActiveMS: int64(UsageNumber(turn.Usage, "model_active_ms")),
		ToolWaitMS:    int64(UsageNumber(turn.Usage, "tool_wait_ms")),
		EffectiveMS:   spanMS(turn.FirstEventAt, turn.BackendFinishedAt),
	}
	if api := int64(UsageNumber(turn.Usage, "duration_api_ms")); api > 0 {
		p.ModelActiveMS = api
	}
	output := UsageNumber(turn.Usage, "output_tokens")
	p.rates(output, output)
	return p
}

func LiveThroughput(activeMS, waitMS int64, output float64) Throughput {
	p := Throughput{Estimated: true, ModelActiveMS: activeMS, ToolWaitMS: waitMS}
	p.rates(output, 0)
	return p
}

type TaskUsageSummary struct {
	UsageTotals
	Throughput
	CacheHitRatio float64       `json:"cache_hit_ratio"`
	ByModel       []*UsageGroup `json:"by_model"`
	ByAgent       []*UsageGroup `json:"by_agent"`
	Current       *Throughput   `json:"current,omitempty"`
}

type TaskUsageAccumulator struct {
	summary                      TaskUsageSummary
	models                       map[UsageModel]*UsageGroup
	agents                       map[string]*UsageGroup
	modelOutput, effectiveOutput float64
}

// Add a settled turn, or a legacy session snapshot (no turn ID). Normalize
// cache aliases before combining providers. Reasoning is a subset of output.
func (a *TaskUsageAccumulator) Add(turn Turn, model UsageModel) {
	c := ReadTokenUsage(turn.Usage)
	if c.Total(model.Backend) <= 0 {
		return
	}
	if a.models == nil {
		a.models = make(map[UsageModel]*UsageGroup)
		a.agents = make(map[string]*UsageGroup)
	}
	s := &a.summary
	s.UsageTotals.add(c, model.Backend)
	agent := a.agents[turn.AgentID]
	if agent == nil {
		agent = &UsageGroup{AgentID: turn.AgentID}
		a.agents[turn.AgentID] = agent
	}
	agent.add(c, model.Backend)
	if turn.ID != "" {
		agent.TurnCount++
	}
	for key, part := range splitModelUsage(turn.Usage, model, c) {
		group := a.models[key]
		if group == nil {
			group = &UsageGroup{UsageModel: &key}
			a.models[key] = group
		}
		group.add(part, key.Backend)
		if turn.ID != "" {
			group.TurnCount++
		}
	}
	if c.Output <= 0 {
		return
	}
	p := turn.FinalThroughput()
	s.StartupMS += p.StartupMS
	s.ToolWaitMS += p.ToolWaitMS
	// Each rate uses only outputs covered by its own clock. Never average
	// per-turn rates or divide historical output by just the modern windows.
	if p.ModelActiveMS > 0 {
		s.ModelActiveMS += p.ModelActiveMS
		a.modelOutput += c.Output
	}
	if p.EffectiveMS > 0 {
		s.EffectiveMS += p.EffectiveMS
		a.effectiveOutput += c.Output
	}
}

func splitModelUsage(usage map[string]any, model UsageModel, total TokenUsage) map[UsageModel]TokenUsage {
	parts, _ := usage["model_usage"].(map[string]any)
	result := make(map[UsageModel]TokenUsage)
	remaining := total
	for name, value := range parts {
		raw, _ := value.(map[string]any)
		part := ReadTokenUsage(raw)
		if name == "" || part.Total(model.Backend) <= 0 {
			continue
		}
		key := UsageModel{Backend: model.Backend, ModelID: name, ModelName: name, WireModel: name}
		if name == model.WireModel {
			key = model
		}
		result[key] = part
		remaining.Subtract(part)
	}
	// Partial reports leave the remainder with the configured model. If the
	// provider contradicts its own counters, never count a turn twice.
	if remaining.Input < 0 || remaining.Output < 0 || remaining.CacheRead < 0 || remaining.CachedInput < 0 || remaining.CacheWrite < 0 {
		return map[UsageModel]TokenUsage{model: total}
	}
	if remaining.Total(model.Backend) > 0 || remaining.Reasoning > 0 {
		part := result[model]
		part.Add(remaining)
		result[model] = part
	}
	return result
}

func usageGroups[K comparable](groups map[K]*UsageGroup, total float64) []*UsageGroup {
	rows := make([]*UsageGroup, 0, len(groups))
	for _, g := range groups {
		if total > 0 {
			g.Share = g.Total / total
		}
		rows = append(rows, g)
	}
	slices.SortFunc(rows, func(a, b *UsageGroup) int {
		if n := cmp.Compare(b.Total, a.Total); n != 0 {
			return n
		}
		if a.UsageModel == nil {
			return cmp.Compare(a.AgentID, b.AgentID)
		}
		return cmp.Or(cmp.Compare(a.Backend, b.Backend), cmp.Compare(a.ModelID, b.ModelID), cmp.Compare(a.WireModel, b.WireModel))
	})
	return rows
}

func (a *TaskUsageAccumulator) Summary() TaskUsageSummary {
	s := a.summary
	if input := s.UncachedInput + s.CacheRead + s.CacheWrite; input > 0 {
		s.CacheHitRatio = s.CacheRead / input
	}
	s.ByModel = usageGroups(a.models, s.Total)
	s.ByAgent = usageGroups(a.agents, s.Total)
	s.rates(a.modelOutput, a.effectiveOutput)
	return s
}
