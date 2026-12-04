package codexaccount

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func fakeExistingCredential(t *testing.T, accountID string) map[string]any {
	t.Helper()
	return map[string]any{
		"auth_mode": "chatgpt", "OPENAI_API_KEY": nil,
		"tokens": map[string]any{
			"access_token":  unsignedJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix()}),
			"refresh_token": "existing-refresh-secret",
			"account_id":    accountID,
			"id_token":      unsignedJWT(t, map[string]any{"email": "old@example.test"}),
		},
	}
}

func credentialText(t *testing.T, raw map[string]any) string {
	t.Helper()
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func newValidationManager(t *testing.T, store AccountStore, secrets SecretStore, handler http.HandlerFunc) *Manager {
	t.Helper()
	manager := New(context.Background(), store, secrets, "", "test-codex-binary-unavailable")
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	manager.SetHTTPEndpoints(server.URL+"/oauth/token", server.URL+"/usage", server.URL+"/models")
	return manager
}

func expiredAccessToken(t *testing.T) string {
	t.Helper()
	return unsignedJWT(t, map[string]any{"exp": 1})
}

func refreshTokenFromRequest(request *http.Request) string {
	var payload map[string]string
	_ = json.NewDecoder(request.Body).Decode(&payload)
	return payload["refresh_token"]
}

func existingAccountStore(t *testing.T, credential string) (*fakeAccountStore, *fakeSecretStore, string) {
	t.Helper()
	ref := credentialRef("existing-id")
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{
		"existing-id": {
			ID: "existing-id", AccountID: "acct-1", Email: "old@example.test", Label: "Old",
			Status: "ready", CredentialRef: ref, CredentialConfigured: true,
			CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		},
	}}
	secrets := &fakeSecretStore{items: map[string]string{ref: credential}}
	return store, secrets, ref
}

// M1: a working existing account is never overwritten, and the imported refresh
// token is never touched.
func TestImportExportLeavesUsableExistingAccountAlone(t *testing.T) {
	ctx := context.Background()
	oldCredential := credentialText(t, fakeExistingCredential(t, "acct-1"))
	store, secrets, ref := existingAccountStore(t, oldCredential)
	var tokenCalls atomic.Int32
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/usage":
			_ = json.NewEncoder(writer).Encode(map[string]any{})
		case "/oauth/token":
			tokenCalls.Add(1)
			writer.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(writer).Encode(map[string]string{"error": "invalid_refresh_token"})
		default:
			http.NotFound(writer, request)
		}
	})
	row := fakeExportRow(t, 1)
	row["account_id"] = "acct-1"
	row["access_token"] = expiredAccessToken(t)
	row["refresh_token"] = "invalid-imported-refresh"
	result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
	if err != nil || result.Failed != 1 || result.Results[0].Status != "failed" ||
		result.Results[0].Reason != "already_present" || result.Results[0].ID != "existing-id" {
		t.Fatalf("usable account was not reported as already present: %+v, %v", result, err)
	}
	if tokenCalls.Load() != 0 {
		t.Fatal("imported refresh token was probed for an already usable account")
	}
	if secrets.items[ref] != oldCredential {
		t.Fatal("already-present import changed the existing credential")
	}
}

// M1: when the local access token is stale but the local refresh token rotates,
// the rotated local credential is persisted and the import still does not win.
func TestImportExportRotatesUsableExistingAccountWithoutOverwrite(t *testing.T) {
	ctx := context.Background()
	oldCredential := credentialText(t, fakeExistingCredential(t, "acct-1"))
	store, secrets, ref := existingAccountStore(t, oldCredential)
	var tokenCalls atomic.Int32
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/usage":
			writer.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]string{"code": "token_expired"}})
		case "/oauth/token":
			tokenCalls.Add(1)
			if refreshTokenFromRequest(request) != "existing-refresh-secret" {
				t.Error("unexpected refresh token")
			}
			_ = json.NewEncoder(writer).Encode(map[string]string{
				"access_token": "local-rotated-access", "refresh_token": "local-rotated-refresh",
			})
		default:
			http.NotFound(writer, request)
		}
	})
	row := fakeExportRow(t, 2)
	row["account_id"] = "acct-1"
	row["access_token"] = expiredAccessToken(t)
	row["refresh_token"] = "invalid-imported-refresh"
	result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
	if err != nil || result.Failed != 1 || result.Results[0].Reason != "already_present" || tokenCalls.Load() != 1 {
		t.Fatalf("local refresh was not handled as already present: %+v, %v", result, err)
	}
	stored, err := parseAccountCredentials([]byte(secrets.items[ref]))
	if err != nil || stored.RefreshToken != "local-rotated-refresh" || stored.AccessToken != "local-rotated-access" {
		t.Fatal("rotated local credential was not persisted")
	}
}

// M1: only after the local credential is definitively dead may a refresh of the
// imported credential replace it, and the rotated token is what gets stored.
func TestImportExportReplacesBrokenExistingAccountWithProvenImport(t *testing.T) {
	ctx := context.Background()
	oldCredential := credentialText(t, fakeExistingCredential(t, "acct-1"))
	store, secrets, ref := existingAccountStore(t, oldCredential)
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/usage":
			writer.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]string{"code": "token_expired"}})
		case "/oauth/token":
			if refreshTokenFromRequest(request) == "existing-refresh-secret" {
				writer.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(writer).Encode(map[string]string{"error": "invalid_refresh_token"})
				return
			}
			_ = json.NewEncoder(writer).Encode(map[string]string{
				"access_token": "imported-rotated-access", "refresh_token": "imported-rotated-refresh",
			})
		default:
			http.NotFound(writer, request)
		}
	})
	row := fakeExportRow(t, 3)
	row["account_id"] = "acct-1"
	row["access_token"] = expiredAccessToken(t)
	row["refresh_token"] = "good-imported-refresh"
	result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
	if err != nil || result.Updated != 1 || result.Results[0].ID != "existing-id" {
		t.Fatalf("broken account was not replaced by a verified import: %+v, %v", result, err)
	}
	stored, err := parseAccountCredentials([]byte(secrets.items[ref]))
	if err != nil || stored.RefreshToken != "imported-rotated-refresh" || stored.AccessToken != "imported-rotated-access" {
		t.Fatal("rotated imported credential was not persisted")
	}
}

// M1: a definitive rejection of the imported credential leaves the broken local
// credential byte-for-byte intact.
func TestImportExportKeepsExistingCredentialWhenRefreshTokenRejected(t *testing.T) {
	ctx := context.Background()
	oldCredential := credentialText(t, fakeExistingCredential(t, "acct-1"))
	store, secrets, ref := existingAccountStore(t, oldCredential)
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/usage":
			writer.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]string{"code": "token_expired"}})
		case "/oauth/token":
			writer.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(writer).Encode(map[string]string{
				"error": "invalid_refresh_token", "error_description": "Please sign in again",
			})
		default:
			http.NotFound(writer, request)
		}
	})
	row := fakeExportRow(t, 4)
	row["account_id"] = "acct-1"
	row["access_token"] = expiredAccessToken(t)
	row["refresh_token"] = "invalid-refresh-secret"
	result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
	if err != nil || result.Failed != 1 || result.Results[0].Reason != "invalid_refresh_token" {
		t.Fatalf("invalid refresh token was not rejected: %+v, %v", result, err)
	}
	if secrets.items[ref] != oldCredential {
		t.Fatal("rejected import changed the existing credential bytes")
	}
	encoded, _ := json.Marshal(result)
	if strings.Contains(string(encoded), "invalid-refresh-secret") || strings.Contains(string(encoded), "existing-refresh-secret") {
		t.Fatal("import result leaked token material")
	}
}

// M2: a refresh that resolves to a different account_id must not rewrite A into B.
func TestImportExportRejectsRefreshedIdentityMismatch(t *testing.T) {
	ctx := context.Background()
	oldCredential := credentialText(t, fakeExistingCredential(t, "acct-1"))
	store, secrets, ref := existingAccountStore(t, oldCredential)
	claims := map[string]any{
		"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "acct-other"},
	}
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/usage":
			writer.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]string{"code": "token_expired"}})
		case "/oauth/token":
			if refreshTokenFromRequest(request) == "existing-refresh-secret" {
				writer.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(writer).Encode(map[string]string{"error": "invalid_refresh_token"})
				return
			}
			_ = json.NewEncoder(writer).Encode(map[string]string{
				"access_token": "other-access", "refresh_token": "other-refresh",
				"id_token": unsignedJWT(t, claims),
			})
		default:
			http.NotFound(writer, request)
		}
	})
	row := fakeExportRow(t, 5)
	row["account_id"] = "acct-1"
	row["access_token"] = expiredAccessToken(t)
	row["refresh_token"] = "good-imported-refresh"
	result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
	if err != nil || result.Failed != 1 || result.Results[0].Reason != "identity_mismatch" {
		t.Fatalf("identity mismatch was not rejected: %+v, %v", result, err)
	}
	if secrets.items[ref] != oldCredential {
		t.Fatal("identity mismatch changed the existing credential")
	}
}

func TestImportSingleImportFillsLegacyAccountIDFromRefresh(t *testing.T) {
	ctx := context.Background()
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{
		"legacy-id": {ID: "legacy-id", Email: "legacy@example.test", Status: "ready", CreatedAt: time.Now().UTC()},
	}}
	secrets := &fakeSecretStore{items: map[string]string{}}
	claims := map[string]any{
		"email":                       "legacy@example.test",
		"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "acct-filled"},
	}
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/oauth/token" {
			http.NotFound(writer, request)
			return
		}
		_ = json.NewEncoder(writer).Encode(map[string]string{
			"access_token": "filled-access", "refresh_token": "filled-refresh", "id_token": unsignedJWT(t, claims),
		})
	})
	auth := map[string]any{
		"auth_mode": "chatgpt",
		"tokens": map[string]any{
			"access_token": expiredAccessToken(t), "refresh_token": "legacy-import-refresh",
			"id_token": unsignedJWT(t, map[string]any{"email": "legacy@example.test"}),
		},
	}
	account, err := manager.Import(ctx, mustJSON(auth), "")
	if err != nil {
		t.Fatal(err)
	}
	if account.ID != "legacy-id" || account.AccountID != "acct-filled" {
		t.Fatalf("legacy account id was not filled from the refresh: %+v", account)
	}
}

func TestImportExportDoesNotPersistNewAccountWithInvalidRefreshToken(t *testing.T) {
	ctx := context.Background()
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{}}
	secrets := &fakeSecretStore{items: map[string]string{}}
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/oauth/token" {
			http.NotFound(writer, request)
			return
		}
		writer.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(writer).Encode(map[string]string{
			"error": "invalid_refresh_token", "error_description": "Please sign in again",
		})
	})
	row := fakeExportRow(t, 1)
	row["access_token"] = expiredAccessToken(t)
	row["refresh_token"] = "invalid-refresh-secret"
	result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
	if err != nil || result.Failed != 1 || result.Results[0].Reason != "invalid_refresh_token" {
		t.Fatalf("invalid new account was not rejected: %+v, %v", result, err)
	}
	if len(store.items) != 0 || len(secrets.items) != 0 {
		t.Fatalf("rejected new account wrote data: store=%d secrets=%d", len(store.items), len(secrets.items))
	}
}

func TestImportExportImportsNewAccountWithRefreshedCredentials(t *testing.T) {
	ctx := context.Background()
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{}}
	secrets := &fakeSecretStore{items: map[string]string{}}
	claims := map[string]any{
		"email": "fresh@example.test",
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct-new", "chatgpt_plan_type": "pro",
		},
	}
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/oauth/token" {
			http.NotFound(writer, request)
			return
		}
		_ = json.NewEncoder(writer).Encode(map[string]string{
			"access_token": "fresh-access-value", "refresh_token": "fresh-refresh-value",
			"id_token": unsignedJWT(t, claims),
		})
	})
	row := fakeExportRow(t, 2)
	row["account_id"] = "acct-new"
	row["access_token"] = expiredAccessToken(t)
	row["refresh_token"] = "good-refresh-secret"
	result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "Work")
	if err != nil || result.Imported != 1 || result.Failed != 0 || result.Results[0].Warning != "" {
		t.Fatalf("valid new account was not imported: %+v, %v", result, err)
	}
	account := store.items[result.Results[0].ID]
	if account.AccountID != "acct-new" || account.Email != "fresh@example.test" || account.PlanType != "pro" {
		t.Fatalf("refreshed identity was not persisted: %+v", account)
	}
	stored, err := parseAccountCredentials([]byte(secrets.items[account.CredentialRef]))
	if err != nil || stored.AccessToken != "fresh-access-value" || stored.RefreshToken != "fresh-refresh-value" {
		t.Fatal("refreshed credentials were not persisted")
	}
}

func TestImportExportRefreshesWhenUsageRejectsUnexpiredAccessToken(t *testing.T) {
	ctx := context.Background()
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{}}
	secrets := &fakeSecretStore{items: map[string]string{}}
	var tokenCalls atomic.Int32
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/usage":
			writer.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]string{"code": "token_expired"}})
		case "/oauth/token":
			tokenCalls.Add(1)
			_ = json.NewEncoder(writer).Encode(map[string]string{
				"access_token": "rotated-access", "refresh_token": "rotated-refresh",
			})
		default:
			http.NotFound(writer, request)
		}
	})
	row := fakeExportRow(t, 4)
	row["account_id"] = "acct-4"
	row["refresh_token"] = "good-refresh-secret"
	result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
	if err != nil || result.Imported != 1 || tokenCalls.Load() != 1 {
		t.Fatalf("401 access token did not fall back to refresh: %+v, %v (token calls %d)", result, err, tokenCalls.Load())
	}
	stored, err := parseAccountCredentials([]byte(secrets.items[store.items[result.Results[0].ID].CredentialRef]))
	if err != nil || stored.RefreshToken != "rotated-refresh" {
		t.Fatal("refreshed credentials were not persisted")
	}
}

func TestImportExportReportsUnverifiedWhenServiceUnreachable(t *testing.T) {
	ctx := context.Background()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()

	t.Run("new account is imported with a warning", func(t *testing.T) {
		store := &fakeAccountStore{items: map[string]domain.CodexAccount{}}
		secrets := &fakeSecretStore{items: map[string]string{}}
		manager := New(ctx, store, secrets, "", "test-codex-binary-unavailable")
		manager.SetHTTPEndpoints("http://"+address+"/oauth/token", "http://"+address+"/usage", "")
		row := fakeExportRow(t, 5)
		row["account_id"] = "acct-5"
		row["access_token"] = expiredAccessToken(t)
		row["refresh_token"] = "unreachable-refresh-secret"
		result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
		if err != nil || result.Imported != 1 || result.Results[0].Warning != "unverified" {
			t.Fatalf("unreachable service was not surfaced: %+v, %v", result, err)
		}
	})

	t.Run("existing account is left untouched", func(t *testing.T) {
		ref := credentialRef("existing-id")
		oldCredential := credentialText(t, fakeExistingCredential(t, "acct-1"))
		store := &fakeAccountStore{items: map[string]domain.CodexAccount{
			"existing-id": {
				ID: "existing-id", AccountID: "acct-1", Email: "old@example.test",
				Status: "ready", CredentialRef: ref, CredentialConfigured: true,
				CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
			},
		}}
		secrets := &fakeSecretStore{items: map[string]string{ref: oldCredential}}
		manager := New(ctx, store, secrets, "", "test-codex-binary-unavailable")
		manager.SetHTTPEndpoints("http://"+address+"/oauth/token", "http://"+address+"/usage", "")
		row := fakeExportRow(t, 6)
		row["account_id"] = "acct-1"
		row["access_token"] = expiredAccessToken(t)
		row["refresh_token"] = "unreachable-refresh-secret"
		result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
		if err != nil || result.Failed != 1 || result.Results[0].Reason != "unverified" {
			t.Fatalf("unreachable service did not fail safely: %+v, %v", result, err)
		}
		if secrets.items[ref] != oldCredential {
			t.Fatal("unverified import changed the existing credential bytes")
		}
	})
}

func TestImportExportPartialFailureDoesNotAffectOtherEntries(t *testing.T) {
	ctx := context.Background()
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{}}
	secrets := &fakeSecretStore{items: map[string]string{}}
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/oauth/token" {
			http.NotFound(writer, request)
			return
		}
		if refreshTokenFromRequest(request) != "good-refresh-secret" {
			writer.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(writer).Encode(map[string]string{"error": "invalid_refresh_token"})
			return
		}
		_ = json.NewEncoder(writer).Encode(map[string]string{
			"access_token": "fresh-access-value", "refresh_token": "fresh-refresh-value",
		})
	})
	good := fakeExportRow(t, 7)
	good["account_id"] = "acct-good"
	good["access_token"] = expiredAccessToken(t)
	good["refresh_token"] = "good-refresh-secret"
	bad := fakeExportRow(t, 8)
	bad["account_id"] = "acct-bad"
	bad["access_token"] = expiredAccessToken(t)
	bad["refresh_token"] = "bad-refresh-secret"
	result, err := manager.ImportExport(ctx, mustJSON([]any{good, bad}), "")
	if err != nil || result.Imported != 1 || result.Failed != 1 {
		t.Fatalf("partial import = %+v, %v", result, err)
	}
	if len(store.items) != 1 || len(secrets.items) != 1 {
		t.Fatalf("partial import wrote the wrong rows: store=%d secrets=%d", len(store.items), len(secrets.items))
	}
	encoded, _ := json.Marshal(result)
	for _, token := range []string{"good-refresh-secret", "bad-refresh-secret", "fresh-refresh-value"} {
		if strings.Contains(string(encoded), token) {
			t.Fatalf("import result leaked token %q", token)
		}
	}
}

// S4: repeated account_id or refresh_token rows are rejected before probing so
// the same refresh token can never be consumed twice.
func TestImportExportDeduplicatesRepeatedAccounts(t *testing.T) {
	ctx := context.Background()
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{}}
	secrets := &fakeSecretStore{items: map[string]string{}}
	var tokenCalls atomic.Int32
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/oauth/token" {
			http.NotFound(writer, request)
			return
		}
		tokenCalls.Add(1)
		_ = json.NewEncoder(writer).Encode(map[string]string{
			"access_token": "fresh-access", "refresh_token": "fresh-refresh",
		})
	})
	first := fakeExportRow(t, 9)
	first["account_id"] = "acct-dup"
	first["access_token"] = expiredAccessToken(t)
	first["refresh_token"] = "shared-refresh-secret"
	sameAccount := fakeExportRow(t, 10)
	sameAccount["account_id"] = "acct-dup"
	sameAccount["access_token"] = expiredAccessToken(t)
	sameAccount["refresh_token"] = "other-refresh-secret"
	sameRefresh := fakeExportRow(t, 11)
	sameRefresh["account_id"] = "acct-other"
	sameRefresh["access_token"] = expiredAccessToken(t)
	sameRefresh["refresh_token"] = "shared-refresh-secret"
	result, err := manager.ImportExport(ctx, mustJSON([]any{first, sameAccount, sameRefresh}), "")
	if err != nil || result.Imported != 1 || result.Failed != 2 {
		t.Fatalf("dedup import = %+v, %v", result, err)
	}
	if result.Results[1].Reason != "duplicate" || result.Results[2].Reason != "duplicate" {
		t.Fatalf("duplicates were not reported: %+v", result.Results)
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("duplicate rows consumed refresh tokens: %d calls", tokenCalls.Load())
	}
}

func newBlockingManager(t *testing.T, secrets SecretStore, total, perEntry time.Duration, concurrency int) *Manager {
	t.Helper()
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{}}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		<-request.Context().Done()
	}))
	t.Cleanup(server.Close)
	manager := New(context.Background(), store, secrets, "", "test-codex-binary-unavailable")
	manager.SetHTTPEndpoints(server.URL+"/oauth/token", server.URL+"/usage", server.URL+"/models")
	manager.importValidationTotalTimeout = total
	manager.importValidationTimeout = perEntry
	manager.importValidationConcurrency = concurrency
	return manager
}

// S1: the overall budget expiring marks unfinished probes unverified.
func TestImportValidationTotalBudgetDegradesToUnverified(t *testing.T) {
	ctx := context.Background()
	manager := newBlockingManager(t, &fakeSecretStore{items: map[string]string{}}, 40*time.Millisecond, time.Second, 2)
	first := fakeExportRow(t, 20)
	first["account_id"] = "acct-budget-1"
	second := fakeExportRow(t, 21)
	second["account_id"] = "acct-budget-2"
	result, err := manager.ImportExport(ctx, mustJSON([]any{first, second}), "")
	if err != nil || result.Imported != 2 {
		t.Fatalf("budget import = %+v, %v", result, err)
	}
	for _, entry := range result.Results {
		if entry.Warning != "unverified" {
			t.Fatalf("budget expiry did not degrade to unverified: %+v", entry)
		}
	}
}

// S1: a queued probe still degrades to unverified when the overall budget ends.
func TestImportValidationQueuedProbeDegradesToUnverified(t *testing.T) {
	ctx := context.Background()
	manager := newBlockingManager(t, &fakeSecretStore{items: map[string]string{}}, 40*time.Millisecond, time.Second, 1)
	first := fakeExportRow(t, 22)
	first["account_id"] = "acct-queue-1"
	second := fakeExportRow(t, 23)
	second["account_id"] = "acct-queue-2"
	result, err := manager.ImportExport(ctx, mustJSON([]any{first, second}), "")
	if err != nil || result.Imported != 2 {
		t.Fatalf("queued import = %+v, %v", result, err)
	}
	for _, entry := range result.Results {
		if entry.Warning != "unverified" {
			t.Fatalf("queued probe did not degrade to unverified: %+v", entry)
		}
	}
}

// S1: the per-entry timeout alone also degrades to unverified.
func TestImportValidationPerEntryTimeoutDegradesToUnverified(t *testing.T) {
	ctx := context.Background()
	manager := newBlockingManager(t, &fakeSecretStore{items: map[string]string{}}, time.Second, 30*time.Millisecond, 1)
	row := fakeExportRow(t, 24)
	row["account_id"] = "acct-slow"
	result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
	if err != nil || result.Imported != 1 || result.Results[0].Warning != "unverified" {
		t.Fatalf("per-entry timeout was not surfaced: %+v, %v", result, err)
	}
}

func TestImportSingleAccountRequiresVerifiedCredentials(t *testing.T) {
	ctx := context.Background()
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{}}
	secrets := &fakeSecretStore{items: map[string]string{}}
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(writer).Encode(map[string]string{"error": "invalid_refresh_token"})
	})
	auth := `{"auth_mode":"chatgpt","tokens":{"access_token":"` + expiredAccessToken(t) +
		`","refresh_token":"bad-refresh-secret","account_id":"acct-single"}}`
	if _, err := manager.Import(ctx, []byte(auth), ""); err == nil {
		t.Fatal("single import accepted rejected credentials")
	}
	if len(store.items) != 0 || len(secrets.items) != 0 {
		t.Fatal("single import persisted rejected credentials")
	}
}

// S2: an unreachable service also rejects a single import without writing.
func TestImportSingleAccountUnreachableDoesNotWrite(t *testing.T) {
	ctx := context.Background()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{}}
	secrets := &fakeSecretStore{items: map[string]string{}}
	manager := New(ctx, store, secrets, "", "test-codex-binary-unavailable")
	manager.SetHTTPEndpoints("http://"+address+"/oauth/token", "http://"+address+"/usage", "")
	auth := `{"auth_mode":"chatgpt","tokens":{"access_token":"` + expiredAccessToken(t) +
		`","refresh_token":"unreachable-refresh","account_id":"acct-single"}}`
	if _, err := manager.Import(ctx, []byte(auth), ""); err == nil {
		t.Fatal("single import accepted unverifiable credentials")
	}
	if len(store.items) != 0 || len(secrets.items) != 0 {
		t.Fatal("single import persisted unverifiable credentials")
	}
}

// S3: an inconclusive local usage check must leave the stored credential
// byte-for-byte untouched and must not probe the imported token.
func TestImportExportUnverifiedLocalUsageKeepsCredentialBytes(t *testing.T) {
	ctx := context.Background()
	oldCredential := credentialText(t, fakeExistingCredential(t, "acct-1"))
	store, secrets, ref := existingAccountStore(t, oldCredential)
	var tokenCalls atomic.Int32
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/usage":
			writer.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(writer).Encode(map[string]any{"error": "unavailable"})
		case "/oauth/token":
			tokenCalls.Add(1)
			writer.WriteHeader(http.StatusServiceUnavailable)
		default:
			http.NotFound(writer, request)
		}
	})
	row := fakeExportRow(t, 30)
	row["account_id"] = "acct-1"
	row["access_token"] = expiredAccessToken(t)
	row["refresh_token"] = "imported-refresh-secret"
	result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
	if err != nil || result.Failed != 1 || result.Results[0].Status != "failed" || result.Results[0].Reason != "unverified" {
		t.Fatalf("inconclusive local usage was not reported as unverified: %+v, %v", result, err)
	}
	if secrets.items[ref] != oldCredential {
		t.Fatal("inconclusive local usage changed the existing credential bytes")
	}
	if tokenCalls.Load() != 0 {
		t.Fatal("imported refresh token was probed after an inconclusive local check")
	}
}

// S3: a dead local access token plus an inconclusive local refresh must also
// degrade to unverified without rewriting the stored bytes.
func TestImportExportUnverifiedLocalRefreshKeepsCredentialBytes(t *testing.T) {
	ctx := context.Background()
	oldCredential := credentialText(t, fakeExistingCredential(t, "acct-1"))
	store, secrets, ref := existingAccountStore(t, oldCredential)
	var tokenCalls atomic.Int32
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/usage":
			writer.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]string{"code": "token_expired"}})
		case "/oauth/token":
			tokenCalls.Add(1)
			if token := refreshTokenFromRequest(request); token != "existing-refresh-secret" {
				t.Errorf("unexpected refresh token %q", token)
			}
			writer.WriteHeader(http.StatusServiceUnavailable)
		default:
			http.NotFound(writer, request)
		}
	})
	row := fakeExportRow(t, 31)
	row["account_id"] = "acct-1"
	row["access_token"] = expiredAccessToken(t)
	row["refresh_token"] = "imported-refresh-secret"
	result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
	if err != nil || result.Failed != 1 || result.Results[0].Status != "failed" || result.Results[0].Reason != "unverified" {
		t.Fatalf("inconclusive local refresh was not reported as unverified: %+v, %v", result, err)
	}
	if secrets.items[ref] != oldCredential {
		t.Fatal("inconclusive local refresh changed the existing credential bytes")
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("expected one local refresh attempt, got %d", tokenCalls.Load())
	}
}

// S1: an account created by an OAuth login (or another import) while the probe
// runs must not be overwritten by the probe's "new account" conclusion.
func TestImportExportRejectsAccountCreatedDuringValidation(t *testing.T) {
	ctx := context.Background()
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{}}
	secrets := &fakeSecretStore{items: map[string]string{}}
	inserted := make(chan struct{})
	release := make(chan struct{})
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/oauth/token" {
			http.NotFound(writer, request)
			return
		}
		close(inserted)
		<-release
		_ = json.NewEncoder(writer).Encode(map[string]string{
			"access_token": "imported-rotated-access", "refresh_token": "imported-rotated-refresh",
		})
	})
	row := fakeExportRow(t, 32)
	row["account_id"] = "acct-race"
	row["access_token"] = expiredAccessToken(t)
	row["refresh_token"] = "race-import-refresh"
	type outcome struct {
		result ImportExportResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
		done <- outcome{result: result, err: err}
	}()
	<-inserted
	// Simulate an OAuth login landing the same account mid-validation.
	oauthCredential := fakeExistingCredential(t, "acct-race")
	oauthText := credentialText(t, oauthCredential)
	oauthRef := credentialRef("oauth-fresh")
	if err := store.UpsertCodexAccount(ctx, domain.CodexAccount{
		ID: "oauth-fresh", AccountID: "acct-race", Email: "fresh@example.test",
		Status: "ready", CredentialRef: oauthRef, CredentialConfigured: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := secrets.PutMany(map[string]string{oauthRef: oauthText}); err != nil {
		t.Fatal(err)
	}
	close(release)
	got := <-done
	if got.err != nil {
		t.Fatalf("race import returned an error: %v", got.err)
	}
	if len(got.result.Results) != 1 {
		t.Fatalf("race import returned %d results", len(got.result.Results))
	}
	entry := got.result.Results[0]
	if entry.Status == "imported" || entry.Status == "updated" {
		t.Fatalf("race import overwrote the account created during validation: %+v", entry)
	}
	if entry.Status != "failed" || entry.Reason != "unverified" {
		t.Fatalf("race import did not fail safely: %+v", entry)
	}
	if secrets.items[oauthRef] != oauthText {
		t.Fatal("race import overwrote credentials created during validation")
	}
	if len(store.items) != 1 {
		t.Fatalf("race import wrote an extra account record: %d", len(store.items))
	}
}

// N1: a new-account row whose refresh resolves to a different identity must not
// create a duplicate record under the declared identity.
func TestImportExportRejectsNewAccountIdentityDrift(t *testing.T) {
	ctx := context.Background()
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{}}
	secrets := &fakeSecretStore{items: map[string]string{}}
	claims := map[string]any{
		"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "acct-other"},
	}
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/oauth/token" {
			http.NotFound(writer, request)
			return
		}
		_ = json.NewEncoder(writer).Encode(map[string]string{
			"access_token": "drifted-access", "refresh_token": "drifted-refresh",
			"id_token": unsignedJWT(t, claims),
		})
	})
	row := fakeExportRow(t, 33)
	row["account_id"] = "acct-declared"
	row["access_token"] = expiredAccessToken(t)
	row["refresh_token"] = "declared-refresh"
	result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
	if err != nil || result.Failed != 1 || result.Results[0].Status != "failed" || result.Results[0].Reason != "identity_mismatch" {
		t.Fatalf("new-account identity drift was not rejected: %+v, %v", result, err)
	}
	if len(store.items) != 0 || len(secrets.items) != 0 {
		t.Fatalf("identity drift wrote data: store=%d secrets=%d", len(store.items), len(secrets.items))
	}
}

type contextCheckingStore struct {
	*fakeAccountStore
	upserts atomic.Int32
}

func (s *contextCheckingStore) UpsertCodexAccount(ctx context.Context, item domain.CodexAccount) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.upserts.Add(1)
	return s.fakeAccountStore.UpsertCodexAccount(ctx, item)
}

// S3: a refresh may already have rotated the token before the request is
// cancelled; the save must still complete.
func TestImportSaveSurvivesCanceledRequestContext(t *testing.T) {
	store := &contextCheckingStore{fakeAccountStore: &fakeAccountStore{items: map[string]domain.CodexAccount{}}}
	secrets := &fakeSecretStore{items: map[string]string{}}
	manager := New(context.Background(), store, secrets, "", "test-codex-binary-unavailable")
	row := fakeExportRow(t, 25)
	row["account_id"] = "acct-cancel"
	candidate := parseImportCandidate(1, mustJSON(row))
	raw := map[string]any{
		"auth_mode": "chatgpt",
		"tokens": map[string]any{
			"access_token":  "rotated-access",
			"refresh_token": "rotated-refresh",
			"account_id":    "acct-cancel",
		},
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	entry := manager.applyImportCandidate(cancelled, candidate, importDecision{kind: importDecisionValid, rawOverride: raw}, "")
	if entry.Status != "imported" || store.upserts.Load() != 1 || len(secrets.items) != 1 {
		t.Fatalf("cancelled context lost the rotated credential: entry=%+v upserts=%d secrets=%d", entry, store.upserts.Load(), len(secrets.items))
	}
	stored, err := parseAccountCredentials([]byte(secrets.items[store.items[entry.ID].CredentialRef]))
	if err != nil || stored.RefreshToken != "rotated-refresh" {
		t.Fatal("rotated credential was not persisted after cancellation")
	}
}
