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
	started chan ExecutionRequest
	proceed map[string]chan struct{}
}

func (executor agyTurnExecutor) Execute(ctx context.Context, req ExecutionRequest, _ func(ExecutionEvent)) (ExecutionResult, error) {
	executor.started <- req
	select {
	case <-ctx.Done():
		return ExecutionResult{}, ctx.Err()
	case <-executor.proceed[req.Task.Title]:
	}
	return ExecutionResult{Reply: "ok", ProviderSessionID: "fixture-" + req.BackendSessionID}, nil
}

func TestAgyTurnAccountIsolationAndRefresh(t *testing.T) {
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
	defer db.Close()
	secretStore, err := secrets.Open(filepath.Join(dir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	accounts := agyaccount.New(db, secretStore)
	a, err := accounts.Import(ctx, []byte(agyTurnToken), "A")
	if err != nil {
		t.Fatal(err)
	}
	b, err := accounts.Import(ctx, []byte(strings.ReplaceAll(agyTurnToken, "owner@example.test", "other@example.test")), "B")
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
	executor := agyTurnExecutor{started: make(chan ExecutionRequest, 8), proceed: map[string]chan struct{}{
		"first": make(chan struct{}), "same": make(chan struct{}), "other": make(chan struct{}), "default": make(chan struct{}),
	}}
	service := NewService(db, secretStore, executor)
	service.SetAgyAccountManager(accounts)
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = service.Shutdown(shutdownCtx)
	}()
	create := func(title, accountID string) domain.Task {
		t.Helper()
		task, err := service.CreateTask(ctx, CreateTaskInput{
			ProjectID: "project-agy", WorkspaceID: "workspace-agy", Title: title, Request: "test",
			Isolation: "inplace", Backend: "agy", ModelSource: domain.ModelSourceAgyNative,
			AgyAccountID: accountID, Filesystem: "danger-full-access", Approval: "never", CollaborationMode: "single",
		})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	submit := func(task domain.Task) domain.Turn {
		t.Helper()
		turn, err := service.SubmitAgentMessage(ctx, task.ID, "main", "test")
		if err != nil {
			t.Fatal(err)
		}
		return turn
	}
	awaitStart := func(want string) ExecutionRequest {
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
	first := create("first", a.ID)
	same := create("same", a.ID)
	other := create("other", b.ID)
	defaultTask := create("default", "")
	firstTurn := submit(first)
	firstRun := awaitStart("first")
	sameTurn := submit(same)
	otherTurn := submit(other)
	otherRun := awaitStart("other")
	if firstRun.AgyProfileDir == "" || otherRun.AgyProfileDir == firstRun.AgyProfileDir {
		t.Fatal("managed accounts did not receive independent profiles")
	}
	defaultTurn := submit(defaultTask)
	defaultRun := awaitStart("default")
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
	sameRun := awaitStart("same")
	value, err := os.ReadFile(filepath.Join(sameRun.AgyProfileDir, "antigravity-cli", "antigravity-oauth-token"))
	if err != nil || string(value) != rotated {
		t.Fatal("second Turn started before the first committed its refreshed token")
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the completed Turn left a token file on disk")
	}
	close(executor.proceed["same"])
	for _, turn := range []domain.Turn{firstTurn, sameTurn, otherTurn, defaultTurn} {
		waitForTurn(t, db, turn.ID, domain.TurnSucceeded)
	}

	again := submit(first)
	resumed := awaitStart("first")
	if resumed.AgyProfileDir != firstRun.AgyProfileDir || resumed.ProviderSessionID == "" {
		t.Fatal("same account did not resume its session profile")
	}
	waitForTurn(t, db, again.ID, domain.TurnSucceeded)
	result, err := service.ApplyAgentConfig(ctx, first.ID, "main", UpdateAgentConfigInput{AgyAccountID: &b.ID})
	if err != nil || result.Agent.AgyAccountID != b.ID {
		t.Fatalf("agent account switch failed: %v", err)
	}
	switched := submit(first)
	switchedRun := awaitStart("first")
	if switchedRun.AgyProfileDir == firstRun.AgyProfileDir || switchedRun.ProviderSessionID != "" {
		t.Fatal("new account reused the old account's provider session")
	}
	waitForTurn(t, db, switched.ID, domain.TurnSucceeded)
	empty := ""
	if result, err := service.ApplyAgentConfig(ctx, first.ID, "main", UpdateAgentConfigInput{AgyAccountID: &empty}); err != nil || result.Agent.AgyAccountID != "" {
		t.Fatalf("could not restore host login: %v", err)
	}
}
