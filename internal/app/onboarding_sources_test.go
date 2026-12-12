package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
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
