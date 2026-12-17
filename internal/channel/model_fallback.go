package channel

import (
	"context"
	"fmt"
	"strings"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

func channelFallbackIdentity(item domain.FallbackModel) string {
	return item.Identity()
}

func sameChannelFallbackEntry(left, right domain.FallbackModel) bool {
	return channelFallbackIdentity(left) == channelFallbackIdentity(right) &&
		left.Normalized().ReasoningEffort == right.Normalized().ReasoningEffort
}

// fallbackModelsField decodes runtime_default.fallback_models from a stored or
// submitted config map. present reports whether the key existed at all, which
// lets an older client's save keep the stored chain instead of clearing it.
func fallbackModelsField(config map[string]any) (items []domain.FallbackModel, present bool, err error) {
	if config == nil {
		return nil, false, nil
	}
	raw, ok := config["fallback_models"]
	if !ok || raw == nil {
		return nil, false, nil
	}
	if typed, typedOK := raw.([]domain.FallbackModel); typedOK {
		return normalizeFallbackList(typed), true, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, true, fmt.Errorf("fallback_models 必须是数组")
	}
	result := make([]domain.FallbackModel, 0, len(list))
	for _, value := range list {
		mapped, ok := value.(map[string]any)
		if !ok {
			continue
		}
		item := domain.FallbackModel{
			ModelSource:     stringField(mapped, "model_source"),
			ModelID:         stringField(mapped, "model_id"),
			WireModel:       stringField(mapped, "wire_model"),
			CodexAccountID:  stringField(mapped, "codex_account_id"),
			ClaudeAccountID: stringField(mapped, "claude_account_id"),
			AgyAccountID:    stringField(mapped, "agy_account_id"),
			ReasoningEffort: stringField(mapped, "reasoning_effort"),
		}.Normalized()
		if item.ModelSource == "" && item.ModelID == "" && item.WireModel == "" {
			continue
		}
		result = append(result, item)
	}
	return result, true, nil
}

func normalizeFallbackList(items []domain.FallbackModel) []domain.FallbackModel {
	result := make([]domain.FallbackModel, 0, len(items))
	for _, item := range items {
		item = item.Normalized()
		if item.ModelSource == "" && item.ModelID == "" && item.WireModel == "" {
			continue
		}
		result = append(result, item)
	}
	return result
}

// sameChannelFallbackModels compares the ordered chains. A missing incoming key
// means "keep the stored chain" for forward/backward compatibility.
func sameChannelFallbackModels(incoming, stored map[string]any) bool {
	incomingItems, present, err := fallbackModelsField(incoming)
	if !present {
		return true
	}
	if err != nil {
		return false
	}
	storedItems, _, err := fallbackModelsField(stored)
	if err != nil {
		return false
	}
	if len(incomingItems) != len(storedItems) {
		return false
	}
	for index := range incomingItems {
		if !sameChannelFallbackEntry(incomingItems[index], storedItems[index]) {
			return false
		}
	}
	return true
}

// normalizeChannelFallbackModels validates a submitted chain. An entry that is
// unchanged from the stored chain is kept verbatim, so a since-deleted account
// cannot block unrelated settings saves.
func (s *Service) normalizeChannelFallbackModels(ctx context.Context, workspaceID string, submitted, stored []domain.FallbackModel) ([]domain.FallbackModel, error) {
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
			if sameChannelFallbackEntry(item, saved) {
				item = saved.Normalized()
				unchanged = true
				break
			}
		}
		if !unchanged {
			resolved, err := s.normalizeChannelFallbackSelection(ctx, workspaceID, item)
			if err != nil {
				return nil, fmt.Errorf("备用模型不可用：%w", err)
			}
			item = resolved
		}
		identity := channelFallbackIdentity(item)
		if seen[identity] {
			continue
		}
		seen[identity] = true
		result = append(result, item)
	}
	return result, nil
}

func (s *Service) normalizeChannelFallbackSelection(ctx context.Context, workspaceID string, item domain.FallbackModel) (domain.FallbackModel, error) {
	source, ok := domain.NormalizeModelSource(item.ModelSource)
	if !ok || source == "" {
		return domain.FallbackModel{}, fmt.Errorf("model_source 必须是 provider、official、claude_native 或 agy_native")
	}
	if item.CodexAccountID != "" && source != domain.ModelSourceOfficial {
		return domain.FallbackModel{}, fmt.Errorf("Codex 官方账号只能用于 official 来源")
	}
	if item.ClaudeAccountID != "" && source != domain.ModelSourceClaudeNative {
		return domain.FallbackModel{}, fmt.Errorf("Claude 官方账号只能用于 claude_native 来源")
	}
	if item.AgyAccountID != "" && source != domain.ModelSourceAgyNative {
		return domain.FallbackModel{}, fmt.Errorf("Antigravity 账号只能用于 agy_native 来源")
	}
	executionWorkspace, _ := s.store.Workspace(ctx, workspaceID)
	modelID := strings.TrimSpace(item.ModelID)
	wireModel := strings.TrimSpace(item.WireModel)
	accountID := strings.TrimSpace(item.CodexAccountID)
	var selected domain.Model
	modelFound := false
	if modelID != "" && !(source == domain.ModelSourceAgyNative && wireModel != "" && modelID == domain.AgyNativeModelID(wireModel)) {
		model, err := s.store.Model(ctx, modelID)
		if err != nil {
			return domain.FallbackModel{}, fmt.Errorf("所选模型不存在或已删除")
		}
		if strings.TrimSpace(model.Source) == "" {
			model.Source = domain.ModelSourceProvider
		}
		selected, modelFound = model, true
		if selected.Source != source {
			return domain.FallbackModel{}, fmt.Errorf("模型 %q 属于模型源 %s，不能通过 model_source=%s 选择", modelID, selected.Source, source)
		}
	}
	canonical := domain.FallbackModel{ModelSource: source, ReasoningEffort: item.ReasoningEffort}
	switch source {
	case domain.ModelSourceProvider:
		if err := workspacepkg.CheckBackendProbe(executionWorkspace, selected.Backend); err != nil {
			return domain.FallbackModel{}, err
		}
		if !modelFound {
			return domain.FallbackModel{}, fmt.Errorf("provider 模型源必须提供 model_id")
		}
		if wireModel != "" && selected.WireModel != "" && wireModel != selected.WireModel {
			return domain.FallbackModel{}, fmt.Errorf("wire_model=%s 与模型 %q 的 wire_model=%s 不一致", wireModel, modelID, selected.WireModel)
		}
		canonical.ModelID = selected.ID
		canonical.WireModel = selected.WireModel
	case domain.ModelSourceOfficial:
		if err := workspacepkg.CheckBackendProbe(executionWorkspace, "codex"); err != nil {
			return domain.FallbackModel{}, err
		}
		if modelFound && selected.Source != domain.ModelSourceOfficial {
			return domain.FallbackModel{}, fmt.Errorf("模型 %q 不是 Codex 官方模型", modelID)
		}
		if wireModel == "" && modelFound {
			wireModel = selected.WireModel
		}
		if wireModel == "" {
			return domain.FallbackModel{}, fmt.Errorf("official 模型源必须提供 wire_model")
		}
		if modelFound && selected.WireModel != "" && wireModel != selected.WireModel {
			return domain.FallbackModel{}, fmt.Errorf("wire_model=%s 与模型 %q 的 wire_model=%s 不一致", wireModel, modelID, selected.WireModel)
		}
		if accountID == "" && modelFound {
			accountID = selected.CodexAccountID
		}
		if accountID == "" {
			resolved, err := s.channelCodexAccountForWireModel(ctx, wireModel)
			if err != nil {
				return domain.FallbackModel{}, err
			}
			accountID = resolved
		}
		account, err := s.store.CodexAccount(ctx, accountID)
		if err != nil {
			return domain.FallbackModel{}, fmt.Errorf("Codex 官方账号不存在")
		}
		if !account.CredentialConfigured {
			return domain.FallbackModel{}, fmt.Errorf("Codex 官方账号 %q 尚未配置凭据", account.Label)
		}
		if account.Status != "ready" {
			return domain.FallbackModel{}, fmt.Errorf("Codex 官方账号 %q 当前不可用（%s）", account.Label, account.Status)
		}
		if !codexAccountOffersModel(account, wireModel) {
			return domain.FallbackModel{}, fmt.Errorf("所选模型 %q 不在 Codex 官方账号 %q 的可用模型列表中", wireModel, account.Label)
		}
		canonical.ModelID = domain.OfficialCodexModelID(account.ID, wireModel)
		canonical.WireModel = wireModel
		canonical.CodexAccountID = account.ID
	case domain.ModelSourceClaudeNative:
		if err := workspacepkg.CheckBackendProbe(executionWorkspace, "claude"); err != nil {
			return domain.FallbackModel{}, err
		}
		if wireModel == "" && modelFound {
			wireModel = selected.WireModel
		}
		if wireModel == "" {
			return domain.FallbackModel{}, fmt.Errorf("claude_native 模型源必须提供 wire_model")
		}
		if modelFound && selected.WireModel != "" && !strings.EqualFold(selected.WireModel, wireModel) {
			return domain.FallbackModel{}, fmt.Errorf("wire_model=%s 与模型 %q 的 wire_model=%s 不一致", wireModel, modelID, selected.WireModel)
		}
		if accountID := strings.TrimSpace(item.ClaudeAccountID); accountID != "" {
			account, err := s.store.ClaudeAccount(ctx, accountID)
			if err != nil || account.DeletionPending || account.Status == domain.ClaudeAccountDeleted {
				return domain.FallbackModel{}, fmt.Errorf("所选 Claude 官方账号已删除，请重新选择账号")
			}
			if !account.CredentialConfigured {
				return domain.FallbackModel{}, fmt.Errorf("所选 Claude 官方账号尚未配置凭据")
			}
			if status := strings.TrimSpace(account.Status); status != "ready" {
				return domain.FallbackModel{}, fmt.Errorf("所选 Claude 官方账号当前不可用（%s）", status)
			}
			canonical.ClaudeAccountID = accountID
		}
		canonical.ModelID = domain.ClaudeNativeModelID(wireModel)
		canonical.WireModel = wireModel
	case domain.ModelSourceAgyNative:
		wireModel = firstNonEmpty(wireModel, selected.WireModel, "default")
		if modelID != "" && modelID != domain.AgyNativeModelID(wireModel) {
			return domain.FallbackModel{}, fmt.Errorf("所选 agy 模型与 wire_model 不一致")
		}
		if err := s.checkChannelAgyModel(ctx, workspaceID, wireModel); err != nil {
			return domain.FallbackModel{}, err
		}
		if accountID := strings.TrimSpace(item.AgyAccountID); accountID != "" {
			account, err := s.store.AgyAccount(ctx, accountID)
			if err != nil || account.DeletionPending || account.Status == domain.AgyAccountDeleted {
				return domain.FallbackModel{}, fmt.Errorf("所选 Antigravity 账号已删除，请重新选择账号")
			}
			if !account.CredentialConfigured {
				return domain.FallbackModel{}, fmt.Errorf("所选 Antigravity 账号尚未配置凭据")
			}
			canonical.AgyAccountID = accountID
		}
		canonical.ModelID = domain.AgyNativeModelID(wireModel)
		canonical.WireModel = wireModel
	}
	return canonical, nil
}

// channelSelectionFailoverEligible limits automatic fallback to failures the
// feature is meant to absorb. A deleted model or a malformed selection keeps
// its explicit error so a wrong save is visible instead of silently running
// another model.
func channelSelectionFailoverEligible(err error) bool {
	if err == nil {
		return false
	}
	if backend.IsAuthOrRateLimitFailoverError(err) {
		return true
	}
	message := err.Error()
	return strings.Contains(message, "claude_native 运行时当前不可用") ||
		strings.Contains(message, "登录 Claude Code") ||
		strings.Contains(message, "默认登录不可用")
}

// channelRuntimePrimaryItem reads primary 0 out of a runtime_default map with
// the same fields a fallback entry uses, so the two identities compare equal
// exactly when they name the same model on the same account.
func channelRuntimePrimaryItem(runtimeConfig map[string]any) domain.FallbackModel {
	return domain.FallbackModel{
		ModelSource: stringField(runtimeConfig, "model_source"), ModelID: stringField(runtimeConfig, "model_id"),
		WireModel: stringField(runtimeConfig, "wire_model"), CodexAccountID: stringField(runtimeConfig, "codex_account_id"),
		AgyAccountID: stringField(runtimeConfig, "agy_account_id"),
	}
}

// resolveChannelFallbackRuntime resolves the configured chain in order and
// returns the first entry that can run on this execution Workspace.
// Models in cooling are skipped: they share the cooldown table with the pet and
// every other channel instance.
func (s *Service) resolveChannelFallbackRuntime(ctx context.Context, runtimeConfig map[string]any, executionWorkspaceID string, nativeAuth *channelClaudeNativeAuthCache, cooling map[string]domain.ModelCooldown) (channelRuntimeChoice, bool) {
	items, present, err := fallbackModelsField(runtimeConfig)
	if err != nil || !present {
		return channelRuntimeChoice{}, false
	}
	if len(items) > domain.MaxFallbackModels {
		items = items[:domain.MaxFallbackModels]
	}
	primaryIdentity := channelFallbackIdentity(channelRuntimePrimaryItem(runtimeConfig))
	for _, raw := range items {
		item := raw.Normalized()
		if channelFallbackIdentity(item) == primaryIdentity {
			continue
		}
		if _, isCooling := cooling[channelFallbackIdentity(item)]; isCooling {
			continue
		}
		resolved, normalizeErr := s.normalizeChannelFallbackSelection(ctx, executionWorkspaceID, item)
		if normalizeErr != nil {
			continue
		}
		choice, choiceErr := s.channelFallbackChoice(ctx, runtimeConfig, executionWorkspaceID, resolved, nativeAuth)
		if choiceErr == nil {
			return choice, true
		}
	}
	return channelRuntimeChoice{}, false
}

func (s *Service) channelFallbackChoice(ctx context.Context, runtimeConfig map[string]any, executionWorkspaceID string, item domain.FallbackModel, nativeAuth *channelClaudeNativeAuthCache) (channelRuntimeChoice, error) {
	effort := strings.TrimSpace(item.ReasoningEffort)
	proxyEnabled := boolField(runtimeConfig, "proxy_enabled")
	switch item.ModelSource {
	case domain.ModelSourceProvider:
		model, err := s.store.Model(ctx, item.ModelID)
		if err != nil {
			return channelRuntimeChoice{}, err
		}
		if effort == "" {
			effort = model.DefaultEffort
		}
		return channelRuntimeChoice{
			Model: model, ModelSource: domain.ModelSourceProvider, WireModel: firstNonEmpty(item.WireModel, model.WireModel),
			ReasoningEffort: effort, ProxyEnabled: proxyEnabled, Fallback: true,
		}, nil
	case domain.ModelSourceOfficial:
		account, err := s.store.CodexAccount(ctx, item.CodexAccountID)
		if err != nil {
			return channelRuntimeChoice{}, err
		}
		var option domain.CodexModelOption
		for _, candidate := range account.AvailableModels {
			if candidate.WireModel == item.WireModel {
				option = candidate
				break
			}
		}
		if option.WireModel == "" {
			return channelRuntimeChoice{}, fmt.Errorf("Codex 官方账号没有该模型")
		}
		if effort == "" {
			effort = option.DefaultEffort
		}
		contextWindow := option.MaxContextWindow
		if contextWindow == 0 {
			contextWindow = option.ContextWindow
		}
		model := domain.Model{
			ID: domain.OfficialCodexModelID(account.ID, item.WireModel), DisplayName: option.DisplayName,
			ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
			CodexAccountID: account.ID, Backend: "codex", WireModel: item.WireModel, WireAPI: "responses",
			ContextWindow: contextWindow, DefaultEffort: option.DefaultEffort,
			Capabilities: map[string]any{"reasoning_efforts": option.ReasoningEfforts},
		}
		if model.DisplayName == "" {
			model.DisplayName = item.WireModel
		}
		return channelRuntimeChoice{
			Model: model, ModelSource: domain.ModelSourceOfficial, WireModel: item.WireModel,
			CodexAccountID: account.ID, ReasoningEffort: effort,
			ProxyEnabled: boolFieldDefault(runtimeConfig, "proxy_enabled", account.ProxyEnabled), Fallback: true,
		}, nil
	case domain.ModelSourceClaudeNative:
		if available, detail := s.cachedChannelClaudeNativeAvailable(ctx, executionWorkspaceID, nativeAuth); !available {
			return channelRuntimeChoice{}, channelClaudeNativeUnavailableError(detail)
		}
		model := domain.Model{
			ID: domain.ClaudeNativeModelID(item.WireModel), DisplayName: item.WireModel,
			ProviderID: domain.OfficialClaudeProviderID, Source: domain.ModelSourceClaudeNative,
			Backend: "claude", WireModel: item.WireModel, WireAPI: "anthropic_messages",
		}
		accountMode := ""
		if item.ClaudeAccountID != "" {
			accountMode = domain.AccountModeManaged
		}
		return channelRuntimeChoice{
			Model: model, ModelSource: domain.ModelSourceClaudeNative, WireModel: item.WireModel,
			ReasoningEffort: effort, ProxyEnabled: proxyEnabled,
			ClaudeAccountID: item.ClaudeAccountID, AccountMode: accountMode, Fallback: true,
		}, nil
	case domain.ModelSourceAgyNative:
		model := domain.Model{
			ID: item.ModelID, DisplayName: "Antigravity CLI / " + item.WireModel,
			ProviderID: domain.AgyNativeProviderID, Source: domain.ModelSourceAgyNative,
			Backend: "agy", WireModel: item.WireModel, WireAPI: "acp", DefaultEnvGroupID: domain.AgyNativeEnvGroupID,
		}
		accountMode := ""
		if item.AgyAccountID != "" {
			accountMode = domain.AccountModeManaged
		}
		return channelRuntimeChoice{
			Model: model, ModelSource: domain.ModelSourceAgyNative, WireModel: item.WireModel,
			ReasoningEffort: effort, ProxyEnabled: proxyEnabled,
			AgyAccountID: item.AgyAccountID, AccountMode: accountMode, Fallback: true,
		}, nil
	}
	return channelRuntimeChoice{}, fmt.Errorf("unsupported fallback source")
}

// storedFallbackModels reads the chain already persisted on an instance.
func storedFallbackModels(instance domain.ChannelInstance) []domain.FallbackModel {
	runtimeConfig, _ := mapField(instance.Config, "runtime_default")
	items, _, _ := fallbackModelsField(runtimeConfig)
	return items
}

// activeModelCooldowns reads the shared cooldown table. A read error yields no
// cooldown, so the configured primary is used as before.
func (s *Service) activeModelCooldowns(ctx context.Context) map[string]domain.ModelCooldown {
	rows, err := s.store.ModelCooldowns(ctx)
	if err != nil {
		return nil
	}
	now := s.now().UTC()
	active := make(map[string]domain.ModelCooldown, len(rows))
	for identity, row := range rows {
		if row.Active(now) {
			active[identity] = row
		}
	}
	return active
}

// channelChoiceIdentity is the cooldown key of a resolved runtime choice.
func channelChoiceIdentity(choice channelRuntimeChoice) string {
	return channelFallbackIdentity(domain.FallbackModel{
		ModelSource: choice.ModelSource, ModelID: choice.Model.ID, WireModel: choice.WireModel,
		CodexAccountID: choice.CodexAccountID, ClaudeAccountID: choice.ClaudeAccountID, AgyAccountID: choice.AgyAccountID,
	})
}
