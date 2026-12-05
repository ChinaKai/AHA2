package httpapi

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestAgyAccountsAPIIsOwnerOnlyAndDoesNotExposeCredentials(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "aha2.db")
	db, err := store.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	secretStore, err := secrets.Open(filepath.Join(dir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	manager := agyaccount.New(db, secretStore)
	server := httptest.NewServer(New(Config{Store: db, Auth: auth.NewService(db, "setup-test", time.Hour), AgyAccounts: manager}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 3 * time.Second}
	const prefix = "/api/v1/agy-accounts"
	const token = `{"token":{"access_token":"fixture-access-marker","refresh_token":"fixture-refresh-marker","token_type":"Bearer","expiry":"2026-12-04T10:00:00Z"},"auth_method":"oauth-personal","id_token_email":"test@example.test"}`

	call := func(method, endpoint, csrf, body string, status int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+prefix+endpoint, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "fixture-access-marker") || strings.Contains(string(data), "fixture-refresh-marker") ||
			strings.Contains(string(data), "credential_ref") || strings.Contains(string(data), "agy-account/") {
			t.Fatal("HTTP response exposed agy credential material")
		}
		if res.StatusCode != status {
			t.Fatalf("%s %s = %d, want %d", method, endpoint, res.StatusCode, status)
		}
		return data
	}
	body, err := json.Marshal(map[string]string{"json": token, "label": "Synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	call(http.MethodGet, "", "", "", http.StatusUnauthorized)
	csrf := registerOwner(t, client, server.URL)
	call(http.MethodPost, "/import-json", "", string(body), http.StatusForbidden)
	malformed, err := json.Marshal(map[string]string{"json": strings.ReplaceAll(token, `"Bearer"`, `{}`)})
	if err != nil {
		t.Fatal(err)
	}
	result := call(http.MethodPost, "/import-json", csrf, string(malformed), http.StatusBadRequest)
	if !strings.Contains(string(result), "token.token_type must be a non-empty string") {
		t.Fatal("invalid-field response lost its safe diagnostic")
	}
	result = call(http.MethodPost, "/import-json", csrf, string(body), http.StatusCreated)
	var imported struct {
		Account domain.AgyAccount `json:"account"`
	}
	if err := json.Unmarshal(result, &imported); err != nil || imported.Account.ID == "" || imported.Account.Label != "Synthetic" {
		t.Fatal("import did not return account metadata")
	}
	result = call(http.MethodGet, "", csrf, "", http.StatusOK)
	if !strings.Contains(string(result), imported.Account.ID) {
		t.Fatal("imported account missing")
	}
	func() {
		// Hold the same lock a Turn holds. The request deadline makes a
		// regression fail while the lock is still owned by this fixture.
		unlock, err := manager.LockAccount(t.Context(), imported.Account.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		result := call(http.MethodDelete, "/"+imported.Account.ID, csrf, "", http.StatusConflict)
		var conflict struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(result, &conflict); err != nil || conflict.OK || conflict.Error != "agy_account_in_use" {
			t.Fatalf("delete while account is locked returned unexpected conflict: %s", result)
		}
	}()
	call(http.MethodDelete, "/"+imported.Account.ID, csrf, "", http.StatusOK)
	call(http.MethodDelete, "/"+imported.Account.ID, csrf, "", http.StatusNotFound)

	readonly, err := sql.Open("sqlite", dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer readonly.Close()
	var audit string
	if err := readonly.QueryRow(`SELECT group_concat(data_json) FROM audit_events WHERE resource_type='agy_account'`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if audit != "{},{}" && audit != "null,null" {
		t.Fatal("agy account audit records contained unexpected data")
	}
}
