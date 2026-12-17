package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const petAccountQuotaCacheTTL = 30 * time.Minute

var (
	petEmailPattern         = regexp.MustCompile(`(?i)[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}`)
	petUserInfoPattern      = regexp.MustCompile(`[^\s/@:]+:[^\s/@]+@`)
	petUnixPathPattern      = regexp.MustCompile(`(^|[\s(\['"])(~/|\.\.?/|/[a-zA-Z0-9._-])`)
	petMultiSlashPath       = regexp.MustCompile(`[a-zA-Z0-9._-]+/[a-zA-Z0-9._-]+/[a-zA-Z0-9._-]+`)
	petWinDrivePathPattern  = regexp.MustCompile(`(?i)(^|[\s(\['"])[a-z]:[\\/]`)
	petSafeWireModelPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,119}$`)
	petSafeModelNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._ -]{0,31}$`)
)

var petSensitiveTokens = []string{
	"bearer ", "authorization", "api_key", "apikey", "api-key",
	"access_token", "refresh_token", "id_token", "client_secret",
	"private_key", "secret", "password", "passwd", "credential",
	"cookie", "set-cookie", "http_proxy", "https_proxy", "all_proxy",
	"socks_proxy", "socks5", "socks4", "proxy_url", "proxy=", "proxy_",
	"token=", "key=", "auth=",
	"sk-", "pk-", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_",
	"xoxb-", "xoxp-", "xoxa-", "aiza", "ya29.", "eyj",
}

var petSensitiveExtensions = []string{
	".json", ".pem", ".key", ".env", ".p12", ".pfx", ".crt", ".cer",
	".jks", ".sqlite", ".db", ".toml", ".yaml", ".yml", ".ini", ".conf", ".cfg", ".netrc",
}

type PetModelBrief struct {
	ID                string `json:"id"`
	DisplayName       string `json:"display_name"`
	ProviderID        string `json:"provider_id"`
	ProviderName      string `json:"provider_name,omitempty"`
	Source            string `json:"source,omitempty"`
	Backend           string `json:"backend"`
	WireModel         string `json:"wire_model"`
	WireAPI           string `json:"wire_api,omitempty"`
	ContextWindow     int64  `json:"context_window,omitempty"`
	MaxOutputTokens   int64  `json:"max_output_tokens,omitempty"`
	AutoCompactWindow int64  `json:"auto_compact_window,omitempty"`
	// ReasoningEfforts are the tiers the model declares (empty: CLI default
	// list). aha_create_task / aha_request_code_review accept these.
	ReasoningEfforts []string `json:"reasoning_efforts,omitempty"`
	// CodexAccountID is set only when manage_models is granted and an official
	// Codex catalog row is actually bound to one managed Codex account. Agy and
	// Claude rows never fabricate a 1:1 account binding.
	CodexAccountID string `json:"codex_account_id,omitempty"`
	// AccountMode is "managed" for a bound Codex row or "workspace" for an
	// explicit workspace-default row (only populated when manage_models is
	// granted). Pool-selectable rows omit it.
	AccountMode string `json:"account_mode,omitempty"`
	// AccountScope distinguishes "managed_account", "workspace_default", and
	// "account_pool_or_workspace" (only populated when manage_models is granted).
	AccountScope string `json:"account_scope,omitempty"`
	// AccountBindingStatus is populated only when manage_models is granted and
	// CodexAccountID is non-empty: "ready", "unavailable", or "removed".
	AccountBindingStatus string `json:"account_binding_status,omitempty"`
}

type PetProviderBrief struct {
	ID                   string `json:"id"`
	Name                 string `json:"name"`
	BaseURL              string `json:"base_url"`
	AnthropicBaseURL     string `json:"anthropic_base_url,omitempty"`
	AuthStyle            string `json:"auth_style,omitempty"`
	CredentialConfigured bool   `json:"credential_configured"`
}

type PetEnvGroupBrief struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	ProviderID       string   `json:"provider_id"`
	Backend          string   `json:"backend"`
	Revision         int      `json:"revision"`
	EnvNames         []string `json:"env_names,omitempty"`
	SecretNames      []string `json:"secret_names,omitempty"`
	SecretConfigured bool     `json:"secret_configured"`
}

type PetModelCatalog struct {
	Models         []PetModelBrief         `json:"models"`
	Providers      []PetProviderBrief      `json:"providers"`
	EnvGroups      []PetEnvGroupBrief      `json:"env_groups"`
	ClaudeAccounts []PetClaudeAccountBrief `json:"claude_accounts"`
	CodexAccounts  *[]PetCodexAccountBrief `json:"codex_accounts,omitempty"`
	AgyAccounts    *[]PetAgyAccountBrief   `json:"agy_accounts,omitempty"`
}

type PetAccountQuotaWindowBrief struct {
	Scope            string   `json:"scope"`
	RemainingPercent *float64 `json:"remaining_percent,omitempty"`
	RateLimited      bool     `json:"rate_limited,omitempty"`
	ResetAt          string   `json:"reset_at,omitempty"`
}

type PetAccountQuotaBrief struct {
	Status           string                       `json:"status"`
	Freshness        string                       `json:"freshness"`
	UpdatedAt        string                       `json:"updated_at,omitempty"`
	ExpiresAt        string                       `json:"expires_at,omitempty"`
	RateLimited      bool                         `json:"rate_limited,omitempty"`
	RateLimitResetAt string                       `json:"rate_limit_reset_at,omitempty"`
	Windows          []PetAccountQuotaWindowBrief `json:"windows,omitempty"`
}

type PetClaudeAccountBrief struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// EmailHint is a masked address ("al***ce@example.com"), present only with
	// manage_models and only when Label does not already show it. It lets the
	// Owner's words be matched to an account; it is never the address itself.
	EmailHint         string                `json:"email_hint,omitempty"`
	Status            string                `json:"status"`
	Ready             *bool                 `json:"ready,omitempty"`
	UnavailableReason string                `json:"unavailable_reason,omitempty"`
	Quota             *PetAccountQuotaBrief `json:"quota,omitempty"`
}

type PetCodexAccountBrief struct {
	ID                  string                `json:"id"`
	Label               string                `json:"label"`
	EmailHint           string                `json:"email_hint,omitempty"`
	Status              string                `json:"status"`
	Ready               bool                  `json:"ready"`
	UnavailableReason   string                `json:"unavailable_reason,omitempty"`
	AvailableWireModels []string              `json:"available_wire_models,omitempty"`
	Quota               *PetAccountQuotaBrief `json:"quota,omitempty"`
}

type PetAgyAccountBrief struct {
	ID                string                `json:"id"`
	Label             string                `json:"label"`
	EmailHint         string                `json:"email_hint,omitempty"`
	Status            string                `json:"status"`
	Ready             bool                  `json:"ready"`
	UnavailableReason string                `json:"unavailable_reason,omitempty"`
	Quota             *PetAccountQuotaBrief `json:"quota,omitempty"`
}

// PetModelCatalog is a read-only, redacted view of AHA model configuration.
// view_tasks keeps the legacy catalog and legacy Claude account fields without
// reading or disclosing Codex/Agy pools, bindings, or quota summaries; those
// extended read-only projections require both view_tasks and manage_models.
// Environment values, credential references, emails, URLs with credentials,
// proxy details, local paths and raw upstream errors are never returned, and no
// remote/local refresh is triggered. With manage_models an account may carry a
// masked address (petSafeEmailHint) so the Owner can refer to it by email.
func (s *Service) PetModelCatalog(ctx context.Context) (PetModelCatalog, error) {
	assistant, err := s.petAssistant(ctx)
	if err != nil {
		return PetModelCatalog{}, err
	}
	if !assistant.PetAllowViewTasks {
		return PetModelCatalog{}, fmt.Errorf("owner 未开启查看 AHA 信息权限")
	}
	includeManagedDetails := assistant.PetAllowManageModels

	models, err := s.store.ListModels(ctx)
	if err != nil {
		return PetModelCatalog{}, err
	}
	providers, err := s.store.ListProviders(ctx)
	if err != nil {
		return PetModelCatalog{}, err
	}
	groups, err := s.store.ListEnvGroups(ctx)
	if err != nil {
		return PetModelCatalog{}, err
	}
	providerNames := make(map[string]string, len(providers))
	for _, provider := range providers {
		providerNames[provider.ID] = provider.Name
	}
	now := s.now().UTC()
	catalog := PetModelCatalog{
		Models:         make([]PetModelBrief, 0, len(models)),
		Providers:      make([]PetProviderBrief, 0, len(providers)),
		EnvGroups:      make([]PetEnvGroupBrief, 0, len(groups)),
		ClaudeAccounts: []PetClaudeAccountBrief{},
	}
	if s.claudeAccounts != nil {
		accounts, err := s.claudeAccounts.List(ctx)
		if err != nil {
			return PetModelCatalog{}, err
		}
		for _, account := range accounts {
			if account.DeletionPending || strings.EqualFold(strings.TrimSpace(account.Status), domain.ClaudeAccountDeleted) {
				continue
			}
			catalog.ClaudeAccounts = append(catalog.ClaudeAccounts, projectPetClaudeAccount(account, includeManagedDetails, now))
		}
	}

	type codexAccountQual struct {
		ready           bool
		hasModels       bool
		modelsRefreshed bool
		wireModels      map[string]bool
	}
	var codexQualByID map[string]codexAccountQual
	if includeManagedDetails {
		codexAccounts, err := s.store.ListCodexAccounts(ctx)
		if err != nil {
			return PetModelCatalog{}, err
		}
		codexList := make([]PetCodexAccountBrief, 0, len(codexAccounts))
		codexQualByID = make(map[string]codexAccountQual, len(codexAccounts))
		for _, account := range codexAccounts {
			if strings.EqualFold(strings.TrimSpace(account.Status), "deleted") {
				continue
			}
			brief := projectPetCodexAccount(account, now)
			wires := make(map[string]bool, len(account.AvailableModels))
			for _, opt := range account.AvailableModels {
				if w := strings.TrimSpace(opt.WireModel); w != "" {
					wires[w] = true
				}
			}
			codexQualByID[brief.ID] = codexAccountQual{
				ready:           brief.Ready,
				hasModels:       len(wires) > 0,
				modelsRefreshed: !account.ModelsUpdatedAt.IsZero(),
				wireModels:      wires,
			}
			codexList = append(codexList, brief)
		}
		catalog.CodexAccounts = &codexList

		var agyAccounts []domain.AgyAccount
		agyRuntimeAvailable := s.agyAccounts != nil
		if s.agyAccounts != nil {
			agyAccounts, err = s.agyAccounts.List(ctx)
			if err != nil {
				return PetModelCatalog{}, err
			}
		} else {
			agyAccounts, err = s.store.ListAgyAccounts(ctx)
			if err != nil {
				return PetModelCatalog{}, err
			}
		}
		agyList := make([]PetAgyAccountBrief, 0, len(agyAccounts))
		for _, account := range agyAccounts {
			if account.DeletionPending || strings.EqualFold(strings.TrimSpace(account.Status), domain.AgyAccountDeleted) {
				continue
			}
			cachedUsage := s.cachedAgyUsageForAccount(ctx, account.Email)
			agyList = append(agyList, projectPetAgyAccount(account, agyRuntimeAvailable, cachedUsage, now))
		}
		catalog.AgyAccounts = &agyList
	}

	for _, model := range models {
		source := strings.TrimSpace(model.Source)
		if source == "" {
			source = domain.ModelSourceProvider
		}
		brief := PetModelBrief{
			ID: model.ID, DisplayName: model.DisplayName, ProviderID: model.ProviderID,
			ProviderName: providerNames[model.ProviderID], Source: source, Backend: model.Backend,
			WireModel: model.WireModel, WireAPI: model.WireAPI,
			ContextWindow: model.ContextWindow, MaxOutputTokens: model.MaxOutputTokens,
			AutoCompactWindow: model.AutoCompactWindow,
			ReasoningEfforts: s.declaredReasoningEfforts(ctx, runtimeSelectionInput{
				WorkspaceID: assistant.PetWorkspaceID, ModelSource: source, ModelID: model.ID,
				WireModel: model.WireModel, CodexAccountID: model.CodexAccountID,
			}),
		}
		if includeManagedDetails {
			switch source {
			case domain.ModelSourceOfficial:
				codexID := strings.TrimSpace(model.CodexAccountID)
				if codexID != "" {
					brief.CodexAccountID = codexID
					brief.AccountMode = domain.AccountModeManaged
					brief.AccountScope = "managed_account"
					qual, exists := codexQualByID[codexID]
					switch {
					case !exists:
						brief.AccountBindingStatus = "removed"
					case !qual.ready:
						brief.AccountBindingStatus = "unavailable"
					case qual.wireModels[strings.TrimSpace(model.WireModel)]:
						brief.AccountBindingStatus = "ready"
					case qual.hasModels || qual.modelsRefreshed:
						brief.AccountBindingStatus = "unavailable"
					default:
						brief.AccountBindingStatus = "unknown"
					}
				} else if isWorkspaceCodexModelRow(model) {
					brief.AccountMode = domain.AccountModeWorkspace
					brief.AccountScope = "workspace_default"
				} else {
					brief.AccountScope = "account_pool_or_workspace"
				}
			case domain.ModelSourceAgyNative, domain.ModelSourceClaudeNative:
				brief.AccountScope = "account_pool_or_workspace"
			}
		}
		catalog.Models = append(catalog.Models, brief)
	}
	for _, provider := range providers {
		catalog.Providers = append(catalog.Providers, PetProviderBrief{
			ID: provider.ID, Name: provider.Name, BaseURL: provider.BaseURL,
			AnthropicBaseURL: provider.AnthropicBaseURL, AuthStyle: provider.AuthStyle,
			CredentialConfigured: provider.CredentialConfigured,
		})
	}
	for _, group := range groups {
		envNames := make([]string, 0, len(group.Environment))
		for name := range group.Environment {
			envNames = append(envNames, name)
		}
		sort.Strings(envNames)
		catalog.EnvGroups = append(catalog.EnvGroups, PetEnvGroupBrief{
			ID: group.ID, Name: group.Name, ProviderID: group.ProviderID,
			Backend: group.Backend, Revision: group.Revision,
			EnvNames: envNames, SecretNames: group.SecretNames,
			SecretConfigured: group.SecretConfigured,
		})
	}
	return catalog, nil
}

func isWorkspaceCodexModelID(id string) bool {
	const prefix = "model_codex_workspace_"
	if !strings.HasPrefix(id, prefix) {
		return false
	}
	suffix := id[len(prefix):]
	if len(suffix) != 16 {
		return false
	}
	for i := 0; i < len(suffix); i++ {
		c := suffix[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isWorkspaceCodexModelRow(model domain.Model) bool {
	if strings.TrimSpace(model.Source) != domain.ModelSourceOfficial ||
		strings.TrimSpace(model.CodexAccountID) != "" ||
		strings.TrimSpace(model.Backend) != "codex" ||
		strings.TrimSpace(model.ProviderID) != domain.OfficialCodexProviderID {
		return false
	}
	wire := strings.TrimSpace(model.WireModel)
	if wire == domain.CodexDefaultWireModel && model.ID == domain.OfficialCodexModelID("", domain.CodexDefaultWireModel) {
		return true
	}
	return wire != "" && isWorkspaceCodexModelID(model.ID)
}

func (s *Service) cachedAgyUsageForAccount(ctx context.Context, email string) *domain.AgyUsage {
	trimmed := strings.TrimSpace(email)
	if trimmed == "" {
		return nil
	}
	cached, err := s.store.AgyLocalUsage(ctx, trimmed)
	if errors.Is(err, sql.ErrNoRows) {
		lowered := strings.ToLower(trimmed)
		if lowered != trimmed {
			cached, err = s.store.AgyLocalUsage(ctx, lowered)
		}
	}
	if err != nil {
		return nil
	}
	usage := cached.Usage
	return &usage
}

func projectPetCodexAccount(account domain.CodexAccount, now time.Time) PetCodexAccountBrief {
	rawStatus := strings.ToLower(strings.TrimSpace(account.Status))
	ready := false
	status := "unavailable"
	reason := ""
	switch {
	case !account.CredentialConfigured:
		reason = "credential_missing"
	case rawStatus == "ready":
		ready = true
		status = "ready"
	default:
		reason = petSafeStatusCode(rawStatus)
	}
	wireSet := make(map[string]struct{}, len(account.AvailableModels))
	wireModels := make([]string, 0, len(account.AvailableModels))
	for _, option := range account.AvailableModels {
		wire, ok := petSafeCodexWireModel(option.WireModel)
		if !ok {
			continue
		}
		if _, seen := wireSet[wire]; seen {
			continue
		}
		wireSet[wire] = struct{}{}
		wireModels = append(wireModels, wire)
	}
	sort.Strings(wireModels)
	label, emailHint := petAccountLabelAndHint(account.Label, account.Email, account.ID)
	return PetCodexAccountBrief{
		ID:                  account.ID,
		Label:               label,
		EmailHint:           emailHint,
		Status:              status,
		Ready:               ready,
		UnavailableReason:   reason,
		AvailableWireModels: wireModels,
		Quota:               projectCodexQuota(account.Usage, account.UsageUpdatedAt, now),
	}
}

func projectPetAgyAccount(account domain.AgyAccount, runtimeAvailable bool, cachedUsage *domain.AgyUsage, now time.Time) PetAgyAccountBrief {
	rawStatus := strings.ToLower(strings.TrimSpace(account.Status))
	ready := false
	status := "unavailable"
	reason := ""
	switch {
	case !runtimeAvailable:
		reason = "runtime_unavailable"
	case !account.CredentialConfigured:
		reason = "credential_missing"
	case rawStatus == domain.AgyAccountActive:
		ready = true
		status = "ready"
	default:
		reason = petSafeStatusCode(rawStatus)
	}
	label, emailHint := petAccountLabelAndHint(account.Label, account.Email, account.ID)
	return PetAgyAccountBrief{
		ID:                account.ID,
		Label:             label,
		EmailHint:         emailHint,
		Status:            status,
		Ready:             ready,
		UnavailableReason: reason,
		Quota:             projectAgyQuota(cachedUsage, now),
	}
}

func projectPetClaudeAccount(account domain.ClaudeAccount, includeDetails bool, now time.Time) PetClaudeAccountBrief {
	status := petSafeClaudeStatus(account.Status, account.CredentialConfigured)
	brief := PetClaudeAccountBrief{
		ID:     account.ID,
		Label:  petSafeAccountLabel(account.Label, account.ID),
		Status: status,
	}
	if !includeDetails {
		return brief
	}
	brief.Label, brief.EmailHint = petAccountLabelAndHint(account.Label, account.Email, account.ID)
	ready := status == "ready"
	brief.Ready = &ready
	if !ready {
		if !account.CredentialConfigured {
			brief.UnavailableReason = "credential_missing"
		} else {
			brief.UnavailableReason = petSafeStatusCode(account.Status)
		}
	}
	brief.Quota = projectClaudeQuota(account.Usage, account.UsageUpdatedAt, now)
	return brief
}

func petSafeClaudeStatus(raw string, credentialConfigured bool) string {
	if !credentialConfigured {
		return "unavailable"
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ready":
		return "ready"
	case "invalid":
		return "invalid"
	case "disabled":
		return "disabled"
	case "expired":
		return "expired"
	default:
		return "unavailable"
	}
}

func petFallbackAccountLabel(id string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(id) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
			if b.Len() >= 64 {
				break
			}
		}
	}
	if b.Len() == 0 {
		return "account"
	}
	return "account:" + b.String()
}

func petHasURLOrPath(raw string) bool {
	if strings.Contains(raw, "://") || strings.Contains(raw, `\`) {
		return true
	}
	if petUserInfoPattern.MatchString(raw) || petUnixPathPattern.MatchString(raw) ||
		petMultiSlashPath.MatchString(raw) || petWinDrivePathPattern.MatchString(raw) {
		return true
	}
	return false
}

func petHasSensitiveTokenOrExt(raw string) bool {
	lower := strings.ToLower(raw)
	for _, token := range petSensitiveTokens {
		if strings.Contains(lower, token) {
			return true
		}
	}
	for _, ext := range petSensitiveExtensions {
		if strings.Contains(lower, ext) {
			return true
		}
	}
	return false
}

func petSafeAccountLabel(label, id string) string {
	cleaned := strings.TrimSpace(label)
	cleaned = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, cleaned)
	if cleaned == "" || utf8.RuneCountInString(cleaned) > 80 || petHasURLOrPath(cleaned) {
		return petFallbackAccountLabel(id)
	}
	cleaned = petEmailPattern.ReplaceAllString(cleaned, "")
	for _, emptyWrap := range []string{"()", "[]", "（）", "<>"} {
		cleaned = strings.ReplaceAll(cleaned, emptyWrap, "")
	}
	cleaned = strings.TrimSpace(strings.Join(strings.Fields(cleaned), " "))
	if cleaned == "" || strings.ContainsAny(cleaned, "@=\\{}") || petHasURLOrPath(cleaned) || petHasSensitiveTokenOrExt(cleaned) {
		return petFallbackAccountLabel(id)
	}
	return cleaned
}

// petSafeEmailHint masks an account address so the Owner can say "the
// alice@example.com account" and the reader can tell which ID that is, while
// the address itself stays out of model context: at most the first two and
// last two characters of the local part survive, the rest becomes a fixed
// "***" that does not reveal its length. Anything that is not exactly one
// plain address yields no hint.
func petSafeEmailHint(raw string) string {
	email := strings.TrimSpace(raw)
	if email == "" || len(email) > 254 || petEmailPattern.FindString(email) != email {
		return ""
	}
	at := strings.LastIndex(email, "@")
	local, domain := []rune(email[:at]), strings.ToLower(email[at+1:])
	keep := 0
	switch {
	case len(local) >= 6:
		keep = 2
	case len(local) >= 3:
		keep = 1
	}
	hint := string(local[:keep]) + "***" + string(local[len(local)-keep:]) + "@" + domain
	if petHasSensitiveTokenOrExt(hint) || strings.ContainsAny(hint, "=\\{}/:") {
		return ""
	}
	return hint
}

// petAccountLabelAndHint is the manage_models projection of an account's
// display identity. The label keeps petSafeAccountLabel's rules. When the
// label is nothing but an address — the default for accounts added by login —
// the masked address replaces the opaque "account:<id>" fallback, so the list
// is tellable apart. A named account carries the masked address separately.
func petAccountLabelAndHint(label, email, id string) (string, string) {
	safe := petSafeAccountLabel(label, id)
	hint := petSafeEmailHint(email)
	if safe != petFallbackAccountLabel(id) {
		return safe, hint
	}
	if own := petSafeEmailHint(label); own != "" {
		// The label is exactly one address and nothing else.
		if hint == own {
			hint = ""
		}
		return own, hint
	}
	return safe, hint
}

func petSafeCodexWireModel(raw string) (string, bool) {
	wire := strings.TrimSpace(raw)
	if wire == "" || !petSafeWireModelPattern.MatchString(wire) {
		return "", false
	}
	if petHasURLOrPath(wire) || petHasSensitiveTokenOrExt(wire) {
		return "", false
	}
	return wire, true
}

func petSafeStatusCode(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "disabled":
		return "disabled"
	case "invalid":
		return "invalid"
	case "expired":
		return "expired"
	case "credential_missing":
		return "credential_missing"
	case "runtime_unavailable":
		return "runtime_unavailable"
	default:
		return "unavailable"
	}
}

func petSafeQuotaScope(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	b.Grow(len(raw))
	lastSep := false
	for _, r := range raw {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastSep = false
		case r == '_' || r == '-' || r == ':':
			if b.Len() > 0 && !lastSep {
				b.WriteRune(r)
				lastSep = true
			}
		default:
			if b.Len() > 0 && !lastSep {
				b.WriteByte('_')
				lastSep = true
			}
		}
		if b.Len() >= 48 {
			break
		}
	}
	out := strings.Trim(b.String(), "_-:")
	if out == "" {
		return "window"
	}
	return out
}

func roundPercent(value float64) float64 {
	if value < 0 {
		value = 0
	}
	if value > 100 {
		value = 100
	}
	return math.Round(value*10) / 10
}

func checkQuotaFreshness(updatedAt, now time.Time) (fresh bool, brief *PetAccountQuotaBrief) {
	if updatedAt.IsZero() || updatedAt.After(now.Add(5*time.Minute)) {
		return false, &PetAccountQuotaBrief{Status: "unknown", Freshness: "missing"}
	}
	updatedUTC := updatedAt.UTC()
	expiresUTC := updatedUTC.Add(petAccountQuotaCacheTTL)
	if now.Sub(updatedUTC) > petAccountQuotaCacheTTL {
		return false, &PetAccountQuotaBrief{
			Status:    "unknown",
			Freshness: "expired",
			UpdatedAt: updatedUTC.Format(time.RFC3339),
			ExpiresAt: expiresUTC.Format(time.RFC3339),
		}
	}
	return true, &PetAccountQuotaBrief{
		Freshness: "fresh",
		UpdatedAt: updatedUTC.Format(time.RFC3339),
		ExpiresAt: expiresUTC.Format(time.RFC3339),
	}
}

func finalizeQuotaBrief(base *PetAccountQuotaBrief, windows []PetAccountQuotaWindowBrief, rateLimited bool, latestReset time.Time, staleReset, staleRateLimited bool) *PetAccountQuotaBrief {
	if staleRateLimited || (len(windows) == 0 && staleReset) {
		return &PetAccountQuotaBrief{
			Status:    "unknown",
			Freshness: "expired",
			UpdatedAt: base.UpdatedAt,
			ExpiresAt: base.ExpiresAt,
		}
	}
	if len(windows) == 0 && !rateLimited {
		return &PetAccountQuotaBrief{
			Status:    "unknown",
			Freshness: "missing",
			UpdatedAt: base.UpdatedAt,
		}
	}
	base.Windows = windows
	base.RateLimited = rateLimited
	if rateLimited {
		base.Status = "rate_limited"
		if !latestReset.IsZero() {
			base.RateLimitResetAt = latestReset.UTC().Format(time.RFC3339)
		}
	} else {
		base.Status = "available"
	}
	return base
}

func projectCodexQuota(usage *domain.CodexUsage, updatedAt, now time.Time) *PetAccountQuotaBrief {
	if usage == nil {
		return &PetAccountQuotaBrief{Status: "unknown", Freshness: "missing"}
	}
	fresh, base := checkQuotaFreshness(updatedAt, now)
	if !fresh {
		return base
	}
	windows := make([]PetAccountQuotaWindowBrief, 0, len(usage.RateLimits)*2)
	additionalIndex := 0

	seenPrimaryCodex := false
	primaryValidWindows := 0
	primaryStaleReset := false
	primaryStaleBlocked := false
	primaryRateLimited := false
	primaryResetUnknown := false
	var primaryReset time.Time

	for _, limit := range usage.RateLimits {
		var prefix string
		isPrimaryCodex := false
		switch strings.ToLower(strings.TrimSpace(limit.ID)) {
		case "codex":
			prefix = "codex"
			isPrimaryCodex = true
			seenPrimaryCodex = true
		case "code_review":
			prefix = "code_review"
		default:
			additionalIndex++
			prefix = fmt.Sprintf("additional_%d", additionalIndex)
		}

		limitHit := limit.LimitReached || !limit.Allowed
		limitValidWindows := 0
		limitStaleReset := false
		limitExhaustedActive := false
		limitExhaustedExpired := false
		limitExhaustedMissingReset := false
		var limitBlockedLatestReset time.Time

		inspectWindow := func(scope string, win *domain.CodexUsageWindow) {
			if win == nil {
				return
			}
			exhausted := win.UsedPercent >= 100
			var resetTime time.Time
			if win.ResetAt > 0 {
				resetTime = time.Unix(win.ResetAt, 0).UTC()
				if !resetTime.After(now) {
					limitStaleReset = true
					if exhausted {
						limitExhaustedExpired = true
					}
					return
				}
			}
			rem := roundPercent(100 - float64(win.UsedPercent))
			limited := rem <= 0
			entry := PetAccountQuotaWindowBrief{
				Scope:            scope,
				RemainingPercent: &rem,
				RateLimited:      limited,
			}
			if !resetTime.IsZero() {
				entry.ResetAt = resetTime.Format(time.RFC3339)
			}
			windows = append(windows, entry)
			limitValidWindows++
			if limited {
				limitExhaustedActive = true
				if resetTime.IsZero() {
					limitExhaustedMissingReset = true
				} else if resetTime.After(limitBlockedLatestReset) {
					limitBlockedLatestReset = resetTime
				}
			}
		}

		inspectWindow(prefix+":primary", limit.PrimaryWindow)
		inspectWindow(prefix+":secondary", limit.SecondaryWindow)

		if limit.PrimaryWindow == nil && limit.SecondaryWindow == nil && limitHit {
			windows = append(windows, PetAccountQuotaWindowBrief{
				Scope:       prefix,
				RateLimited: true,
			})
			if isPrimaryCodex {
				primaryRateLimited = true
				primaryResetUnknown = true
			}
			continue
		}

		if !isPrimaryCodex {
			continue
		}

		primaryValidWindows += limitValidWindows
		if limitStaleReset {
			primaryStaleReset = true
		}
		switch {
		case limitExhaustedExpired:
			primaryStaleBlocked = true
		case limitExhaustedActive:
			primaryRateLimited = true
			if limitExhaustedMissingReset {
				primaryResetUnknown = true
			} else if limitBlockedLatestReset.After(primaryReset) {
				primaryReset = limitBlockedLatestReset
			}
		case limitHit:
			if limitValidWindows == 0 && limitStaleReset {
				primaryStaleBlocked = true
			} else {
				primaryRateLimited = true
				primaryResetUnknown = true
			}
		}
	}

	if !seenPrimaryCodex {
		result := &PetAccountQuotaBrief{
			Status:    "unknown",
			Freshness: base.Freshness,
			UpdatedAt: base.UpdatedAt,
			ExpiresAt: base.ExpiresAt,
			Windows:   windows,
		}
		if len(windows) == 0 {
			result.Freshness = "missing"
		}
		return result
	}
	if primaryStaleBlocked || (primaryValidWindows == 0 && primaryStaleReset) {
		return &PetAccountQuotaBrief{
			Status:    "unknown",
			Freshness: "expired",
			UpdatedAt: base.UpdatedAt,
			ExpiresAt: base.ExpiresAt,
		}
	}
	if primaryRateLimited {
		base.Status = "rate_limited"
		base.RateLimited = true
		base.Windows = windows
		if !primaryResetUnknown && !primaryReset.IsZero() {
			base.RateLimitResetAt = primaryReset.UTC().Format(time.RFC3339)
		}
		return base
	}
	if primaryValidWindows == 0 {
		return &PetAccountQuotaBrief{
			Status:    "unknown",
			Freshness: "missing",
			UpdatedAt: base.UpdatedAt,
		}
	}
	base.Status = "available"
	base.Windows = windows
	return base
}

func projectAgyQuota(usage *domain.AgyUsage, now time.Time) *PetAccountQuotaBrief {
	if usage == nil {
		return &PetAccountQuotaBrief{Status: "unknown", Freshness: "missing"}
	}
	fresh, base := checkQuotaFreshness(usage.CheckedAt, now)
	if !fresh {
		return base
	}
	windows := make([]PetAccountQuotaWindowBrief, 0, len(usage.Groups)*2)
	rateLimited := false
	var latestReset time.Time
	staleReset := false
	staleRateLimited := false

	appendWindow := func(scope string, win *domain.AgyUsageWindow) {
		if win == nil {
			return
		}
		if win.RemainingFraction == nil && !win.Disabled {
			return
		}
		var resetTime time.Time
		if win.ResetTime != nil && !win.ResetTime.IsZero() {
			resetTime = win.ResetTime.UTC()
			if !resetTime.After(now) {
				staleReset = true
				if win.Disabled || (win.RemainingFraction != nil && *win.RemainingFraction <= 0) {
					staleRateLimited = true
				}
				return
			}
		}
		var remPtr *float64
		limited := win.Disabled
		if win.RemainingFraction != nil {
			rem := roundPercent(*win.RemainingFraction * 100)
			remPtr = &rem
			if rem <= 0 {
				limited = true
			}
		}
		entry := PetAccountQuotaWindowBrief{
			Scope:            scope,
			RemainingPercent: remPtr,
			RateLimited:      limited,
		}
		if !resetTime.IsZero() {
			entry.ResetAt = resetTime.Format(time.RFC3339)
		}
		if limited {
			rateLimited = true
			if resetTime.After(latestReset) {
				latestReset = resetTime
			}
		}
		windows = append(windows, entry)
	}

	for _, group := range usage.Groups {
		var groupKey string
		switch strings.TrimSpace(group.Name) {
		case "Gemini Models":
			groupKey = "gemini"
		case "Claude and GPT models":
			groupKey = "third_party"
		default:
			continue
		}
		appendWindow(groupKey+":5h", group.FiveH)
		appendWindow(groupKey+":weekly", group.Weekly)
	}
	return finalizeQuotaBrief(base, windows, rateLimited, latestReset, staleReset, staleRateLimited)
}

func projectClaudeQuota(usage *domain.ClaudeAccountUsage, updatedAtRaw string, now time.Time) *PetAccountQuotaBrief {
	if usage == nil || usage.IsEmpty() {
		return &PetAccountQuotaBrief{Status: "unknown", Freshness: "missing"}
	}
	updatedAt, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(updatedAtRaw))
	if err != nil {
		updatedAt, err = time.Parse(time.RFC3339, strings.TrimSpace(updatedAtRaw))
		if err != nil {
			return &PetAccountQuotaBrief{Status: "unknown", Freshness: "missing"}
		}
	}
	fresh, base := checkQuotaFreshness(updatedAt, now)
	if !fresh {
		return base
	}
	windows := make([]PetAccountQuotaWindowBrief, 0, 4+len(usage.ModelLimits))
	rateLimited := false
	var latestReset time.Time
	staleReset := false
	staleRateLimited := false

	appendWindow := func(scope string, remaining float64, resetsAt string) {
		var resetTime time.Time
		if raw := strings.TrimSpace(resetsAt); raw != "" {
			if parsed, parseErr := time.Parse(time.RFC3339Nano, raw); parseErr == nil {
				resetTime = parsed.UTC()
			} else if parsed, parseErr := time.Parse(time.RFC3339, raw); parseErr == nil {
				resetTime = parsed.UTC()
			}
			if !resetTime.IsZero() && !resetTime.After(now) {
				staleReset = true
				if remaining <= 0 {
					staleRateLimited = true
				}
				return
			}
		}
		rem := roundPercent(remaining)
		limited := rem <= 0
		entry := PetAccountQuotaWindowBrief{
			Scope:            scope,
			RemainingPercent: &rem,
			RateLimited:      limited,
		}
		if !resetTime.IsZero() {
			entry.ResetAt = resetTime.Format(time.RFC3339)
		}
		if limited {
			rateLimited = true
			if resetTime.After(latestReset) {
				latestReset = resetTime
			}
		}
		windows = append(windows, entry)
	}

	if usage.FiveHour != nil {
		appendWindow("5h", usage.FiveHour.RemainingPercent, usage.FiveHour.ResetsAt)
	}
	if usage.SevenDay != nil {
		appendWindow("7d", usage.SevenDay.RemainingPercent, usage.SevenDay.ResetsAt)
	}
	if usage.SevenDayOpus != nil {
		appendWindow("7d_opus", usage.SevenDayOpus.RemainingPercent, usage.SevenDayOpus.ResetsAt)
	}
	if usage.SevenDaySonnet != nil {
		appendWindow("7d_sonnet", usage.SevenDaySonnet.RemainingPercent, usage.SevenDaySonnet.ResetsAt)
	}
	if usage.ExtraUsage != nil {
		appendWindow("extra", usage.ExtraUsage.RemainingPercent, usage.ExtraUsage.ResetsAt)
	}
	for index, scoped := range usage.ModelLimits {
		name := strings.TrimSpace(scoped.DisplayName)
		scope := fmt.Sprintf("model_%d", index+1)
		if name != "" && petSafeModelNamePattern.MatchString(name) && !petHasURLOrPath(name) && !petHasSensitiveTokenOrExt(name) && !petEmailPattern.MatchString(name) {
			scope = petSafeQuotaScope("model:" + name)
		}
		appendWindow(scope, scoped.RemainingPercent, scoped.ResetsAt)
	}
	return finalizeQuotaBrief(base, windows, rateLimited, latestReset, staleReset, staleRateLimited)
}
