package app

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

// petAgyAccountFixture is the owner's setup after this feature: the pet
// Workspace can run agy, and AHA holds ready managed Antigravity accounts.
func petAgyAccountFixture(t *testing.T, executor Executor) (*petTaskFixture, domain.AgyAccount, domain.AgyAccount) {
	t.Helper()
	fixture := newPetTaskFixtureWithExecutor(t, executor)
	// agy profiles live under $HOME; keep the test away from the real one.
	t.Setenv("HOME", t.TempDir())
	fixture.createPetDraft(t, petTaskIntro)
	vault, err := secrets.Open(filepath.Join(t.TempDir(), "agy-secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	fixture.service.SetAgyAccountManager(agyaccount.New(fixture.database, vault, nil))
	first := seedPetAgyAccount(t, fixture, vault, "agy-a@example.test", "Agy A", true)
	second := seedPetAgyAccount(t, fixture, vault, "agy-b@example.test", "Agy B", true)
	workspace, err := fixture.service.ensurePetWorkspace(fixture.ctx)
	if err != nil {
		t.Fatal(err)
	}
	workspace.Capabilities = map[string]any{
		"agy": map[string]any{"status": "ready", "model_ids": []string{"fixture-model"}},
	}
	if err := fixture.database.UpdateWorkspaceDetection(fixture.ctx, workspace); err != nil {
		t.Fatal(err)
	}
	return fixture, first, second
}

func seedPetAgyAccount(t *testing.T, fixture *petTaskFixture, vault *secrets.FileStore, email, label string, credential bool) domain.AgyAccount {
	t.Helper()
	now := fixture.service.now().UTC()
	item := domain.AgyAccount{
		ID: domain.NewID("agy-account"), Email: email, Label: label,
		CredentialConfigured: credential, CreatedAt: now, UpdatedAt: now,
	}
	item.CredentialRef = "agy-account/" + item.ID + "/token"
	if credential {
		token := fmt.Sprintf(`{"token":{"access_token":"access-%s","refresh_token":"refresh","token_type":"Bearer","expiry":"2027-12-04T10:00:00Z"},"auth_method":"oauth-personal","id_token_email":%q}`, item.ID, email)
		if err := vault.PutAgyCredential(item.CredentialRef, token); err != nil {
			t.Fatal(err)
		}
	}
	if err := fixture.database.InsertAgyAccount(fixture.ctx, item); err != nil {
		t.Fatal(err)
	}
	return item
}

func petAgySettings(wireModel string, accountID *string) PetSettingsInput {
	input := petSettingsWithModel(domain.ModelSourceAgyNative, "", wireModel, "")
	input.PetAgyAccountID = accountID
	return input
}

// agyProfileExecutor records the managed profile the one-shot chat could see.
type agyProfileExecutor struct {
	mu         sync.Mutex
	profileDir string
	token      string
	snapshot   domain.RuntimeConfigSnapshot
}

func (executor *agyProfileExecutor) Execute(_ context.Context, request ExecutionRequest, _ func(ExecutionEvent)) (ExecutionResult, error) {
	executor.mu.Lock()
	defer executor.mu.Unlock()
	if request.BackendSessionID == "assistant_chat" {
		executor.profileDir = request.AgyProfileDir
		executor.snapshot = request.Snapshot
		if executor.profileDir != "" {
			raw, _ := os.ReadFile(filepath.Join(executor.profileDir, "antigravity-cli", "antigravity-oauth-token"))
			executor.token = string(raw)
		}
	}
	return ExecutionResult{Reply: "managed agy reply"}, nil
}

func TestPetChatUsesManagedAgyAccountProfile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses the POSIX profile fixture")
	}
	executor := &agyProfileExecutor{}
	fixture, first, _ := petAgyAccountFixture(t, executor)
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petAgySettings("fixture-model", &first.ID)); err != nil {
		t.Fatal(err)
	}
	reply, err := fixture.service.AskOwnerAssistant(fixture.ctx, "hello")
	if err != nil || reply.Reply.Content != "managed agy reply" {
		t.Fatalf("reply=%#v err=%v", reply, err)
	}
	executor.mu.Lock()
	profileDir, token, snapshot := executor.profileDir, executor.token, executor.snapshot
	executor.mu.Unlock()
	if profileDir == "" {
		t.Fatal("chat ran without a managed agy profile")
	}
	if !strings.Contains(token, first.Email) {
		t.Fatalf("managed agy profile token=%q does not carry the selected account", token)
	}
	if snapshot.AgyAccountID != first.ID || snapshot.AccountMode != domain.AccountModeManaged {
		t.Fatalf("chat snapshot=%#v", snapshot)
	}
	if _, err := os.Stat(filepath.Join(profileDir, "antigravity-cli", "antigravity-oauth-token")); !os.IsNotExist(err) {
		t.Fatalf("managed agy credential survived the chat run: %v", err)
	}
}

func TestPetSettingsSelectAgyAccountReadBackAndTaskRuntime(t *testing.T) {
	fixture, first, second := petAgyAccountFixture(t, &stubExecutor{})

	view, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petAgySettings("fixture-model", &first.ID))
	if err != nil {
		t.Fatal(err)
	}
	if view.Assistant.PetAgyAccountID != first.ID || view.Assistant.PetClaudeAccountID != "" {
		t.Fatalf("stored accounts=(agy=%q claude=%q)", view.Assistant.PetAgyAccountID, view.Assistant.PetClaudeAccountID)
	}
	if view.PetModelSource != domain.ModelSourceAgyNative || view.PetWireModel != "fixture-model" ||
		view.PetAgyAccountID != first.ID || view.PetCodexAccountID != "" || view.PetAccountName != "Agy A" {
		t.Fatalf("settings readback=%#v", view)
	}
	if !view.PetModelAvailable || !strings.Contains(view.PetModelLabel, "Agy A") {
		t.Fatalf("account readback available=%v reason=%q label=%q", view.PetModelAvailable, view.PetModelUnavailableReason, view.PetModelLabel)
	}

	// Reopening the settings reads the same selection back.
	reopened, err := fixture.service.OwnerAssistant(fixture.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.PetModelSource != domain.ModelSourceAgyNative || reopened.PetWireModel != "fixture-model" || reopened.PetAgyAccountID != first.ID {
		t.Fatalf("reopened readback=%#v", reopened)
	}
	snapshot := petTaskSnapshotForTest(t, fixture)
	if snapshot.Backend != "agy" || snapshot.ModelID != domain.AgyNativeModelID("fixture-model") ||
		snapshot.EnvGroupID != domain.AgyNativeEnvGroupID || snapshot.AgyAccountID != first.ID ||
		snapshot.AccountMode != domain.AccountModeManaged {
		t.Fatalf("pet Task runtime=%#v, want managed Antigravity account %s", snapshot, first.ID)
	}

	// Switching only the account (same model) must still move the Pet Task.
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petAgySettings("fixture-model", &second.ID)); err != nil {
		t.Fatal(err)
	}
	if snapshot := petTaskSnapshotForTest(t, fixture); snapshot.AgyAccountID != second.ID || snapshot.AccountMode != domain.AccountModeManaged {
		t.Fatalf("account switch runtime=%#v", snapshot)
	}

	// A client that does not know the field keeps the stored account.
	view, err = fixture.service.UpdateOwnerPetSettings(fixture.ctx, petAgySettings("default", nil))
	if err != nil {
		t.Fatal(err)
	}
	if view.PetAgyAccountID != second.ID || view.PetWireModel != "default" {
		t.Fatalf("omitted account readback=%#v", view)
	}
	if snapshot := petTaskSnapshotForTest(t, fixture); snapshot.AgyAccountID != second.ID || snapshot.WireModel != "default" {
		t.Fatalf("omitted account runtime=%#v", snapshot)
	}

	// An explicit empty account is the Workspace login the user asked for.
	workspaceLogin := ""
	view, err = fixture.service.UpdateOwnerPetSettings(fixture.ctx, petAgySettings("default", &workspaceLogin))
	if err != nil {
		t.Fatal(err)
	}
	if view.PetAgyAccountID != "" || view.PetModelSource != domain.ModelSourceAgyNative {
		t.Fatalf("workspace login readback=%#v", view)
	}
	if snapshot := petTaskSnapshotForTest(t, fixture); snapshot.AgyAccountID != "" || snapshot.AccountMode != domain.AccountModeWorkspace {
		t.Fatalf("workspace login runtime=%#v", snapshot)
	}

	// Moving to Provider clears the account, so it cannot resurface later.
	view, err = fixture.service.UpdateOwnerPetSettings(fixture.ctx, petSettingsWithModel(domain.ModelSourceProvider, fixture.model.ID, "", ""))
	if err != nil {
		t.Fatal(err)
	}
	if view.Assistant.PetAgyAccountID != "" || view.PetAgyAccountID != "" || view.PetModelSource != domain.ModelSourceProvider {
		t.Fatalf("provider switch kept the agy account: %#v", view)
	}
}

func TestPetSettingsAgyAccountValidation(t *testing.T) {
	fixture, first, _ := petAgyAccountFixture(t, &stubExecutor{})
	missing := "agy-account-missing"
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petAgySettings("fixture-model", &missing)); err == nil ||
		!strings.Contains(err.Error(), "已不存在") {
		t.Fatalf("unknown account accepted: %v", err)
	}
	noCredential := seedPetAgyAccount(t, fixture, nil, "agy-nocred@example.test", "No Credential", false)
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petAgySettings("fixture-model", &noCredential.ID)); err == nil ||
		!strings.Contains(err.Error(), "尚未配置凭据") {
		t.Fatalf("credential-less account accepted: %v", err)
	}
	pending := seedPetAgyAccount(t, fixture, nil, "agy-pending@example.test", "Pending", false)
	if _, err := fixture.database.MarkAgyAccountForDeletion(fixture.ctx, pending.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petAgySettings("fixture-model", &pending.ID)); err == nil ||
		!strings.Contains(err.Error(), "已不存在") {
		t.Fatalf("deleting account accepted: %v", err)
	}
	deleted := seedPetAgyAccount(t, fixture, nil, "agy-deleted@example.test", "Deleted", false)
	if _, err := fixture.database.MarkAgyAccountForDeletion(fixture.ctx, deleted.ID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.FinishAgyAccountDeletion(fixture.ctx, deleted.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petAgySettings("fixture-model", &deleted.ID)); err == nil ||
		!strings.Contains(err.Error(), "已不存在") {
		t.Fatalf("soft-deleted account accepted: %v", err)
	}
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petAgySettings("fixture-model", &first.ID)); err != nil {
		t.Fatal(err)
	}
	// A Codex account ID cannot be smuggled into an agy selection.
	input := petAgySettings("fixture-model", &first.ID)
	input.PetCodexAccountID = "account-codex"
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, input); err == nil {
		t.Fatal("agy selection accepted a Codex account id")
	}
}

func TestPetSettingsAgyFallbackModelsRoundTrip(t *testing.T) {
	fixture, first, second := petAgyAccountFixture(t, &stubExecutor{})
	input := petAgySettings("fixture-model", &first.ID)
	chain := []domain.FallbackModel{
		{ModelSource: domain.ModelSourceAgyNative, ModelID: domain.AgyNativeModelID("fixture-model"), WireModel: "fixture-model", AgyAccountID: first.ID},
		{ModelSource: domain.ModelSourceAgyNative, ModelID: domain.AgyNativeModelID("default"), WireModel: "default", AgyAccountID: second.ID},
	}
	input.PetFallbackModels = &chain
	view, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Assistant.PetFallbackModels) != 2 || view.Assistant.PetFallbackModels[0].AgyAccountID != first.ID ||
		view.Assistant.PetFallbackModels[1].AgyAccountID != second.ID {
		t.Fatalf("fallback readback=%#v", view.Assistant.PetFallbackModels)
	}
	reopened, err := fixture.service.OwnerAssistant(fixture.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(reopened.Assistant.PetFallbackModels) != 2 || reopened.Assistant.PetFallbackModels[1].AgyAccountID != second.ID {
		t.Fatalf("reopened fallback=%#v", reopened.Assistant.PetFallbackModels)
	}
}

// Upgrading adds the column without touching existing selections and carries
// over a pet Task that already ran on a managed Antigravity account.
func TestPetAgyAccountMigrationKeepsLegacyRuntimes(t *testing.T) {
	upgrade := func(t *testing.T, fixture *petTaskFixture) domain.OwnerAssistant {
		t.Helper()
		raw, err := sql.Open("sqlite", fixture.databasePath+"?_pragma=busy_timeout(10000)")
		if err != nil {
			t.Fatal(err)
		}
		_, err = raw.ExecContext(fixture.ctx, `
			ALTER TABLE owner_assistants DROP COLUMN pet_agy_account_id;
			DELETE FROM schema_migrations WHERE version=188;`)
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
		fixture, first, _ := petAgyAccountFixture(t, &stubExecutor{})
		if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petAgySettings("fixture-model", &first.ID)); err != nil {
			t.Fatal(err)
		}
		if assistant := upgrade(t, fixture); assistant.PetAgyAccountID != first.ID {
			t.Fatalf("managed pet Task account was not carried over: %q", assistant.PetAgyAccountID)
		}
	})
	t.Run("workspace login", func(t *testing.T) {
		fixture, _, _ := petAgyAccountFixture(t, &stubExecutor{})
		workspaceLogin := ""
		if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, petAgySettings("fixture-model", &workspaceLogin)); err != nil {
			t.Fatal(err)
		}
		if assistant := upgrade(t, fixture); assistant.PetAgyAccountID != "" || assistant.BrainModelID != domain.AgyNativeModelID("fixture-model") {
			t.Fatalf("workspace-login pet changed by the migration: %#v", assistant)
		}
	})
}
