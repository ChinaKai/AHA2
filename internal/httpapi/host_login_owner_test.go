package httpapi

import (
	"context"
	"encoding/json"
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

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Exercise the manager with an independent default-login Turn still running.
// No interactive browser, real account, or AHA-created child environment is
// involved in the two status reads after the synthetic provider completes.
func TestOwnerHostLoginFreshProcesses(t *testing.T) {
	for _, p := range []string{"codex", "claude"} {
		for _, mode := range []string{"absent", "unknown-before", "active", "wrong-scope"} {
			t.Run(p+"/"+mode, func(t *testing.T) {
				s, dir := hostLoginFixture(t)
				write := func(name, body string) {
					t.Helper()
					if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
						t.Fatal(err)
					}
				}
				write("mode", mode)
				if err := os.Rename(filepath.Join(dir, "auth.json"), filepath.Join(dir, "fixture-result")); err != nil {
					t.Fatal(err)
				}
				if mode == "active" {
					write("selected", "a@example.test")
					write("auth.json", `{"auth_mode":"chatgpt","tokens":{"access_token":"synthetic-a","account_id":"org-A"}}`)
				}
				if mode == "unknown-before" {
					write("selected", "")
					write("auth.json", "{}")
				}
				id, scope, check, use := "c", "team", s.codexAccounts.CheckHostLogin, s.codexAccounts.UseHostLogin
				if p == "claude" {
					id, scope, check, use = "d", "Team", s.claudeAccounts.CheckHostLogin, s.claudeAccounts.UseHostLogin
				}
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				probe := func(wantEmail, wantScope string) {
					t.Helper()
					binary := filepath.Join(dir, "fixture-cli")
					cmd := exec.CommandContext(ctx, binary, "auth", "status", "--json")
					if p == "codex" {
						cmd = exec.CommandContext(ctx, binary, "app-server")
						cmd.Stdin = strings.NewReader("{\"method\":\"initialize\"}\n{\"method\":\"initialized\"}\n{\"method\":\"account/read\",\"params\":{\"refreshToken\":false}}\n")
					}
					cmd.Dir = dir
					cmd.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin"}
					data, err := cmd.Output()
					if err != nil {
						t.Fatal(err)
					}
					var r struct {
						Email, OrgName, AuthMethod string
						LoggedIn                   bool
						Result                     struct {
							Account          struct{ Type, Email string }
							WorkspaceRouting struct{ ChatGPTAccountID string }
						}
					}
					lines := strings.Split(strings.TrimSpace(string(data)), "\n")
					if json.Unmarshal([]byte(lines[len(lines)-1]), &r) != nil {
						t.Fatal("invalid status")
					}
					if p == "codex" {
						if r.Result.Account.Type != "chatgpt" || r.Result.Account.Email != wantEmail || r.Result.WorkspaceRouting.ChatGPTAccountID != wantScope {
							t.Fatal("new Codex process identity or workspace mismatch")
						}
					} else if !r.LoggedIn || r.AuthMethod != "claude.ai" || r.Email != wantEmail || r.OrgName != wantScope {
						t.Fatal("new Claude process identity or organization mismatch")
					}
				}
				if mode == "active" {
					probe("a@example.test", "org-A")
					release, err := use(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer release()
				}
				err := check(ctx, id, "target@example.test", scope, true)
				if mode == "wrong-scope" {
					if err == nil {
						t.Fatal("accepted another organization")
					}
					return
				}
				if err != nil {
					t.Fatalf("confirmed owner request failed: %v", err)
				}
				for range 2 {
					probe("target@example.test", scope)
				}
			})
		}
	}
}

func TestOwnerHostConfirmation(t *testing.T) {
	s, dir := hostLoginFixture(t)
	s.hostInteractive = func() bool { return true }
	if err := os.WriteFile(filepath.Join(dir, "mode"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	csrf := registerOwner(t, client, srv.URL)
	host, _ := os.Hostname()
	for _, tc := range []struct{ path, scope string }{{"codex-accounts/c", "team"}, {"claude-accounts/d", "Team"}} {
		endpoint := srv.URL + "/api/v1/" + tc.path + "/switch-local"
		call := func(action, confirmation string, want int) string {
			t.Helper()
			payload, _ := json.Marshal(map[string]any{"host": host, "action": action, "confirmed": action == "authorize", "email": "target@example.test", "scope": tc.scope, "confirmation": confirmation})
			req, _ := http.NewRequestWithContext(t.Context(), "POST", endpoint, strings.NewReader(string(payload)))
			req.Header.Set("X-CSRF-Token", csrf)
			req.Header.Set("User-Agent", "browser on a different OS")
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != want {
				t.Fatalf("%s %s: HTTP %d, want %d", tc.path, action, res.StatusCode, want)
			}
			if action != "preview" {
				return ""
			}
			var info struct {
				Host                   string
				User                   string `json:"service_user"`
				Platform, Confirmation string
			}
			if json.NewDecoder(res.Body).Decode(&info) != nil || info.Host != host || info.Platform != runtime.GOOS || info.User == "" || info.Confirmation == "" {
				t.Fatal("missing service context")
			}
			return info.Confirmation
		}
		first := call("preview", "", 200)
		second := call("preview", "", 200)
		call("authorize", first, 400)
		call("authorize", "", 400)
		if _, err := os.Stat(filepath.Join(dir, "started")); !os.IsNotExist(err) {
			t.Fatal("unconfirmed launch")
		}
		call("authorize", second, 200)
		call("authorize", second, 400)
		trace := filepath.Join(dir, "started")
		if data, err := os.ReadFile(trace); err != nil || strings.Count(string(data), "\n") != 1 {
			t.Fatal("duplicate launch")
		}
		if err := os.Remove(trace); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOwnerHostConfirmationBinding(t *testing.T) {
	var state hostSwitchState
	target := hostSwitchTarget{session: "owner-session", host: "fixture", user: "service", platform: "linux", id: "B", email: "b@example.test", scope: "org", created: time.Now(), ref: "first"}
	preview := func() string {
		id, err := state.claim(target, true, "")
		if err != nil || id == "" {
			t.Fatal("preview failed")
		}
		return id
	}
	expired := preview()
	state.expires = time.Now().Add(-time.Second)
	if _, err := state.claim(target, false, expired); err == nil {
		t.Fatal("expired confirmation")
	}
	id := preview()
	for i, change := range []func(*hostSwitchTarget){
		func(t *hostSwitchTarget) { t.session = "other" },
		func(t *hostSwitchTarget) { t.host = "other" },
		func(t *hostSwitchTarget) { t.user = "other" },
		func(t *hostSwitchTarget) { t.platform = "windows" },
		func(t *hostSwitchTarget) { t.id = "C" },
		func(t *hostSwitchTarget) { t.email = "other@example.test" },
		func(t *hostSwitchTarget) { t.scope = "other" },
		func(t *hostSwitchTarget) { t.created = t.created.Add(time.Second) },
		func(t *hostSwitchTarget) { t.ref = "replaced" },
	} {
		other := target
		change(&other)
		if _, err := state.claim(other, false, id); err == nil {
			t.Fatalf("accepted changed binding %d", i)
		}
	}
	const count = 8
	done := make(chan bool, count)
	for range count {
		go func() { _, err := state.claim(target, false, id); done <- err == nil }()
	}
	won := 0
	for range count {
		if <-done {
			won++
		}
	}
	if won != 1 {
		t.Fatalf("launched %d concurrent switches", won)
	}
	if _, err := state.claim(target, true, ""); err == nil {
		t.Fatal("issued a preview during a switch")
	}
	state.finish()
	if _, err := state.claim(target, false, id); err == nil {
		t.Fatal("replayed confirmation")
	}
}

// An external catalog edit can land while the user is authorizing. Even
// a successful native probe must not certify the replacement row.
func TestOwnerHostChangedDuringAuthorization(t *testing.T) {
	s, _ := hostLoginFixture(t)
	s.hostInteractive = func() bool { return true }
	host, _ := os.Hostname()
	ctx := context.WithValue(t.Context(), sessionContextKey{}, domain.Session{ID: "owner-session", OwnerID: "owner"})
	calls := 0
	check := func(ctx context.Context, id, email, scope string, authorize bool) error {
		calls++
		if !authorize || id != "d" {
			t.Fatal("unexpected launch")
		}
		a, err := s.store.ClaudeAccount(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		a.OrgName = "other"
		return s.store.ReplaceClaudeAccountCredential(ctx, a)
	}
	post := func(action, proof string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]any{"host": host, "email": "target@example.test", "scope": "Team", "action": action, "confirmed": action == "authorize", "confirmation": proof})
		req := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/claude-accounts/d/switch-local", strings.NewReader(string(b)))
		req.SetPathValue("id", "d")
		res := httptest.NewRecorder()
		s.hostLogin(res, req, "claude", check)
		return res
	}
	preview := post("preview", "")
	var info struct{ Confirmation string }
	if json.Unmarshal(preview.Body.Bytes(), &info) != nil || info.Confirmation == "" || calls != 0 {
		t.Fatal("invalid preview")
	}
	res := post("authorize", info.Confirmation)
	if res.Code != 409 || !strings.Contains(res.Body.String(), "host_login_target_changed") || calls != 1 {
		t.Fatal("stale result published")
	}
}
