package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

type runtimeSelectionInput struct {
	WorkspaceID     string
	Backend         string
	ModelSource     string
	ModelID         string
	WireModel       string
	CodexAccountID  string
	AgyAccountID    string
	ClaudeAccountID string
	AccountMode     string
}

func (input runtimeSelectionInput) snapshotAccountMode(envGroupID, codexAccountID string) string {
	if input.AccountMode != "" {
		return input.AccountMode
	}
	return domain.LegacyRuntimeAccountMode(envGroupID, codexAccountID, input.AgyAccountID, input.ClaudeAccountID)
}

func validateRuntimeAccountSelection(source, mode, codexID, agyID, claudeID string) error {
	if codexID != "" && source != domain.ModelSourceOfficial {
		return fmt.Errorf("codex_account_id requires model_source=official")
	}
	if agyID != "" && source != domain.ModelSourceAgyNative {
		return fmt.Errorf("agy_account_id requires model_source=agy_native")
	}
	if claudeID != "" && source != domain.ModelSourceClaudeNative {
		return fmt.Errorf("claude_account_id requires model_source=claude_native")
	}
	switch mode {
	case "":
		return nil // Legacy callers infer the mode from source and account ID.
	case domain.AccountModeWorkspace:
		if source == domain.ModelSourceProvider || codexID != "" || agyID != "" || claudeID != "" {
			return fmt.Errorf("workspace account_mode requires an Official source without an account ID")
		}
	case domain.AccountModeManaged:
		if !((source == domain.ModelSourceOfficial && codexID != "") ||
			(source == domain.ModelSourceAgyNative && agyID != "") || (source == domain.ModelSourceClaudeNative && claudeID != "")) {
			return fmt.Errorf("managed account_mode requires an Official account ID")
		}
	default:
		return fmt.Errorf("account_mode must be workspace or managed")
	}
	return nil
}

func (s *Service) resolveRuntimeSelection(
	ctx context.Context,
	input runtimeSelectionInput,
) (domain.Model, domain.EnvGroup, string, error) {
	source, ok := domain.NormalizeModelSource(input.ModelSource)
	if !ok {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("model_source must be env, official, claude_native, or agy_native")
	}
	if source == "" {
		source = domain.ModelSourceProvider
	}
	input.CodexAccountID = strings.TrimSpace(input.CodexAccountID)
	input.AgyAccountID = strings.TrimSpace(input.AgyAccountID)
	input.ClaudeAccountID = strings.TrimSpace(input.ClaudeAccountID)
	input.AccountMode = strings.TrimSpace(input.AccountMode)
	if err := validateRuntimeAccountSelection(source, input.AccountMode, input.CodexAccountID, input.AgyAccountID, input.ClaudeAccountID); err != nil {
		return domain.Model{}, domain.EnvGroup{}, "", err
	}
	if source == domain.ModelSourceOfficial {
		return s.resolveOfficialCodexSelection(ctx, input)
	}
	if source == domain.ModelSourceClaudeNative {
		return s.resolveClaudeNativeSelection(ctx, input)
	}
	if source == domain.ModelSourceAgyNative {
		return s.resolveAgyNativeSelection(ctx, input)
	}
	model, err := s.store.Model(ctx, strings.TrimSpace(input.ModelID))
	if err != nil {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("model: %w", err)
	}
	if model.Backend == "agy" {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("agy requires model_source=agy_native")
	}
	if model.Source != "" && model.Source != domain.ModelSourceProvider {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("managed models must be selected through their runtime source")
	}
	backend := strings.TrimSpace(input.Backend)
	if backend != "" && backend != model.Backend {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("backend does not match model backend")
	}
	if model.DefaultEnvGroupID == "" {
		envGroup, repairErr := s.repairDefaultEnvGroup(ctx, &model)
		if repairErr != nil {
			return domain.Model{}, domain.EnvGroup{}, "", repairErr
		}
		return model, envGroup, "", nil
	}
	envGroup, err := s.store.EnvGroup(ctx, model.DefaultEnvGroupID)
	if err != nil {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("env group: %w", err)
	}
	if model.ProviderID != "" && envGroup.ProviderID != "" && model.ProviderID != envGroup.ProviderID {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("env group provider does not match model provider")
	}
	return model, envGroup, "", nil
}

func (s *Service) resolveAgyNativeSelection(ctx context.Context, input runtimeSelectionInput) (domain.Model, domain.EnvGroup, string, error) {
	if backend := strings.TrimSpace(input.Backend); backend != "" && backend != "agy" {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("agy_native requires the agy backend")
	}
	if input.AgyAccountID != "" {
		if err := s.agyAccountAvailable(ctx, input.AgyAccountID); err != nil {
			return domain.Model{}, domain.EnvGroup{}, "", err
		}
	}
	wireModel := strings.TrimSpace(input.WireModel)
	if wireModel == "" {
		wireModel = "default"
	}
	if len(wireModel) > 160 || strings.ContainsAny(wireModel, " \t\r\n") {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("invalid agy ACP model ID")
	}
	now := s.now().UTC()
	group := domain.EnvGroup{
		ID: domain.AgyNativeEnvGroupID, Name: "Antigravity CLI Native Runtime",
		ProviderID: domain.AgyNativeProviderID, Backend: "agy", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.UpsertEnvGroup(ctx, group); err != nil {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("agy native env group: %w", err)
	}
	model := domain.Model{
		ID: domain.AgyNativeModelID(wireModel), DisplayName: "Antigravity CLI / " + wireModel,
		ProviderID: domain.AgyNativeProviderID, Source: domain.ModelSourceAgyNative,
		Backend: "agy", WireModel: wireModel, WireAPI: "acp", DefaultEnvGroupID: group.ID,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.UpsertModel(ctx, model); err != nil {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("agy native runtime model: %w", err)
	}
	return model, group, "", nil
}

func (s *Service) resolveClaudeNativeSelection(
	ctx context.Context,
	input runtimeSelectionInput,
) (domain.Model, domain.EnvGroup, string, error) {
	if backend := strings.TrimSpace(input.Backend); backend != "" && backend != "claude" {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("Claude native account requires the claude backend")
	}
	if input.ClaudeAccountID != "" {
		if err := s.claudeAccountAvailable(ctx, input.ClaudeAccountID); err != nil {
			return domain.Model{}, domain.EnvGroup{}, "", err
		}
	}
	wireModel := strings.ToLower(strings.TrimSpace(input.WireModel))
	if wireModel == "" {
		wireModel = "default"
	}
	if len(wireModel) > 160 || strings.ContainsAny(wireModel, " \t\r\n") {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("invalid Claude official model")
	}
	option, _ := s.claudeModelOption(ctx, input.WorkspaceID, wireModel)
	displayName := option.DisplayName
	if displayName == "" {
		displayName = claudeNativeDisplayName(wireModel)
	}
	now := s.now().UTC()
	envGroup := domain.EnvGroup{
		ID: domain.ClaudeNativeEnvGroupID, Name: "Claude Code Native Runtime",
		ProviderID: domain.OfficialClaudeProviderID, Backend: "claude", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.UpsertEnvGroup(ctx, envGroup); err != nil {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("Claude native env group: %w", err)
	}
	capabilities := map[string]any{}
	if option.ResolvedModel != "" {
		capabilities["resolved_model"] = option.ResolvedModel
	}
	if len(option.SupportedEffortLevels) > 0 {
		capabilities["reasoning_efforts"] = option.SupportedEffortLevels
	}
	if option.SupportsAdaptiveThinking {
		capabilities["supports_adaptive_thinking"] = true
	}
	if option.SupportsFastMode {
		capabilities["supports_fast_mode"] = true
	}
	if option.SupportsAutoMode {
		capabilities["supports_auto_mode"] = true
	}
	// ContextWindow is deliberately left unset. It drives
	// CLAUDE_CODE_MAX_CONTEXT_TOKENS at execution time, and the CLI reports no
	// window for an official model -- so any value here would be a guess that
	// could make Claude compact earlier than it should. The context page resolves
	// a window for display through ClaudeContextWindow instead, which keeps a
	// guess out of the run.
	model := domain.Model{
		ID: domain.ClaudeNativeModelID(wireModel), DisplayName: displayName,
		ProviderID: domain.OfficialClaudeProviderID, Source: domain.ModelSourceClaudeNative,
		Backend: "claude", WireModel: wireModel, WireAPI: "anthropic_messages",
		Capabilities:      capabilities,
		DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.UpsertModel(ctx, model); err != nil {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("Claude native runtime model: %w", err)
	}
	return model, envGroup, "", nil
}

func (s *Service) claudeModelOption(ctx context.Context, workspaceID, wireModel string) (domain.ClaudeModelOption, bool) {
	workspaceID = strings.TrimSpace(workspaceID)
	if workspaceID == "" {
		return domain.ClaudeModelOption{}, false
	}
	workspace, err := s.store.Workspace(ctx, workspaceID)
	if err != nil {
		return domain.ClaudeModelOption{}, false
	}
	for _, model := range workspacepkg.ClaudeModelsFromCapabilities(workspace.Capabilities) {
		if strings.EqualFold(strings.TrimSpace(model.WireModel), wireModel) {
			return model, true
		}
	}
	return domain.ClaudeModelOption{}, false
}

func claudeNativeDisplayName(wireModel string) string {
	if displayName := map[string]string{
		"default": "Claude 默认模型",
		"sonnet":  "Claude Sonnet",
		"opus":    "Claude Opus",
		"haiku":   "Claude Haiku",
	}[wireModel]; displayName != "" {
		return displayName
	}
	return wireModel
}

func (s *Service) repairDefaultEnvGroup(ctx context.Context, model *domain.Model) (domain.EnvGroup, error) {
	groups, err := s.store.ListEnvGroups(ctx)
	if err != nil {
		return domain.EnvGroup{}, fmt.Errorf("env groups: %w", err)
	}
	generic := make([]domain.EnvGroup, 0, 1)
	exact := make([]domain.EnvGroup, 0, 1)
	for _, group := range groups {
		if group.ProviderID != model.ProviderID || group.Backend != model.Backend {
			continue
		}
		configuredModel := strings.TrimSpace(group.Environment["OPENAI_MODEL"])
		if configuredModel == "" {
			configuredModel = strings.TrimSpace(group.Environment["ANTHROPIC_MODEL"])
		}
		switch {
		case configuredModel == model.WireModel:
			exact = append(exact, group)
		case configuredModel == "":
			generic = append(generic, group)
		}
	}
	candidates := exact
	if len(candidates) == 0 && len(generic) == 1 {
		candidates = generic
	}
	if len(candidates) != 1 {
		return s.createDefaultEnvGroup(ctx, model)
	}
	model.DefaultEnvGroupID = candidates[0].ID
	model.UpdatedAt = s.now().UTC()
	if err := s.store.UpsertModel(ctx, *model); err != nil {
		return domain.EnvGroup{}, fmt.Errorf("save model default env group: %w", err)
	}
	return candidates[0], nil
}

// createDefaultEnvGroup provisions a dedicated env group for a provider model
// that has no unambiguous default. Models created without an env group (for
// example from the pet model admin) would otherwise fail every Task runtime
// sync with "model has no default env group". The environment mirrors
// /api/v1/providers/add-models so the two creation paths stay equivalent.
func (s *Service) createDefaultEnvGroup(ctx context.Context, model *domain.Model) (domain.EnvGroup, error) {
	provider, err := s.store.Provider(ctx, strings.TrimSpace(model.ProviderID))
	if err != nil {
		return domain.EnvGroup{}, fmt.Errorf("model provider is unavailable")
	}
	wireAPI, err := defaultModelWireAPI(model.Backend, model.WireAPI)
	if err != nil {
		return domain.EnvGroup{}, err
	}
	now := s.now().UTC()
	secretRefs := map[string]string{}
	var environment map[string]string
	if wireAPI == "anthropic_messages" {
		anthropicBase := strings.TrimSpace(provider.AnthropicBaseURL)
		if anthropicBase == "" {
			anthropicBase = provider.BaseURL
		}
		credentialEnv := "ANTHROPIC_API_KEY"
		if provider.AuthStyle == "bearer" {
			credentialEnv = "ANTHROPIC_AUTH_TOKEN"
		}
		if provider.CredentialRef != "" {
			secretRefs[credentialEnv] = provider.CredentialRef
		}
		environment = map[string]string{
			"ANTHROPIC_BASE_URL": anthropicBase,
			"ANTHROPIC_MODEL":    model.WireModel,
		}
	} else {
		if provider.CredentialRef != "" {
			secretRefs["OPENAI_API_KEY"] = provider.CredentialRef
		}
		environment = map[string]string{
			"OPENAI_BASE_URL": provider.BaseURL,
			"OPENAI_MODEL":    model.WireModel,
			"CODEX_WIRE_API":  wireAPI,
			"CODEX_ENV_KEY":   "OPENAI_API_KEY",
			"AHA_PROVIDER_ID": provider.ID,
		}
	}
	group := domain.EnvGroup{
		ID: domain.NewID("env"), Name: provider.Name + " / " + model.WireModel,
		ProviderID: provider.ID, Backend: model.Backend, Revision: 1,
		Environment: environment, SecretRefs: secretRefs,
		SecretConfigured: provider.CredentialConfigured, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.UpsertEnvGroup(ctx, group); err != nil {
		return domain.EnvGroup{}, fmt.Errorf("create default env group: %w", err)
	}
	model.DefaultEnvGroupID = group.ID
	model.UpdatedAt = now
	if err := s.store.UpsertModel(ctx, *model); err != nil {
		return domain.EnvGroup{}, fmt.Errorf("save model default env group: %w", err)
	}
	return group, nil
}

func defaultModelWireAPI(backend, wireAPI string) (string, error) {
	wireAPI = strings.ToLower(strings.TrimSpace(wireAPI))
	if wireAPI == "chat_completions" {
		wireAPI = "chat"
	}
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case "claude":
		if wireAPI == "" {
			wireAPI = "anthropic_messages"
		}
		if wireAPI != "anthropic_messages" {
			return "", fmt.Errorf("Claude Backend requires Anthropic Messages")
		}
	case "codex":
		if wireAPI == "" {
			wireAPI = "responses"
		}
		if wireAPI != "responses" && wireAPI != "chat" {
			return "", fmt.Errorf("Codex Backend does not support wire API %q", wireAPI)
		}
	case "dsh":
		if wireAPI == "" {
			wireAPI = "responses"
		}
		switch wireAPI {
		case "responses", "chat", "anthropic_messages":
		default:
			return "", fmt.Errorf("DSH Backend does not support wire API %q", wireAPI)
		}
	default:
		return "", fmt.Errorf("unknown model backend %q", backend)
	}
	return wireAPI, nil
}

func (s *Service) resolveOfficialCodexSelection(
	ctx context.Context,
	input runtimeSelectionInput,
) (domain.Model, domain.EnvGroup, string, error) {
	if backend := strings.TrimSpace(input.Backend); backend != "" && backend != "codex" {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("official model usage requires the codex backend")
	}
	accountID := input.CodexAccountID
	wireModel := strings.TrimSpace(input.WireModel)
	var option domain.CodexModelOption
	var modelID string
	if input.AccountMode == domain.AccountModeWorkspace {
		if wireModel == "" {
			wireModel = domain.CodexDefaultWireModel
		}
		if len(wireModel) > 160 || strings.ContainsAny(wireModel, " \t\r\n") {
			return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("invalid Codex model ID")
		}
		workspace, err := s.store.Workspace(ctx, strings.TrimSpace(input.WorkspaceID))
		if err != nil {
			return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("Codex workspace: %w", err)
		}
		if err := validateWorkspaceCodexLogin(workspace); err != nil {
			return domain.Model{}, domain.EnvGroup{}, "", err
		}
		if wireModel == domain.CodexDefaultWireModel {
			option = domain.CodexModelOption{WireModel: wireModel, DisplayName: "Codex CLI 默认模型"}
		} else {
			for _, candidate := range workspacepkg.CodexModelsFromCapabilities(workspace.Capabilities) {
				if candidate.WireModel == wireModel {
					option = candidate
					break
				}
			}
			if option.WireModel == "" {
				return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("当前 Workspace 未检测到 Codex 模型 %q，请刷新 Workspace 状态或选择 Codex CLI 默认模型", wireModel)
			}
			modelID = domain.WorkspaceCodexModelID(workspace.ID, wireModel)
		}
	} else {
		account, err := s.store.CodexAccount(ctx, accountID)
		if err != nil {
			return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("Codex account: %w", err)
		}
		if !account.CredentialConfigured {
			return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("Codex account credentials are not configured")
		}
		if status := strings.TrimSpace(account.Status); status != "" && status != "ready" {
			return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("Codex account %q is unavailable: %s", account.Label, status)
		}
		for _, candidate := range account.AvailableModels {
			if candidate.WireModel == wireModel {
				option = candidate
				break
			}
		}
		if option.WireModel == "" {
			return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("selected model is not available for this Codex account")
		}
	}
	if modelID == "" {
		modelID = domain.OfficialCodexModelID(accountID, option.WireModel)
	}
	now := s.now().UTC()
	envGroup := domain.EnvGroup{
		ID: domain.OfficialCodexEnvGroupID, Name: "Official Codex Runtime",
		ProviderID: domain.OfficialCodexProviderID, Backend: "codex", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.UpsertEnvGroup(ctx, envGroup); err != nil {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("official Codex env group: %w", err)
	}
	contextWindow := option.MaxContextWindow
	if contextWindow == 0 {
		contextWindow = option.ContextWindow
	}
	capabilities := map[string]any{"reasoning_efforts": option.ReasoningEfforts}
	// Recorded only when the catalog lists service tiers, so execution can drop
	// a stored Fast choice for a model that has no Fast tier.
	if fast, known := domain.CodexFastSupport(option); known {
		capabilities["supports_fast_mode"] = fast
	}
	model := domain.Model{
		ID: modelID, DisplayName: option.DisplayName,
		ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
		CodexAccountID: accountID,
		Backend:        "codex", WireModel: option.WireModel, WireAPI: "responses",
		ContextWindow: contextWindow, DefaultEffort: option.DefaultEffort,
		Capabilities:      capabilities,
		DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
	}
	if model.DisplayName == "" {
		model.DisplayName = model.WireModel
	}
	if err := s.store.UpsertModel(ctx, model); err != nil {
		return domain.Model{}, domain.EnvGroup{}, "", fmt.Errorf("official Codex runtime model: %w", err)
	}
	return model, envGroup, accountID, nil
}

func validateWorkspaceCodexLogin(workspace domain.Workspace) error {
	if err := workspacepkg.CheckBackendProbe(workspace, "codex"); err != nil {
		return err
	}
	authStatus, authError := workspacepkg.CodexAuthStatusFromCapabilities(workspace.Capabilities)
	switch authStatus {
	case workspacepkg.CodexAuthStatusLoggedIn:
		return nil
	case workspacepkg.CodexAuthStatusNotLoggedIn:
		return fmt.Errorf("Codex 工作区未登录，请先在 Workspace 主机执行 codex login 后刷新状态")
	default:
		if authError != "" {
			return fmt.Errorf("Codex 工作区登录状态未检测或未知（%s），请刷新 Workspace 状态", authError)
		}
		return fmt.Errorf("Codex 工作区登录状态未检测或未知，请刷新 Workspace 状态")
	}
}

// withLiveCodexFastSupport overlays the Fast support the Codex catalog declares
// now (the account's AvailableModels, or the Workspace probe for a Workspace
// login) onto the stored model before a run. The model row records Fast only
// when it was last selected, so without this a Task saved with Fast would keep
// sending service_tier=priority after an account refresh dropped the tier. A
// catalog that no longer lists the model, or says nothing about tiers, leaves
// the stored record alone.
func (s *Service) withLiveCodexFastSupport(ctx context.Context, snapshot domain.RuntimeConfigSnapshot, model domain.Model) domain.Model {
	if !snapshot.FastMode || snapshot.Backend != "codex" || model.Source != domain.ModelSourceOfficial {
		return model
	}
	wire := strings.TrimSpace(snapshot.WireModel)
	if wire == "" {
		wire = model.WireModel
	}
	var options []domain.CodexModelOption
	if snapshot.CodexAccountID != "" {
		account, err := s.store.CodexAccount(ctx, snapshot.CodexAccountID)
		if err != nil {
			return model
		}
		options = account.AvailableModels
	} else if workspace, err := s.store.Workspace(ctx, snapshot.WorkspaceID); err == nil {
		options = workspacepkg.CodexModelsFromCapabilities(workspace.Capabilities)
	}
	for _, option := range options {
		if option.WireModel != wire {
			continue
		}
		fast, known := domain.CodexFastSupport(option)
		if !known {
			return model
		}
		capabilities := make(map[string]any, len(model.Capabilities)+1)
		for key, value := range model.Capabilities {
			capabilities[key] = value
		}
		capabilities["supports_fast_mode"] = fast
		model.Capabilities = capabilities
		return model
	}
	return model
}
