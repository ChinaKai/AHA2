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

func TestImportExportKeepsExistingCredentialWhenRefreshTokenRejected(t *testing.T) {
	ctx := context.Background()
	credentialRefValue := credentialRef("existing-id")
	oldCredential := credentialText(t, fakeExistingCredential(t, "acct-1"))
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{
		"existing-id": {
			ID: "existing-id", AccountID: "acct-1", Email: "old@example.test", Label: "Old",
			Status: "ready", CredentialRef: credentialRefValue, CredentialConfigured: true,
			CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		},
	}}
	secrets := &fakeSecretStore{items: map[string]string{credentialRefValue: oldCredential}}
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/oauth/token" {
			http.NotFound(writer, request)
			return
		}
		writer.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(writer).Encode(map[string]string{"error": "invalid_refresh_token"})
	})
	row := fakeExportRow(t, 1)
	row["account_id"] = "acct-1"
	row["access_token"] = expiredAccessToken(t)
	row["refresh_token"] = "invalid-refresh-secret"
	result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Failed != 1 || result.Imported != 0 || result.Updated != 0 ||
		result.Results[0].Status != "failed" || result.Results[0].Reason != "invalid_refresh_token" {
		t.Fatalf("invalid refresh token was not rejected: %+v", result)
	}
	if secrets.items[credentialRefValue] != oldCredential {
		t.Fatal("rejected import changed the existing credential bytes")
	}
	if stored := store.items["existing-id"]; stored.Email != "old@example.test" || stored.AccountID != "acct-1" {
		t.Fatalf("rejected import changed the account record: %+v", stored)
	}
	encoded, _ := json.Marshal(result)
	if strings.Contains(string(encoded), "invalid-refresh-secret") || strings.Contains(string(encoded), "existing-refresh-secret") {
		t.Fatal("import result leaked token material")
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
	encoded, _ := json.Marshal(result)
	if strings.Contains(string(encoded), "invalid-refresh-secret") {
		t.Fatal("import result leaked token material")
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
			"access_token":  "fresh-access-value",
			"refresh_token": "fresh-refresh-value",
			"id_token":      unsignedJWT(t, claims),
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

func TestImportExportUpdatesExistingAccountWithVerifiedCredentials(t *testing.T) {
	ctx := context.Background()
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
	manager := newValidationManager(t, store, secrets, func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/oauth/token" {
			http.NotFound(writer, request)
			return
		}
		_ = json.NewEncoder(writer).Encode(map[string]string{
			"access_token": "rotated-access", "refresh_token": "rotated-refresh",
		})
	})
	row := fakeExportRow(t, 3)
	row["account_id"] = "acct-1"
	row["access_token"] = expiredAccessToken(t)
	row["refresh_token"] = "good-refresh-secret"
	result, err := manager.ImportExport(ctx, mustJSON([]any{row}), "")
	if err != nil || result.Updated != 1 || result.Results[0].ID != "existing-id" {
		t.Fatalf("verified update failed: %+v, %v", result, err)
	}
	stored, err := parseAccountCredentials([]byte(secrets.items[ref]))
	if err != nil || stored.RefreshToken != "rotated-refresh" || stored.AccessToken != "rotated-access" {
		t.Fatal("verified update did not rotate credentials")
	}
	if secrets.items[ref] == oldCredential {
		t.Fatal("verified update kept stale credentials")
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
	// Reserve and close a port so connections fail immediately.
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
		var payload map[string]string
		_ = json.NewDecoder(request.Body).Decode(&payload)
		if payload["refresh_token"] != "good-refresh-secret" {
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
