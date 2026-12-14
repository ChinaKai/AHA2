package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

// onboardingNamedExecutor gives each backend a unique binary name so a real
// codex/claude on the test host cannot satisfy the lookup.
type onboardingNamedExecutor struct{ StubExecutor }

func (onboardingNamedExecutor) BackendBinary(name string) string {
	return "aha-onboarding-test-" + name
}

func newOnboardingTestService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	return newOnboardingTestServiceWithExecutor(t, onboardingNamedExecutor{})
}

func newOnboardingTestServiceWithExecutor(t *testing.T, executor Executor) (*Service, *store.Store) {
	t.Helper()
	ctx := context.Background()
	db, err := currentSchemaStoreTemplate.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(db, nil, executor)
	t.Cleanup(func() { _ = service.Shutdown(ctx); _ = db.Close() })
	return service, db
}

// onboardingGatedExecutor holds every Turn inside Execute until the test lets
// it go. The service's own runner then makes every status change of every
// Turn, from queued through running to the finish; the test only decides when
// a Turn may leave running, so it never writes a Turn status itself.
type onboardingGatedExecutor struct {
	onboardingNamedExecutor
	entered chan string
	release chan struct{}
}

func newOnboardingGatedExecutor() *onboardingGatedExecutor {
	return &onboardingGatedExecutor{entered: make(chan string), release: make(chan struct{})}
}

func (e *onboardingGatedExecutor) Execute(ctx context.Context, request ExecutionRequest, _ func(ExecutionEvent)) (ExecutionResult, error) {
	select {
	case e.entered <- request.Turn.ID:
	case <-ctx.Done():
		return ExecutionResult{}, ctx.Err()
	}
	select {
	case <-e.release:
	case <-ctx.Done():
		return ExecutionResult{}, ctx.Err()
	}
	return ExecutionResult{Reply: "done", ProviderSessionID: "onboarding-" + request.Task.ID}, nil
}

// awaitRunning returns once the runner has moved turnID to running and handed
// it to the executor, which keeps it there until finish.
func (e *onboardingGatedExecutor) awaitRunning(t *testing.T, db *store.Store, turnID string) domain.Turn {
	t.Helper()
	select {
	case got := <-e.entered:
		if got != turnID {
			t.Fatalf("the runner started turn %s, want %s", got, turnID)
		}
	case <-time.After(15 * time.Second):
		turn, _ := db.Turn(context.Background(), turnID)
		t.Fatalf("turn %s never reached the executor: %+v", turnID, turn)
	}
	turn, err := db.Turn(context.Background(), turnID)
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

// finish lets the held Turn return and waits until the runner has settled it,
// including the follow-up scheduling after the terminal status. A Turn the
// runner starts after it fails the test: nothing here asks for one.
func (e *onboardingGatedExecutor) finish(t *testing.T, service *Service, db *store.Store, turnID string) {
	t.Helper()
	select {
	case e.release <- struct{}{}:
	case <-time.After(15 * time.Second):
		turn, _ := db.Turn(context.Background(), turnID)
		t.Fatalf("turn %s is no longer held by the executor: status=%s error=%q", turnID, turn.Status, turn.Error)
	}
	waitForTurn(t, db, turnID, domain.TurnSucceeded)
	idle := make(chan struct{})
	go func() { service.runWG.Wait(); close(idle) }()
	select {
	case <-idle:
	case started := <-e.entered:
		t.Fatalf("after turn %s the runner started another turn %s", turnID, started)
	case <-time.After(15 * time.Second):
		t.Fatalf("the runner did not settle turn %s", turnID)
	}
}

func onboardingBackend(view OnboardingView, id string) OnboardingBackend {
	for _, backend := range view.Backends {
		if backend.ID == id {
			return backend
		}
	}
	return OnboardingBackend{}
}

func addOnboardingProviderModel(t *testing.T, db *store.Store, backend string) domain.Model {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	provider := domain.Provider{ID: "provider", Name: "Provider", BaseURL: "http://127.0.0.1:1", CreatedAt: now, UpdatedAt: now}
	if err := db.UpsertProvider(ctx, provider); err != nil {
		t.Fatal(err)
	}
	wireAPI := "responses"
	if backend == "claude" {
		wireAPI = "anthropic_messages"
	}
	model := domain.Model{ID: "model-" + backend, DisplayName: "Model " + backend, ProviderID: provider.ID, Source: domain.ModelSourceProvider,
		Backend: backend, WireAPI: wireAPI, WireModel: "example", CreatedAt: now, UpdatedAt: now}
	if err := db.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	return model
}

// The blocking scenario: the owner installs a backend CLI while AHA runs. The
// next guide read (no restart, no cache flush) must see it through the same
// live lookup Turns use, and only then offer the Provider model as ready.
func TestOnboardingDetectsCLIInstalledWhileRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture is POSIX only")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin")
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	model := addOnboardingProviderModel(t, db, "codex")

	view, err := service.Onboarding(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, backend := range view.Backends {
		ids = append(ids, backend.ID)
	}
	if strings.Join(ids, ",") != "claude,codex,agy,dsh" || len(view.BackendCLI) != 4 {
		t.Fatalf("all four backends must be reported: %v %v", ids, view.BackendCLI)
	}
	codex := onboardingBackend(view, "codex")
	if codex.CLIInstalled || codex.Ready || view.Recommended != nil || len(codex.Sources) == 0 {
		t.Fatalf("before installation: %+v recommended=%+v", codex, view.Recommended)
	}
	for _, source := range codex.Sources {
		if source.Ready || source.Reason != "cli_missing" {
			t.Fatalf("a source without CLI must not be ready: %+v", source)
		}
	}

	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "aha-onboarding-test-codex"), []byte("#!/bin/sh\necho codex-cli 9.9.9\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	view, err = service.Onboarding(ctx)
	if err != nil {
		t.Fatal(err)
	}
	codex = onboardingBackend(view, "codex")
	if !codex.CLIInstalled || !view.BackendCLI["codex"] || codex.CLIVersion != "codex-cli 9.9.9" || codex.CLIPath != filepath.Join("~", ".local", "bin", "aha-onboarding-test-codex") {
		t.Fatalf("CLI installed while running was not detected: %+v", codex)
	}
	if !codex.Ready || view.Recommended == nil || view.Recommended.Key != "provider:"+model.ID || view.Recommended.ModelID != model.ID {
		t.Fatalf("ready provider source was not recommended: %+v %+v", codex, view.Recommended)
	}
	if len(view.Models) != 1 || view.Models[0].ID != model.ID {
		t.Fatalf("legacy models field changed: %+v", view.Models)
	}
}

func TestOnboardingRefreshRedetectsStaleHostProbes(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	service.onboardingLookPathFn = func(name string) (string, error) {
		if strings.HasSuffix(name, "-claude") || strings.HasSuffix(name, "-codex") {
			return "/opt/cli/" + name, nil
		}
		return "", errors.New("missing")
	}
	var detections atomic.Int32
	// Refresh re-detects up to two workspaces at once.
	var detectedMu sync.Mutex
	detected := map[string]bool{}
	service.SetWorkspaceDetector(func(_ context.Context, item domain.Workspace) (domain.Workspace, error) {
		detections.Add(1)
		detectedMu.Lock()
		detected[item.ID] = true
		detectedMu.Unlock()
		item.LastDetectedAt = time.Now().UTC()
		item.Capabilities = map[string]any{
			"claude": map[string]any{"status": "ready", "auth_status": "logged_in"},
			"codex":  map[string]any{"status": "ready", "auth_status": "logged_in"},
		}
		return item, nil
	})
	root := t.TempDir()
	user, err := service.CreateOnboardingWorkspace(ctx, "Mine", &root)
	if err != nil {
		t.Fatal(err)
	}
	user.Capabilities = map[string]any{"codex": map[string]any{"status": "not_installed"}}
	user.LastDetectedAt = time.Now().UTC()
	if err := db.UpdateWorkspaceDetection(ctx, user); err != nil {
		t.Fatal(err)
	}

	view, err := service.Onboarding(ctx)
	if err != nil || detections.Load() != 0 {
		t.Fatalf("a plain read must not detect: %d %v", detections.Load(), err)
	}
	if onboardingBackend(view, "claude").WorkspaceLogin != "unknown" {
		t.Fatalf("login before detection: %+v", onboardingBackend(view, "claude"))
	}
	view, err = service.Onboarding(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	detectedMu.Lock()
	missed := !detected[petWorkspaceID] || !detected[user.ID]
	detectedMu.Unlock()
	if missed {
		t.Fatalf("refresh must re-detect the pet workspace and the stale user probe: %v", detected)
	}
	stored, err := db.Workspace(ctx, user.ID)
	if probe, _ := stored.Capabilities["codex"].(map[string]any); err != nil || probe["status"] != "ready" {
		t.Fatalf("stale probe was not replaced: %+v %v", stored.Capabilities, err)
	}
	claude := onboardingBackend(view, "claude")
	if claude.WorkspaceLogin != "logged_in" || !claude.Ready {
		t.Fatalf("host login after refresh: %+v", claude)
	}
	if view.Recommended == nil || view.Recommended.Key != "workspace:claude" || view.Recommended.ModelSource != domain.ModelSourceClaudeNative {
		t.Fatalf("host login should be recommended first: %+v", view.Recommended)
	}
	if dsh := onboardingBackend(view, "dsh"); dsh.WorkspaceLogin != "unsupported" || dsh.Ready {
		t.Fatalf("dsh has no host login: %+v", dsh)
	}
}

// Every non-Provider source is accepted; the read-only boundary is verified
// before the Task starts, and the default starts it.
func TestOnboardingTaskAcceptsNativeSourceAndStartsAfterVerification(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	if _, err := workspacepkg.LookPathLive("git"); err != nil {
		t.Skip("git is not installed")
	}
	found := map[string]bool{"agy": false}
	service.onboardingLookPathFn = func(name string) (string, error) {
		if name == "git" {
			// The starter folder becomes a Git repository, which agy needs.
			return workspacepkg.LookPathLive("git")
		}
		if found[strings.TrimPrefix(name, "aha-onboarding-test-")] {
			return "/opt/cli/" + name, nil
		}
		return "", errors.New("missing")
	}
	var detections atomic.Int32
	service.SetWorkspaceDetector(func(_ context.Context, item domain.Workspace) (domain.Workspace, error) {
		detections.Add(1)
		item.LastDetectedAt = time.Now().UTC()
		item.Capabilities = map[string]any{"agy": map[string]any{"status": "ready", "model_ids": []string{"default"}, "current_model_id": "default"}}
		return item, nil
	})
	workspace, err := service.CreateOnboardingWorkspace(ctx, "Starter", nil)
	if err != nil {
		t.Fatal(err)
	}
	input := OnboardingTaskInput{WorkspaceID: workspace.ID, ModelSource: "agy_native", WireModel: "default", Title: "Explore", Request: "Summarize README.md"}
	if _, err := service.CreateOnboardingTask(ctx, input); !errors.Is(err, ErrOnboardingCLI) {
		t.Fatalf("missing agy must be reported, got %v", err)
	}
	found["agy"] = true
	task, err := service.CreateOnboardingTask(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status == domain.TaskDraft {
		t.Fatalf("default start mode must start the task: %+v", task)
	}
	if detections.Load() != 1 {
		t.Fatalf("host-login source should refresh the unprobed workspace once, got %d", detections.Load())
	}
	agent, err := db.TaskAgent(ctx, task.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := db.RuntimeSnapshot(ctx, agent.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	var permissions map[string]string
	_ = json.Unmarshal([]byte(snapshot.PermissionsJSON), &permissions)
	if snapshot.Backend != "agy" || permissions["filesystem"] != "read-only" || permissions["approval"] != "never" ||
		task.Isolation != "inplace" || task.CollaborationMode != "single" || task.MaxAgents != 1 {
		t.Fatalf("read-only boundary not kept: %+v %+v %+v", task, snapshot, permissions)
	}
	again, err := service.CreateOnboardingTask(ctx, input)
	if err != nil || again.ID != task.ID {
		t.Fatalf("a retry must return the same task: %+v %v", again, err)
	}
	view, err := service.Onboarding(ctx)
	if err != nil || view.TaskID != task.ID || view.TaskStatus == string(domain.TaskDraft) {
		t.Fatalf("view after task: %+v %v", view, err)
	}
}

func TestOnboardingTaskManualStartAndModelIDCompatibility(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	service.onboardingLookPathFn = func(name string) (string, error) { return "/opt/cli/" + name, nil }
	model := addOnboardingProviderModel(t, db, "dsh")
	root := t.TempDir()
	workspace, err := service.CreateOnboardingWorkspace(ctx, "Existing", &root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateOnboardingTask(ctx, OnboardingTaskInput{WorkspaceID: workspace.ID, ModelID: model.ID, ModelSource: "agy_native", Title: "T", Request: "R"}); !errors.Is(err, ErrOnboardingModel) {
		t.Fatalf("a source that contradicts the model must be refused, got %v", err)
	}
	task, err := service.CreateOnboardingTask(ctx, OnboardingTaskInput{WorkspaceID: workspace.ID, ModelID: model.ID, Title: "T", Request: "R", StartMode: "manual"})
	if err != nil || task.Status != domain.TaskDraft {
		t.Fatalf("manual start must stay a draft: %+v %v", task, err)
	}
	if _, err := service.UpdateAgentConfig(ctx, task.ID, "main", UpdateAgentConfigInput{Filesystem: "workspace-write"}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateOnboardingTask(ctx, OnboardingTaskInput{WorkspaceID: workspace.ID, ModelID: model.ID, Title: "T", Request: "R"}); !errors.Is(err, ErrOnboardingPermissions) {
		t.Fatalf("a widened draft must not be started, got %v", err)
	}
	stored, err := db.Task(ctx, task.ID)
	if err != nil || stored.Status != domain.TaskDraft {
		t.Fatalf("the widened draft was started: %+v %v", stored, err)
	}
}

func TestOnboardingWorkspaceStepIsIdempotentAndDetectsGit(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	first, err := service.CreateOnboardingWorkspace(ctx, "Starter", nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.CreateOnboardingWorkspace(ctx, "Starter", nil)
	if err != nil || second.ID != first.ID {
		t.Fatalf("second managed request created %+v, %v", second, err)
	}
	readme, err := os.ReadFile(filepath.Join(first.RootPath, "README.md"))
	if err != nil || !strings.Contains(string(readme), "Task") || !strings.Contains(string(readme), first.ID) {
		t.Fatalf("starter README: %q %v", readme, err)
	}
	if _, err := os.Stat(filepath.Join(first.RootPath, "notes", "ideas.md")); err != nil {
		t.Fatalf("starter notes missing: %v", err)
	}
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	git, err := service.CreateOnboardingWorkspace(ctx, "Repo", &repo)
	if err != nil || git.ID == first.ID {
		t.Fatalf("existing directory after starter: %+v %v", git, err)
	}
	project, err := db.Project(ctx, git.ProjectID)
	if err != nil || project.ProjectType != "git" {
		t.Fatalf("git root should create a git project: %+v %v", project, err)
	}
	same, err := service.CreateOnboardingWorkspace(ctx, "Repo again", &repo)
	if err != nil || same.ID != git.ID {
		t.Fatalf("same folder twice: %+v %v", same, err)
	}
	var detail *OnboardingDirectoryError
	missing := filepath.Join(repo, "missing")
	if _, err := service.CreateOnboardingWorkspace(ctx, "x", &missing); !errors.As(err, &detail) || detail.Reason != "missing" {
		t.Fatalf("missing folder reason: %v", err)
	}
	relative := "relative/path"
	if _, err := service.CreateOnboardingWorkspace(ctx, "x", &relative); !errors.As(err, &detail) || detail.Reason != "relative" {
		t.Fatalf("relative folder reason: %v", err)
	}
	view, err := service.Onboarding(ctx)
	if err != nil || len(view.Workspaces) != 2 {
		t.Fatalf("workspaces listed: %+v %v", view.Workspaces, err)
	}
}

func TestOnboardingProxySummaryOmitsCredentialsAndPath(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	if _, err := db.UpdateProxySettings(ctx, domain.ProxySettings{Mode: "external", HTTPSProxy: "http://user:secret@127.0.0.1:7897/path?token=abc", ManagedRefreshIntervalMins: 1440}); err != nil {
		t.Fatal(err)
	}
	view, err := service.Onboarding(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !view.Proxy.Enabled || view.Proxy.Mode != "external" || view.Proxy.Address != "http://127.0.0.1:7897" {
		t.Fatalf("proxy summary: %+v", view.Proxy)
	}
	data, _ := json.Marshal(view)
	for _, leaked := range []string{"secret", "token", "user:"} {
		if strings.Contains(string(data), leaked) {
			t.Fatalf("onboarding view leaked %q: %s", leaked, data)
		}
	}
}

func TestOnboardingPetActivationSeedsNameAndStartsIntroduction(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	model := addOnboardingProviderModel(t, db, "codex")
	view, err := service.Onboarding(ctx)
	if err != nil || view.Pet.Enabled || view.Pet.Activated {
		t.Fatalf("fresh pet state: %+v %v", view.Pet, err)
	}
	if _, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{ModelSource: "provider", ModelID: model.ID, Name: "Line\nbreak"}); err == nil {
		t.Fatal("a multi-line name must be refused")
	}
	// A model the settings reject must not leave its name behind, or the retry
	// below could not name the pet any more.
	if _, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{ModelSource: "provider", ModelID: "missing-model", Name: "Kiki"}); err == nil {
		t.Fatal("an unknown model must be refused")
	}
	if name := service.onboardingPetName(ctx); name != "" {
		t.Fatalf("a failed activation left the name %q", name)
	}
	pet, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{ModelSource: "provider", ModelID: model.ID, Name: "Mochi", Personality: "calm"})
	if err != nil {
		t.Fatal(err)
	}
	if !pet.Enabled || !pet.ModelConfigured || pet.Name != "Mochi" || pet.TaskID == "" {
		t.Fatalf("pet after activation: %+v", pet)
	}
	identity, err := os.ReadFile(filepath.Join(service.petWorkspaceRoot(ctx), petCoreIdentityPath))
	if err != nil || !strings.Contains(string(identity), "calm") {
		t.Fatalf("identity preference not seeded: %q %v", identity, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !pet.Activated && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		pet = service.onboardingPet(ctx)
	}
	if !pet.Activated {
		t.Fatalf("the self-introduction Turn never started: %+v", pet)
	}
	// A second activation keeps the pet's own identity.
	if _, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{ModelSource: "provider", ModelID: model.ID, Name: "Other"}); err != nil {
		t.Fatal(err)
	}
	if name := service.onboardingPetName(ctx); name != "Mochi" {
		t.Fatalf("an introduced pet was renamed to %q", name)
	}
}

// The default start submits the request as the first Turn, and that Turn runs
// with the verified read-only snapshot. A retry neither re-sends the request
// nor starts a second Turn.
func TestOnboardingTaskStartsOneReadOnlyFirstTurn(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	service.onboardingLookPathFn = func(name string) (string, error) { return "/opt/cli/" + name, nil }
	model := addOnboardingProviderModel(t, db, "dsh")
	root := t.TempDir()
	workspace, err := service.CreateOnboardingWorkspace(ctx, "Existing", &root)
	if err != nil {
		t.Fatal(err)
	}
	input := OnboardingTaskInput{WorkspaceID: workspace.ID, ModelID: model.ID, Title: "T", Request: "Summarize README.md"}
	task, err := service.CreateOnboardingTask(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		if _, err := service.CreateOnboardingTask(ctx, input); err != nil {
			t.Fatalf("retry %d: %v", attempt, err)
		}
	}
	assertOnboardingFirstTurn(t, db, task.ID, "Summarize README.md")
}

// An Agent config edit racing the start must wait until the first Turn has
// captured the read-only snapshot.
func TestOnboardingTaskStartLocksPermissionsUntilFirstTurn(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	service.onboardingLookPathFn = func(name string) (string, error) { return "/opt/cli/" + name, nil }
	model := addOnboardingProviderModel(t, db, "dsh")
	root := t.TempDir()
	workspace, err := service.CreateOnboardingWorkspace(ctx, "Existing", &root)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := service.CreateOnboardingTask(ctx, OnboardingTaskInput{WorkspaceID: workspace.ID, ModelID: model.ID, Title: "T", Request: "R", StartMode: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	widened := make(chan error, 1)
	var once sync.Once
	service.scheduleSnapshotHook = func() {
		once.Do(func() {
			go func() {
				_, err := service.UpdateAgentConfig(context.Background(), draft.ID, "main", UpdateAgentConfigInput{Filesystem: "workspace-write"})
				widened <- err
			}()
			// Give the edit every chance to land inside the window.
			select {
			case err := <-widened:
				widened <- err
			case <-time.After(time.Second):
			}
		})
	}
	if _, err := service.CreateOnboardingTask(ctx, OnboardingTaskInput{WorkspaceID: workspace.ID, ModelID: model.ID, Title: "T", Request: "R"}); err != nil {
		t.Fatal(err)
	}
	if err := <-widened; err != nil {
		t.Fatalf("the edit should apply after the start: %v", err)
	}
	assertOnboardingFirstTurn(t, db, draft.ID, "R")
	// The first Turn is read-only; widening afterwards is the owner's choice.
	// A retry returns the Task and starts nothing.
	if _, err := service.CreateOnboardingTask(ctx, OnboardingTaskInput{WorkspaceID: workspace.ID, ModelID: model.ID, Title: "T", Request: "R"}); err != nil {
		t.Fatalf("a retry after the first Turn must succeed, got %v", err)
	}
	if count, err := db.TaskTurnCount(ctx, draft.ID); err != nil || count != 1 {
		t.Fatalf("turn count after retry = %d %v", count, err)
	}
}

// After the read-only first Turn the owner may run ordinary Turns with wider
// permissions. Retrying the setup Task checks only the first Turn and leaves
// the later ones alone, whether they are still running or done, and whatever
// the Agent is configured with now.
func TestOnboardingRetryIgnoresLaterOwnerTurns(t *testing.T) {
	executor := newOnboardingGatedExecutor()
	service, db := newOnboardingTestServiceWithExecutor(t, executor)
	ctx := context.Background()
	service.onboardingLookPathFn = func(name string) (string, error) { return "/opt/cli/" + name, nil }
	model := addOnboardingProviderModel(t, db, "dsh")
	root := t.TempDir()
	workspace, err := service.CreateOnboardingWorkspace(ctx, "Existing", &root)
	if err != nil {
		t.Fatal(err)
	}
	input := OnboardingTaskInput{WorkspaceID: workspace.ID, ModelID: model.ID, Title: "T", Request: "Summarize README.md"}
	task, err := service.CreateOnboardingTask(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	turns, err := db.ListTurns(ctx, task.ID)
	if err != nil || len(turns) != 1 {
		t.Fatalf("first turns = %+v %v", turns, err)
	}
	if first := executor.awaitRunning(t, db, turns[0].ID); first.Status != domain.TurnRunning {
		t.Fatalf("first turn status = %s", first.Status)
	}
	executor.finish(t, service, db, turns[0].ID)
	if _, err := service.UpdateAgentConfig(ctx, task.ID, "main", UpdateAgentConfigInput{Filesystem: "workspace-write"}); err != nil {
		t.Fatal(err)
	}
	second, err := service.SubmitMessage(ctx, task.ID, "Now fix the typo")
	if err != nil {
		t.Fatal(err)
	}
	if second.ID == "" || second.ID == turns[0].ID {
		t.Fatalf("second turn = %+v", second)
	}
	retry := func(label string) {
		t.Helper()
		before, err := db.Turn(ctx, second.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.CreateOnboardingTask(ctx, input); err != nil {
			t.Fatalf("%s: retry failed: %v", label, err)
		}
		after, err := db.Turn(ctx, second.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.Status != before.Status {
			t.Fatalf("%s: the owner's second turn went from %s to %s", label, before.Status, after.Status)
		}
		if count, err := db.TaskTurnCount(ctx, task.ID); err != nil || count != 2 {
			t.Fatalf("%s: turn count = %d %v", label, count, err)
		}
		// The guide's GET uses the same rule: it still shows the Task.
		view, err := service.Onboarding(ctx)
		if err != nil || view.TaskID != task.ID || view.TaskError != "" {
			t.Fatalf("%s: GET task_id=%q task_error=%q %v", label, view.TaskID, view.TaskError, err)
		}
	}
	if running := executor.awaitRunning(t, db, second.ID); running.Status != domain.TurnRunning {
		t.Fatalf("second turn status = %s", running.Status)
	}
	retry("second turn running, agent widened")
	executor.finish(t, service, db, second.ID)
	retry("second turn done, agent widened")
	if _, err := service.UpdateAgentConfig(ctx, task.ID, "main", UpdateAgentConfigInput{Filesystem: "read-only"}); err != nil {
		t.Fatal(err)
	}
	retry("second turn done, agent read-only again")
	messages, err := db.ListMessages(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	for _, message := range messages {
		if message.Role == "user" && message.Content == "Summarize README.md" {
			sent++
		}
	}
	if sent != 1 {
		t.Fatalf("the setup request was queued %d times", sent)
	}
}

func assertOnboardingFirstTurn(t *testing.T, db *store.Store, taskID, request string) {
	t.Helper()
	ctx := context.Background()
	turns, err := db.ListTurns(ctx, taskID)
	if err != nil || len(turns) != 1 {
		t.Fatalf("first turns = %+v %v", turns, err)
	}
	snapshot, err := db.RuntimeSnapshot(ctx, turns[0].RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	var permissions map[string]string
	_ = json.Unmarshal([]byte(snapshot.PermissionsJSON), &permissions)
	if permissions["filesystem"] != "read-only" || permissions["approval"] != "never" {
		t.Fatalf("first turn snapshot is not read-only: %+v", permissions)
	}
	messages, err := db.ListMessages(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	for _, message := range messages {
		if message.Role == "user" {
			sent++
			if message.Content != request {
				t.Fatalf("first message = %q", message.Content)
			}
		}
	}
	if sent != 1 {
		t.Fatalf("the request was queued %d times", sent)
	}
}

// A failed activation rolls the seeded identity back only while it still holds
// what the activation wrote; a workbench save in between must survive, even
// when the save races the rollback.
func TestOnboardingPetIdentityRollbackKeepsNewerEdits(t *testing.T) {
	service, _ := newOnboardingTestService(t)
	ctx := context.Background()
	if _, err := service.ensurePetWorkspace(ctx); err != nil {
		t.Fatal(err)
	}
	if err := service.ensurePetWorkspaceFiles(ctx); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(service.petWorkspaceRoot(ctx), filepath.FromSlash(petCoreIdentityPath))
	read := func() string {
		t.Helper()
		content, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}
	template := read()

	restore, err := service.seedOnboardingPetIdentity(ctx, "Mochi", "")
	if err != nil || restore == nil || !strings.Contains(read(), "Mochi") {
		t.Fatalf("seed: %v %q", err, read())
	}
	restore()
	if read() != template {
		t.Fatalf("an untouched seed was not rolled back: %q", read())
	}

	// A save that lands before the rollback wins.
	restore, err = service.seedOnboardingPetIdentity(ctx, "Mochi", "")
	if err != nil || restore == nil {
		t.Fatalf("seed: %v", err)
	}
	if err := service.PetSaveWorkbenchDocument(ctx, "core", "identity.md", "# 身份\n\n- 名字：Owner edit\n"); err != nil {
		t.Fatal(err)
	}
	restore()
	if got := read(); got != "# 身份\n\n- 名字：Owner edit\n" {
		t.Fatalf("the rollback overwrote a newer edit: %q", got)
	}
	if err := service.PetSaveWorkbenchDocument(ctx, "core", "identity.md", template); err != nil {
		t.Fatal(err)
	}

	for attempt := 0; attempt < 20; attempt++ {
		restore, err := service.seedOnboardingPetIdentity(ctx, "Mochi", "")
		if err != nil || restore == nil {
			t.Fatalf("seed %d: %v", attempt, err)
		}
		edited := fmt.Sprintf("# 身份\n\n- 名字：Owner edit %d\n", attempt)
		var wait sync.WaitGroup
		wait.Add(2)
		go func() { defer wait.Done(); restore() }()
		go func() {
			defer wait.Done()
			if err := service.PetSaveWorkbenchDocument(ctx, "core", "identity.md", edited); err != nil {
				t.Error(err)
			}
		}()
		wait.Wait()
		if got := read(); got != edited {
			t.Fatalf("attempt %d: the owner's edit was overwritten: %q", attempt, got)
		}
		// Back to the template for the next round.
		if err := service.PetSaveWorkbenchDocument(ctx, "core", "identity.md", template); err != nil {
			t.Fatal(err)
		}
	}
}

// Two overlapping activations: A seeds its name and then fails; B succeeds in
// between. A's rollback must not wipe B's identity, so the flows run one at a
// time and B seeds its own name after A has rolled back.
func TestOnboardingPetActivationsDoNotRollBackEachOther(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	model := addOnboardingProviderModel(t, db, "codex")
	done := make(chan error, 1)
	var once sync.Once
	service.onboardingPetSeededHook = func() {
		once.Do(func() {
			// A has seeded "Kiki" and is about to fail; B starts now.
			go func() {
				_, err := service.ActivateOnboardingPet(context.Background(), OnboardingPetInput{ModelSource: "provider", ModelID: model.ID, Name: "Mochi", Personality: "calm"})
				done <- err
			}()
			select {
			case err := <-done:
				done <- err
			case <-time.After(time.Second):
			}
		})
	}
	if _, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{ModelSource: "provider", ModelID: "missing-model", Name: "Kiki"}); err == nil {
		t.Fatal("activation A with an unknown model must fail")
	}
	if err := <-done; err != nil {
		t.Fatalf("activation B: %v", err)
	}
	identity, err := os.ReadFile(filepath.Join(service.petWorkspaceRoot(ctx), petCoreIdentityPath))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(identity), "Mochi") || !strings.Contains(string(identity), "calm") || strings.Contains(string(identity), "Kiki") {
		t.Fatalf("identity after overlapping activations: %q", identity)
	}
	if name := service.onboardingPetName(ctx); name != "Mochi" {
		t.Fatalf("pet name = %q", name)
	}
}

// Before any Turn exists the Task's own configuration is what counts: a draft
// whose Main was widened is not the setup Task any more, and GET and POST
// agree on that.
func TestOnboardingWidenedDraftIsRefusedByGetAndPost(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	service.onboardingLookPathFn = func(name string) (string, error) { return "/opt/cli/" + name, nil }
	model := addOnboardingProviderModel(t, db, "dsh")
	root := t.TempDir()
	workspace, err := service.CreateOnboardingWorkspace(ctx, "Existing", &root)
	if err != nil {
		t.Fatal(err)
	}
	input := OnboardingTaskInput{WorkspaceID: workspace.ID, ModelID: model.ID, Title: "T", Request: "R", StartMode: "manual"}
	draft, err := service.CreateOnboardingTask(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if view, err := service.Onboarding(ctx); err != nil || view.TaskID != draft.ID || view.TaskError != "" {
		t.Fatalf("read-only draft: task_id=%q task_error=%q %v", view.TaskID, view.TaskError, err)
	}
	if _, err := service.UpdateAgentConfig(ctx, draft.ID, "main", UpdateAgentConfigInput{Filesystem: "workspace-write"}); err != nil {
		t.Fatal(err)
	}
	if view, err := service.Onboarding(ctx); err != nil || view.TaskID != "" || view.TaskError != ErrOnboardingPermissions.Error() {
		t.Fatalf("widened draft: task_id=%q task_error=%q %v", view.TaskID, view.TaskError, err)
	}
	input.StartMode = ""
	if _, err := service.CreateOnboardingTask(ctx, input); !errors.Is(err, ErrOnboardingPermissions) {
		t.Fatalf("starting a widened draft must be refused, got %v", err)
	}
	if count, err := db.TaskTurnCount(ctx, draft.ID); err != nil || count != 0 {
		t.Fatalf("turns after refusal = %d %v", count, err)
	}
}
