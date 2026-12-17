package httpapi

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// POST /api/v1/tasks/{id}/model:primary is the Task page's "切回主模型"
// button. It only applies to the pet and channel-host Tasks, needs a usable
// primary, and is a write: archived and completed Tasks refuse it.
func TestReturnTaskToPrimaryModelAPI(t *testing.T) {
	ctx := context.Background()
	database, err := currentSchemaStoreTemplate.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	ordinary := createHardwareAPITask(t, database)
	archivedHost := createHardwareAPITask(t, database)
	service := app.NewService(database, nil, app.StubExecutor{})
	stopServiceTurns(t, service)
	server := httptest.NewServer(New(Config{
		Store: database, Auth: authServiceForTest(database), App: service,
		Secrets: &fakeSecretStore{}, AgentCapabilities: agentapi.NewCapabilities(),
	}).Handler())
	t.Cleanup(server.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	if err := service.EnsurePetProject(ctx); err != nil {
		t.Fatal(err)
	}
	snapshot, err := database.RuntimeSnapshot(ctx, ordinary.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	pet, err := service.CreateTask(ctx, app.CreateTaskInput{
		ID: "task_pet", ProjectID: "project_pet", WorkspaceID: "workspace_pet", Title: "Pet", Request: "fixture only",
		ModelID: snapshot.ModelID, Filesystem: "danger-full-access", Approval: "never",
		CollaborationMode: "single", MaxAgents: 1, AllowSystemProject: true, StartMode: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}

	type result struct {
		OK     bool               `json:"ok"`
		Error  string             `json:"error"`
		Agents []domain.TaskAgent `json:"agents"`
	}
	post := func(taskID string) (int, result) {
		t.Helper()
		response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/tasks/"+taskID+"/model:primary", map[string]any{}, csrf)
		var payload result
		decodeResponse(t, response, &payload)
		return response.StatusCode, payload
	}
	expect := func(name, taskID string, status int, code string) result {
		t.Helper()
		gotStatus, payload := post(taskID)
		if gotStatus != status || payload.Error != code {
			t.Fatalf("%s: status=%d error=%q, want %d %q", name, gotStatus, payload.Error, status, code)
		}
		return payload
	}

	expect("unknown Task", "task-does-not-exist", http.StatusNotFound, "task_not_found")
	expect("ordinary Task", ordinary.ID, http.StatusBadRequest, "model_failover_unsupported")
	expect("pet without a primary", pet.ID, http.StatusConflict, "primary_model_missing")

	assistant, err := database.EnsureOwnerAssistant(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateOwnerAssistantModel(ctx, assistant.ID, snapshot.ModelID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.UpsertModelCooldown(ctx, domain.ModelCooldown{
		ModelIdentity: "provider|" + snapshot.ModelID, ModelSource: domain.ModelSourceProvider, ModelID: snapshot.ModelID,
		CooldownUntil: now.Add(time.Hour), Reason: "限速或额度不足", ConsecutiveFailures: 1, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	expect("cooling primary", pet.ID, http.StatusConflict, "primary_model_cooling")
	if _, err := database.ClearModelCooldown(ctx, "provider|"+snapshot.ModelID); err != nil {
		t.Fatal(err)
	}
	ok := expect("usable primary", pet.ID, http.StatusOK, "")
	if !ok.OK || len(ok.Agents) == 0 || ok.Agents[0].ModelSlot == nil || ok.Agents[0].ModelSlot.Slot != 0 {
		t.Fatalf("usable primary response=%#v", ok)
	}

	// An archived channel instance freezes every Task in its host project.
	ownerID := domain.NewID("owner")
	if err := database.CreateOwner(ctx, domain.Owner{ID: ownerID, Username: ownerID, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{ID: "fixture-plugin", ProviderKey: "fixture-plugin", DisplayName: "Fixture", ManifestVersion: 1, PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	instance := domain.ChannelInstance{ID: "fixture-instance", PluginID: plugin.ID, OwnerID: ownerID, RuntimeDeviceID: "fixture", Name: "Fixture", Status: "ready", Revision: 1, HostProjectID: archivedHost.ProjectID, HostWorkspaceID: archivedHost.WorkspaceID, OwnerBound: true, CreatedAt: now, UpdatedAt: now}
	if err := database.CreateChannelInstance(ctx, instance, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := database.RetireChannelInstance(ctx, instance.ID, ownerID, instance.Revision, now); err != nil {
		t.Fatal(err)
	}
	expect("archived channel host Task", archivedHost.ID, http.StatusForbidden, "channel_archive_read_only")

	// A completed Task is frozen until it is reopened.
	current, err := database.Task(ctx, pet.ID)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Format(time.RFC3339Nano)
	steps := []domain.TaskStatus{domain.TaskCompleted}
	if current.Status == domain.TaskDraft {
		steps = []domain.TaskStatus{domain.TaskPreparing, domain.TaskActive, domain.TaskCompleted}
	}
	from := current.Status
	for _, to := range steps {
		completedAt := ""
		if to == domain.TaskCompleted {
			completedAt = at
		}
		if err := database.UpdateTaskStatus(ctx, pet.ID, from, to, at, completedAt); err != nil {
			t.Fatal(err)
		}
		from = to
	}
	expect("completed Task", pet.ID, http.StatusConflict, "task_completed_read_only")
}
