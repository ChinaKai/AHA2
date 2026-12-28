package claudeaccount

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

func TestClaudeLocalQuotaIdentityAndReadOnly(t *testing.T) {
	m, _, _ := fixtureManager(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	account, err := m.ImportJSON(t.Context(), fixtureCredential, "other@example.test")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	m.home = func() (string, error) { return home, nil }
	items := []domain.ClaudeAccount{account}
	// Only the fake native CLI reads this independent host profile.
	m.binary = filepath.Join(home, "fake-status")
	script := `#!/bin/sh
set -eu
if [ "$*" = "--version" ]; then echo '2.1.337 (Claude Code)'; exit; fi
[ "$*" = "auth status --json" ] && [ -f .claude/.credentials.json ] || exit 1
echo '{"loggedIn":true,"authMethod":"claude.ai","email":"fixture@example.test","orgName":"Example"}'
`
	if err := os.WriteFile(m.binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if m.LocalAccountID(t.Context(), items) != "" {
		t.Fatal("missing host login matched")
	}
	dir := filepath.Join(home, ".claude")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, credentialName)
	if err := os.WriteFile(path, []byte(fixtureCredential), 0600); err != nil {
		t.Fatal(err)
	}
	if m.LocalAccountID(t.Context(), items) != account.ID {
		t.Fatal("failed to identify host credential")
	}
	unlock, err := m.LockAccount(t.Context(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Refresh(t.Context(), account.ID); !errors.Is(err, ErrInUse) {
		t.Fatal("overlapped Turn")
	}
	unlock()
	got, err := m.Refresh(t.Context(), account.ID)
	if err != nil || got.Usage == nil || got.UsageError != "" {
		t.Fatal("local quota failed")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != fixtureCredential {
		t.Fatal("changed host login")
	}
	if err := os.WriteFile(path, []byte(renewedFixtureCredential), 0600); err != nil {
		t.Fatal(err)
	}
	if m.LocalAccountID(t.Context(), items) != account.ID {
		t.Fatal("rotated login lost its verified identity")
	}
	for _, bad := range []string{"other@example.test", ""} {
		if err := os.WriteFile(m.binary, []byte(strings.Replace(script, "fixture@example.test", bad, 1)), 0700); err != nil {
			t.Fatal(err)
		}
		if m.LocalAccountID(t.Context(), items) != "" {
			t.Fatal("wrong or missing email matched")
		}
		if err := m.CheckHostLogin(t.Context(), account.ID, account.Email, account.OrgName, false); !errors.Is(err, workspace.ErrHostLoginMismatch) && !errors.Is(err, workspace.ErrHostLoginUnknown) {
			t.Fatal("false verification")
		}
	}
	if err := os.WriteFile(m.binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	duplicate := account
	duplicate.ID = "duplicate"
	if m.LocalAccountID(t.Context(), append(items, duplicate)) != "" {
		t.Fatal("ambiguous identity matched")
	}
	expired := strings.Replace(renewedFixtureCredential, "4102444800001", "1", 1)
	if err := os.WriteFile(path, []byte(expired), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.store.UpdateClaudeAccountUsage(t.Context(), account.ID, nil, "previous", "", account.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	got, err = m.Refresh(t.Context(), account.ID)
	stored, readErr := m.store.ClaudeAccount(t.Context(), account.ID)
	if err != nil || readErr != nil || got.UsageError != "" || stored.UsageError != "" || stored.Status != "ready" || stored.Usage == nil || stored.UsageUpdatedAt != got.UsageUpdatedAt || stored.UsageUpdatedAt == "" {
		t.Fatal("expired host poisoned managed quota")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != expired {
		t.Fatal("managed refresh modified host")
	}
}
