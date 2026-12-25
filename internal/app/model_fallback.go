package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// Fallback models form the ordered chain 0 (primary) → 1 → 2 → 3 of a pet or
// channel-host Task. The chain is read from the owner's current settings each
// time a Turn fails. A switch moves the Task's current runtime with it, so a
// later Round stays on the model that worked (see model_cooldown.go).

func fallbackModelIdentity(item domain.FallbackModel) string {
	return item.Identity()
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

// chainSlot is one configured model of the chain, in order.
type chainSlot struct {
	Item     domain.FallbackModel
	Identity string
	// Ordinal is 0 for the primary and 1..3 for a configured fallback.
	Ordinal int
	Primary bool
}

// slots lists the chain 0 → 1 → 2 → 3 without unusable or repeated entries,
// and never more than domain.MaxFallbackModels fallbacks even if a stored
// setting holds more. With an automatic primary the first configured fallback
// is still "fallback 1", not the primary slot.
func (plan failoverPlan) slots() []chainSlot {
	result := make([]chainSlot, 0, len(plan.Fallbacks)+1)
	seen := map[string]bool{}
	for index, item := range plan.ordered() {
		ordinal := index
		if !plan.HasPrimary {
			ordinal = index + 1
		}
		if ordinal > domain.MaxFallbackModels {
			break
		}
		identity := fallbackModelIdentity(item)
		if identity == "" || identity == "provider|" || seen[identity] {
			continue
		}
		seen[identity] = true
		result = append(result, chainSlot{
			Item: item.Normalized(), Identity: identity, Ordinal: ordinal, Primary: plan.HasPrimary && index == 0,
		})
	}
	return result
}

// runtimeCandidate is the model a failover switches to. Snapshot is persisted.
type runtimeCandidate struct {
	Snapshot domain.RuntimeConfigSnapshot
	Identity string
	Label    string
	Ordinal  int
	Primary  bool
}

func (s *Service) failoverPlanFor(ctx context.Context, task domain.Task) failoverPlan {
	if task.ID == petTaskID {
		var plan failoverPlan
		// A missing profile has no configured slots. Leave initialization to
		// the assistant lifecycle, never to a task detail read.
		assistant, err := s.store.OwnerAssistant(ctx, "assistant_default")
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

// snapshotMatchesFallback reports whether snapshot runs the chain entry item.
// The source is compared first: a Provider model and a native-login model can
// share a WireModel, and a Provider snapshot carries no native account, so
// without it a Workspace-login native entry (empty account) would match it.
func (s *Service) snapshotMatchesFallback(snapshot domain.RuntimeConfigSnapshot, item domain.FallbackModel) bool {
	item = item.Normalized()
	if snapshot.ModelSource() != fallbackItemSource(item) {
		return false
	}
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

// fallbackItemSource maps a normalized chain entry to the source value
// RuntimeConfigSnapshot.ModelSource reports; empty or unknown means Provider,
// matching FallbackModel.Identity.
func fallbackItemSource(item domain.FallbackModel) string {
	switch item.ModelSource {
	case domain.ModelSourceOfficial, domain.ModelSourceClaudeNative, domain.ModelSourceAgyNative:
		return item.ModelSource
	default:
		return domain.ModelSourceProvider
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

// nextFailoverCandidate scans the configured chain 0 → 1 → 2 → 3 from the
// head and returns the first model that is not the one that just failed, is not
// cooling down and has not already failed in this Round. Each model is
// therefore tried at most once per Round, even when its cooldown expires while
// the Round is still running. Entries that no longer resolve are skipped.
//
// A channel group host whose next Turn runs in a business read-only Workspace
// also skips every agy entry: agy cannot run read-only there, so switching to
// it would fail the retry and pin the Task on agy for every later message.
func (s *Service) nextFailoverCandidate(ctx context.Context, task domain.Task, turn domain.Turn, current domain.RuntimeConfigSnapshot, cooling map[string]domain.ModelCooldown) (runtimeCandidate, bool) {
	plan := s.failoverPlanFor(ctx, task)
	currentIdentity := s.snapshotFallbackIdentity(ctx, current)
	attempted := s.roundFailoverAttempts(ctx, turn, current)
	agyChecked, refuseAgy, workspaceLabel := false, false, ""
	refusesAgy := func() bool {
		if !agyChecked {
			workspaceLabel, refuseAgy = s.channelGroupRefusesAgy(ctx, task)
			agyChecked = true
		}
		return refuseAgy
	}
	for _, slot := range plan.slots() {
		if slot.Identity == currentIdentity || attempted[slot.Identity] {
			continue
		}
		if _, isCooling := cooling[slot.Identity]; isCooling {
			continue
		}
		if slot.Item.Normalized().ModelSource == domain.ModelSourceAgyNative && refusesAgy() {
			log.Printf("task %s: failover skips agy slot %d in group read-only workspace %q", task.ID, slot.Ordinal, workspaceLabel)
			continue
		}
		var snapshot domain.RuntimeConfigSnapshot
		var err error
		if slot.Primary {
			snapshot, err = s.primarySnapshot(ctx, task, current, plan)
		} else {
			snapshot, err = s.buildRuntimeSnapshot(ctx, task, current, slot.Item, runtimeSnapshotBuildOptions{
				MarkFallback: true, InheritBaseEffort: true,
			})
		}
		if err != nil {
			continue
		}
		if runtimeIsAgy(snapshot) && refusesAgy() {
			log.Printf("task %s: failover skips agy slot %d in group read-only workspace %q", task.ID, slot.Ordinal, workspaceLabel)
			continue
		}
		return runtimeCandidate{
			Snapshot: snapshot, Identity: slot.Identity, Label: s.modelLabel(ctx, snapshot.ModelID),
			Ordinal: slot.Ordinal, Primary: slot.Primary,
		}, true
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

// failoverExhausted runs when an auth/rate-limit failure found no model to
// switch to. The Round ends here without another request. The Task points back
// at its primary for the next Round, and the failure says when each configured
// model cools down. Other failures pass through unchanged.
func (s *Service) failoverExhausted(ctx context.Context, turn domain.Turn, task domain.Task, cause error) error {
	if cause == nil || !backend.IsAuthOrRateLimitFailoverError(cause) || turn.AgentID != "main" {
		return cause
	}
	if !s.modelFailoverTask(ctx, task) {
		return cause
	}
	snapshot, err := s.store.RuntimeSnapshot(ctx, turn.RuntimeConfigSnapshotID)
	if err != nil {
		return cause
	}
	plan := s.failoverPlanFor(ctx, task)
	slots := plan.slots()
	currentIdentity := s.snapshotFallbackIdentity(ctx, snapshot)
	inChain := false
	for _, slot := range slots {
		inChain = inChain || slot.Identity == currentIdentity
	}
	if len(slots) == 0 || (len(slots) == 1 && inChain) {
		// Nothing to fail over to was ever configured.
		return cause
	}
	now := s.now().UTC()
	attempted := s.roundFailoverAttempts(ctx, turn, snapshot)
	status := s.failoverChainStatus(ctx, plan, attempted, s.activeModelCooldowns(ctx, now), now)
	tail := ""
	if plan.HasPrimary {
		if !s.snapshotMatchesFallback(snapshot, plan.Primary) {
			resetCtx, cancel := terminalWriteContext()
			if _, changed, resetErr := s.returnTaskToPrimary(resetCtx, task, snapshot.ID); errors.Is(resetErr, errChannelGroupAgy) {
				tail = "；主模型是 agy，不能在群聊只读业务工作区里运行，当前模型保持不变"
			} else if resetErr != nil {
				log.Printf("return task %s to primary after exhausted failover: %v", task.ID, resetErr)
			} else if changed {
				tail = "；当前模型已复位回主模型，下一条消息从主模型开始"
			}
			cancel()
		}
	}
	return fmt.Errorf("主模型和备用模型均不可用（本 Round 已尝试 %d 个模型），不再重试：%s%s。原始错误：%s",
		len(attempted), status, tail, cause.Error())
}

// failoverTurn handles an auth/rate-limit failure of a pet or channel-host main
// Turn. It first writes the failed model to the shared cooldown table, then
// switches the Round to the next model of the chain and makes that model the
// Task's current runtime. It reports true when it created and started the
// replacement Turn; callers must then return without the ordinary failure
// settlement.
func (s *Service) failoverTurn(ctx context.Context, turn *domain.Turn, task domain.Task, cause error) bool {
	if turn == nil || turn.AgentID != "main" || !backend.IsAuthOrRateLimitFailoverError(cause) {
		return false
	}
	if !s.modelFailoverTask(ctx, task) {
		return false
	}
	snapshot, err := s.store.RuntimeSnapshot(ctx, turn.RuntimeConfigSnapshotID)
	if err != nil {
		return false
	}
	s.recordModelCooldown(ctx, snapshot, cause, s.now().UTC())
	// Align with retryTurn: a settled Round no longer accepts a new Turn.
	if turn.RoundID != "" {
		if round, err := s.store.Round(ctx, turn.RoundID); err == nil && round.Status.Terminal() {
			return false
		}
	}
	candidate, ok := s.nextFailoverCandidate(ctx, task, *turn, snapshot, s.activeModelCooldowns(ctx, s.now().UTC()))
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
	// The switch is not Turn-scoped: the next Round starts on this model too.
	// If the owner changed the model while this Turn ran, that choice wins.
	if _, err := s.setTaskMainRuntime(ctx, task.ID, snapshot.ID, candidate.Snapshot, false); err != nil {
		log.Printf("task %s: keep failover model as current runtime: %v", task.ID, err)
	}
	fromLabel := s.modelLabel(ctx, snapshot.ModelID)
	reason := backend.FailoverReason(cause)
	plan := s.failoverPlanFor(ctx, task)
	from := "模型"
	if plan.HasPrimary && s.snapshotMatchesFallback(snapshot, plan.Primary) {
		from = "主模型"
	}
	summary := fmt.Sprintf("%s「%s」因%s失败，已切换到第 %d 个备用模型「%s」继续本 Round，之后的消息也继续使用它", from, fromLabel, reason, candidate.Ordinal, candidate.Label)
	if candidate.Primary {
		summary = fmt.Sprintf("%s「%s」因%s失败，已切换到主模型「%s」继续本 Round", from, fromLabel, reason, candidate.Label)
	}
	payload := map[string]any{
		"from_model_id": snapshot.ModelID, "from_model_name": fromLabel,
		"to_model_id": candidate.Snapshot.ModelID, "to_model_name": candidate.Label,
		"fallback_ordinal": candidate.Ordinal, "reason": reason,
	}
	event := map[string]any{
		"from_model_id": snapshot.ModelID, "to_model_id": candidate.Snapshot.ModelID,
		"fallback_ordinal": candidate.Ordinal, "reason": reason,
	}
	if candidate.Primary {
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
