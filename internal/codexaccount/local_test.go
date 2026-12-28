package codexaccount

import (
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestCodexLocalQuotaIdentityAndReadOnly(t *testing.T) {
	m, store, secrets := newVersionTestManager(&fakeVersionSource{version: "0.166.0"}, &fakeClock{now: time.Now()})
	addVersionTestAccount(store, secrets, "a")
	item := store.items["a"]
	item.Email, item.AccountID = "owner@example.test", "team"
	store.items["a"] = item
	items := []domain.CodexAccount{{ID: "wrong", Label: item.Email, AccountID: "team", Email: "other@example.test"}, item}
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	path := filepath.Join(dir, "auth.json")
	if LocalAccountID(items) != "" {
		t.Fatal("missing host login matched")
	}
	write := func(id string) {
		claims := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"owner@example.test"}`))
		data := `{"tokens":{"account_id":"` + id + `","id_token":"x.` + claims + `.x","access_token":"local-fixture","refresh_token":"do-not-rotate"}}`
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("team")
	if LocalAccountID(items) != "a" {
		t.Fatal("failed to match local identity")
	}
	m.SetHTTPEndpoints("https://fixture.invalid/token", "https://fixture.invalid/usage", "https://fixture.invalid/models")
	calls := 0
	m.httpClient.Transport = quotaTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("ChatGPT-Account-Id") != "team" || r.Header.Get("Authorization") != "Bearer local-fixture" || r.Method != "GET" {
			t.Fatal("used wrong identity or attempted renewal")
		}
		if calls == 3 {
			write("other")
		}
		return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader("{}")), Header: make(http.Header)}, nil
	})
	old := secrets.items[item.CredentialRef]
	result, err := m.RefreshFrom(t.Context(), "a", true)
	if err != nil || result.Account.UsageError != "auth" || calls != 2 || secrets.items[item.CredentialRef] != old {
		t.Fatal("unexpected local query or mutation")
	}
	if _, err := m.RefreshFrom(t.Context(), "a", true); !errors.Is(err, ErrLocalChanged) {
		t.Fatal("accepted a stale response")
	}
	if _, err := m.RefreshFrom(t.Context(), "a", true); !errors.Is(err, ErrLocalChanged) || calls != 4 {
		t.Fatal("fell back after login changed")
	}
}

func TestCodexManagedRefreshWithExpiredHostAndStaleLocalHint(t *testing.T) {
	m, store, secrets := newVersionTestManager(&fakeVersionSource{version: "0.177.3"}, &fakeClock{now: time.Now()})
	addVersionTestAccount(store, secrets, "a")
	a := store.items["a"]
	a.Email, a.AccountID, a.CredentialConfigured = "owner@example.test", "team", true
	a.UsageError, a.ModelsError = "auth", "auth"
	store.items[a.ID] = a
	secrets.items[a.CredentialRef] = `{"tokens":{"account_id":"team","access_token":"managed-old","refresh_token":"managed-refresh"}}`
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	path := filepath.Join(dir, "auth.json")
	host := `{"tokens":{"access_token":"host-expired","account_id":"team","id_token":"` + unsignedJWT(t, map[string]any{"email": a.Email, "exp": 1}) + `"}}`
	if err := os.WriteFile(path, []byte(host), 0600); err != nil {
		t.Fatal(err)
	}
	if LocalAccountID([]domain.CodexAccount{a}) != a.ID {
		t.Fatal("missing local badge")
	}
	m.SetHTTPEndpoints("https://fixture.invalid/token", "https://fixture.invalid/usage", "https://fixture.invalid/models")
	renewed := 0
	m.httpClient.Transport = quotaTransport(func(r *http.Request) (*http.Response, error) {
		status, body := 200, `{"rate_limit":{"primary_window":{"used_percent":30}}}`
		switch r.URL.Path {
		case "/token":
			data, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(data), "managed-refresh") {
				t.Fatal("wrong renewal")
			}
			renewed++
			body = `{"access_token":"managed-new"}`
		case "/usage", "/models":
			switch r.Header.Get("Authorization") {
			case "Bearer managed-old":
				status = 401
			case "Bearer managed-new":
			default:
				t.Fatal("queried the host instead of the managed credential")
			}
			if r.URL.Path == "/models" {
				body = `{"models":[{"slug":"fixture","visibility":"list"}]}`
			}
		default:
			t.Fatal("unexpected endpoint")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	for _, local := range []bool{true, false} {
		res, err := m.RefreshFrom(t.Context(), a.ID, local)
		stored := store.items[a.ID]
		if err != nil || renewed != 1 || stored.UsageError != "" || stored.ModelsError != "" || stored.UsageUpdatedAt.IsZero() || stored.ModelsUpdatedAt.IsZero() || stored.Usage == nil || !stored.UsageUpdatedAt.Equal(res.Account.UsageUpdatedAt) {
			t.Fatal("managed refresh or persistence failed")
		}
	}
	if data, _ := os.ReadFile(path); string(data) != host {
		t.Fatal("changed the host")
	}
}
