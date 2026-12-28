package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestClaudeDeleteWhileAccountLocked(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	vault, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	account := domain.ClaudeAccount{
		ID: "busy", Label: "Busy", Email: "busy@example.test", Status: "ready",
		CredentialRef: "claude-account/busy/fixture", CredentialConfigured: true,
	}
	if err := db.InsertClaudeAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	if err := vault.PutClaudeCredential(account.CredentialRef, "fixture"); err != nil {
		t.Fatal(err)
	}
	manager := claudeaccount.New(ctx, db, vault, "", nil)
	server := &Server{store: db, claudeAccounts: manager}
	request := func(requestCtx context.Context, handler http.HandlerFunc, method, id string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(requestCtx, method, "/api/v1/claude-accounts/"+id, nil)
		req.SetPathValue("id", id)
		response := httptest.NewRecorder()
		handler(response, req)
		return response
	}

	unlock, err := manager.LockAccount(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer unlock()
		requestCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		response := request(requestCtx, server.deleteClaudeAccount, http.MethodDelete, account.ID)
		if response.Code != http.StatusOK || requestCtx.Err() != nil {
			t.Fatalf("delete waited for the held lock: HTTP %d %s", response.Code, response.Body.String())
		}
		cancel()
		response = request(ctx, server.deleteClaudeAccount, http.MethodDelete, account.ID)
		if response.Code != http.StatusOK {
			t.Fatalf("repeat delete while pending: HTTP %d", response.Code)
		}
		item, err := db.ClaudeAccount(ctx, account.ID)
		if err != nil || !item.DeletionPending {
			t.Fatalf("pending deletion was not committed: %v", err)
		}
		if _, ok := vault.ClaudeCredential(account.CredentialRef); !ok {
			t.Fatal("credential was removed while the lock was held")
		}
		response = request(ctx, server.listClaudeAccounts, http.MethodGet, "")
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"accounts":[]`) {
			t.Fatalf("account was still listed: %s", response.Body.String())
		}
		response = request(ctx, server.refreshClaudeAccount, http.MethodPost, account.ID)
		if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"claude_account_unavailable"`) {
			t.Fatalf("pending deletion allowed refresh: HTTP %d %s", response.Code, response.Body.String())
		}
	}()

	awaitClaudeDeletion(t, db, account.ID)
	if _, ok := vault.ClaudeCredential(account.CredentialRef); ok {
		t.Fatal("credential survived deletion")
	}
	if response := request(ctx, server.deleteClaudeAccount, http.MethodDelete, account.ID); response.Code != http.StatusOK {
		t.Fatalf("repeat delete of tombstone: HTTP %d", response.Code)
	}
	if response := request(ctx, server.deleteClaudeAccount, http.MethodDelete, "missing"); response.Code != http.StatusNotFound {
		t.Fatalf("delete of missing ID: HTTP %d", response.Code)
	}
	cancelledCtx, cancel := context.WithCancel(ctx)
	cancel()
	response := request(cancelledCtx, server.deleteClaudeAccount, http.MethodDelete, "missing")
	if response.Code != http.StatusRequestTimeout || !strings.Contains(response.Body.String(), `"claude_account_cancelled"`) {
		t.Fatalf("delete cancelled before commit: HTTP %d %s", response.Code, response.Body.String())
	}
}

func awaitClaudeDeletion(t *testing.T, db *store.Store, id string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		item, err := db.ClaudeAccount(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if item.Status == domain.ClaudeAccountDeleted {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("background cleanup did not finish after releasing the lock")
}

func TestClaudeAccountsAPIIsOwnerOnlyAndRedacted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses the POSIX CLI fixture")
	}
	ctx, dir := t.Context(), t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("TMPDIR", dir)
	db, err := store.Open(ctx, filepath.Join(dir, "aha.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	vault, err := secrets.Open(filepath.Join(dir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "claude-fixture")
	const credential = `{"claudeAiOauth":{"accessToken":"fixture-private-access","refreshToken":"fixture-private-refresh","expiresAt":4102444800000,"scopes":["user:inference","user:profile"]}}`
	script := `#!/bin/sh
set -eu
case "$*" in
  --version) echo '2.1.337 (Claude Code)';;
  'auth status --json')
    if grep -q rejected .credentials.json; then cat .credentials.json >&2; exit 1; fi
    echo '{"loggedIn":true,"authMethod":"claude.ai","email":"owner@example.test","subscriptionType":"pro"}';;
  'auth login --claudeai')
    echo 'https://claude.ai/oauth/authorize?state=fixture-state'
    IFS= read -r code
    [ "$code" = 'fixture-code#fixture-state' ]
    printf '%s' '` + credential + `' > .credentials.json;;
  *) exit 1;;
esac
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	var limited atomic.Bool
	var usageCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		usageCalls.Add(1)
		if limited.Load() {
			w.Header().Set("Retry-After", "90")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, credential+"sk-ant-fixture")
			return
		}
		_, _ = io.WriteString(w, `{"five_hour":{"utilization":20},"seven_day":{"utilization":31},
			"limits":[{"kind":"weekly_scoped","percent":77,"percent_precise":77.25,"resets_at":"2026-12-11T22:00:00Z",
				"scope":{"model":{"id":"fixture-raw-model-id","display_name":"Fable"}}}]}`)
	}))
	defer upstream.Close()
	manager := claudeaccount.New(ctx, db, vault, binary, nil, claudeaccount.WithUsageEndpoint(upstream.URL), claudeaccount.WithFileLocalStore())
	server := httptest.NewServer(New(Config{Store: db, Auth: auth.NewService(db, "setup-test", time.Hour), ClaudeAccounts: manager}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 8 * time.Second}
	const prefix = "/api/v1/claude-accounts"
	checkLocal := false
	call := func(method, endpoint, csrf, body string, want int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, server.URL+prefix+endpoint, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		if method == "GET" && endpoint == "" {
			req.Header.Set("X-AHA-Check-Local", "1")
		}
		if checkLocal {
			req.Header.Set("X-AHA-Local-Login", "1")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s %s got %d, want %d", method, endpoint, resp.StatusCode, want)
		}
		for _, marker := range []string{"fixture-private", "accessToken", "refreshToken", "claudeAiOauth", "credential_ref", "fixture-code", "sk-ant-", "fixture-raw-model-id", "percent_precise"} {
			if strings.Contains(string(raw), marker) {
				t.Fatalf("%s %s disclosed credential material", method, endpoint)
			}
		}
		return raw
	}
	routes := [][2]string{
		{"GET", ""}, {"POST", "/login"}, {"GET", "/login/example"}, {"POST", "/login/example/callback"},
		{"DELETE", "/login/example"}, {"POST", "/import-local"}, {"POST", "/import-json"}, {"PATCH", "/example"},
		{"POST", "/example/refresh"}, {"DELETE", "/example"},
	}
	for _, route := range routes {
		call(route[0], route[1], "", "{}", http.StatusUnauthorized)
	}
	csrf := registerOwner(t, client, server.URL)
	call("POST", "/import-json", "", credential, http.StatusForbidden)
	call("POST", "/import-local", csrf, "{}", http.StatusConflict)
	if err := os.Mkdir(filepath.Join(dir, ".claude"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".claude", ".credentials.json"), []byte(credential), 0600); err != nil {
		t.Fatal(err)
	}
	var response struct {
		Account  domain.ClaudeAccount   `json:"account"`
		Login    claudeaccount.Login    `json:"login"`
		Accounts []domain.ClaudeAccount `json:"accounts"`
		Local    string                 `json:"local_account_id"`
	}
	if err := json.Unmarshal(call("POST", "/import-local", csrf, "{}", http.StatusOK), &response); err != nil {
		t.Fatal(err)
	}
	id := response.Account.ID
	if id == "" || response.Account.Email != "owner@example.test" || response.Account.Usage == nil || response.Account.UsageUpdatedAt == "" {
		t.Fatal("import did not return account metadata")
	}
	fable := domain.ClaudeScopedUsageWindow{DisplayName: "Fable", Utilization: 77.25, RemainingPercent: 22.75, ResetsAt: "2026-12-11T22:00:00Z"}
	if windows := response.Account.Usage.ModelLimits; len(windows) != 1 || windows[0] != fable {
		t.Fatalf("import did not return the normalized Fable window: %+v", windows)
	}
	lastUpdated := response.Account.UsageUpdatedAt
	call("POST", "/import-json", csrf, strings.Replace(credential, "fixture-private-access", "fixture-private-rejected", 1), http.StatusBadRequest)
	limited.Store(true)
	assertLimited := func(raw []byte) {
		t.Helper()
		var result struct{ Account domain.ClaudeAccount }
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		account := result.Account
		if account.Status != "ready" || account.Usage == nil || account.Usage.FiveHour == nil ||
			account.Usage.FiveHour.RemainingPercent != 80 || account.UsageUpdatedAt != lastUpdated ||
			len(account.Usage.ModelLimits) != 1 || account.Usage.ModelLimits[0] != fable ||
			!strings.Contains(account.UsageError, "90 秒后") {
			t.Fatalf("limited refresh or import lost the saved usage: %+v", account)
		}
	}
	assertLimited(call("POST", "/import-json", csrf, credential, http.StatusOK))
	call("PATCH", "/"+id, csrf, `{"label":"Work account"}`, http.StatusOK)
	assertLimited(call("POST", "/"+id+"/refresh", csrf, "{}", http.StatusOK))
	unlock, err := manager.LockAccount(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer unlock()
		if body := call("POST", "/"+id+"/refresh", csrf, "{}", http.StatusConflict); !strings.Contains(string(body), `"claude_account_in_use"`) {
			t.Fatal("active Turn conflict was not identified")
		}
		if body := call("POST", "/import-json", csrf, credential, http.StatusConflict); !strings.Contains(string(body), `"claude_account_in_use"`) {
			t.Fatal("import waited for the active account")
		}
	}()
	if err := json.Unmarshal(call("GET", "", csrf, "", http.StatusOK), &response); err != nil {
		t.Fatal(err)
	}
	if response.Local != id {
		t.Fatal("missing verified host login")
	}
	if len(response.Accounts) != 1 || response.Accounts[0].ID != id || response.Accounts[0].Label != "Work account" || response.Accounts[0].UsageUpdatedAt != lastUpdated {
		t.Fatal("account import, rename or listing did not preserve metadata")
	}
	if got := usageCalls.Load(); got != 3 {
		t.Fatalf("expected queries only for successful imports and the idle refresh, got %d", got)
	}

	checkLocal = true
	call("POST", "/"+id+"/refresh", "", "{}", http.StatusForbidden)
	assertLimited(call("POST", "/"+id+"/refresh", csrf, "{}", http.StatusOK))
	if usageCalls.Load() != 4 {
		t.Fatal("expected exactly one local refresh")
	}
	checkLocal = false

	readLogin := func(raw []byte) claudeaccount.Login {
		t.Helper()
		response.Login = claudeaccount.Login{}
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		return response.Login
	}
	login := readLogin(call("POST", "/login", csrf, "{}", http.StatusAccepted))
	path := "/login/" + login.ID
	poll := func(want string) claudeaccount.Login {
		t.Helper()
		until := time.Now().Add(5 * time.Second)
		for time.Now().Before(until) {
			current := readLogin(call("GET", path, csrf, "", http.StatusOK))
			if current.Status == want {
				return current
			}
			if current.Status == "failed" {
				t.Fatal("login fixture failed")
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("login did not reach %s", want)
		return claudeaccount.Login{}
	}
	if poll("awaiting_callback").AuthorizationURL == "" {
		t.Fatal("authorization URL missing")
	}
	call("POST", path+"/callback", csrf, `{"callback":"fixture-code#fixture-state"}`, http.StatusAccepted)
	done := poll("succeeded")
	if done.Account == nil || done.Account.ID != id || done.AuthorizationURL != "" {
		t.Fatal("login failed to replace the same account")
	}
	if done.Account.UsageUpdatedAt != lastUpdated || done.Account.UsageError == "" || usageCalls.Load() != 5 {
		t.Fatal("OAuth login should try usage once and preserve the snapshot on rate limit")
	}
	cancelled := readLogin(call("POST", "/login", csrf, "{}", http.StatusAccepted))
	if result := readLogin(call("DELETE", "/login/"+cancelled.ID, csrf, "", http.StatusOK)); result.Status != "cancelled" {
		t.Fatal("cancel did not settle the login")
	}

	login = readLogin(call("POST", "/login", csrf, "{}", http.StatusAccepted))
	path = "/login/" + login.ID
	poll("awaiting_callback")
	unlock, err = manager.LockAccount(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer unlock()
		call("DELETE", "/"+id, csrf, "", http.StatusOK)
		for _, entry := range []struct{ route, body string }{{"/import-local", "{}"}, {"/import-json", credential}} {
			body := call("POST", entry.route, csrf, entry.body, http.StatusConflict)
			if !strings.Contains(string(body), `"error":"claude_account_deletion_pending"`) ||
				!strings.Contains(string(body), "Try again after it finishes.") {
				t.Fatalf("%s did not report a retryable deletion conflict", entry.route)
			}
		}
		call("POST", path+"/callback", csrf, `{"callback":"fixture-code#fixture-state"}`, http.StatusAccepted)
		if failed := poll("failed"); failed.Account != nil || failed.ErrorCode != "claude_account_deletion_pending" ||
			!strings.Contains(failed.Error, "Try again after it finishes.") {
			t.Fatal("OAuth login did not report the pending deletion")
		}
	}()
	awaitClaudeDeletion(t, db, id)
	call("DELETE", "/"+id, csrf, "", http.StatusOK)
	if refs := vault.ClaudeCredentialRefs(); len(refs) != 0 {
		t.Fatal("deleted secret remains")
	}
	if err := json.Unmarshal(call("GET", "", csrf, "", http.StatusOK), &response); err != nil || len(response.Accounts) != 0 {
		t.Fatalf("deleted account appeared in the API list: %v", err)
	}
	if body := call("POST", "/"+id+"/refresh", csrf, "{}", http.StatusNotFound); !strings.Contains(string(body), `"claude_account_unavailable"`) || usageCalls.Load() != 5 {
		t.Fatal("refresh accessed a deleted account")
	}
	login = readLogin(call("POST", "/login", csrf, "{}", http.StatusAccepted))
	path = "/login/" + login.ID
	poll("awaiting_callback")
	call("POST", path+"/callback", csrf, `{"callback":"fixture-code#fixture-state"}`, http.StatusAccepted)
	done = poll("succeeded")
	if done.Account == nil || done.Account.ID == id || done.Account.Email != "owner@example.test" || usageCalls.Load() != 6 {
		t.Fatal("OAuth login after deletion did not create a new account for the same email")
	}
	call("DELETE", "/"+id, csrf, "", http.StatusOK)
	if err := manager.Select(ctx, done.Account.ID); err != nil {
		t.Fatalf("repeated delete affected the replacement account: %v", err)
	}
}
