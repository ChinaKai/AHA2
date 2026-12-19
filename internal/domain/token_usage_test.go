package domain

import "testing"

func TestTokenUsageTotalAndUncachedConsistency(t *testing.T) {
	t.Parallel()

	// Claude reports non-cached input_tokens separately from cache read and
	// cache creation (write). Total must include CacheWrite so Total >= Cached
	// always holds even on heavily cached long sessions.
	claude := ReadTokenUsage(map[string]any{
		"input_tokens":                float64(420_000),
		"cache_read_input_tokens":     float64(1_020_000_000),
		"cache_creation_input_tokens": float64(30_128_763),
		"output_tokens":               float64(2_800_000),
	})
	cached := claude.CacheReadTokens() + claude.CacheWrite
	total := claude.Total("claude")
	uncached := claude.UncachedInput("claude")
	if uncached != 420_000 {
		t.Fatalf("claude uncached = %v, want 420000", uncached)
	}
	if total < cached {
		t.Fatalf("claude total (%v) < cached (%v)", total, cached)
	}
	if want := uncached + cached + claude.Output; total != want {
		t.Fatalf("claude total = %v, want uncached+cached+output = %v", total, want)
	}

	// Codex includes cached_input_tokens inside input_tokens.
	codex := ReadTokenUsage(map[string]any{
		"input_tokens":        float64(1_000),
		"cached_input_tokens": float64(800),
		"output_tokens":       float64(100),
	})
	if got := codex.UncachedInput("codex"); got != 200 {
		t.Fatalf("codex uncached = %v, want 200", got)
	}
	if got := codex.Total("codex"); got != 1_100 {
		t.Fatalf("codex total = %v, want 1100", got)
	}
	if want := codex.UncachedInput("codex") + codex.CacheReadTokens() + codex.CacheWrite + codex.Output; codex.Total("codex") != want {
		t.Fatalf("codex formula mismatch: total=%v, sum=%v", codex.Total("codex"), want)
	}

	// DSH preserves explicit reported total when present, and sums separate
	// cache write tokens when falling back to component counters.
	dshReported := ReadTokenUsage(map[string]any{
		"input_tokens": float64(10), "output_tokens": float64(2), "total_tokens": float64(15),
	})
	if got := dshReported.Total("dsh"); got != 15 {
		t.Fatalf("dsh reported total = %v, want 15", got)
	}
	dshComponents := ReadTokenUsage(map[string]any{
		"input_tokens": float64(10), "cached_input_tokens": float64(8),
		"cache_creation_input_tokens": float64(4), "output_tokens": float64(3),
	})
	if got := dshComponents.Total("dsh"); got != 25 {
		t.Fatalf("dsh component total = %v, want 25", got)
	}

	// Agy (ACP) can report cachedWriteTokens -> cache_creation_input_tokens.
	// Case 1: inclusive input_tokens covering both cache read and cache write.
	agyInclusive := ReadTokenUsage(map[string]any{
		"input_tokens":                float64(1_500),
		"cached_input_tokens":         float64(800),
		"cache_creation_input_tokens": float64(500),
		"output_tokens":               float64(100),
	})
	agyInclusiveCached := agyInclusive.CacheReadTokens() + agyInclusive.CacheWrite
	if got := agyInclusive.UncachedInput("agy"); got != 200 {
		t.Fatalf("agy inclusive uncached = %v, want 200", got)
	}
	if got := agyInclusive.Total("agy"); got != 1_600 || got < agyInclusiveCached {
		t.Fatalf("agy inclusive total = %v, cached = %v, want 1600", got, agyInclusiveCached)
	}
	if want := agyInclusive.UncachedInput("agy") + agyInclusiveCached + agyInclusive.Output; agyInclusive.Total("agy") != want {
		t.Fatalf("agy inclusive formula mismatch: total=%v, sum=%v", agyInclusive.Total("agy"), want)
	}

	// Case 2: cache_creation_input_tokens reported outside input_tokens so
	// input_tokens < cached_read + cache_write. Total must never fall below cached.
	agyOverflow := ReadTokenUsage(map[string]any{
		"input_tokens":                float64(1_000),
		"cached_input_tokens":         float64(800),
		"cache_creation_input_tokens": float64(500),
		"output_tokens":               float64(100),
	})
	agyOverflowCached := agyOverflow.CacheReadTokens() + agyOverflow.CacheWrite
	if got := agyOverflow.UncachedInput("agy"); got != 0 {
		t.Fatalf("agy overflow uncached = %v, want 0", got)
	}
	if got := agyOverflow.Total("agy"); got < agyOverflowCached || got != 1_400 {
		t.Fatalf("agy overflow total = %v, cached = %v, want 1400 (>= cached)", got, agyOverflowCached)
	}
	if want := agyOverflow.UncachedInput("agy") + agyOverflowCached + agyOverflow.Output; agyOverflow.Total("agy") != want {
		t.Fatalf("agy overflow formula mismatch: total=%v, sum=%v", agyOverflow.Total("agy"), want)
	}
}
