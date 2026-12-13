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
	raw, err := sql.Open("sqlite", path)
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
