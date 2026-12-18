package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func setPetDeskViewTasks(t *testing.T, f *petDeskFixture, view bool) {
	t.Helper()
	assistant, err := f.database.EnsureOwnerAssistant(f.ctx, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpdateOwnerPetPermissions(f.ctx, assistant.ID, view, true, false, false, false, false, false, false, f.now); err != nil {
		t.Fatal(err)
	}
}

func petWorkStateViaMCP(t *testing.T, f *petDeskFixture) PetWorkState {
	t.Helper()
	raw, err := f.service.PetMCPToolForTask(f.ctx, petTaskID, "aha_pet_work_state", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var state PetWorkState
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, `"watched_tasks":`) {
		t.Fatalf("watched_tasks missing from %s", raw)
	}
	return state
}

func TestPetWorkStateReportsWatchSourceAndWatchedTasks(t *testing.T) {
	f := newPetDeskFixture(t)
	setPetDeskViewTasks(t, f, true)
	ownerFollowed := f.task("owner-followed", domain.TaskWaitingUser, 4*time.Hour)
	petFollowed := f.task("pet-followed", domain.TaskActive, 3*time.Hour)
	petCreatedOnly := f.task("pet-created", domain.TaskWaitingUser, 2*time.Hour)
	finished := f.task("finished-followed", domain.TaskCompleted, time.Hour)
	ignored := f.task("ignored", domain.TaskWaitingUser, time.Hour)

	if _, err := f.service.FollowPetTask(f.ctx, ownerFollowed.ID); err != nil {
		t.Fatal(err)
	}
	// Later pet actions on an Owner follow do not take the source over.
	f.service.watchPetTask(f.ctx, ownerFollowed.ID, "messaged")
	if _, err := f.service.PetWatchTask(f.ctx, ownerFollowed.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.PetWatchTask(f.ctx, petFollowed.ID); err != nil {
		t.Fatal(err)
	}
	f.petCreated(petCreatedOnly)
	// A follow can outlive the open state, e.g. the pet completed the Task
	// itself and got no final notification that would remove it. It is
	// counted, not listed (task-1203).
	if err := f.database.UpsertPetTaskWatch(f.ctx, finished.ID, domain.PetWatchOwnerReason, f.now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SetPetTaskWatchIgnored(f.ctx, ignored.ID, true); err != nil {
		t.Fatal(err)
	}

	for id, want := range map[string]string{ownerFollowed.ID: domain.PetWatchOwnerReason, petFollowed.ID: domain.PetWatchPetReason} {
		watch, err := f.database.PetTaskWatch(f.ctx, id)
		if err != nil || watch.Reason != want {
			t.Fatalf("%s reason=%q err=%v, want %q", id, watch.Reason, err, want)
		}
	}

	state := petWorkStateViaMCP(t, f)
	open := map[string]PetOpenTask{}
	for _, task := range state.OpenTasks {
		open[task.ID] = task
	}
	for id, want := range map[string]string{
		ownerFollowed.ID:  domain.PetWatchSourceOwner,
		petFollowed.ID:    domain.PetWatchSourcePet,
		petCreatedOnly.ID: domain.PetWatchSourceNone,
	} {
		if got, ok := open[id]; !ok || got.WatchSource != want {
			t.Fatalf("open_tasks[%s] = %+v (listed %v), want watch_source %s", id, got, ok, want)
		}
	}
	if _, ok := open[finished.ID]; ok {
		t.Fatal("finished Task is in open_tasks")
	}
	if _, ok := open[ignored.ID]; ok {
		t.Fatal("ignored Task is in open_tasks")
	}

	watched := map[string]PetWatchedTask{}
	for _, task := range state.WatchedTasks {
		watched[task.ID] = task
	}
	if len(watched) != 2 || state.WatchedFinishedTasks != 1 {
		t.Fatalf("watched_tasks=%+v finished=%d", state.WatchedTasks, state.WatchedFinishedTasks)
	}
	if got := watched[ownerFollowed.ID]; got.WatchSource != domain.PetWatchSourceOwner || got.Title != ownerFollowed.Title ||
		got.Project != f.project.Name || got.Status != string(domain.TaskWaitingUser) || got.CreatedByPet {
		t.Fatalf("owner follow row=%+v", got)
	}
	if got := watched[petFollowed.ID]; got.WatchSource != domain.PetWatchSourcePet || got.Status != string(domain.TaskActive) {
		t.Fatalf("pet follow row=%+v", got)
	}
	if got, ok := watched[finished.ID]; ok {
		t.Fatalf("finished follow is in watched_tasks: %+v", got)
	}
	if _, ok := watched[petCreatedOnly.ID]; ok {
		t.Fatal("unwatched pet-created Task is in watched_tasks")
	}
	if _, ok := watched[ignored.ID]; ok {
		t.Fatal("ignored Task is in watched_tasks")
	}
	if len(state.IgnoredTasks) != 1 || state.IgnoredTasks[0].ID != ignored.ID {
		t.Fatalf("ignored_tasks=%+v", state.IgnoredTasks)
	}

	// The workbench labels the pet's own follow distinctly from a manual one.
	views, err := f.service.PetTaskWatchList(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range views {
		switch view.TaskID {
		case ownerFollowed.ID:
			if view.Reason != domain.PetWatchOwnerReason {
				t.Fatalf("owner follow view=%+v", view)
			}
		case petFollowed.ID:
			if view.Reason != domain.PetWatchPetReason {
				t.Fatalf("pet follow view=%+v", view)
			}
		}
	}

	// Without view_tasks, Owner follows of Tasks the pet did not create keep
	// only identity and source.
	setPetDeskViewTasks(t, f, false)
	state = petWorkStateViaMCP(t, f)
	for _, task := range state.WatchedTasks {
		if task.ID == ownerFollowed.ID && (task.Title != "" || task.Status != "" || task.Project != "" || task.WatchSource != domain.PetWatchSourceOwner) {
			t.Fatalf("private watched row leaked details: %+v", task)
		}
	}
	for _, task := range state.OpenTasks {
		if task.ID == ownerFollowed.ID && task.WatchSource != domain.PetWatchSourceOwner {
			t.Fatalf("private open row lost its source: %+v", task)
		}
	}
}

func TestPetWatchSourceClassification(t *testing.T) {
	for _, tc := range []struct {
		watch domain.PetTaskWatch
		want  string
	}{
		{domain.PetTaskWatch{}, domain.PetWatchSourceNone},
		{domain.PetTaskWatch{TaskID: "t", Reason: "manual"}, domain.PetWatchSourceOwner},
		{domain.PetTaskWatch{TaskID: "t", Reason: "pet_watch"}, domain.PetWatchSourcePet},
		{domain.PetTaskWatch{TaskID: "t", Reason: "created"}, domain.PetWatchSourcePet},
		{domain.PetTaskWatch{TaskID: "t", Reason: "review"}, domain.PetWatchSourcePet},
		{domain.PetTaskWatch{TaskID: "t", Reason: "manual", Ignored: true}, domain.PetWatchSourceNone},
		{domain.PetTaskWatch{TaskID: "t", Reason: domain.PetWatchIgnoredReason}, domain.PetWatchSourceNone},
	} {
		if got := tc.watch.Source(); got != tc.want {
			t.Errorf("%+v source=%s, want %s", tc.watch, got, tc.want)
		}
	}
}

func TestPetTaskDetailListsAgentRuntimeWithoutSecrets(t *testing.T) {
	f := newPetDeskFixture(t)
	setPetDeskViewTasks(t, f, true)
	const secret = "sk-agent-secret-marker"
	if err := f.database.UpsertEnvGroup(f.ctx, domain.EnvGroup{
		ID: "env-secret", Name: "secret", ProviderID: f.provider.ID, Backend: "codex", Revision: 1,
		Environment: map[string]string{"OPENAI_BASE_URL": "https://" + secret + ".example.test"},
		SecretRefs:  map[string]string{"OPENAI_API_KEY": "provider/pet-task/credential"},
		CreatedAt:   f.now, UpdatedAt: f.now,
	}); err != nil {
		t.Fatal(err)
	}
	task := f.task("multi-agent", domain.TaskWaitingUser, time.Hour)
	sub := domain.RuntimeConfigSnapshot{
		ID: "runtime-sub-001", WorkspaceID: f.workspace.ID, Backend: "codex", ModelID: f.model.ID,
		WireModel: "pet", EnvGroupID: "env-secret", EnvGroupRevision: 1, ReasoningEffort: "high",
		CodexAccountID: "codex-account-1", AccountMode: "managed", ProxyEnabled: true, FastMode: true,
		PermissionsJSON: `{"filesystem":"read-only","approval":"on-request"}`, CreatedAt: f.now,
	}
	if err := f.database.CreateRuntimeSnapshot(f.ctx, sub); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []domain.TaskAgent{
		{TaskID: task.ID, AgentID: "main", Role: "main", Status: "idle", Title: "Main", RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID},
		{TaskID: task.ID, AgentID: "sub-001", Role: "sub", Status: "running", Title: "复核", RuntimeConfigSnapshotID: sub.ID},
	} {
		if _, err := f.database.UpsertTaskAgent(f.ctx, agent); err != nil {
			t.Fatal(err)
		}
	}

	raw, err := f.service.PetMCPToolForTask(f.ctx, petTaskID, "aha_task_detail", json.RawMessage(`{"task_id":"`+task.ID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{secret, "test-key", "OPENAI_API_KEY", "OPENAI_BASE_URL", "provider/pet-task/credential", f.workspace.RootPath, "env-secret", "permissions_json"} {
		if strings.Contains(raw, leaked) {
			t.Fatalf("task detail leaked %q: %s", leaked, raw)
		}
	}
	var detail PetTaskDetail
	if err := json.Unmarshal([]byte(raw), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Agents) != 2 || detail.Agents[0].AgentID != "main" || detail.Agents[1].AgentID != "sub-001" {
		t.Fatalf("agents=%+v", detail.Agents)
	}
	main, subAgent := detail.Agents[0], detail.Agents[1]
	if main.Role != "main" || main.Backend != "codex" || main.ModelID != f.model.ID || main.ModelName != f.model.DisplayName ||
		main.WireModel != "pet" || main.RuntimeConfigSnapshotID != task.RuntimeConfigSnapshotID {
		t.Fatalf("main=%+v", main)
	}
	if subAgent.Role != "sub" || subAgent.Title != "复核" || subAgent.Status != "running" || subAgent.InheritMain ||
		subAgent.RuntimeConfigSnapshotID != sub.ID || subAgent.ReasoningEffort != "high" ||
		subAgent.CodexAccountID != "codex-account-1" || subAgent.AccountMode != "managed" ||
		subAgent.Filesystem != "read-only" || subAgent.Approval != "on-request" || !subAgent.ProxyEnabled || !subAgent.FastMode ||
		subAgent.ModelSource == "" {
		t.Fatalf("sub=%+v", subAgent)
	}
	// The summary has exactly the allow-listed keys.
	var shape struct {
		Agents []map[string]json.RawMessage `json:"agents"`
	}
	if err := json.Unmarshal([]byte(raw), &shape); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{
		"agent_id": true, "role": true, "title": true, "status": true, "inherit_main": true,
		"runtime_config_snapshot_id": true, "backend": true, "model_source": true, "model_id": true,
		"model_name": true, "wire_model": true, "reasoning_effort": true, "account_mode": true,
		"codex_account_id": true, "claude_account_id": true, "agy_account_id": true,
		"filesystem": true, "approval": true, "proxy_enabled": true, "fast_mode": true,
		"runtime_config_valid": true, "runtime_config_error": true,
	}
	for _, agent := range shape.Agents {
		for key := range agent {
			if !allowed[key] {
				t.Fatalf("unexpected agent field %q", key)
			}
		}
	}

	// view_tasks still gates the whole detail.
	setPetDeskViewTasks(t, f, false)
	if _, err := f.service.PetMCPToolForTask(f.ctx, petTaskID, "aha_task_detail", json.RawMessage(`{"task_id":"`+task.ID+`"}`)); err == nil {
		t.Fatal("task detail ignored view_tasks")
	}
}
