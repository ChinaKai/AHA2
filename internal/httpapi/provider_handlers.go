package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/gateway"
)

// SecretStore persists provider credentials out-of-band from the browser.
type SecretStore interface {
	PutMany(map[string]string) error
	DeleteMany([]string) error
	Get(string) (string, bool)
}

func (s *Server) listProviders(writer http.ResponseWriter, request *http.Request) {
	items, err := s.store.ListProviders(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "list_providers_failed")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "providers": items})
}

func (s *Server) createProvider(writer http.ResponseWriter, request *http.Request) {
	var payload struct {
		Name             string `json:"name"`
		BaseURL          string `json:"base_url"`
		AnthropicBaseURL string `json:"anthropic_base_url"`
		APIKey           string `json:"api_key"`
		AuthStyle        string `json:"auth_style"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	payload.Name = strings.TrimSpace(payload.Name)
	payload.BaseURL = strings.TrimRight(strings.TrimSpace(payload.BaseURL), "/")
	payload.AnthropicBaseURL = strings.TrimRight(strings.TrimSpace(payload.AnthropicBaseURL), "/")
	if payload.Name == "" || payload.BaseURL == "" {
		writeError(writer, http.StatusBadRequest, "provider_name_and_base_url_required")
		return
	}
	authStyle := strings.TrimSpace(payload.AuthStyle)
	if authStyle == "" {
		authStyle = "auto"
	}
	id := providerID(payload.Name, payload.BaseURL)
	now := time.Now().UTC()
	item := domain.Provider{
		ID: id, Name: payload.Name, BaseURL: payload.BaseURL, AnthropicBaseURL: payload.AnthropicBaseURL, AuthStyle: authStyle,
		CreatedAt: now, UpdatedAt: now,
	}
	if payload.APIKey != "" {
		ref := "provider/" + id + "/credential"
		if s.secrets != nil {
			if err := s.secrets.PutMany(map[string]string{ref: payload.APIKey}); err != nil {
				writeError(writer, http.StatusInternalServerError, "store_secrets_failed")
				return
			}
		}
		item.CredentialRef = ref
		item.CredentialConfigured = true
	} else if existing, err := s.store.Provider(request.Context(), id); err == nil {
		item.CredentialRef = existing.CredentialRef
		item.CredentialConfigured = existing.CredentialConfigured
	}
	if err := s.store.UpsertProvider(request.Context(), item); err != nil {
		writeError(writer, http.StatusInternalServerError, "create_provider_failed")
		return
	}
	s.audit(request, "provider.create", "provider", item.ID, map[string]any{"name": item.Name})
	writeJSON(writer, http.StatusCreated, map[string]any{"ok": true, "provider": item})
}

func (s *Server) updateProvider(writer http.ResponseWriter, request *http.Request) {
	id := request.PathValue("id")
	existing, err := s.store.Provider(request.Context(), id)
	if err != nil {
		writeError(writer, http.StatusNotFound, "provider_not_found")
		return
	}
	var payload struct {
		Name             string `json:"name"`
		BaseURL          string `json:"base_url"`
		AnthropicBaseURL string `json:"anthropic_base_url"`
		AuthStyle        string `json:"auth_style"`
		APIKey           string `json:"api_key"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	name := strings.TrimSpace(payload.Name)
	baseURL := strings.TrimRight(strings.TrimSpace(payload.BaseURL), "/")
	if name == "" || baseURL == "" {
		writeError(writer, http.StatusBadRequest, "provider_name_and_base_url_required")
		return
	}
	authStyle := strings.TrimSpace(payload.AuthStyle)
	if authStyle == "" {
		authStyle = "auto"
	}
	newID := providerID(name, baseURL)
	now := time.Now().UTC()
	item := domain.Provider{
		ID: newID, Name: name, BaseURL: baseURL,
		AnthropicBaseURL: strings.TrimRight(strings.TrimSpace(payload.AnthropicBaseURL), "/"),
		AuthStyle:        authStyle, CreatedAt: existing.CreatedAt, UpdatedAt: now,
	}
	oldCredentialRef := "provider/" + id + "/credential"
	if strings.TrimSpace(payload.APIKey) != "" {
		ref := "provider/" + newID + "/credential"
		if s.secrets != nil {
			if err := s.secrets.PutMany(map[string]string{ref: payload.APIKey}); err != nil {
				writeError(writer, http.StatusInternalServerError, "store_secrets_failed")
				return
			}
			if newID != id {
				_ = s.secrets.DeleteMany([]string{oldCredentialRef})
			}
		}
		item.CredentialRef = ref
		item.CredentialConfigured = true
	} else if newID == id {
		item.CredentialRef = existing.CredentialRef
		item.CredentialConfigured = existing.CredentialConfigured
	} else if s.secrets != nil {
		if value, ok := s.secrets.Get(oldCredentialRef); ok {
			ref := "provider/" + newID + "/credential"
			if err := s.secrets.PutMany(map[string]string{ref: value}); err == nil {
				_ = s.secrets.DeleteMany([]string{oldCredentialRef})
				item.CredentialRef = ref
				item.CredentialConfigured = true
			}
		}
	}
	if err := s.store.UpsertProvider(request.Context(), item); err != nil {
		writeError(writer, http.StatusInternalServerError, "update_provider_failed")
		return
	}
	if newID != id {
		if err := s.store.RemapProvider(request.Context(), id, newID); err != nil {
			writeError(writer, http.StatusInternalServerError, "update_provider_failed")
			return
		}
		_ = s.store.DeleteProvider(request.Context(), id)
	}
	// An updated Provider (key, endpoint or auth style) may lift an auth or
	// quota failure: the shared cooldown of its models starts over.
	_, _ = s.store.ClearModelCooldownsForProvider(request.Context(), id)
	_, _ = s.store.ClearModelCooldownsForProvider(request.Context(), newID)
	s.audit(request, "provider.update", "provider", newID, map[string]any{"name": item.Name})
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "provider": item})
}

func (s *Server) deleteProvider(writer http.ResponseWriter, request *http.Request) {
	id := request.PathValue("id")
	if _, err := s.store.Provider(request.Context(), id); err != nil {
		writeError(writer, http.StatusNotFound, "provider_not_found")
		return
	}
	models, _ := s.store.ListModels(request.Context())
	envGroups, _ := s.store.ListEnvGroups(request.Context())
	var secretKeys []string
	deletedModels := 0
	for _, model := range models {
		if model.ProviderID != id {
			continue
		}
		if err := s.store.DeleteModel(request.Context(), model.ID); err != nil {
			writeError(writer, http.StatusInternalServerError, "delete_provider_models_failed")
			return
		}
		deletedModels++
	}
	retainedGroups := 0
	for _, group := range envGroups {
		if group.ProviderID != id {
			continue
		}
		for _, ref := range group.SecretRefs {
			secretKeys = append(secretKeys, ref)
		}
		inUse, err := s.store.EnvGroupInUse(request.Context(), group.ID)
		if err != nil {
			writeError(writer, http.StatusInternalServerError, "delete_provider_env_groups_failed")
			return
		}
		if !inUse {
			if err := s.store.DeleteEnvGroup(request.Context(), group.ID); err != nil {
				writeError(writer, http.StatusInternalServerError, "delete_provider_env_groups_failed")
				return
			}
			continue
		}
		// Historical snapshots keep the env group row for referential integrity,
		// but deleting a provider must still remove every credential it owned.
		group.SecretRefs = map[string]string{}
		group.SecretNames = nil
		group.SecretConfigured = false
		group.UpdatedAt = time.Now().UTC()
		if err := s.store.UpsertEnvGroup(request.Context(), group); err != nil {
			writeError(writer, http.StatusInternalServerError, "delete_provider_env_groups_failed")
			return
		}
		retainedGroups++
	}
	provider, err := s.store.Provider(request.Context(), id)
	if err == nil && provider.CredentialRef != "" {
		secretKeys = append(secretKeys, provider.CredentialRef)
	}
	if s.secrets != nil {
		_ = s.secrets.DeleteMany(secretKeys)
	}
	if err := s.store.DeleteProvider(request.Context(), id); err != nil {
		writeError(writer, http.StatusInternalServerError, "delete_provider_failed")
		return
	}
	s.audit(request, "provider.delete", "provider", id, map[string]any{
		"deleted_models": deletedModels, "retained_env_groups": retainedGroups,
	})
	writeJSON(writer, http.StatusOK, map[string]any{
		"ok": true, "deleted_models": deletedModels,
		"warning": "Provider 及其模型已删除；使用这些模型的任务会暂停输入，进入任务后可重新选择模型。",
	})
}

func (s *Server) deleteModel(writer http.ResponseWriter, request *http.Request) {
	id := request.PathValue("id")
	if _, err := s.store.Model(request.Context(), id); err != nil {
		writeError(writer, http.StatusNotFound, "model_not_found")
		return
	}
	// DeleteModels owns the whole delete flow so the single-model HTTP entry and
	// the approved batch path clean Env Groups and per-env secrets identically.
	cleanup, err := s.store.DeleteModels(request.Context(), []string{id})
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "delete_model_failed")
		return
	}
	if s.secrets != nil && len(cleanup.SecretRefs) > 0 {
		_ = s.secrets.DeleteMany(cleanup.SecretRefs)
	}
	s.audit(request, "model.delete", "model", id, map[string]any{
		"deleted_env_group_ids": cleanup.DeletedEnvGroupIDs, "deleted_secret_count": len(cleanup.SecretRefs),
	})
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
}

// requestBatchDeleteModels creates one approval for deleting several models.
// The models are not deleted here: the owner still approves the batch in the
// approval center, where the snapshotted names and count are shown.
func (s *Server) requestBatchDeleteModels(writer http.ResponseWriter, request *http.Request) {
	if s.app == nil {
		writeError(writer, http.StatusServiceUnavailable, "app_unavailable")
		return
	}
	var payload struct {
		ModelIDs []string `json:"model_ids"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	if len(payload.ModelIDs) == 0 {
		writeErrorDetail(writer, http.StatusBadRequest, "model_ids_required", "请至少选择一个模型")
		return
	}
	approval, err := s.app.RequestModelBatchDelete(request.Context(), payload.ModelIDs)
	if err != nil {
		writeErrorDetail(writer, http.StatusBadRequest, "batch_delete_models_failed", err.Error())
		return
	}
	// Audit the normalized ids the approval actually carries, not the raw
	// request: duplicates or blank entries would otherwise inflate the count.
	var normalized struct {
		ModelIDs []string `json:"model_ids"`
	}
	_ = json.Unmarshal([]byte(approval.Payload), &normalized)
	s.audit(request, "model.batch_delete_request", "model_batch", approval.ID, map[string]any{
		"model_ids": normalized.ModelIDs, "count": len(normalized.ModelIDs), "approval_id": approval.ID,
	})
	writeJSON(writer, http.StatusAccepted, map[string]any{"ok": true, "approval": approval})
}

func (s *Server) detectModelsHandler(writer http.ResponseWriter, request *http.Request) {
	var payload struct {
		ProviderID string `json:"provider_id"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	provider, err := s.store.Provider(request.Context(), strings.TrimSpace(payload.ProviderID))
	if err != nil {
		writeError(writer, http.StatusNotFound, "provider_not_found")
		return
	}
	apiKey := ""
	if provider.CredentialRef != "" && s.secrets != nil {
		apiKey, _ = s.secrets.Get(provider.CredentialRef)
	}
	result, err := gateway.DetectModelsContext(request.Context(), provider.BaseURL, apiKey, provider.AuthStyle, 15*time.Second)
	if err != nil {
		writeJSON(writer, http.StatusBadGateway, map[string]any{"ok": false, "error": "detect_models_failed", "message": err.Error()})
		return
	}
	if len(result.Models) == 0 {
		writeJSON(writer, http.StatusBadGateway, map[string]any{"ok": false, "error": "no_models_found"})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"ok": true, "provider_id": provider.ID, "auth_style": result.AuthStyle, "models": result.Models,
	})
}

func (s *Server) probeProviderModel(writer http.ResponseWriter, request *http.Request) {
	var payload struct {
		ModelID   string `json:"model_id"`
		AuthStyle string `json:"auth_style"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	provider, err := s.store.Provider(request.Context(), strings.TrimSpace(request.PathValue("id")))
	if err != nil {
		writeError(writer, http.StatusNotFound, "provider_not_found")
		return
	}
	modelID := strings.TrimSpace(payload.ModelID)
	if modelID == "" {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "model_id_required"})
		return
	}
	apiKey := ""
	if provider.CredentialRef != "" && s.secrets != nil {
		apiKey, _ = s.secrets.Get(provider.CredentialRef)
	}
	authStyle := strings.TrimSpace(payload.AuthStyle)
	if authStyle == "" {
		authStyle = provider.AuthStyle
	}
	capabilities, anthropicBase, protocolErrors := s.modelDetectionJobs.probe(request.Context(), provider, apiKey, authStyle, modelID)
	retryStyle := ""
	switch {
	case modelProbeAllStatus(capabilities, "unavailable"):
		// HTTP 5xx, transport failures, and request timeouts are transient;
		// give the gateway one more chance before reporting the protocols.
		retryStyle = authStyle
	case modelProbeAllStatus(capabilities, "unauthorized") && !strings.EqualFold(authStyle, "auto"):
		// A catalog that accepts one header does not guarantee every model
		// endpoint does; retry with both header styles.
		retryStyle = "auto"
	}
	if retryStyle != "" && request.Context().Err() == nil {
		if retried, retriedBase, retriedErrors := s.modelDetectionJobs.probe(request.Context(), provider, apiKey, retryStyle, modelID); len(retried) > 0 {
			capabilities, anthropicBase, protocolErrors = retried, retriedBase, retriedErrors
		}
	}
	model := gateway.DetectedModel{ID: modelID, Capabilities: capabilities}
	s.audit(request, "provider.model.probe", "provider", provider.ID, map[string]any{
		"model_id": modelID, "auth_style": authStyle, "retried": retryStyle != "", "capabilities": capabilities, "errors": protocolErrors,
	})
	writeJSON(writer, http.StatusOK, map[string]any{
		"ok": true, "provider_id": provider.ID, "model": model, "anthropic_base_url": anthropicBase, "protocol_errors": protocolErrors,
	})
}

func modelProbeAllStatus(capabilities map[string]string, status string) bool {
	if len(capabilities) == 0 {
		return false
	}
	for _, value := range capabilities {
		if value != status {
			return false
		}
	}
	return true
}

func (s *Server) addModelsHandler(writer http.ResponseWriter, request *http.Request) {
	var payload struct {
		ProviderID       string   `json:"provider_id"`
		Backend          string   `json:"backend"`
		WireAPI          string   `json:"wire_api"`
		AnthropicBaseURL string   `json:"anthropic_base_url"`
		ModelIDs         []string `json:"model_ids"`
		Models           []struct {
			ID                string   `json:"id"`
			Backend           string   `json:"backend"`
			WireAPI           string   `json:"wire_api"`
			WireAPIs          []string `json:"wire_apis"`
			MaxInputTokens    int64    `json:"max_input_tokens"`
			MaxOutputTokens   int64    `json:"max_output_tokens"`
			AutoCompactWindow int64    `json:"auto_compact_window"`
		} `json:"models"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	provider, err := s.store.Provider(request.Context(), strings.TrimSpace(payload.ProviderID))
	if err != nil {
		writeError(writer, http.StatusNotFound, "provider_not_found")
		return
	}
	if anthropic := strings.TrimRight(strings.TrimSpace(payload.AnthropicBaseURL), "/"); anthropic != "" && provider.AnthropicBaseURL != anthropic {
		provider.AnthropicBaseURL = anthropic
		provider.UpdatedAt = time.Now().UTC()
		_ = s.store.UpsertProvider(request.Context(), provider)
	}
	type pick struct {
		id                string
		wireAPI           string
		backend           string
		maxInputTokens    int64
		maxOutputTokens   int64
		autoCompactWindow int64
	}
	var picks []pick
	seenPick := make(map[string]bool)
	for _, item := range payload.Models {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			continue
		}
		backend := strings.TrimSpace(item.Backend)
		if backend == "" {
			backend = strings.TrimSpace(payload.Backend)
		}
		wapis := item.WireAPIs
		if len(wapis) == 0 && strings.TrimSpace(item.WireAPI) != "" {
			wapis = []string{item.WireAPI}
		}
		if len(wapis) == 0 {
			wapis = []string{"responses"}
		}
		for _, wire := range wapis {
			wire = normalizeWireAPI(wire)
			key := id + "\x00" + wire + "\x00" + backend
			if seenPick[key] {
				continue
			}
			seenPick[key] = true
			picks = append(picks, pick{id: id, wireAPI: wire, backend: backend, maxInputTokens: item.MaxInputTokens, maxOutputTokens: item.MaxOutputTokens, autoCompactWindow: item.AutoCompactWindow})
		}
	}
	if len(picks) == 0 {
		wire := normalizeWireAPI(payload.WireAPI)
		for _, id := range payload.ModelIDs {
			if id = strings.TrimSpace(id); id != "" {
				picks = append(picks, pick{id: id, wireAPI: wire, backend: strings.TrimSpace(payload.Backend)})
			}
		}
	}
	if len(picks) == 0 {
		writeError(writer, http.StatusBadRequest, "models_required")
		return
	}
	for index := range picks {
		backend, err := resolveModelBackend(picks[index].backend, picks[index].wireAPI)
		if err != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_model_backend", "message": err.Error()})
			return
		}
		picks[index].backend = backend
	}
	existing, _ := s.store.ListModels(request.Context())
	existingKey := make(map[string]bool, len(existing))
	for _, item := range existing {
		if item.ProviderID == provider.ID && item.WireModel != "" {
			existingKey[provider.ID+"\x00"+item.WireModel+"\x00"+item.Backend] = true
		}
	}
	now := time.Now().UTC()
	var created []domain.Model
	skipped := 0
	for _, pick := range picks {
		backend := pick.backend
		key := provider.ID + "\x00" + pick.id + "\x00" + backend
		if existingKey[key] {
			skipped++
			continue
		}
		backendName, envGroup := buildEnvGroup(provider, pick.id, pick.wireAPI, backend, now)
		if err := s.store.UpsertEnvGroup(request.Context(), envGroup); err != nil {
			writeError(writer, http.StatusInternalServerError, "create_env_group_failed")
			return
		}
		maxOutputTokens := domain.DefaultMaxOutputTokens(pick.maxInputTokens, pick.maxOutputTokens)
		autoCompactWindow := pick.autoCompactWindow
		if autoCompactWindow <= 0 {
			autoCompactWindow = domain.DefaultAutoCompactWindow(pick.maxInputTokens, maxOutputTokens)
		}
		item := domain.Model{
			ID: domain.NewID("model"), DisplayName: pick.id, ProviderID: provider.ID, Source: "provider", Backend: backendName,
			WireModel: pick.id, WireAPI: pick.wireAPI, DefaultEnvGroupID: envGroup.ID,
			ContextWindow: pick.maxInputTokens, MaxOutputTokens: maxOutputTokens,
			AutoCompactWindow: autoCompactWindow,
			Capabilities:      map[string]any{"supports_image_input": true}, CreatedAt: now, UpdatedAt: now,
		}
		if err := s.store.UpsertModel(request.Context(), item); err != nil {
			writeError(writer, http.StatusInternalServerError, "create_model_failed")
			return
		}
		existingKey[key] = true
		created = append(created, item)
	}
	s.audit(request, "provider.add_models", "model", "", map[string]any{"provider_id": provider.ID, "models": len(created), "skipped": skipped})
	writeJSON(writer, http.StatusCreated, map[string]any{
		"ok": true, "provider_id": provider.ID, "models": created, "skipped": skipped,
	})
}

func backendForWire(wireAPI string) string {
	if wireAPI == "anthropic_messages" {
		return "claude"
	}
	return "codex"
}

func resolveModelBackend(requested, wireAPI string) (string, error) {
	backend := strings.ToLower(strings.TrimSpace(requested))
	if backend == "" || backend == "auto" {
		return backendForWire(wireAPI), nil
	}
	if domain.SupportsProviderWireAPI(backend, wireAPI) {
		return backend, nil
	}
	switch backend {
	case "codex":
		// An edit without wire_api passes through the stored value. Codex
		// historically accepts noncanonical values here without rewriting them.
		if wireAPI != normalizeWireAPI(wireAPI) {
			return backend, nil
		}
		return "", fmt.Errorf("Codex Backend does not support Anthropic Messages")
	case "claude":
		return "", fmt.Errorf("Claude Code Backend requires Anthropic Messages")
	case "dsh":
		return "", fmt.Errorf("DSH Backend does not support wire API %q", wireAPI)
	default:
		return "", fmt.Errorf("unknown model backend %q", requested)
	}
}

func (s *Server) updateModel(writer http.ResponseWriter, request *http.Request) {
	id := request.PathValue("id")
	model, err := s.store.Model(request.Context(), id)
	if err != nil {
		writeError(writer, http.StatusNotFound, "model_not_found")
		return
	}
	var payload struct {
		DisplayName string `json:"display_name"`
		// WireModel is the model id sent to the upstream gateway. Keep it clean:
		// a Claude gateway run whose ContextWindow is at least 1M gets Claude
		// Code's "[1m]" marker added at execution time, and health checks strip
		// a marker an older entry still carries.
		WireModel       string `json:"wire_model"`
		WireAPI         string `json:"wire_api"`
		Backend         string `json:"backend"`
		ContextWindow   int64  `json:"context_window"`
		MaxOutputTokens int64  `json:"max_output_tokens"`
		// AutoCompactWindow is a pointer so an update that only renames the
		// model keeps the stored threshold; an explicit 0 means "leave it to
		// the CLI" and must not be replaced by a computed default here.
		AutoCompactWindow *int64  `json:"auto_compact_window"`
		DefaultEffort     *string `json:"default_reasoning_effort"`
		// SupportsImageInput is a pointer so an update that only renames the
		// model keeps the stored capability. Unset means enabled by default;
		// an explicit false is what turns image input off.
		SupportsImageInput *bool `json:"supports_image_input"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	now := time.Now().UTC()
	wireModel := strings.TrimSpace(payload.WireModel)
	renamed := wireModel != "" && wireModel != model.WireModel
	if renamed {
		if len(wireModel) > 160 || strings.ContainsAny(wireModel, " \t\r\n") {
			writeJSON(writer, http.StatusBadRequest, map[string]any{
				"ok": false, "error": "invalid_wire_model",
				"message": "模型 ID 不能超过 160 个字符，也不能包含空白字符",
			})
			return
		}
		model.WireModel = wireModel
	}
	if strings.TrimSpace(payload.DisplayName) != "" {
		model.DisplayName = strings.TrimSpace(payload.DisplayName)
	}
	if payload.DefaultEffort != nil {
		model.DefaultEffort = strings.TrimSpace(*payload.DefaultEffort)
	}
	model.ContextWindow = payload.ContextWindow
	model.MaxOutputTokens = domain.DefaultMaxOutputTokens(payload.ContextWindow, payload.MaxOutputTokens)
	if payload.AutoCompactWindow != nil {
		model.AutoCompactWindow = *payload.AutoCompactWindow
		if model.AutoCompactWindow < 0 {
			model.AutoCompactWindow = 0
		}
		if model.AutoCompactWindow > model.ContextWindow && model.ContextWindow > 0 {
			model.AutoCompactWindow = model.ContextWindow
		}
	}
	if payload.SupportsImageInput != nil {
		if model.Capabilities == nil {
			model.Capabilities = map[string]any{}
		}
		// Store false explicitly: absence is the enabled default, so deleting
		// the key would turn image input back on.
		model.Capabilities["supports_image_input"] = *payload.SupportsImageInput
	}
	nextWire := model.WireAPI
	if wire := strings.TrimSpace(payload.WireAPI); wire != "" {
		nextWire = normalizeWireAPI(wire)
	}
	requestedBackend := strings.TrimSpace(payload.Backend)
	if requestedBackend == "" {
		requestedBackend = model.Backend
	}
	newBackend, backendErr := resolveModelBackend(requestedBackend, nextWire)
	if backendErr != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]any{
			"ok": false, "error": "invalid_model_backend", "message": backendErr.Error(),
		})
		return
	}
	if nextWire != model.WireAPI || newBackend != model.Backend {
		provider, err := s.store.Provider(request.Context(), model.ProviderID)
		if err != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]any{
				"ok": false, "error": "provider_not_found", "message": "无法切换协议：该模型的 Provider 已不存在",
			})
			return
		}
		_, envGroup := buildEnvGroup(provider, model.WireModel, nextWire, newBackend, now)
		if err := s.store.UpsertEnvGroup(request.Context(), envGroup); err != nil {
			writeError(writer, http.StatusInternalServerError, "create_env_group_failed")
			return
		}
		if model.DefaultEnvGroupID != "" && model.DefaultEnvGroupID != envGroup.ID {
			models, _ := s.store.ListModels(request.Context())
			referenced := false
			for _, other := range models {
				if other.ID != model.ID && other.DefaultEnvGroupID == model.DefaultEnvGroupID {
					referenced = true
					break
				}
			}
			if !referenced {
				if inUse, _ := s.store.EnvGroupInUse(request.Context(), model.DefaultEnvGroupID); !inUse {
					_ = s.store.DeleteEnvGroup(request.Context(), model.DefaultEnvGroupID)
				}
			}
		}
		model.DefaultEnvGroupID = envGroup.ID
		model.Backend = newBackend
		model.WireAPI = nextWire
	} else if renamed {
		// Validate the backend and protocol before mutating the env group.
		s.syncEnvGroupModel(request.Context(), model)
	}
	model.UpdatedAt = now
	if err := s.store.UpsertModel(request.Context(), model); err != nil {
		writeError(writer, http.StatusInternalServerError, "update_model_failed")
		return
	}
	s.audit(request, "model.update", "model", id, map[string]any{"backend": model.Backend})
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "model": model})
}

func normalizeWireAPI(value string) string {
	wire := strings.ToLower(strings.TrimSpace(value))
	if wire == "" {
		return "responses"
	}
	switch wire {
	case "responses", "chat", "chat_completions", "anthropic_messages":
		if wire == "chat_completions" {
			return "chat"
		}
		return wire
	default:
		return "responses"
	}
}

func buildEnvGroup(provider domain.Provider, modelID, wireAPI, backendName string, now time.Time) (string, domain.EnvGroup) {
	secretRefs := map[string]string{}
	if provider.CredentialRef != "" {
		secretRefs["OPENAI_API_KEY"] = provider.CredentialRef
	}
	environment := map[string]string{
		"OPENAI_BASE_URL": provider.BaseURL,
		"OPENAI_MODEL":    modelID,
		"CODEX_WIRE_API":  wireAPI,
		"CODEX_ENV_KEY":   "OPENAI_API_KEY",
		"AHA_PROVIDER_ID": provider.ID,
	}
	if wireAPI == "anthropic_messages" {
		anthropicBase := strings.TrimSpace(provider.AnthropicBaseURL)
		if anthropicBase == "" {
			anthropicBase = provider.BaseURL
		}
		credentialEnv := "ANTHROPIC_API_KEY"
		if provider.AuthStyle == "bearer" {
			credentialEnv = "ANTHROPIC_AUTH_TOKEN"
		}
		secretRefs = map[string]string{}
		if provider.CredentialRef != "" {
			secretRefs[credentialEnv] = provider.CredentialRef
		}
		environment = map[string]string{
			"ANTHROPIC_BASE_URL": anthropicBase,
			"ANTHROPIC_MODEL":    modelID,
		}
	}
	envID := domain.NewID("env")
	group := domain.EnvGroup{
		ID: envID, Name: provider.Name + " / " + modelID, ProviderID: provider.ID, Backend: backendName,
		Revision: 1, Environment: environment, SecretRefs: secretRefs,
		SecretConfigured: provider.CredentialConfigured, CreatedAt: now, UpdatedAt: now,
	}
	return backendName, group
}

func providerID(name, baseURL string) string {
	sum := sha256.Sum256([]byte(name + "\x00" + baseURL))
	digest := hex.EncodeToString(sum[:])[:12]
	slug := regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(name), "-")
	slug = strings.Trim(slug, "-")
	if len(slug) > 36 {
		slug = slug[:36]
	}
	if slug == "" {
		slug = "provider"
	}
	return slug + "-" + digest
}

// syncEnvGroupModel keeps a model's env group naming the same model id.
//
// The group is what a backend reading its model from ANTHROPIC_MODEL or
// OPENAI_MODEL will call, so after a rename the two must agree. Groups whose id
// the model does not own are left alone.
func (s *Server) syncEnvGroupModel(ctx context.Context, model domain.Model) {
	if model.DefaultEnvGroupID == "" {
		return
	}
	group, err := s.store.EnvGroup(ctx, model.DefaultEnvGroupID)
	if err != nil {
		return
	}
	for _, name := range []string{"ANTHROPIC_MODEL", "OPENAI_MODEL"} {
		for key := range group.Environment {
			if strings.EqualFold(key, name) {
				group.Environment[key] = model.WireModel
			}
		}
	}
	group.UpdatedAt = time.Now().UTC()
	_ = s.store.UpsertEnvGroup(ctx, group)
}
