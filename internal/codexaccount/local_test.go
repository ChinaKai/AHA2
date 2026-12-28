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
