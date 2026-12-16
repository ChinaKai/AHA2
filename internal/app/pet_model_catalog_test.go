package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/codexaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
)

type petCatalogQuotaWindowExpect struct {
	Scope            string   `json:"scope"`
	RemainingPercent *float64 `json:"remaining_percent"`
	RateLimited      bool     `json:"rate_limited"`
	ResetAt          string   `json:"reset_at"`
}

type petCatalogQuotaExpect struct {
	Status           string                        `json:"status"`
	Freshness        string                        `json:"freshness"`
	UpdatedAt        string                        `json:"updated_at"`
	ExpiresAt        string                        `json:"expires_at"`
	RateLimited      bool                          `json:"rate_limited"`
	RateLimitResetAt string                        `json:"rate_limit_reset_at"`
	Windows          []petCatalogQuotaWindowExpect `json:"windows"`
}

type petCatalogModelExpect struct {
	ID                   string   `json:"id"`
	DisplayName          string   `json:"display_name"`
	ProviderID           string   `json:"provider_id"`
	Source               string   `json:"source"`
	Backend              string   `json:"backend"`
	WireModel            string   `json:"wire_model"`
	CodexAccountID       string   `json:"codex_account_id"`
	AccountMode          string   `json:"account_mode"`
	AccountScope         string   `json:"account_scope"`
	AccountBindingStatus string   `json:"account_binding_status"`
	ReasoningEfforts     []string `json:"reasoning_efforts"`
}

type petCatalogCodexAccountExpect struct {
	ID                  string                 `json:"id"`
	Label               string                 `json:"label"`
	Status              string                 `json:"status"`
	Ready               bool                   `json:"ready"`
	UnavailableReason   string                 `json:"unavailable_reason"`
	AvailableWireModels []string               `json:"available_wire_models"`
	Quota               *petCatalogQuotaExpect `json:"quota"`
}

type petCatalogAgyAccountExpect struct {
	ID                string                 `json:"id"`
	Label             string                 `json:"label"`
	Status            string                 `json:"status"`
	Ready             bool                   `json:"ready"`
	UnavailableReason string                 `json:"unavailable_reason"`
	Quota             *petCatalogQuotaExpect `json:"quota"`
}

type petCatalogClaudeAccountExpect struct {
	ID     string                 `json:"id"`
	Label  string                 `json:"label"`
	Status string                 `json:"status"`
	Ready  bool                   `json:"ready"`
	Quota  *petCatalogQuotaExpect `json:"quota"`
}

type petCatalogResponseExpect struct {
	Models         []petCatalogModelExpect         `json:"models"`
	CodexAccounts  []petCatalogCodexAccountExpect  `json:"codex_accounts"`
	AgyAccounts    []petCatalogAgyAccountExpect    `json:"agy_accounts"`
	ClaudeAccounts []petCatalogClaudeAccountExpect `json:"claude_accounts"`
}

func TestPetModelCatalogCodexAndAgyReadOnlyProjectionAndRedaction(t *testing.T) {
	fixture := newPetTaskFixture(t)
	now := time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC)
	fixture.service.now = func() time.Time { return now }

	vault, err := secrets.Open(filepath.Join(t.TempDir(), "catalog-secrets.json"))
	if err != nil {
		t.Fatal(err)
	}

	var remoteRefreshHits atomic.Int32
	refreshTrap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteRefreshHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer refreshTrap.Close()

	codexMgr := codexaccount.New(fixture.ctx, fixture.database, vault, "", "codex")
	codexMgr.SetHTTPEndpoints(refreshTrap.URL+"/token", refreshTrap.URL+"/usage", refreshTrap.URL+"/models")
	fixture.service.SetCodexAccountManager(codexMgr)

	var localTokenReadHits atomic.Int32
	agyMgr := agyaccount.New(fixture.database, vault, nil)
	agyMgr.SetLocalTokenReader(func() ([]byte, error) {
		localTokenReadHits.Add(1)
		return nil, agyaccount.ErrLocalUnavailable
	})
	fixture.service.SetAgyAccountManager(agyMgr)

	claudeMgr := claudeaccount.New(fixture.ctx, fixture.database, vault, "", nil, claudeaccount.WithUsageEndpoint(refreshTrap.URL+"/claude-usage"))
	fixture.service.SetClaudeAccountManager(claudeMgr)

	if _, err := fixture.service.OwnerAssistant(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	setPerms := func(view, manageModels bool) {
		t.Helper()
		if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, PetSettingsInput{
			Enabled: true, ChatModelID: fixture.model.ID, Actions: []string{"walk"},
			IdleMinutes: 5, QuietStart: 22, QuietEnd: 8, HourlyLimit: 2,
			AllowViewTasks: boolPointer(view), AllowManageModels: boolPointer(manageModels),
		}); err != nil {
			t.Fatal(err)
		}
	}
	setPerms(true, false)

	// Seed synthetic Codex accounts covering ready/fresh, rate-limited, expired cache,
	// reset-passed cache, error-only (must not guess quota), disabled, and missing credentials.
	futureReset := now.Add(45 * time.Minute).Unix()
	pastReset := now.Add(-5 * time.Minute).Unix()
	codexAccounts := []domain.CodexAccount{
		{
			ID: "codex-a", Label: "Codex Alpha", Email: "alpha.secret@corp.test",
			AccountID: "acct_secret_alpha", PlanType: "pro", Status: "ready",
			ProxyEnabled: true, CredentialRef: "codex/alpha/secret-ref", CredentialConfigured: true,
			UsageUpdatedAt: now.Add(-5 * time.Minute),
			Usage: &domain.CodexUsage{
				RateLimits: []domain.CodexRateLimit{{
					ID: "codex", Name: "Codex", Allowed: true, LimitReached: false,
					PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 25, LimitWindowSeconds: 18000, ResetAt: futureReset},
				}},
			},
			AvailableModels: []domain.CodexModelOption{
				{WireModel: "gpt-6.3-astra", DisplayName: "GPT-6.3-Astra", ReasoningEfforts: []string{"medium", "high"}},
			},
			CreatedAt: now, UpdatedAt: now, LastUsedAt: now.Add(-1 * time.Minute),
		},
		{
			ID: "codex-b", Label: "Codex Beta (beta.secret@corp.test)", Email: "beta.secret@corp.test",
			AccountID: "acct_secret_beta", Status: "ready",
			ProxyEnabled: true, CredentialRef: "codex/beta/secret-ref", CredentialConfigured: true,
			UsageUpdatedAt: now.Add(-3 * time.Minute),
			Usage: &domain.CodexUsage{
				RateLimits: []domain.CodexRateLimit{{
					ID: "codex", Name: "Codex", Allowed: false, LimitReached: true,
					PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, LimitWindowSeconds: 18000, ResetAt: futureReset},
				}},
			},
			AvailableModels: []domain.CodexModelOption{
				{WireModel: "gpt-6.3-astra", DisplayName: "GPT-6.3-Astra"},
			},
			CreatedAt: now, UpdatedAt: now, LastUsedAt: now.Add(-2 * time.Minute),
		},
		{
			ID: "codex-expired", Label: "Codex Stale", Email: "stale.secret@corp.test",
			Status: "ready", CredentialRef: "codex/stale/ref", CredentialConfigured: true,
			UsageUpdatedAt: now.Add(-2 * time.Hour),
			Usage: &domain.CodexUsage{
				RateLimits: []domain.CodexRateLimit{{
					ID: "codex", Name: "Codex", Allowed: true, LimitReached: false,
					PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 10, LimitWindowSeconds: 18000, ResetAt: futureReset},
				}},
			},
			AvailableModels: []domain.CodexModelOption{
				{WireModel: "gpt-6.3-astra", DisplayName: "GPT-6.3-Astra"},
			},
			CreatedAt: now, UpdatedAt: now, LastUsedAt: now.Add(-3 * time.Minute),
		},
		{
			ID: "codex-reset-passed", Label: "Codex Reset Passed", Email: "reset.secret@corp.test",
			Status: "ready", CredentialRef: "codex/reset/ref", CredentialConfigured: true,
			UsageUpdatedAt: now.Add(-10 * time.Minute),
			Usage: &domain.CodexUsage{
				RateLimits: []domain.CodexRateLimit{{
					ID: "codex", Name: "Codex", Allowed: false, LimitReached: true,
					PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, LimitWindowSeconds: 18000, ResetAt: pastReset},
				}},
			},
			CreatedAt: now, UpdatedAt: now, LastUsedAt: now.Add(-4 * time.Minute),
		},
		{
			ID: "codex-error-only", Label: "Codex Error Only", Email: "err.secret@corp.test",
			Status: "ready", CredentialRef: "codex/err/ref", CredentialConfigured: true,
			UsageUpdatedAt: now.Add(-2 * time.Minute),
			UsageError:     "HTTP 429 rate_limit remaining=0 bearer=sk-codex-raw-secret /srv/private/proxy:8080",
			ModelsError:    "models fetch failed: /etc/secret/path",
			CreatedAt:      now, UpdatedAt: now, LastUsedAt: now.Add(-5 * time.Minute),
		},
		{
			ID: "codex-disabled", Label: "Codex Disabled", Email: "disabled.secret@corp.test",
			Status: "disabled", CredentialRef: "codex/disabled/ref", CredentialConfigured: true,
			AvailableModels: []domain.CodexModelOption{
				{WireModel: "gpt-6.3-astra", DisplayName: "GPT-6.3-Astra"},
			},
			CreatedAt: now, UpdatedAt: now, LastUsedAt: now.Add(-6 * time.Minute),
		},
		{
			ID: "codex-nocred", Label: "Codex Missing Cred", Email: "nocred.secret@corp.test",
			Status: "ready", CredentialRef: "codex/nocred/ref", CredentialConfigured: false,
			CreatedAt: now, UpdatedAt: now, LastUsedAt: now.Add(-7 * time.Minute),
		},
	}
	for _, account := range codexAccounts {
		if err := fixture.database.UpsertCodexAccount(fixture.ctx, account); err != nil {
			t.Fatal(err)
		}
	}

	// Seed 3 same-name GPT-6.3-Astra managed models, 1 removed-account model,
	// 1 workspace-default Codex model, and 1 agy_native model (must NOT fabricate 1:1 Agy binding).
	models := []domain.Model{
		{
			ID: domain.OfficialCodexModelID("codex-a", "gpt-6.3-astra"), DisplayName: "GPT-6.3-Astra",
			ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
			CodexAccountID: "codex-a", Backend: "codex", WireModel: "gpt-6.3-astra", WireAPI: "responses",
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: domain.OfficialCodexModelID("codex-b", "gpt-6.3-astra"), DisplayName: "GPT-6.3-Astra",
			ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
			CodexAccountID: "codex-b", Backend: "codex", WireModel: "gpt-6.3-astra", WireAPI: "responses",
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: domain.OfficialCodexModelID("codex-disabled", "gpt-6.3-astra"), DisplayName: "GPT-6.3-Astra",
			ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
			CodexAccountID: "codex-disabled", Backend: "codex", WireModel: "gpt-6.3-astra", WireAPI: "responses",
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: domain.OfficialCodexModelID("codex-removed", "gpt-6.3-astra"), DisplayName: "GPT-6.3-Astra",
			ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
			CodexAccountID: "codex-removed", Backend: "codex", WireModel: "gpt-6.3-astra", WireAPI: "responses",
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: domain.WorkspaceCodexModelID("ws-local", "gpt-6.3-astra"), DisplayName: "GPT-6.3-Astra",
			ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
			CodexAccountID: "", Backend: "codex", WireModel: "gpt-6.3-astra", WireAPI: "responses",
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: domain.AgyNativeModelID("gemini-4-neon-high"), DisplayName: "Antigravity CLI / gemini-4-neon-high",
			ProviderID: domain.AgyNativeProviderID, Source: domain.ModelSourceAgyNative,
			Backend: "agy", WireModel: "gemini-4-neon-high", WireAPI: "acp",
			CreatedAt: now, UpdatedAt: now,
		},
	}
	for _, model := range models {
		if err := fixture.database.UpsertModel(fixture.ctx, model); err != nil {
			t.Fatal(err)
		}
	}

	// Seed synthetic Agy accounts: ready with fresh cache, ready without cache,
	// missing credential, pending deletion (filtered), and soft-deleted (filtered).
	seedAgy := func(id, email, label string, withCred bool) domain.AgyAccount {
		t.Helper()
		item := domain.AgyAccount{
			ID: id, Email: email, Label: label, Status: domain.AgyAccountActive,
			CredentialRef: "agy-account/" + id + "/token", CredentialConfigured: withCred,
			CreatedAt: now, UpdatedAt: now,
		}
		if withCred {
			token := fmt.Sprintf(`{"token":{"access_token":"agy-access-secret-%s","refresh_token":"agy-refresh-secret-%s","token_type":"Bearer","expiry":"2027-12-04T10:00:00Z"},"auth_method":"oauth-personal","id_token_email":%q}`, id, id, email)
			if err := vault.PutAgyCredential(item.CredentialRef, token); err != nil {
				t.Fatal(err)
			}
		}
		if err := fixture.database.InsertAgyAccount(fixture.ctx, item); err != nil {
			t.Fatal(err)
		}
		return item
	}
	agyA := seedAgy("agy-a", "agya.secret@corp.test", "Agy Primary", true)
	_ = seedAgy("agy-b", "agyb.secret@corp.test", "agyb.secret@corp.test", true)
	_ = seedAgy("agy-nocred", "agynocred.secret@corp.test", "Agy No Cred", false)
	agyPending := seedAgy("agy-pending", "agypending.secret@corp.test", "Agy Pending", false)
	if _, err := fixture.database.MarkAgyAccountForDeletion(fixture.ctx, agyPending.ID); err != nil {
		t.Fatal(err)
	}
	agyDeleted := seedAgy("agy-deleted", "agydeleted.secret@corp.test", "Agy Deleted", false)
	if _, err := fixture.database.MarkAgyAccountForDeletion(fixture.ctx, agyDeleted.ID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.FinishAgyAccountDeletion(fixture.ctx, agyDeleted.ID); err != nil {
		t.Fatal(err)
	}
	rem80 := 0.80
	agyReset := now.Add(2 * time.Hour)
	if err := fixture.database.SaveAgyLocalUsage(fixture.ctx, domain.AgyLocalUsage{
		Email: agyA.Email,
		Usage: domain.AgyUsage{
			CheckedAt: now.Add(-6 * time.Minute),
			Groups: []domain.AgyUsageGroup{{
				Name:  "Gemini Models",
				FiveH: &domain.AgyUsageWindow{RemainingFraction: &rem80, ResetTime: &agyReset},
			}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Seed synthetic Claude account to confirm backward compatibility + redaction.
	claudeAcc := domain.ClaudeAccount{
		ID: "claude-a", Label: "Claude Primary", Email: "claude.secret@corp.test",
		OrgName: "Secret Claude Org", Status: "ready",
		CredentialRef: "claude-account/claude-a/token", CredentialConfigured: true,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := vault.PutClaudeCredential(claudeAcc.CredentialRef, `{"claudeAiOauth":{"accessToken":"claude-access-secret","refreshToken":"claude-refresh-secret","expiresAt":4102444800000}}`); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.InsertClaudeAccount(fixture.ctx, claudeAcc); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.UpdateClaudeAccountUsage(fixture.ctx, claudeAcc.ID, nil, "claude raw err /secret/path", "", now.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}

	rawCatalog, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "aha_model", json.RawMessage(`{"action":"catalog"}`))
	if err != nil {
		t.Fatalf("aha_model catalog failed: %v", err)
	}
	if remoteRefreshHits.Load() != 0 {
		t.Fatalf("catalog triggered %d remote refresh requests; must be read-only", remoteRefreshHits.Load())
	}
	if localTokenReadHits.Load() != 0 {
		t.Fatalf("catalog read local host token %d times; must only reuse stored data", localTokenReadHits.Load())
	}

	// Strict nested serialization redaction check against all planted secrets/emails/errors/paths.
	forbiddenSubstrings := []string{
		"alpha.secret@corp.test", "beta.secret@corp.test", "stale.secret@corp.test",
		"reset.secret@corp.test", "err.secret@corp.test", "disabled.secret@corp.test",
		"nocred.secret@corp.test", "agya.secret@corp.test", "agyb.secret@corp.test",
		"agynocred.secret@corp.test", "agypending.secret@corp.test", "agydeleted.secret@corp.test",
		"claude.secret@corp.test", "acct_secret_alpha", "acct_secret_beta",
		"Secret Claude Org", "sk-codex-raw-secret", "agy-access-secret", "agy-refresh-secret",
		"claude-access-secret", "claude-refresh-secret", "credential_ref",
		"usage_error", "models_error", "proxy_enabled", "/srv/private/proxy", "/etc/secret/path",
		"claude raw err", `"email"`, `"org_name"`,
	}
	for _, secret := range forbiddenSubstrings {
		if strings.Contains(rawCatalog, secret) {
			t.Fatalf("catalog JSON leaked sensitive string %q:\n%s", secret, rawCatalog)
		}
	}

	var decoded petCatalogResponseExpect
	if err := json.Unmarshal([]byte(rawCatalog), &decoded); err != nil {
		t.Fatalf("decode catalog: %v\n%s", err, rawCatalog)
	}

	// Verify models expose real codex_account_id bindings, distinguish managed vs workspace,
	// reflect removed/unavailable bindings, and never fabricate 1:1 Agy account bindings.
	modelsByID := map[string]petCatalogModelExpect{}
	for _, m := range decoded.Models {
		modelsByID[m.ID] = m
	}
	checkModel := func(id, wantCodexID, wantMode, wantScope, wantBinding string) {
		t.Helper()
		m, ok := modelsByID[id]
		if !ok {
			t.Fatalf("missing model %s in catalog", id)
		}
		if m.CodexAccountID != wantCodexID || m.AccountMode != wantMode || m.AccountScope != wantScope || m.AccountBindingStatus != wantBinding {
			t.Fatalf("model %s = %+v, want codex_account_id=%q mode=%q scope=%q binding=%q",
				id, m, wantCodexID, wantMode, wantScope, wantBinding)
		}
	}
	checkModel(domain.OfficialCodexModelID("codex-a", "gpt-6.3-astra"), "codex-a", domain.AccountModeManaged, "managed_account", "ready")
	checkModel(domain.OfficialCodexModelID("codex-b", "gpt-6.3-astra"), "codex-b", domain.AccountModeManaged, "managed_account", "ready")
	checkModel(domain.OfficialCodexModelID("codex-disabled", "gpt-6.3-astra"), "codex-disabled", domain.AccountModeManaged, "managed_account", "unavailable")
	checkModel(domain.OfficialCodexModelID("codex-removed", "gpt-6.3-astra"), "codex-removed", domain.AccountModeManaged, "managed_account", "removed")
	checkModel(domain.WorkspaceCodexModelID("ws-local", "gpt-6.3-astra"), "", domain.AccountModeWorkspace, "workspace_default", "")
	checkModel(domain.AgyNativeModelID("gemini-4-neon-high"), "", "", "account_pool_or_workspace", "")

	// Verify no fabricated agy_account_id key appears inside any model object.
	var rawMap map[string]any
	if err := json.Unmarshal([]byte(rawCatalog), &rawMap); err != nil {
		t.Fatal(err)
	}
	for _, entry := range rawMap["models"].([]any) {
		obj := entry.(map[string]any)
		if _, hasAgy := obj["agy_account_id"]; hasAgy {
			t.Fatalf("model fabricated 1:1 agy_account_id: %v", obj)
		}
	}

	// Verify codex_accounts summaries, statuses, safe labels, and quota freshness/unknown rules.
	codexByID := map[string]petCatalogCodexAccountExpect{}
	for _, acc := range decoded.CodexAccounts {
		codexByID[acc.ID] = acc
	}
	if _, exists := codexByID["codex-removed"]; exists {
		t.Fatal("removed codex account must not appear in codex_accounts")
	}
	accA, ok := codexByID["codex-a"]
	if !ok || !accA.Ready || accA.Status != "ready" || accA.Label != "Codex Alpha" {
		t.Fatalf("codex-a = %+v", accA)
	}
	if accA.Quota == nil || accA.Quota.Status != "available" || accA.Quota.Freshness != "fresh" || accA.Quota.RateLimited || len(accA.Quota.Windows) != 1 || accA.Quota.Windows[0].RemainingPercent == nil || *accA.Quota.Windows[0].RemainingPercent != 75 {
		t.Fatalf("codex-a quota = %+v", accA.Quota)
	}
	accB, ok := codexByID["codex-b"]
	if !ok || !accB.Ready || strings.Contains(accB.Label, "@") || accB.Label == "" {
		t.Fatalf("codex-b = %+v", accB)
	}
	if accB.Quota == nil || accB.Quota.Status != "rate_limited" || accB.Quota.Freshness != "fresh" || !accB.Quota.RateLimited || accB.Quota.RateLimitResetAt == "" {
		t.Fatalf("codex-b quota = %+v", accB.Quota)
	}
	accStale, ok := codexByID["codex-expired"]
	if !ok || accStale.Quota == nil || accStale.Quota.Status != "unknown" || accStale.Quota.Freshness != "expired" || len(accStale.Quota.Windows) != 0 {
		t.Fatalf("codex-expired quota = %+v, want unknown/expired without stale windows", accStale.Quota)
	}
	accResetPassed, ok := codexByID["codex-reset-passed"]
	if !ok || accResetPassed.Quota == nil || accResetPassed.Quota.Status != "unknown" || accResetPassed.Quota.Freshness != "expired" || accResetPassed.Quota.RateLimited {
		t.Fatalf("codex-reset-passed quota = %+v, want unknown/expired", accResetPassed.Quota)
	}
	accErrOnly, ok := codexByID["codex-error-only"]
	if !ok || accErrOnly.Quota == nil || accErrOnly.Quota.Status != "unknown" || accErrOnly.Quota.Freshness != "missing" || accErrOnly.Quota.RateLimited {
		t.Fatalf("codex-error-only quota = %+v, must not guess from UsageError", accErrOnly.Quota)
	}
	accDisabled, ok := codexByID["codex-disabled"]
	if !ok || accDisabled.Ready || accDisabled.Status != "unavailable" || accDisabled.UnavailableReason != "disabled" {
		t.Fatalf("codex-disabled = %+v", accDisabled)
	}
	accNoCred, ok := codexByID["codex-nocred"]
	if !ok || accNoCred.Ready || accNoCred.Status != "unavailable" || accNoCred.UnavailableReason != "credential_missing" {
		t.Fatalf("codex-nocred = %+v", accNoCred)
	}

	// Verify agy_accounts summaries, deleted/pending exclusion, email-label redaction, and cached quota.
	agyByID := map[string]petCatalogAgyAccountExpect{}
	for _, acc := range decoded.AgyAccounts {
		agyByID[acc.ID] = acc
	}
	for _, hidden := range []string{"agy-pending", "agy-deleted"} {
		if _, exists := agyByID[hidden]; exists {
			t.Fatalf("deleted or pending agy account %s leaked into catalog", hidden)
		}
	}
	gotAgyA, ok := agyByID["agy-a"]
	if !ok || !gotAgyA.Ready || gotAgyA.Status != "ready" || gotAgyA.Label != "Agy Primary" {
		t.Fatalf("agy-a = %+v", gotAgyA)
	}
	if gotAgyA.Quota == nil || gotAgyA.Quota.Status != "available" || gotAgyA.Quota.Freshness != "fresh" || len(gotAgyA.Quota.Windows) != 1 || gotAgyA.Quota.Windows[0].RemainingPercent == nil || *gotAgyA.Quota.Windows[0].RemainingPercent != 80 {
		t.Fatalf("agy-a quota = %+v", gotAgyA.Quota)
	}
	gotAgyB, ok := agyByID["agy-b"]
	if !ok || !gotAgyB.Ready || strings.Contains(gotAgyB.Label, "@") || gotAgyB.Label == "" {
		t.Fatalf("agy-b = %+v", gotAgyB)
	}
	if gotAgyB.Quota == nil || gotAgyB.Quota.Status != "unknown" || gotAgyB.Quota.Freshness != "missing" {
		t.Fatalf("agy-b quota = %+v, want unknown/missing", gotAgyB.Quota)
	}
	gotAgyNoCred, ok := agyByID["agy-nocred"]
	if !ok || gotAgyNoCred.Ready || gotAgyNoCred.Status != "unavailable" || gotAgyNoCred.UnavailableReason != "credential_missing" {
		t.Fatalf("agy-nocred = %+v", gotAgyNoCred)
	}

	// Verify expired Agy cached quota becomes unknown/expired.
	if err := fixture.database.SaveAgyLocalUsage(fixture.ctx, domain.AgyLocalUsage{
		Email: agyA.Email,
		Usage: domain.AgyUsage{
			CheckedAt: now.Add(-90 * time.Minute),
			Groups: []domain.AgyUsageGroup{{
				Name:  "Gemini Models",
				FiveH: &domain.AgyUsageWindow{RemainingFraction: &rem80, ResetTime: &agyReset},
			}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	expiredRaw, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "aha_model", json.RawMessage(`{"action":"catalog"}`))
	if err != nil {
		t.Fatal(err)
	}
	var expiredDecoded petCatalogResponseExpect
	if err := json.Unmarshal([]byte(expiredRaw), &expiredDecoded); err != nil {
		t.Fatal(err)
	}
	for _, acc := range expiredDecoded.AgyAccounts {
		if acc.ID == "agy-a" {
			if acc.Quota == nil || acc.Quota.Status != "unknown" || acc.Quota.Freshness != "expired" || len(acc.Quota.Windows) != 0 {
				t.Fatalf("expired agy-a quota = %+v, want unknown/expired", acc.Quota)
			}
		}
	}

	// Verify Claude compatibility preserved and error-only quota stays unknown.
	if len(decoded.ClaudeAccounts) != 1 || decoded.ClaudeAccounts[0].ID != "claude-a" || decoded.ClaudeAccounts[0].Status != "ready" || !decoded.ClaudeAccounts[0].Ready {
		t.Fatalf("claude_accounts = %+v", decoded.ClaudeAccounts)
	}
	if decoded.ClaudeAccounts[0].Quota == nil || decoded.ClaudeAccounts[0].Quota.Status != "unknown" || decoded.ClaudeAccounts[0].Quota.Freshness != "missing" {
		t.Fatalf("claude-a error-only quota = %+v, want unknown/missing", decoded.ClaudeAccounts[0].Quota)
	}

	// Verify deleting a previously ready Codex and Agy account removes them from pools
	// and flips the bound model's account_binding_status to removed.
	if err := fixture.database.DeleteCodexAccount(fixture.ctx, "codex-a"); err != nil {
		t.Fatal(err)
	}
	if err := agyMgr.Delete(fixture.ctx, agyA.ID); err != nil {
		t.Fatal(err)
	}
	afterDeleteRaw, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "aha_model", json.RawMessage(`{"action":"catalog"}`))
	if err != nil {
		t.Fatal(err)
	}
	var afterDelete petCatalogResponseExpect
	if err := json.Unmarshal([]byte(afterDeleteRaw), &afterDelete); err != nil {
		t.Fatal(err)
	}
	for _, acc := range afterDelete.CodexAccounts {
		if acc.ID == "codex-a" {
			t.Fatal("deleted codex-a still present in codex_accounts")
		}
	}
	for _, acc := range afterDelete.AgyAccounts {
		if acc.ID == agyA.ID {
			t.Fatal("deleted agy-a still present in agy_accounts")
		}
	}
	foundRemoved := false
	for _, m := range afterDelete.Models {
		if m.ID == domain.OfficialCodexModelID("codex-a", "gpt-6.3-astra") {
			foundRemoved = true
			if m.AccountBindingStatus != "removed" {
				t.Fatalf("after deleting codex-a, binding status = %q, want removed", m.AccountBindingStatus)
			}
		}
	}
	if !foundRemoved {
		t.Fatal("expected model row for deleted codex-a to remain inspectable with removed status")
	}

	// Verify concurrent catalog reads stay race-free and read-only.
	var wg sync.WaitGroup
	errCh := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, callErr := fixture.service.PetModelCatalog(fixture.ctx); callErr != nil {
				errCh <- callErr
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for callErr := range errCh {
		t.Fatalf("concurrent PetModelCatalog error: %v", callErr)
	}

	// Verify permissions: disabling view_tasks blocks catalog even when manage_models is true;
	// enabling view_tasks without manage_models keeps catalog read-only and blocks writes.
	setPerms(false, true)
	if _, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "aha_model", json.RawMessage(`{"action":"catalog"}`)); err == nil {
		t.Fatal("aha_model catalog succeeded without view_tasks permission")
	}
	setPerms(true, false)
	if _, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "aha_model", json.RawMessage(`{"action":"create","input":{"display_name":"X","provider_id":"`+fixture.provider.ID+`","backend":"codex","wire_model":"x"}}`)); err == nil {
		t.Fatal("aha_model create succeeded without manage_models permission")
	}
	// Verify nil AgyAccountManager marks remaining Agy rows unavailable instead of ready.
	fixture.service.SetAgyAccountManager(nil)
	noMgrCatalog, err := fixture.service.PetModelCatalog(fixture.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, acc := range noMgrCatalog.AgyAccounts {
		if acc.Ready || acc.Status != "unavailable" || acc.UnavailableReason != "runtime_unavailable" {
			t.Fatalf("with nil agy manager, agy account = %+v, want unavailable/runtime_unavailable", acc)
		}
	}
}
