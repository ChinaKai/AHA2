package domain

import "strings"

// ClaudeOneMillionWindow is the context size at which Claude Code needs the
// "[1m]" marker on a gateway-routed model to budget the 1M variant.
const ClaudeOneMillionWindow int64 = 1_000_000

// claudeOneMillionMarker is Claude Code's own CLI convention for the 1M-token
// variant of a model. It belongs to the CLI invocation, not to the model id an
// upstream gateway knows.
const claudeOneMillionMarker = "[1m]"

// HasClaudeOneMillionMarker reports whether a model name carries the "[1m]"
// marker, in any letter case.
func HasClaudeOneMillionMarker(model string) bool {
	return strings.Contains(strings.ToLower(model), claudeOneMillionMarker)
}

// StripClaudeOneMillionMarker removes every trailing "[1m]" marker (any case,
// with any surrounding whitespace) so the name matches the id the upstream
// gateway serves: "glm-5.4[1m] [1M]" becomes "glm-5.4". Stored models may still
// carry a marker the operator typed by hand; Claude requests sent straight to
// the gateway must not include it. A name that is only markers becomes "",
// which callers must reject rather than send.
func StripClaudeOneMillionMarker(model string) string {
	trimmed := strings.TrimSpace(model)
	for strings.HasSuffix(strings.ToLower(trimmed), claudeOneMillionMarker) {
		trimmed = strings.TrimSpace(trimmed[:len(trimmed)-len(claudeOneMillionMarker)])
	}
	return trimmed
}

// ClaudeOneMillionModel returns the name Claude Code should be invoked with for
// a gateway-routed model: contextWindow at or above 1M adds the "[1m]" marker,
// unless the name is empty or already carries one. Otherwise the name is
// returned unchanged.
//
// It only shapes the per-run CLI argument. Stored model names stay clean so
// health checks and protocol probes send the gateway's real id.
func ClaudeOneMillionModel(model string, contextWindow int64) string {
	if contextWindow < ClaudeOneMillionWindow || strings.TrimSpace(model) == "" || HasClaudeOneMillionMarker(model) {
		return model
	}
	return strings.TrimSpace(model) + claudeOneMillionMarker
}
