package domain

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	OfficialCodexProviderID  = "official-codex"
	OfficialClaudeProviderID = "official-claude"
	OfficialCodexEnvGroupID  = "env_codex_official"
	ClaudeNativeEnvGroupID   = "env_claude_native"
	ModelSourceProvider      = "provider"
	ModelSourceOfficial      = "official"
	ModelSourceClaudeNative  = "claude_native"
	AgyNativeProviderID      = "native-agy"
	AgyNativeEnvGroupID      = "env_agy_native"
	ModelSourceAgyNative     = "agy_native"
	AccountModeWorkspace     = "workspace"
	AccountModeManaged       = "managed"
	CodexDefaultWireModel    = "default"
)

// OfficialCodexModelID is the stable catalog identity for one account/model
// pair. The account is part of the identity because two Codex accounts may offer
// the same wire model with different health, quota and credentials.
func OfficialCodexModelID(accountID, wireModel string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(accountID) + "\x00" + strings.TrimSpace(wireModel)))
	return fmt.Sprintf("model_codex_official_%x", digest[:8])
}

// WorkspaceCodexModelID keeps a detected model's metadata scoped to its host.
func WorkspaceCodexModelID(workspaceID, wireModel string) string {
	digest := sha256.Sum256([]byte(workspaceID + "\x00" + wireModel))
	return fmt.Sprintf("model_codex_workspace_%x", digest[:8])
}

// ClaudeNativeModelID is the stable catalog identity for one Claude native
// wire model. Native models have no account association: the login belongs to
// the Workspace host.
func ClaudeNativeModelID(wireModel string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(wireModel)))
	return fmt.Sprintf("model_claude_native_%x", digest[:8])
}

// AgyNativeModelID identifies an ACP model selection independent of the
// workspace login that will make the selection.
func AgyNativeModelID(wireModel string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(wireModel)))
	return fmt.Sprintf("model_agy_native_%x", digest[:8])
}

// NormalizeModelSource maps request-facing aliases to the canonical runtime
// source. An empty value stays empty so callers can tell "not asked" from an
// explicit choice; ok is false for an unknown value.
func NormalizeModelSource(value string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "":
		return "", true
	case "provider", "env":
		return ModelSourceProvider, true
	case "official", "codex_official":
		return ModelSourceOfficial, true
	case "claude_native":
		return ModelSourceClaudeNative, true
	case "agy_native":
		return ModelSourceAgyNative, true
	default:
		return "", false
	}
}

// RuntimeModelSource identifies the source a stored snapshot belongs to. A
// snapshot does not store the source itself; its env group and Codex account
// association are unambiguous.
func RuntimeModelSource(envGroupID, codexAccountID string) string {
	switch {
	case envGroupID == ClaudeNativeEnvGroupID:
		return ModelSourceClaudeNative
	case envGroupID == AgyNativeEnvGroupID:
		return ModelSourceAgyNative
	case strings.TrimSpace(codexAccountID) != "":
		return ModelSourceOfficial
	default:
		return ModelSourceProvider
	}
}

// LegacyRuntimeAccountMode interprets snapshots written before account mode
// was stored. An empty Codex account never implied a host login.
func LegacyRuntimeAccountMode(envGroupID, codexAccountID, agyAccountID, claudeAccountID string) string {
	if codexAccountID != "" || (envGroupID == AgyNativeEnvGroupID && agyAccountID != "") ||
		(envGroupID == ClaudeNativeEnvGroupID && claudeAccountID != "") {
		return AccountModeManaged
	}
	if envGroupID == ClaudeNativeEnvGroupID || envGroupID == AgyNativeEnvGroupID {
		return AccountModeWorkspace
	}
	return ""
}

type Owner struct {
	ID           string    `json:"id"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"-"`
	CreatedAt    time.Time `json:"created_at"`
	LastLoginAt  time.Time `json:"last_login_at,omitempty"`
}

// Network access scopes. AHA2 binds every interface by default, so this setting
// is what decides which callers the HTTP layer will answer.
const (
	// AccessScopeLocal answers only this machine. Use it when nothing else needs
	// to reach AHA2.
	AccessScopeLocal = "local"
	// AccessScopeLAN answers this machine and private network addresses. It is the
	// default because AHA2 binds 0.0.0.0 out of the box and the Agent API supports
	// non-loopback access, so a LAN client may already depend on it.
	AccessScopeLAN = "lan"
)

func NormalizeAccessScope(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case AccessScopeLocal:
		return AccessScopeLocal
	default:
		return AccessScopeLAN
	}
}

// NetworkSettings holds what the operator chose for the listener. An empty
// ListenAddress means the launch default stands; it is an override, not a value
// with its own default, so an untouched install keeps exactly what it was
// installed with.
type NetworkSettings struct {
	ListenAddress string    `json:"listen_address"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
}

type SecuritySettings struct {
	WorkspaceTerminalLAN            bool      `json:"workspace_terminal_lan"`
	WorkspaceTerminalExternalOrigin string    `json:"workspace_terminal_external_origin"`
	ValidateOrigin                  bool      `json:"validate_origin"`
	AccessScope                     string    `json:"access_scope"`
	StartupOverride                 bool      `json:"startup_override,omitempty"`
	UpdatedAt                       time.Time `json:"updated_at,omitempty"`
}

// AgentAPISettings holds the one Agent API value a human may still set by hand.
//
// URL is a troubleshooting override, not the normal configuration: AHA selects
// the connection path itself (native loopback, SSH stdio, SSH reverse tunnel,
// WSL localhost) and only falls back to this value when every automatic path
// fails. The address is held to the same boundary as every automatic candidate
// — https:// or loopback http:// — so the override cannot reintroduce plaintext
// LAN traffic.
type AgentAPISettings struct {
	URL           string    `json:"url"`
	StartupURL    string    `json:"startup_url,omitempty"`
	EffectiveURL  string    `json:"effective_url"`
	MigrationNote string    `json:"migration_note,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
}

const (
	DefaultBackendIdleTimeoutSeconds = 10 * 60
	DefaultBackendTurnTimeoutSeconds = 10 * 60 * 60
	DefaultTaskStreamIdleTimeoutMS   = 120000
	DefaultTaskStreamMaxRetries      = 2
)

type BackendSettings struct {
	IdleTimeoutSeconds int       `json:"idle_timeout_seconds"`
	TurnTimeoutSeconds int       `json:"turn_timeout_seconds"`
	UpdatedAt          time.Time `json:"updated_at,omitempty"`
}

// GeneralSettings holds the owner-wide preferences on the Advanced settings
// page. UIScale and FontScale are desktop Web preferences: the server injects
// them into index.html so the first paint already uses them, and the Web shell
// ignores them on mobile-sized viewports.
type GeneralSettings struct {
	Language  string    `json:"language"`
	UIScale   string    `json:"ui_scale"`
	FontScale string    `json:"font_scale"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

// GeneralSettingsPatch is a partial update. A nil field keeps the stored value,
// so changing the language never resets the scales and the reverse.
type GeneralSettingsPatch struct {
	Language  *string
	UIScale   *string
	FontScale *string
	UpdatedAt time.Time
}

const (
	UIScaleAuto      = "auto"
	FontScaleDefault = "100"
)

// The Web settings page offers exactly these values; ui-scale.js keeps the
// same lists for its fallback.
var (
	uiScaleValues   = []string{UIScaleAuto, "100", "125", "150", "175", "200"}
	fontScaleValues = []string{FontScaleDefault, "110", "120", "130", "150", "175", "200"}
)

func ValidUIScale(value string) bool   { return slices.Contains(uiScaleValues, value) }
func ValidFontScale(value string) bool { return slices.Contains(fontScaleValues, value) }

// NormalizeUIScale maps anything outside the whitelist to "auto".
func NormalizeUIScale(value string) string {
	if value = strings.TrimSpace(value); ValidUIScale(value) {
		return value
	}
	return UIScaleAuto
}

// NormalizeFontScale maps anything outside the whitelist to "100".
func NormalizeFontScale(value string) string {
	if value = strings.TrimSpace(value); ValidFontScale(value) {
		return value
	}
	return FontScaleDefault
}

// KnowledgeVaultSettings is the single owner-visible knowledge manager switch.
// Configured distinguishes "never touched in the Web UI" (the computed startup
// default still wins) from an owner decision persisted in the database.
//
// ImportSource, MigrationVerifiedAt and ImportVerifiedAt record how the vault
// was populated. They are written only after a migration/import has been
// verified; the old knowledge tables are never deleted.
type KnowledgeVaultSettings struct {
	Enabled              bool      `json:"enabled"`
	Configured           bool      `json:"configured"`
	AutoSync             bool      `json:"auto_sync"`
	ImportSource         string    `json:"import_source,omitempty"`
	MigrationVerifiedAt  time.Time `json:"migration_verified_at,omitempty"`
	ImportVerifiedAt     time.Time `json:"import_verified_at,omitempty"`
	LastBackupPath       string    `json:"last_backup_path,omitempty"`
	UpdatedAt            time.Time `json:"updated_at,omitempty"`
	BootstrapFingerprint string    `json:"-"`
}

// VaultPopulated reports whether a legacy migration or an existing-vault
// import has been verified. Until one of them is, an upgrade that still has
// legacy knowledge must keep the legacy rollback available.
func (s KnowledgeVaultSettings) VaultPopulated() bool {
	return !s.MigrationVerifiedAt.IsZero() || !s.ImportVerifiedAt.IsZero()
}

// VaultSkillPreference is the owner's auto-attach choice for one file-vault
// skill. The vault files stay read-only; this row only decides whether a new
// Task pre-selects the skill. GlobalAttachConfirmedAt records the explicit
// second confirmation the owner rule requires for global vault skills.
type VaultSkillPreference struct {
	SkillID                 string    `json:"skill_id"`
	Scope                   string    `json:"scope"`
	ProjectID               string    `json:"project_id,omitempty"`
	AutoAttach              bool      `json:"auto_attach"`
	GlobalAttachConfirmedAt time.Time `json:"global_attach_confirmed_at,omitempty"`
	UpdatedAt               time.Time `json:"updated_at,omitempty"`
}

// LegacyKnowledgeInventory counts the pre-vault knowledge that an upgrade may
// still be using. SkillPackages covers old flat skill directories even when
// their database rows were already removed.
type LegacyKnowledgeInventory struct {
	Entries       int `json:"entries"`
	Skills        int `json:"skills"`
	SkillPackages int `json:"skill_packages"`
}

func (i LegacyKnowledgeInventory) HasLegacy() bool {
	return i.Entries > 0 || i.Skills > 0 || i.SkillPackages > 0
}

const (
	LanguageAuto       = "auto"
	LanguageSimplified = "zh-CN"
	LanguageEnglish    = "en-US"
)

// NormalizeLanguage accepts only the values the UI and prompt builder know how
// to apply. Unknown values fall back to automatic detection rather than
// silently pinning the interface to a stale or misspelled locale.
func NormalizeLanguage(value string) string {
	switch strings.TrimSpace(value) {
	case LanguageSimplified:
		return LanguageSimplified
	case LanguageEnglish:
		return LanguageEnglish
	default:
		return LanguageAuto
	}
}

type Session struct {
	ID        string    `json:"id"`
	OwnerID   string    `json:"owner_id"`
	TokenHash string    `json:"-"`
	CSRFToken string    `json:"csrf_token,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	LastSeen  time.Time `json:"last_seen_at"`
	ExpiresAt time.Time `json:"expires_at"`
	RevokedAt time.Time `json:"revoked_at,omitempty"`
}

type Project struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	Description        string `json:"description"`
	ProjectType        string `json:"project_type,omitempty"`
	RepositoryIdentity string `json:"repository_identity,omitempty"`
	DefaultWorkspaceID string `json:"default_workspace_id,omitempty"`
	DefaultBranch      string `json:"default_branch,omitempty"`
	KnowledgePolicy    string `json:"knowledge_policy"`
	KnowledgeRevision  int    `json:"knowledge_revision"`
	// KnowledgeState tracks the file-vault space lifecycle for this project:
	// uninitialized, initializing, ready or error. project_id is the space_id.
	KnowledgeState    string    `json:"knowledge_state"`
	ChannelInstanceID string    `json:"channel_instance_id,omitempty"`
	ChannelRetired    bool      `json:"channel_retired,omitempty"`
	ReadOnlyReason    string    `json:"read_only_reason,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// Knowledge space lifecycle states. project_id is the space ID; there is no
// separate knowledge_spaces entity in model A.
const (
	KnowledgeStateUninitialized = "uninitialized"
	KnowledgeStateInitializing  = "initializing"
	KnowledgeStateReady         = "ready"
	KnowledgeStateError         = "error"
)

// KnowledgeBindingChannelInstance and KnowledgeBindingChannelEndpoint are the
// consumer types of the retired instance-wide group knowledge tables
// (knowledge_bindings, knowledge_global_bindings). v206 deletes their rows;
// group knowledge is per group in channel_group_access.
const (
	KnowledgeBindingChannelInstance = "channel_instance"
	KnowledgeBindingChannelEndpoint = "channel_endpoint"
)

// IsSystemManagedProject reports whether AHA owns the project lifecycle.
func IsSystemManagedProject(project Project) bool {
	switch project.ProjectType {
	case "system", "channel":
		return true
	default:
		return false
	}
}

type KnowledgeLibrary struct {
	ID                 string    `json:"id"`
	ContainerProjectID string    `json:"container_project_id"`
	Name               string    `json:"name"`
	Description        string    `json:"description"`
	SourceIdentity     string    `json:"source_identity,omitempty"`
	BoundProjectID     string    `json:"bound_project_id,omitempty"`
	BindingMode        string    `json:"binding_mode,omitempty"`
	KnowledgeCount     int       `json:"knowledge_count"`
	SkillCount         int       `json:"skill_count"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

type KnowledgeLibraryBinding struct {
	LibraryID   string    `json:"library_id"`
	ProjectID   string    `json:"project_id"`
	BindingMode string    `json:"binding_mode"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type KnowledgeLibraryDeletion struct {
	Knowledge int `json:"knowledge"`
	Proposals int `json:"proposals"`
	Skills    int `json:"skills"`
}

type ProductLine struct {
	ID            string    `json:"id"`
	ProjectID     string    `json:"project_id"`
	Name          string    `json:"name"`
	BranchPattern string    `json:"branch_pattern"`
	Default       bool      `json:"default"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type Workspace struct {
	SystemBuiltIn         bool           `json:"system_builtin,omitempty"`
	ActiveRuntime         bool           `json:"active_runtime,omitempty"`
	ID                    string         `json:"id"`
	ProjectID             string         `json:"project_id"`
	Name                  string         `json:"name"`
	Locality              string         `json:"locality"`
	Transport             string         `json:"transport"`
	RootPath              string         `json:"root_path"`
	SSHHost               string         `json:"ssh_host,omitempty"`
	SSHUser               string         `json:"ssh_user,omitempty"`
	SSHPort               int            `json:"ssh_port,omitempty"`
	SSHAuth               string         `json:"ssh_auth,omitempty"`
	SSHCredentialRef      string         `json:"-"`
	SSHPasswordConfigured bool           `json:"ssh_password_configured"`
	SSHPassword           string         `json:"-"`
	Distro                string         `json:"distro,omitempty"`
	Platform              string         `json:"platform,omitempty"`
	Health                string         `json:"health"`
	Capabilities          map[string]any `json:"capabilities,omitempty"`
	Repository            map[string]any `json:"repository,omitempty"`
	LastDetectedAt        time.Time      `json:"last_detected_at,omitempty"`
	CreatedAt             time.Time      `json:"created_at"`
	UpdatedAt             time.Time      `json:"updated_at"`
	OwnerDeviceID         string         `json:"owner_device_id,omitempty"`
	ReadOnly              bool           `json:"read_only,omitempty"`
	ReadOnlyReason        string         `json:"read_only_reason,omitempty"`
	ChannelInstanceID     string         `json:"channel_instance_id,omitempty"`
	ChannelRetired        bool           `json:"channel_retired,omitempty"`
	SourceWorkspaceID     string         `json:"-"`
	AgentAPIMode          string         `json:"agent_api_mode"`
	AgentAPIURL           string         `json:"agent_api_url,omitempty"`
	AgentAPIResolvedURL   string         `json:"agent_api_resolved_url,omitempty"`
	AgentAPIStatus        string         `json:"agent_api_status"`
	AgentAPIError         string         `json:"agent_api_error,omitempty"`
	AgentAPIMigrationNote string         `json:"agent_api_migration_note,omitempty"`
	AgentAPILastCheckedAt time.Time      `json:"agent_api_last_checked_at,omitempty"`
}

type Model struct {
	ID                string         `json:"id"`
	DisplayName       string         `json:"display_name"`
	ProviderID        string         `json:"provider_id"`
	ProviderName      string         `json:"provider_name,omitempty"`
	Source            string         `json:"source"`
	CodexAccountID    string         `json:"codex_account_id,omitempty"`
	Backend           string         `json:"backend"`
	WireModel         string         `json:"wire_model"`
	WireAPI           string         `json:"wire_api,omitempty"`
	ContextWindow     int64          `json:"context_window,omitempty"`
	MaxOutputTokens   int64          `json:"max_output_tokens,omitempty"`
	AutoCompactWindow int64          `json:"auto_compact_window,omitempty"`
	DefaultEffort     string         `json:"default_reasoning_effort,omitempty"`
	Capabilities      map[string]any `json:"capabilities,omitempty"`
	DefaultEnvGroupID string         `json:"-"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
}

type AgyAccount struct {
	Usage                *AgyUsage `json:"usage,omitempty"`
	ID                   string    `json:"id"`
	Label                string    `json:"label"`
	Email                string    `json:"email"`
	Status               string    `json:"-"`
	CredentialRef        string    `json:"-"`
	CredentialConfigured bool      `json:"credential_configured"`
	DeletionPending      bool      `json:"-"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
	LastUsedAt           time.Time `json:"last_used_at,omitzero"`
}

const (
	AgyAccountActive  = "active"
	AgyAccountDeleted = "deleted"
)

const ClaudeAccountDeleted = "deleted"

type ClaudeAccount struct {
	ID                   string              `json:"id"`
	Label                string              `json:"label"`
	Email                string              `json:"email"`
	OrgName              string              `json:"org_name,omitempty"`
	SubscriptionType     string              `json:"subscription_type,omitempty"`
	Status               string              `json:"status"`
	CredentialRef        string              `json:"-"`
	CredentialConfigured bool                `json:"credential_configured"`
	DeletionPending      bool                `json:"-"`
	CreatedAt            time.Time           `json:"created_at"`
	UpdatedAt            time.Time           `json:"updated_at"`
	LastUsedAt           time.Time           `json:"last_used_at,omitzero"`
	Usage                *ClaudeAccountUsage `json:"usage,omitempty"`
	UsageUpdatedAt       string              `json:"usage_updated_at,omitempty"`
	UsageError           string              `json:"usage_error,omitempty"`
}

type ClaudeAccountUsage struct {
	FiveHour       *ClaudeUsageWindow        `json:"five_hour,omitempty"`
	SevenDay       *ClaudeUsageWindow        `json:"seven_day,omitempty"`
	SevenDayOpus   *ClaudeUsageWindow        `json:"seven_day_opus,omitempty"`
	SevenDaySonnet *ClaudeUsageWindow        `json:"seven_day_sonnet,omitempty"`
	ExtraUsage     *ClaudeUsageWindow        `json:"extra_usage,omitempty"`
	ModelLimits    []ClaudeScopedUsageWindow `json:"model_limits,omitempty"`
}

func (u ClaudeAccountUsage) IsEmpty() bool {
	return u.FiveHour == nil && u.SevenDay == nil && u.SevenDayOpus == nil &&
		u.SevenDaySonnet == nil && u.ExtraUsage == nil && len(u.ModelLimits) == 0
}

type ClaudeUsageWindow struct {
	Utilization      float64 `json:"utilization"`
	RemainingPercent float64 `json:"remaining_percent"`
	ResetsAt         string  `json:"resets_at,omitempty"`
}

type ClaudeScopedUsageWindow struct {
	DisplayName      string  `json:"display_name"`
	Utilization      float64 `json:"utilization"`
	RemainingPercent float64 `json:"remaining_percent"`
	ResetsAt         string  `json:"resets_at,omitempty"`
}

type AgyLocalUsage struct {
	Email string   `json:"email"`
	Usage AgyUsage `json:"usage"`
}

type AgyUsage struct {
	Groups    []AgyUsageGroup `json:"groups"`
	CheckedAt time.Time       `json:"checked_at"`
}

type AgyUsageGroup struct {
	Name   string          `json:"name"`
	Weekly *AgyUsageWindow `json:"weekly,omitempty"`
	FiveH  *AgyUsageWindow `json:"5h,omitempty"`
}

type AgyUsageWindow struct {
	RemainingFraction *float64   `json:"remaining_fraction,omitempty"`
	ResetTime         *time.Time `json:"reset_time,omitempty"`
	Disabled          bool       `json:"disabled"`
}

type CodexAccount struct {
	ID                   string             `json:"id"`
	Label                string             `json:"label"`
	Email                string             `json:"email,omitempty"`
	AccountID            string             `json:"account_id,omitempty"`
	PlanType             string             `json:"plan_type,omitempty"`
	Status               string             `json:"status"`
	ProxyEnabled         bool               `json:"proxy_enabled"`
	CredentialRef        string             `json:"-"`
	CredentialConfigured bool               `json:"credential_configured"`
	Usage                *CodexUsage        `json:"usage,omitempty"`
	UsageUpdatedAt       time.Time          `json:"usage_updated_at,omitempty"`
	UsageError           string             `json:"usage_error,omitempty"`
	AvailableModels      []CodexModelOption `json:"available_models,omitempty"`
	ModelsUpdatedAt      time.Time          `json:"models_updated_at,omitempty"`
	ModelsError          string             `json:"models_error,omitempty"`
	CreatedAt            time.Time          `json:"created_at"`
	UpdatedAt            time.Time          `json:"updated_at"`
	LastUsedAt           time.Time          `json:"last_used_at,omitempty"`
}

type CodexUsage struct {
	RateLimits            []CodexRateLimit `json:"rate_limits"`
	Credits               CodexCredits     `json:"credits"`
	ResetCreditsAvailable int              `json:"reset_credits_available,omitempty"`
}

type CodexRateLimit struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Allowed         bool              `json:"allowed"`
	LimitReached    bool              `json:"limit_reached"`
	PrimaryWindow   *CodexUsageWindow `json:"primary_window,omitempty"`
	SecondaryWindow *CodexUsageWindow `json:"secondary_window,omitempty"`
}

type CodexUsageWindow struct {
	UsedPercent        int   `json:"used_percent"`
	LimitWindowSeconds int64 `json:"limit_window_seconds"`
	ResetAt            int64 `json:"reset_at,omitempty"`
}

type CodexCredits struct {
	HasCredits          bool   `json:"has_credits"`
	Unlimited           bool   `json:"unlimited"`
	OverageLimitReached bool   `json:"overage_limit_reached"`
	Balance             string `json:"balance,omitempty"`
}

type CodexModelOption struct {
	WireModel        string   `json:"wire_model"`
	DisplayName      string   `json:"display_name"`
	Description      string   `json:"description,omitempty"`
	ContextWindow    int64    `json:"context_window,omitempty"`
	MaxContextWindow int64    `json:"max_context_window,omitempty"`
	DefaultEffort    string   `json:"default_reasoning_effort,omitempty"`
	ReasoningEfforts []string `json:"reasoning_efforts,omitempty"`
	// ServiceTiers lists the extra service tiers the catalog offers for this
	// model, such as Codex "Fast" (id priority). nil means the catalog did not
	// say (older cached data), an empty list means the model has none.
	ServiceTiers []CodexServiceTier `json:"service_tiers"`
}

// CodexServiceTier is one entry of a Codex model's service_tiers.
type CodexServiceTier struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// CodexFastServiceTier is the tier AHA's Fast switch requests.
const CodexFastServiceTier = "priority"

// CodexFastSupport reports whether a catalog entry offers Fast and whether the
// catalog said so at all (nil service tiers: unknown).
func CodexFastSupport(option CodexModelOption) (supported, known bool) {
	if option.ServiceTiers == nil {
		return false, false
	}
	for _, tier := range option.ServiceTiers {
		if tier.ID == CodexFastServiceTier {
			return true, true
		}
	}
	return false, true
}

// CodexServiceTiersFromCatalog turns a catalog's service_tiers (or, only when
// that field is absent, the deprecated additional_speed_tiers) into the stored
// list. Both absent yields nil so the result stays "unknown"; a present but
// empty list yields an empty slice.
func CodexServiceTiersFromCatalog(serviceTiers *[]CodexServiceTier, speedTiers *[]string) []CodexServiceTier {
	if serviceTiers == nil && speedTiers == nil {
		return nil
	}
	result := []CodexServiceTier{}
	seen := map[string]bool{}
	if serviceTiers != nil {
		for _, tier := range *serviceTiers {
			id := strings.TrimSpace(tier.ID)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			result = append(result, CodexServiceTier{ID: id, Name: strings.TrimSpace(tier.Name), Description: strings.TrimSpace(tier.Description)})
		}
	}
	// The deprecated field only counts when the catalog has no service_tiers at
	// all: an explicit (even empty) service_tiers is authoritative.
	if serviceTiers == nil && speedTiers != nil {
		for _, tier := range *speedTiers {
			// The deprecated field names the tier "fast"; it is requested as priority.
			if strings.EqualFold(strings.TrimSpace(tier), "fast") && !seen[CodexFastServiceTier] {
				seen[CodexFastServiceTier] = true
				result = append(result, CodexServiceTier{ID: CodexFastServiceTier, Name: "Fast"})
			}
		}
	}
	return result
}

type ClaudeModelOption struct {
	WireModel                string   `json:"wire_model"`
	ResolvedModel            string   `json:"resolved_model,omitempty"`
	DisplayName              string   `json:"display_name"`
	Description              string   `json:"description,omitempty"`
	SupportsEffort           bool     `json:"supports_effort,omitempty"`
	SupportedEffortLevels    []string `json:"supported_effort_levels,omitempty"`
	SupportsAdaptiveThinking bool     `json:"supports_adaptive_thinking,omitempty"`
	SupportsFastMode         bool     `json:"supports_fast_mode,omitempty"`
	SupportsAutoMode         bool     `json:"supports_auto_mode,omitempty"`
}

type ProxySettings struct {
	Mode                       string    `json:"mode"`
	HTTPProxy                  string    `json:"http_proxy"`
	HTTPSProxy                 string    `json:"https_proxy"`
	NoProxy                    string    `json:"no_proxy"`
	ManagedProfileID           string    `json:"managed_profile_id,omitempty"`
	ManagedNodeID              string    `json:"managed_node_id,omitempty"`
	ManagedRefreshIntervalMins int       `json:"managed_refresh_interval_minutes"`
	ManagedSubscriptionAt      time.Time `json:"managed_subscription_at,omitempty"`
	UpdatedAt                  time.Time `json:"updated_at,omitempty"`
}

type Provider struct {
	ID                   string    `json:"id"`
	Name                 string    `json:"name"`
	BaseURL              string    `json:"base_url"`
	AnthropicBaseURL     string    `json:"anthropic_base_url,omitempty"`
	AuthStyle            string    `json:"auth_style,omitempty"`
	CredentialRef        string    `json:"-"`
	CredentialConfigured bool      `json:"credential_configured"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

type EnvGroup struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	ProviderID       string            `json:"provider_id"`
	Backend          string            `json:"backend"`
	Revision         int               `json:"revision"`
	Environment      map[string]string `json:"environment"`
	SecretNames      []string          `json:"secret_names"`
	SecretRefs       map[string]string `json:"-"`
	SecretConfigured bool              `json:"secret_configured"`
	CreatedAt        time.Time         `json:"created_at"`
	UpdatedAt        time.Time         `json:"updated_at"`
}

type RuntimeConfigSnapshot struct {
	ID               string `json:"id"`
	WorkspaceID      string `json:"workspace_id"`
	Backend          string `json:"backend"`
	BackendVersion   string `json:"backend_version,omitempty"`
	ModelID          string `json:"model_id"`
	WireModel        string `json:"wire_model"`
	EnvGroupID       string `json:"env_group_id"`
	EnvGroupRevision int    `json:"env_group_revision"`
	CodexAccountID   string `json:"codex_account_id,omitempty"`
	AgyAccountID     string `json:"agy_account_id,omitempty"`
	ClaudeAccountID  string `json:"claude_account_id,omitempty"`
	AccountMode      string `json:"account_mode,omitempty"`
	ProxyEnabled     bool   `json:"proxy_enabled"`
	ReasoningEffort  string `json:"reasoning_effort"`
	// FastMode requests the provider's accelerated service tier. Codex calls it
	// "Fast" (service_tier=priority): faster, and billed at a higher rate.
	FastMode bool `json:"fast_mode"`
	// StreamInput is a historical per-Task opt-in for live inbox delivery. The
	// column is retained so old snapshots load unchanged, but the runtime ignores
	// it: Claude and Codex always deliver live inbox messages when the runner can
	// stream stdin.
	StreamInput         bool   `json:"stream_input"`
	StreamIdleTimeoutMS int    `json:"stream_idle_timeout_ms"`
	StreamMaxRetries    int    `json:"stream_max_retries"`
	PermissionsJSON     string `json:"-"`
	// Fallback marks a snapshot created by the auth/rate-limit failover path.
	// Such a snapshot may temporarily drive a channel Task while the primary is
	// unavailable; the next owner message returns to the configured primary.
	// It never marks an owner's manual model choice.
	Fallback  bool      `json:"fallback,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

func (snapshot RuntimeConfigSnapshot) UsesWorkspaceCodexLogin() bool {
	return snapshot.Backend == "codex" && snapshot.EnvGroupID == OfficialCodexEnvGroupID &&
		snapshot.AccountMode == AccountModeWorkspace
}

func (snapshot RuntimeConfigSnapshot) ModelSource() string {
	if snapshot.UsesWorkspaceCodexLogin() {
		return ModelSourceOfficial
	}
	return RuntimeModelSource(snapshot.EnvGroupID, snapshot.CodexAccountID)
}

type TaskReviewDecision struct {
	ReviewDecision  string    `json:"review_decision,omitempty"`
	ReviewReason    string    `json:"review_reason,omitempty"`
	ReviewTaskID    string    `json:"review_task_id,omitempty"`
	ReviewDecidedAt time.Time `json:"review_decided_at,omitempty"`
	ReviewDecidedBy string    `json:"review_decided_by,omitempty"`
}

type Task struct {
	TaskReviewDecision
	NeedsDecision           bool            `json:"needs_decision,omitempty"`
	ID                      string          `json:"id"`
	Code                    string          `json:"code,omitempty"`
	ProjectID               string          `json:"project_id"`
	WorkspaceID             string          `json:"workspace_id"`
	Title                   string          `json:"title"`
	OriginalRequest         string          `json:"original_request"`
	CurrentGoal             string          `json:"current_goal"`
	Status                  TaskStatus      `json:"status"`
	TargetBranch            string          `json:"target_branch,omitempty"`
	BaseCommit              string          `json:"base_commit,omitempty"`
	TaskBranch              string          `json:"task_branch,omitempty"`
	Isolation               string          `json:"isolation"`
	WorktreeDir             string          `json:"worktree_dir,omitempty"`
	TaskWorkspacePath       string          `json:"task_workspace_path,omitempty"`
	RuntimeConfigSnapshotID string          `json:"runtime_config_snapshot_id"`
	CollaborationMode       string          `json:"collaboration_mode"`
	MaxAgents               int             `json:"max_agents"`
	KnowledgePolicy         string          `json:"knowledge_policy"`
	SkillIDs                []string        `json:"skill_ids"`
	AgentCapabilities       map[string]bool `json:"agent_capabilities"`
	MCPServerIDs            []string        `json:"mcp_server_ids"`
	TotalTokens             int64           `json:"total_tokens"`
	CreatedAt               time.Time       `json:"created_at"`
	UpdatedAt               time.Time       `json:"updated_at"`
	CompletedAt             time.Time       `json:"completed_at,omitempty"`
	OwnerDeviceID           string          `json:"owner_device_id,omitempty"`
	ReadOnly                bool            `json:"read_only,omitempty"`
	ReadOnlyReason          string          `json:"read_only_reason,omitempty"`
	ChannelInstanceID       string          `json:"channel_instance_id,omitempty"`
	ChannelRetired          bool            `json:"channel_retired,omitempty"`
}

type Turn struct {
	ID                       string         `json:"id"`
	TaskID                   string         `json:"task_id"`
	RoundID                  string         `json:"round_id"`
	AgentID                  string         `json:"agent_id"`
	Sequence                 int            `json:"sequence"`
	ParentTurnID             string         `json:"parent_turn_id,omitempty"`
	Attempt                  int            `json:"attempt"`
	Generation               int            `json:"generation"`
	Required                 bool           `json:"required"`
	Title                    string         `json:"title,omitempty"`
	Instruction              string         `json:"-"`
	InputMessageID           string         `json:"input_message_id"`
	Status                   TurnStatus     `json:"status"`
	WaitingReason            string         `json:"waiting_reason,omitempty"`
	BackendSessionID         string         `json:"backend_session_id,omitempty"`
	RuntimeConfigSnapshotID  string         `json:"runtime_config_snapshot_id"`
	ContextWindow            int64          `json:"context_window,omitempty"`
	PromptChars              int            `json:"prompt_chars,omitempty"`
	PromptSnapshot           string         `json:"-"`
	InboxBatchID             string         `json:"inbox_batch_id,omitempty"`
	ChannelReplyDecision     string         `json:"channel_reply_decision,omitempty"`
	Usage                    map[string]any `json:"usage,omitempty"`
	Throughput               *Throughput    `json:"throughput,omitempty"`
	QueuedAt                 time.Time      `json:"queued_at"`
	QueuedAtMS               int64          `json:"queued_at_ms"`
	PreparedAt               time.Time      `json:"prepared_at,omitempty"`
	PreparedAtMS             int64          `json:"prepared_at_ms,omitempty"`
	ContextReadyAt           time.Time      `json:"context_ready_at,omitempty"`
	ContextReadyAtMS         int64          `json:"context_ready_at_ms,omitempty"`
	SessionReadyAt           time.Time      `json:"session_ready_at,omitempty"`
	SessionReadyAtMS         int64          `json:"session_ready_at_ms,omitempty"`
	StartedAt                time.Time      `json:"started_at,omitempty"`
	StartedAtMS              int64          `json:"started_at_ms,omitempty"`
	FirstEventAt             time.Time      `json:"first_event_at,omitempty"`
	FirstEventAtMS           int64          `json:"first_event_at_ms,omitempty"`
	LastActivityAt           time.Time      `json:"last_activity_at,omitempty"`
	LastActivityAtMS         int64          `json:"last_activity_at_ms,omitempty"`
	StalledAt                time.Time      `json:"stalled_at,omitempty"`
	StalledAtMS              int64          `json:"stalled_at_ms,omitempty"`
	BackendFinishedAt        time.Time      `json:"backend_finished_at,omitempty"`
	BackendFinishedAtMS      int64          `json:"backend_finished_at_ms,omitempty"`
	FinishedAt               time.Time      `json:"finished_at,omitempty"`
	FinishedAtMS             int64          `json:"finished_at_ms,omitempty"`
	ElapsedMS                int64          `json:"elapsed_ms"`
	QueueDurationMS          int64          `json:"queue_duration_ms"`
	PrepareDurationMS        int64          `json:"prepare_duration_ms"`
	RunDurationMS            int64          `json:"run_duration_ms"`
	ContextPrepareDurationMS int64          `json:"context_prepare_duration_ms"`
	SessionWakeDurationMS    int64          `json:"session_wake_duration_ms"`
	BackendStartDurationMS   int64          `json:"backend_start_duration_ms"`
	ActiveDurationMS         int64          `json:"active_duration_ms"`
	FinalizeDurationMS       int64          `json:"finalize_duration_ms"`
	ExitCode                 *int           `json:"exit_code,omitempty"`
	Result                   string         `json:"result,omitempty"`
	Error                    string         `json:"error,omitempty"`
}

const OwnerWebMessageSource = "owner_web"

type Message struct {
	ID              string    `json:"id"`
	TaskID          string    `json:"task_id"`
	TurnID          string    `json:"turn_id,omitempty"`
	Role            string    `json:"role"`
	Sender          string    `json:"sender"`
	Content         string    `json:"content"`
	Source          string    `json:"source,omitempty"`
	ClientRequestID string    `json:"client_request_id,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	// ActivateTask is a server-side enqueue option for a live submission.
	// Importing or recording history must not change the Task's state.
	ActivateTask bool `json:"-"`
}

type Attachment struct {
	ID        string    `json:"id"`
	TaskID    string    `json:"task_id"`
	MessageID string    `json:"message_id,omitempty"`
	Name      string    `json:"name"`
	MediaType string    `json:"media_type"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
}

type BackendSession struct {
	ID               string    `json:"id"`
	TaskID           string    `json:"task_id"`
	AgentID          string    `json:"agent_id"`
	WorkspaceID      string    `json:"workspace_id"`
	Backend          string    `json:"backend"`
	ModelID          string    `json:"model_id"`
	EnvGroupRevision int       `json:"env_group_revision"`
	CodexAccountID   string    `json:"codex_account_id,omitempty"`
	AgyAccountID     string    `json:"agy_account_id,omitempty"`
	ClaudeAccountID  string    `json:"claude_account_id,omitempty"`
	IdentityContext  string    `json:"identity_context"`
	ProviderSession  string    `json:"provider_session_id,omitempty"`
	Status           string    `json:"status"`
	ContextUsageJSON string    `json:"-"`
	CreatedAt        time.Time `json:"created_at"`
	LastUsedAt       time.Time `json:"last_used_at"`
}

// TaskMemory is the Task's state card: the small amount of state that has to
// survive across Turns and session compaction. The Owner reads it on the Task
// page and the next Turn reads it in its prompt, so one text serves both.
//
// Status, NextSteps and OpenQuestions describe "now" and are replaced as a
// whole each time the Agent updates them. Lines also describe "now" and are
// updated individually by ID. Constraints are the Owner's standing decisions and are appended, because they
// are exactly what a compacted session forgets.
type TaskMemory struct {
	TaskID      string `json:"task_id"`
	CurrentGoal string `json:"current_goal"`
	// Status is one short paragraph: where the work stands right now.
	Status string `json:"status,omitempty"`
	// Legacy cards dated any "now" edit here. New writes date status only.
	Writes          MemoryWrites     `json:"writes,omitzero"`
	Epoch           int64            `json:"epoch,omitempty"`
	EpochKnown      bool             `json:"epoch_known,omitempty"`
	View            *MemoryView      `json:"view,omitempty"`
	StatusTurnID    string           `json:"status_turn_id,omitempty"`
	StatusUpdatedAt time.Time        `json:"status_updated_at"`
	NextSteps       []string         `json:"next_steps,omitempty"`
	Constraints     []TaskMemoryNote `json:"constraints,omitempty"`
	OpenQuestions   []string         `json:"open_questions,omitempty"`
	Lines           []TaskLine       `json:"lines,omitempty"`
	GoalHistory     []TaskGoalChange `json:"goal_history,omitempty"`
	Extra           map[string]any   `json:"extra,omitempty"`
	UpdatedAt       time.Time        `json:"updated_at"`
}

// TaskMemoryNote is one standing constraint with the Turn that recorded it.
type TaskMemoryNote struct {
	Text      string    `json:"text"`
	TurnID    string    `json:"turn_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Limits keep the state card small enough to print in every Turn's prompt.
const (
	TaskMemoryStatusMaxRunes  = 600
	TaskMemoryItemMaxRunes    = 240
	TaskMemoryMaxNextSteps    = 6
	TaskMemoryMaxConstraints  = 12
	TaskMemoryMaxOpenQuestion = 6
)

type TaskGoalChange struct {
	Sequence        int64     `json:"sequence"`
	ID              string    `json:"id"`
	TaskID          string    `json:"task_id"`
	RoundID         string    `json:"round_id,omitempty"`
	TurnID          string    `json:"turn_id,omitempty"`
	SourceMessageID string    `json:"source_message_id,omitempty"`
	GoalBefore      string    `json:"goal_before,omitempty"`
	GoalAfter       string    `json:"goal_after"`
	ChangeType      string    `json:"change_type"`
	Reason          string    `json:"reason"`
	CreatedAt       time.Time `json:"created_at"`
}

type KnowledgeEntry struct {
	ID                 string          `json:"id"`
	Scope              string          `json:"scope"`
	ProjectID          string          `json:"project_id,omitempty"`
	BoundProjectID     string          `json:"bound_project_id,omitempty"`
	BindingMode        string          `json:"binding_mode,omitempty"`
	CanProposeRevision bool            `json:"can_propose_revision"`
	ParentID           string          `json:"parent_id,omitempty"`
	Slug               string          `json:"slug,omitempty"`
	SortOrder          int             `json:"sort_order"`
	IsIndex            bool            `json:"is_index"`
	Type               string          `json:"type"`
	Title              string          `json:"title"`
	Body               string          `json:"body"`
	Status             KnowledgeStatus `json:"status"`
	BranchScope        string          `json:"branch_scope,omitempty"`
	ProductLineID      string          `json:"product_line_id,omitempty"`
	EvidenceJSON       string          `json:"-"`
	Confidence         float64         `json:"confidence"`
	Revision           int             `json:"revision"`
	ContentHash        string          `json:"content_hash"`
	VerifiedCommit     string          `json:"verified_commit,omitempty"`
	HelpedCount        int             `json:"helped_count"`
	StaleCount         int             `json:"stale_count"`
	FeedbackState      string          `json:"feedback_state,omitempty"`
	SourceTaskID       string          `json:"source_task_id,omitempty"`
	SourceTurnID       string          `json:"source_turn_id,omitempty"`
	CreatedAt          time.Time       `json:"created_at"`
	UpdatedAt          time.Time       `json:"updated_at"`
	LastVerifiedAt     time.Time       `json:"last_verified_at,omitempty"`
	// VaultPath is the vault-relative Markdown path of a vault entry (empty
	// for legacy rows). It is never serialized; pet lookups use it to resolve
	// relative links and report candidates.
	VaultPath string `json:"-"`
}

type KnowledgeProposal struct {
	ID           string                  `json:"id"`
	EntryID      string                  `json:"entry_id"`
	BaseRevision int                     `json:"base_revision"`
	BaseEntry    *KnowledgeEntry         `json:"base_entry,omitempty"`
	Proposed     KnowledgeEntry          `json:"proposed"`
	SourceTaskID string                  `json:"source_task_id,omitempty"`
	SourceTurnID string                  `json:"source_turn_id,omitempty"`
	Status       KnowledgeProposalStatus `json:"status"`
	ReviewMode   string                  `json:"review_mode"`
	// TargetSource records which knowledge source the proposal publishes to:
	// "legacy" (the SQLite tables) or "vault" (the file vault). It is decided
	// when the proposal is created so an approval can never write a source the
	// submitter was not reading.
	TargetSource   string    `json:"target_source,omitempty"`
	Reason         string    `json:"reason,omitempty"`
	DecisionReason string    `json:"decision_reason,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	DecidedAt      time.Time `json:"decided_at,omitempty"`
}

type KnowledgeReviewSettings struct {
	AutoApprove bool      `json:"auto_approve"`
	UpdatedAt   time.Time `json:"updated_at,omitempty"`
}

type Skill struct {
	ID             string      `json:"id"`
	PackageSlug    string      `json:"package_slug"`
	Scope          string      `json:"scope"`
	ProjectID      string      `json:"project_id,omitempty"`
	BoundProjectID string      `json:"bound_project_id,omitempty"`
	BindingMode    string      `json:"binding_mode,omitempty"`
	CanUpdate      bool        `json:"can_update"`
	Name           string      `json:"name"`
	Description    string      `json:"description"`
	Instructions   string      `json:"instructions"`
	Version        int         `json:"version"`
	Status         string      `json:"status"`
	Enabled        bool        `json:"enabled"`
	AutoAttach     bool        `json:"auto_attach"`
	SourcePath     string      `json:"source_path,omitempty"`
	Files          []string    `json:"files,omitempty"`
	PackageFiles   []SkillFile `json:"-"`
	CreatedAt      time.Time   `json:"created_at"`
	UpdatedAt      time.Time   `json:"updated_at"`
}

type SkillFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// TaskDeleteJob is the server-side state of one background batch delete. Every
// Task is removed in its own transaction, so Deleted is exact at any moment.
type TaskDeleteJob struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	// running, completed (every Task was attempted; Failed may be above zero)
	// or failed (nothing was deleted, or the job stopped early; see Error).
	Status  string `json:"status"`
	Total   int    `json:"total"`
	Deleted int    `json:"deleted"`
	Failed  int    `json:"failed"`
	// CleanupFailed counts deleted Tasks whose host scratch directory remains.
	CleanupFailed int `json:"cleanup_failed"`
	// Error is why the job stopped early: "interrupted" or "internal".
	Error    string              `json:"error"`
	Failures []TaskDeleteFailure `json:"failures"`
	// The Task being deleted right now; only set while running.
	CurrentTaskID string    `json:"current_task_id"`
	CurrentCode   string    `json:"current_code"`
	StartedAt     time.Time `json:"started_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	FinishedAt    time.Time `json:"finished_at"`
}

// TaskDeleteFailure is one Task the job kept, and why.
type TaskDeleteFailure struct {
	TaskID string `json:"task_id"`
	Code   string `json:"code"`
	// changed, busy or error.
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

type Event struct {
	Sequence      int64          `json:"sequence"`
	ID            string         `json:"id"`
	AggregateType string         `json:"aggregate_type"`
	AggregateID   string         `json:"aggregate_id"`
	Type          string         `json:"type"`
	Data          map[string]any `json:"data"`
	OccurredAt    time.Time      `json:"occurred_at"`
}
