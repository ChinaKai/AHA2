package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/codexaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestImportCodexAccountsJSONRoute(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(dir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	manager := codexaccount.New(ctx, database, secretStore, "", "test-codex-binary-unavailable")
	validationServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(writer).Encode(map[string]any{})
	}))
	defer validationServer.Close()
	manager.SetHTTPEndpoints(validationServer.URL+"/oauth/token", validationServer.URL+"/usage", validationServer.URL+"/models")
	server := httptest.NewServer(New(Config{
		Store: database, Auth: auth.NewService(database, "setup-test", time.Hour), CodexAccounts: manager,
	}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	url := server.URL + "/api/v1/codex-accounts/import-json"
	const export = `[{"type":"codex","id_token":"fake-id","access_token":"test-access-marker","refresh_token":"test-refresh-marker","account_id":"test-account","email":"codex@example.test","expired":"2020-01-01T00:00:00.000Z"},{"type":"codex"}]`
	payload, err := json.Marshal(map[string]string{"json": export, "label": "Batch"})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		body string
		csrf string
		code int
		want string
	}{
		{"requires CSRF", string(payload), "", http.StatusForbidden, ""},
		{"imports valid row", string(payload), csrf, http.StatusOK, ""},
		{"invalid outer JSON", `{"json":"test-access-marker"`, csrf, http.StatusBadRequest, "invalid_json"},
		{"invalid export JSON", `{"json":"test-access-marker"}`, csrf, http.StatusBadRequest, "invalid_codex_export"},
		{"rejects trailing outer JSON", string(payload) + " {}", csrf, http.StatusBadRequest, "invalid_json"},
		{"rejects oversized chunked request", string(payload) + strings.Repeat(" ", 2<<20), csrf, http.StatusRequestEntityTooLarge, "codex_import_body_too_large"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// An unknown Content-Length exercises the streaming body limit.
			req, err := http.NewRequest(http.MethodPost, url, io.NopCloser(strings.NewReader(test.body)))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", test.csrf)
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			data, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "test-access-marker") || strings.Contains(string(data), "test-refresh-marker") {
				t.Fatal("response leaked credentials")
			}
			if res.StatusCode != test.code {
				t.Fatalf("status = %d, want %d", res.StatusCode, test.code)
			}
			if test.want != "" && !strings.Contains(string(data), `"error":"`+test.want+`"`) {
				t.Fatalf("expected error %q", test.want)
			}
			if res.StatusCode == http.StatusOK {
				var result codexaccount.ImportExportResult
				err := json.Unmarshal(data, &result)
				if err != nil || result.Imported != 1 || result.Updated != 0 || result.Failed != 1 ||
					len(result.Results) != 2 || result.Results[0].ID == "" || result.Results[1].Reason != "missing_id_token" ||
					strings.Contains(string(data), `"account_id"`) {
					t.Fatalf("unexpected import response: %+v, %v", result, err)
				}
			}
		})
	}
	t.Run("imports and updates single auth.json", func(t *testing.T) {
		payload := map[string]string{
			"json":  `{"auth_mode":"chatgpt","tokens":{"access_token":"fake-legacy-access","account_id":"legacy-account"}}`,
			"label": "Legacy",
		}
		var firstID string
		for attempt := 0; attempt < 2; attempt++ {
			res := requestJSON(t, client, http.MethodPost, url, payload, csrf)
			var result codexaccount.ImportExportResult
			decodeResponse(t, res, &result)
			if res.StatusCode != http.StatusOK || len(result.Results) != 1 || result.Results[0].ID == "" {
				t.Fatalf("unexpected single-account result: status=%d result=%+v", res.StatusCode, result)
			}
			if attempt == 0 {
				if result.Imported != 1 || result.Updated != 0 || result.Failed != 0 {
					t.Fatalf("unexpected first import: %+v", result)
				}
				firstID = result.Results[0].ID
				continue
			}
			// The stored credential still answers usage, so the second import must
			// report already_present instead of overwriting it.
			if result.Imported != 0 || result.Updated != 0 || result.Failed != 1 ||
				result.Results[0].Status != "failed" || result.Results[0].Reason != "already_present" ||
				result.Results[0].ID != firstID {
				t.Fatalf("second import did not report already_present: %+v", result)
			}
		}
	})
	accounts, err := manager.List(ctx)
	if err != nil || len(accounts) != 2 || accounts[0].Label != "Legacy" || accounts[1].Label != "Batch" {
		t.Fatalf("expected both saved accounts with the supplied labels: %v", err)
	}
}

func TestCodexHostQuotaOwnerAndIdentity(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	db, err := store.Open(ctx, filepath.Join(dir, "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	item := domain.CodexAccount{ID: "a", Email: "a@example.test", AccountID: "team", Label: "B", Status: "ready", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := db.UpsertCodexAccount(ctx, item); err != nil {
		t.Fatal(err)
	}
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"a@example.test"}`))
	path := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(path, []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"host-fixture","id_token":"x.`+claims+`.x","account_id":"team"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer host-fixture" || r.Header.Get("ChatGPT-Account-Id") != "team" {
			t.Error("wrong identity")
		}
		calls.Add(1)
		switch r.URL.Path {
		case "/usage":
			_, _ = io.WriteString(w, `{"rate_limit":{"primary_window":{"used_percent":12}}}`)
		case "/models":
			_, _ = io.WriteString(w, `{"models":[{"slug":"fixture","visibility":"list"}]}`)
		default:
			t.Error("unexpected renewal")
		}
	}))
	defer upstream.Close()
	m := codexaccount.New(ctx, db, nil, "", filepath.Join(dir, "no-cli"))
	m.SetHTTPEndpoints(upstream.URL+"/token", upstream.URL+"/usage", upstream.URL+"/models")
	server := httptest.NewServer(New(Config{Store: db, Auth: auth.NewService(db, "setup-test", time.Hour), CodexAccounts: m}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	call := func(method, suffix, csrf string, want int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, server.URL+"/api/v1/codex-accounts"+suffix, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("X-AHA-Local-Login", "1")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want || strings.Contains(string(data), "host-fixture") {
			t.Fatalf("unexpected response or disclosure, status %d", res.StatusCode)
		}
		return string(data)
	}
	call("GET", "", "", 401)
	call("POST", "/a/refresh", "", 401)
	csrf := registerOwner(t, client, server.URL)
	call("POST", "/a/refresh", "", 403)
	if !strings.Contains(call("GET", "", csrf, 200), `"local_account_id":"a"`) || calls.Load() != 0 {
		t.Fatal("unexpected identity or automatic quota query")
	}
	call("POST", "/a/refresh", csrf, 200)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	call("POST", "/a/refresh", csrf, 409)
	if calls.Load() != 2 {
		t.Fatal("wrong number of upstream requests")
	}
}
