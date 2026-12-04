package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/codexaccount"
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
					len(result.Results) != 2 || result.Results[0].AccountID == "" || result.Results[1].Reason != "missing_id_token" {
					t.Fatalf("unexpected import response: %+v, %v", result, err)
				}
			}
		})
	}
	accounts, err := manager.List(ctx)
	if err != nil || len(accounts) != 1 || accounts[0].Label != "Batch" {
		t.Fatalf("expected one saved account with the supplied label: %v", err)
	}
}
