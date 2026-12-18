package app

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// An Owner ignore outlives cancel_draft: closing the draft drops follows only,
// so reopening it does not hand the pet a way back to a Task it was told to
// leave alone.
func TestPetCancelDraftKeepsOwnerIgnore(t *testing.T) {
	f := newPetCancelDraftFixture(t)
	task := f.draft(t, "owner 忽略的草稿")
	if _, err := f.service.SetPetTaskWatchIgnored(f.ctx, task.ID, true); err != nil {
		t.Fatal(err)
	}
	requireIgnored := func(stage string) {
		t.Helper()
		watch, err := f.database.PetTaskWatch(f.ctx, task.ID)
		if err != nil || !watch.IsIgnored() {
			t.Fatalf("%s: ignore lost: watch=%+v err=%v", stage, watch, err)
		}
	}
	requireIgnored("before cancel")

	if _, err := f.cancel(task.ID, "不做了"); err != nil {
		t.Fatal(err)
	}
	requireIgnored("after cancel")

	reopened, err := f.service.PetReopenTask(f.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Status != domain.TaskWaitingUser {
		t.Fatalf("reopened status=%s", reopened.Status)
	}
	requireIgnored("after reopen")

	if _, err := f.service.PetWatchTask(f.ctx, task.ID); err == nil || !strings.Contains(err.Error(), "owner 忽略") {
		t.Fatalf("pet followed an ignored Task after cancel+reopen: %v", err)
	}
	raw, err := f.service.PetMCPToolForTask(f.ctx, petTaskID, "aha_task_lifecycle",
		json.RawMessage(`{"action":"watch","input":{"task_id":"`+task.ID+`"}}`))
	if err == nil {
		t.Fatalf("MCP watch accepted an ignored Task: %s", raw)
	}
	requireIgnored("after watch attempts")

	state, err := f.service.PetWorkState(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if petOpenTaskListed(state.OpenTasks, task.ID) || petWatchedTaskListed(state.WatchedTasks, task.ID) {
		t.Fatalf("ignored Task followed: open=%+v watched=%+v", state.OpenTasks, state.WatchedTasks)
	}
	ignoredListed := false
	for _, item := range state.IgnoredTasks {
		if item.ID == task.ID {
			ignoredListed = true
		}
	}
	if !ignoredListed {
		t.Fatalf("ignored_tasks lost the Task: %+v", state.IgnoredTasks)
	}
}

// Reopening a cancelled draft leaves it waiting_user, not draft: start no
// longer applies and nothing runs until a message arrives.
func TestPetCancelDraftThenReopenNeedsAMessageToRun(t *testing.T) {
	f := newPetCancelDraftFixture(t)
	task := f.draft(t, "取消后又要做")
	if _, err := f.cancel(task.ID, ""); err != nil {
		t.Fatal(err)
	}
	reopened, err := f.service.PetReopenTask(f.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Status != domain.TaskWaitingUser {
		t.Fatalf("reopened status=%s, want waiting_user", reopened.Status)
	}
	if turns, err := f.database.TaskTurnCount(f.ctx, task.ID); err != nil || turns != 0 {
		t.Fatalf("reopen started work: turns=%d err=%v", turns, err)
	}
	if _, err := f.service.PetStartTask(f.ctx, task.ID); err == nil || !strings.Contains(err.Error(), "只有草稿可以启动") {
		t.Fatalf("start after reopen: %v", err)
	}
	// It is not a draft any more, so cancel_draft refuses it too.
	_, err = f.cancel(task.ID, "")
	requireCancelDraftRefused(t, err, string(domain.TaskWaitingUser))

	turn, err := f.service.PetSendTaskMessage(f.ctx, PetSendTaskMessageInput{TaskID: task.ID, Content: "按原需求继续做"})
	if err != nil {
		t.Fatal(err)
	}
	if turn.ID == "" || turn.TaskID != task.ID {
		t.Fatalf("message did not queue a Turn: %+v", turn)
	}
	waitForTurnTerminal(t, f.database, turn.ID)
	finished, err := f.database.Turn(f.ctx, turn.ID)
	if err != nil || finished.Status != domain.TurnSucceeded {
		t.Fatalf("turn=%+v err=%v", finished, err)
	}
	if turns, err := f.database.TaskTurnCount(f.ctx, task.ID); err != nil || turns != 1 {
		t.Fatalf("turns=%d err=%v", turns, err)
	}
}

// Channel hosts, system-managed projects and remote mirrors are refused even
// while their status is draft.
func TestPetCancelDraftRefusesManagedAndMirroredTasks(t *testing.T) {
	f := newPetCancelDraftFixture(t)
	now := time.Now().UTC()

	host := f.draft(t, "渠道宿主草稿")
	if err := f.database.CreateOwner(f.ctx, domain.Owner{ID: "o", Username: "synthetic", PasswordHash: "fixture", CreatedAt: now}); err != nil && !strings.Contains(err.Error(), "UNIQUE") {
		t.Fatal(err)
	}
	if err := f.database.UpsertChannelPlugin(f.ctx, domain.ChannelPlugin{ID: "plug", ProviderKey: "feishu", DisplayName: "Synthetic", ManifestVersion: 1, PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1, ExecutablePath: "/bin/true", ExecutableSHA256: "digest", InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.CreateChannelInstance(f.ctx, domain.ChannelInstance{ID: "inst", PluginID: "plug", OwnerID: "o", RuntimeDeviceID: "fixture", Name: "synthetic", Status: "ready", HostProjectID: f.project.ID, HostWorkspaceID: f.workspace.ID, CreatedAt: now, UpdatedAt: now}, []domain.ChannelEndpoint{{ID: "end", InstanceID: "inst", Kind: "assistant_dm", Enabled: true, CreatedAt: now, UpdatedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.CreateChannelConversation(f.ctx, domain.ChannelConversation{ID: "conv", InstanceID: "inst", EndpointID: "end", ScopeKeyVersion: 1, ScopeKey: "scope", HostTaskID: host.ID, Status: "active", CreatedAt: now, UpdatedAt: now}, domain.ChannelSession{ID: "ses", Generation: 1, Mode: "assistant", Status: "active", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	_, err := f.cancel(host.ID, "")
	requireCancelDraftRefused(t, err, "渠道宿主")

	systemProject := domain.Project{ID: "project_cancel_draft_system", Name: "System", ProjectType: "system", KnowledgePolicy: "none", CreatedAt: now, UpdatedAt: now}
	if err := f.database.CreateProject(f.ctx, systemProject); err != nil {
		t.Fatal(err)
	}
	systemWorkspace := domain.Workspace{ID: "workspace_cancel_draft_system", ProjectID: systemProject.ID, Name: "system", Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready", AgentAPIMode: "auto", CreatedAt: now, UpdatedAt: now}
	if err := f.database.CreateWorkspace(f.ctx, systemWorkspace); err != nil {
		t.Fatal(err)
	}
	snapshot := domain.RuntimeConfigSnapshot{
		ID: domain.NewID("runtime"), WorkspaceID: systemWorkspace.ID, Backend: "codex",
		ModelID: f.model.ID, WireModel: "pet", EnvGroupID: f.modelEnv.ID, EnvGroupRevision: 1, CreatedAt: now,
	}
	systemTask, err := f.database.CreateTaskWithSnapshot(f.ctx, snapshot, domain.Task{
		ID: domain.NewID("task"), ProjectID: systemProject.ID, WorkspaceID: systemWorkspace.ID, Title: "系统草稿",
		Status: domain.TaskDraft, RuntimeConfigSnapshotID: snapshot.ID, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.cancel(systemTask.ID, "")
	requireCancelDraftRefused(t, err, "系统托管项目")

	// A remote mirror is a read-only copy of another device's Task. The pet
	// lifecycle never resolves it, so even a draft mirror stays untouched.
	remote := domain.Task{
		ID: "remote-draft-1", ProjectID: f.project.ID, WorkspaceID: f.workspace.ID, Title: "远端草稿",
		Status: domain.TaskDraft, CreatedAt: now, UpdatedAt: now,
	}
	payload, _ := json.Marshal(remote)
	if err := f.database.UpsertRemoteTaskObject(f.ctx, store.RemoteTaskObject{
		OwnerDeviceID: "device-remote", ObjectType: "task", ObjectID: remote.ID, TaskID: remote.ID, ProjectID: f.project.ID, Payload: payload,
	}); err != nil {
		t.Fatal(err)
	}
	mirrors, err := f.service.PetRemoteTaskMirrors(f.ctx, f.project.ID)
	if err != nil || len(mirrors) != 1 {
		t.Fatalf("mirrors=%+v err=%v", mirrors, err)
	}
	for _, ref := range []string{mirrors[0].ID, remote.ID} {
		_, err = f.cancel(ref, "")
		var coded *CodedError
		if !errors.As(err, &coded) || coded.Code != ErrCodeTaskNotFound {
			t.Fatalf("cancel mirror %s: %v", ref, err)
		}
	}
	mirrors, err = f.service.PetRemoteTaskMirrors(f.ctx, f.project.ID)
	if err != nil || len(mirrors) != 1 || mirrors[0].Status != string(domain.TaskDraft) {
		t.Fatalf("mirror changed: %+v err=%v", mirrors, err)
	}

	for _, id := range []string{host.ID, systemTask.ID} {
		if task, err := f.database.Task(f.ctx, id); err != nil || task.Status != domain.TaskDraft {
			t.Fatalf("%s changed: %+v %v", id, task, err)
		}
	}
}
