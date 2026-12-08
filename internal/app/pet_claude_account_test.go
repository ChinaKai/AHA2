package app

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

// petClaudeAccountFixture is the owner's reported setup: the pet Workspace has
// Claude Code installed but not logged in, and AHA holds ready managed Claude
// official accounts.
func petClaudeAccountFixture(t *testing.T, executor Executor) (*petTaskFixture, domain.ClaudeAccount, domain.ClaudeAccount) {
	t.Helper()
	fixture := newPetTaskFixtureWithExecutor(t, executor)
	vault, err := secrets.Open(filepath.Join(t.TempDir(), "claude-secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	fixture.service.SetClaudeAccountManager(claudeaccount.New(fixture.ctx, fixture.database, vault, "", nil))
	first := seedClaudeRuntimeAccount(t, fixture.service, vault, "Max A")
	second := seedClaudeRuntimeAccount(t, fixture.service, vault, "Max B")
	workspace, err := fixture.service.ensurePetWorkspace(fixture.ctx)
	if err != nil {
		t.Fatal(err)
	}
	workspace.Capabilities = map[string]any{"claude": map[string]any{"status": "ready", "auth_status": "not_logged_in"}}
	if err := fixture.database.UpdateWorkspaceDetection(fixture.ctx, workspace); err != nil {
		t.Fatal(err)
	}
	return fixture, first, second
}

func petClaudeSettings(wireModel string, accountID *string) PetSettingsInput {
	input := petSettingsWithModel(domain.ModelSourceClaudeNative, "", wireModel, "")
	input.PetClaudeAccountID = accountID
	return input
}

func TestPetSettingsSelectManagedClaudeAccountReadBackAndTaskRuntime(t *testing.T) {
	fixture, first, second := petClaudeAccountFixture(t, &stubExecutor{})
	wantModelID := domain.ClaudeNativeModelID("sonnet")

	view, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petClaudeSettings("sonnet", &first.ID))
	if err != nil {
		t.Fatal(err)
	}
	if view.Assistant.BrainModelID != wantModelID || view.Assistant.PetClaudeAccountID != first.ID {
		t.Fatalf("stored runtime=(model=%q account=%q)", view.Assistant.BrainModelID, view.Assistant.PetClaudeAccountID)
	}
	if view.PetModelSource != domain.ModelSourceClaudeNative || view.PetWireModel != "sonnet" ||
		view.PetClaudeAccountID != first.ID || view.PetCodexAccountID != "" || view.PetAccountName != "Max A" {
		t.Fatalf("settings readback=%#v", view)
	}
	// The Workspace login is missing, but the managed account does not need it.
	if !view.PetModelAvailable || !strings.Contains(view.PetModelLabel, "Max A") {
		t.Fatalf("managed account readback available=%v reason=%q label=%q", view.PetModelAvailable, view.PetModelUnavailableReason, view.PetModelLabel)
	}

	// Reopening the settings reads the same selection back.
	reopened, err := fixture.service.OwnerAssistant(fixture.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.PetModelSource != domain.ModelSourceClaudeNative || reopened.PetWireModel != "sonnet" || reopened.PetClaudeAccountID != first.ID {
		t.Fatalf("reopened readback=%#v", reopened)
	}
	snapshot := petTaskSnapshotForTest(t, fixture)
	if snapshot.Backend != "claude" || snapshot.ModelID != wantModelID || snapshot.EnvGroupID != domain.ClaudeNativeEnvGroupID ||
		snapshot.ClaudeAccountID != first.ID || snapshot.AccountMode != domain.AccountModeManaged {
		t.Fatalf("pet Task runtime=%#v, want managed Claude account %s", snapshot, first.ID)
	}

	// Switching only the account (same model) must still move the Pet Task.
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petClaudeSettings("sonnet", &second.ID)); err != nil {
		t.Fatal(err)
	}
	if snapshot := petTaskSnapshotForTest(t, fixture); snapshot.ClaudeAccountID != second.ID || snapshot.AccountMode != domain.AccountModeManaged {
		t.Fatalf("account switch runtime=%#v", snapshot)
	}

	// A client that does not know the field keeps the stored account.
	view, err = fixture.service.UpdateOwnerPetSettings(fixture.ctx, petClaudeSettings("opus", nil))
	if err != nil {
		t.Fatal(err)
	}
	if view.PetClaudeAccountID != second.ID || view.PetWireModel != "opus" {
		t.Fatalf("omitted account readback=%#v", view)
	}
	if snapshot := petTaskSnapshotForTest(t, fixture); snapshot.ClaudeAccountID != second.ID || snapshot.WireModel != "opus" {
		t.Fatalf("omitted account runtime=%#v", snapshot)
	}

	// An explicit empty account is the Workspace login, which is not logged in.
	workspaceLogin := ""
	view, err = fixture.service.UpdateOwnerPetSettings(fixture.ctx, petClaudeSettings("opus", &workspaceLogin))
	if err != nil {
		t.Fatal(err)
	}
	if view.PetClaudeAccountID != "" || view.PetModelAvailable || !strings.Contains(view.PetModelUnavailableReason, "尚未登录") {
		t.Fatalf("workspace login readback=%#v", view)
	}
	if snapshot := petTaskSnapshotForTest(t, fixture); snapshot.ClaudeAccountID != "" || snapshot.AccountMode != domain.AccountModeWorkspace {
		t.Fatalf("workspace login runtime=%#v", snapshot)
	}
}

func TestPetSettingsManagedClaudeAccountValidationAndSourceSwitch(t *testing.T) {
	fixture, first, _ := petClaudeAccountFixture(t, &stubExecutor{})
	missing := "claude-missing"
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petClaudeSettings("sonnet", &missing)); err == nil ||
		!strings.Contains(err.Error(), "Claude 官方账号不可用") {
		t.Fatalf("unknown account accepted: %v", err)
	}
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petClaudeSettings("sonnet", &first.ID)); err != nil {
		t.Fatal(err)
	}
	// Moving to Provider clears the account, so it cannot resurface later.
	view, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petSettingsWithModel(domain.ModelSourceProvider, fixture.model.ID, "", ""))
	if err != nil {
		t.Fatal(err)
	}
	if view.Assistant.PetClaudeAccountID != "" || view.PetClaudeAccountID != "" || view.PetModelSource != domain.ModelSourceProvider {
		t.Fatalf("provider switch kept the Claude account: %#v", view)
	}
	if snapshot := petTaskSnapshotForTest(t, fixture); snapshot.ClaudeAccountID != "" || snapshot.ModelID != fixture.model.ID {
		t.Fatalf("provider switch runtime=%#v", snapshot)
	}
	view, err = fixture.service.UpdateOwnerPetSettings(fixture.ctx, petClaudeSettings("sonnet", nil))
	if err != nil {
		t.Fatal(err)
	}
	if view.PetClaudeAccountID != "" {
		t.Fatalf("cleared account came back: %#v", view)
	}
}

// claudeProfileExecutor records what the chat run could see of the managed
// profile while it was running.
type claudeProfileExecutor struct {
	mu         sync.Mutex
	configDir  string
	credential string
	snapshot   domain.RuntimeConfigSnapshot
}

func (executor *claudeProfileExecutor) Execute(_ context.Context, request ExecutionRequest, _ func(ExecutionEvent)) (ExecutionResult, error) {
	executor.mu.Lock()
	defer executor.mu.Unlock()
	if request.BackendSessionID == "assistant_chat" {
		executor.configDir = request.Environment["CLAUDE_CONFIG_DIR"]
		executor.snapshot = request.Snapshot
		if executor.configDir != "" {
			raw, _ := os.ReadFile(filepath.Join(executor.configDir, ".credentials.json"))
			executor.credential = string(raw)
		}
	}
	return ExecutionResult{Reply: "managed claude reply"}, nil
}

func TestPetChatUsesManagedClaudeAccountProfile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses the POSIX workspace fixture")
	}
	executor := &claudeProfileExecutor{}
	fixture, first, _ := petClaudeAccountFixture(t, executor)
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petClaudeSettings("sonnet", &first.ID)); err != nil {
		t.Fatal(err)
	}
	reply, err := fixture.service.AskOwnerAssistant(fixture.ctx, "hello")
	if err != nil || reply.Reply.Content != "managed claude reply" {
		t.Fatalf("chat reply=%#v err=%v", reply, err)
	}
	executor.mu.Lock()
	defer executor.mu.Unlock()
	if executor.snapshot.ClaudeAccountID != first.ID || executor.snapshot.AccountMode != domain.AccountModeManaged ||
		executor.snapshot.EnvGroupID != domain.ClaudeNativeEnvGroupID {
		t.Fatalf("chat snapshot=%#v", executor.snapshot)
	}
	if executor.configDir == "" || !strings.Contains(executor.credential, "fixture-access") {
		t.Fatal("chat ran without the managed account credential in its config dir")
	}
	if _, err := os.Stat(filepath.Join(executor.configDir, ".credentials.json")); !os.IsNotExist(err) {
		t.Fatalf("managed credential survived the chat run: %v", err)
	}
}

// Upgrading adds the column without touching existing selections. The only row
// it seeds is a pet Task whose main Agent already ran on a managed Claude
// account for the stored pet model, so the first settings sync after the
// upgrade does not quietly move that pet back to the Workspace login.
func TestPetClaudeAccountMigrationKeepsLegacyRuntimes(t *testing.T) {
	upgrade := func(t *testing.T, fixture *petTaskFixture) domain.OwnerAssistant {
		t.Helper()
		raw, err := sql.Open("sqlite", fixture.databasePath+"?_pragma=busy_timeout(10000)")
		if err != nil {
			t.Fatal(err)
		}
		_, err = raw.ExecContext(fixture.ctx, `
			ALTER TABLE owner_assistants DROP COLUMN pet_claude_account_id;
			DELETE FROM schema_migrations WHERE version=184;`)
		raw.Close()
		if err != nil {
			t.Fatal(err)
		}
		database, err := store.Open(fixture.ctx, fixture.databasePath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { database.Close() })
		assistant, err := database.EnsureOwnerAssistant(fixture.ctx, fixture.service.now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		return assistant
	}
	t.Run("managed pet Task", func(t *testing.T) {
		fixture, first, _ := petClaudeAccountFixture(t, &stubExecutor{})
		if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petClaudeSettings("sonnet", &first.ID)); err != nil {
			t.Fatal(err)
		}
		if assistant := upgrade(t, fixture); assistant.PetClaudeAccountID != first.ID {
			t.Fatalf("managed pet Task account was not carried over: %q", assistant.PetClaudeAccountID)
		}
	})
	t.Run("workspace login", func(t *testing.T) {
		fixture, _, _ := petClaudeAccountFixture(t, &stubExecutor{})
		workspaceLogin := ""
		if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petClaudeSettings("sonnet", &workspaceLogin)); err != nil {
			t.Fatal(err)
		}
		if assistant := upgrade(t, fixture); assistant.PetClaudeAccountID != "" || assistant.BrainModelID != domain.ClaudeNativeModelID("sonnet") {
			t.Fatalf("workspace-login pet changed by the migration: %#v", assistant)
		}
	})
	t.Run("provider", func(t *testing.T) {
		fixture, _, _ := petClaudeAccountFixture(t, &stubExecutor{})
		if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petSettingsWithModel(domain.ModelSourceProvider, fixture.model.ID, "", "")); err != nil {
			t.Fatal(err)
		}
		if assistant := upgrade(t, fixture); assistant.PetClaudeAccountID != "" || assistant.BrainModelID != fixture.model.ID {
			t.Fatalf("provider pet changed by the migration: %#v", assistant)
		}
	})
}
