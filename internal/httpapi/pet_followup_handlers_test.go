package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

// The Owner hands a pet-created Task back and reclaims it. Following it and
// handing it back are separate switches.
func TestPetWatchAPIHandBackAndReclaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	capabilities := agentapi.NewCapabilities()
	petToken, err := capabilities.Issue("task_pet", "main", "turn-pet", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService, AgentCapabilities: capabilities}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	now := time.Now().UTC()
	project := domain.Project{ID: "project-handback", Name: "Handback", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-handback", ProjectID: project.ID, Name: "Handback", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-handback", Name: "Handback", ProviderID: "stub", Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-handback", DisplayName: "Stub", ProviderID: "stub", Backend: "stub",
		WireModel: "stub", DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
	}
	snapshot := domain.RuntimeConfigSnapshot{
		ID: "runtime-handback", WorkspaceID: workspace.ID, Backend: "stub",
		ModelID: model.ID, WireModel: "stub", EnvGroupID: envGroup.ID,
		EnvGroupRevision: 1, PermissionsJSON: "{}", CreatedAt: now,
	}
	task := domain.Task{
		ID: "task-handback", ProjectID: project.ID, WorkspaceID: workspace.ID,
		Title: "Resident intake", OriginalRequest: "request", CurrentGoal: "request",
		Status: domain.TaskWaitingUser, RuntimeConfigSnapshotID: snapshot.ID,
		CollaborationMode: "single", MaxAgents: 1, CreatedAt: now, UpdatedAt: now,
	}
	for _, step := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, model) },
		func() error { return database.CreateRuntimeSnapshot(ctx, snapshot) },
		func() error { return database.CreateTask(ctx, task) },
		func() error {
			return database.AppendPetEvent(ctx, domain.PetEvent{
				ID: "event-handback-created", Kind: "task_created", Actor: "pet", Detail: task.ID, At: now,
			})
		},
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}

	type followup struct {
		Followup app.PetTaskFollowupResult `json:"followup"`
		Watch    *json.RawMessage          `json:"watch"`
	}
	patch := func(body map[string]any) (int, followup) {
		t.Helper()
		response := requestJSON(t, client, http.MethodPatch, server.URL+"/api/v1/pet/watches/"+task.ID, body, csrf)
		var result followup
		decodeResponse(t, response, &result)
		return response.StatusCode, result
	}
	listed := func() (handedBack bool) {
		t.Helper()
		response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/pet/workbench", nil, "")
		var view struct {
			Watches []struct {
				TaskID     string `json:"task_id"`
				HandedBack bool   `json:"handed_back"`
			} `json:"watches"`
		}
		decodeResponse(t, response, &view)
		for _, row := range view.Watches {
			if row.TaskID == task.ID {
				return row.HandedBack
			}
		}
		t.Fatalf("task missing from the watch list: %+v", view.Watches)
		return false
	}
	followupOf := func() (string, bool) {
		t.Helper()
		raw := petMCPToolText(t, client, server.URL, petToken, "aha_pet_work_state", map[string]any{})
		var state struct {
			OpenTasks []struct {
				ID             string `json:"id"`
				Followup       string `json:"followup"`
				NeedsAttention bool   `json:"needs_attention"`
			} `json:"open_tasks"`
		}
		if err := json.Unmarshal([]byte(raw), &state); err != nil {
			t.Fatal(err)
		}
		for _, row := range state.OpenTasks {
			if row.ID == task.ID {
				return row.Followup, row.NeedsAttention
			}
		}
		t.Fatalf("task missing from open_tasks: %s", raw)
		return "", false
	}

	if got, attention := followupOf(); got != "" || !attention {
		t.Fatalf("before hand-back: followup=%q attention=%t", got, attention)
	}
	if status, _ := patch(map[string]any{}); status != http.StatusBadRequest {
		t.Fatalf("an empty PATCH should be rejected: %d", status)
	}
	// Both switches in one request are refused before anything is written,
	// so a failure of the second can never leave the first applied.
	if status, _ := patch(map[string]any{"handed_back": true, "ignored": true}); status != http.StatusBadRequest {
		t.Fatalf("a combined PATCH should be rejected: %d", status)
	}
	if handbacks, err := database.PetTaskHandbacks(ctx); err != nil || len(handbacks) != 0 {
		t.Fatalf("a refused PATCH handed the Task back: %+v, %v", handbacks, err)
	}
	if _, err := database.PetTaskWatch(ctx, task.ID); err == nil {
		t.Fatal("a refused PATCH wrote a watch")
	}
	status, result := patch(map[string]any{"handed_back": true})
	if status != http.StatusOK || result.Followup.Followup != domain.PetFollowupHandedBack || !result.Followup.Changed || result.Watch != nil {
		t.Fatalf("hand back: %d %+v", status, result)
	}
	if !listed() {
		t.Fatal("the watch list does not show the hand-back")
	}
	if got, attention := followupOf(); got != domain.PetFollowupHandedBack || attention {
		t.Fatalf("after hand-back: followup=%q attention=%t", got, attention)
	}
	if _, err := database.PetTaskWatch(ctx, task.ID); err == nil {
		t.Fatal("handing back must not create a watch")
	}
	if status, result := patch(map[string]any{"handed_back": true}); status != http.StatusOK || result.Followup.Changed {
		t.Fatalf("repeat hand-back: %d %+v", status, result)
	}
	status, result = patch(map[string]any{"handed_back": false})
	if status != http.StatusOK || result.Followup.Followup != domain.PetFollowupPet || !result.Followup.Changed {
		t.Fatalf("reclaim: %d %+v", status, result)
	}
	if listed() {
		t.Fatal("the watch list still shows the hand-back")
	}
	events, err := database.ListPetEventsByKind(ctx, store.PetTaskReclaimedEvent, 10)
	if err != nil || len(events) != 1 || events[0].Actor != "owner" || events[0].Detail != task.ID {
		t.Fatalf("reclaim event: %+v, %v", events, err)
	}
	response := requestJSON(t, client, http.MethodPatch, server.URL+"/api/v1/pet/watches/missing-task", map[string]any{"handed_back": true}, csrf)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown Task: %d", response.StatusCode)
	}
	response.Body.Close()
}
