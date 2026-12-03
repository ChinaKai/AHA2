package app

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

func TestPetRuntimeWorkspaceColdStartAndSwitch(t *testing.T) {
	f := newPetTaskFixtureWithEnabled(t, &stubExecutor{}, false)
	view, err := f.service.OwnerAssistant(f.ctx)
	if err != nil || view.Assistant.PetEnabled || view.PetWorkspaceID != petWorkspaceID {
		t.Fatalf("cold pet settings: %#v, %v", view.Assistant, err)
	}
	local, err := f.database.Workspace(f.ctx, petWorkspaceID)
	if err != nil || local.ProjectID != petProjectID || local.Transport != "native" {
		t.Fatalf("cold pet workspace: %#v, %v", local, err)
	}
	if _, err := f.database.Task(f.ctx, petTaskID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cold settings created a Task: %v", err)
	}
	local.Capabilities = map[string]any{"codex": map[string]any{"status": "not_installed"}}
	if err := f.database.UpdateWorkspaceDetection(f.ctx, local); err != nil {
		t.Fatal(err)
	}
	remote := domain.Workspace{ID: "remote-pet", ProjectID: petProjectID, Name: "Remote",
		Locality: "remote", Transport: "ssh", RootPath: "/pet", AgentAPIMode: "manual", AgentAPIURL: "https://aha.example.test",
		CreatedAt: f.createdAt, UpdatedAt: f.createdAt,
		Capabilities: map[string]any{
			"codex":  map[string]any{"status": "ready"},
			"claude": map[string]any{"status": "ready", "auth_status": "logged_in"},
			"agy":    map[string]any{"status": "ready", "model_ids": []string{"remote-model"}},
		}}
	if err := f.database.CreateWorkspace(f.ctx, remote); err != nil {
		t.Fatal(err)
	}
	// Use a draft directly so the test can exercise the switch without
	// starting an actual backend on the SSH host.
	task, err := f.service.CreateTask(f.ctx, CreateTaskInput{ID: petTaskID, ProjectID: petProjectID, WorkspaceID: local.ID,
		Title: "Pet", Request: "Pet draft", ModelID: f.model.ID, Isolation: "inplace", AllowSystemProject: true, StartMode: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpsertBackendSession(f.ctx, domain.BackendSession{ID: "local-session", TaskID: task.ID,
		AgentID: "main", WorkspaceID: local.ID, Backend: "codex", ModelID: f.model.ID,
		ProviderSession: "local-cli", Status: "active", CreatedAt: f.createdAt, LastUsedAt: f.createdAt}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AddConversationItem(f.ctx, domain.ConversationItem{
		ID: "pet-history", TaskID: task.ID, AgentID: "main", StreamAgentID: "main", Category: "chat",
		Kind: "message", Summary: "keep the original chat", CreatedAt: f.createdAt,
	}); err != nil {
		t.Fatal(err)
	}
	input := PetSettingsInput{WorkspaceID: remote.ID, Actions: []string{"walk"}, BrainModelID: f.model.ID}
	view, err = f.service.UpdateOwnerPetSettings(f.ctx, input)
	if err != nil || view.PetWorkspaceID != remote.ID || !view.PetModelAvailable || view.Assistant.PetEnabled {
		t.Fatalf("switched pet settings: %#v, %v", view, err)
	}
	got := f.petTask(t)
	snapshot, err := f.database.RuntimeSnapshot(f.ctx, got.RuntimeConfigSnapshotID)
	if err != nil || got.WorkspaceID != remote.ID || snapshot.WorkspaceID != remote.ID || got.TaskWorkspacePath != "" {
		t.Fatalf("switched Task=%#v snapshot=%#v err=%v", got, snapshot, err)
	}
	sessions, err := f.database.ListBackendSessionsForTask(f.ctx, task.ID)
	if err != nil || len(sessions) != 1 || sessions[0].Status != "reset" {
		t.Fatalf("backend sessions: %#v, %v", sessions, err)
	}
	chat, err := f.database.ConversationPageForAgent(f.ctx, task.ID, "main", 0, 0, 10, []string{"chat"})
	if err != nil || len(chat.Items) != 1 || chat.Items[0].ID != "pet-history" {
		t.Fatalf("chat changed: %#v, %v", chat, err)
	}
	if err := f.database.DeleteWorkspaceWithSyncTombstone(f.ctx, remote.ID); !errors.Is(err, store.ErrActiveRuntimeWorkspace) {
		t.Fatalf("delete selected pet runtime: %v", err)
	}
	if err := f.service.checkPetAgyModel(f.ctx, remote.ID, "remote-model"); err != nil {
		t.Fatal(err)
	}
	if ok, reason := f.service.claudeNativeAvailability(f.ctx, remote.ID); !ok {
		t.Fatalf("remote Claude probe: %s", reason)
	}
	// A manual non-loopback Agent API address must be read from this workspace.
	setup, err := f.service.prepareAgentAPIForTurn(f.ctx, remote, got, remote.RootPath, "codex")
	if err != nil || setup.URL != remote.AgentAPIURL {
		t.Fatalf("Agent API setup: %#v, %v", setup, err)
	}
	input.WorkspaceID = local.ID
	view, err = f.service.UpdateOwnerPetSettings(f.ctx, input)
	if err != nil || view.PetModelAvailable {
		t.Fatalf("local Codex probe should report missing: %#v, %v", view, err)
	}
	if err := f.database.DeleteWorkspaceWithSyncTombstone(f.ctx, remote.ID); err != nil {
		t.Fatalf("delete former pet runtime: %v", err)
	}
}

func TestPetRuntimeWorkspaceCoreSnapshotIsReadOnly(t *testing.T) {
	f := newPetTaskFixture(t)
	if err := f.service.EnsurePetProject(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.service.PetUpdateCore(f.ctx, "identity", "# Identity\nLocal authoritative memory"); err != nil {
		t.Fatal(err)
	}
	executionRoot := t.TempDir()
	workspace := domain.Workspace{Transport: "native", RootPath: executionRoot}
	contextRoot := filepath.Join(executionRoot, ".aha2-context", petTaskID, "main")
	prompt, files, err := f.service.petTurnCore(f.ctx, workspace, executionRoot, "main", true)
	if err != nil {
		t.Fatal(err)
	}
	identity := filepath.Join(contextRoot, petCoreIdentityPath)
	if len(files) != 4 || !strings.Contains(prompt, identity) || strings.Contains(prompt, f.service.petWorkspaceRoot(f.ctx)) {
		t.Fatalf("unexpected core snapshot: %v, %s", len(files), prompt)
	}
	if err := workspacepkg.MaterializeContext(f.ctx, workspace, executionRoot, contextRoot, files, identity); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(identity)
	if err != nil || !strings.Contains(string(contents), "Local authoritative memory") {
		t.Fatalf("snapshot content=%q err=%v", contents, err)
	}
	if info, err := os.Stat(identity); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm()&0o222 != 0) {
		t.Fatalf("snapshot permissions: %v, %v", info, err)
	}
	if err := f.service.PetUpdateCore(f.ctx, "identity", "# Identity\nUpdated at the control plane"); err != nil {
		t.Fatal(err)
	}
	contents, err = os.ReadFile(identity)
	if err != nil || !strings.Contains(string(contents), "Local authoritative memory") {
		t.Fatalf("existing snapshot was rewritten: %q, %v", contents, err)
	}
	if _, err := os.Stat(filepath.Join(executionRoot, petLabDir)); err != nil {
		t.Fatal(err)
	}
}

func TestPetRuntimeWorkspaceRejectsActiveTurn(t *testing.T) {
	executor := &blockingRaceExecutor{}
	release := executor.arm()
	f := newPetTaskFixtureWithExecutor(t, executor)
	f.createPetDraft(t, petTaskIntro)
	if _, err := f.service.UpdateOwnerPetSettings(f.ctx, PetSettingsInput{Enabled: true, Actions: []string{"walk"}, BrainModelID: f.model.ID}); err != nil {
		t.Fatal(err)
	}
	turn, err := f.database.ActiveTurn(f.ctx, petTaskID)
	if err != nil {
		t.Fatal(err)
	}
	waitForTurn(t, f.database, turn.ID, domain.TurnRunning)
	custom := domain.Workspace{ID: "pet-custom", ProjectID: petProjectID, Name: "Custom", RootPath: t.TempDir(),
		Transport: "native", Locality: "local", CreatedAt: f.createdAt, UpdatedAt: f.createdAt}
	if err := f.database.CreateWorkspace(f.ctx, custom); err != nil {
		t.Fatal(err)
	}
	settings := PetSettingsInput{WorkspaceID: custom.ID, Actions: []string{"walk"}}
	if _, err := f.service.UpdateOwnerPetSettings(f.ctx, settings); !errors.Is(err, store.ErrActiveTurn) {
		t.Fatalf("switch with a running Turn: %v", err)
	}
	assistant, err := f.database.OwnerAssistant(f.ctx, ownerAssistantID)
	if err != nil || !assistant.PetEnabled || assistant.PetWorkspaceID != petWorkspaceID || f.petTask(t).WorkspaceID != petWorkspaceID {
		t.Fatalf("busy switch partially saved: %#v, %v", assistant, err)
	}
	close(release)
	waitForNoActiveTurn(t, f.database, petTaskID)
	settings.Enabled = true
	if _, err := f.service.UpdateOwnerPetSettings(f.ctx, settings); err != nil {
		t.Fatal(err)
	}
	turnOnCustom, err := f.service.SubmitMessage(f.ctx, petTaskID, "run on the selected host")
	if err != nil {
		t.Fatal(err)
	}
	waitForTurn(t, f.database, turnOnCustom.ID, domain.TurnSucceeded)
	if err := f.database.UpdateTaskWorkspace(f.ctx, petTaskID, custom.RootPath, "", "", "", timeString(f.createdAt)); err != nil {
		t.Fatal(err)
	}
	custom.RootPath = t.TempDir()
	if err := f.database.UpdateWorkspaceConfig(f.ctx, custom); err != nil {
		t.Fatal(err)
	}
	if got := f.petTask(t); got.TaskWorkspacePath != "" {
		t.Fatalf("host edit kept the previous Task path: %q", got.TaskWorkspacePath)
	}
	sessions, err := f.database.ListBackendSessionsForTask(f.ctx, petTaskID)
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range sessions {
		if session.WorkspaceID == custom.ID && session.Status == "active" {
			t.Fatalf("host edit kept a reusable session: %s", session.ID)
		}
	}
	settings.Enabled, settings.WorkspaceID = false, petWorkspaceID
	if _, err := f.service.UpdateOwnerPetSettings(f.ctx, settings); err != nil {
		t.Fatal(err)
	}
	if err := f.database.DeleteWorkspaceWithSyncTombstone(f.ctx, custom.ID); err != nil {
		t.Fatal(err)
	}
	historical, err := f.database.Turn(f.ctx, turnOnCustom.ID)
	if err != nil || historical.Status != domain.TurnSucceeded {
		t.Fatalf("historical Turn after deleting the former workspace: %#v, %v", historical, err)
	}
}
