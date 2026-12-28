package claudeaccount

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

func syntheticClaudeCred(access, refresh string, expiresAt int64) string {
	payload := map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":      access,
			"refreshToken":     refresh,
			"expiresAt":        expiresAt,
			"scopes":           []string{"user:inference", "user:profile"},
			"subscriptionType": "max",
		},
	}
	raw, _ := json.Marshal(payload)
	return string(raw)
}

func setupClaudeSwitchManager(t *testing.T) (*Manager, string, *time.Time, map[string]domain.ClaudeAccount) {
	t.Helper()
	m, _, _ := fixtureManager(t)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	m.clock = func() time.Time { return now }
	home := t.TempDir()
	m.home = func() (string, error) { return home, nil }
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	// Fake native Claude CLI that reads .credentials.json + .claude.json dynamically
	// and forbids any interactive `auth login`.
	script := `#!/bin/sh
set -eu
if [ "$*" = "--version" ]; then echo '2.1.337 (Claude Code)'; exit; fi
case "$*" in
  *login*) echo "interactive login forbidden" >&2; exit 99 ;;
  "auth status --json")
    cred="$HOME/.claude/.credentials.json"
    if [ -n "${CLAUDE_CONFIG_DIR:-}" ]; then cred="$CLAUDE_CONFIG_DIR/.credentials.json"; fi
    [ -f "$cred" ] || { echo '{"loggedIn":false}'; exit 1; }
    if grep -q 'access-a' "$cred"; then
      echo '{"loggedIn":true,"authMethod":"claude.ai","email":"a@example.test","orgName":"OrgA","subscriptionType":"max"}'
    elif grep -q 'access-b' "$cred"; then
      echo '{"loggedIn":true,"authMethod":"claude.ai","email":"b@example.test","orgName":"OrgB","subscriptionType":"max"}'
    elif grep -q 'access-c' "$cred"; then
      echo '{"loggedIn":true,"authMethod":"claude.ai","email":"c@example.test","orgName":"OrgC","subscriptionType":"max"}'
    else
      echo '{"loggedIn":false}'
      exit 1
    fi
    ;;
  *) exit 9 ;;
esac
`
	m.binary = filepath.Join(home, "fake-claude")
	if err := os.WriteFile(m.binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)

	accounts := map[string]domain.ClaudeAccount{}
	seed := func(id, email, org, access, refresh string, expires int64) {
		item := domain.ClaudeAccount{
			ID:                   id,
			Email:                email,
			OrgName:              org,
			Label:                id,
			SubscriptionType:     "max",
			Status:               "ready",
			CredentialRef:        "claude-account/" + id + "/cred",
			CredentialConfigured: true,
			CreatedAt:            now,
			UpdatedAt:            now,
		}
		if err := m.store.InsertClaudeAccount(t.Context(), item); err != nil {
			t.Fatal(err)
		}
		if err := m.secrets.PutClaudeCredential(item.CredentialRef, syntheticClaudeCred(access, refresh, expires)); err != nil {
			t.Fatal(err)
		}
		accounts[id] = item
	}
	seed("claude-a", "a@example.test", "OrgA", "access-a-1", "refresh-a-1", 4102444800000)
	seed("claude-b", "b@example.test", "OrgB", "access-b-1", "refresh-b-1", 4102444800000)
	seed("claude-c", "c@example.test", "OrgC", "access-c-1", "refresh-c-1", 4102444800000)
	seed("claude-setup", "setup@example.test", "OrgSetup", "access-setup-only", "", 4102444800000)
	return m, home, &now, accounts
}

func confirmClaudeSwitch(t *testing.T, m *Manager, target domain.ClaudeAccount) workspace.LocalSwitchConfirmation {
	t.Helper()
	items, err := m.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	status, info, token, _ := m.IssueSwitchConfirmation(t.Context(), items, true)
	return workspace.LocalSwitchConfirmation{
		Host:        info.Host,
		HostOS:      info.OS,
		HostUser:    info.User,
		Email:       target.Email,
		Scope:       target.OrgName,
		LocalState:  status.State,
		SwitchToken: token,
		Confirmed:   true,
	}
}

func TestClaudeSwitchLocalFourStartStatesPreservesFieldsAndRoundTrip(t *testing.T) {
	states := []struct {
		name      string
		setup     func(t *testing.T, m *Manager, home string) func()
		wantState string
		hasMCP    bool
	}{
		{
			name:      "no_local_login",
			setup:     func(t *testing.T, m *Manager, home string) func() { return func() {} },
			wantState: "none",
		},
		{
			name: "local_a_idle_with_unrelated_fields",
			setup: func(t *testing.T, m *Manager, home string) func() {
				dir := filepath.Join(home, ".claude")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				// Include unrelated mcpOAuth field and strictly newer expiresAt for A.
				cred := `{"claudeAiOauth":{"accessToken":"access-a-newer","refreshToken":"refresh-a-newer","expiresAt":4102444999000,"scopes":["user:profile"]},"mcpOAuth":{"github":{"accessToken":"keep-mcp-token","server":"https://mcp.example.test"}},"extraKey":42}`
				if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(cred), 0o600); err != nil {
					t.Fatal(err)
				}
				cfg := `{"hasCompletedOnboarding":true,"projects":{"/work":{"allowedTools":["Read"]}},"oauthAccount":{"emailAddress":"a@example.test","organizationName":"OrgA"}}`
				if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(cfg), 0o600); err != nil {
					t.Fatal(err)
				}
				return func() {}
			},
			wantState: "matched",
			hasMCP:    true,
		},
		{
			name: "local_a_in_use",
			setup: func(t *testing.T, m *Manager, home string) func() {
				dir := filepath.Join(home, ".claude")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(syntheticClaudeCred("access-a-1", "refresh-a-1", 4102444800000)), 0o600); err != nil {
					t.Fatal(err)
				}
				releaseHost, err := m.UseHostLogin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				releaseAcct, err := m.LockAccount(t.Context(), "claude-a")
				if err != nil {
					releaseHost()
					t.Fatal(err)
				}
				return func() {
					releaseAcct()
					releaseHost()
				}
			},
			wantState: "matched",
		},
		{
			name: "local_a_unknown",
			setup: func(t *testing.T, m *Manager, home string) func() {
				dir := filepath.Join(home, ".claude")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"unrecognized-token","expiresAt":4102444800000},"mcpOAuth":{"keep":"unknown-start"}}`), 0o600); err != nil {
					t.Fatal(err)
				}
				return func() {}
			},
			wantState: "unknown",
		},
	}

	for _, tc := range states {
		t.Run(tc.name, func(t *testing.T) {
			m, home, _, accounts := setupClaudeSwitchManager(t)
			cleanup := tc.setup(t, m, home)
			defer cleanup()

			items, _ := m.List(t.Context())
			before := m.LocalStatus(t.Context(), items, true)
			if before.State != tc.wantState {
				t.Fatalf("got start state %q, want %q", before.State, tc.wantState)
			}

			resB, err := m.SwitchLocal(t.Context(), "claude-b", confirmClaudeSwitch(t, m, accounts["claude-b"]))
			if err != nil {
				t.Fatalf("switch to B failed: %v", err)
			}
			if resB.AccountID != "claude-b" || resB.SwitchedAt == nil || resB.LocalLogin.AccountID != "claude-b" {
				t.Fatalf("unexpected switch result: %+v", resB)
			}

			credPath := filepath.Join(home, ".claude", ".credentials.json")
			credData, err := os.ReadFile(credPath)
			if err != nil {
				t.Fatal(err)
			}
			if tc.hasMCP {
				if !strings.Contains(string(credData), `"keep-mcp-token"`) || !strings.Contains(string(credData), `"extraKey":42`) {
					t.Fatalf("unrelated .credentials.json fields were lost: %s", string(credData))
				}
				cfgData, err := os.ReadFile(filepath.Join(home, ".claude.json"))
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(cfgData), `"hasCompletedOnboarding":true`) || !strings.Contains(string(cfgData), `"b@example.test"`) || !strings.Contains(string(cfgData), `"OrgB"`) {
					t.Fatalf(".claude.json metadata or unrelated fields wrong: %s", string(cfgData))
				}
				// Also verify strictly-newer idle A synced back to AHA.
				savedA, _ := m.secrets.ClaudeCredential(accounts["claude-a"].CredentialRef)
				if !strings.Contains(savedA, "refresh-a-newer") {
					t.Fatal("expected idle strictly-newer local A token to sync back to AHA")
				}
			}

			// Switch back to A, then to C.
			if resA, err := m.SwitchLocal(t.Context(), "claude-a", confirmClaudeSwitch(t, m, accounts["claude-a"])); err != nil || resA.LocalLogin.AccountID != "claude-a" {
				t.Fatalf("switch back to A failed: %v %+v", err, resA)
			}
			if resC, err := m.SwitchLocal(t.Context(), "claude-c", confirmClaudeSwitch(t, m, accounts["claude-c"])); err != nil || resC.LocalLogin.AccountID != "claude-c" {
				t.Fatalf("switch to C failed: %v %+v", err, resC)
			}
		})
	}
}

type failingClaudeStore struct {
	localCredentialStore
	failCredWrite  bool
	failCfgWrite   bool
	failRollback   bool
	afterCfgWrite  func()
	externalSwitch []byte
	credWrites     int
}

func (f *failingClaudeStore) WriteCredentials(snap localCredSnapshot, plan claudeWritePlan) error {
	f.credWrites++
	if f.failCredWrite {
		return errors.New("write cred error secret-leak")
	}
	if len(f.externalSwitch) > 0 && f.credWrites == 1 {
		extPlan := plan
		extPlan.FileData = f.externalSwitch
		extPlan.KeychainData = f.externalSwitch
		return f.localCredentialStore.WriteCredentials(snap, extPlan)
	}
	return f.localCredentialStore.WriteCredentials(snap, plan)
}

func (f *failingClaudeStore) RollbackCredentials(snap localCredSnapshot, plan claudeWritePlan) bool {
	if f.failRollback {
		return false
	}
	return f.localCredentialStore.RollbackCredentials(snap, plan)
}

func (f *failingClaudeStore) WriteConfig(data []byte) error {
	if f.failCfgWrite {
		return errors.New("write cfg error")
	}
	if err := f.localCredentialStore.WriteConfig(data); err != nil {
		return err
	}
	if f.afterCfgWrite != nil {
		f.afterCfgWrite()
	}
	return nil
}

type driftingClaudeStore struct {
	localCredentialStore
	driftTo []byte
	onRead  int
}

func (d *driftingClaudeStore) SnapshotCredentials() localCredSnapshot {
	d.onRead++
	if d.onRead == 2 && len(d.driftTo) > 0 {
		// Simulate external process switching local login to C mid-probe.
		return localCredSnapshot{
			PrimaryData:   d.driftTo,
			PrimaryExists: true,
			FileData:      d.driftTo,
			FileExists:    true,
		}
	}
	return d.localCredentialStore.SnapshotCredentials()
}

func TestClaudeSwitchLocalIncompleteAndRollbackAndGuards(t *testing.T) {
	t.Run("rejects_setup_token_without_refresh", func(t *testing.T) {
		m, home, _, accounts := setupClaudeSwitchManager(t)
		dir := filepath.Join(home, ".claude")
		_ = os.MkdirAll(dir, 0o700)
		orig := syntheticClaudeCred("access-a-1", "refresh-a-1", 4102444800000)
		_ = os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(orig), 0o600)

		_, err := m.SwitchLocal(t.Context(), "claude-setup", confirmClaudeSwitch(t, m, accounts["claude-setup"]))
		if !errors.Is(err, ErrLocalSwitchIncompleteCredential) {
			t.Fatalf("expected ErrLocalSwitchIncompleteCredential, got %v", err)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, ".credentials.json")); string(got) != orig {
			t.Fatal("host credential changed on rejected setup-token switch")
		}
	})

	t.Run("expired_replayed_and_busy_guards", func(t *testing.T) {
		m, _, now, accounts := setupClaudeSwitchManager(t)
		conf := confirmClaudeSwitch(t, m, accounts["claude-b"])
		*now = now.Add(workspace.DefaultSwitchConfirmationTTL + time.Second)
		if _, err := m.SwitchLocal(t.Context(), "claude-b", conf); !errors.Is(err, workspace.ErrSwitchConfirmationExpired) {
			t.Fatalf("expected expired error, got %v", err)
		}
		m.localSwitchMu.Lock()
		fresh := confirmClaudeSwitch(t, m, accounts["claude-b"])
		_, err := m.SwitchLocal(t.Context(), "claude-b", fresh)
		m.localSwitchMu.Unlock()
		if !errors.Is(err, ErrLocalSwitchBusy) {
			t.Fatalf("expected ErrLocalSwitchBusy, got %v", err)
		}
	})

	t.Run("pretty_printed_json_preserved_semantically_and_corrupt_json_rejected", func(t *testing.T) {
		m, home, _, accounts := setupClaudeSwitchManager(t)
		dir := filepath.Join(home, ".claude")
		_ = os.MkdirAll(dir, 0o700)
		// Pretty-printed / indented nested objects must pass JSON semantic readback.
		prettyCred := "{\n  \"claudeAiOauth\": {\n    \"accessToken\": \"access-a-1\",\n    \"refreshToken\": \"refresh-a-1\",\n    \"expiresAt\": 4102444800000,\n    \"scopes\": [\n      \"user:profile\"\n    ]\n  },\n  \"mcpOAuth\": {\n    \"github\": {\n      \"accessToken\": \"keep-indented-mcp\",\n      \"nested\": {\n        \"a\": 1,\n        \"b\": [2, 3]\n      }\n    }\n  }\n}\n"
		prettyCfg := "{\n  \"hasCompletedOnboarding\": true,\n  \"projects\": {\n    \"/repo\": {\n      \"allowedTools\": [\n        \"Read\",\n        \"Edit\"\n      ]\n    }\n  },\n  \"oauthAccount\": {\n    \"emailAddress\": \"a@example.test\",\n    \"organizationName\": \"OrgA\"\n  }\n}\n"
		_ = os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(prettyCred), 0o600)
		_ = os.WriteFile(filepath.Join(home, ".claude.json"), []byte(prettyCfg), 0o600)

		res, err := m.SwitchLocal(t.Context(), "claude-b", confirmClaudeSwitch(t, m, accounts["claude-b"]))
		if err != nil || res.AccountID != "claude-b" {
			t.Fatalf("pretty-printed JSON switch should succeed, got %v %+v", err, res)
		}
		gotCred, _ := os.ReadFile(filepath.Join(dir, ".credentials.json"))
		if !strings.Contains(string(gotCred), "keep-indented-mcp") || !strings.Contains(string(gotCred), "access-b-1") {
			t.Fatalf("pretty-printed mcpOAuth not preserved: %s", string(gotCred))
		}
		gotCfg, _ := os.ReadFile(filepath.Join(home, ".claude.json"))
		if !strings.Contains(string(gotCfg), `"/repo"`) || !strings.Contains(string(gotCfg), `"b@example.test"`) {
			t.Fatalf("pretty-printed projects or oauthAccount wrong: %s", string(gotCfg))
		}

		// Truncated / corrupt .claude.json must be rejected without overwriting.
		corruptCfg := `{"hasCompletedOnboarding": true, "projects": {`
		_ = os.WriteFile(filepath.Join(home, ".claude.json"), []byte(corruptCfg), 0o600)
		if _, err := m.SwitchLocal(t.Context(), "claude-a", confirmClaudeSwitch(t, m, accounts["claude-a"])); !errors.Is(err, ErrLocalConfigCorrupt) {
			t.Fatalf("expected ErrLocalConfigCorrupt for truncated .claude.json, got %v", err)
		}
		if got, _ := os.ReadFile(filepath.Join(home, ".claude.json")); string(got) != corruptCfg {
			t.Fatal("truncated .claude.json was overwritten")
		}

		// Corrupt .credentials.json must also be rejected without overwriting.
		_ = os.WriteFile(filepath.Join(home, ".claude.json"), []byte(prettyCfg), 0o600)
		corruptCred := `not-valid-json`
		_ = os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(corruptCred), 0o600)
		if _, err := m.SwitchLocal(t.Context(), "claude-a", confirmClaudeSwitch(t, m, accounts["claude-a"])); !errors.Is(err, ErrLocalConfigCorrupt) {
			t.Fatalf("expected ErrLocalConfigCorrupt for corrupt .credentials.json, got %v", err)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, ".credentials.json")); string(got) != corruptCred {
			t.Fatal("corrupt .credentials.json was overwritten")
		}
	})

	t.Run("state_drift_prevents_cross_account_writeback_pollution", func(t *testing.T) {
		m, home, _, accounts := setupClaudeSwitchManager(t)
		dir := filepath.Join(home, ".claude")
		_ = os.MkdirAll(dir, 0o700)
		credPath := filepath.Join(dir, ".credentials.json")
		origA := syntheticClaudeCred("access-a-1", "refresh-a-1", 4102444800000)
		_ = os.WriteFile(credPath, []byte(origA), 0o600)
		origStoredA, _ := m.secrets.ClaudeCredential(accounts["claude-a"].CredentialRef)

		// Confirmation issued while host is A.
		conf := confirmClaudeSwitch(t, m, accounts["claude-b"])

		// Case 1: external switch from A to C (with strictly newer expiresAt) before SwitchLocal.
		newerC := syntheticClaudeCred("access-c-1", "refresh-c-newer", 4102444999999)
		_ = os.WriteFile(credPath, []byte(newerC), 0o600)
		if _, err := m.SwitchLocal(t.Context(), "claude-b", conf); !errors.Is(err, workspace.ErrSwitchLocalStateChanged) {
			t.Fatalf("expected ErrSwitchLocalStateChanged on external A->C drift, got %v", err)
		}
		if got, _ := os.ReadFile(credPath); string(got) != newerC {
			t.Fatal("external C credential was overwritten on drifted switch")
		}
		if gotA, _ := m.secrets.ClaudeCredential(accounts["claude-a"].CredentialRef); gotA != origStoredA {
			t.Fatal("managed account A was polluted with C credentials")
		}

		// Case 2: mid-probe drift (file mutates while hostStatus CLI runs).
		_ = os.WriteFile(credPath, []byte(origA), 0o600)
		conf2 := confirmClaudeSwitch(t, m, accounts["claude-b"])
		m.localStore = &driftingClaudeStore{
			localCredentialStore: newFileLocalStore(m.home),
			driftTo:              []byte(newerC),
		}
		if _, err := m.SwitchLocal(t.Context(), "claude-b", conf2); !errors.Is(err, workspace.ErrSwitchLocalStateChanged) {
			t.Fatalf("expected ErrSwitchLocalStateChanged on mid-probe drift, got %v", err)
		}
		if gotA, _ := m.secrets.ClaudeCredential(accounts["claude-a"].CredentialRef); gotA != origStoredA {
			t.Fatal("managed account A was polluted during mid-probe drift")
		}

		// Case 3: external switch to C occurs AFTER verification & token consumption
		// (immediately before actual write) -> pre-write recheck aborts without overwriting C.
		m.localStore = newFileLocalStore(m.home)
		_ = os.WriteFile(credPath, []byte(origA), 0o600)
		conf3 := confirmClaudeSwitch(t, m, accounts["claude-b"])
		m.beforeWriteHook = func() {
			_ = os.WriteFile(credPath, []byte(newerC), 0o600)
		}
		_, err := m.SwitchLocal(t.Context(), "claude-b", conf3)
		m.beforeWriteHook = nil
		if !errors.Is(err, workspace.ErrSwitchLocalStateChanged) {
			t.Fatalf("expected ErrSwitchLocalStateChanged on pre-write A->C race, got %v", err)
		}
		if got, _ := os.ReadFile(credPath); string(got) != newerC {
			t.Fatalf("external C was overwritten on pre-write race: %s", string(got))
		}

		// Case 4: write completes, then BEFORE readback an external process switches
		// BOTH .credentials.json (with brand-new unmanaged/rotated access+refresh
		// tokens NOT present in AHA's vault) AND .claude.json to account C.
		// Unified pre-rollback check must skip ALL rollback writes so C's creds
		// and config stay intact, the fake CLI recognizes C, and managed A stays untouched.
		cfgPath := filepath.Join(home, ".claude.json")
		origCfgA := `{"hasCompletedOnboarding":true,"oauthAccount":{"emailAddress":"a@example.test","organizationName":"OrgA"}}`
		extCredC := `{"claudeAiOauth":{"accessToken":"access-c-brand-new-rotated","refreshToken":"refresh-c-brand-new-rotated","expiresAt":4102449999000,"scopes":["user:inference","user:profile"],"subscriptionType":"max"},"mcpOAuth":{"ext":"keep-c"}}`
		extCfgC := `{"hasCompletedOnboarding":true,"externalSwitch":true,"oauthAccount":{"emailAddress":"c@example.test","organizationName":"OrgC"}}`
		_ = os.WriteFile(credPath, []byte(origA), 0o600)
		_ = os.WriteFile(cfgPath, []byte(origCfgA), 0o600)
		m.localStore = newFileLocalStore(m.home)
		conf4 := confirmClaudeSwitch(t, m, accounts["claude-b"])
		extApplied := false
		m.localStore = &failingClaudeStore{
			localCredentialStore: newFileLocalStore(m.home),
			afterCfgWrite: func() {
				if extApplied {
					return
				}
				extApplied = true
				_ = os.WriteFile(credPath, []byte(extCredC), 0o600)
				_ = os.WriteFile(cfgPath, []byte(extCfgC), 0o600)
			},
		}
		if _, err := m.SwitchLocal(t.Context(), "claude-b", conf4); !errors.Is(err, workspace.ErrSwitchLocalStateChanged) {
			t.Fatalf("expected ErrSwitchLocalStateChanged when external C (fresh rotated tokens) detected before rollback, got %v", err)
		}
		if got, _ := os.ReadFile(credPath); string(got) != extCredC {
			t.Fatalf("rollback clobbered externally switched C credentials: %s", string(got))
		}
		if got, _ := os.ReadFile(cfgPath); string(got) != extCfgC {
			t.Fatalf("rollback clobbered externally switched C .claude.json: %s", string(got))
		}
		// Verify fake CLI recognizes C cleanly.
		cliStatus, cliErr := m.hostStatus(t.Context(), m.binary, home)
		if cliErr != nil || cliStatus.Email != "c@example.test" || cliStatus.OrgName != "OrgC" {
			t.Fatalf("expected fake CLI to recognize external C after skipped rollback, got %+v err=%v", cliStatus, cliErr)
		}
		if gotA, _ := m.secrets.ClaudeCredential(accounts["claude-a"].CredentialRef); gotA != origStoredA {
			t.Fatal("managed account A was modified during external C post-write switch")
		}

		// Case 5: only .claude.json is externally modified after writes complete ->
		// unified pre-rollback check still skips rollback on BOTH files (never produces A cred + C config).
		_ = os.WriteFile(credPath, []byte(origA), 0o600)
		_ = os.WriteFile(cfgPath, []byte(origCfgA), 0o600)
		m.localStore = newFileLocalStore(m.home)
		conf5 := confirmClaudeSwitch(t, m, accounts["claude-b"])
		cfgOnlyApplied := false
		m.localStore = &failingClaudeStore{
			localCredentialStore: newFileLocalStore(m.home),
			afterCfgWrite: func() {
				if cfgOnlyApplied {
					return
				}
				cfgOnlyApplied = true
				_ = os.WriteFile(cfgPath, []byte(extCfgC), 0o600)
			},
		}
		if _, err := m.SwitchLocal(t.Context(), "claude-b", conf5); !errors.Is(err, workspace.ErrSwitchLocalStateChanged) {
			t.Fatalf("expected ErrSwitchLocalStateChanged when external .claude.json drift detected before rollback, got %v", err)
		}
		if got, _ := os.ReadFile(credPath); string(got) == origA {
			t.Fatal("credentials must NOT be rolled back to A when .claude.json was externally changed to C")
		}
		if got, _ := os.ReadFile(cfgPath); string(got) != extCfgC {
			t.Fatalf("external .claude.json was overwritten: %s", string(got))
		}
	})

	t.Run("rollback_on_write_and_verify_failure", func(t *testing.T) {
		m, home, _, accounts := setupClaudeSwitchManager(t)
		dir := filepath.Join(home, ".claude")
		_ = os.MkdirAll(dir, 0o700)
		origCred := `{"claudeAiOauth":{"accessToken":"access-a-1","refreshToken":"refresh-a-1","expiresAt":4102444800000},"mcpOAuth":{"x":1}}`
		origCfg := `{"hasCompletedOnboarding":true,"oauthAccount":{"emailAddress":"a@example.test","organizationName":"OrgA"}}`
		_ = os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(origCred), 0o600)
		_ = os.WriteFile(filepath.Join(home, ".claude.json"), []byte(origCfg), 0o600)

		base := newFileLocalStore(m.home)

		// Config write failure rolls back credentials too.
		m.localStore = &failingClaudeStore{localCredentialStore: base, failCfgWrite: true}
		_, err := m.SwitchLocal(t.Context(), "claude-b", confirmClaudeSwitch(t, m, accounts["claude-b"]))
		if !errors.Is(err, ErrLocalWrite) {
			t.Fatalf("expected ErrLocalWrite, got %v", err)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, ".credentials.json")); string(got) != origCred {
			t.Fatal("credentials were not rolled back after config write failure")
		}
		if got, _ := os.ReadFile(filepath.Join(home, ".claude.json")); string(got) != origCfg {
			t.Fatal("config was mutated after config write failure")
		}

		// Readback CLI verification mismatch (while files hold exact target bytes) rolls back both files.
		m.localStore = base
		m.runner = &mismatchCLIRunner{failAfter: 2}
		_, err = m.SwitchLocal(t.Context(), "claude-b", confirmClaudeSwitch(t, m, accounts["claude-b"]))
		if !errors.Is(err, ErrLocalVerify) {
			t.Fatalf("expected ErrLocalVerify, got %v", err)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, ".credentials.json")); string(got) != origCred {
			t.Fatal("credentials were not rolled back after verify failure")
		}
		if got, _ := os.ReadFile(filepath.Join(home, ".claude.json")); string(got) != origCfg {
			t.Fatal("config was not rolled back after verify failure")
		}

		// Rollback failure returns ErrLocalRollback.
		m.localStore = &failingClaudeStore{localCredentialStore: base, failRollback: true}
		m.runner = &mismatchCLIRunner{failAfter: 2}
		_, err = m.SwitchLocal(t.Context(), "claude-b", confirmClaudeSwitch(t, m, accounts["claude-b"]))
		if !errors.Is(err, ErrLocalRollback) {
			t.Fatalf("expected ErrLocalRollback, got %v", err)
		}
	})
}
