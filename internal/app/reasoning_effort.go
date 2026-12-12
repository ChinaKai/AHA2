package app

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Model catalogs, not AHA, decide which reasoning tiers exist: Codex 0.177
// treats model_reasoning_effort as an open, model-advertised string, and newer
// models add tiers above max (ultra, persistent). Owner-facing pet tools
// therefore validate the shape of the value and, when the selected model
// declares its tiers, membership in that list, instead of a fixed enum.

// reasoningEffortToken is the accepted shape: one short lowercase word. It keeps
// whitespace, quotes and config syntax out of the value passed to the CLI.
var reasoningEffortToken = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// reasoningEffortRanks orders the tiers AHA knows about. Only tiers listed here
// can satisfy the review floor, so an unknown word never counts as "strong".
var reasoningEffortRanks = map[string]int{
	"off": 0, "none": 0, "minimal": 1, "low": 2, "medium": 3,
	"high": 4, "xhigh": 5, "max": 6, "ultra": 7, "persistent": 8,
}

// knownReasoningEfforts is the documented list for MCP descriptions and errors.
const knownReasoningEfforts = "low, medium, high, xhigh, max, ultra, persistent"

// reviewReasoningEfforts are the known tiers at or above high.
const reviewReasoningEfforts = "high, xhigh, max, ultra, persistent"

// normalizeReasoningEffort lowercases and trims value and rejects anything that
// is not a single tier word. An empty value is returned as "" without error so
// callers can apply their own default.
func normalizeReasoningEffort(value string) (string, error) {
	effort := strings.ToLower(strings.TrimSpace(value))
	if effort == "" {
		return "", nil
	}
	if !reasoningEffortToken.MatchString(effort) {
		return "", fmt.Errorf("reasoning_effort 格式无效，应为模型声明的档位，例如 %s", knownReasoningEfforts)
	}
	return effort, nil
}

// reasoningEffortAtLeastHigh reports whether effort is a known tier no lower
// than high.
func reasoningEffortAtLeastHigh(effort string) bool {
	rank, ok := reasoningEffortRanks[strings.ToLower(strings.TrimSpace(effort))]
	return ok && rank >= reasoningEffortRanks["high"]
}

// declaredReasoningEfforts returns the tiers the selected runtime's catalog
// declares, or nil when AHA has no list for it (the CLI or API then decides).
func (s *Service) declaredReasoningEfforts(ctx context.Context, selection runtimeSelectionInput) []string {
	switch selection.ModelSource {
	case domain.ModelSourceOfficial:
		if selection.CodexAccountID == "" || selection.WireModel == "" {
			return nil
		}
		account, err := s.store.CodexAccount(ctx, selection.CodexAccountID)
		if err != nil {
			return nil
		}
		for _, model := range account.AvailableModels {
			if model.WireModel == selection.WireModel {
				return cleanReasoningEfforts(model.ReasoningEfforts)
			}
		}
		return nil
	case domain.ModelSourceClaudeNative:
		// The Workspace probe of the Claude CLI is the source the picker reads;
		// the stored runtime model keeps the list from its last selection.
		wire := strings.ToLower(strings.TrimSpace(selection.WireModel))
		if wire == "" {
			wire = "default"
		}
		if option, ok := s.claudeModelOption(ctx, selection.WorkspaceID, wire); ok {
			if efforts := cleanReasoningEfforts(option.SupportedEffortLevels); len(efforts) > 0 {
				return efforts
			}
		}
		modelID := selection.ModelID
		if modelID == "" {
			modelID = domain.ClaudeNativeModelID(wire)
		}
		if model, err := s.store.Model(ctx, modelID); err == nil {
			return modelCapabilityReasoningEfforts(model)
		}
		return nil
	case "", domain.ModelSourceProvider:
		if selection.ModelID == "" {
			return nil
		}
		model, err := s.store.Model(ctx, selection.ModelID)
		if err != nil {
			return nil
		}
		return modelCapabilityReasoningEfforts(model)
	}
	return nil
}

// modelCapabilityReasoningEfforts reads capabilities.reasoning_efforts, which
// is []string when set in-process and []any after a JSON round trip.
func modelCapabilityReasoningEfforts(model domain.Model) []string {
	switch values := model.Capabilities["reasoning_efforts"].(type) {
	case []string:
		return cleanReasoningEfforts(values)
	case []any:
		efforts := make([]string, 0, len(values))
		for _, value := range values {
			if effort, ok := value.(string); ok {
				efforts = append(efforts, effort)
			}
		}
		return cleanReasoningEfforts(efforts)
	}
	return nil
}

// cleanReasoningEfforts trims, lowercases and de-duplicates while keeping the
// catalog order, and drops entries that are not one lowercase word: a catalog
// entry like "high max" is neither a valid choice nor a default. A catalog
// with no valid entry counts as declaring nothing.
func cleanReasoningEfforts(values []string) []string {
	var result []string
	for _, value := range values {
		effort := strings.ToLower(strings.TrimSpace(value))
		if reasoningEffortToken.MatchString(effort) && !slices.Contains(result, effort) {
			result = append(result, effort)
		}
	}
	return result
}

// defaultReasoningEffort picks the tier used when the caller omits one: high
// when the model offers it (or declares nothing), otherwise the lowest known
// tier above high. Without a floor it falls back to the strongest known tier
// below high, then the first declared one. With the review floor and no
// qualifying tier it reports false.
func defaultReasoningEffort(declared []string, reviewFloor bool) (string, bool) {
	declared = cleanReasoningEfforts(declared)
	if len(declared) == 0 || slices.Contains(declared, "high") {
		return "high", true
	}
	best, bestRank := "", -1
	for _, effort := range declared {
		rank, ok := reasoningEffortRanks[effort]
		if ok && rank >= reasoningEffortRanks["high"] && (best == "" || rank < bestRank) {
			best, bestRank = effort, rank
		}
	}
	if best != "" {
		return best, true
	}
	if reviewFloor {
		return "", false
	}
	for _, effort := range declared {
		if rank, ok := reasoningEffortRanks[effort]; ok && rank > bestRank {
			best, bestRank = effort, rank
		}
	}
	if best == "" {
		best = declared[0]
	}
	return best, true
}

// checkDeclaredReasoningEffort rejects effort when the model declares a tier
// list that does not contain it.
func checkDeclaredReasoningEffort(effort string, declared []string) error {
	if len(declared) == 0 || slices.Contains(declared, effort) {
		return nil
	}
	return fmt.Errorf("所选模型不支持 reasoning_effort %q，可选值：%s", effort, strings.Join(declared, "、"))
}
