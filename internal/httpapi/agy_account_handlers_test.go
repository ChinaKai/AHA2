package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/auth"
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
	const token = `{"token":{"access_token":"fixture-access-marker","refresh_token":"fixture-refresh-marker","token_type":"Bearer","expiry":"2099-01-01T10:00:00Z"},"auth_method":"consumer","id_token_email":"test@example.test"}`
	manager := agyaccount.New(db, secretStore, func(context.Context, string) (string, error) { return token, nil })
	// Tests must never read the real login of the user running them.
	var available atomic.Bool
	var hostToken atomic.Value
	hostToken.Store(token)
	var corruptWrites atomic.Bool
	manager.SetLocalTokenReader(func() ([]byte, error) {
		if available.Load() {
			return []byte(hostToken.Load().(string)), nil
		}
		return nil, agyaccount.ErrLocalUnavailable
	})
	manager.SetLocalTokenWriter(func(data []byte) error {
		if corruptWrites.Load() {
			hostToken.Store("fixture-private-detail")
		} else {
			hostToken.Store(string(data))
		}
		return nil
	})
	server := httptest.NewServer(New(Config{Store: db, Auth: auth.NewService(db, "setup-test", time.Hour), AgyAccounts: manager}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 3 * time.Second}
	const prefix = "/api/v1/agy-accounts"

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
			strings.Contains(string(data), "fixture-private-detail") || strings.Contains(string(data), "credential_ref") ||
			strings.Contains(string(data), "access_token") || strings.Contains(string(data), "refresh_token") ||
			strings.Contains(string(data), "agy-account/") {
			t.Fatal("HTTP response exposed agy credential material")
		}
		if res.StatusCode != status {
			t.Fatalf("%s %s = %d, want %d", method, endpoint, res.StatusCode, status)
		}
		return data
	}
	const body = `[{"email":"TEST@example.test","refresh_token":"fixture-refresh-marker"},{"email":"bad","refresh_token":"fixture-refresh-marker"}]`
	call(http.MethodGet, "", "", "", http.StatusUnauthorized)
	call(http.MethodPost, "/local-usage", "", "", http.StatusUnauthorized)
	call(http.MethodPost, "/placeholder/usage", "", "", http.StatusUnauthorized)
	call(http.MethodPost, "/placeholder/switch-local", "", "", http.StatusUnauthorized)
	csrf := registerOwner(t, client, server.URL)
	call(http.MethodPost, "/placeholder/usage", "", "", http.StatusForbidden)
	call(http.MethodPost, "/placeholder/usage", csrf, `{"email":"test@example.test"}`, http.StatusNotFound)
	call(http.MethodPost, "/import-json", "", body, http.StatusForbidden)
	call(http.MethodPost, "/import-local", "", "", http.StatusForbidden)
	call(http.MethodPost, "/import-local", csrf, "", http.StatusConflict)
	call(http.MethodPost, "/local-usage", "", `{"email":"test@example.test"}`, http.StatusForbidden)
	call(http.MethodPost, "/local-usage", csrf, `{"email":"test@example.test"}`, http.StatusConflict)
	call(http.MethodPost, "/local-usage", csrf, strings.Repeat(" ", 4096)+`{"email":"test@example.test"}`, http.StatusBadRequest)
	call(http.MethodPost, "/import-json", csrf, token, http.StatusBadRequest)
	call(http.MethodPost, "/import-json", csrf, "[{", http.StatusBadRequest)
	call(http.MethodPost, "/import-json", csrf, body+strings.Repeat(" ", agyaccount.MaxCockpitBytes), http.StatusRequestEntityTooLarge)

	available.Store(true)
	list := func() agyaccount.LocalLogin {
		t.Helper()
		result := call(http.MethodGet, "", csrf, "", http.StatusOK)
		var catalog struct {
			Local *agyaccount.LocalLogin `json:"local_login"`
		}
		if err := json.Unmarshal(result, &catalog); err != nil || catalog.Local == nil {
			t.Fatal("account list is missing the local login")
		}
		return *catalog.Local
	}
	if local := list(); local.Email != "test@example.test" || local.AccountID != "" || local.ImportHint != "import_local_login" {
		t.Fatal("local login should be listed as unimported")
	}

	result := call(http.MethodPost, "/import-json", csrf, body, http.StatusOK)
	var imported agyaccount.ImportResult
	if err := json.Unmarshal(result, &imported); err != nil || len(imported.Created) != 1 ||
		imported.Created[0].Email != "test@example.test" || len(imported.Failed) != 1 ||
		imported.Failed[0].Reason != "invalid" {
		t.Fatal("import did not return partial success and safe metadata")
	}
	account := imported.Created[0]
	result = call(http.MethodPost, "/import-json", csrf, body, http.StatusOK)
	if err := json.Unmarshal(result, &imported); err != nil || len(imported.Updated) != 1 ||
		imported.Updated[0].ID != account.ID || len(imported.Created) != 0 {
		t.Fatal("re-import did not update the same account")
	}
	result = call(http.MethodGet, "", csrf, "", http.StatusOK)
	if !strings.Contains(string(result), account.ID) || strings.Contains(string(result), "local_import_supported") {
		t.Fatal("incorrect account list")
	}
	if local := list(); local.Email != account.Email || local.AccountID != account.ID || local.ImportHint != "" {
		t.Fatal("local login did not match the imported catalog account")
	}
	func() {
		// Hold the same lock a Turn holds. The request deadline makes a
		// regression fail while the lock is still owned by this fixture.
		unlock, err := manager.LockAccount(t.Context(), account.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		result := call(http.MethodDelete, "/"+account.ID, csrf, "", http.StatusConflict)
		var conflict struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(result, &conflict); err != nil || conflict.OK || conflict.Error != "agy_account_in_use" {
			t.Fatalf("delete while account is locked returned unexpected conflict: %s", result)
		}
	}()
	call(http.MethodDelete, "/"+account.ID, csrf, "", http.StatusOK)
	call(http.MethodDelete, "/"+account.ID, csrf, "", http.StatusNotFound)

	readonly, err := sql.Open("sqlite", dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer readonly.Close()
	var audit string
	if err := readonly.QueryRow(`SELECT group_concat(data_json) FROM audit_events WHERE resource_type='agy_account'`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if audit != "{},{},{}" && audit != "null,null,null" {
		t.Fatal("agy account audit records contained unexpected data")
	}

	targetToken := strings.Replace(token, account.Email, "target@example.test", 1)
	target, _, err := manager.ImportNative(t.Context(), []byte(targetToken), "")
	if err != nil {
		t.Fatal(err)
	}
	switchEndpoint := "/" + target.ID + "/switch-local"
	call(http.MethodPost, switchEndpoint, "", "", http.StatusForbidden)
	if hostToken.Load() != token {
		t.Fatal("the rejected request changed the local login")
	}
	call(http.MethodPost, switchEndpoint, csrf, "", http.StatusBadRequest)
	call(http.MethodPost, switchEndpoint, csrf, `{"source":"other@example.test","target":"target@example.test"}`, http.StatusConflict)
	call(http.MethodPost, switchEndpoint, csrf, `{"source":"test@example.test","target":"other@example.test"}`, http.StatusConflict)
	if hostToken.Load() != token {
		t.Fatal("stale confirmation changed the local login")
	}
	for _, changed := range []bool{true, false} {
		data := call(http.MethodPost, switchEndpoint, csrf, `{"source":"test@example.test","target":"target@example.test"}`, http.StatusOK)
		var switched struct {
			OK bool `json:"ok"`
			agyaccount.LocalSwitch
		}
		if err := json.Unmarshal(data, &switched); err != nil || !switched.OK ||
			switched.LocalLogin.AccountID != target.ID || switched.LocalLogin.Email != target.Email ||
			(switched.SwitchedAt != nil) != changed {
			t.Fatal("switch response is missing safe login metadata or the correct timestamp")
		}
	}
	if local := list(); local.AccountID != target.ID || local.Email != target.Email {
		t.Fatal("the account list did not reflect the new local login")
	}

	original, _, err := manager.ImportNative(t.Context(), []byte(token), "")
	if err != nil {
		t.Fatal(err)
	}
	corruptWrites.Store(true)
	failure := call(http.MethodPost, "/"+original.ID+"/switch-local", csrf, `{"source":"target@example.test","target":"test@example.test"}`, http.StatusInternalServerError)
	var detail struct{ Error, Message string }
	if err := json.Unmarshal(failure, &detail); err != nil || detail.Error != "agy_local_switch_rollback_failed" ||
		!strings.Contains(detail.Message, "sign in again") {
		t.Fatal("rollback failure did not return recovery instructions")
	}
	var count int
	err = readonly.QueryRow(`SELECT count(*) FROM audit_events
		WHERE action IN ('agy_account.switch_local', 'agy_account.switch_local_rollback_failed')
		  AND resource_id IN (?, ?) AND data_json IN ('{}', 'null')`, target.ID, original.ID).Scan(&count)
	if err != nil || count != 2 {
		t.Fatal("switch and rollback failure audit records should contain only safe metadata")
	}
}
