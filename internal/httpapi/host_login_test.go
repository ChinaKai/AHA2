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
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/codexaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

func hostLoginFixture(t *testing.T) (*Server, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake CLI")
	}
	ctx, dir := t.Context(), t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	db, err := store.Open(ctx, filepath.Join(dir, "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	vault, err := secrets.Open(filepath.Join(dir, "fixture-store"))
	if err != nil {
		t.Fatal(err)
	}
	const email = "target@example.test"
	now := time.Now()
	if err := db.UpsertCodexAccount(ctx, domain.CodexAccount{ID: "c", Email: email, AccountID: "team", CredentialConfigured: true, CredentialRef: "codex-account:c", Label: "Alias", Status: "ready", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertClaudeAccount(ctx, domain.ClaudeAccount{ID: "d", Email: email, OrgName: "Team", Label: "Alias", CredentialConfigured: true, CredentialRef: "claude-account/d/fixture", Status: "ready", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := vault.PutClaudeCredential("claude-account/d/fixture", `{"claudeAiOauth":{"accessToken":"managed-fixture","expiresAt":4102444800000,"scopes":["user:profile"]}}`); err != nil {
		t.Fatal(err)
	}
	if err := vault.PutMany(map[string]string{"codex-account:c": `{"tokens":{"account_id":"team","access_token":"codex-managed"}}`}); err != nil {
		t.Fatal(err)
	}
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"target@example.test","exp":1}`))
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"tokens":{"account_id":"team","access_token":"host-fixture","id_token":"x.`+claims+`.x"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	const script = `#!/bin/sh
set -eu
[ "$*" != --version ] || { echo '2.1.220 (Claude Code)'; exit; }
[ "$PWD" = "$HOME" ] && [ -z "${AHA2_AGENT_API_TOKEN:-}${AHA2_AGENT_API_URL:-}" ] || exit 2
echo private-marker >&2
mode=$(cat mode)
case "$*" in
  login|'auth login --email=target@example.test')
    echo "$*" >> started
    case "$mode" in
      absent|active|unknown-before|wrong-scope)
        if [ "$1" = login ]; then mv fixture-result auth.json; fi
        echo target@example.test > selected ;;
      failed) exit 7 ;;
      wait) touch waiting; sleep 30 ;;
    esac
    echo 'https://example.invalid/?state=private-marker'
    ;;
  app-server|'auth status --json')
    email=target@example.test
    team=team
    org=Team
    case "$mode" in
      absent|active|unknown-before|wrong-scope)
        [ -f selected ] || exit 1
        email=$(cat selected)
        if [ "$email" = a@example.test ]; then team=org-A; org=org-A; fi
        if [ "$mode" = wrong-scope ]; then team=other; org=Other; fi ;;
      wrong) email=other@example.test ;;
      interactive) if [ ! -f started ]; then email=other@example.test; fi ;;
      unknown) email= ;;
    esac
    if [ "$1" = app-server ]; then
      read -r init
      echo '{"id":1,"result":{}}'
      read -r ready
      read -r probe
      case "$probe" in *account/read*refreshToken*false*) ;; *) exit 4 ;; esac
      printf '{"id":2,"result":{"account":{"type":"chatgpt","email":"%s"},"workspaceRouting":{"chatgptAccountId":"%s"}}}\n' "$email" "$team"
    else
      printf '{"loggedIn":true,"authMethod":"claude.ai","email":"%s","orgName":"%s"}\n' "$email" "$org"
    fi
    ;;
  *) exit 9 ;;
esac
`
	binary := filepath.Join(dir, "fixture-cli")
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	quota := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer codex-managed" && r.Header.Get("ChatGPT-Account-Id") == "team" {
			switch r.URL.Path {
			case "/usage":
				_, _ = io.WriteString(w, `{"rate_limit":{"primary_window":{"used_percent":18}}}`)
				return
			case "/models":
				_, _ = io.WriteString(w, `{"models":[{"slug":"fixture","visibility":"list"}]}`)
				return
			}
		}
		if r.URL.Path != "/usage" || r.Header.Get("Authorization") != "Bearer managed-fixture" {
			t.Error("wrong quota source")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"five_hour":{"utilization":17}}`)
	}))
	t.Cleanup(quota.Close)
	s := New(Config{Store: db, Auth: auth.NewService(db, "setup-test", time.Hour),
		CodexAccounts: codexaccount.New(ctx, db, vault, "", binary), ClaudeAccounts: claudeaccount.New(ctx, db, vault, binary, nil, claudeaccount.WithUsageEndpoint(quota.URL+"/usage"))})
	s.codexAccounts.SetHTTPEndpoints(quota.URL+"/token", quota.URL+"/usage", quota.URL+"/models")
	return s, dir
}

func TestHostLoginOwnerFlow(t *testing.T) {
	s, dir := hostLoginFixture(t)
	var desktop atomic.Bool
	s.hostInteractive = desktop.Load
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	host, _ := os.Hostname()
	mode := func(value string) {
		if err := os.WriteFile(filepath.Join(dir, "mode"), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mode("ok")
	csrf := ""
	for _, tc := range []struct{ path, scope string }{{"codex-accounts/c", "team"}, {"claude-accounts/d", "Team"}} {
		endpoint := server.URL + "/api/v1/" + tc.path + "/switch-local"
		body := func(email, action string, confirmed bool) string {
			data, _ := json.Marshal(map[string]any{"host": host, "scope": tc.scope, "email": email, "action": action, "confirmed": confirmed})
			return string(data)
		}
		payload := body("target@example.test", "authorize", true)
		request := func(ctx context.Context, raw, token string) *http.Request {
			req, _ := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", token)
			return req
		}
		call := func(c *http.Client, raw, token string, want int, expect string) {
			t.Helper()
			res, err := c.Do(request(t.Context(), raw, token))
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			data, _ := io.ReadAll(res.Body)
			if res.StatusCode != want || !strings.Contains(string(data), expect) || strings.Contains(string(data), "private-marker") || strings.Contains(string(data), "@example") || strings.Contains(string(data), "fixture") {
				t.Fatalf("%s: bad or unsafe response, status %d, want %d (%s)", tc.path, res.StatusCode, want, expect)
			}
		}
		call(http.DefaultClient, payload, "", 401, "authentication_required")
		if csrf == "" {
			csrf = registerOwner(t, client, server.URL)
		}
		call(client, payload, "", 403, "csrf")
		call(client, body("target@example.test", "authorize", false), csrf, 400, "confirmation_invalid")
		call(client, strings.Replace(payload, "{", `{"command":"other",`, 1), csrf, 400, "confirmation_invalid")
		desktop.Store(false)
		call(client, payload, csrf, 409, "no_desktop")
		call(client, body("target@example.test", "verify", false), csrf, 200, `"verified":true`)
		desktop.Store(true)
		call(client, body("other@example.test", "authorize", true), csrf, 409, "target_changed")
		if _, err := os.Stat(filepath.Join(dir, "started")); !os.IsNotExist(err) {
			t.Fatal("unconfirmed launch")
		}
		confirm := func() string {
			t.Helper()
			resp, err := client.Do(request(t.Context(), body("target@example.test", "preview", false), csrf))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var preview struct{ Confirmation string }
			if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&preview) != nil || preview.Confirmation == "" {
				t.Fatal("missing preview")
			}
			return strings.Replace(payload, "{", `{"confirmation":"`+preview.Confirmation+`",`, 1)
		}
		for _, fail := range []struct{ mode, code string }{{"wrong", "host_login_mismatch"}, {"unknown", "host_login_unknown"}, {"failed", "host_login_failed"}} {
			mode(fail.mode)
			call(client, confirm(), csrf, 409, fail.code)
		}
		mode("wait")
		ctx, cancel := context.WithCancel(t.Context())
		confirmed := confirm()
		done := make(chan error, 1)
		go func() {
			res, err := client.Do(request(ctx, confirmed, csrf))
			if res != nil {
				res.Body.Close()
			}
			done <- err
		}()
		marker := filepath.Join(dir, "waiting")
		for until := time.Now().Add(4 * time.Second); ; {
			if _, err := os.Stat(marker); err == nil {
				break
			}
			if time.Now().After(until) {
				cancel()
				t.Fatal("CLI not started")
			}
			time.Sleep(10 * time.Millisecond)
		}
		call(client, confirmed, csrf, 409, "host_login_busy")
		cancel()
		if <-done == nil {
			t.Fatal("request was not cancelled")
		}
		ctx, stop := context.WithTimeout(t.Context(), 4*time.Second)
		use := s.codexAccounts.UseHostLogin
		if tc.scope == "Team" {
			use = s.claudeAccounts.UseHostLogin
		}
		release, err := use(ctx)
		stop()
		if err != nil {
			t.Fatal("cancel did not release CLI gate")
		}
		// An existing Turn may still be using A. Verification alone keeps
		// its exclusion, but explicit authorization starts without waiting.
		call(client, body("target@example.test", "verify", false), csrf, 409, "host_login_busy")
		mode("ok")
		call(client, confirm(), csrf, 200, `"verified":true`)
		release()
		call(client, confirm(), csrf, 200, `"verified":true`)
		trace := filepath.Join(dir, "started")
		data, _ := os.ReadFile(trace)
		if strings.Count(string(data), "\n") != 6 {
			t.Fatal("unexpected invocation count")
		}
		if os.Remove(trace) != nil || os.Remove(marker) != nil {
			t.Fatal("cleanup failed")
		}
	}
}

// Opt in alongside the browser suite after building web/build. This exercises
// the real owner session, HTTP handlers, native status parser and account UI.
func TestHostLoginBrowser(t *testing.T) {
	if os.Getenv("AHA2_TEST_HOST_LOGIN_BROWSER") != "1" {
		t.Skip("requires Playwright and Web build")
	}
	s, dir := hostLoginFixture(t)
	s.hostInteractive = func() bool { return true }
	if err := os.WriteFile(filepath.Join(dir, "mode"), []byte("interactive"), 0600); err != nil {
		t.Fatal(err)
	}
	web := filepath.Join("..", "..", "web")
	s.web = os.DirFS(filepath.Join(web, "build"))
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", filepath.Join(web, "tests", "host_login.integration.mjs"), server.URL)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if trace, _ := os.ReadFile(filepath.Join(dir, "started")); string(trace) != "auth login --email=target@example.test\n" {
		t.Fatal("wrong login command or duplicate launch")
	}
	item, err := s.store.ClaudeAccount(t.Context(), "d")
	if err != nil || item.Usage == nil || item.Usage.FiveHour == nil || item.Usage.FiveHour.RemainingPercent != 83 || item.UsageError != "" || item.UsageUpdatedAt == "" {
		t.Fatal("managed quota was not persisted")
	}
}

func TestHostLoginCodexManagedQuotaPersists(t *testing.T) {
	s, dir := hostLoginFixture(t)
	path := filepath.Join(dir, "auth.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	csrf := registerOwner(t, client, server.URL)
	var last time.Time
	// Cover an older Web client asking to query local as well as the
	// ordinary manual/automatic request with no source preference.
	for _, hint := range []string{"1", ""} {
		req, _ := http.NewRequestWithContext(t.Context(), "POST", server.URL+"/api/v1/codex-accounts/c/refresh", nil)
		req.Header.Set("X-CSRF-Token", csrf)
		if hint != "" {
			req.Header.Set("X-AHA-Local-Login", hint)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		item, err := s.store.CodexAccount(t.Context(), "c")
		if err != nil || resp.StatusCode != 200 || item.Usage == nil || !item.UsageUpdatedAt.After(last) || item.ModelsUpdatedAt != item.UsageUpdatedAt || item.UsageError != "" || item.ModelsError != "" || len(item.AvailableModels) != 1 || item.Status != "ready" {
			t.Fatal("expired local login contaminated persisted quota or model state")
		}
		last = item.UsageUpdatedAt
	}
	if after, err := os.ReadFile(path); err != nil || string(before) != string(after) {
		t.Fatal("host login changed")
	}
}
