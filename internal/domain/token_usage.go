package domain

import "encoding/json"

// TokenUsage holds consumption counters. The two cache-read keys are aliases:
// keep both until session aggregation has finished, then use the first
// positive value, as in the original context metrics.
type TokenUsage struct {
	Input, CachedInput, CacheRead, CacheWrite, Output, Reasoning, ReportedTotal float64
}

func ReadTokenUsage(usage map[string]any) TokenUsage {
	return TokenUsage{
		Input: UsageNumber(usage, "input_tokens"), CachedInput: UsageNumber(usage, "cached_input_tokens"),
		CacheRead: UsageNumber(usage, "cache_read_input_tokens"), CacheWrite: UsageNumber(usage, "cache_creation_input_tokens"),
		Output: UsageNumber(usage, "output_tokens"), Reasoning: UsageNumber(usage, "reasoning_output_tokens"),
		ReportedTotal: UsageNumber(usage, "total_tokens"),
	}
}

func (u *TokenUsage) Add(other TokenUsage) {
	u.adjust(other, 1)
}

func (u *TokenUsage) Subtract(other TokenUsage) {
	u.adjust(other, -1)
}

func (u *TokenUsage) adjust(other TokenUsage, direction int64) {
	scale := float64(direction)
	u.Input += other.Input * scale
	u.CachedInput += other.CachedInput * scale
	u.CacheRead += other.CacheRead * scale
	u.CacheWrite += other.CacheWrite * scale
	u.Output += other.Output * scale
	u.Reasoning += other.Reasoning * scale
	u.ReportedTotal += other.ReportedTotal * scale
}

func (u TokenUsage) CacheReadTokens() float64 {
	if u.CachedInput > 0 {
		return u.CachedInput
	}
	return u.CacheRead
}

// SessionSumsTurns distinguishes providers whose context snapshot contains
// only the latest turn. DSH keeps its own context snapshot but sums task usage.
func SessionSumsTurns(backend string) bool {
	return backend == "claude" || backend == "agy"
}

func (u TokenUsage) usesSeparateCacheInput(backend string) bool {
	return SessionSumsTurns(backend) || backend == "dsh" || (backend == "" && (u.CacheRead > 0 || u.CacheWrite > 0))
}

func (u TokenUsage) UncachedInput(backend string) float64 {
	if u.usesSeparateCacheInput(backend) {
		return u.Input
	}
	if uncached := u.Input - u.CacheReadTokens() - u.CacheWrite; uncached > 0 {
		return uncached
	}
	return 0
}

func (u TokenUsage) Total(backend string) float64 {
	if backend == "dsh" && u.ReportedTotal > 0 {
		return u.ReportedTotal
	}
	total := u.Input + u.Output
	if u.usesSeparateCacheInput(backend) {
		total += u.CacheReadTokens() + u.CacheWrite
		return total
	}
	if minTotal := u.UncachedInput(backend) + u.CacheReadTokens() + u.CacheWrite + u.Output; minTotal > total {
		return minTotal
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
