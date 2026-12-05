package store

import (
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestRuntimeAccountModeMigrationPreservesExistingSelections(t *testing.T) {
	ctx := t.Context()
	database, _, base := openTaskIDTestStore(t)
	cases := []struct {
		id, backend, envGroupID, codexID, agyID, wantMode string
	}{
		{"codex-account", "codex", domain.OfficialCodexEnvGroupID, "codex-account-id", "", domain.AccountModeManaged},
		{"codex-provider", "codex", base.EnvGroupID, "", "", ""},
		{"claude-default", "claude", domain.ClaudeNativeEnvGroupID, "", "", domain.AccountModeWorkspace},
		{"agy-default", "agy", domain.AgyNativeEnvGroupID, "", "", domain.AccountModeWorkspace},
		{"agy-account", "agy", domain.AgyNativeEnvGroupID, "", "agy-account-id", domain.AccountModeManaged},
	}
	for _, tc := range cases {
		snapshot := base
		snapshot.ID, snapshot.Backend, snapshot.EnvGroupID = tc.id, tc.backend, tc.envGroupID
		snapshot.CodexAccountID, snapshot.AgyAccountID = tc.codexID, tc.agyID
		if err := database.UpsertEnvGroup(ctx, domain.EnvGroup{
			ID: tc.envGroupID, Backend: tc.backend, Name: tc.envGroupID, Revision: 1,
			CreatedAt: base.CreatedAt, UpdatedAt: base.CreatedAt,
		}); err != nil {
			t.Fatal(err)
		}
		if err := database.CreateRuntimeSnapshot(ctx, snapshot); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.db.ExecContext(ctx, `
		ALTER TABLE runtime_config_snapshots DROP COLUMN account_mode;
		DELETE FROM schema_migrations WHERE version=177
	`); err != nil {
		t.Fatal(err)
	}
	if err := database.migrateRuntimeAccountMode(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		snapshot, err := database.RuntimeSnapshot(ctx, tc.id)
		if err != nil || snapshot.AccountMode != tc.wantMode || snapshot.CodexAccountID != tc.codexID ||
			snapshot.AgyAccountID != tc.agyID || snapshot.UsesWorkspaceCodexLogin() {
			t.Errorf("%s changed meaning after migration: %+v, %v", tc.id, snapshot, err)
		}
	}
}
