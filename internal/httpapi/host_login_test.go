package httpapi

import (
	"bytes"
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
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/codexaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

func syntheticCodexJWT(email, accountID, sub string) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	body, _ := json.Marshal(map[string]any{
		"email": email,
		"sub":   sub,
		"exp":   4102444800,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": accountID,
			"chatgpt_plan_type":  "plus",
		},
	})
	return hdr + "." + base64.RawURLEncoding.EncodeToString(body) + ".sig"
}

func syntheticCodexCredentialJSON(email, accountID, accessSub, refreshToken string) string {
	tok := syntheticCodexJWT(email, accountID, accessSub)
	raw, _ := json.Marshal(map[string]any{
		"auth_mode":      "chatgpt",
		"OPENAI_API_KEY": nil,
		"tokens": map[string]any{
			"id_token":      tok,
			"access_token":  tok,
			"refresh_token": refreshToken,
			"account_id":    accountID,
		},
		"last_refresh": "2026-12-28T10:00:00Z",
	})
	return string(raw)
}

func syntheticClaudeCredentialJSON(access, refresh string) string {
	raw, _ := json.Marshal(map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":      access,
			"refreshToken":     refresh,
			"expiresAt":        4102444800000,
			"scopes":           []string{"user:inference", "user:profile"},
			"subscriptionType": "max",
		},
	})
	return string(raw)
}

type hostSwitchFixture struct {
	server *Server
	dir    string
	binary string
}

// hostLoginFixture is shared with TestQuotaBrowser (quota_browser_test.go).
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
	if err := vault.PutClaudeCredential("claude-account/d/fixture", syntheticClaudeCredentialJSON("managed-fixture", "managed-refresh")); err != nil {
		t.Fatal(err)
	}
	if err := vault.PutMany(map[string]string{"codex-account:c": syntheticCodexCredentialJSON(email, "team", "codex-managed", "rt-managed")}); err != nil {
		t.Fatal(err)
	}
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"target@example.test","exp":1}`))
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"tokens":{"account_id":"team","access_token":"host-fixture","id_token":"x.`+claims+`.x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "fixture-cli")
	const cliScript = `#!/bin/sh
set -eu
[ "$*" != --version ] || { echo '2.1.220 (Claude Code)'; exit 0; }
echo '{"loggedIn":true,"authMethod":"claude.ai","email":"target@example.test","orgName":"Team"}'
`
	if err := os.WriteFile(binary, []byte(cliScript), 0o700); err != nil {
		t.Fatal(err)
	}
	s := New(Config{
		Store:          db,
		Auth:           auth.NewService(db, "setup-test", time.Hour),
		CodexAccounts:  codexaccount.New(ctx, db, vault, "", binary),
		ClaudeAccounts: claudeaccount.New(ctx, db, vault, binary, nil, claudeaccount.WithFileLocalStore()),
	})
	return s, dir
}

// hostSwitchTestFixture creates an isolated synthetic SQLite store, encrypted secret
// store, isolated HOME directory, and a standalone fake official CLI that reads
// ~/.codex/auth.json and ~/.claude/.credentials.json directly (and fails hard
// if any interactive browser login is ever attempted).
func hostSwitchTestFixture(t *testing.T) hostSwitchFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake CLI")
	}
	ctx, dir := t.Context(), t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("CODEX_HOME", "")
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
	now := time.Now().UTC()

	// Seed managed Codex accounts A, B (target), C.
	codexSeeds := []struct{ id, email, team, rt string }{
		{"codex-a", "a@example.test", "team-a", "rt-codex-a-secret"},
		{"codex-b", "b@example.test", "team-b", "rt-codex-b-secret"},
		{"codex-c", "c@example.test", "team-c", "rt-codex-c-secret"},
	}
	for _, item := range codexSeeds {
		if err := db.UpsertCodexAccount(ctx, domain.CodexAccount{
			ID: item.id, Email: item.email, AccountID: item.team, Label: item.id,
			CredentialConfigured: true, CredentialRef: "codex-account:" + item.id,
			Status: "ready", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := vault.PutMany(map[string]string{
			"codex-account:" + item.id: syntheticCodexCredentialJSON(item.email, item.team, item.id+"-token", item.rt),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Seed managed Claude accounts A, B (target), C, plus incomplete setup-token account.
	claudeSeeds := []struct{ id, email, org, access, refresh string }{
		{"claude-a", "a@example.test", "OrgA", "claude-access-a-secret", "claude-refresh-a-secret"},
		{"claude-b", "b@example.test", "OrgB", "claude-access-b-secret", "claude-refresh-b-secret"},
		{"claude-c", "c@example.test", "OrgC", "claude-access-c-secret", "claude-refresh-c-secret"},
		{"claude-setup", "setup@example.test", "OrgSetup", "claude-access-setup-only", ""},
	}
	for _, item := range claudeSeeds {
		if err := db.InsertClaudeAccount(ctx, domain.ClaudeAccount{
			ID: item.id, Email: item.email, OrgName: item.org, Label: item.id,
			SubscriptionType: "max", CredentialConfigured: true,
			CredentialRef: "claude-account/" + item.id + "/fixture",
			Status:        "ready", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := vault.PutClaudeCredential(
			"claude-account/"+item.id+"/fixture",
			syntheticClaudeCredentialJSON(item.access, item.refresh),
		); err != nil {
			t.Fatal(err)
		}
	}

	// Standalone fake CLI: inspects $HOME/.codex/auth.json or $HOME/.claude/.credentials.json
	// without any AHA env vars; exits 99 if interactive login is ever invoked.
	const script = `#!/bin/sh
set -eu
[ "$*" != --version ] || { echo '2.1.220 (Claude Code)'; exit 0; }
echo private-marker >&2
case "$*" in
  login|'auth login'|'auth login --claudeai')
    echo "interactive login forbidden" > "$HOME/forbidden-login-called"
    exit 99
    ;;
  app-server)
    auth="$HOME/.codex/auth.json"
    email=""
    if [ -f "$auth" ]; then
      if grep -q '"team-a"' "$auth"; then email="a@example.test"
      elif grep -q '"team-b"' "$auth"; then email="b@example.test"
      elif grep -q '"team-c"' "$auth"; then email="c@example.test"
      fi
    fi
    read -r init
    echo '{"id":1,"result":{}}'
    read -r ready
    read -r probe
    if [ -n "$email" ]; then
      printf '{"id":2,"result":{"account":{"type":"chatgpt","email":"%s"}}}\n' "$email"
    else
      echo '{"id":2,"error":{"code":-32603,"message":"not logged in"}}'
    fi
    ;;
  'auth status --json')
    cred="$HOME/.claude/.credentials.json"
    if [ -n "${CLAUDE_CONFIG_DIR:-}" ]; then cred="$CLAUDE_CONFIG_DIR/.credentials.json"; fi
    [ -f "$cred" ] || { echo '{"loggedIn":false}'; exit 1; }
    if grep -q 'claude-access-a-secret' "$cred"; then
      echo '{"loggedIn":true,"authMethod":"claude.ai","email":"a@example.test","orgName":"OrgA","subscriptionType":"max"}'
    elif grep -q 'claude-access-b-secret' "$cred"; then
      echo '{"loggedIn":true,"authMethod":"claude.ai","email":"b@example.test","orgName":"OrgB","subscriptionType":"max"}'
    elif grep -q 'claude-access-c-secret' "$cred"; then
      echo '{"loggedIn":true,"authMethod":"claude.ai","email":"c@example.test","orgName":"OrgC","subscriptionType":"max"}'
    else
      echo '{"loggedIn":false}'
      exit 1
    fi
    ;;
  *) exit 9 ;;
esac
`
	binary := filepath.Join(dir, "fixture-cli")
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	quota := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") && r.Header.Get("ChatGPT-Account-Id") == "team-b" {
			switch r.URL.Path {
			case "/usage":
				_, _ = io.WriteString(w, `{"rate_limit":{"primary_window":{"used_percent":18}}}`)
				return
			case "/models":
				_, _ = io.WriteString(w, `{"models":[{"slug":"fixture","visibility":"list"}]}`)
				return
			}
		}
		if r.URL.Path == "/usage" && r.Header.Get("Authorization") == "Bearer claude-access-b-secret" {
			_, _ = io.WriteString(w, `{"five_hour":{"utilization":17}}`)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(quota.Close)
	s := New(Config{
		Store:          db,
		Auth:           auth.NewService(db, "setup-test", time.Hour),
		CodexAccounts:  codexaccount.New(ctx, db, vault, "", binary),
		ClaudeAccounts: claudeaccount.New(ctx, db, vault, binary, nil, claudeaccount.WithUsageEndpoint(quota.URL+"/usage"), claudeaccount.WithFileLocalStore()),
	})
	s.codexAccounts.SetHTTPEndpoints(quota.URL+"/token", quota.URL+"/usage", quota.URL+"/models")
	return hostSwitchFixture{server: s, dir: dir, binary: binary}
}

func runIndependentCodexCLI(t *testing.T, binary, home string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), binary, "app-server")
	// Clean environment with NO AHA variables — only HOME and PATH.
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	cmd.Stdin = strings.NewReader("{\"id\":1,\"method\":\"initialize\",\"params\":{}}\n{\"method\":\"initialized\"}\n{\"id\":2,\"method\":\"account/read\",\"params\":{\"refreshToken\":false}}\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("independent codex CLI failed: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		var reply struct {
			ID     int `json:"id"`
			Result struct {
				Account struct {
					Type  string `json:"type"`
					Email string `json:"email"`
				} `json:"account"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(line), &reply) == nil && reply.ID == 2 && reply.Result.Account.Type == "chatgpt" {
			return reply.Result.Account.Email
		}
	}
	return ""
}

func runIndependentClaudeCLI(t *testing.T, binary, home string) (email, org string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), binary, "auth", "status", "--json")
	// Clean environment with NO AHA variables — only HOME and PATH.
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("independent claude CLI failed: %v", err)
	}
	var status struct {
		LoggedIn   bool   `json:"loggedIn"`
		AuthMethod string `json:"authMethod"`
		Email      string `json:"email"`
		OrgName    string `json:"orgName"`
	}
	if err := json.Unmarshal(out, &status); err != nil || !status.LoggedIn || status.AuthMethod != "claude.ai" {
		t.Fatalf("unexpected independent claude CLI status: %s", string(out))
	}
	return status.Email, status.OrgName
}

type accountListSnapshot struct {
	Host           string `json:"host"`
	HostOS         string `json:"host_os"`
	HostUser       string `json:"host_user"`
	LocalAccountID string `json:"local_account_id"`
	LocalLogin     struct {
		State       string `json:"state"`
		AccountID   string `json:"account_id"`
		Store       string `json:"store"`
		Switchable  bool   `json:"switchable"`
		Fingerprint string `json:"fingerprint"`
	} `json:"local_login"`
	SwitchToken string `json:"switch_token"`
}

func TestHostLoginOwnerFlow(t *testing.T) {
	f := hostSwitchTestFixture(t)
	server := httptest.NewServer(f.server.Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	csrf := registerOwner(t, client, server.URL)

	fetchSnapshot := func(t *testing.T, provider string) accountListSnapshot {
		t.Helper()
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/v1/"+provider+"-accounts", nil)
		if provider == "claude" {
			req.Header.Set("X-AHA-Check-Local", "1")
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		if res.StatusCode != 200 {
			t.Fatalf("list %s failed: %d %s", provider, res.StatusCode, string(data))
		}
		for _, forbidden := range []string{"rt-codex-", "claude-access-", "claude-refresh-", "private-marker"} {
			if strings.Contains(string(data), forbidden) {
				t.Fatalf("list %s leaked secret %s", provider, forbidden)
			}
		}
		var snap accountListSnapshot
		if err := json.Unmarshal(data, &snap); err != nil {
			t.Fatal(err)
		}
		return snap
	}

	postSwitch := func(t *testing.T, c *http.Client, provider, id, token string, body map[string]any, want int, expect string) []byte {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/api/v1/"+provider+"-accounts/"+id+"/switch-local", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("X-CSRF-Token", token)
		}
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		if res.StatusCode != want || !strings.Contains(string(data), expect) {
			t.Fatalf("%s/%s: got status %d (%s), want %d (%s)", provider, id, res.StatusCode, string(data), want, expect)
		}
		for _, forbidden := range []string{"rt-codex-", "claude-access-", "claude-refresh-", "private-marker", "@example"} {
			if strings.Contains(string(data), forbidden) {
				t.Fatalf("%s/%s response leaked sensitive data %q", provider, id, forbidden)
			}
		}
		return data
	}

	makePayload := func(snap accountListSnapshot, email, scope string, confirmed bool) map[string]any {
		return map[string]any{
			"host":         snap.Host,
			"host_os":      snap.HostOS,
			"host_user":    snap.HostUser,
			"email":        email,
			"scope":        scope,
			"local_state":  snap.LocalLogin.State,
			"switch_token": snap.SwitchToken,
			"confirmed":    confirmed,
		}
	}

	// Positive acceptance matrix: Codex and Claude across all 4 start states.
	startStates := []string{"none", "a_idle", "a_in_use", "a_unknown"}
	for _, provider := range []string{"codex", "claude"} {
		for _, start := range startStates {
			t.Run(provider+"/"+start, func(t *testing.T) {
				// Reset host login directory for this scenario.
				_ = os.RemoveAll(filepath.Join(f.dir, ".codex"))
				_ = os.RemoveAll(filepath.Join(f.dir, ".claude"))
				_ = os.Remove(filepath.Join(f.dir, ".claude.json"))

				release := func() {}
				switch start {
				case "none":
				case "a_idle", "a_in_use":
					if provider == "codex" {
						_ = os.MkdirAll(filepath.Join(f.dir, ".codex"), 0o700)
						_ = os.WriteFile(filepath.Join(f.dir, ".codex", "auth.json"),
							[]byte(syntheticCodexCredentialJSON("a@example.test", "team-a", "codex-a-token", "rt-codex-a-secret")), 0o600)
						if start == "a_in_use" {
							relHost, err := f.server.codexAccounts.UseHostLogin(t.Context())
							if err != nil {
								t.Fatal(err)
							}
							relAcct := f.server.codexAccounts.LockAccount("codex-a")
							release = func() { relAcct(); relHost() }
						}
					} else {
						_ = os.MkdirAll(filepath.Join(f.dir, ".claude"), 0o700)
						_ = os.WriteFile(filepath.Join(f.dir, ".claude", ".credentials.json"),
							[]byte(`{"claudeAiOauth":{"accessToken":"claude-access-a-secret","refreshToken":"claude-refresh-a-secret","expiresAt":4102444800000,"scopes":["user:profile"]},"mcpOAuth":{"keep":"yes"}}`), 0o600)
						_ = os.WriteFile(filepath.Join(f.dir, ".claude.json"),
							[]byte(`{"hasCompletedOnboarding":true,"oauthAccount":{"emailAddress":"a@example.test","organizationName":"OrgA"}}`), 0o600)
						if start == "a_in_use" {
							relHost, err := f.server.claudeAccounts.UseHostLogin(t.Context())
							if err != nil {
								t.Fatal(err)
							}
							relAcct, err := f.server.claudeAccounts.LockAccount(t.Context(), "claude-a")
							if err != nil {
								relHost()
								t.Fatal(err)
							}
							release = func() { relAcct(); relHost() }
						}
					}
				case "a_unknown":
					if provider == "codex" {
						_ = os.MkdirAll(filepath.Join(f.dir, ".codex"), 0o700)
						_ = os.WriteFile(filepath.Join(f.dir, ".codex", "auth.json"), []byte(`{"OPENAI_API_KEY":"sk-invalid"}`), 0o600)
					} else {
						_ = os.MkdirAll(filepath.Join(f.dir, ".claude"), 0o700)
						_ = os.WriteFile(filepath.Join(f.dir, ".claude", ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"unrecognized-token","expiresAt":4102444800000},"mcpOAuth":{"keep":"unknown-start"}}`), 0o600)
					}
				}
				defer release()

				snap := fetchSnapshot(t, provider)
				targetID, targetEmail, targetScope := provider+"-b", "b@example.test", "team-b"
				if provider == "claude" {
					targetScope = "OrgB"
				}

				// Switch to B via owner API.
				postSwitch(t, client, provider, targetID, csrf, makePayload(snap, targetEmail, targetScope, true), 200, `"switched":true`)

				// Interactive browser login must NEVER have been invoked.
				if _, err := os.Stat(filepath.Join(f.dir, "forbidden-login-called")); !os.IsNotExist(err) {
					t.Fatal("interactive login was unexpectedly invoked")
				}

				// Launch TWO consecutive independent CLI processes with NO AHA env vars.
				for run := 1; run <= 2; run++ {
					if provider == "codex" {
						if got := runIndependentCodexCLI(t, f.binary, f.dir); got != "b@example.test" {
							t.Fatalf("independent codex run %d saw %q, want b@example.test", run, got)
						}
					} else {
						gotEmail, gotOrg := runIndependentClaudeCLI(t, f.binary, f.dir)
						if gotEmail != "b@example.test" || gotOrg != "OrgB" {
							t.Fatalf("independent claude run %d saw %q/%q, want b@example.test/OrgB", run, gotEmail, gotOrg)
						}
					}
				}

				// Verify unrelated Claude fields preserved when present.
				if provider == "claude" && (start == "a_idle" || start == "a_in_use") {
					if data, _ := os.ReadFile(filepath.Join(f.dir, ".claude", ".credentials.json")); !strings.Contains(string(data), `"keep":"yes"`) {
						t.Fatal("Claude switch dropped unrelated mcpOAuth field")
					}
				}

				// Verify list API immediately reports local_account_id == B.
				afterB := fetchSnapshot(t, provider)
				if afterB.LocalAccountID != targetID {
					t.Fatalf("expected local_account_id=%s, got %q", targetID, afterB.LocalAccountID)
				}

				// Switch back to A, then forward to C.
				scopeA, scopeC := "team-a", "team-c"
				if provider == "claude" {
					scopeA, scopeC = "OrgA", "OrgC"
				}
				postSwitch(t, client, provider, provider+"-a", csrf, makePayload(afterB, "a@example.test", scopeA, true), 200, `"switched":true`)
				afterA := fetchSnapshot(t, provider)
				if afterA.LocalAccountID != provider+"-a" {
					t.Fatalf("expected local_account_id=%s-a, got %q", provider, afterA.LocalAccountID)
				}
				postSwitch(t, client, provider, provider+"-c", csrf, makePayload(afterA, "c@example.test", scopeC, true), 200, `"switched":true`)
				if provider == "codex" {
					if got := runIndependentCodexCLI(t, f.binary, f.dir); got != "c@example.test" {
						t.Fatalf("independent codex after switch to C saw %q", got)
					}
				} else {
					if gotEmail, _ := runIndependentClaudeCLI(t, f.binary, f.dir); gotEmail != "c@example.test" {
						t.Fatalf("independent claude after switch to C saw %q", gotEmail)
					}
				}
			})
		}
	}

	// Auth, CSRF, confirmation validation, replay, incomplete credential, and unsupported store checks.
	t.Run("security_and_error_contracts", func(t *testing.T) {
		_ = os.RemoveAll(filepath.Join(f.dir, ".codex"))
		_ = os.RemoveAll(filepath.Join(f.dir, ".claude"))

		codexSnap := fetchSnapshot(t, "codex")
		codexBody := makePayload(codexSnap, "b@example.test", "team-b", true)
		postSwitch(t, http.DefaultClient, "codex", "codex-b", "", codexBody, 401, "authentication_required")
		postSwitch(t, client, "codex", "codex-b", "", codexBody, 403, "csrf")
		postSwitch(t, client, "codex", "codex-b", csrf, makePayload(codexSnap, "b@example.test", "team-b", false), 400, "local_switch_confirmation_invalid")
		badExtra := makePayload(codexSnap, "b@example.test", "team-b", true)
		badExtra["platform"] = "windows"
		postSwitch(t, client, "codex", "codex-b", csrf, badExtra, 400, "local_switch_confirmation_invalid")
		postSwitch(t, client, "codex", "codex-b", csrf, makePayload(codexSnap, "other@example.test", "team-b", true), 409, "local_switch_target_changed")

		// Codex unsupported keyring store -> 501.
		_ = os.MkdirAll(filepath.Join(f.dir, ".codex"), 0o700)
		_ = os.WriteFile(filepath.Join(f.dir, ".codex", "config.toml"), []byte("cli_auth_credentials_store = \"keyring\"\n"), 0o600)
		keyringSnap := fetchSnapshot(t, "codex")
		if keyringSnap.LocalLogin.Switchable {
			t.Fatal("expected keyring store to report switchable=false")
		}
		postSwitch(t, client, "codex", "codex-b", csrf, makePayload(keyringSnap, "b@example.test", "team-b", true), 501, "local_switch_unsupported")
		_ = os.Remove(filepath.Join(f.dir, ".codex", "config.toml"))

		// Claude setup-token (no refreshToken) -> 409 incomplete credential.
		claudeSnap := fetchSnapshot(t, "claude")
		postSwitch(t, client, "claude", "claude-setup", csrf, makePayload(claudeSnap, "setup@example.test", "OrgSetup", true), 409, "local_switch_incomplete_credential")

		// Claude corrupt .claude.json -> 409 local_switch_corrupt_config and original file untouched.
		_ = os.MkdirAll(filepath.Join(f.dir, ".claude"), 0o700)
		corruptCfg := `{"hasCompletedOnboarding": true, "projects": {`
		_ = os.WriteFile(filepath.Join(f.dir, ".claude.json"), []byte(corruptCfg), 0o600)
		corruptSnap := fetchSnapshot(t, "claude")
		if corruptSnap.LocalLogin.Switchable {
			t.Fatal("expected corrupt .claude.json to report switchable=false")
		}
		postSwitch(t, client, "claude", "claude-b", csrf, makePayload(corruptSnap, "b@example.test", "OrgB", true), 409, "local_switch_corrupt_config")
		if got, _ := os.ReadFile(filepath.Join(f.dir, ".claude.json")); string(got) != corruptCfg {
			t.Fatal("corrupt .claude.json was overwritten")
		}
		_ = os.Remove(filepath.Join(f.dir, ".claude.json"))

		// Successful switch consumes token -> replay rejected with 409 local_switch_expired.
		claudeFresh := fetchSnapshot(t, "claude")
		claudeBody := makePayload(claudeFresh, "b@example.test", "OrgB", true)
		postSwitch(t, client, "claude", "claude-b", csrf, claudeBody, 200, `"switched":true`)
		postSwitch(t, client, "claude", "claude-b", csrf, claudeBody, 409, "local_switch_expired")
	})
}

// Opt in alongside the browser suite after building web/build. This exercises
// the real owner session, HTTP handlers, reverse local switch, and account UI.
func TestHostLoginBrowser(t *testing.T) {
	if os.Getenv("AHA2_TEST_HOST_LOGIN_BROWSER") != "1" {
		t.Skip("requires Playwright and Web build")
	}
	f := hostSwitchTestFixture(t)
	web := filepath.Join("..", "..", "web")
	f.server.web = os.DirFS(filepath.Join(web, "build"))
	server := httptest.NewServer(f.server.Handler())
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", filepath.Join(web, "tests", "host_login.integration.mjs"), server.URL)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "forbidden-login-called")); !os.IsNotExist(err) {
		t.Fatal("interactive login was unexpectedly invoked")
	}
	// Verify two consecutive independent CLI processes after browser switch.
	for run := 1; run <= 2; run++ {
		if gotEmail, gotOrg := runIndependentClaudeCLI(t, f.binary, f.dir); gotEmail != "b@example.test" || gotOrg != "OrgB" {
			t.Fatalf("independent claude run %d after browser switch saw %q/%q", run, gotEmail, gotOrg)
		}
	}
	item, err := f.server.store.ClaudeAccount(t.Context(), "claude-b")
	if err != nil || item.Usage == nil || item.Usage.FiveHour == nil || item.Usage.FiveHour.RemainingPercent != 83 || item.UsageError != "" || item.UsageUpdatedAt == "" {
		t.Fatal("managed quota was not persisted")
	}
}

func TestHostLoginCodexManagedQuotaPersists(t *testing.T) {
	f := hostSwitchTestFixture(t)
	_ = os.MkdirAll(filepath.Join(f.dir, ".codex"), 0o700)
	path := filepath.Join(f.dir, ".codex", "auth.json")
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"b@example.test","exp":1}`))
	if err := os.WriteFile(path, []byte(`{"tokens":{"account_id":"team-b","access_token":"host-fixture","id_token":"x.`+claims+`.x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(f.server.Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	csrf := registerOwner(t, client, server.URL)
	var last time.Time
	// Cover an older Web client asking to query local as well as the
	// ordinary manual/automatic request with no source preference.
	for _, hint := range []string{"1", ""} {
		req, _ := http.NewRequestWithContext(t.Context(), "POST", server.URL+"/api/v1/codex-accounts/codex-b/refresh", nil)
		req.Header.Set("X-CSRF-Token", csrf)
		if hint != "" {
			req.Header.Set("X-AHA-Local-Login", hint)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		item, err := f.server.store.CodexAccount(t.Context(), "codex-b")
		if err != nil || resp.StatusCode != 200 || item.Usage == nil || !item.UsageUpdatedAt.After(last) || item.ModelsUpdatedAt != item.UsageUpdatedAt || item.UsageError != "" || item.ModelsError != "" || len(item.AvailableModels) != 1 || item.Status != "ready" {
			t.Fatal("expired local login contaminated persisted quota or model state")
		}
		last = item.UsageUpdatedAt
	}
	if after, err := os.ReadFile(path); err != nil || string(before) != string(after) {
		t.Fatal("host login changed")
	}
}
