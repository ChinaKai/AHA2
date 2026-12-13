package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

func onboardingDetectedHost(t *testing.T, service *Service, capabilities map[string]any) {
	t.Helper()
	ctx := context.Background()
	workspace, err := service.ensurePetWorkspace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	workspace.Capabilities = capabilities
	workspace.LastDetectedAt = time.Now().UTC()
	if err := service.store.UpdateWorkspaceDetection(ctx, workspace); err != nil {
		t.Fatal(err)
	}
}

func onboardingReadyCapabilities() map[string]any {
	return map[string]any{
		"claude": map[string]any{"status": "ready", "auth_status": "logged_in"},
		"codex":  map[string]any{"status": "ready", "auth_status": "logged_in"},
		"agy":    map[string]any{"status": "ready", "auth_status": "logged_in", "model_ids": []string{"default"}, "current_model_id": "default"},
	}
}

// Every source the guide marks as usable by the pet must pass the real pet
// settings and runtime validation; a Codex host login is ready for tasks but
// is not offered to the pet.
func TestOnboardingPetSupportedSourcesActivateThePet(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	service.onboardingLookPathFn = func(name string) (string, error) { return "/opt/cli/" + name, nil }
	onboardingDetectedHost(t, service, onboardingReadyCapabilities())
	now := time.Now().UTC()
	if err := db.UpsertCodexAccount(ctx, domain.CodexAccount{
		ID: "codex-managed", Label: "Managed", Status: "ready", CredentialRef: "codex/managed", CredentialConfigured: true,
		AvailableModels: []domain.CodexModelOption{{WireModel: "gpt-managed", DisplayName: "GPT Managed"}}, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	for _, backendID := range []string{"codex", "claude", "dsh"} {
		addOnboardingProviderModel(t, db, backendID)
	}
	view, err := service.Onboarding(ctx)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, item := range view.Backends {
		for _, source := range item.Sources {
			// A wake only applies its selection to a sleeping pet; each
			// source is checked on its own.
			switchOnboardingPetOff(t, service)
			if source.Key == "workspace:codex" {
				if !source.Ready || source.PetSupported || source.PetReason != "pet_needs_codex_account" {
					t.Fatalf("Codex host login: %+v", source)
				}
				if _, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{ModelSource: source.ModelSource, WireModel: source.WireModel}); err == nil {
					t.Fatal("the pet runtime accepted a Codex host login; pet_supported is out of date")
				}
				continue
			}
			if !source.PetSupported {
				continue
			}
			checked++
			_, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{
				ModelSource: source.ModelSource, ModelID: source.ModelID, WireModel: source.WireModel,
				CodexAccountID: source.CodexAccountID, ClaudeAccountID: source.ClaudeAccountID, AgyAccountID: source.AgyAccountID,
			})
			if err != nil {
				t.Fatalf("pet-supported source %s was refused: %v", source.Key, err)
			}
		}
	}
	// claude and agy host logins, the managed Codex account and three Provider models.
	if checked != 6 {
		t.Fatalf("checked %d pet-supported sources", checked)
	}
	if view.RecommendedPet == nil || !view.RecommendedPet.PetSupported || view.RecommendedPet.Key != "workspace:claude" {
		t.Fatalf("recommended pet source: %+v", view.RecommendedPet)
	}
}

// Step 3 accepts a Codex host login for an ordinary task: the new starter
// folder is detected on demand and the first Turn starts.
func TestOnboardingTaskAcceptsCodexHostLogin(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	service.onboardingLookPathFn = func(name string) (string, error) { return "/opt/cli/" + name, nil }
	service.SetWorkspaceDetector(func(_ context.Context, item domain.Workspace) (domain.Workspace, error) {
		item.LastDetectedAt = time.Now().UTC()
		item.Capabilities = onboardingReadyCapabilities()
		return item, nil
	})
	workspace, err := service.CreateOnboardingWorkspace(ctx, "Starter", nil)
	if err != nil {
		t.Fatal(err)
	}
	task, err := service.CreateOnboardingTask(ctx, OnboardingTaskInput{
		WorkspaceID: workspace.ID, ModelSource: domain.ModelSourceOfficial, AccountMode: domain.AccountModeWorkspace,
		WireModel: domain.CodexDefaultWireModel, Title: "T", Request: "R",
	})
	if err != nil {
		t.Fatal(err)
	}
	assertOnboardingFirstTurn(t, db, task.ID, "R")
}

// A WSL/SSH workspace runs the CLI on its own host: a CLI missing on the AHA
// host must not block a source the remote probe reports.
func TestOnboardingRemoteWorkspaceUsesItsOwnProbe(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	service.onboardingLookPathFn = func(string) (string, error) { return "", errors.New("missing") }
	model := addOnboardingProviderModel(t, db, "codex")
	now := time.Now().UTC()
	project := domain.Project{ID: "project-remote", Name: "Remote", ProjectType: "git", DefaultWorkspaceID: "workspace-remote", KnowledgePolicy: "inherit", CreatedAt: now, UpdatedAt: now}
	remote := domain.Workspace{
		ID: "workspace-remote", ProjectID: project.ID, Name: "Remote", RootPath: "/home/owner/project",
		Locality: "remote", Transport: "ssh", SSHHost: "example.invalid", SSHUser: "owner", SSHPort: 22, Health: "ready",
		Capabilities:   map[string]any{"codex": map[string]any{"status": "ready", "auth_status": "logged_in"}},
		LastDetectedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := db.CreateProjectWithWorkspace(ctx, project, remote); err != nil {
		t.Fatal(err)
	}
	view, err := service.Onboarding(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if codex := onboardingBackend(view, "codex"); codex.CLIInstalled || codex.Ready {
		t.Fatalf("the AHA host has no codex: %+v", codex)
	}
	keys := strings.Join(view.WorkspaceSources[remote.ID], ",")
	if !strings.Contains(keys, "provider:"+model.ID) || !strings.Contains(keys, "workspace:codex") || strings.Contains(keys, "claude") {
		t.Fatalf("remote workspace sources = %q", keys)
	}
	if !view.WorkspaceGit[remote.ID] {
		t.Fatalf("remote git flag: %+v", view.WorkspaceGit)
	}
	task, err := service.CreateOnboardingTask(ctx, OnboardingTaskInput{WorkspaceID: remote.ID, ModelID: model.ID, Title: "T", Request: "R"})
	if err != nil {
		t.Fatal(err)
	}
	if task.WorkspaceID != remote.ID || task.Status == domain.TaskDraft {
		t.Fatalf("remote task: %+v", task)
	}
}

// The starter folder is a committed Git repository that passes agy's real
// read-only pre-Turn check; a plain folder is refused for agy before any Task
// exists.
func TestOnboardingAgyNeedsGitAndStarterProvidesIt(t *testing.T) {
	if _, err := workspacepkg.LookPathLive("git"); err != nil {
		t.Skip("git is not installed")
	}
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	service.onboardingLookPathFn = func(name string) (string, error) {
		if name == "git" {
			return workspacepkg.LookPathLive("git")
		}
		return "/opt/cli/" + name, nil
	}
	service.SetWorkspaceDetector(func(_ context.Context, item domain.Workspace) (domain.Workspace, error) {
		item.LastDetectedAt = time.Now().UTC()
		item.Capabilities = onboardingReadyCapabilities()
		return item, nil
	})
	// Global Git settings must not matter: point HOME at an empty folder.
	t.Setenv("HOME", t.TempDir())
	starter, err := service.CreateOnboardingWorkspace(ctx, "Starter", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.CheckAgyReadOnlyWorkspace(ctx, workspacepkg.LocalRunner{}, starter.RootPath); err != nil {
		t.Fatalf("the starter folder fails agy's read-only check: %v", err)
	}
	if project, err := db.Project(ctx, starter.ProjectID); err != nil || project.ProjectType != "git" {
		t.Fatalf("starter project type: %+v %v", project, err)
	}
	view, err := service.Onboarding(ctx)
	if err != nil || !view.StarterGit || !view.WorkspaceGit[starter.ID] {
		t.Fatalf("git flags: starter=%v workspaces=%v %v", view.StarterGit, view.WorkspaceGit, err)
	}

	plain := t.TempDir()
	if err := os.WriteFile(filepath.Join(plain, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	folder, err := service.CreateOnboardingWorkspace(ctx, "Plain", &plain)
	if err != nil {
		t.Fatal(err)
	}
	input := OnboardingTaskInput{WorkspaceID: folder.ID, ModelSource: domain.ModelSourceAgyNative, WireModel: "default", Title: "T", Request: "R"}
	if _, err := service.CreateOnboardingTask(ctx, input); !errors.Is(err, ErrOnboardingAgyGit) {
		t.Fatalf("agy in a plain folder must be refused, got %v", err)
	}
	if task, err := db.OnboardingTask(ctx); err != nil || task.ID != "" {
		t.Fatalf("a refused agy task was created: %+v %v", task, err)
	}
	input.WorkspaceID = starter.ID
	task, err := service.CreateOnboardingTask(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	assertOnboardingFirstTurn(t, db, task.ID, "R")
}

// An inherited GIT_DIR / GIT_WORK_TREE (AHA started from a Git hook or a
// wrapper) must not redirect the starter commit into another repository.
func TestOnboardingStarterGitIgnoresInheritedGitEnvironment(t *testing.T) {
	gitPath, err := workspacepkg.LookPathLive("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	runGit := func(dir string, args ...string) string {
		t.Helper()
		command := exec.Command(gitPath, append([]string{"-c", "user.name=T", "-c", "user.email=t@local", "-c", "commit.gpgsign=false"}, args...)...)
		command.Dir = dir
		command.Env = append(onboardingEnvWithoutGit(os.Environ()), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	outside := t.TempDir()
	runGit(outside, "init", "--quiet")
	if err := os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("outside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(outside, "add", "keep.txt")
	runGit(outside, "commit", "--quiet", "-m", "outside")
	before := runGit(outside, "rev-parse", "HEAD")

	service, db := newOnboardingTestService(t)
	service.onboardingLookPathFn = func(name string) (string, error) {
		if name == "git" {
			return gitPath, nil
		}
		return "/opt/cli/" + name, nil
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_DIR", filepath.Join(outside, ".git"))
	t.Setenv("GIT_WORK_TREE", outside)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(outside, ".git", "index"))
	starter, err := service.CreateOnboardingWorkspace(context.Background(), "Starter", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !onboardingIsGitRoot(starter.RootPath) {
		t.Fatal("the starter folder has no .git of its own")
	}
	if got := runGit(starter.RootPath, "log", "--format=%s"); got != "AHA2 starter workspace" {
		t.Fatalf("starter history = %q", got)
	}
	if got := runGit(starter.RootPath, "ls-files"); got != "README.md\nnotes/ideas.md" {
		t.Fatalf("starter files = %q", got)
	}
	if after := runGit(outside, "rev-parse", "HEAD"); after != before {
		t.Fatalf("the outside repository moved from %s to %s", before, after)
	}
	if got := runGit(outside, "ls-files"); got != "keep.txt" {
		t.Fatalf("the outside index changed: %q", got)
	}
	if project, err := db.Project(context.Background(), starter.ProjectID); err != nil || project.ProjectType != "git" {
		t.Fatalf("starter project type: %+v %v", project, err)
	}
}

// Agy sources are offered to the pet only while the pet workspace's agy probe
// lists the model, the same check activation runs (checkPetAgyModel); a failed
// probe must not make the guide recommend a source the POST then refuses.
func TestOnboardingAgyPetSupportFollowsPetWorkspaceProbe(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	service.onboardingLookPathFn = func(name string) (string, error) { return "/opt/cli/" + name, nil }
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := secretStore.PutAgyCredential("agy-account/agy-managed/token", agyTurnToken); err != nil {
		t.Fatal(err)
	}
	service.SetAgyAccountManager(agyaccount.New(db, secretStore, nil))
	now := time.Now().UTC()
	if err := db.InsertAgyAccount(ctx, domain.AgyAccount{
		ID: "agy-managed", Label: "Managed agy", Email: "agy@example.test", Status: domain.AgyAccountActive,
		CredentialRef: "agy-account/agy-managed/token", CredentialConfigured: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	agySources := func() map[string]OnboardingSource {
		t.Helper()
		view, err := service.Onboarding(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if view.RecommendedPet != nil && view.RecommendedPet.Backend == "agy" && !view.RecommendedPet.PetSupported {
			t.Fatalf("recommended an unsupported pet source: %+v", view.RecommendedPet)
		}
		found := map[string]OnboardingSource{}
		for _, item := range view.Backends {
			for _, source := range item.Sources {
				if source.Backend == "agy" {
					found[source.Key] = source
				}
			}
		}
		if _, ok := found["agy_account:agy-managed"]; !ok {
			t.Fatalf("agy sources = %+v", found)
		}
		return found
	}
	// Marked configured but its credential is gone: activation would refuse
	// it (agyAccountAvailable), so the guide does not offer it at all.
	if err := db.InsertAgyAccount(ctx, domain.AgyAccount{
		ID: "agy-broken", Label: "Broken agy", Email: "broken@example.test", Status: domain.AgyAccountActive,
		CredentialRef: "agy-account/agy-broken/token", CredentialConfigured: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	activate := func() error {
		_, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{ModelSource: domain.ModelSourceAgyNative, WireModel: "default", AgyAccountID: "agy-managed"})
		return err
	}

	// The probe failed: the host login is ready for tasks, but neither agy
	// source is offered to the pet, and activation agrees.
	failed := onboardingReadyCapabilities()
	failed["agy"] = map[string]any{"status": "error", "auth_status": "logged_in", "error": "model list timed out"}
	// Activation re-detects a probe that is not ready; the host still fails.
	detected := failed
	service.SetWorkspaceDetector(func(_ context.Context, item domain.Workspace) (domain.Workspace, error) {
		item.LastDetectedAt, item.Capabilities = time.Now().UTC(), detected
		return item, nil
	})
	onboardingDetectedHost(t, service, failed)
	sources := agySources()
	if managed := sources["agy_account:agy-managed"]; !managed.Ready || managed.PetSupported || managed.PetReason != "pet_agy_model_unavailable" {
		t.Fatalf("managed agy with a failed probe: %+v", managed)
	}
	if host := sources["workspace:agy"]; host.PetSupported {
		t.Fatalf("host agy with a failed probe: %+v", host)
	}
	if err := activate(); err == nil {
		t.Fatal("activation accepted agy although the probe failed")
	}

	// The probe is ready and lists the model: both are offered and activate.
	detected = onboardingReadyCapabilities()
	onboardingDetectedHost(t, service, detected)
	sources = agySources()
	if broken := sources["agy_account:agy-broken"]; broken.Ready || broken.PetSupported || broken.Reason != "account_unavailable" {
		t.Fatalf("agy account without a credential: %+v", broken)
	}
	delete(sources, "agy_account:agy-broken")
	for key, source := range sources {
		if !source.PetSupported || source.PetReason != "" {
			t.Fatalf("%s with a ready probe: %+v", key, source)
		}
	}
	if err := activate(); err != nil {
		t.Fatalf("a pet-supported agy account was refused: %v", err)
	}
}

// The guide now sends the owner to the Tasks page for the first Task, so the
// view must name a first Task created there too, not only the template Task.
// Pet Tasks do not count.
func TestOnboardingFirstTaskIncludesTasksPageTasks(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	if err := service.EnsurePetProject(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-user", Name: "Mine", ProjectType: "folder", DefaultWorkspaceID: "workspace-user", KnowledgePolicy: "inherit", CreatedAt: now, UpdatedAt: now}
	folder := domain.Workspace{ID: "workspace-user", ProjectID: project.ID, Name: "Mine", RootPath: t.TempDir(), Locality: "local", Transport: "native", Health: "ready", CreatedAt: now, UpdatedAt: now}
	if err := db.CreateProjectWithWorkspace(ctx, project, folder); err != nil {
		t.Fatal(err)
	}
	view, err := service.Onboarding(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if view.FirstTaskID != "" || view.TaskID != "" {
		t.Fatalf("no owner Task yet: first=%q template=%q", view.FirstTaskID, view.TaskID)
	}
	model := addOnboardingProviderModel(t, db, "codex")
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: folder.ID, Title: "Read the README", Request: "Summarize README.md",
		Isolation: "inplace", Backend: "codex", ModelSource: domain.ModelSourceProvider, ModelID: model.ID,
		Filesystem: "read-only", Approval: "never", StartMode: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}
	if view, err = service.Onboarding(ctx); err != nil {
		t.Fatal(err)
	}
	if view.FirstTaskID != task.ID || view.FirstTaskTitle != task.Title || view.FirstTaskStatus != string(domain.TaskDraft) || view.FirstTaskWorkspaceID != task.WorkspaceID || view.TaskID != "" {
		t.Fatalf("first task = %q %q %q, template %q", view.FirstTaskID, view.FirstTaskTitle, view.FirstTaskStatus, view.TaskID)
	}
}
