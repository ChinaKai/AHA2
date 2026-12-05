package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

const agyTurnToken = `{"token":{"access_token":"test-access","refresh_token":"test-refresh","token_type":"Bearer","expiry":"2026-12-04T10:00:00Z"},"auth_method":"oauth-personal","id_token_email":"owner@example.test"}`

type agyTurnExecutor struct {
	started             chan ExecutionRequest
	proceed             map[string]chan struct{}
	shutdownUnconfirmed bool
	err                 error
}

func (executor agyTurnExecutor) Execute(ctx context.Context, req ExecutionRequest, _ func(ExecutionEvent)) (ExecutionResult, error) {
	executor.started <- req
	select {
	case <-ctx.Done():
		return ExecutionResult{}, ctx.Err()
	case <-executor.proceed[req.Task.Title]:
	}
	return ExecutionResult{
		Reply: "ok", ProviderSessionID: "fixture-" + req.BackendSessionID,
		AgyShutdownUnconfirmed: executor.shutdownUnconfirmed,
	}, executor.err
}

type agyTurnFixture struct {
	service  *Service
	database *store.Store
	secrets  *secrets.FileStore
}

func newAgyTurnFixture(t *testing.T, executor agyTurnExecutor) agyTurnFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX profile integration. Windows startup arguments have their own fixture.")
	}
	ctx := t.Context()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	db, err := store.Open(ctx, filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	secretStore, err := secrets.Open(filepath.Join(dir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := db.CreateProject(ctx, domain.Project{ID: "project-agy", Name: "agy", ProjectType: "folder", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateWorkspace(ctx, domain.Workspace{
		ID: "workspace-agy", ProjectID: "project-agy", Name: "agy", Transport: "native", Locality: "local",
		RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	accounts := agyaccount.New(db, secretStore, nil)
	service := NewService(db, secretStore, executor)
	service.SetAgyAccountManager(accounts)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = service.Shutdown(shutdownCtx)
	})
	return agyTurnFixture{service: service, database: db, secrets: secretStore}
}

func (fixture agyTurnFixture) seedAccount(t *testing.T, email, label, token string) domain.AgyAccount {
	t.Helper()
	now := time.Now().UTC()
	item := domain.AgyAccount{ID: domain.NewID("agy-account"), Email: email, Label: label,
		CredentialConfigured: true, CreatedAt: now, UpdatedAt: now}
	item.CredentialRef = "agy-account/" + item.ID + "/token"
	if err := fixture.secrets.PutAgyCredential(item.CredentialRef, token); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.InsertAgyAccount(t.Context(), item); err != nil {
		t.Fatal(err)
	}
	return item
}

func (fixture agyTurnFixture) createTask(t *testing.T, title, accountID string) domain.Task {
	t.Helper()
	task, err := fixture.service.CreateTask(t.Context(), CreateTaskInput{
		ProjectID: "project-agy", WorkspaceID: "workspace-agy", Title: title, Request: "test",
		Isolation: "inplace", Backend: "agy", ModelSource: domain.ModelSourceAgyNative,
		AgyAccountID: accountID, Filesystem: "danger-full-access", Approval: "never", CollaborationMode: "single",
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func (fixture agyTurnFixture) submit(t *testing.T, task domain.Task) domain.Turn {
	t.Helper()
	turn, err := fixture.service.SubmitAgentMessage(t.Context(), task.ID, "main", "test")
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

func (executor agyTurnExecutor) awaitStart(t *testing.T, want string) ExecutionRequest {
	t.Helper()
	select {
	case req := <-executor.started:
		if req.Task.Title != want {
			t.Fatalf("expected %s to start, got %s", want, req.Task.Title)
		}
		return req
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not start", want)
		return ExecutionRequest{}
	}
}

func TestAgyTurnAccountIsolationAndRefresh(t *testing.T) {
	ctx := t.Context()
	executor := agyTurnExecutor{started: make(chan ExecutionRequest, 8), proceed: map[string]chan struct{}{
		"first": make(chan struct{}), "same": make(chan struct{}), "other": make(chan struct{}), "default": make(chan struct{}),
	}}
	fixture := newAgyTurnFixture(t, executor)
	a := fixture.seedAccount(t, "owner@example.test", "A", agyTurnToken)
	b := fixture.seedAccount(t, "other@example.test", "B", strings.ReplaceAll(agyTurnToken, "owner@example.test", "other@example.test"))
	first := fixture.createTask(t, "first", a.ID)
	same := fixture.createTask(t, "same", a.ID)
	other := fixture.createTask(t, "other", b.ID)
	defaultTask := fixture.createTask(t, "default", "")
	firstTurn := fixture.submit(t, first)
	firstRun := executor.awaitStart(t, "first")
	sameTurn := fixture.submit(t, same)
	otherTurn := fixture.submit(t, other)
	otherRun := executor.awaitStart(t, "other")
	if firstRun.AgyProfileDir == "" || otherRun.AgyProfileDir == firstRun.AgyProfileDir {
		t.Fatal("managed accounts did not receive independent profiles")
	}
	defaultTurn := fixture.submit(t, defaultTask)
	defaultRun := executor.awaitStart(t, "default")
	if defaultRun.AgyProfileDir != "" {
		t.Fatal("host login received a managed profile")
	}
	close(executor.proceed["other"])
	close(executor.proceed["default"])
	target := filepath.Join(firstRun.AgyProfileDir, "antigravity-cli", "antigravity-oauth-token")
	rotated := strings.ReplaceAll(agyTurnToken, "test-refresh", "test-rotated-refresh")
	if err := os.WriteFile(target, []byte(rotated), 0o600); err != nil {
		t.Fatal(err)
	}
	close(executor.proceed["first"])
	sameRun := executor.awaitStart(t, "same")
	value, err := os.ReadFile(filepath.Join(sameRun.AgyProfileDir, "antigravity-cli", "antigravity-oauth-token"))
	if err != nil || string(value) != rotated {
		t.Fatal("second Turn started before the first committed its refreshed token")
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the completed Turn left a token file on disk")
	}
	close(executor.proceed["same"])
	for _, turn := range []domain.Turn{firstTurn, sameTurn, otherTurn, defaultTurn} {
		waitForTurn(t, fixture.database, turn.ID, domain.TurnSucceeded)
	}

	again := fixture.submit(t, first)
	resumed := executor.awaitStart(t, "first")
	if resumed.AgyProfileDir != firstRun.AgyProfileDir || resumed.ProviderSessionID == "" {
		t.Fatal("same account did not resume its session profile")
	}
	waitForTurn(t, fixture.database, again.ID, domain.TurnSucceeded)
	result, err := fixture.service.ApplyAgentConfig(ctx, first.ID, "main", UpdateAgentConfigInput{AgyAccountID: &b.ID})
	if err != nil || result.Agent.AgyAccountID != b.ID {
		t.Fatalf("agent account switch failed: %v", err)
	}
	switched := fixture.submit(t, first)
	switchedRun := executor.awaitStart(t, "first")
	if switchedRun.AgyProfileDir == firstRun.AgyProfileDir || switchedRun.ProviderSessionID != "" {
		t.Fatal("new account reused the old account's provider session")
	}
	waitForTurn(t, fixture.database, switched.ID, domain.TurnSucceeded)
	empty := ""
	if result, err := fixture.service.ApplyAgentConfig(ctx, first.ID, "main", UpdateAgentConfigInput{AgyAccountID: &empty}); err != nil || result.Agent.AgyAccountID != "" {
		t.Fatalf("could not restore host login: %v", err)
	}
}

func TestAgyTurnUnconfirmedShutdownPreservesProfileToken(t *testing.T) {
	executor := agyTurnExecutor{
		started:             make(chan ExecutionRequest, 1),
		proceed:             map[string]chan struct{}{"unconfirmed": make(chan struct{})},
		shutdownUnconfirmed: true,
		err:                 errors.New("fixture transport could not confirm process shutdown"),
	}
	fixture := newAgyTurnFixture(t, executor)
	ctx := t.Context()
	account := fixture.seedAccount(t, "owner@example.test", "A", agyTurnToken)
	task := fixture.createTask(t, "unconfirmed", account.ID)
	turn := fixture.submit(t, task)
	req := executor.awaitStart(t, "unconfirmed")
	if req.AgyProfileDir == "" {
		t.Fatal("expected a managed profile")
	}
	target := filepath.Join(req.AgyProfileDir, "antigravity-cli", "antigravity-oauth-token")
	rotated := strings.ReplaceAll(agyTurnToken, "test-refresh", "test-rotated-refresh")
	if err := os.WriteFile(target, []byte(rotated), 0o600); err != nil {
		t.Fatal(err)
	}
	close(executor.proceed["unconfirmed"])

	waitForTurn(t, fixture.database, turn.ID, domain.TurnFailed)
	terminal, err := fixture.database.Turn(ctx, turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	tokenFile, err := os.ReadFile(target)
	if err != nil || string(tokenFile) != rotated {
		t.Error("unconfirmed process shutdown did not preserve the profile token")
	}
	if credential, ok := fixture.secrets.AgyCredential(account.CredentialRef); !ok || credential != agyTurnToken {
		t.Error("unconfirmed process shutdown wrote the profile token back to the secret store")
	}
	stored, err := fixture.database.AgyAccount(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.LastUsedAt.IsZero() {
		t.Error("unconfirmed process shutdown updated the account's last-used time")
	}
	const wantError = "agy process shutdown was unconfirmed; account credential synchronization was skipped"
	if terminal.Error != wantError {
		t.Errorf("Turn error = %q, want %q", terminal.Error, wantError)
	}
}
