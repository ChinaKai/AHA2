package codexaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/proxyconfig"
)

type RefreshResult struct {
	Account  domain.CodexAccount `json:"account"`
	Warnings []string            `json:"warnings,omitempty"`
}

type accountCredentials struct {
	Raw          map[string]any
	AccessToken  string
	RefreshToken string
	IDToken      string
	AccountID    string
}

type accountHTTPError struct {
	status  int
	message string
}

func (e *accountHTTPError) Error() string {
	return fmt.Sprintf("HTTP %d", e.status)
}

func (m *Manager) RefreshAccount(ctx context.Context, id string) (RefreshResult, error) {
	return m.RefreshFrom(ctx, id, false)
}

func (m *Manager) RefreshFrom(ctx context.Context, id string, local bool) (RefreshResult, error) {
	unlock := m.LockAccount(id)
	defer unlock()

	account, err := m.store.CodexAccount(ctx, id)
	if err != nil {
		return RefreshResult{}, fmt.Errorf("Codex 账号不存在: %w", err)
	}
	// A local badge describes identity, never the health of a managed
	// credential. Ignore stale client preferences for configured rows.
	local = local && !account.CredentialConfigured
	before := account
	var version uint64
	var credentials accountCredentials
	if local {
		release, err := m.UseHostLogin(ctx)
		if err != nil {
			return RefreshResult{}, err
		}
		defer release()
		var email string
		credentials, email = localCredentials()
		if !matchesLocal(account, credentials, email) {
			return RefreshResult{}, ErrLocalChanged
		}
	} else {
		version = m.secrets.Revision(account.CredentialRef)
		authJSON, ok := m.secrets.Get(account.CredentialRef)
		if !ok || strings.TrimSpace(authJSON) == "" || m.secrets.Revision(account.CredentialRef) != version {
			return RefreshResult{}, fmt.Errorf("Codex 账号凭据未配置")
		}
		credentials, err = parseAccountCredentials([]byte(authJSON))
		if err != nil {
			return RefreshResult{}, err
		}
		if account.AccountID != "" && credentials.AccountID != account.AccountID {
			return RefreshResult{}, errors.New("Codex account identity mismatch")
		}
	}
	client, err := m.clientForAccount(ctx, account)
	if err != nil {
		return RefreshResult{}, err
	}

	usage, planType, usageErr := m.fetchUsage(ctx, client, credentials)
	if statusCode(usageErr) == http.StatusUnauthorized && credentials.RefreshToken != "" {
		credentials, err = m.refreshCredentials(ctx, client, account, credentials, version)
		if err != nil {
			usageErr = err
		} else {
			version++
			metadata, parseErr := parseAuth(mustJSON(credentials.Raw))
			if parseErr == nil {
				if metadata.Email != "" {
					account.Email = metadata.Email
				}
				if metadata.AccountID != "" {
					account.AccountID = metadata.AccountID
				}
				if metadata.PlanType != "" {
					account.PlanType = metadata.PlanType
				}
			}
			usage, planType, usageErr = m.fetchUsage(ctx, client, credentials)
		}
	}

	// Import also probes this endpoint for authorization. Only the quota
	// refresh needs a usable window before replacing a successful snapshot.
	if usageErr == nil && len(usage.RateLimits) == 0 {
		usageErr = errors.New("missing quota windows")
	}
	// A failed OAuth exchange leaves no usable credentials for the catalog.
	var models []domain.CodexModelOption
	modelsErr := usageErr
	if credentials.AccessToken != "" {
		models, modelsErr = m.fetchModels(ctx, client, credentials)
	}
	if local {
		current, email := localCredentials()
		if !matchesLocal(account, current, email) || credentials.AccessToken != current.AccessToken {
			return RefreshResult{}, ErrLocalChanged
		}
	}
	now := time.Now().UTC()
	warnings := make([]string, 0, 2)
	if usageErr != nil {
		account.UsageError = refreshReason(usageErr)
		warnings = append(warnings, "usage:"+account.UsageError)
	} else {
		account.UsageUpdatedAt = now
		account.Usage = &usage
		account.UsageError = ""
		if planType != "" {
			account.PlanType = planType
		}
	}
	if modelsErr != nil {
		account.ModelsError = refreshReason(modelsErr)
		if account.ModelsError == account.UsageError {
			warnings[0] = "refresh:" + account.ModelsError
		} else {
			warnings = append(warnings, "models:"+account.ModelsError)
		}
	} else {
		account.ModelsUpdatedAt = now
		account.AvailableModels = models
		account.ModelsError = ""
	}
	account.UpdatedAt = now
	if !local && m.secrets.Revision(account.CredentialRef) != version {
		return RefreshResult{}, ErrProfileConflict
	}
	if err := m.store.UpdateCodexRefresh(ctx, before, account); err != nil {
		return RefreshResult{}, err
	}
	if usageErr == nil && CodexUsageAvailable(account.Usage) {
		m.clearModelCooldowns(ctx, account.ID)
	}
	return RefreshResult{Account: account, Warnings: warnings}, nil
}

func (m *Manager) clientForAccount(ctx context.Context, account domain.CodexAccount) (*http.Client, error) {
	if !account.ProxyEnabled {
		return m.httpClient, nil
	}
	if m.proxyRuntime != nil {
		client, err := m.proxyRuntime.Client(ctx, m.httpClient)
		if err != nil {
			return nil, fmt.Errorf("invalid proxy settings: %w", err)
		}
		return client, nil
	}
	settings, err := m.store.ProxySettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取代理设置失败: %w", err)
	}
	client, err := proxyconfig.Client(m.httpClient, settings)
	if err != nil {
		return nil, fmt.Errorf("代理设置无效: %w", err)
	}
	return client, nil
}

func (m *Manager) fetchUsage(
	ctx context.Context,
	client *http.Client,
	credentials accountCredentials,
) (domain.CodexUsage, string, error) {
	body, err := m.accountGET(ctx, client, m.usageURL, credentials, m.currentClientVersion(ctx))
	if err != nil {
		return domain.CodexUsage{}, "", err
	}
	var payload usageResponse
	if err := json.Unmarshal(body, &payload); err != nil {
		return domain.CodexUsage{}, "", fmt.Errorf("解析额度响应失败")
	}
	limits := make([]domain.CodexRateLimit, 0, 2+len(payload.AdditionalRateLimits))
	if item, ok := normalizedRateLimit("codex", "Codex", payload.RateLimit); ok {
		limits = append(limits, item)
	}
	if item, ok := normalizedRateLimit("code_review", "Code Review", payload.CodeReviewRateLimit); ok {
		limits = append(limits, item)
	}
	for index, additional := range payload.AdditionalRateLimits {
		name := strings.TrimSpace(additional.LimitName)
		if name == "" {
			name = strings.TrimSpace(additional.NormalModelSlug)
		}
		if name == "" {
			name = fmt.Sprintf("Additional %d", index+1)
		}
		id := strings.TrimSpace(additional.MeteredFeature)
		if id == "" {
			id = strings.TrimSpace(additional.NormalModelSlug)
		}
		if id == "" {
			id = fmt.Sprintf("additional_%d", index+1)
		}
		if item, ok := normalizedRateLimit(id, name, additional.RateLimit); ok {
			limits = append(limits, item)
		}
	}
	return domain.CodexUsage{
		RateLimits: limits,
		Credits: domain.CodexCredits{
			HasCredits: payload.Credits.HasCredits, Unlimited: payload.Credits.Unlimited,
			OverageLimitReached: payload.Credits.OverageLimitReached,
			Balance:             valueString(payload.Credits.Balance),
		},
		ResetCreditsAvailable: payload.RateLimitResetCredits.AvailableCount,
	}, strings.TrimSpace(payload.PlanType), nil
}

func (m *Manager) fetchModels(
	ctx context.Context,
	client *http.Client,
	credentials accountCredentials,
) ([]domain.CodexModelOption, error) {
	endpoint, err := url.Parse(m.modelsURL)
	if err != nil {
		return nil, fmt.Errorf("模型目录地址无效")
	}
	query := endpoint.Query()
	// One version for both the query and the User-Agent, even if this
	// request straddles the probe TTL.
	version := m.currentClientVersion(ctx)
	query.Set("client_version", version)
	endpoint.RawQuery = query.Encode()
	body, err := m.accountGET(ctx, client, endpoint.String(), credentials, version)
	if err != nil {
		return nil, err
	}
	var payload modelsResponse
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("解析模型目录失败")
	}
	models := make([]domain.CodexModelOption, 0, len(payload.Models))
	for _, model := range payload.Models {
		if strings.TrimSpace(model.Slug) == "" || model.Visibility != "list" {
			continue
		}
		efforts := make([]string, 0, len(model.SupportedReasoningLevels))
		for _, effort := range model.SupportedReasoningLevels {
			if value := strings.TrimSpace(effort.Effort); value != "" {
				efforts = append(efforts, value)
			}
		}
		models = append(models, domain.CodexModelOption{
			WireModel: model.Slug, DisplayName: model.DisplayName, Description: model.Description,
			ContextWindow: model.ContextWindow, MaxContextWindow: model.MaxContextWindow,
			DefaultEffort: model.DefaultReasoningLevel, ReasoningEfforts: efforts,
			ServiceTiers: domain.CodexServiceTiersFromCatalog(model.ServiceTiers, model.AdditionalSpeedTiers),
		})
	}
	sort.SliceStable(models, func(i, j int) bool {
		return models[i].DisplayName < models[j].DisplayName
	})
	if len(models) == 0 {
		return nil, fmt.Errorf("官方模型目录为空")
	}
	return models, nil
}

func (m *Manager) accountGET(
	ctx context.Context,
	client *http.Client,
	endpoint string,
	credentials accountCredentials,
	clientVersion string,
) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+credentials.AccessToken)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "codex-cli/"+clientVersion)
	accountID := strings.TrimSpace(credentials.AccountID)
	if accountID != "" {
		request.Header.Set("ChatGPT-Account-Id", accountID)
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("请求失败: %w", err)
	}
	defer response.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if readErr != nil {
		return nil, fmt.Errorf("读取响应失败: %w", readErr)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &accountHTTPError{status: response.StatusCode}
	}
	return body, nil
}

func (m *Manager) refreshCredentials(
	ctx context.Context,
	client *http.Client,
	account domain.CodexAccount,
	credentials accountCredentials, version uint64,
) (accountCredentials, error) {
	refreshed, err := m.requestRefresh(ctx, client, credentials)
	if err != nil {
		return accountCredentials{}, err
	}
	if account.AccountID != "" && refreshed.AccountID != account.AccountID {
		return accountCredentials{}, errors.New("Codex refresh identity mismatch")
	}
	normalized := mustJSON(refreshed.Raw)
	if err := m.secrets.ReplaceIfVersion(account.CredentialRef, version, string(normalized)); err != nil {
		return accountCredentials{}, fmt.Errorf("保存刷新后的 Token 失败: %w", err)
	}
	return refreshed, nil
}

// requestRefresh exchanges a refresh token without persisting the result. Import
// validation uses it to prove credentials are usable before overwriting anything.
func (m *Manager) requestRefresh(
	ctx context.Context,
	client *http.Client,
	credentials accountCredentials,
) (accountCredentials, error) {
	payload := map[string]string{
		"client_id": oauthClientID, "grant_type": "refresh_token", "refresh_token": credentials.RefreshToken,
	}
	body, _ := json.Marshal(payload)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, m.tokenURL, bytes.NewReader(body))
	if err != nil {
		return accountCredentials{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "codex-cli/"+m.currentClientVersion(ctx))
	response, err := client.Do(request)
	if err != nil {
		return accountCredentials{}, fmt.Errorf("请求失败: %w", err)
	}
	defer response.Body.Close()
	responseBody, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if readErr != nil {
		return accountCredentials{}, readErr
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		// Only OAuth error fields are read, so a failure body can never echo
		// token material into logs or API results.
		return accountCredentials{}, &accountHTTPError{
			status: response.StatusCode, message: refreshErrorMessage(responseBody),
		}
	}
	var refreshed struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
	}
	if err := json.Unmarshal(responseBody, &refreshed); err != nil || strings.TrimSpace(refreshed.AccessToken) == "" {
		return accountCredentials{}, fmt.Errorf("OAuth Token 刷新响应无效")
	}
	tokens, _ := credentials.Raw["tokens"].(map[string]any)
	if tokens == nil {
		tokens = map[string]any{}
		credentials.Raw["tokens"] = tokens
	}
	tokens["access_token"] = refreshed.AccessToken
	if refreshed.RefreshToken != "" {
		tokens["refresh_token"] = refreshed.RefreshToken
	}
	if refreshed.IDToken != "" {
		tokens["id_token"] = refreshed.IDToken
	}
	claims := jwtClaims(refreshed.IDToken)
	if len(claims) == 0 {
		claims = jwtClaims(refreshed.AccessToken)
	}
	authClaims, _ := claims["https://api.openai.com/auth"].(map[string]any)
	if accountID := stringClaim(authClaims, "chatgpt_account_id", "account_id"); accountID != "" {
		tokens["account_id"] = accountID
	}
	credentials.Raw["last_refresh"] = time.Now().UTC().Format(time.RFC3339)
	return parseAccountCredentials(mustJSON(credentials.Raw))
}

func parseAccountCredentials(data []byte) (accountCredentials, error) {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return accountCredentials{}, fmt.Errorf("解析 Codex 凭据失败")
	}
	tokens, _ := raw["tokens"].(map[string]any)
	credentials := accountCredentials{
		Raw:          raw,
		AccessToken:  stringClaim(tokens, "access_token"),
		RefreshToken: stringClaim(tokens, "refresh_token"),
		IDToken:      stringClaim(tokens, "id_token"),
		AccountID:    stringClaim(tokens, "account_id"),
	}
	if credentials.AccessToken == "" {
		return accountCredentials{}, fmt.Errorf("Codex 凭据缺少 Access Token")
	}
	if credentials.AccountID == "" {
		claims := jwtClaims(credentials.AccessToken)
		authClaims, _ := claims["https://api.openai.com/auth"].(map[string]any)
		credentials.AccountID = stringClaim(authClaims, "chatgpt_account_id", "account_id")
	}
	return credentials, nil
}

func statusCode(err error) int {
	if item, ok := err.(*accountHTTPError); ok {
		return item.status
	}
	return 0
}

// Persist only stable codes. Neither upstream text nor a transport error
// (which may include the entire URL) belongs in the account or its warnings.
func refreshReason(err error) string {
	var network net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return "timeout"
	case errors.As(err, &network), errors.Is(err, io.ErrUnexpectedEOF):
		return "network"
	case isInvalidRefreshTokenError(err):
		return "auth"
	}
	switch statusCode(err) {
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "timeout"
	case http.StatusUnauthorized:
		return "auth"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusTooManyRequests:
		return "rate_limit"
	}
	return "failed"
}

// Older rows contain raw errors. Never forward their contents to the Web.
func storedRefreshReason(value string) string {
	switch value {
	case "", "timeout", "network", "cancelled", "auth", "forbidden", "rate_limit", "failed":
		return value
	}
	lower := strings.ToLower(value)
	switch {
	case strings.Contains(lower, "timeout"), strings.Contains(lower, "timed out"), strings.Contains(lower, "deadline exceeded"), strings.Contains(lower, "did not properly respond after a period of time"):
		return "timeout"
	case strings.HasPrefix(lower, "http 401"):
		return "auth"
	case strings.HasPrefix(lower, "http 429"):
		return "rate_limit"
	case strings.HasPrefix(lower, "http 403"):
		return "forbidden"
	case strings.Contains(lower, "dial tcp"), strings.Contains(lower, "connectex"), strings.Contains(lower, "no such host"):
		return "network"
	}
	return "failed"
}

func mustJSON(value any) []byte {
	data, _ := json.Marshal(value)
	return data
}

func normalizedRateLimit(id, name string, raw *rawRateLimit) (domain.CodexRateLimit, bool) {
	if raw == nil {
		return domain.CodexRateLimit{}, false
	}
	primary, secondary := normalizedWindow(raw.PrimaryWindow), normalizedWindow(raw.SecondaryWindow)
	if primary == nil && secondary == nil {
		return domain.CodexRateLimit{}, false
	}
	return domain.CodexRateLimit{
		ID: id, Name: name, Allowed: raw.Allowed, LimitReached: raw.LimitReached,
		PrimaryWindow: primary, SecondaryWindow: secondary,
	}, true
}

func normalizedWindow(raw *rawUsageWindow) *domain.CodexUsageWindow {
	if raw == nil || raw.UsedPercent == nil {
		return nil
	}
	used := *raw.UsedPercent
	if used < 0 {
		used = 0
	}
	if used > 100 {
		used = 100
	}
	resetAt := raw.ResetAt
	if resetAt == 0 && raw.ResetAfterSeconds > 0 {
		resetAt = time.Now().Unix() + raw.ResetAfterSeconds
	}
	return &domain.CodexUsageWindow{
		UsedPercent: used, LimitWindowSeconds: raw.LimitWindowSeconds, ResetAt: resetAt,
	}
}

func valueString(value any) string {
	switch item := value.(type) {
	case string:
		return strings.TrimSpace(item)
	case float64:
		return strconv.FormatFloat(item, 'f', -1, 64)
	case json.Number:
		return item.String()
	default:
		return ""
	}
}

type rawUsageWindow struct {
	UsedPercent        *int  `json:"used_percent"`
	LimitWindowSeconds int64 `json:"limit_window_seconds"`
	ResetAfterSeconds  int64 `json:"reset_after_seconds"`
	ResetAt            int64 `json:"reset_at"`
}

type rawRateLimit struct {
	Allowed         bool            `json:"allowed"`
	LimitReached    bool            `json:"limit_reached"`
	PrimaryWindow   *rawUsageWindow `json:"primary_window"`
	SecondaryWindow *rawUsageWindow `json:"secondary_window"`
}

type usageResponse struct {
	PlanType             string        `json:"plan_type"`
	RateLimit            *rawRateLimit `json:"rate_limit"`
	CodeReviewRateLimit  *rawRateLimit `json:"code_review_rate_limit"`
	AdditionalRateLimits []struct {
		LimitName       string        `json:"limit_name"`
		MeteredFeature  string        `json:"metered_feature"`
		NormalModelSlug string        `json:"normal_model_slug"`
		RateLimit       *rawRateLimit `json:"rate_limit"`
	} `json:"additional_rate_limits"`
	Credits struct {
		HasCredits          bool `json:"has_credits"`
		Unlimited           bool `json:"unlimited"`
		OverageLimitReached bool `json:"overage_limit_reached"`
		Balance             any  `json:"balance"`
	} `json:"credits"`
	RateLimitResetCredits struct {
		AvailableCount int `json:"available_count"`
	} `json:"rate_limit_reset_credits"`
}

type modelsResponse struct {
	Models []struct {
		Slug                     string `json:"slug"`
		DisplayName              string `json:"display_name"`
		Description              string `json:"description"`
		Visibility               string `json:"visibility"`
		ContextWindow            int64  `json:"context_window"`
		MaxContextWindow         int64  `json:"max_context_window"`
		DefaultReasoningLevel    string `json:"default_reasoning_level"`
		SupportedReasoningLevels []struct {
			Effort string `json:"effort"`
		} `json:"supported_reasoning_levels"`
		ServiceTiers         *[]domain.CodexServiceTier `json:"service_tiers"`
		AdditionalSpeedTiers *[]string                  `json:"additional_speed_tiers"`
	} `json:"models"`
}

// CodexUsageAvailable reports whether a fresh usage reply says the account-wide
// Codex limit allows requests again (allowed=true and limit_reached=false).
// Only then does a refresh end the shared cooldown of the account's models.
func CodexUsageAvailable(usage *domain.CodexUsage) bool {
	if usage == nil {
		return false
	}
	found := false
	for _, limit := range usage.RateLimits {
		if limit.ID != "codex" {
			continue
		}
		if !limit.Allowed || limit.LimitReached {
			return false
		}
		found = true
	}
	return found
}

// clearModelCooldowns ends the shared cooldown of every model on the account.
// The store is optional here so test fakes need not implement it.
func (m *Manager) clearModelCooldowns(ctx context.Context, accountID string) {
	if clearer, ok := m.store.(interface {
		ClearModelCooldownsForCodexAccount(context.Context, string) (bool, error)
	}); ok {
		_, _ = clearer.ClearModelCooldownsForCodexAccount(ctx, accountID)
	}
}
