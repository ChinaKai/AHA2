package codexaccount

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

func profileMarker(version string) string {
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"b@example.test"}`))
	return `{"tokens":{"access_token":"fixture-` + version + `","account_id":"scope-B","id_token":"fixture.` + claims + `.fixture"}}`
}
func profileGuardFixture(t *testing.T) (*Manager, *store.Store, *secrets.FileStore, domain.CodexAccount) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	v, err := secrets.Open(filepath.Join(root, "test-store"))
	if err != nil {
		t.Fatal(err)
	}
	a := domain.CodexAccount{ID: "B", Label: "B", Email: "b@example.test", AccountID: "scope-B", Status: "ready", CredentialRef: credentialRef("B"), CredentialConfigured: true, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if db.UpsertCodexAccount(t.Context(), a) != nil || v.PutMany(map[string]string{a.CredentialRef: profileMarker("1")}) != nil {
		t.Fatal("seed")
	}
	return New(t.Context(), db, v, "", "unused"), db, v, a
}

func TestCodexProfileDelayedCompletion(t *testing.T) {
	m, _, v, a := profileGuardFixture(t)
	ctx, ws, dir := t.Context(), domain.Workspace{Transport: "native"}, t.TempDir()
	early, err := m.PrepareProfile(ctx, a.ID, ws, dir, "first")
	if err != nil {
		t.Fatal(err)
	}
	late, err := m.PrepareProfile(ctx, a.ID, ws, dir, "second")
	if err != nil {
		t.Fatal(err)
	}
	if os.WriteFile(filepath.Join(early.Dir(), "auth.json"), []byte(profileMarker("2")), 0600) != nil ||
		os.WriteFile(filepath.Join(late.Dir(), "auth.json"), []byte(profileMarker("3")), 0600) != nil {
		t.Fatal("fixture")
	}
	m.SyncProfile(ctx, a.ID, ws, late)
	if got, _ := v.Get(a.CredentialRef); got != profileMarker("3") {
		t.Fatal("fresh completion lost")
	}
	m.SyncProfile(ctx, a.ID, ws, early)
	if got, _ := v.Get(a.CredentialRef); got != profileMarker("3") {
		t.Fatal("delayed B2 replaced B3")
	}
}

func TestCodexProfileConflicts(t *testing.T) {
	for _, scenario := range []string{"bundle", "delete", "recreate", "missing-scope", "wrong-scope", "cancel", "restart", "replay", "wrong-target"} {
		t.Run(scenario, func(t *testing.T) {
			m, db, v, a := profileGuardFixture(t)
			ctx, ws, dir := t.Context(), domain.Workspace{Transport: "native"}, t.TempDir()
			p, err := m.PrepareProfile(ctx, a.ID, ws, dir, "shared")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = m.PrepareProfile(ctx, a.ID, ws, dir, "shared"); !errors.Is(err, ErrProfileConflict) {
				t.Fatal("overlapping writer")
			}
			content, want := profileMarker("2"), profileMarker("1")
			switch scenario {
			case "bundle":
				want = profileMarker("3")
				if v.PutMany(map[string]string{a.CredentialRef: want}) != nil {
					t.Fatal("bundle")
				}
			case "delete", "recreate":
				if m.Delete(ctx, a.ID) != nil {
					t.Fatal("delete")
				}
				if scenario == "recreate" {
					if db.UpsertCodexAccount(ctx, a) != nil || v.PutMany(map[string]string{a.CredentialRef: want}) != nil {
						t.Fatal("recreate")
					}
				}
			case "wrong-scope":
				content = strings.Replace(content, "scope-B", "scope-C", 1)
			case "missing-scope":
				content = strings.Replace(content, "scope-B", "", 1)
			case "cancel":
				cancelled, stop := context.WithCancel(ctx)
				stop()
				ctx = cancelled
			case "restart":
				m = New(ctx, db, v, "", "unused")
			case "replay":
				if m.SyncProfile(ctx, a.ID, ws, p) != nil {
					t.Fatal("initial completion")
				}
			case "wrong-target":
				ws.ID = "other"
			}
			if os.WriteFile(filepath.Join(p.Dir(), "auth.json"), []byte(content), 0600) != nil {
				t.Fatal("write")
			}
			if err = m.SyncProfile(ctx, a.ID, ws, p); err == nil {
				t.Fatal("unexpected acceptance")
			}
			got, ok := v.Get(a.CredentialRef)
			if scenario == "delete" {
				if _, err := db.CodexAccount(t.Context(), a.ID); !errors.Is(err, sql.ErrNoRows) || ok {
					t.Fatal("deletion undone")
				}
			} else if !ok || got != want {
				t.Fatal("stale update persisted")
			}
		})
	}
}

func TestCodexCallbackRejectedAfterExchange(t *testing.T) {
	for _, scenario := range []string{"expire", "cancel", "renew", "delete"} {
		t.Run(scenario, func(t *testing.T) {
			m, db, v, a := profileGuardFixture(t)
			login, err := m.StartOAuthLogin()
			if err != nil {
				t.Fatal("login")
			}
			u, _ := url.Parse(login.AuthURL)
			callback := oauthRedirectURI + "?code=fixture&state=" + url.QueryEscape(u.Query().Get("state"))
			claims := map[string]any{"email": a.Email, "https://api.openai.com/auth": map[string]any{"chatgpt_account_id": a.AccountID}}
			reply := unsignedJWT(t, claims)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				switch scenario {
				case "expire":
					m.mu.Lock()
					m.logins[login.ID].expiresAt = time.Now().Add(-time.Second)
					m.mu.Unlock()
				case "cancel":
					if m.CancelLogin(login.ID) != nil {
						t.Error("cancel")
					}
				case "renew":
					if v.PutMany(map[string]string{a.CredentialRef: profileMarker("3")}) != nil {
						t.Error("renew")
					}
				case "delete":
					if m.Delete(t.Context(), a.ID) != nil {
						t.Error("delete")
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "fixture", "refresh_token": "fixture", "id_token": reply})
			}))
			defer srv.Close()
			m.tokenURL = srv.URL
			if _, err = m.SubmitCallback(t.Context(), login.ID, callback, ""); err == nil {
				t.Fatal("late callback accepted")
			}
			rows, _ := db.ListCodexAccounts(t.Context())
			if scenario == "delete" {
				if len(rows) != 0 {
					t.Fatal("recreated deleted row")
				}
				return
			}
			want := profileMarker("1")
			if scenario == "renew" {
				want = profileMarker("3")
			}
			if got, _ := v.Get(a.CredentialRef); got != want || len(rows) != 1 {
				t.Fatal("late callback changed account")
			}
		})
	}
}

func TestCodexProfileRejectsLateRefreshAndDeletedMetadata(t *testing.T) {
	m, db, v, a := profileGuardFixture(t)
	ctx := t.Context()
	initial := strings.Replace(profileMarker("1"), `"tokens":{`, `"tokens":{"refresh_token":"fixture",`, 1)
	if v.PutMany(map[string]string{a.CredentialRef: initial}) != nil {
		t.Fatal("seed")
	}
	m.detectVersion = func(context.Context, string) (string, error) { return "0.177.3", nil }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/refresh" {
			if v.PutMany(map[string]string{a.CredentialRef: profileMarker("3")}) != nil {
				t.Error("rotation")
			}
			_, _ = w.Write([]byte(`{"access_token":"fixture-2"}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	m.SetHTTPEndpoints(srv.URL+"/refresh", srv.URL+"/usage", srv.URL+"/models")
	if _, err := m.RefreshAccount(ctx, a.ID); !errors.Is(err, ErrProfileConflict) {
		t.Fatal("stale refresh not rejected")
	}
	if got, _ := v.Get(a.CredentialRef); got != profileMarker("3") {
		t.Fatal("late refresh replaced new state")
	}
	if m.Delete(ctx, a.ID) != nil {
		t.Fatal("delete")
	}
	if db.TouchCodexAccount(ctx, a, time.Now()) == nil || db.UpdateCodexRefresh(ctx, a, a) == nil || db.UpdateCodexLogin(ctx, a, a) == nil {
		t.Fatal("updated a deleted row")
	}
	if _, err := db.CodexAccount(ctx, a.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("deleted row returned")
	}
}

func TestCodexTaskDirectoryCannotClaimHost(t *testing.T) {
	m, _, v, a := profileGuardFixture(t)
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("CODEX_HOME", "")
	ctx, ws := t.Context(), domain.Workspace{Transport: "native"}
	home := runtimeProfileDir(ws, root, "one")
	prepare := func() (*Profile, error) { return m.PrepareProfile(ctx, a.ID, ws, root, "one") }
	t.Setenv("CODEX_HOME", home)
	if _, err := prepare(); !errors.Is(err, ErrProfileConflict) {
		t.Fatal("selected directory claimed")
	}
	t.Setenv("CODEX_HOME", "")
	p, err := prepare()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", home)
	if os.WriteFile(filepath.Join(home, "auth.json"), []byte(profileMarker("2")), 0600) != nil {
		t.Fatal("fixture")
	}
	if !errors.Is(m.SyncProfile(ctx, a.ID, ws, p), ErrProfileConflict) {
		t.Fatal("external change accepted")
	}
	if got, _ := v.Get(a.CredentialRef); got != profileMarker("1") {
		t.Fatal("host replaced managed credential")
	}
	t.Setenv("CODEX_HOME", "")
	config := filepath.Join(home, "config.toml")
	if os.WriteFile(config, []byte("unrelated"), 0600) != nil {
		t.Fatal("fixture")
	}
	if _, err := prepare(); !errors.Is(err, ErrProfileConflict) {
		t.Fatal("accepted unrelated config")
	}
	if data, err := os.ReadFile(config); err != nil || string(data) != "unrelated" {
		t.Fatal("overwrote config")
	}
	if data, err := os.ReadFile(filepath.Join(home, "auth.json")); err != nil || string(data) != profileMarker("2") {
		t.Fatal("overwrote existing login before checking config")
	}
}
