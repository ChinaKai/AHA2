package app

import (
	"database/sql"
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
	"github.com/ChinaKai/AHA2/internal/store"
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
	EmailHint           string                 `json:"email_hint"`
	Status              string                 `json:"status"`
	Ready               bool                   `json:"ready"`
	UnavailableReason   string                 `json:"unavailable_reason"`
	AvailableWireModels []string               `json:"available_wire_models"`
	Quota               *petCatalogQuotaExpect `json:"quota"`
}

type petCatalogAgyAccountExpect struct {
	ID                string                 `json:"id"`
	Label             string                 `json:"label"`
	EmailHint         string                 `json:"email_hint"`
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
	setPerms(true, true)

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
	// A named account keeps its name; its address is offered masked, apart.
	if !ok || !accB.Ready || accB.Label != "Codex Beta" || accB.EmailHint != "be***et@corp.test" {
		t.Fatalf("codex-b = %+v", accB)
	}
	if accA.EmailHint != "al***et@corp.test" {
		t.Fatalf("codex-a email hint = %q", accA.EmailHint)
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
	// An account whose label is only its address is told apart by the masked
	// address instead of an opaque "account:<id>"; the hint is not repeated.
	if !ok || !gotAgyB.Ready || gotAgyB.Label != "ag***et@corp.test" || gotAgyB.EmailHint != "" {
		t.Fatalf("agy-b = %+v", gotAgyB)
	}
	if gotAgyA.EmailHint != "ag***et@corp.test" {
		t.Fatalf("agy-a email hint = %q", gotAgyA.EmailHint)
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

	// Verify permissions: all four (view_tasks, manage_models) combinations.
	setPerms(false, false)
	if _, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "aha_model", json.RawMessage(`{"action":"catalog"}`)); err == nil {
		t.Fatal("aha_model catalog succeeded with view_tasks=false manage_models=false")
	}
	setPerms(false, true)
	if _, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "aha_model", json.RawMessage(`{"action":"catalog"}`)); err == nil {
		t.Fatal("aha_model catalog succeeded without view_tasks permission")
	}
	setPerms(true, false)
	viewOnlyRaw, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "aha_model", json.RawMessage(`{"action":"catalog"}`))
	if err != nil {
		t.Fatalf("aha_model catalog failed with view_tasks=true manage_models=false: %v", err)
	}
	var viewOnlyMap map[string]any
	if err := json.Unmarshal([]byte(viewOnlyRaw), &viewOnlyMap); err != nil {
		t.Fatalf("decode view-only catalog: %v", err)
	}
	for _, hiddenKey := range []string{"codex_accounts", "agy_accounts"} {
		if _, exists := viewOnlyMap[hiddenKey]; exists {
			t.Fatalf("view-only catalog disclosed %q without manage_models: %s", hiddenKey, viewOnlyRaw)
		}
	}
	for _, entry := range viewOnlyMap["models"].([]any) {
		obj := entry.(map[string]any)
		for _, hiddenField := range []string{"codex_account_id", "account_mode", "account_scope", "account_binding_status"} {
			if _, exists := obj[hiddenField]; exists {
				t.Fatalf("view-only catalog model disclosed %q without manage_models: %v", hiddenField, obj)
			}
		}
	}
	claudeList, ok := viewOnlyMap["claude_accounts"].([]any)
	if !ok || len(claudeList) != 1 {
		t.Fatalf("view-only catalog lost legacy claude_accounts: %s", viewOnlyRaw)
	}
	claudeObj := claudeList[0].(map[string]any)
	if claudeObj["id"] != "claude-a" || claudeObj["status"] != "ready" {
		t.Fatalf("view-only claude account = %v", claudeObj)
	}
	for _, hiddenField := range []string{"ready", "unavailable_reason", "quota"} {
		if _, exists := claudeObj[hiddenField]; exists {
			t.Fatalf("view-only claude account disclosed %q without manage_models: %v", hiddenField, claudeObj)
		}
	}
	if _, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "aha_model", json.RawMessage(`{"action":"create","input":{"display_name":"X","provider_id":"`+fixture.provider.ID+`","backend":"codex","wire_model":"x"}}`)); err == nil {
		t.Fatal("aha_model create succeeded without manage_models permission")
	}
	// Verify nil AgyAccountManager marks remaining Agy rows unavailable when manage_models is enabled.
	setPerms(true, true)
	fixture.service.SetAgyAccountManager(nil)
	noMgrRaw, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "aha_model", json.RawMessage(`{"action":"catalog"}`))
	if err != nil {
		t.Fatal(err)
	}
	var noMgrCatalog petCatalogResponseExpect
	if err := json.Unmarshal([]byte(noMgrRaw), &noMgrCatalog); err != nil {
		t.Fatal(err)
	}
	if len(noMgrCatalog.AgyAccounts) == 0 {
		t.Fatal("expected remaining Agy accounts when both view_tasks and manage_models are enabled")
	}
	for _, acc := range noMgrCatalog.AgyAccounts {
		if acc.Ready || acc.Status != "unavailable" || acc.UnavailableReason != "runtime_unavailable" {
			t.Fatalf("with nil agy manager, agy account = %+v, want unavailable/runtime_unavailable", acc)
		}
	}
}

func TestPetModelCatalogViewOnlyDoesNotReadNewAccountTables(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "aha2.db")
	database, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	now := time.Now().UTC()
	provider := domain.Provider{
		ID: "provider-iso", Name: "Iso", BaseURL: "https://iso.test/v1", AuthStyle: "bearer",
		CredentialRef: "provider/iso", CredentialConfigured: true, CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-iso", Name: "Iso Env", ProviderID: provider.ID, Backend: "codex", Revision: 1,
		Environment: map[string]string{"OPENAI_MODEL": "gpt-iso"}, SecretRefs: map[string]string{},
		CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-iso", DisplayName: "Iso Model", ProviderID: provider.ID, Source: domain.ModelSourceProvider,
		Backend: "codex", WireModel: "gpt-iso", WireAPI: "responses", DefaultEnvGroupID: envGroup.ID,
		CreatedAt: now, UpdatedAt: now,
	}
	for _, op := range []func() error{
		func() error { return database.UpsertProvider(ctx, provider) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, model) },
	} {
		if err := op(); err != nil {
			t.Fatal(err)
		}
	}
	assistant, err := database.EnsureOwnerAssistant(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateOwnerPetPermissions(ctx, assistant.ID, true, false, false, false, false, false, false, false, now); err != nil {
		t.Fatal(err)
	}
	// Drop the new account/usage tables before creating the Service (no background
	// pet Turns running) so any attempt to read them fails immediately.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `
		PRAGMA busy_timeout = 5000;
		DROP TABLE codex_accounts;
		DROP TABLE agy_accounts;
		DROP TABLE agy_local_usage;
	`); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}
	service := NewService(database, nil, &stubExecutor{})
	t.Cleanup(func() { _ = service.Shutdown(ctx) })
	raw, err := service.PetMCPToolForTask(ctx, petTaskID, "aha_model", json.RawMessage(`{"action":"catalog"}`))
	if err != nil {
		t.Fatalf("view-only catalog failed when new account tables were unavailable: %v", err)
	}
	if strings.Contains(raw, `"codex_accounts"`) || strings.Contains(raw, `"agy_accounts"`) {
		t.Fatalf("view-only catalog exposed new account fields: %s", raw)
	}
	if !strings.Contains(raw, "model-iso") {
		t.Fatalf("view-only catalog lost legacy model: %s", raw)
	}
	// Control check: once manage_models is granted, catalog does query the new tables.
	if err := database.UpdateOwnerPetPermissions(ctx, assistant.ID, true, false, false, false, true, false, false, false, now); err != nil {
		t.Fatal(err)
	}
	if _, err := service.PetMCPToolForTask(ctx, petTaskID, "aha_model", json.RawMessage(`{"action":"catalog"}`)); err == nil {
		t.Fatal("expected catalog with manage_models=true to fail when codex_accounts table is dropped")
	}
}

func TestPetModelCatalogRedactsSensitiveLabelsScopesStatusesAndWireModels(t *testing.T) {
	fixture := newPetTaskFixture(t)
	now := time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC)
	fixture.service.now = func() time.Time { return now }
	vault, err := secrets.Open(filepath.Join(t.TempDir(), "redaction-secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	fixture.service.SetCodexAccountManager(codexaccount.New(fixture.ctx, fixture.database, vault, "", "codex"))
	agyMgr := agyaccount.New(fixture.database, vault, nil)
	agyMgr.SetLocalTokenReader(func() ([]byte, error) { return nil, agyaccount.ErrLocalUnavailable })
	fixture.service.SetAgyAccountManager(agyMgr)
	fixture.service.SetClaudeAccountManager(claudeaccount.New(fixture.ctx, fixture.database, vault, "", nil))

	if _, err := fixture.service.OwnerAssistant(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, PetSettingsInput{
		Enabled: true, ChatModelID: fixture.model.ID, Actions: []string{"walk"},
		IdleMinutes: 5, QuietStart: 22, QuietEnd: 8, HourlyLimit: 2,
		AllowViewTasks: boolPointer(true), AllowManageModels: boolPointer(true),
	}); err != nil {
		t.Fatal(err)
	}

	futureReset := now.Add(30 * time.Minute).Unix()
	sensitiveCodex := []domain.CodexAccount{
		{
			ID: "codex-url", Label: "http://proxyuser:proxypass123@proxy.corp.test:8080/v1",
			Status: "ready", CredentialRef: "codex/url/ref", CredentialConfigured: true,
			UsageUpdatedAt: now.Add(-2 * time.Minute),
			Usage: &domain.CodexUsage{
				RateLimits: []domain.CodexRateLimit{
					{
						ID: "codex", Name: "Codex", Allowed: true,
						PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 20, ResetAt: futureReset},
					},
					{
						ID: "http://scopeuser:scopepass@internal.corp/secret_feature", Name: "secret", Allowed: true,
						PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 10, ResetAt: futureReset},
					},
				},
			},
			AvailableModels: []domain.CodexModelOption{
				{WireModel: "gpt-6.3-astra"},
				{WireModel: "http://baduser:badpass@host/model"},
				{WireModel: "/etc/shadow"},
				{WireModel: "sk-live-wire-secret"},
			},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "codex-unixpath", Label: "/Users/alice/.codex/auth.json",
			Status: "ready", CredentialRef: "codex/unixpath/ref", CredentialConfigured: true,
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "codex-winpath", Label: `C:\Users\alice\AppData\secrets.json`,
			Status: "ready", CredentialRef: "codex/winpath/ref", CredentialConfigured: true,
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "codex-token", Label: "Prod Bearer sk-live-9876543210",
			Status: "error: /srv/internal/token=raw_status_secret", CredentialRef: "codex/token/ref", CredentialConfigured: true,
			CreatedAt: now, UpdatedAt: now,
		},
	}
	for _, acc := range sensitiveCodex {
		if err := fixture.database.UpsertCodexAccount(fixture.ctx, acc); err != nil {
			t.Fatal(err)
		}
	}

	agyDirty := domain.AgyAccount{
		ID: "agy-dirty", Label: "socks5://agyuser:agypass@10.0.0.9:1080", Email: "agy.dirty@corp.test",
		Status: domain.AgyAccountActive, CredentialRef: "agy-account/agy-dirty/token", CredentialConfigured: true,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := vault.PutAgyCredential(agyDirty.CredentialRef, `{"token":{"access_token":"tok","refresh_token":"ref","token_type":"Bearer","expiry":"2027-12-04T10:00:00Z"},"auth_method":"oauth-personal","id_token_email":"agy.dirty@corp.test"}`); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.InsertAgyAccount(fixture.ctx, agyDirty); err != nil {
		t.Fatal(err)
	}

	claudeDirty := domain.ClaudeAccount{
		ID: "claude-dirty", Label: "Home ~/private/claude_key.json", Email: "claude.dirty@corp.test",
		Status: "error: https://claudepass:secret@proxy.internal/err", CredentialRef: "claude-account/claude-dirty/token",
		CredentialConfigured: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := vault.PutClaudeCredential(claudeDirty.CredentialRef, `{"claudeAiOauth":{"accessToken":"tok","refreshToken":"ref","expiresAt":4102444800000}}`); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.InsertClaudeAccount(fixture.ctx, claudeDirty); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.UpdateClaudeAccountUsage(fixture.ctx, claudeDirty.ID, &domain.ClaudeAccountUsage{
		ModelLimits: []domain.ClaudeScopedUsageWindow{
			{DisplayName: "https://claudescope:pass@proxy.local/path", RemainingPercent: 55, ResetsAt: now.Add(time.Hour).Format(time.RFC3339)},
		},
	}, "", "", now.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}

	raw, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "aha_model", json.RawMessage(`{"action":"catalog"}`))
	if err != nil {
		t.Fatalf("catalog failed: %v", err)
	}
	for _, forbidden := range []string{
		"proxyuser", "proxypass123", "proxy.corp.test",
		"scopeuser", "scopepass", "internal.corp", "secret_feature",
		"baduser", "badpass", "/etc/shadow", "sk-live-wire-secret",
		"/Users/alice", ".codex", "auth.json",
		`C:\Users\alice`, "AppData", "secrets.json",
		"sk-live-9876543210", "raw_status_secret", "/srv/internal",
		"agyuser", "agypass", "10.0.0.9", "socks5",
		"~/private", "claude_key.json", "claudepass", "proxy.internal",
		"claudescope", "proxy.local",
	} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("catalog leaked sensitive text %q:\n%s", forbidden, raw)
		}
	}

	var decoded petCatalogResponseExpect
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatal(err)
	}
	codexByID := map[string]petCatalogCodexAccountExpect{}
	for _, acc := range decoded.CodexAccounts {
		codexByID[acc.ID] = acc
	}
	for _, id := range []string{"codex-url", "codex-unixpath", "codex-winpath", "codex-token"} {
		if got := codexByID[id].Label; got != "account:"+id {
			t.Fatalf("%s label = %q, want safe fallback %q", id, got, "account:"+id)
		}
	}
	if got := codexByID["codex-url"].AvailableWireModels; len(got) != 1 || got[0] != "gpt-6.3-astra" {
		t.Fatalf("codex-url available_wire_models = %v, want only safe gpt-6.3-astra", got)
	}
	if codexByID["codex-url"].Quota == nil || len(codexByID["codex-url"].Quota.Windows) != 2 ||
		codexByID["codex-url"].Quota.Windows[1].Scope != "additional_1:primary" {
		t.Fatalf("codex-url quota windows = %+v, want safe fallback scope additional_1:primary", codexByID["codex-url"].Quota)
	}
	if len(decoded.AgyAccounts) != 1 || decoded.AgyAccounts[0].Label != "account:agy-dirty" {
		t.Fatalf("agy-dirty = %+v", decoded.AgyAccounts)
	}
	if len(decoded.ClaudeAccounts) != 1 || decoded.ClaudeAccounts[0].Label != "account:claude-dirty" ||
		decoded.ClaudeAccounts[0].Status != "unavailable" {
		t.Fatalf("claude-dirty = %+v, want safe fallback label and unavailable status", decoded.ClaudeAccounts)
	}
	if decoded.ClaudeAccounts[0].Quota == nil || len(decoded.ClaudeAccounts[0].Quota.Windows) != 1 ||
		decoded.ClaudeAccounts[0].Quota.Windows[0].Scope != "model_1" {
		t.Fatalf("claude-dirty quota = %+v, want safe fallback scope model_1", decoded.ClaudeAccounts[0].Quota)
	}
}

func TestDeriveModelSelectionPreservesExplicitAccountAndWorkspacePriority(t *testing.T) {
	fixture := newPetTaskFixture(t)
	now := fixture.service.now().UTC()
	for _, acc := range []domain.CodexAccount{
		{
			ID: "codex-prio-a", Label: "Prio A", Status: "ready", CredentialConfigured: true,
			AvailableModels: []domain.CodexModelOption{{WireModel: "gpt-prio"}}, CreatedAt: now, UpdatedAt: now, LastUsedAt: now,
		},
		{
			ID: "codex-prio-b", Label: "Prio B", Status: "ready", CredentialConfigured: true,
			AvailableModels: []domain.CodexModelOption{{WireModel: "gpt-prio"}}, CreatedAt: now, UpdatedAt: now, LastUsedAt: now.Add(-time.Minute),
		},
	} {
		if err := fixture.database.UpsertCodexAccount(fixture.ctx, acc); err != nil {
			t.Fatal(err)
		}
	}
	modelA := domain.Model{
		ID: domain.OfficialCodexModelID("codex-prio-a", "gpt-prio"), DisplayName: "GPT Prio",
		ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
		CodexAccountID: "codex-prio-a", Backend: "codex", WireModel: "gpt-prio", WireAPI: "responses",
		CreatedAt: now, UpdatedAt: now,
	}
	modelB := domain.Model{
		ID: domain.OfficialCodexModelID("codex-prio-b", "gpt-prio"), DisplayName: "GPT Prio",
		ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
		CodexAccountID: "codex-prio-b", Backend: "codex", WireModel: "gpt-prio", WireAPI: "responses",
		CreatedAt: now, UpdatedAt: now,
	}
	for _, m := range []domain.Model{modelA, modelB} {
		if err := fixture.database.UpsertModel(fixture.ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	baseManagedA := domain.RuntimeConfigSnapshot{
		Backend: "codex", EnvGroupID: domain.OfficialCodexEnvGroupID, ModelID: modelA.ID,
		WireModel: "gpt-prio", CodexAccountID: "codex-prio-a", AccountMode: domain.AccountModeManaged,
	}
	baseWorkspace := domain.RuntimeConfigSnapshot{
		Backend: "codex", EnvGroupID: domain.OfficialCodexEnvGroupID, ModelID: domain.WorkspaceCodexModelID("ws-1", "gpt-prio"),
		WireModel: "gpt-prio", CodexAccountID: "", AccountMode: domain.AccountModeWorkspace,
	}

	// 1. Explicit codex_account_id overrides model_id's bound account and base account.
	sel, err := fixture.service.deriveModelSelection(fixture.ctx, domain.ModelSourceOfficial, modelA.ID, "", "", "codex-prio-b", "", baseManagedA)
	if err != nil || sel.CodexAccountID != "codex-prio-b" {
		t.Fatalf("explicit account overridden: sel=%+v err=%v", sel, err)
	}

	// 2. Explicit account_mode=workspace overrides model_id's bound account and base account.
	sel, err = fixture.service.deriveModelSelection(fixture.ctx, domain.ModelSourceOfficial, modelB.ID, "", "", "", domain.AccountModeWorkspace, baseManagedA)
	if err != nil || sel.AccountMode != domain.AccountModeWorkspace || sel.CodexAccountID != "" {
		t.Fatalf("explicit workspace mode overridden: sel=%+v err=%v", sel, err)
	}

	// 3. Editing non-model fields on a workspace-login snapshot preserves workspace mode.
	sel, err = fixture.service.deriveModelSelection(fixture.ctx, "", "", "", "", "", "", baseWorkspace)
	if err != nil || sel.AccountMode != domain.AccountModeWorkspace || sel.CodexAccountID != "" || sel.WireModel != "gpt-prio" {
		t.Fatalf("workspace snapshot lost workspace mode: sel=%+v err=%v", sel, err)
	}

	// 4. Selecting a model bound to codex-prio-b without explicit account switches from codex-prio-a to codex-prio-b.
	sel, err = fixture.service.deriveModelSelection(fixture.ctx, "", modelB.ID, "", "", "", "", baseManagedA)
	if err != nil || sel.CodexAccountID != "codex-prio-b" {
		t.Fatalf("bound model_id cross-wired to base: sel=%+v err=%v", sel, err)
	}

	// 5. Non-pet ApplyAgentConfig keeps explicit account and explicit workspace priority.
	project := domain.Project{ID: "proj-prio", Name: "Prio", ProjectType: "folder", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	ws := domain.Workspace{
		ID: "ws-prio", ProjectID: project.ID, Name: "WS Prio", Locality: "local", Transport: "native",
		RootPath: t.TempDir(), Health: "ready",
		Capabilities: map[string]any{"codex": map[string]any{
			"status": "ready", "auth_status": "logged_in",
			"models": []domain.CodexModelOption{{WireModel: "gpt-prio", DisplayName: "GPT Prio"}},
		}},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := fixture.database.CreateProject(fixture.ctx, project); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.CreateWorkspace(fixture.ctx, ws); err != nil {
		t.Fatal(err)
	}
	task, err := fixture.service.CreateTask(fixture.ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: ws.ID, Title: "Non-pet prio", Request: "test",
		Isolation: "inplace", Backend: "codex", ModelSource: domain.ModelSourceOfficial,
		CodexAccountID: "codex-prio-a", WireModel: "gpt-prio", ReasoningEffort: "high",
		Filesystem: "workspace-write", Approval: "never", CollaborationMode: "single", MaxAgents: 1, StartMode: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Non-pet switch to workspace mode with modelB still honors explicit workspace mode.
	if _, err := fixture.service.ApplyAgentConfig(fixture.ctx, task.ID, "main", UpdateAgentConfigInput{
		ModelSource: domain.ModelSourceOfficial, ModelID: modelB.ID, AccountMode: domain.AccountModeWorkspace,
	}); err != nil {
		t.Fatalf("non-pet workspace switch failed: %v", err)
	}
	snap := reviewRuntimeSnapshot(t, fixture, task.ID)
	if snap.AccountMode != domain.AccountModeWorkspace || snap.CodexAccountID != "" {
		t.Fatalf("non-pet workspace switch snapshot = %+v", snap)
	}
	// Non-pet switch with modelA + explicit codex-prio-b honors explicit codex-prio-b.
	if _, err := fixture.service.ApplyAgentConfig(fixture.ctx, task.ID, "main", UpdateAgentConfigInput{
		ModelSource: domain.ModelSourceOfficial, ModelID: modelA.ID, CodexAccountID: "codex-prio-b",
	}); err != nil {
		t.Fatalf("non-pet explicit account switch failed: %v", err)
	}
	snap = reviewRuntimeSnapshot(t, fixture, task.ID)
	if snap.AccountMode != domain.AccountModeManaged || snap.CodexAccountID != "codex-prio-b" {
		t.Fatalf("non-pet explicit account switch snapshot = %+v", snap)
	}
}

func TestPetModelCatalogCodexQuotaWindowAttributionAndAdditionalIsolation(t *testing.T) {
	fixture := newPetTaskFixture(t)
	now := time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC)
	fixture.service.now = func() time.Time { return now }
	if _, err := fixture.service.OwnerAssistant(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, PetSettingsInput{
		Enabled: true, ChatModelID: fixture.model.ID, Actions: []string{"walk"},
		IdleMinutes: 5, QuietStart: 22, QuietEnd: 8, HourlyLimit: 2,
		AllowViewTasks: boolPointer(true), AllowManageModels: boolPointer(true),
	}); err != nil {
		t.Fatal(err)
	}

	reset1h := now.Add(1 * time.Hour)
	reset5d := now.Add(5 * 24 * time.Hour)
	reset7d := now.Add(7 * 24 * time.Hour)
	past5m := now.Add(-5 * time.Minute)

	accounts := []domain.CodexAccount{
		{
			ID: "codex-m2-primary-only", Label: "Primary Blocked", Status: "ready", CredentialConfigured: true,
			UsageUpdatedAt: now.Add(-2 * time.Minute),
			Usage: &domain.CodexUsage{RateLimits: []domain.CodexRateLimit{{
				ID: "codex", Name: "Codex", Allowed: false, LimitReached: true,
				PrimaryWindow:   &domain.CodexUsageWindow{UsedPercent: 100, ResetAt: reset1h.Unix()},
				SecondaryWindow: &domain.CodexUsageWindow{UsedPercent: 30, ResetAt: reset5d.Unix()},
			}}},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "codex-m2-secondary-only", Label: "Secondary Blocked", Status: "ready", CredentialConfigured: true,
			UsageUpdatedAt: now.Add(-2 * time.Minute),
			Usage: &domain.CodexUsage{RateLimits: []domain.CodexRateLimit{{
				ID: "codex", Name: "Codex", Allowed: false, LimitReached: true,
				PrimaryWindow:   &domain.CodexUsageWindow{UsedPercent: 20, ResetAt: reset1h.Unix()},
				SecondaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, ResetAt: reset5d.Unix()},
			}}},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "codex-m2-both", Label: "Both Blocked", Status: "ready", CredentialConfigured: true,
			UsageUpdatedAt: now.Add(-2 * time.Minute),
			Usage: &domain.CodexUsage{RateLimits: []domain.CodexRateLimit{{
				ID: "codex", Name: "Codex", Allowed: false, LimitReached: true,
				PrimaryWindow:   &domain.CodexUsageWindow{UsedPercent: 100, ResetAt: reset1h.Unix()},
				SecondaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, ResetAt: reset5d.Unix()},
			}}},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "codex-m2-blocked-expired", Label: "Blocked Expired", Status: "ready", CredentialConfigured: true,
			UsageUpdatedAt: now.Add(-2 * time.Minute),
			Usage: &domain.CodexUsage{RateLimits: []domain.CodexRateLimit{{
				ID: "codex", Name: "Codex", Allowed: false, LimitReached: true,
				PrimaryWindow:   &domain.CodexUsageWindow{UsedPercent: 100, ResetAt: past5m.Unix()},
				SecondaryWindow: &domain.CodexUsageWindow{UsedPercent: 30, ResetAt: reset5d.Unix()},
			}}},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "codex-m2-blocked-missing-reset", Label: "Blocked Missing Reset", Status: "ready", CredentialConfigured: true,
			UsageUpdatedAt: now.Add(-2 * time.Minute),
			Usage: &domain.CodexUsage{RateLimits: []domain.CodexRateLimit{{
				ID: "codex", Name: "Codex", Allowed: false, LimitReached: true,
				PrimaryWindow:   &domain.CodexUsageWindow{UsedPercent: 100, ResetAt: 0},
				SecondaryWindow: &domain.CodexUsageWindow{UsedPercent: 30, ResetAt: reset5d.Unix()},
			}}},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "codex-m2-unattributed", Label: "Unattributed Limit", Status: "ready", CredentialConfigured: true,
			UsageUpdatedAt: now.Add(-2 * time.Minute),
			Usage: &domain.CodexUsage{RateLimits: []domain.CodexRateLimit{{
				ID: "codex", Name: "Codex", Allowed: false, LimitReached: true,
				PrimaryWindow:   &domain.CodexUsageWindow{UsedPercent: 30, ResetAt: reset1h.Unix()},
				SecondaryWindow: &domain.CodexUsageWindow{UsedPercent: 40, ResetAt: reset5d.Unix()},
			}}},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "codex-m2-additional-does-not-pollute-ok", Label: "Additional Limited Only", Status: "ready", CredentialConfigured: true,
			UsageUpdatedAt: now.Add(-2 * time.Minute),
			Usage: &domain.CodexUsage{RateLimits: []domain.CodexRateLimit{
				{
					ID: "codex", Name: "Codex", Allowed: true, LimitReached: false,
					PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 20, ResetAt: reset1h.Unix()},
				},
				{
					ID: "code_review", Name: "Code Review", Allowed: false, LimitReached: true,
					PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, ResetAt: reset5d.Unix()},
				},
				{
					ID: "extra_feature", Name: "Extra", Allowed: false, LimitReached: true,
					PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, ResetAt: reset7d.Unix()},
				},
			}},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "codex-m2-additional-does-not-pollute-reset", Label: "Additional Longer Reset", Status: "ready", CredentialConfigured: true,
			UsageUpdatedAt: now.Add(-2 * time.Minute),
			Usage: &domain.CodexUsage{RateLimits: []domain.CodexRateLimit{
				{
					ID: "codex", Name: "Codex", Allowed: false, LimitReached: true,
					PrimaryWindow:   &domain.CodexUsageWindow{UsedPercent: 100, ResetAt: reset1h.Unix()},
					SecondaryWindow: &domain.CodexUsageWindow{UsedPercent: 30, ResetAt: reset5d.Unix()},
				},
				{
					ID: "extra_feature", Name: "Extra", Allowed: false, LimitReached: true,
					PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, ResetAt: reset7d.Unix()},
				},
			}},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "codex-m2-only-additional", Label: "Only Additional", Status: "ready", CredentialConfigured: true,
			UsageUpdatedAt: now.Add(-2 * time.Minute),
			Usage: &domain.CodexUsage{RateLimits: []domain.CodexRateLimit{
				{
					ID: "code_review", Name: "Code Review", Allowed: true, LimitReached: false,
					PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 10, ResetAt: reset1h.Unix()},
				},
			}},
			CreatedAt: now, UpdatedAt: now,
		},
	}
	for _, acc := range accounts {
		if err := fixture.database.UpsertCodexAccount(fixture.ctx, acc); err != nil {
			t.Fatal(err)
		}
	}

	raw, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "aha_model", json.RawMessage(`{"action":"catalog"}`))
	if err != nil {
		t.Fatal(err)
	}
	var decoded petCatalogResponseExpect
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatal(err)
	}
	byID := map[string]petCatalogCodexAccountExpect{}
	for _, acc := range decoded.CodexAccounts {
		byID[acc.ID] = acc
	}
	findWin := func(q *petCatalogQuotaExpect, scope string) petCatalogQuotaWindowExpect {
		t.Helper()
		for _, w := range q.Windows {
			if w.Scope == scope {
				return w
			}
		}
		t.Fatalf("missing window %q in %+v", scope, q)
		return petCatalogQuotaWindowExpect{}
	}

	// 1. Primary blocked (1h), secondary 30% (5d) -> recovery must be 1h, secondary not rate_limited.
	q := byID["codex-m2-primary-only"].Quota
	if q == nil || q.Status != "rate_limited" || !q.RateLimited || q.RateLimitResetAt != reset1h.Format(time.RFC3339) {
		t.Fatalf("primary-only quota = %+v, want rate_limited reset=%s", q, reset1h.Format(time.RFC3339))
	}
	if w := findWin(q, "codex:primary"); !w.RateLimited || w.RemainingPercent == nil || *w.RemainingPercent != 0 {
		t.Fatalf("primary-only codex:primary = %+v", w)
	}
	if w := findWin(q, "codex:secondary"); w.RateLimited || w.RemainingPercent == nil || *w.RemainingPercent != 70 {
		t.Fatalf("primary-only codex:secondary = %+v, want not rate_limited remaining=70", w)
	}

	// 2. Reverse: primary 20% (1h), secondary blocked (5d) -> recovery must be 5d, primary not rate_limited.
	q = byID["codex-m2-secondary-only"].Quota
	if q == nil || q.Status != "rate_limited" || !q.RateLimited || q.RateLimitResetAt != reset5d.Format(time.RFC3339) {
		t.Fatalf("secondary-only quota = %+v, want rate_limited reset=%s", q, reset5d.Format(time.RFC3339))
	}
	if w := findWin(q, "codex:primary"); w.RateLimited || w.RemainingPercent == nil || *w.RemainingPercent != 80 {
		t.Fatalf("secondary-only codex:primary = %+v, want not rate_limited remaining=80", w)
	}
	if w := findWin(q, "codex:secondary"); !w.RateLimited || w.RemainingPercent == nil || *w.RemainingPercent != 0 {
		t.Fatalf("secondary-only codex:secondary = %+v", w)
	}

	// 3. Both blocked -> recovery must be 5d, both rate_limited.
	q = byID["codex-m2-both"].Quota
	if q == nil || q.Status != "rate_limited" || !q.RateLimited || q.RateLimitResetAt != reset5d.Format(time.RFC3339) {
		t.Fatalf("both-blocked quota = %+v, want rate_limited reset=%s", q, reset5d.Format(time.RFC3339))
	}
	if !findWin(q, "codex:primary").RateLimited || !findWin(q, "codex:secondary").RateLimited {
		t.Fatalf("both-blocked windows = %+v", q.Windows)
	}

	// 4. Blocked primary already past reset_at -> unknown/expired, never misreport available.
	q = byID["codex-m2-blocked-expired"].Quota
	if q == nil || q.Status != "unknown" || q.Freshness != "expired" || q.RateLimited {
		t.Fatalf("blocked-expired quota = %+v, want unknown/expired", q)
	}

	// 5. Blocked primary missing reset_at -> rate_limited with empty reset (must not borrow secondary's 5d).
	q = byID["codex-m2-blocked-missing-reset"].Quota
	if q == nil || q.Status != "rate_limited" || !q.RateLimited || q.RateLimitResetAt != "" {
		t.Fatalf("blocked-missing-reset quota = %+v, want rate_limited with unknown reset", q)
	}
	if findWin(q, "codex:secondary").RateLimited {
		t.Fatalf("blocked-missing-reset secondary wrongly marked rate_limited: %+v", q.Windows)
	}

	// 6. Unattributed limit_reached=true (neither window exhausted) -> rate_limited with empty reset, never available.
	q = byID["codex-m2-unattributed"].Quota
	if q == nil || q.Status != "rate_limited" || !q.RateLimited || q.RateLimitResetAt != "" {
		t.Fatalf("unattributed quota = %+v, want rate_limited with unknown reset", q)
	}
	if findWin(q, "codex:primary").RateLimited || findWin(q, "codex:secondary").RateLimited {
		t.Fatalf("unattributed limit wrongly blamed windows: %+v", q.Windows)
	}

	// 7. Additional limits do not pollute normal codex status or reset time.
	q = byID["codex-m2-additional-does-not-pollute-ok"].Quota
	if q == nil || q.Status != "available" || q.RateLimited || q.RateLimitResetAt != "" {
		t.Fatalf("additional-only-limited polluted codex quota = %+v, want available", q)
	}
	if findWin(q, "codex:primary").RateLimited {
		t.Fatalf("additional limit polluted codex:primary window: %+v", q.Windows)
	}
	if !findWin(q, "code_review:primary").RateLimited || !findWin(q, "additional_1:primary").RateLimited {
		t.Fatalf("expected additional windows to retain own rate_limited flags: %+v", q.Windows)
	}

	q = byID["codex-m2-additional-does-not-pollute-reset"].Quota
	if q == nil || q.Status != "rate_limited" || !q.RateLimited || q.RateLimitResetAt != reset1h.Format(time.RFC3339) {
		t.Fatalf("additional 7d polluted codex 1h reset = %+v", q)
	}

	// 8. Only additional limit present without normal codex limit -> unknown (never misreport available).
	q = byID["codex-m2-only-additional"].Quota
	if q == nil || q.Status != "unknown" {
		t.Fatalf("only-additional quota = %+v, want unknown", q)
	}
}

func TestPetModelCatalogReadinessAndModelBindingQualification(t *testing.T) {
	fixture := newPetTaskFixture(t)
	now := time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC)
	fixture.service.now = func() time.Time { return now }
	vault, err := secrets.Open(filepath.Join(t.TempDir(), "qual-secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	agyMgr := agyaccount.New(fixture.database, vault, nil)
	agyMgr.SetLocalTokenReader(func() ([]byte, error) { return nil, agyaccount.ErrLocalUnavailable })
	fixture.service.SetAgyAccountManager(agyMgr)
	if _, err := fixture.service.OwnerAssistant(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, PetSettingsInput{
		Enabled: true, ChatModelID: fixture.model.ID, Actions: []string{"walk"},
		IdleMinutes: 5, QuietStart: 22, QuietEnd: 8, HourlyLimit: 2,
		AllowViewTasks: boolPointer(true), AllowManageModels: boolPointer(true),
	}); err != nil {
		t.Fatal(err)
	}

	for _, acc := range []domain.CodexAccount{
		{
			ID: "codex-empty-status", Label: "Empty Status", Status: "", CredentialConfigured: true,
			AvailableModels: []domain.CodexModelOption{{WireModel: "gpt-6.3-astra"}}, CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "codex-dropped-model", Label: "Dropped Model", Status: "ready", CredentialConfigured: true,
			AvailableModels: []domain.CodexModelOption{{WireModel: "gpt-other"}}, ModelsUpdatedAt: now,
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "codex-missing-list", Label: "Missing List", Status: "ready", CredentialConfigured: true,
			AvailableModels: nil, CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "codex-refreshed-empty", Label: "Refreshed Empty", Status: "ready", CredentialConfigured: true,
			AvailableModels: []domain.CodexModelOption{}, ModelsUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
		},
	} {
		if err := fixture.database.UpsertCodexAccount(fixture.ctx, acc); err != nil {
			t.Fatal(err)
		}
		if err := fixture.database.UpsertModel(fixture.ctx, domain.Model{
			ID: domain.OfficialCodexModelID(acc.ID, "gpt-6.3-astra"), DisplayName: "GPT-6.3-Astra",
			ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
			CodexAccountID: acc.ID, Backend: "codex", WireModel: "gpt-6.3-astra", WireAPI: "responses",
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Agy accounts: only status="active" passes the SQLite trigger; status="ready" or "" must not be reported ready.
	for _, tc := range []struct{ id, status string }{
		{"agy-nonactive-ready", "ready"},
		{"agy-active-ok", domain.AgyAccountActive},
	} {
		ref := "agy-account/" + tc.id + "/token"
		tok := fmt.Sprintf(`{"token":{"access_token":"tok-%s","refresh_token":"ref","token_type":"Bearer","expiry":"2027-12-04T10:00:00Z"},"auth_method":"oauth-personal","id_token_email":"%s@corp.test"}`, tc.id, tc.id)
		if err := vault.PutAgyCredential(ref, tok); err != nil {
			t.Fatal(err)
		}
		if err := fixture.database.InsertAgyAccount(fixture.ctx, domain.AgyAccount{
			ID: tc.id, Label: tc.id, Email: tc.id + "@corp.test", Status: tc.status,
			CredentialRef: ref, CredentialConfigured: true, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	raw, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "aha_model", json.RawMessage(`{"action":"catalog"}`))
	if err != nil {
		t.Fatal(err)
	}
	var decoded petCatalogResponseExpect
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatal(err)
	}
	codexByID := map[string]petCatalogCodexAccountExpect{}
	for _, acc := range decoded.CodexAccounts {
		codexByID[acc.ID] = acc
	}
	if codexByID["codex-empty-status"].Ready || codexByID["codex-empty-status"].Status != "unavailable" {
		t.Fatalf("codex empty status reported ready: %+v", codexByID["codex-empty-status"])
	}

	modelByID := map[string]petCatalogModelExpect{}
	for _, m := range decoded.Models {
		modelByID[m.ID] = m
	}
	wantBindings := map[string]string{
		"codex-empty-status":    "unavailable",
		"codex-dropped-model":   "unavailable",
		"codex-missing-list":    "unknown",
		"codex-refreshed-empty": "unavailable",
	}
	for accID, want := range wantBindings {
		got := modelByID[domain.OfficialCodexModelID(accID, "gpt-6.3-astra")].AccountBindingStatus
		if got != want {
			t.Fatalf("binding status for %s = %q, want %q", accID, got, want)
		}
	}

	agyByID := map[string]petCatalogAgyAccountExpect{}
	for _, acc := range decoded.AgyAccounts {
		agyByID[acc.ID] = acc
	}
	if agyByID["agy-nonactive-ready"].Ready || agyByID["agy-nonactive-ready"].Status != "unavailable" {
		t.Fatalf("agy non-active status reported ready: %+v", agyByID["agy-nonactive-ready"])
	}
	if !agyByID["agy-active-ok"].Ready || agyByID["agy-active-ok"].Status != "ready" {
		t.Fatalf("agy active status not ready: %+v", agyByID["agy-active-ok"])
	}
}

func TestPetCreateTaskClaudeNativeWireModelOnlyKeepsBaselineBehavior(t *testing.T) {
	fixture, project, workspace := petReviewFixture(t)
	// Baseline 7f1eafcf: claude_native without model_id and without claude_account_id
	// still defaults modelID to assistant.ModelID (a provider model) and fails with
	// model_source_mismatch instead of widening default selection.
	_, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "Claude baseline",
		Request: "baseline check", ModelSource: domain.ModelSourceClaudeNative,
		WireModel: "sonnet", Start: boolPointer(false),
	})
	coded, ok := AsCodedError(err)
	if !ok || coded.Code != ErrCodeModelSourceMismatch {
		t.Fatalf("claude_native wire_model-only error = %v, want baseline code %s", err, ErrCodeModelSourceMismatch)
	}
	if !taskTitleMissing(t, fixture, "Claude baseline") {
		t.Fatal("claude_native baseline mismatch unexpectedly created a Task")
	}
}

// TestPetAccountEmailHintMasksTheAddress pins the masking rule: enough of an
// address survives for the Owner's wording to be matched to an account, and
// never the address, its length, or anything that is not a plain address.
func TestPetAccountEmailHintMasksTheAddress(t *testing.T) {
	for raw, want := range map[string]string{
		"huangxiaoming.t2@gmail.com":       "hu***t2@gmail.com",
		"  Alice.Wong@Example.COM ":        "Al***ng@example.com",
		"abcdef@corp.test":                 "ab***ef@corp.test",
		"abcde@corp.test":                  "a***e@corp.test",
		"abc@corp.test":                    "a***c@corp.test",
		"ab@corp.test":                     "***@corp.test",
		"a@corp.test":                      "***@corp.test",
		"":                                 "",
		"not an email":                     "",
		"Work alice@example.com":           "",
		"alice@example.com bob@corp.test":  "",
		"user:pass@host.example.com":       "",
		"https://alice@example.com/x":      "",
		"alice@secret-vault.example.com":   "",
		"alice@example.com\nINJECTED":      "",
		strings.Repeat("a", 250) + "@x.io": "",
	} {
		got := petSafeEmailHint(raw)
		if got != want {
			t.Fatalf("petSafeEmailHint(%q) = %q, want %q", raw, got, want)
		}
		if trimmed := strings.TrimSpace(raw); got != "" && (strings.EqualFold(got, trimmed) || !strings.Contains(got, "***")) {
			t.Fatalf("petSafeEmailHint(%q) = %q returned the address", raw, got)
		}
	}
	// The masked part does not track the length of what it hides.
	if short, long := petSafeEmailHint("abcdef@corp.test"), petSafeEmailHint("ab"+strings.Repeat("x", 40)+"ef@corp.test"); short != long {
		t.Fatalf("hint length leaks the local part length: %q vs %q", short, long)
	}

	for _, tc := range []struct{ label, email, wantLabel, wantHint string }{
		{"alice.wong@example.com", "alice.wong@example.com", "al***ng@example.com", ""},
		{"alice.wong@example.com", "", "al***ng@example.com", ""},
		{"alice.wong@example.com", "other.name@corp.test", "al***ng@example.com", "ot***me@corp.test"},
		{"Work", "alice.wong@example.com", "Work", "al***ng@example.com"},
		{"Work (alice.wong@example.com)", "alice.wong@example.com", "Work", "al***ng@example.com"},
		{"", "alice.wong@example.com", "account:acct-1", "al***ng@example.com"},
		{"https://user:pw@proxy.test/x", "", "account:acct-1", ""},
		{"token=abc alice.wong@example.com", "", "account:acct-1", ""},
		{"alice.wong@example.com bob@corp.test", "", "account:acct-1", ""},
		{"Work", "not-an-address", "Work", ""},
	} {
		label, hint := petAccountLabelAndHint(tc.label, tc.email, "acct-1")
		if label != tc.wantLabel || hint != tc.wantHint {
			t.Fatalf("petAccountLabelAndHint(%q,%q) = (%q,%q), want (%q,%q)", tc.label, tc.email, label, hint, tc.wantLabel, tc.wantHint)
		}
	}

	// Without manage_models the Claude projection stays as it was: no hint.
	account := domain.ClaudeAccount{ID: "claude-1", Label: "alice.wong@example.com", Email: "alice.wong@example.com", Status: "ready", CredentialConfigured: true}
	if legacy := projectPetClaudeAccount(account, false, time.Now()); legacy.Label != "account:claude-1" || legacy.EmailHint != "" {
		t.Fatalf("legacy claude brief = %+v", legacy)
	}
	if detailed := projectPetClaudeAccount(account, true, time.Now()); detailed.Label != "al***ng@example.com" || detailed.EmailHint != "" {
		t.Fatalf("detailed claude brief = %+v", detailed)
	}
}
