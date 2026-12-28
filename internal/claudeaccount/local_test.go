package claudeaccount

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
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
	if m.LocalAccountID(items) != "" {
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
	if m.LocalAccountID(items) != account.ID {
		t.Fatal("failed to identify host credential")
	}
	unlock, err := m.LockAccount(t.Context(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.RefreshLocal(t.Context(), account.ID); !errors.Is(err, ErrInUse) {
		t.Fatal("overlapped Turn")
	}
	unlock()
	got, err := m.RefreshLocal(t.Context(), account.ID)
	if err != nil || got.Usage == nil || got.UsageError != "" {
		t.Fatal("local quota failed")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != fixtureCredential {
		t.Fatal("changed host login")
	}
	if err := os.WriteFile(path, []byte(renewedFixtureCredential), 0600); err != nil {
		t.Fatal(err)
	}
	if m.LocalAccountID(items) != "" {
		t.Fatal("unverified account matched")
	}
	if _, err := m.RefreshLocal(t.Context(), account.ID); !errors.Is(err, ErrLocalUnavailable) {
		t.Fatal("fell back to managed account")
	}
}
