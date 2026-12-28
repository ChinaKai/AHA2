package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/codexaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

// Even on Windows this selector writes ONLY a fixture file and the test
// process environment. Never instantiate the real registry selector here.
type fixtureSelection struct{ name, path string }

func (f fixtureSelection) Close() {}
func (f fixtureSelection) Read() (string, error) {
	data, err := os.ReadFile(f.path)
	if os.IsNotExist(err) {
		return "", nil
	}
	return string(data), err
}
func (f fixtureSelection) Change(from, to string) error {
	if current, err := f.Read(); err != nil || current != from {
		return workspace.ErrHostLoginTarget
	}
	if err := os.WriteFile(f.path, []byte(to), 0600); err != nil {
		return err
	}
	return os.Setenv(f.name, to)
}

func TestHostProfileRoundTrip(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "fixture.exe")
	if err := exec.Command("go", "build", "-p", "8", "-o", binary, "./testdata/hostprofile").Run(); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			ctx, home := t.Context(), t.TempDir()
			for _, key := range []string{"HOME", "USERPROFILE", "AHA_PROFILE_FIXTURE"} {
				t.Setenv(key, home)
			}
			t.Setenv("CODEX_HOME", "")
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			db, err := store.Open(ctx, filepath.Join(home, "test.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			vault, err := secrets.Open(filepath.Join(home, "test.store"))
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			for _, id := range []string{"a", "b"} {
				email, scope := id+"@example.test", "team-"+id
				ref := "claude-account/" + id + "/fixture"
				if err := vault.PutClaudeCredential(ref, `{"claudeAiOauth":{"accessToken":"managed-fixture","expiresAt":4102444800000}}`); err != nil {
					t.Fatal(err)
				}
				if err := db.InsertClaudeAccount(ctx, domain.ClaudeAccount{ID: id, Email: email, OrgName: scope, Label: id, CredentialConfigured: true, CredentialRef: ref, Status: "ready", CreatedAt: now, UpdatedAt: now}); err != nil {
					t.Fatal(err)
				}
				ref = "codex-account:" + id
				if err := vault.PutMany(map[string]string{ref: "managed-fixture"}); err != nil {
					t.Fatal(err)
				}
				if err := db.UpsertCodexAccount(ctx, domain.CodexAccount{ID: id, Email: email, AccountID: scope, Label: id, CredentialConfigured: true, CredentialRef: ref, Status: "ready", CreatedAt: now, UpdatedAt: now}); err != nil {
					t.Fatal(err)
				}
			}
			name := "CODEX_HOME"
			if provider == "claude" {
				name = "CLAUDE_CONFIG_DIR"
			}
			selector := fixtureSelection{name, filepath.Join(home, "selected")}
			host, _ := os.Hostname()
			var csrf string
			var server *httptest.Server
			var client *http.Client
			var s *Server
			start := func() {
				if server != nil {
					server.Close()
				}
				selected, err := selector.Read()
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv(name, selected)
				s = New(Config{Store: db, Auth: auth.NewService(db, "setup-test", time.Hour), CodexAccounts: codexaccount.New(ctx, db, vault, "", binary), ClaudeAccounts: claudeaccount.New(ctx, db, vault, binary, nil)})
				s.openProfileSelection = func(string) (workspace.ProfileSelection, error) { return selector, nil }
				s.hostInteractive = func() bool { return true }
				server = httptest.NewServer(s.Handler())
				if client == nil {
					jar, _ := cookiejar.New(nil)
					client = &http.Client{Jar: jar, Timeout: 45 * time.Second}
					csrf = registerOwner(t, client, server.URL)
				}
			}
			start()
			defer func() { server.Close() }()
			call := func(id, action, key string, expected int, codes ...string) workspace.ProfilePreview {
				t.Helper()
				data, _ := json.Marshal(workspace.ProfileRequest{Host: host, Email: id + "@example.test", Scope: "team-" + id, Action: action, Confirmation: key, Confirmed: action != "preview" && action != "verify"})
				req, _ := http.NewRequest("POST", server.URL+"/api/v1/"+provider+"-accounts/"+id+"/switch-local", strings.NewReader(string(data)))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-CSRF-Token", csrf)
				res, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				raw, _ := io.ReadAll(res.Body)
				var out struct {
					workspace.ProfilePreview
					Verified bool
					Error    string
					ID       string `json:"account_id"`
				}
				if json.Unmarshal(raw, &out) != nil || res.StatusCode != expected || strings.Contains(string(raw), "private-marker") || strings.Contains(string(raw), "managed-fixture") || strings.Contains(string(raw), ".aha2-") {
					t.Fatalf("%s status %d code %s", action, res.StatusCode, out.Error)
				}
				if len(codes) > 0 && out.Error != codes[0] {
					t.Fatalf("%s unexpected error code %s", action, out.Error)
				}
				if action != "preview" && expected == 200 && (!out.Verified || out.ID != id) {
					t.Fatal("missing verification")
				}
				return out.ProfilePreview
			}
			choice := filepath.Join(home, "choice")
			choose := func(id string) {
				if err := os.WriteFile(choice, []byte(id), 0600); err != nil {
					t.Fatal(err)
				}
			}
			saved := csrf
			csrf = ""
			call("a", "preview", "", 403)
			csrf = saved
			call("a", "switch", "", 400)
			call("a", "switch", "stale", 409)
			preview := call("a", "preview", "", 200)
			if preview.Current != "" || preview.Mode != "enroll" {
				t.Fatal("not signed out")
			}
			choose("b")
			call("a", "enroll", preview.Confirmation, 409)
			if os.Getenv(name) != "" {
				t.Fatal("wrong login changed default")
			}
			for i, id := range []string{"a", "b", "a", "b", "a"} {
				mode := "switch"
				if i < 2 {
					mode = "enroll"
					choose(id)
				} else {
					choose("wrong")
				}
				preview = call(id, "preview", "", 200)
				if preview.Mode != mode || preview.Confirmation == "" || (i > 0 && (!strings.Contains(preview.Current, "@example.test · team-") || strings.HasPrefix(preview.Current, id+"@"))) {
					t.Fatal("incorrect preview")
				}
				call(id, mode, preview.Confirmation, 200)
				start()
				call(id, "verify", "", 200)
				call(id, mode, preview.Confirmation, 409)
			}
			// Model an existing default profile predating the selector. Switching back
			// must remove the override, even after recreating both managers.
			previous := os.Getenv(name)
			if selector.Change(previous, "") != nil || os.Rename(previous, filepath.Join(home, "."+provider)) != nil {
				t.Fatal("default fixture")
			}
			for _, id := range []string{"b", "a"} {
				preview = call(id, "preview", "", 200)
				if preview.Mode != "switch" {
					t.Fatal("lost original default")
				}
				call(id, "switch", preview.Confirmation, 200)
				start()
				call(id, "verify", "", 200)
			}
			if os.Getenv(name) != "" {
				t.Fatal("implicit default not restored")
			}
			fault := filepath.Join(home, "wrong-scope")
			if os.WriteFile(fault, nil, 0600) != nil {
				t.Fatal("scope fixture")
			}
			preview = call("b", "preview", "", 200)
			call("b", "switch", preview.Confirmation, 409, "host_login_restored")
			start()
			call("a", "verify", "", 200)
			use := s.codexAccounts.UseHostLogin
			if provider == "claude" {
				use = s.claudeAccounts.UseHostLogin
			}
			release, err := use(ctx)
			if err != nil {
				t.Fatal(err)
			}
			call("b", "preview", "", 409)
			release()
			if v, _ := vault.Get("codex-account:b"); v != "managed-fixture" {
				t.Fatal("managed Codex changed")
			}
			if v, _ := vault.ClaudeCredential("claude-account/b/fixture"); !strings.Contains(v, "managed-fixture") {
				t.Fatal("managed Claude changed")
			}
		})
	}
}
