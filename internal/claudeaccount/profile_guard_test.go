package claudeaccount

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

func claudeGuardFixture(t *testing.T) (*Manager, *store.Store, *secrets.FileStore, domain.ClaudeAccount, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	v, err := secrets.Open(filepath.Join(root, "test-store"))
	if err != nil {
		t.Fatal(err)
	}
	a := domain.ClaudeAccount{ID: "B", Label: "B", Email: "b@example.test", OrgName: "org-B", Status: "ready", CredentialRef: "claude-account/B/fixture", CredentialConfigured: true, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if db.InsertClaudeAccount(t.Context(), a) != nil || v.PutClaudeCredential(a.CredentialRef, fixtureCredential) != nil {
		t.Fatal("seed")
	}
	return New(t.Context(), db, v, "unused", nil), db, v, a, filepath.Join(root, "turn")
}

func TestClaudeProfileSelectedDuringTurn(t *testing.T) {
	m, _, v, a, dir := claudeGuardFixture(t)
	ctx := t.Context()
	p, err := m.PrepareProfile(ctx, a.ID, domain.Workspace{Transport: "native"}, workspace.LocalRunner{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	file := filepath.Join(dir, credentialName)
	if os.WriteFile(file, []byte(renewedFixtureCredential), 0600) != nil {
		t.Fatal("fixture")
	}
	if m.SyncProfile(ctx, a.ID, p) == nil {
		t.Error("accepted profile now selected by host")
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != renewedFixtureCredential {
		t.Error("removed host login")
	}
	if stored, _ := v.ClaudeCredential(a.CredentialRef); stored != fixtureCredential {
		t.Error("imported external change")
	}
}

func TestClaudeProfileOwnership(t *testing.T) {
	m, db, v, a, dir := claudeGuardFixture(t)
	ctx := t.Context()
	ws := domain.Workspace{Transport: "native"}
	prepare := func(path string) Profile {
		t.Helper()
		p, err := m.PrepareProfile(ctx, a.ID, ws, workspace.LocalRunner{}, path)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Neither an implicit nor an explicit default may become a temporary profile.
	defaultDir := filepath.Join(filepath.Dir(dir), ".claude")
	if _, err := m.PrepareProfile(ctx, a.ID, ws, workspace.LocalRunner{}, defaultDir); err == nil {
		t.Fatal("implicit default accepted")
	}
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if _, err := m.PrepareProfile(ctx, a.ID, ws, workspace.LocalRunner{}, dir); err == nil {
		t.Fatal("explicit default accepted")
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if os.Mkdir(dir, 0700) != nil {
		t.Fatal("fixture")
	}
	file := filepath.Join(dir, credentialName)
	write := func(path string) {
		if os.WriteFile(path, []byte("unrelated"), 0600) != nil {
			t.Fatal("create fixture")
		}
	}
	intact := func(path string) {
		if b, err := os.ReadFile(path); err != nil || string(b) != "unrelated" {
			t.Fatal("unrelated state changed")
		}
	}
	write(file)
	write(file + ".tmp")
	rejected, err := m.PrepareProfile(ctx, a.ID, ws, workspace.LocalRunner{}, dir)
	if err == nil {
		t.Fatal("existing login overwritten")
	}
	_ = rejected.RemoveCredential(ctx)
	intact(file)
	intact(file + ".tmp")
	if os.Remove(file) != nil {
		t.Fatal("fixture cleanup")
	}
	p := prepare(dir)
	if err := p.RemoveCredential(ctx); err != nil {
		t.Fatal(err)
	}
	next := prepare(dir)
	if err := p.RemoveCredential(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := next.ReadCredential(ctx, MaxCredentialBytes); err != nil {
		t.Fatal("old cleanup removed next task")
	}
	if m.SyncProfile(ctx, "other", next) == nil {
		t.Fatal("wrong account")
	}
	restarted := New(ctx, db, v, "unused", nil)
	if restarted.SyncProfile(ctx, a.ID, next) == nil {
		t.Fatal("foreign manager accepted receipt")
	}
	if _, err := restarted.PrepareProfile(ctx, a.ID, ws, workspace.LocalRunner{}, dir); err == nil {
		t.Fatal("restart claimed an existing profile")
	}
	if os.Rename(file, file+".saved") != nil {
		t.Fatal("replace")
	}
	write(file)
	if m.SyncProfile(ctx, a.ID, next) == nil {
		t.Fatal("accepted replacement")
	}
	intact(file)
	intact(file + ".tmp")
	if got, _ := v.ClaudeCredential(a.CredentialRef); got != fixtureCredential {
		t.Fatal("replaced managed state")
	}
}

func TestClaudeProfileRejectsStaleAndCanceled(t *testing.T) {
	m, _, v, a, dir := claudeGuardFixture(t)
	for _, kind := range []string{"cancel", "timeout", "replace", "delete", "aba"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			if v.PutClaudeCredential(a.CredentialRef, fixtureCredential) != nil {
				t.Fatal("seed")
			}
			p, err := m.PrepareProfile(ctx, a.ID, domain.Workspace{Transport: "native"}, workspace.LocalRunner{}, dir)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, credentialName)
			if os.WriteFile(path, []byte(renewedFixtureCredential), 0600) != nil {
				t.Fatal("fixture")
			}
			want := fixtureCredential
			switch kind {
			case "replace":
				want = strings.Replace(fixtureCredential, "fixture-access", "newer-fixture", 1)
				err = v.PutClaudeCredential(a.CredentialRef, want)
			case "delete", "aba":
				err = v.DeleteClaudeCredential(a.CredentialRef)
				if kind == "aba" && err == nil {
					err = v.PutClaudeCredential(a.CredentialRef, fixtureCredential)
				} else {
					want = ""
				}
			case "cancel":
				c, stop := context.WithCancel(ctx)
				stop()
				ctx = c
			case "timeout":
				c, stop := context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer stop()
				ctx = c
			}
			if err != nil {
				t.Fatal(err)
			}
			err = m.SyncProfile(ctx, a.ID, p)
			if err == nil || (ctx.Err() != nil && !errors.Is(err, ctx.Err())) {
				t.Fatal("non-current completion accepted or cancellation masked")
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("own temporary data remained")
			}
			if raw, _ := v.ClaudeCredential(a.CredentialRef); raw != want {
				t.Fatal("managed account changed")
			}
		})
	}
}

func TestClaudeProfileRotationIdentity(t *testing.T) {
	m, _, _, a, dir := claudeGuardFixture(t)
	for _, kind := range []string{"wrong", "missing-org", "changed", "timeout", "valid"} {
		t.Run(kind, func(t *testing.T) {
			p, err := m.PrepareProfile(t.Context(), a.ID, domain.Workspace{Transport: "native"}, workspace.LocalRunner{}, dir)
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, credentialName)
			if os.WriteFile(file, []byte(renewedFixtureCredential), 0600) != nil {
				t.Fatal("fixture")
			}
			p.source.runner = &rotationRunner{kind: kind, file: file, email: a.Email}
			err = m.SyncProfile(t.Context(), a.ID, p)
			if kind == "valid" {
				if raw, _ := m.secrets.ClaudeCredential(a.CredentialRef); err != nil || raw != renewedFixtureCredential {
					t.Fatal("verified renewal lost")
				}
				return
			}
			if kind == "timeout" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("timeout masked")
			}
			if err == nil {
				t.Fatal("unverified renewal accepted")
			}
			if raw, _ := m.secrets.ClaudeCredential(a.CredentialRef); raw != fixtureCredential {
				t.Fatal("wrong renewal saved")
			}
		})
	}
}

type rotationRunner struct{ kind, file, email string }

func (r *rotationRunner) Run(ctx context.Context, c workspace.Command, _ workspace.LineHandler) (workspace.Result, error) {
	if c.Executable == "sh" {
		return workspace.Result{Stdout: "/fixture/claude"}, nil
	}
	if r.kind == "timeout" {
		return workspace.Result{}, context.DeadlineExceeded
	}
	org := "org-B"
	if r.kind == "missing-org" {
		org = ""
	}
	if r.kind == "wrong" {
		r.email = "other@example.test"
	}
	if r.kind == "changed" {
		if err := os.WriteFile(r.file, []byte(fixtureCredential), 0600); err != nil {
			return workspace.Result{}, err
		}
	}
	data, _ := json.Marshal(map[string]any{"authMethod": "claude.ai", "loggedIn": true, "email": r.email, "orgName": org})
	return workspace.Result{Stdout: string(data)}, nil
}

// This runner never resolves or invokes an installed CLI. The quota path
// gets a fresh isolated directory without any cached account metadata.
type renewalStatusRunner struct {
	email, org, updated string
	wrongDir            bool
}

func (r renewalStatusRunner) Run(_ context.Context, c workspace.Command, _ workspace.LineHandler) (workspace.Result, error) {
	if c.Executable == "sh" {
		return workspace.Result{Stdout: "/fixture/claude"}, nil
	}
	if c.Executable != "/fixture/claude" || strings.Join(c.Args, " ") != "auth status --json" || c.Dir == "" || c.Env["CLAUDE_CONFIG_DIR"] != c.Dir {
		return workspace.Result{}, errors.New("unexpected invocation")
	}
	if _, err := os.Stat(filepath.Join(c.Dir, ".claude.json")); !os.IsNotExist(err) {
		return workspace.Result{}, errors.New("unexpected cached account")
	}
	if r.updated != "" {
		if err := os.WriteFile(filepath.Join(c.Dir, credentialName), []byte(r.updated), 0600); err != nil {
			return workspace.Result{}, err
		}
	}
	dir := c.Dir
	if r.wrongDir {
		dir += ".other"
	}
	data, _ := json.Marshal(map[string]any{"loggedIn": true, "authMethod": "claude.ai", "email": r.email, "orgName": r.org, "configDirectory": dir})
	return workspace.Result{Stdout: string(data)}, nil
}

func TestClaudeRecheckRenewalEvidence(t *testing.T) {
	m, db, v, item, _ := claudeGuardFixture(t)
	partial := strings.Replace(fixtureCredential, "fixture-refresh", "fixture-next", 1)
	for _, tc := range []struct {
		label, known, reported, email, next string
		wrongDir, accept                    bool
	}{
		{"matching", "org-B", "org-B", item.Email, renewedFixtureCredential, false, true},
		{"missing-known-org", "org-B", "", item.Email, partial, false, false},
		{"other-org", "org-B", "other", item.Email, partial, false, false},
		{"no-org-continuity", "", "", item.Email, partial, false, true},
		{"no-org-new-pair", "", "", item.Email, renewedFixtureCredential, false, false},
		{"no-email", "", "", "", partial, false, false},
		{"wrong-email", "", "", "else@example.test", partial, false, false},
		{"other-directory", "", "", item.Email, partial, true, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			item.OrgName = tc.known
			if err := db.ReplaceClaudeAccountCredential(t.Context(), item); err != nil {
				t.Fatal(err)
			}
			m.runner = renewalStatusRunner{tc.email, tc.reported, tc.next, tc.wrongDir}
			result, err := m.recheckCredential(t.Context(), item, fixtureCredential)
			if (err == nil) != tc.accept || (tc.accept && result != tc.next) {
				t.Fatal("unexpected renewal decision")
			}
			if raw, _ := v.ClaudeCredential(item.CredentialRef); raw != fixtureCredential {
				t.Fatal("recheck wrote to store")
			}
		})
	}
}

func TestClaudeProfileAtomicSaveAndReuse(t *testing.T) {
	m, _, v, a, dir := claudeGuardFixture(t)
	ctx := t.Context()
	path := filepath.Join(dir, credentialName)
	prepare := func() Profile {
		t.Helper()
		p, err := m.PrepareProfile(ctx, a.ID, domain.Workspace{Transport: "native"}, workspace.LocalRunner{}, dir)
		if err != nil {
			t.Fatal(err)
		}
		p.source.runner = renewalStatusRunner{email: a.Email, org: a.OrgName}
		return p
	}
	p := prepare()
	if os.WriteFile(path+".new", []byte(renewedFixtureCredential), 0600) != nil || os.Rename(path+".new", path) != nil {
		t.Fatal("atomic fixture")
	}
	if _, err := p.ReadCredential(ctx, MaxCredentialBytes); err == nil {
		t.Fatal("accepted replacement without verification")
	}
	if err := m.SyncProfile(ctx, a.ID, p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("renewed temporary data remained")
	}
	next := prepare()
	if raw, err := next.ReadCredential(ctx, MaxCredentialBytes); err != nil || raw != renewedFixtureCredential {
		t.Fatal("next run did not get verified renewal")
	}
	if m.SyncProfile(ctx, a.ID, p) == nil {
		t.Fatal("old handle replayed")
	}
	if err := m.SyncProfile(ctx, a.ID, next); err != nil {
		t.Fatal(err)
	}
	foreign := prepare()
	foreign.source.runner = renewalStatusRunner{email: a.Email, org: "outside"}
	external := strings.Replace(renewedFixtureCredential, "fixture-renewed-access", "fixture-outside", 1)
	if os.WriteFile(path+".new", []byte(external), 0600) != nil || os.Rename(path+".new", path) != nil {
		t.Fatal("external fixture")
	}
	if err := m.SyncProfile(ctx, a.ID, foreign); !errors.Is(err, workspace.ErrClaudeProfileOwnership) {
		t.Fatal("unrelated file claimed")
	}
	if data, _ := os.ReadFile(path); string(data) != external {
		t.Fatal("removed foreign file")
	}
	if data, _ := v.ClaudeCredential(a.CredentialRef); data != renewedFixtureCredential {
		t.Fatal("changed managed value")
	}
}
