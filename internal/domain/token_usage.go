package domain

import "encoding/json"

// TokenUsage holds consumption counters. The two cache-read keys are aliases:
// keep both until session aggregation has finished, then use the first
// positive value, as in the original context metrics.
type TokenUsage struct {
	Input, CachedInput, CacheRead, CacheWrite, Output, Reasoning, ReportedTotal float64
	Fields                                                                      int64
}

func ReadTokenUsage(usage map[string]any) TokenUsage {
	var result TokenUsage
	for key, counter := range map[string]*float64{
		"input_tokens": &result.Input, "cached_input_tokens": &result.CachedInput,
		"cache_read_input_tokens": &result.CacheRead, "cache_creation_input_tokens": &result.CacheWrite,
		"output_tokens": &result.Output, "reasoning_output_tokens": &result.Reasoning,
	} {
		if _, ok := usage[key]; ok {
			result.Fields++
			*counter = UsageNumber(usage, key)
		}
	}
	result.ReportedTotal = UsageNumber(usage, "total_tokens")
	return result
}

func (u *TokenUsage) Add(other TokenUsage) {
	u.Input += other.Input
	u.CachedInput += other.CachedInput
	u.CacheRead += other.CacheRead
	u.CacheWrite += other.CacheWrite
	u.Output += other.Output
	u.Reasoning += other.Reasoning
	u.ReportedTotal += other.ReportedTotal
	u.Fields += other.Fields
}

func (u TokenUsage) CacheReadTokens() float64 {
	if u.CachedInput > 0 {
		return u.CachedInput
	}
	return u.CacheRead
}

func (u TokenUsage) Total(backend string) float64 {
	if backend == "dsh" && u.ReportedTotal > 0 {
		return u.ReportedTotal
	}
	total := u.Input + u.Output
	if backend == "claude" || backend == "dsh" {
		total += u.CacheReadTokens()
	}
	return total
}

func UsageNumber(usage map[string]any, key string) float64 {
	switch value := usage[key].(type) {
	case float64:
		return value
	case int:
		return float64(value)
	case int64:
		return float64(value)
	case json.Number:
		result, _ := value.Float64()
		return result
	default:
		return 0
	}
}
