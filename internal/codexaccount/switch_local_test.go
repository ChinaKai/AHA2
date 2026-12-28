package codexaccount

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

func syntheticCodexAuth(t *testing.T, email, accountID, accessSuffix, refreshToken, lastRefresh string) string {
	t.Helper()
	claims := map[string]any{
		"email": email,
		"exp":   4102444800,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": accountID,
			"chatgpt_plan_type":  "plus",
		},
	}
	idToken := unsignedJWT(t, claims)
	accessToken := unsignedJWT(t, map[string]any{
		"email": email,
		"exp":   4102444800,
		"sub":   accessSuffix,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": accountID,
		},
	})
	payload := map[string]any{
		"auth_mode":      "chatgpt",
		"OPENAI_API_KEY": nil,
		"tokens": map[string]any{
			"id_token":      idToken,
			"access_token":  accessToken,
			"refresh_token": refreshToken,
			"account_id":    accountID,
		},
		"last_refresh": lastRefresh,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func setupCodexSwitchManager(t *testing.T) (*Manager, *fakeAccountStore, *fakeSecretStore, string, *fakeClock) {
	t.Helper()
	clock := &fakeClock{now: time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)}
	m, store, secrets := newVersionTestManager(&fakeVersionSource{version: "0.177.3"}, clock)
	home := t.TempDir()
	m.home = func() (string, error) { return home, nil }
	t.Setenv("CODEX_HOME", "")

	addAccount := func(id, email, acctID, suffix, rt, lastRefresh string) {
		addVersionTestAccount(store, secrets, id)
		item := store.items[id]
		item.Email = email
		item.AccountID = acctID
		item.CredentialConfigured = true
		item.Status = "ready"
		store.items[id] = item
		secrets.items[item.CredentialRef] = syntheticCodexAuth(t, email, acctID, suffix, rt, lastRefresh)
	}
	addAccount("acct-a", "a@example.test", "team-a", "a-1", "rt-secret-a", "2026-12-28T10:00:00Z")
	addAccount("acct-b", "b@example.test", "team-b", "b-1", "rt-secret-b", "2026-12-28T10:00:00Z")
	addAccount("acct-c", "c@example.test", "team-c", "c-1", "rt-secret-c", "2026-12-28T10:00:00Z")
	return m, store, secrets, home, clock
}

func confirmCodexSwitch(t *testing.T, m *Manager, target domain.CodexAccount) workspace.LocalSwitchConfirmation {
	t.Helper()
	items, err := m.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	status, info, token, _ := m.IssueSwitchConfirmation(items)
	return workspace.LocalSwitchConfirmation{
		Host:        info.Host,
		HostOS:      info.OS,
		HostUser:    info.User,
		Email:       target.Email,
		Scope:       target.AccountID,
		LocalState:  status.State,
		SwitchToken: token,
		Confirmed:   true,
	}
}

func TestCodexSwitchLocalFourStartStatesAndRoundTrip(t *testing.T) {
	states := []struct {
		name      string
		setup     func(t *testing.T, m *Manager, home string) func()
		wantState string
	}{
		{
			name:      "no_local_login",
			setup:     func(t *testing.T, m *Manager, home string) func() { return func() {} },
			wantState: "none",
		},
		{
			name: "local_a_idle",
			setup: func(t *testing.T, m *Manager, home string) func() {
				dir := filepath.Join(home, ".codex")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				auth := syntheticCodexAuth(t, "a@example.test", "team-a", "a-newer", "rt-local-a-newer", "2026-12-28T11:30:00Z")
				if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(auth), 0o600); err != nil {
					t.Fatal(err)
				}
				return func() {}
			},
			wantState: "matched",
		},
		{
			name: "local_a_in_use",
			setup: func(t *testing.T, m *Manager, home string) func() {
				dir := filepath.Join(home, ".codex")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				auth := syntheticCodexAuth(t, "a@example.test", "team-a", "a-1", "rt-secret-a", "2026-12-28T10:00:00Z")
				if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(auth), 0o600); err != nil {
					t.Fatal(err)
				}
				releaseHost, err := m.UseHostLogin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				releaseAcct := m.LockAccount("acct-a")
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
				dir := filepath.Join(home, ".codex")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"OPENAI_API_KEY":"sk-api-only"}`), 0o600); err != nil {
					t.Fatal(err)
				}
				return func() {}
			},
			wantState: "unknown",
		},
	}

	for _, tc := range states {
		t.Run(tc.name, func(t *testing.T) {
			m, store, secrets, home, _ := setupCodexSwitchManager(t)
			cleanup := tc.setup(t, m, home)
			defer cleanup()

			items, _ := m.List(t.Context())
			before := m.LocalStatus(items)
			if before.State != tc.wantState {
				t.Fatalf("got start state %q, want %q", before.State, tc.wantState)
			}

			// Switch to B.
			resB, err := m.SwitchLocal(t.Context(), "acct-b", confirmCodexSwitch(t, m, store.items["acct-b"]))
			if err != nil {
				t.Fatalf("switch to B failed: %v", err)
			}
			if resB.AccountID != "acct-b" || resB.SwitchedAt == nil || resB.LocalLogin.AccountID != "acct-b" || resB.LocalLogin.State != "matched" {
				t.Fatalf("unexpected switch result: %+v", resB)
			}
			// Verify local A's strictly newer token was synced back when A was idle.
			if tc.name == "local_a_idle" {
				if !strings.Contains(secrets.items[store.items["acct-a"].CredentialRef], "rt-local-a-newer") {
					t.Fatal("expected idle strictly-newer local A token to sync back to AHA")
				}
			}

			// Verify file permissions are 0600 on Unix.
			authPath := filepath.Join(home, ".codex", "auth.json")
			info, err := os.Stat(authPath)
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("unexpected auth.json mode: %v %v", info, err)
			}

			// Switch back to A, then to C.
			resA, err := m.SwitchLocal(t.Context(), "acct-a", confirmCodexSwitch(t, m, store.items["acct-a"]))
			if err != nil || resA.LocalLogin.AccountID != "acct-a" {
				t.Fatalf("switch back to A failed: %v %+v", err, resA)
			}
			resC, err := m.SwitchLocal(t.Context(), "acct-c", confirmCodexSwitch(t, m, store.items["acct-c"]))
			if err != nil || resC.LocalLogin.AccountID != "acct-c" {
				t.Fatalf("switch to C failed: %v %+v", err, resC)
			}
		})
	}
}

func TestCodexSwitchLocalStoreConfigAndGuards(t *testing.T) {
	t.Run("unsupported_config_toml_stores", func(t *testing.T) {
		cases := []struct {
			name string
			toml string
		}{
			{"bare_keyring", "cli_auth_credentials_store = \"keyring\"\n"},
			{"bare_auto", "cli_auth_credentials_store = \"auto\"\n"},
			{"bare_ephemeral", "cli_auth_credentials_store = \"ephemeral\"\n"},
			{"double_quoted_key_keyring", "\"cli_auth_credentials_store\" = \"keyring\"\n"},
			{"single_quoted_key_auto", "'cli_auth_credentials_store' = 'auto'\n"},
			{"multiline_ephemeral", "cli_auth_credentials_store = \"\"\"ephemeral\"\"\"\n"},
			{"multiline_before_key", "note = \"\"\"\n[not_a_table]\n\"\"\"\ncli_auth_credentials_store = \"keyring\"\n"},
			{"non_string_value", "cli_auth_credentials_store = 123\n"},
			{"explicit_empty_string", "cli_auth_credentials_store = \"\"\n"},
			{"explicit_whitespace_string", "cli_auth_credentials_store = \"   \"\n"},
			{"table_header_target_key", "[cli_auth_credentials_store]\nmode = \"file\"\n"},
			{"nested_table_header_target_key", "[cli_auth_credentials_store.sub]\nmode = \"file\"\n"},
			{"array_table_header_target_key", "[[cli_auth_credentials_store]]\nmode = \"file\"\n"},
			{"duplicate_table_header", "[other]\na = 1\n[other]\nb = 2\n"},
			{"extend_inline_table_dotted", "t = { a = 1 }\nt.b = 2\n"},
			{"extend_inline_table_header", "t = { a = 1 }\n[t]\nb = 2\n"},
			{"invalid_number_double_underscore", "n = 1__0\n"},
			{"invalid_number_leading_underscore", "n = _1\n"},
			{"invalid_number_trailing_underscore", "n = 1_\n"},
			{"invalid_number_leading_zero_int", "n = 01\n"},
			{"invalid_number_leading_zero_float", "n = 01.5\n"},
			{"invalid_truncated_date", "d = 2026-12\n"},
			{"invalid_truncated_time", "t = 12:00\n"},
			{"invalid_calendar_date", "d = 2026-02-30\n"},
			{"malformed_toml", "cli_auth_credentials_store = \"file\"\nbroken = [1, 2\n"},
			{"duplicate_key", "cli_auth_credentials_store = \"file\"\ncli_auth_credentials_store = \"file\"\n"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				m, store, _, home, _ := setupCodexSwitchManager(t)
				dir := filepath.Join(home, ".codex")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tc.toml), 0o600); err != nil {
					t.Fatal(err)
				}
				items, _ := m.List(t.Context())
				st := m.LocalStatus(items)
				if st.Switchable {
					t.Fatalf("expected non-switchable for %s, got %+v", tc.name, st)
				}
				if _, err := m.SwitchLocal(t.Context(), "acct-b", confirmCodexSwitch(t, m, store.items["acct-b"])); !errors.Is(err, ErrLocalStoreUnsupported) {
					t.Fatalf("%s: expected ErrLocalStoreUnsupported, got %v", tc.name, err)
				}
				if _, err := os.Stat(filepath.Join(dir, "auth.json")); !os.IsNotExist(err) {
					t.Fatalf("%s: auth.json should not have been created", tc.name)
				}
			})
		}
	})

	t.Run("file_config_toml_store_allowed", func(t *testing.T) {
		m, store, _, home, _ := setupCodexSwitchManager(t)
		dir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		cfg := strings.Join([]string{
			"# comment",
			`"cli_auth_credentials_store" = "file"`,
			`valid_int = 1_000`,
			`valid_float = 0.05`,
			`valid_dt = 2026-12-28T12:00:00Z`,
			`valid_inline = { a = 1, b = "ok" }`,
			`[super.sub]`,
			`x = 1`,
			`[super]`,
			`y = 2`,
			`[other]`,
			`cli_auth_credentials_store = "keyring"`,
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := m.SwitchLocal(t.Context(), "acct-b", confirmCodexSwitch(t, m, store.items["acct-b"])); err != nil {
			t.Fatalf("expected file store to succeed, got %v", err)
		}
	})

	t.Run("state_drift_between_confirm_and_switch_does_not_overwrite_or_pollute", func(t *testing.T) {
		m, store, secrets, home, _ := setupCodexSwitchManager(t)
		dir := filepath.Join(home, ".codex")
		_ = os.MkdirAll(dir, 0o700)
		authPath := filepath.Join(dir, "auth.json")
		origA := syntheticCodexAuth(t, "a@example.test", "team-a", "a-1", "rt-secret-a", "2026-12-28T10:00:00Z")
		_ = os.WriteFile(authPath, []byte(origA), 0o600)
		origStoredA := secrets.items[store.items["acct-a"].CredentialRef]

		conf := confirmCodexSwitch(t, m, store.items["acct-b"])

		// External process changes local login from A to C (with newer timestamp) before SwitchLocal runs.
		extC := syntheticCodexAuth(t, "c@example.test", "team-c", "c-ext", "rt-external-c", "2026-12-28T11:55:00Z")
		_ = os.WriteFile(authPath, []byte(extC), 0o600)

		if _, err := m.SwitchLocal(t.Context(), "acct-b", conf); !errors.Is(err, workspace.ErrSwitchLocalStateChanged) {
			t.Fatalf("expected ErrSwitchLocalStateChanged on external A->C drift, got %v", err)
		}
		if got, _ := os.ReadFile(authPath); string(got) != extC {
			t.Fatal("external C login was overwritten on drifted switch")
		}
		if secrets.items[store.items["acct-a"].CredentialRef] != origStoredA {
			t.Fatal("managed account A was polluted during drifted switch")
		}

		// Case 2: external switch to C happens AFTER token verification & consumption
		// (immediately before write) -> pre-write recheck aborts without overwriting C.
		_ = os.WriteFile(authPath, []byte(origA), 0o600)
		conf2 := confirmCodexSwitch(t, m, store.items["acct-b"])
		m.beforeWriteHook = func() {
			_ = os.WriteFile(authPath, []byte(extC), 0o600)
		}
		_, err := m.SwitchLocal(t.Context(), "acct-b", conf2)
		m.beforeWriteHook = nil
		if !errors.Is(err, workspace.ErrSwitchLocalStateChanged) {
			t.Fatalf("expected ErrSwitchLocalStateChanged on pre-write A->C race, got %v", err)
		}
		if got, _ := os.ReadFile(authPath); string(got) != extC {
			t.Fatal("external C login was overwritten on pre-write race")
		}

		// Case 3: external switch to C happens during write/verify -> rollback must NOT clobber C.
		_ = os.WriteFile(authPath, []byte(origA), 0o600)
		conf3 := confirmCodexSwitch(t, m, store.items["acct-b"])
		m.localWriteFile = func(path string, _ []byte, perm os.FileMode) error {
			return workspace.WriteFileAtomic(path, []byte(extC), perm)
		}
		_, err = m.SwitchLocal(t.Context(), "acct-b", conf3)
		m.localWriteFile = nil
		if !errors.Is(err, workspace.ErrSwitchLocalStateChanged) {
			t.Fatalf("expected ErrSwitchLocalStateChanged when external C detected before rollback, got %v", err)
		}
		if got, _ := os.ReadFile(authPath); string(got) != extC {
			t.Fatal("rollback clobbered externally switched C login")
		}
	})

	t.Run("expired_and_replayed_and_stale_confirmation", func(t *testing.T) {
		m, store, _, home, clock := setupCodexSwitchManager(t)
		conf := confirmCodexSwitch(t, m, store.items["acct-b"])
		// Advance past TTL -> expired.
		clock.now = clock.now.Add(workspace.DefaultSwitchConfirmationTTL + time.Second)
		if _, err := m.SwitchLocal(t.Context(), "acct-b", conf); !errors.Is(err, workspace.ErrSwitchConfirmationExpired) {
			t.Fatalf("expected expired confirmation, got %v", err)
		}

		// Issue fresh token, then mutate local file -> stale state rejected.
		fresh := confirmCodexSwitch(t, m, store.items["acct-b"])
		dir := filepath.Join(home, ".codex")
		_ = os.MkdirAll(dir, 0o700)
		_ = os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"changed":true}`), 0o600)
		if _, err := m.SwitchLocal(t.Context(), "acct-b", fresh); !errors.Is(err, workspace.ErrSwitchLocalStateChanged) {
			t.Fatalf("expected stale state error, got %v", err)
		}

		// Fresh token succeeds once, replay fails.
		once := confirmCodexSwitch(t, m, store.items["acct-b"])
		if _, err := m.SwitchLocal(t.Context(), "acct-b", once); err != nil {
			t.Fatalf("expected switch to succeed, got %v", err)
		}
		if _, err := m.SwitchLocal(t.Context(), "acct-b", once); !errors.Is(err, workspace.ErrSwitchConfirmationExpired) {
			t.Fatalf("expected replay rejection, got %v", err)
		}
	})

	t.Run("concurrency_mutex", func(t *testing.T) {
		m, store, _, _, _ := setupCodexSwitchManager(t)
		conf := confirmCodexSwitch(t, m, store.items["acct-b"])
		m.localSwitchMu.Lock()
		defer m.localSwitchMu.Unlock()
		if _, err := m.SwitchLocal(t.Context(), "acct-b", conf); !errors.Is(err, ErrLocalSwitchBusy) {
			t.Fatalf("expected ErrLocalSwitchBusy, got %v", err)
		}
	})

	t.Run("write_verify_and_rollback_failures", func(t *testing.T) {
		m, store, _, home, _ := setupCodexSwitchManager(t)
		dir := filepath.Join(home, ".codex")
		_ = os.MkdirAll(dir, 0o700)
		orig := syntheticCodexAuth(t, "a@example.test", "team-a", "a-1", "rt-secret-a", "2026-12-28T10:00:00Z")
		authPath := filepath.Join(dir, "auth.json")
		if err := os.WriteFile(authPath, []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}

		// Case 1: write fails -> original remains intact.
		m.localWriteFile = func(string, []byte, os.FileMode) error { return errors.New("disk full private-token-leak") }
		_, err := m.SwitchLocal(t.Context(), "acct-b", confirmCodexSwitch(t, m, store.items["acct-b"]))
		if !errors.Is(err, ErrLocalWrite) || strings.Contains(err.Error(), "private-token-leak") {
			t.Fatalf("expected redacted ErrLocalWrite, got %v", err)
		}
		if got, _ := os.ReadFile(authPath); string(got) != orig {
			t.Fatal("original auth.json was mutated on write failure")
		}

		// Case 2: write writes corrupted bytes -> readback fails -> rollback restores original.
		writes := 0
		m.localWriteFile = func(path string, data []byte, perm os.FileMode) error {
			writes++
			if writes == 1 {
				return workspace.WriteFileAtomic(path, []byte(`{"corrupted":true}`), perm)
			}
			return workspace.WriteFileAtomic(path, data, perm)
		}
		_, err = m.SwitchLocal(t.Context(), "acct-b", confirmCodexSwitch(t, m, store.items["acct-b"]))
		if !errors.Is(err, ErrLocalVerify) {
			t.Fatalf("expected ErrLocalVerify, got %v", err)
		}
		if got, _ := os.ReadFile(authPath); string(got) != orig {
			t.Fatal("rollback did not restore exact original auth.json")
		}

		// Case 3: rollback also fails -> ErrLocalRollback.
		writes = 0
		m.localWriteFile = func(path string, data []byte, perm os.FileMode) error {
			writes++
			if writes == 1 {
				return workspace.WriteFileAtomic(path, []byte(`{"corrupted":true}`), perm)
			}
			return errors.New("rollback failed")
		}
		_, err = m.SwitchLocal(t.Context(), "acct-b", confirmCodexSwitch(t, m, store.items["acct-b"]))
		if !errors.Is(err, ErrLocalRollback) {
			t.Fatalf("expected ErrLocalRollback, got %v", err)
		}
	})
}
