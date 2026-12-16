package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// Fallback models are an ordered, per-Turn safety net. They are resolved from
// the owner's current settings each time a Turn fails, never baked into the
// persistent primary runtime: a later Round starts from the primary again.

func fallbackModelIdentity(item domain.FallbackModel) string {
	item = item.Normalized()
	switch item.ModelSource {
	case domain.ModelSourceOfficial:
		return "official|" + item.WireModel + "|" + item.CodexAccountID
	case domain.ModelSourceClaudeNative:
		return "claude_native|" + strings.ToLower(item.WireModel) + "|" + item.ClaudeAccountID
	case domain.ModelSourceAgyNative:
		return "agy_native|" + item.WireModel + "|" + item.AgyAccountID
	default:
		return "provider|" + item.ModelID
	}
}

func sameFallbackModelSelection(left, right domain.FallbackModel) bool {
	return fallbackModelIdentity(left) == fallbackModelIdentity(right) &&
		left.Normalized().ReasoningEffort == right.Normalized().ReasoningEffort
}

// normalizePetFallbackModelsInput validates the submitted chain. An unchanged
// entry is kept exactly as stored, so a historical account/model that has since
// disappeared cannot block unrelated settings saves. New or edited entries go
// through the same resolver as the primary pet model.
func (s *Service) normalizePetFallbackModelsInput(ctx context.Context, stored, submitted []domain.FallbackModel, workspaceID string) ([]domain.FallbackModel, error) {
	if len(submitted) > domain.MaxFallbackModels {
		return nil, fmt.Errorf("备用模型最多 %d 个", domain.MaxFallbackModels)
	}
	result := make([]domain.FallbackModel, 0, len(submitted))
	seen := map[string]bool{}
	for _, raw := range submitted {
		item := raw.Normalized()
		if item.ModelID == "" && item.WireModel == "" {
			continue
		}
		unchanged := false
		for _, saved := range stored {
			if sameFallbackModelSelection(item, saved) {
				item = saved.Normalized()
				unchanged = true
				break
			}
		}
		if !unchanged {
			resolved, err := s.resolvePetFallbackModelInput(ctx, item, workspaceID)
			if err != nil {
				return nil, fmt.Errorf("备用模型不可用：%w", err)
			}
			item = resolved
		}
		identity := fallbackModelIdentity(item)
		if seen[identity] {
			continue
		}
		seen[identity] = true
		result = append(result, item)
	}
	return result, nil
}

func (s *Service) resolvePetFallbackModelInput(ctx context.Context, item domain.FallbackModel, workspaceID string) (domain.FallbackModel, error) {
	source, ok := domain.NormalizeModelSource(item.ModelSource)
	if !ok || source == "" {
		return domain.FallbackModel{}, fmt.Errorf("model_source 必须是 provider、official、claude_native 或 agy_native")
	}
	if item.CodexAccountID != "" && source != domain.ModelSourceOfficial {
		return domain.FallbackModel{}, fmt.Errorf("codex_account_id 只能用于 official 来源")
	}
	if item.ClaudeAccountID != "" && source != domain.ModelSourceClaudeNative {
		return domain.FallbackModel{}, fmt.Errorf("claude_account_id 只能用于 claude_native 来源")
	}
	if item.AgyAccountID != "" && source != domain.ModelSourceAgyNative {
		return domain.FallbackModel{}, fmt.Errorf("agy_account_id 只能用于 agy_native 来源")
	}
	model, err := s.resolvePetRuntimeSelection(ctx, source, item.ModelID, item.WireModel, item.CodexAccountID, item.AgyAccountID, workspaceID)
	if err != nil {
		return domain.FallbackModel{}, err
	}
	switch source {
	case domain.ModelSourceClaudeNative:
		if item.ClaudeAccountID != "" {
			if err := s.claudeAccountAvailable(ctx, item.ClaudeAccountID); err != nil {
				return domain.FallbackModel{}, fmt.Errorf("所选 Claude 官方账号不可用，请重新选择账号")
			}
		}
	case domain.ModelSourceAgyNative:
		if item.AgyAccountID != "" {
			if err := s.agyAccountAvailable(ctx, item.AgyAccountID); err != nil {
				return domain.FallbackModel{}, fmt.Errorf("所选 Antigravity 账号不可用，请重新选择账号")
			}
		}
	}
	canonical := domain.FallbackModel{
		ModelSource:     source,
		ModelID:         model.ID,
		WireModel:       model.WireModel,
		ReasoningEffort: item.ReasoningEffort,
	}
	if source == domain.ModelSourceOfficial {
		canonical.CodexAccountID = firstNonEmpty(model.CodexAccountID, item.CodexAccountID)
	}
	if source == domain.ModelSourceClaudeNative {
		canonical.ClaudeAccountID = item.ClaudeAccountID
	}
	if source == domain.ModelSourceAgyNative {
		canonical.AgyAccountID = item.AgyAccountID
	}
	return canonical, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

// failoverPlan separates the configured primary from the ordered fallbacks.
// Keeping them apart matters when the primary is "automatic": it must never be
// mistaken for the first fallback during a per-Turn primary refresh.
type failoverPlan struct {
	Primary    domain.FallbackModel
	HasPrimary bool
	Fallbacks  []domain.FallbackModel
	// ChannelRuntime is runtime_default for a channel Task; nil for a pet.
	ChannelRuntime map[string]any
}

func (plan failoverPlan) ordered() []domain.FallbackModel {
	result := make([]domain.FallbackModel, 0, len(plan.Fallbacks)+1)
	if plan.HasPrimary {
		result = append(result, plan.Primary)
	}
	return append(result, plan.Fallbacks...)
}

// runtimeCandidate is one model a Round may run on. Identity is the dedupe key
// shared with the persisted snapshot; Snapshot is already persisted.
type runtimeCandidate struct {
	Snapshot domain.RuntimeConfigSnapshot
	Identity string
	Label    string
	// Ordinal is 1..3 for a configured fallback and 0 for the primary.
	Ordinal int
	// CoolingRetry marks a pet model that is still cooling down after a rate
	// limit and was picked only because every other model was already tried.
	CoolingRetry bool
	// ReturnToPrimary marks the pet's configured primary when a failover goes
	// back to it after the Turn had started on a fallback.
	ReturnToPrimary bool
}

// turnFailoverCandidates builds the ordered chain for a pet or channel-host
// Turn from the owner's latest configuration. Unresolvable entries are skipped.
// The current snapshot is always present so the caller can locate what was
// already attempted even if the configuration changed mid-Round.
func (s *Service) turnFailoverCandidates(ctx context.Context, task domain.Task, current domain.RuntimeConfigSnapshot) []runtimeCandidate {
	plan := s.failoverPlanFor(ctx, task)
	selections := plan.ordered()
	if len(selections) == 0 {
		return nil
	}
	candidates := make([]runtimeCandidate, 0, len(selections)+1)
	for index, item := range selections {
		ordinal := index
		if !plan.HasPrimary {
			// With an automatic primary the first configured fallback is still
			// "fallback 1", not the primary slot.
			ordinal = index + 1
		}
		identity := fallbackModelIdentity(item)
		if identity == "" || identity == "provider|" {
			continue
		}
		if s.snapshotMatchesFallback(current, item) {
			candidates = append(candidates, runtimeCandidate{
				Snapshot: current, Identity: identity, Label: s.modelLabel(ctx, current.ModelID), Ordinal: ordinal,
			})
			continue
		}
		snapshot, err := s.buildRuntimeSnapshot(ctx, task, current, item, runtimeSnapshotBuildOptions{
			MarkFallback: true, InheritBaseEffort: true,
		})
		if err != nil {
			continue
		}
		candidates = append(candidates, runtimeCandidate{
			Snapshot: snapshot, Identity: identity, Label: s.modelLabel(ctx, snapshot.ModelID), Ordinal: ordinal,
		})
	}
	currentIdentity := s.snapshotFallbackIdentity(ctx, current)
	hasCurrent := false
	for _, candidate := range candidates {
		if candidate.Identity == currentIdentity {
			hasCurrent = true
			break
		}
	}
	if !hasCurrent && currentIdentity != "" {
		candidates = append([]runtimeCandidate{{
			Snapshot: current, Identity: currentIdentity, Label: s.modelLabel(ctx, current.ModelID),
		}}, candidates...)
	}
	return candidates
}

func (s *Service) failoverPlanFor(ctx context.Context, task domain.Task) failoverPlan {
	if task.ID == petTaskID {
		var plan failoverPlan
		assistant, err := s.store.EnsureOwnerAssistant(ctx, s.now().UTC())
		if err != nil {
			return plan
		}
		if primary, ok := s.assistantPrimaryFallback(ctx, assistant); ok {
			plan.Primary, plan.HasPrimary = primary, true
		}
		for _, item := range assistant.PetFallbackModels {
			plan.Fallbacks = append(plan.Fallbacks, item.Normalized())
		}
		return plan
	}
	instance, err := s.store.ChannelInstanceForTask(ctx, task.ID)
	if err != nil {
		return failoverPlan{}
	}
	runtimeConfig := mapFieldValue(instance.Config, "runtime_default")
	if runtimeConfig == nil || boolMapValue(runtimeConfig, "inherit") {
		return failoverPlan{}
	}
	plan := failoverPlan{ChannelRuntime: runtimeConfig}
	if primary := channelRuntimeFallbackModel(runtimeConfig); fallbackModelIdentity(primary) != "provider|" {
		plan.Primary, plan.HasPrimary = primary, true
	}
	plan.Fallbacks = channelFallbackModels(runtimeConfig)
	return plan
}

func (s *Service) assistantPrimaryFallback(ctx context.Context, assistant domain.OwnerAssistant) (domain.FallbackModel, bool) {
	model, err := s.store.Model(ctx, strings.TrimSpace(assistant.BrainModelID))
	if err != nil {
		return domain.FallbackModel{}, false
	}
	source := strings.TrimSpace(model.Source)
	if source == "" {
		source = domain.ModelSourceProvider
	}
	item := domain.FallbackModel{
		ModelSource: source, ModelID: model.ID, WireModel: model.WireModel,
		CodexAccountID: model.CodexAccountID,
	}
	if source == domain.ModelSourceClaudeNative {
		item.ClaudeAccountID = strings.TrimSpace(assistant.PetClaudeAccountID)
	}
	if source == domain.ModelSourceAgyNative {
		item.AgyAccountID = strings.TrimSpace(assistant.PetAgyAccountID)
	}
	return item, true
}

func (s *Service) snapshotFallbackIdentity(ctx context.Context, snapshot domain.RuntimeConfigSnapshot) string {
	source := snapshot.ModelSource()
	if source == "" {
		if model, err := s.store.Model(ctx, snapshot.ModelID); err == nil {
			source = strings.TrimSpace(model.Source)
		}
	}
	if source == "" {
		source = domain.ModelSourceProvider
	}
	return fallbackModelIdentity(domain.FallbackModel{
		ModelSource: source, ModelID: snapshot.ModelID, WireModel: snapshot.WireModel,
		CodexAccountID: snapshot.CodexAccountID, ClaudeAccountID: snapshot.ClaudeAccountID, AgyAccountID: snapshot.AgyAccountID,
	})
}

func (s *Service) snapshotMatchesFallback(snapshot domain.RuntimeConfigSnapshot, item domain.FallbackModel) bool {
	item = item.Normalized()
	switch item.ModelSource {
	case domain.ModelSourceOfficial:
		return snapshot.ModelID == item.ModelID && snapshot.CodexAccountID == item.CodexAccountID
	case domain.ModelSourceClaudeNative:
		return strings.EqualFold(snapshot.WireModel, item.WireModel) && snapshot.ClaudeAccountID == item.ClaudeAccountID
	case domain.ModelSourceAgyNative:
		return snapshot.WireModel == item.WireModel && snapshot.AgyAccountID == item.AgyAccountID
	default:
		return snapshot.ModelID == item.ModelID
	}
}

type runtimeSnapshotBuildOptions struct {
	// MarkFallback records that this snapshot is a temporary failover runtime.
	MarkFallback bool
	// InheritBaseEffort keeps the previous runtime's effort when the selected
	// model declares none. A primary refresh sets this false so a fallback's
	// effort never leaks into the primary.
	InheritBaseEffort bool
	// ProxyOverride preserves runtime_default.proxy_enabled for a primary
	// refresh; nil keeps the base snapshot's proxy setting.
	ProxyOverride *bool
}

// buildRuntimeSnapshot resolves one model with the same runtime resolver the
// main Task path uses and persists a snapshot for this Turn only.
func (s *Service) buildRuntimeSnapshot(ctx context.Context, task domain.Task, base domain.RuntimeConfigSnapshot, item domain.FallbackModel, options runtimeSnapshotBuildOptions) (domain.RuntimeConfigSnapshot, error) {
	item = item.Normalized()
	source, ok := domain.NormalizeModelSource(item.ModelSource)
	if !ok || source == "" {
		return domain.RuntimeConfigSnapshot{}, fmt.Errorf("invalid fallback model source")
	}
	if item.CodexAccountID != "" && source != domain.ModelSourceOfficial {
		return domain.RuntimeConfigSnapshot{}, fmt.Errorf("codex account requires official source")
	}
	if item.ClaudeAccountID != "" && source != domain.ModelSourceClaudeNative {
		return domain.RuntimeConfigSnapshot{}, fmt.Errorf("claude account requires claude_native source")
	}
	if item.AgyAccountID != "" && source != domain.ModelSourceAgyNative {
		return domain.RuntimeConfigSnapshot{}, fmt.Errorf("agy account requires agy_native source")
	}
	model, envGroup, codexAccountID, err := s.resolveRuntimeSelection(ctx, runtimeSelectionInput{
		WorkspaceID: task.WorkspaceID, ModelSource: source, ModelID: item.ModelID,
		WireModel: item.WireModel, CodexAccountID: item.CodexAccountID,
		AgyAccountID: item.AgyAccountID, ClaudeAccountID: item.ClaudeAccountID,
	})
	if err != nil {
		return domain.RuntimeConfigSnapshot{}, err
	}
	backendName := strings.TrimSpace(model.Backend)
	if backendName == "" {
		backendName = strings.TrimSpace(envGroup.Backend)
	}
	wireModel := firstNonEmpty(item.WireModel, model.WireModel)
	effort := strings.TrimSpace(item.ReasoningEffort)
	if effort == "" {
		effort = strings.TrimSpace(model.DefaultEffort)
	}
	if effort == "" && options.InheritBaseEffort {
		effort = strings.TrimSpace(base.ReasoningEffort)
	}
	claudeAccountID := ""
	if source == domain.ModelSourceClaudeNative {
		claudeAccountID = item.ClaudeAccountID
	}
	agyAccountID := ""
	if source == domain.ModelSourceAgyNative {
		agyAccountID = item.AgyAccountID
	}
	snapshot := base
	snapshot.ID = domain.NewID("runtime")
	snapshot.WorkspaceID = task.WorkspaceID
	snapshot.Backend = backendName
	snapshot.ModelID = model.ID
	snapshot.WireModel = wireModel
	snapshot.EnvGroupID = envGroup.ID
	snapshot.EnvGroupRevision = envGroup.Revision
	snapshot.CodexAccountID = codexAccountID
	snapshot.ClaudeAccountID = claudeAccountID
	snapshot.AgyAccountID = agyAccountID
	snapshot.AccountMode = domain.LegacyRuntimeAccountMode(envGroup.ID, codexAccountID, agyAccountID, claudeAccountID)
	snapshot.ReasoningEffort = effort
	snapshot.Fallback = options.MarkFallback
	if options.ProxyOverride != nil {
		snapshot.ProxyEnabled = *options.ProxyOverride
	}
	snapshot.CreatedAt = s.now().UTC()
	if err := s.store.CreateRuntimeSnapshot(ctx, snapshot); err != nil {
		return domain.RuntimeConfigSnapshot{}, err
	}
	return snapshot, nil
}

func (s *Service) modelLabel(ctx context.Context, modelID string) string {
	if model, err := s.store.Model(ctx, strings.TrimSpace(modelID)); err == nil {
		if name := strings.TrimSpace(model.DisplayName); name != "" {
			return name
		}
		if wire := strings.TrimSpace(model.WireModel); wire != "" {
			return wire
		}
	}
	return modelID
}

// refreshChannelTurnPrimary returns the snapshot a channel-host Turn should
// start from. Only a snapshot explicitly marked as a failover runtime is
// replaced: a Task created while the primary could not authenticate (or a Turn
// that had to fall back) returns to the configured primary on the next owner
// message. An owner's manual model choice is a normal snapshot and is never
// overridden. The refresh keeps runtime_default's effort/proxy settings and is
// Turn-scoped: neither the Task nor the channel setting is rewritten.
func (s *Service) refreshChannelTurnPrimary(ctx context.Context, task domain.Task, turn *domain.Turn, allTurns []domain.Turn, current domain.RuntimeConfigSnapshot) domain.RuntimeConfigSnapshot {
	if turn == nil || turn.ParentTurnID != "" || turn.AgentID != "main" || task.ID == petTaskID || !current.Fallback {
		return current
	}
	hasPrior := false
	for _, item := range allTurns {
		if item.AgentID == turn.AgentID && item.Sequence < turn.Sequence {
			hasPrior = true
			break
		}
	}
	if !hasPrior {
		return current
	}
	plan := s.failoverPlanFor(ctx, task)
	if !plan.HasPrimary || s.snapshotMatchesFallback(current, plan.Primary) {
		return current
	}
	options := runtimeSnapshotBuildOptions{MarkFallback: false}
	if plan.ChannelRuntime != nil {
		if value, ok := plan.ChannelRuntime["proxy_enabled"].(bool); ok {
			options.ProxyOverride = &value
		} else if plan.Primary.ModelSource == domain.ModelSourceOfficial {
			// Match channel creation: an official runtime without an explicit
			// proxy switch inherits its account's proxy preference.
			if account, err := s.store.CodexAccount(ctx, plan.Primary.CodexAccountID); err == nil {
				value := account.ProxyEnabled
				options.ProxyOverride = &value
			}
		}
	}
	next, err := s.buildRuntimeSnapshot(ctx, task, current, plan.Primary, options)
	if err != nil {
		// The stored primary is no longer resolvable; keep the previous
		// snapshot so the Turn can still run (and fail over if needed).
		return current
	}
	if err := s.store.UpdateTurnRuntimeSnapshot(ctx, turn.ID, next.ID); err != nil {
		return current
	}
	turn.RuntimeConfigSnapshotID = next.ID
	return next
}

// nextFailoverCandidate returns the first configured candidate this Round has
// not already failed on. The ledger contains only failed auth/rate-limit
// attempts, so a fallback that succeeded in an earlier Turn of the same Round
// stays available for a later Turn. The current Turn is always counted so it is
// never retried.
func (s *Service) nextFailoverCandidate(ctx context.Context, task domain.Task, turn domain.Turn, current domain.RuntimeConfigSnapshot) (runtimeCandidate, bool) {
	plan := s.failoverPlanFor(ctx, task)
	candidates := s.turnFailoverCandidates(ctx, task, current)
	if len(candidates) < 2 {
		return runtimeCandidate{}, false
	}
	attempted := s.roundFailoverAttempts(ctx, turn, current)
	primaryIdentity := ""
	if plan.HasPrimary {
		primaryIdentity = fallbackModelIdentity(plan.Primary)
	} else if currentIdentity := s.snapshotFallbackIdentity(ctx, current); currentIdentity != "" {
		// An automatic primary resolved to a concrete model at Task creation.
		// That model occupies the primary slot; only later failures count as
		// fallback attempts.
		isConfiguredFallback := false
		for _, item := range plan.Fallbacks {
			if fallbackModelIdentity(item) == currentIdentity {
				isConfiguredFallback = true
				break
			}
		}
		if !isConfiguredFallback {
			primaryIdentity = currentIdentity
		}
	}
	fallbackAttempts := 0
	for identity := range attempted {
		if identity != "" && identity != primaryIdentity {
			fallbackAttempts++
		}
	}
	// Once three fallbacks failed in a Round no further fallback is tried. A
	// pet Turn that started past its cooling primary can reach this limit
	// before the primary had its turn; the configured primary is not a fourth
	// fallback, so it alone stays eligible below, and only if this Round has
	// not tried it.
	fallbackLimitReached := fallbackAttempts >= domain.MaxFallbackModels
	petPrimary := task.ID == petTaskID && plan.HasPrimary
	if fallbackLimitReached && !petPrimary {
		return runtimeCandidate{}, false
	}
	currentIdentity := s.snapshotFallbackIdentity(ctx, current)
	start := 0
	for index, candidate := range candidates {
		if candidate.Identity == currentIdentity {
			start = index + 1
			break
		}
	}
	remaining := append([]runtimeCandidate(nil), candidates[start:]...)
	var cooling map[string]time.Time
	if task.ID == petTaskID {
		// A pet Turn may have started past a model that is cooling down after a
		// rate limit. Those earlier models were not tried in this Round, so they
		// stay reachable, after the ones that follow the current model.
		cooling = s.petModelCooldowns(ctx, s.now().UTC())
		remaining = append(remaining, candidates[:start]...)
	}
	// A cooling model is expected to fail again, so it is only used when no
	// other untried model is left: the last chance to answer before the Turn
	// fails, and still at most one request per model in a Round.
	var lastResort *runtimeCandidate
	following := len(candidates) - start
	for index := range remaining {
		candidate := &remaining[index]
		if candidate.Identity == currentIdentity || attempted[candidate.Identity] {
			continue
		}
		isPrimary := petPrimary && candidate.Identity == primaryIdentity
		if fallbackLimitReached && !isPrimary {
			continue
		}
		// Going back to the primary is not a switch to "fallback 1".
		candidate.ReturnToPrimary = isPrimary && (index >= following || fallbackLimitReached)
		if _, isCooling := cooling[candidate.Identity]; isCooling {
			if lastResort == nil {
				lastResort = candidate
			}
			continue
		}
		return *candidate, true
	}
	if lastResort != nil {
		candidate := *lastResort
		candidate.CoolingRetry = true
		return candidate, true
	}
	return runtimeCandidate{}, false
}

// roundFailoverAttempts lists the identities that actually failed an
// auth/rate/usage/billing attempt in this Round, plus the current Turn. Merely
// running (or succeeding) on a fallback does not consume it for later Turns.
func (s *Service) roundFailoverAttempts(ctx context.Context, turn domain.Turn, current domain.RuntimeConfigSnapshot) map[string]bool {
	result := map[string]bool{}
	if identity := s.snapshotFallbackIdentity(ctx, current); identity != "" {
		result[identity] = true
	}
	if turn.RoundID == "" {
		return result
	}
	turns, err := s.store.TurnsForRound(ctx, turn.RoundID)
	if err != nil {
		return result
	}
	ids := make([]string, 0, len(turns))
	for _, item := range turns {
		if item.AgentID != turn.AgentID || item.RuntimeConfigSnapshotID == "" ||
			item.Status != domain.TurnFailed || strings.TrimSpace(item.Error) == "" {
			continue
		}
		if !backend.IsAuthOrRateLimitFailoverError(errors.New(item.Error)) {
			continue
		}
		ids = append(ids, item.RuntimeConfigSnapshotID)
	}
	snapshots, err := s.store.RuntimeSnapshotsByIDs(ctx, ids)
	if err != nil {
		return result
	}
	for _, snapshot := range snapshots {
		if identity := s.snapshotFallbackIdentity(ctx, snapshot); identity != "" {
			result[identity] = true
		}
	}
	return result
}

// failoverExhaustedError makes the final failure explain that the chain, not
// just one model, is unavailable. It only rewrites an auth/rate-limit error on
// an eligible task after at least one failover Turn ran.
func (s *Service) failoverExhaustedError(ctx context.Context, turn domain.Turn, task domain.Task, cause error) error {
	if cause == nil || !backend.IsAuthOrRateLimitFailoverError(cause) || turn.AgentID != "main" {
		return cause
	}
	if task.ID != petTaskID {
		if _, err := s.store.ChannelInstanceForTask(ctx, task.ID); err != nil {
			return cause
		}
	}
	snapshot, err := s.store.RuntimeSnapshot(ctx, turn.RuntimeConfigSnapshotID)
	if err != nil {
		return cause
	}
	attempted := s.roundFailoverAttempts(ctx, turn, snapshot)
	if len(attempted) < 2 {
		return cause
	}
	return fmt.Errorf("主模型和备用模型均不可用（本 Round 已尝试 %d 个模型）：%s", len(attempted), cause.Error())
}

// failoverTurn moves a failed pet/channel Turn to the next configured fallback.
// It reports true when it created and started the fallback Turn; callers must
// then return without the ordinary failure settlement.
func (s *Service) failoverTurn(ctx context.Context, turn *domain.Turn, task domain.Task, cause error) bool {
	if turn == nil || turn.AgentID != "main" || !backend.IsAuthOrRateLimitFailoverError(cause) {
		return false
	}
	if task.ID != petTaskID {
		if _, err := s.store.ChannelInstanceForTask(ctx, task.ID); err != nil {
			return false
		}
	}
	// Align with retryTurn: a settled Round no longer accepts a new Turn.
	if turn.RoundID != "" {
		if round, err := s.store.Round(ctx, turn.RoundID); err == nil && round.Status.Terminal() {
			return false
		}
	}
	snapshot, err := s.store.RuntimeSnapshot(ctx, turn.RuntimeConfigSnapshotID)
	if err != nil {
		return false
	}
	candidate, ok := s.nextFailoverCandidate(ctx, task, *turn, snapshot)
	if !ok {
		return false
	}
	ctx, cancel := terminalWriteContext()
	defer cancel()
	now := s.now().UTC()
	previous := turn.Status
	turn.Status, turn.Error, turn.FinishedAt = domain.TurnFailed, cause.Error(), now
	code := 1
	turn.ExitCode = &code
	if err := s.store.UpdateTurn(ctx, *turn, previous); err != nil {
		turn.Status = previous
		turn.Error = ""
		turn.ExitCode = nil
		turn.FinishedAt = time.Time{}
		return false
	}
	s.updateOrchestrationRouteStatus(ctx, *turn)
	_, _ = s.store.AddConversationItem(ctx, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: task.ID, RoundID: turn.RoundID, TurnID: turn.ID,
		AgentID: turn.AgentID, Category: "error", Kind: "turn_failed", Summary: cause.Error(),
		Payload: map[string]any{"attempt": turn.Attempt}, CreatedAt: now,
	})
	s.recordTurnDuration(ctx, *turn)
	s.emitTurn(ctx, *turn, "turn_failed", map[string]any{"error": cause.Error()})
	if turn.AgentID == "main" {
		s.SyncAgentChannelMessageStatuses(ctx, task.ID, turn.ID, "", "failed", "", "")
	}
	// The shared housekeeping requeues claimed inbox, marks this attempt's batch
	// processed, and settles the Round only when no non-terminal Turn remains.
	_ = s.store.MarkInboxBatchProcessed(ctx, turn.InboxBatchID, now)
	_, _ = s.store.RequeueClaimedInboxForTurn(ctx, turn.ID)
	_ = s.store.MarkLiveInboxProcessedForTurn(ctx, turn.ID, now)
	_ = s.store.UpdateTaskAgentStatus(ctx, task.ID, turn.AgentID, "queued", now)

	retry := *turn
	retry.ID = domain.NewID("turn")
	retry.ParentTurnID = turn.ID
	retry.Status = domain.TurnQueued
	retry.WaitingReason = ""
	retry.BackendSessionID = ""
	retry.RuntimeConfigSnapshotID = candidate.Snapshot.ID
	retry.QueuedAt = now
	retry.PreparedAt = time.Time{}
	retry.ContextReadyAt = time.Time{}
	retry.SessionReadyAt = time.Time{}
	retry.StartedAt = time.Time{}
	retry.FirstEventAt = time.Time{}
	retry.LastActivityAt = time.Time{}
	retry.StalledAt = time.Time{}
	retry.BackendFinishedAt = time.Time{}
	retry.FinishedAt = time.Time{}
	retry.ExitCode = nil
	retry.Result = ""
	retry.Error = ""
	retry.Usage = nil
	retry.PromptSnapshot = ""
	created, err := s.store.CreateAgentTurn(ctx, retry)
	if err != nil {
		// The Round became terminal or the insert failed. Return false so the
		// caller finishes this Turn as a normal failure instead of leaving the
		// Agent queued with re-enqueued live inbox and no consumer.
		return false
	}
	fromLabel := s.modelLabel(ctx, snapshot.ModelID)
	ordinal := candidate.Ordinal
	if ordinal <= 0 && !candidate.ReturnToPrimary {
		ordinal = 1
	}
	summary := fmt.Sprintf("主模型「%s」因%s失败，已切换到第 %d 个备用模型「%s」继续本 Round", fromLabel, backend.FailoverReason(cause), ordinal, candidate.Label)
	switch {
	case candidate.ReturnToPrimary && candidate.CoolingRetry:
		summary = fmt.Sprintf("模型「%s」因%s失败，其余模型都已试过，回到仍在限速冷却中的主模型「%s」再试一次", fromLabel, backend.FailoverReason(cause), candidate.Label)
	case candidate.ReturnToPrimary:
		summary = fmt.Sprintf("模型「%s」因%s失败，已回到主模型「%s」继续本 Round", fromLabel, backend.FailoverReason(cause), candidate.Label)
	case candidate.CoolingRetry:
		summary = fmt.Sprintf("模型「%s」因%s失败，其余模型都已试过，改用仍在限速冷却中的「%s」再试一次", fromLabel, backend.FailoverReason(cause), candidate.Label)
	}
	payload := map[string]any{
		"from_model_id": snapshot.ModelID, "from_model_name": fromLabel,
		"to_model_id": candidate.Snapshot.ModelID, "to_model_name": candidate.Label,
		"fallback_ordinal": ordinal, "reason": backend.FailoverReason(cause),
	}
	event := map[string]any{
		"from_model_id": snapshot.ModelID, "to_model_id": candidate.Snapshot.ModelID,
		"fallback_ordinal": ordinal, "reason": backend.FailoverReason(cause),
	}
	if candidate.ReturnToPrimary {
		// The existing fields stay; the ordinal is 0 because the primary is
		// not one of the fallbacks.
		payload["to_primary"], event["to_primary"] = true, true
	}
	_, _ = s.store.AddConversationItem(ctx, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: task.ID, RoundID: turn.RoundID, TurnID: created.ID,
		AgentID: "aha", StreamAgentID: turn.AgentID, FromAgentID: "aha", ToAgentID: turn.AgentID,
		RouteKind: "model_failover", Category: "update", Kind: "model_failover",
		Summary: summary, Payload: payload, CreatedAt: now,
	})
	s.emit(ctx, task.ID, "turn", created.ID, "model_failover", event)
	s.startTurn(created)
	s.settleRound(ctx, task.ID, turn.RoundID)
	return true
}

// mapFieldValue and boolMapValue mirror the channel package helpers for the
// app-side read of a stored runtime_default map.
func mapFieldValue(values map[string]any, key string) map[string]any {
	if values == nil {
		return nil
	}
	value, _ := values[key].(map[string]any)
	return value
}

func boolMapValue(values map[string]any, key string) bool {
	if values == nil {
		return false
	}
	value, _ := values[key].(bool)
	return value
}

func channelRuntimeFallbackModel(config map[string]any) domain.FallbackModel {
	return domain.FallbackModel{
		ModelSource:     stringValue(config["model_source"]),
		ModelID:         stringValue(config["model_id"]),
		WireModel:       stringValue(config["wire_model"]),
		CodexAccountID:  stringValue(config["codex_account_id"]),
		AgyAccountID:    stringValue(config["agy_account_id"]),
		ReasoningEffort: stringValue(config["reasoning_effort"]),
	}.Normalized()
}

// channelFallbackModels decodes runtime_default.fallback_models. Unknown or
// malformed entries are skipped: a bad historical row must not disable the
// primary runtime or the whole settings page.
func channelFallbackModels(config map[string]any) []domain.FallbackModel {
	raw, ok := config["fallback_models"]
	if !ok || raw == nil {
		return nil
	}
	list, ok := raw.([]any)
	if !ok {
		if typed, typedOK := raw.([]domain.FallbackModel); typedOK {
			return typed
		}
		return nil
	}
	result := make([]domain.FallbackModel, 0, len(list))
	for _, value := range list {
		mapped, ok := value.(map[string]any)
		if !ok {
			continue
		}
		item := domain.FallbackModel{
			ModelSource:     stringValue(mapped["model_source"]),
			ModelID:         stringValue(mapped["model_id"]),
			WireModel:       stringValue(mapped["wire_model"]),
			CodexAccountID:  stringValue(mapped["codex_account_id"]),
			ClaudeAccountID: stringValue(mapped["claude_account_id"]),
			AgyAccountID:    stringValue(mapped["agy_account_id"]),
			ReasoningEffort: stringValue(mapped["reasoning_effort"]),
		}.Normalized()
		if item.ModelSource == "" && item.ModelID == "" && item.WireModel == "" {
			continue
		}
		result = append(result, item)
	}
	return result
}

func stringValue(value any) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(value))
}
