package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

const syntheticLoginToken = `{"token":{"access_token":"fixture-access-marker","refresh_token":"fixture-refresh-marker","token_type":"Bearer","expiry":"2099-01-01T10:00:00Z"},"auth_method":"consumer","id_token_email":"login@example.test"}`

func TestAgyLoginAndLocalImportAPIs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake agy login script uses a POSIX shell")
	}
	dir := t.TempDir()
	db, err := store.Open(t.Context(), filepath.Join(dir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	secretStore, err := secrets.Open(filepath.Join(dir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "agy")
	authURL := "https://accounts.google.com/o/oauth2/v2/auth?client_id=fixture&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback&response_type=code&state=s"
	body := "#!/bin/sh\n" +
		"printf 'Open this URL: %s\\n' '" + authURL + "'\n" +
		"IFS= read -r code\n" +
		"[ \"$code\" = \"fixture-code\" ] || exit 3\n" +
		"printf '%s' '" + syntheticLoginToken + "' > \"$PWD/profile/antigravity-cli/antigravity-oauth-token\"\n" +
		"exit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	manager := agyaccount.New(db, secretStore, nil)
	manager.SetAgyBinary(script)
	manager.SetLocalTokenReader(func() ([]byte, error) { return []byte(syntheticLoginToken), nil })
	server := httptest.NewServer(New(Config{Store: db, Auth: auth.NewService(db, "setup-test", time.Hour), AgyAccounts: manager}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second}

	call := func(method, endpoint, csrf, body string, status int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+endpoint, strings.NewReader(body))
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
		for _, marker := range []string{"fixture-access-marker", "fixture-refresh-marker", "credential_ref", "agy-account/"} {
			if strings.Contains(string(data), marker) {
				t.Fatalf("%s %s exposed credential material", method, endpoint)
			}
		}
		if res.StatusCode != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, endpoint, res.StatusCode, status, data)
		}
		return data
	}

	csrf := registerOwner(t, client, server.URL)
	const prefix = "/api/v1/agy-accounts"
	call(http.MethodPost, prefix+"/login", "", "{}", http.StatusForbidden)
	started := call(http.MethodPost, prefix+"/login", csrf, "{}", http.StatusAccepted)
	var start struct {
		Login agyaccount.Login `json:"login"`
	}
	if err := json.Unmarshal(started, &start); err != nil || start.Login.ID == "" ||
		!strings.Contains(start.Login.AuthURL, "accounts.google.com") {
		t.Fatalf("unexpected login start: %s", started)
	}
	call(http.MethodGet, prefix+"/login/"+start.Login.ID, csrf, "", http.StatusOK)
	call(http.MethodDelete, prefix+"/login/missing", csrf, "", http.StatusNotFound)

	finished := call(http.MethodPost, prefix+"/login/"+start.Login.ID+"/callback", csrf,
		`{"callback_url":"fixture-code","label":"工作账号"}`, http.StatusCreated)
	var result struct {
		Login   agyaccount.Login `json:"login"`
		Account *struct {
			ID    string `json:"id"`
			Email string `json:"email"`
			Label string `json:"label"`
		} `json:"account"`
	}
	if err := json.Unmarshal(finished, &result); err != nil || result.Login.Status != agyaccount.LoginSucceeded ||
		result.Account == nil || result.Account.Email != "login@example.test" || result.Account.Label != "工作账号" {
		t.Fatalf("unexpected login completion: %s", finished)
	}
	call(http.MethodPost, prefix+"/login/"+start.Login.ID+"/callback", csrf, `{"callback_url":"fixture-code"}`, http.StatusConflict)

	listed := call(http.MethodGet, prefix, csrf, "", http.StatusOK)
	if !strings.Contains(string(listed), result.Account.ID) {
		t.Fatal("login account missing from list")
	}

	local := call(http.MethodPost, prefix+"/import-local", csrf, "{}", http.StatusCreated)
	var imported struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
	}
	if err := json.Unmarshal(local, &imported); err != nil || imported.Account.ID != result.Account.ID {
		t.Fatalf("local import did not update the same account: %s", local)
	}

	manager.SetLocalTokenReader(func() ([]byte, error) { return nil, agyaccount.ErrLocalUnavailable })
	call(http.MethodPost, prefix+"/import-local", csrf, "{}", http.StatusConflict)
	manager.SetLocalTokenReader(func() ([]byte, error) { return []byte("{}"), nil })
	call(http.MethodPost, prefix+"/import-local", csrf, "{}", http.StatusBadRequest)
}
