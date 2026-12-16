package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

const claudeRuntimeCredential = `{"claudeAiOauth":{"accessToken":"fixture-access","refreshToken":"fixture-refresh","expiresAt":4102444800000}}`

func seedClaudeRuntimeAccount(t *testing.T, s *Service, vault *secrets.FileStore, label string) domain.ClaudeAccount {
	t.Helper()
	now := s.now().UTC()
	account := domain.ClaudeAccount{
		ID: domain.NewID("claude"), Label: label, Email: label + "@example.test", Status: "ready",
		CredentialConfigured: true, CreatedAt: now, UpdatedAt: now,
	}
	account.CredentialRef = "claude-account/" + account.ID + "/test"
	if err := vault.PutClaudeCredential(account.CredentialRef, claudeRuntimeCredential); err != nil {
		t.Fatal(err)
	}
	if err := s.store.InsertClaudeAccount(t.Context(), account); err != nil {
		t.Fatal(err)
	}
	return account
}

func TestClaudeManagedTurnResumeSwitchAndCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses the POSIX workspace fixture")
	}
	ctx := t.Context()
	firstGate := make(chan struct{})
	executor := agyTurnExecutor{started: make(chan ExecutionRequest, 2), proceed: map[string]chan struct{}{"Claude": firstGate}}
	fixture := newAgyTurnFixture(t, executor)
	service, database := fixture.service, fixture.database
	// A successful Turn is visible in SQLite before the scheduler finishes its
	// inbox and Round bookkeeping. Exercise each config change after that Turn
	// has fully settled.
	waitSettled := func(turn domain.Turn) {
		t.Helper()
		waitForTurn(t, database, turn.ID, domain.TurnSucceeded)
		for until := time.Now().Add(10 * time.Second); time.Now().Before(until); {
			service.mu.Lock()
			_, running := service.cancels[turn.ID]
			service.mu.Unlock()
			if !running {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("Turn bookkeeping did not finish")
	}

	manager := claudeaccount.New(ctx, database, fixture.secrets, "", nil)
	service.SetClaudeAccountManager(manager)
	account := seedClaudeRuntimeAccount(t, service, fixture.secrets, "Primary")
	other := seedClaudeRuntimeAccount(t, service, fixture.secrets, "Secondary")
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: "project-agy", WorkspaceID: "workspace-agy", Title: "Claude", Request: "test",
		ModelSource: domain.ModelSourceClaudeNative, ClaudeAccountID: account.ID, AccountMode: domain.AccountModeManaged,
		Filesystem: "workspace-write", Approval: "never", CollaborationMode: "single",
	})
	if err != nil {
		t.Fatal(err)
	}
	group, err := database.EnvGroup(ctx, domain.ClaudeNativeEnvGroupID)
	if err != nil {
		t.Fatal(err)
	}
	group.Environment = map[string]string{"ANTHROPIC_AUTH_TOKEN": "fixture-conflicting", "anthropic_api_key": "fixture-conflicting", "CLAUDE_CODE_OAUTH_TOKEN": "fixture-conflicting", "ANTHROPIC_BASE_URL": "https://fixture.invalid"}
	if err := database.UpsertEnvGroup(ctx, group); err != nil {
		t.Fatal(err)
	}

	first := fixture.submit(t, task)
	req := executor.awaitStart(t, "Claude")
	profile := req.Environment["CLAUDE_CONFIG_DIR"]
	if profile == "" || req.Snapshot.ClaudeAccountID != account.ID {
		t.Fatal("missing isolated managed session")
	}
	for name, value := range req.Environment {
		if strings.Contains(value, "fixture-conflicting") || value == "https://fixture.invalid" {
			t.Fatalf("conflicting %s reached executor", name)
		}
	}
	file := filepath.Join(profile, ".credentials.json")
	rotated := strings.ReplaceAll(claudeRuntimeCredential, "fixture-refresh", "fixture-refresh-next")
	if err := os.WriteFile(file, []byte(rotated), 0600); err != nil {
		t.Fatal(err)
	}
	close(firstGate)
	waitSettled(first)
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("managed credential survived the Turn")
	}
	if raw, _ := fixture.secrets.ClaudeCredential(account.CredentialRef); raw != rotated {
		t.Fatal("rotated credential did not reach the center")
	}

	second := fixture.submit(t, task)
	resumed := executor.awaitStart(t, "Claude")
	if resumed.Environment["CLAUDE_CONFIG_DIR"] != profile || resumed.ProviderSessionID == "" {
		t.Fatal("same account did not resume in its existing session home")
	}
	waitSettled(second)
	if _, err := service.ApplyAgentConfig(ctx, task.ID, "main", UpdateAgentConfigInput{ClaudeAccountID: &other.ID}); err != nil {
		t.Fatal(err)
	}
	third := fixture.submit(t, task)
	switched := executor.awaitStart(t, "Claude")
	if switched.Environment["CLAUDE_CONFIG_DIR"] == profile || switched.ProviderSessionID != "" || switched.Snapshot.ClaudeAccountID != other.ID {
		t.Fatal("switch reused the prior account session")
	}
	waitSettled(third)
	result, err := service.ApplyAgentConfig(ctx, task.ID, "main", UpdateAgentConfigInput{AccountMode: domain.AccountModeWorkspace})
	if err != nil || result.Agent.ClaudeAccountID != "" {
		t.Fatalf("switch to workspace login: %v", err)
	}
	fourth := fixture.submit(t, task)
	host := executor.awaitStart(t, "Claude")
	if host.Environment["CLAUDE_CONFIG_DIR"] != "" || host.ProviderSessionID != "" {
		t.Fatal("workspace default inherited managed session")
	}
	waitSettled(fourth)
}

func TestClaudeAccountSelectionRejectsInvalidModeAndSource(t *testing.T) {
	for _, test := range []struct{ source, mode, id string }{
		{"env", "", "claude-1"}, {"official", "", "claude-1"}, {"agy_native", "managed", "claude-1"},
		{"claude_native", "managed", ""}, {"claude_native", "workspace", "claude-1"},
	} {
		if err := validateRuntimeAccountSelection(test.source, test.mode, "", "", test.id); err == nil {
			t.Fatalf("accepted source %q and mode %q", test.source, test.mode)
		}
	}
	if err := validateRuntimeAccountSelection("claude_native", "workspace", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := validateRuntimeAccountSelection("claude_native", "managed", "", "", "claude-1"); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeDeleteDuringTurn(t *testing.T) {
	ctx := t.Context()
	finish := make(chan struct{})
	executor := agyTurnExecutor{started: make(chan ExecutionRequest, 1), proceed: map[string]chan struct{}{"Running": finish}}
	fixture := newAgyTurnFixture(t, executor)
	service, database := fixture.service, fixture.database
	manager := claudeaccount.New(ctx, database, fixture.secrets, "", nil)
	service.SetClaudeAccountManager(manager)
	account := seedClaudeRuntimeAccount(t, service, fixture.secrets, "Running")
	input := CreateTaskInput{
		ProjectID: "project-agy", WorkspaceID: "workspace-agy", Title: "Running", Request: "test",
		ModelSource: domain.ModelSourceClaudeNative, ClaudeAccountID: account.ID, AccountMode: domain.AccountModeManaged,
		Filesystem: "workspace-write", Approval: "never", CollaborationMode: "single",
	}
	task, err := service.CreateTask(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	input.Title = "Other Task"
	other, err := service.CreateTask(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	turn := fixture.submit(t, task)
	execution := executor.awaitStart(t, task.Title)
	dir := execution.Environment["CLAUDE_CONFIG_DIR"]
	if dir == "" {
		t.Fatal("running Turn had no Claude profile")
	}
	profile := filepath.Join(dir, ".credentials.json")

	deleteCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := manager.Delete(deleteCtx, account.ID); err != nil {
		t.Fatalf("delete waited for a running Turn: %v", err)
	}
	cancel()
	if _, ok := fixture.secrets.ClaudeCredential(account.CredentialRef); !ok {
		t.Fatal("vault credential was removed during the Turn")
	}
	if _, err := os.Stat(profile); err != nil {
		t.Fatalf("Turn lost its live credential: %v", err)
	}
	if _, err := service.CreateTask(ctx, input); !errors.Is(err, claudeaccount.ErrUnavailable) {
		t.Fatalf("new Task accepted the pending account: %v", err)
	}
	_, err = service.ApplyAgentConfig(ctx, other.ID, "main", UpdateAgentConfigInput{ClaudeAccountID: &account.ID})
	if coded, ok := AsCodedError(err); !ok || coded.Code != ErrCodeModelSelectionInvalid || coded.Message != claudeaccount.ErrUnavailable.Error() {
		t.Fatalf("edited Agent accepted the pending account: %v", err)
	}
	if _, err := service.SubmitAgentMessage(ctx, other.ID, "main", "test"); err == nil || !strings.Contains(err.Error(), "Claude 账号凭据不可用") {
		t.Fatalf("new Turn accepted the pending account: %v", err)
	}

	rotated := strings.ReplaceAll(claudeRuntimeCredential, "fixture-refresh", "fixture-refresh-after-delete")
	if err := os.WriteFile(profile, []byte(rotated), 0600); err != nil {
		t.Fatal(err)
	}
	close(finish)
	waitForTurn(t, database, turn.ID, domain.TurnSucceeded)
	waitForClaudeAccountDeletion(t, database, fixture.secrets, account)
	if _, err := os.Stat(profile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("finished Turn left a local credential: %v", err)
	}
}

func waitForClaudeAccountDeletion(t *testing.T, database *store.Store, vault *secrets.FileStore, account domain.ClaudeAccount) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		item, err := database.ClaudeAccount(t.Context(), account.ID)
		if err != nil {
			t.Fatal(err)
		}
		if item.Status == domain.ClaudeAccountDeleted && !item.DeletionPending {
			if _, ok := vault.ClaudeCredential(account.CredentialRef); ok {
				t.Fatal("deleted credential remains")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("account deletion did not finish")
}

func TestClaudeSoftDeleteKeepsTaskTurnAndSessionHistory(t *testing.T) {
	ctx := t.Context()
	finished := make(chan struct{})
	close(finished)
	executor := agyTurnExecutor{started: make(chan ExecutionRequest, 1), proceed: map[string]chan struct{}{"History": finished}}
	fixture := newAgyTurnFixture(t, executor)
	service, database := fixture.service, fixture.database
	manager := claudeaccount.New(ctx, database, fixture.secrets, "", nil)
	service.SetClaudeAccountManager(manager)
	account := seedClaudeRuntimeAccount(t, service, fixture.secrets, "History")
	input := CreateTaskInput{
		ProjectID: "project-agy", WorkspaceID: "workspace-agy", Title: "History", Request: "test",
		ModelSource: domain.ModelSourceClaudeNative, ClaudeAccountID: account.ID, AccountMode: domain.AccountModeManaged,
		Filesystem: "workspace-write", Approval: "never", CollaborationMode: "single",
	}
	task, err := service.CreateTask(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	input.Title = "Can no longer run"
	otherTask, err := service.CreateTask(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	turn := fixture.submit(t, task)
	executor.awaitStart(t, "History")
	waitForTurn(t, database, turn.ID, domain.TurnSucceeded)
	// Round settlement updates the Task after the Turn has already succeeded.
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	if err := service.CompleteTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := manager.Delete(ctx, account.ID); err != nil {
		t.Fatalf("delete an account referenced by Task, Agent, Turn and session: %v", err)
	}
	waitForClaudeAccountDeletion(t, database, fixture.secrets, account)
	history, err := database.Task(ctx, task.ID)
	if err != nil || history.Status != domain.TaskCompleted || history.RuntimeConfigSnapshotID != task.RuntimeConfigSnapshotID {
		t.Fatalf("completed Task changed after deletion: %v", err)
	}
	agents, err := service.TaskAgents(ctx, task.ID)
	if err != nil || len(agents) != 1 || agents[0].Status != "idle" || agents[0].ClaudeAccountID != account.ID ||
		agents[0].ClaudeAccountName != account.Label || agents[0].RuntimeConfigValid {
		t.Fatalf("historical Agent lost its account details or remained runnable: %+v (%v)", agents, err)
	}
	savedTurn, err := database.Turn(ctx, turn.ID)
	if err != nil || savedTurn.Status != domain.TurnSucceeded || savedTurn.BackendSessionID == "" {
		t.Fatalf("finished Turn or session link changed: %v", err)
	}
	for _, id := range []string{history.RuntimeConfigSnapshotID, agents[0].RuntimeConfigSnapshotID, savedTurn.RuntimeConfigSnapshotID} {
		snapshot, err := database.RuntimeSnapshot(ctx, id)
		if err != nil || snapshot.ClaudeAccountID != account.ID {
			t.Fatalf("historical snapshot lost the account: %v", err)
		}
	}
	sessions, err := database.ListBackendSessionsForTask(ctx, task.ID)
	if err != nil || len(sessions) != 1 || sessions[0].ID != savedTurn.BackendSessionID || sessions[0].ClaudeAccountID != account.ID {
		t.Fatalf("historical session lost the account: %v", err)
	}
	if _, err := service.CreateTask(ctx, input); !errors.Is(err, claudeaccount.ErrUnavailable) {
		t.Fatalf("create with deleted account: %v", err)
	}
	if _, err := service.SubmitAgentMessage(ctx, otherTask.ID, "main", "test"); err == nil || !strings.Contains(err.Error(), "Claude 账号凭据不可用") {
		t.Fatalf("new Turn with deleted account: %v", err)
	}
}

func TestPetClaudeAccountToolsCreateUpdateCatalogAndReview(t *testing.T) {
	fixture, project, workspace := petReviewFixture(t)
	s, ctx := fixture.service, fixture.ctx
	vault, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	s.SetClaudeAccountManager(claudeaccount.New(ctx, fixture.database, vault, "", nil))
	account := seedClaudeRuntimeAccount(t, s, vault, "Review")
	call := func(name string, args map[string]any) string {
		t.Helper()
		body, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := s.PetMCPToolForTask(ctx, petTaskID, name, body)
		if err != nil {
			t.Fatalf("%s failed: %v", name, err)
		}
		if strings.Contains(raw, "fixture-access") || strings.Contains(raw, "credential_ref") {
			t.Fatal("pet response contained credentials")
		}
		return raw
	}
	var source domain.Task
	reply := call("aha_create_task", map[string]any{
		"project_id": project.ID, "workspace_id": workspace.ID, "title": "Claude work", "request": "Test",
		"model_source": "claude_native", "wire_model": "sonnet", "claude_account_id": account.ID, "start": false,
	})
	if json.Unmarshal([]byte(reply), &source) != nil || source.ID == "" {
		t.Fatal("pet create did not return a Task")
	}
	if snapshot := reviewRuntimeSnapshot(t, fixture, source.ID); snapshot.ClaudeAccountID != account.ID || snapshot.AccountMode != "managed" {
		t.Fatal("pet creation lost the Claude account")
	}
	catalog := call("aha_model", map[string]any{"action": "catalog"})
	if !strings.Contains(catalog, account.ID) || !strings.Contains(catalog, "claude_accounts") {
		t.Fatal("pet catalog lost account information")
	}
	reviewModel := domain.Model{ID: domain.ClaudeNativeModelID("opus"), DisplayName: "Claude Opus", ProviderID: domain.OfficialClaudeProviderID,
		Backend: "claude", Source: "claude_native", WireModel: "opus", DefaultEnvGroupID: domain.ClaudeNativeEnvGroupID}
	if err := fixture.database.UpsertModel(ctx, reviewModel); err != nil {
		t.Fatal(err)
	}
	reply = call("aha_request_code_review", map[string]any{"task_id": source.ID, "review_model_id": reviewModel.ID})
	var review domain.Task
	if json.Unmarshal([]byte(reply), &review) != nil || review.ID == "" {
		t.Fatal("review did not return a Task")
	}
	if snapshot := reviewRuntimeSnapshot(t, fixture, review.ID); snapshot.ClaudeAccountID != account.ID {
		t.Fatal("review did not inherit the managed account")
	}
	call("aha_task_config", map[string]any{"action": "update_agent", "input": map[string]any{"task_id": source.ID, "claude_account_id": ""}})
	if snapshot := reviewRuntimeSnapshot(t, fixture, source.ID); snapshot.ClaudeAccountID != "" || snapshot.AccountMode != "workspace" {
		t.Fatal("pet update did not restore workspace login")
	}
}
