package claudeaccount

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

const fixtureCredential = `{"claudeAiOauth":{"accessToken":"fixture-access","refreshToken":"fixture-refresh","expiresAt":4102444800000,"scopes":["user:inference","user:profile"],"subscriptionType":"pro"}}`
const renewedFixtureCredential = `{"claudeAiOauth":{"accessToken":"fixture-renewed-access","refreshToken":"fixture-renewed-refresh","expiresAt":4102444800001,"scopes":["user:inference","user:profile"],"subscriptionType":"pro"}}`

func fixtureManager(t *testing.T) (*Manager, string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell CLI fixture")
	}
	dir, tmp := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "foreign-token")
	t.Setenv("ANTHROPIC_API_KEY", "foreign-key")
	binary := filepath.Join(dir, "fixture-claude")
	script := `#!/bin/sh
set -eu
if [ "$1" = --version ]; then echo '2.1.337 (Claude Code)'; exit; fi
[ -z "$CLAUDE_CODE_OAUTH_TOKEN$ANTHROPIC_API_KEY" ]
[ "$PWD" = "$CLAUDE_CONFIG_DIR" ]
if [ "$*" = 'auth status --json' ]; then
 if [ -n "${CLAUDE_FIXTURE_AUTH_TRACE:-}" ]; then
  echo checked >> "$CLAUDE_FIXTURE_AUTH_TRACE"
 fi
 if grep -q rejected .credentials.json; then
  echo fixture-access-rejected >&2
  exit 1
 fi
 case "${CLAUDE_FIXTURE_AUTH_STATUS:-}" in
  renew) printf '%s' '` + renewedFixtureCredential + `' > .credentials.json;;
  logged-out) echo '{"loggedIn":false}'; exit 1;;
  missing-status) echo '{"message":"fixture-private-diagnostic"}'; exit 0;;
 esac
 email='fixture@example.test'
 if grep -q fixture-other-refresh .credentials.json; then
  email='other@example.test'
 elif grep -q fixture-email-less .credentials.json; then
  email=''
 fi
 printf '{"loggedIn":true,"authMethod":"claude.ai","email":"%s","orgName":"Example","subscriptionType":"pro"}\n' "$email"
 exit
fi
[ "$*" = 'auth login --claudeai' ]
printf '\033[32m%s\033[0m\n' 'https://claude.ai/oauth/authorize?state=fixture-state'
if [ "${CLAUDE_FIXTURE_AUTO:-0}" != 1 ]; then
 IFS= read -r code
 [ "$code" = 'fixture-code#fixture-state' ]
fi
printf '%s' '` + fixtureCredential + `' > .credentials.json
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	secretPath := filepath.Join(dir, "secrets.json")
	secretStore, err := secrets.Open(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	usage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/oauth/usage" ||
			r.Header.Get("Authorization") != "Bearer fixture-access" || r.Header.Get("Anthropic-Beta") != "oauth-2025-04-20" ||
			r.Header.Get("User-Agent") != "claude-code/2.1.337" || r.Header.Get("Accept") != "application/json" {
			t.Error("unexpected Claude usage request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"five_hour":{"utilization":5},"seven_day":{"utilization":10}}`)
	}))
	t.Cleanup(usage.Close)
	return New(t.Context(), database, secretStore, binary, nil, WithUsageEndpoint(usage.URL+"/api/oauth/usage"), WithFileLocalStore()), tmp, secretPath
}

func awaitLogin(t *testing.T, m *Manager, id, status string) Login {
	t.Helper()
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); {
		login, err := m.Login(id)
		if err != nil {
			t.Fatal(err)
		}
		if login.Status == status {
			return login
		}
		if login.Status == "failed" {
			t.Fatalf("login failed: %s", login.Error)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("login did not reach %s", status)
	return Login{}
}

func requireCleanProfiles(t *testing.T, root string) {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(root, "aha-claude-login-*"))
	if err != nil || len(dirs) != 0 {
		t.Fatalf("temporary profiles remaining: %d (%v)", len(dirs), err)
	}
}

func TestClaudeLoginCompletesAutomaticallyAndWithPastedCallback(t *testing.T) {
	for _, auto := range []bool{true, false} {
		name := "callback"
		if auto {
			name = "automatic"
		}
		t.Run(name, func(t *testing.T) {
			m, tmp, _ := fixtureManager(t)
			if auto {
				t.Setenv("CLAUDE_FIXTURE_AUTO", "1")
			}
			login, err := m.StartLogin("Private account", false)
			if err != nil {
				t.Fatal(err)
			}
			if !auto {
				waiting := awaitLogin(t, m, login.ID, "awaiting_callback")
				if waiting.AuthorizationURL != "https://claude.ai/oauth/authorize?state=fixture-state" {
					t.Fatal("missing authorization URL")
				}
				if _, err := m.SubmitCallback(login.ID, "https://invalid.example/?access_token=ignored"); !errors.Is(err, ErrCallback) {
					t.Fatal("invalid callback accepted")
				}
				if _, err := m.SubmitCallback(login.ID, "http://localhost:1234/callback?code=fixture-code&state=fixture-state"); err != nil {
					t.Fatal(err)
				}
				if _, err := m.SubmitCallback(login.ID, "fixture-code#fixture-state"); !errors.Is(err, ErrLoginState) {
					t.Fatal("duplicate callback accepted")
				}
			}
			finished := awaitLogin(t, m, login.ID, "succeeded")
			if finished.Account == nil || finished.Account.Label != "Private account" || finished.AuthorizationURL != "" ||
				finished.Account.Usage == nil || finished.Account.UsageUpdatedAt == "" || finished.Account.UsageError != "" {
				t.Fatal("login did not return safe account information")
			}
			requireCleanProfiles(t, tmp)
		})
	}
}

func TestClaudeLoginCancellationTimeoutAndLimit(t *testing.T) {
	m, tmp, _ := fixtureManager(t)
	m.loginTTL = 500 * time.Millisecond
	ids := make([]string, maxActiveLogins)
	for i := range ids {
		login, err := m.StartLogin("", false)
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = login.ID
	}
	if _, err := m.StartLogin("", false); !errors.Is(err, ErrLoginLimit) {
		t.Fatal("concurrency limit not enforced")
	}
	login, err := m.CancelLogin(t.Context(), ids[0])
	if err != nil || login.Status != "cancelled" {
		t.Fatalf("cancel: %s %v", login.Status, err)
	}
	if _, err := m.SubmitCallback(ids[0], "fixture-code"); !errors.Is(err, ErrLoginState) {
		t.Fatal("cancelled login accepted callback")
	}
	for _, id := range ids[1:] {
		awaitLogin(t, m, id, "expired")
	}
	requireCleanProfiles(t, tmp)
	if items, err := m.List(t.Context()); err != nil || len(items) != 0 {
		t.Fatal("cancelled or expired login saved an account")
	}
}

func TestClaudeImportPreservesHostAndExistingCredential(t *testing.T) {
	m, tmp, secretPath := fixtureManager(t)
	home := t.TempDir()
	m.home = func() (string, error) { return home, nil }
	defaultDir := filepath.Join(home, ".claude")
	if err := os.Mkdir(defaultDir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(defaultDir, credentialName)
	if err := os.WriteFile(file, []byte(fixtureCredential), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := m.ImportLocal(t.Context())
	if err != nil || first.Email != "fixture@example.test" || first.SubscriptionType != "pro" || first.Usage == nil {
		t.Fatalf("local import failed: %v", err)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != fixtureCredential {
		t.Fatal("host login changed")
	}
	rejected := strings.ReplaceAll(fixtureCredential, "fixture-access", "fixture-access-rejected")
	if _, err := m.ImportJSON(t.Context(), rejected, ""); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("rejected import: %v", err)
	}
	_, raw, err := m.credential(t.Context(), first.ID)
	if err != nil || raw != fixtureCredential {
		t.Fatal("rejected import changed stored credentials")
	}
	rotated := strings.ReplaceAll(fixtureCredential, "fixture-refresh", "fixture-rotated")
	updated, err := m.ImportJSON(t.Context(), rotated, "new name")
	if err != nil || updated.ID != first.ID || updated.Label != first.Label || updated.Usage == nil || updated.UsageError != "" {
		t.Fatalf("reimport did not preserve the account: %v", err)
	}
	if _, ok := m.secrets.ClaudeCredential(first.CredentialRef); ok {
		t.Fatal("superseded secret survived")
	}
	stored, err := os.ReadFile(secretPath)
	if err != nil || !strings.Contains(string(stored), "claude-aes-gcm-v1:") ||
		strings.Contains(string(stored), "fixture-access") || strings.Contains(string(stored), "fixture-rotated") {
		t.Fatal("Claude secret was not encrypted")
	}
	reopened, err := secrets.Open(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if raw, ok := reopened.ClaudeCredential(updated.CredentialRef); !ok || raw != rotated {
		t.Fatal("encrypted credential did not reopen")
	}
	if _, ok := reopened.Get(updated.CredentialRef); ok {
		t.Fatal("generic secret lookup disclosed a Claude credential")
	}
	requireCleanProfiles(t, tmp)
}

func TestClaudeImportWhileAccountDeleting(t *testing.T) {
	m, _, _ := fixtureManager(t)
	ctx := t.Context()
	old, err := m.ImportJSON(ctx, fixtureCredential, "Old account")
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := m.LockAccount(ctx, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer unlock()
		if err := m.Delete(ctx, old.ID); err != nil {
			t.Fatal(err)
		}
		emailLess := strings.Replace(fixtureCredential, `"subscriptionType":"pro"`, `"subscriptionType":"fixture-email-less"`, 1)
		for _, incoming := range []struct{ name, raw string }{{"email", fixtureCredential}, {"refresh token", emailLess}} {
			short, cancel := context.WithTimeout(ctx, 2*time.Second)
			_, err := m.ImportJSON(short, incoming.raw, "")
			expired := short.Err()
			cancel()
			if expired != nil {
				t.Fatalf("%s import waited for the held account lock: %v", incoming.name, err)
			}
			if err == nil || !strings.Contains(err.Error(), "deletion is in progress") {
				t.Fatalf("%s import did not report pending deletion: %v", incoming.name, err)
			}
		}

		short, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		otherRaw := strings.Replace(fixtureCredential, "fixture-refresh", "fixture-other-refresh", 1)
		other, err := m.ImportJSON(short, otherRaw, "Other account")
		if err != nil || other.Email != "other@example.test" || other.ID == old.ID {
			t.Fatalf("other email could not import while the old lock was held: %v", err)
		}
		if err := m.Reconcile(short); err != nil {
			t.Fatalf("Reconcile was blocked by a held account lock: %v", err)
		}
		if _, ok := m.secrets.ClaudeCredential(old.CredentialRef); !ok {
			t.Fatal("old credential was removed before the holder released the lock")
		}
		if err := m.Select(short, other.ID); err != nil {
			t.Fatalf("Reconcile removed the other account's credential: %v", err)
		}
	}()
	awaitClaudeAccountDeleted(t, m, old)
	fresh, err := m.ImportJSON(ctx, fixtureCredential, "New account")
	if err != nil || fresh.Email != old.Email || fresh.ID == old.ID || fresh.CredentialRef == old.CredentialRef {
		t.Fatalf("reimport after cleanup did not create a new account: %v", err)
	}
	if _, ok := m.secrets.ClaudeCredential(old.CredentialRef); ok {
		t.Fatal("reimport restored the old credential reference")
	}
	if err := m.Select(ctx, fresh.ID); err != nil {
		t.Fatalf("replacement was not usable: %v", err)
	}
}

func TestClaudeProfileRefreshCleanupAndAccountLock(t *testing.T) {
	m, _, _ := fixtureManager(t)
	ctx := t.Context()
	account, err := m.ImportJSON(ctx, fixtureCredential, "Profile")
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := m.LockAccount(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	unlock = sync.OnceFunc(unlock)
	defer unlock()
	waiting, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer cancel()
	if _, err := m.LockAccount(waiting, account.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lock did not serialize: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "config")
	runner := workspace.LocalRunner{}
	item := domain.Workspace{Transport: "native"}
	profile, err := m.PrepareProfile(ctx, account.ID, item, runner, dir)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, credentialName)
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("profile credential permissions: %v", err)
	}
	refresh := strings.ReplaceAll(fixtureCredential, "fixture-refresh", "fixture-refresh-rotated")
	if err := os.WriteFile(file, []byte(refresh), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.SyncProfile(ctx, account.ID, profile); err != nil {
		t.Fatal(err)
	}
	_, raw, err := m.credential(ctx, account.ID)
	if err != nil || raw != refresh {
		t.Fatal("refresh did not reach encrypted storage")
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("profile credential remained")
	}
	profile, err = m.PrepareProfile(ctx, account.ID, item, runner, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.SyncProfile(ctx, account.ID, profile); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("malformed update: %v", err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed sync left plaintext")
	}
	_, raw, err = m.credential(ctx, account.ID)
	if err != nil || raw != refresh {
		t.Fatal("failed sync overwrote stored credential")
	}

	deleteCtx, cancelDelete := context.WithTimeout(ctx, time.Second)
	defer cancelDelete()
	if err := m.Delete(deleteCtx, account.ID); err != nil {
		t.Fatalf("delete waited while a Turn was preparing: %v", err)
	}
	if _, err := m.PrepareProfile(ctx, account.ID, item, runner, dir); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Turn preparation accepted a pending account: %v", err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Turn preparation wrote a credential for the pending account: %v", err)
	}
	if _, ok := m.secrets.ClaudeCredential(account.CredentialRef); !ok {
		t.Fatal("deletion removed the vault credential before preparation released the lock")
	}
	unlock()
	awaitClaudeAccountDeleted(t, m, account)
}

func TestClaudeDeleteRetriesCredentialCleanup(t *testing.T) {
	m, _, secretPath := fixtureManager(t)
	ctx := t.Context()
	account, err := m.ImportJSON(ctx, fixtureCredential, "Busy")
	if err != nil {
		t.Fatal(err)
	}
	// A directory at the vault path prevents the secret store's atomic rename.
	backup := secretPath + ".saved"
	if err := os.Rename(secretPath, backup); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(secretPath, 0700); err != nil {
		t.Fatal(err)
	}
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := m.Delete(requestCtx, account.ID); err != nil {
		t.Fatalf("committed deletion returned a cleanup failure: %v", err)
	}
	cancel()
	if item, err := m.store.ClaudeAccount(ctx, account.ID); err != nil || !item.DeletionPending {
		t.Fatalf("cleanup failure lost the deletion marker: %v", err)
	}
	if err := m.Select(ctx, account.ID); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("pending account became selectable: %v", err)
	}
	unlock, err := m.LockAccount(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer unlock()
		if err := os.Remove(secretPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(backup, secretPath); err != nil {
			t.Fatal(err)
		}
	}()
	awaitClaudeAccountDeleted(t, m, account)
	reopened, err := secrets.Open(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(reopened.ClaudeCredentialRefs()) != 0 {
		t.Fatal("retry left a credential on disk")
	}
}

func awaitClaudeAccountDeleted(t *testing.T, m *Manager, account domain.ClaudeAccount) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		item, err := m.store.ClaudeAccount(t.Context(), account.ID)
		if err != nil {
			t.Fatal(err)
		}
		if item.Status == domain.ClaudeAccountDeleted && !item.DeletionPending {
			if _, ok := m.secrets.ClaudeCredential(account.CredentialRef); ok {
				t.Fatal("credential survived the final deletion status")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("background deletion did not finish")
}

func TestClaudeReconcileFinishesInterruptedDeletion(t *testing.T) {
	for _, stage := range []string{"marked", "secret removed"} {
		t.Run(stage, func(t *testing.T) {
			ctx := t.Context()
			m, _, secretPath := fixtureManager(t)
			account, err := m.ImportJSON(ctx, fixtureCredential, "Historical")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.store.MarkClaudeAccountForDeletion(ctx, account.ID); err != nil {
				t.Fatal(err)
			}
			if stage == "secret removed" {
				if err := m.secrets.DeleteClaudeCredential(account.CredentialRef); err != nil {
					t.Fatal(err)
				}
			}
			vault, err := secrets.Open(secretPath)
			if err != nil {
				t.Fatal(err)
			}
			restarted := New(ctx, m.store, vault, m.binary, nil, WithUsageEndpoint(m.usageEndpoint))
			if err := restarted.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			if err := restarted.Reconcile(ctx); err != nil {
				t.Fatalf("repeated reconcile: %v", err)
			}
			deleted, err := m.store.ClaudeAccount(ctx, account.ID)
			if err != nil || deleted.Status != domain.ClaudeAccountDeleted || deleted.DeletionPending || deleted.CredentialConfigured || deleted.Email != account.Email {
				t.Fatalf("reconcile did not finish deletion: %v", err)
			}
			if refs := vault.ClaudeCredentialRefs(); len(refs) != 0 {
				t.Fatal("reconcile left a credential")
			}
			reimported, err := restarted.ImportJSON(ctx, fixtureCredential, "Replacement")
			if err != nil || reimported.ID == account.ID || reimported.Email != account.Email || reimported.CredentialRef == account.CredentialRef {
				t.Fatalf("reimport did not create a separate account: %v", err)
			}
		})
	}
}

type loginTestProxy struct{}

func (loginTestProxy) ApplyEnvironment(_ context.Context, env map[string]string) error {
	env["HTTPS_PROXY"] = "http://example.test:8080"
	return nil
}

func TestClaudeLoginProxyIsOptIn(t *testing.T) {
	manager := &Manager{proxy: loginTestProxy{}}
	for _, enabled := range []bool{true, false} {
		env, err := manager.authEnvironment(t.Context(), "/isolated", enabled)
		if err != nil {
			t.Fatal(err)
		}
		if env["HTTPS_PROXY"] != env["https_proxy"] || (env["HTTPS_PROXY"] != "") != enabled {
			t.Fatal("login proxy did not follow the owner’s choice")
		}
	}
}
