package app

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// The guide's third step sends an owner with a project but no workspace
// straight to "add a workspace", so it needs the owner's own projects. The pet,
// system, channel and knowledge projects never count, and the pet workspace
// never makes the guide ready (task-1106).
func TestOnboardingListsOwnProjectsWithoutPetOrSystemOnes(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	// The pet's own project and workspace exist from the start.
	if _, err := service.ensurePetWorkspace(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for index, project := range []domain.Project{
		{ID: "project_empty", Name: "Empty", ProjectType: "folder"},
		{ID: "project_ready", Name: "Ready", ProjectType: "git"},
		{ID: "project_system", Name: "System", ProjectType: "system"},
		{ID: "project_knowledge", Name: "Notes", ProjectType: "knowledge"},
	} {
		project.KnowledgePolicy = "enabled"
		project.CreatedAt = now.Add(time.Duration(index) * time.Minute)
		project.UpdatedAt = project.CreatedAt
		if err := db.CreateProject(ctx, project); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	for _, workspace := range []domain.Workspace{
		{ID: "workspace_ready", ProjectID: "project_ready", Name: "Repo", RootPath: root},
		{ID: "workspace_system", ProjectID: "project_system", Name: "Sys", RootPath: root},
	} {
		workspace.Locality, workspace.Transport, workspace.Health = "local", "native", "ready"
		workspace.CreatedAt, workspace.UpdatedAt = now, now
		if err := db.CreateWorkspace(ctx, workspace); err != nil {
			t.Fatal(err)
		}
	}
	view, err := service.Onboarding(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	counts := map[string]int{}
	for _, project := range view.Projects {
		names = append(names, project.Name)
		counts[project.ID] = project.WorkspaceCount
	}
	if strings.Join(names, ",") != "Ready,Empty" {
		t.Fatalf("own projects, newest first: %v", names)
	}
	if counts["project_empty"] != 0 || counts["project_ready"] != 1 {
		t.Fatalf("workspace counts: %v", counts)
	}
	if len(view.Workspaces) != 1 || view.Workspaces[0].ID != "workspace_ready" {
		t.Fatalf("only the owner's workspace may make the guide ready: %+v", view.Workspaces)
	}
}

// The pet settings page shows the pet's first self-introduction as it really
// came back: pending while the first Turn runs, then that Turn's own reply.
// GET /api/v1/onboarding/pet reads the same thing without the CLI probes.
func TestOnboardingPetReportsItsFirstIntroduction(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	db, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(db, nil, onboardingNamedExecutor{})
	t.Cleanup(func() { _ = service.Shutdown(ctx); _ = db.Close() })
	model := addOnboardingProviderModel(t, db, "codex")
	if pet := service.OnboardingPetStatus(ctx); pet.IntroStatus != "" || pet.Intro != "" || pet.IntroTurnID != "" {
		t.Fatalf("a pet that never woke has no introduction: %+v", pet)
	}
	if _, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{ModelSource: "provider", ModelID: model.ID}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	pet := service.OnboardingPetStatus(ctx)
	for pet.IntroStatus != "done" && pet.IntroStatus != "failed" && time.Now().Before(deadline) {
		if pet.IntroStatus != "" && pet.IntroStatus != "pending" {
			t.Fatalf("unexpected intro status: %+v", pet)
		}
		time.Sleep(50 * time.Millisecond)
		pet = service.OnboardingPetStatus(ctx)
	}
	if pet.IntroStatus != "done" {
		t.Fatalf("the introduction never finished: %+v", pet)
	}
	first, err := db.FirstMainTurn(ctx, pet.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if pet.IntroTurnID != first.ID || pet.Intro != strings.TrimSpace(first.Result) || pet.Intro == "" {
		t.Fatalf("intro must be the first Turn's own reply: %+v first=%s %q", pet, first.ID, first.Result)
	}
	// A later reply never replaces the first introduction.
	if _, err := service.SubmitMessage(ctx, pet.TaskID, "hello again"); err != nil {
		t.Fatal(err)
	}
	waitUntil := time.Now().Add(15 * time.Second)
	for time.Now().Before(waitUntil) {
		turns, _ := db.TaskTurnCount(ctx, pet.TaskID)
		if turns >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if again := service.OnboardingPetStatus(ctx); again.IntroTurnID != first.ID || again.Intro != pet.Intro {
		t.Fatalf("a later Turn replaced the introduction: %+v", again)
	}
	// A failed first Turn is reported as failed, with its error line.
	// The service can still be writing in the background; wait for its lock
	// instead of failing at once with SQLITE_BUSY.
	raw, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.ExecContext(ctx, `UPDATE turns SET status='failed', result='', error=? WHERE id=?`, "backend exited: 401\nmore", first.ID); err != nil {
		t.Fatal(err)
	}
	if failed := service.OnboardingPetStatus(ctx); failed.IntroStatus != "failed" || failed.IntroError != "backend exited: 401" || failed.Intro != "" {
		t.Fatalf("failed introduction: %+v", failed)
	}
}

// A WSL/SSH workspace counts for the first task only once its own detection
// reached the host and found the CLI ready. Saved but never detected (health
// unknown, no probe) is "unprobed", and a detection that failed or found no
// ready CLI is "failed": the guide sends the owner to detect or fix it
// instead of treating it as usable (task-1106 review M4).
func TestOnboardingRemoteWorkspaceNeedsItsProbe(t *testing.T) {
	service, db := newOnboardingTestService(t)
	ctx := context.Background()
	service.onboardingLookPathFn = func(name string) (string, error) { return "/opt/cli/" + name, nil }
	model := addOnboardingProviderModel(t, db, "codex")
	now := time.Now().UTC()
	project := domain.Project{ID: "project-remote", Name: "Remote", ProjectType: "git", KnowledgePolicy: "inherit", CreatedAt: now, UpdatedAt: now}
	if err := db.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	remote := func(id, health string, capabilities map[string]any) domain.Workspace {
		workspace := domain.Workspace{ID: id, ProjectID: project.ID, Name: id, RootPath: "/home/owner/" + id,
			Locality: "remote", Transport: "ssh", SSHHost: "example.invalid", SSHUser: "owner", SSHPort: 22,
			Health: health, Capabilities: capabilities, CreatedAt: now, UpdatedAt: now}
		if err := db.CreateWorkspace(ctx, workspace); err != nil {
			t.Fatal(err)
		}
		return workspace
	}
	// Exactly what POST /api/v1/workspaces stores before any detection.
	unprobed := remote("ws-unprobed", "unknown", nil)
	// The last detection failed; the probe it left from before says nothing.
	failed := remote("ws-failed", "error", map[string]any{"codex": map[string]any{"status": "ready", "auth_status": "logged_in"}})
	missing := remote("ws-no-cli", "ready", map[string]any{"codex": map[string]any{"status": "not_installed"}})
	// A probe that never ran for codex is not a yes either.
	silent := remote("ws-silent", "ready", map[string]any{"claude": map[string]any{"status": "ready"}})
	view, err := service.Onboarding(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, workspace := range []domain.Workspace{unprobed, failed, missing, silent} {
		if keys := view.WorkspaceSources[workspace.ID]; len(keys) != 0 {
			t.Fatalf("%s is not confirmed yet but offers %v", workspace.ID, keys)
		}
	}
	want := map[string]string{unprobed.ID: "unprobed", failed.ID: "failed", missing.ID: "failed", silent.ID: "failed"}
	for id, check := range want {
		if view.WorkspaceChecks[id] != check {
			t.Fatalf("checks = %v, want %s=%s", view.WorkspaceChecks, id, check)
		}
	}
	// The owner detects it: the probe now says codex is ready there.
	unprobed.Health, unprobed.LastDetectedAt = "degraded", now
	unprobed.Capabilities = map[string]any{"codex": map[string]any{"status": "ready", "auth_status": "logged_in"}}
	if err := db.UpdateWorkspaceDetection(ctx, unprobed); err != nil {
		t.Fatal(err)
	}
	if view, err = service.Onboarding(ctx); err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(view.WorkspaceSources[unprobed.ID], ","); !strings.Contains(keys, "provider:"+model.ID) {
		t.Fatalf("detected workspace sources = %q", keys)
	}
	if _, listed := view.WorkspaceChecks[unprobed.ID]; listed {
		t.Fatalf("a usable workspace still has a check: %v", view.WorkspaceChecks)
	}
}
