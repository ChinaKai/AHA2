package app

import (
	"errors"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const groupAgyWorkspace = "workspace-channel-vault"

// groupAgyItem is a Workspace-login agy entry that resolves in the fixture
// Workspaces (see allowGroupAgy).
var groupAgyItem = domain.FallbackModel{
	ModelSource: domain.ModelSourceAgyNative, ModelID: domain.AgyNativeModelID("fixture-model"), WireModel: "fixture-model",
}

func fallbackConfig(item domain.FallbackModel) map[string]any {
	result := map[string]any{"model_source": item.ModelSource, "model_id": item.ModelID}
	if item.WireModel != "" {
		result["wire_model"] = item.WireModel
	}
	return result
}

// allowGroupAgy marks agy ready on the channel and the business Workspace, so
// an agy entry really resolves there: without it the chain would skip agy for
// an unrelated reason and the tests below would prove nothing.
func allowGroupAgy(t *testing.T, fixture *channelKnowledgeFixture) {
	t.Helper()
	for _, id := range []string{fixture.instance.HostWorkspaceID, groupAgyWorkspace} {
		workspace, err := fixture.database.Workspace(fixture.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		workspace.Capabilities = map[string]any{"agy": map[string]any{"status": "ready", "model_ids": []string{"fixture-model"}}}
		if err := fixture.database.UpdateWorkspaceDetection(fixture.ctx, workspace); err != nil {
			t.Fatal(err)
		}
	}
}

// setGroupChannelChain stores the channel's model 0 and its fallbacks.
func setGroupChannelChain(t *testing.T, fixture *channelKnowledgeFixture, primary domain.FallbackModel, fallbacks ...domain.FallbackModel) domain.ChannelInstance {
	t.Helper()
	instance, err := fixture.database.ChannelInstance(fixture.ctx, fixture.instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	runtimeDefault := fallbackConfig(primary)
	items := make([]any, 0, len(fallbacks))
	for _, item := range fallbacks {
		items = append(items, fallbackConfig(item))
	}
	runtimeDefault["fallback_models"] = items
	instance.Config = map[string]any{"runtime_default": runtimeDefault}
	updated, err := fixture.database.UpdateChannelInstance(fixture.ctx, instance, instance.Revision)
	if err != nil {
		t.Fatal(err)
	}
	fixture.instance = updated
	return updated
}

func addGroupProviderModel(t *testing.T, fixture *channelKnowledgeFixture, id string) domain.Model {
	t.Helper()
	model := fixture.model
	model.ID, model.DisplayName, model.WireModel = id, id, id
	if err := fixture.database.UpsertModel(fixture.ctx, model); err != nil {
		t.Fatal(err)
	}
	return model
}

// groupBusinessHost is a group host Task already moved into the business
// Workspace the group selected.
func groupBusinessHost(t *testing.T, fixture *channelKnowledgeFixture, chatID string) domain.Task {
	t.Helper()
	task := groupHostTask(t, fixture, groupAgyWorkspace)
	hostGroupConversation(t, fixture, chatID, task.ID)
	if _, err := fixture.database.SetChannelGroupAccess(fixture.ctx, fixture.instance.ID, fixture.owner.ID, chatID, groupAgyWorkspace, false, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	return task
}

// assertTaskOffAgy checks the persisted current runtime in tasks and in every
// task_agents row.
func assertTaskOffAgy(t *testing.T, fixture *channelKnowledgeFixture, taskID, wantModel string) {
	t.Helper()
	task, err := fixture.database.Task(fixture.ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	agents, err := fixture.database.ListTaskAgents(fixture.ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{task.RuntimeConfigSnapshotID}
	for _, agent := range agents {
		ids = append(ids, agent.RuntimeConfigSnapshotID)
		if agent.AgentID == "main" && agent.RuntimeConfigSnapshotID != task.RuntimeConfigSnapshotID {
			t.Fatalf("tasks snapshot %s and main agent snapshot %s disagree", task.RuntimeConfigSnapshotID, agent.RuntimeConfigSnapshotID)
		}
	}
	for _, id := range ids {
		snapshot, err := fixture.database.RuntimeSnapshot(fixture.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if runtimeIsAgy(snapshot) || snapshot.ModelID != wantModel {
			t.Fatalf("persisted runtime %s is %s/%s, want %s off agy", id, snapshot.Backend, snapshot.ModelID, wantModel)
		}
	}
}

func waitForChildTurn(t *testing.T, fixture *channelKnowledgeFixture, taskID, parentID string) domain.Turn {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		turns, err := fixture.database.ListTurns(fixture.ctx, taskID)
		if err != nil {
			t.Fatal(err)
		}
		for _, turn := range turns {
			if turn.ParentTurnID == parentID && turn.Status.Terminal() {
				if round, err := fixture.database.Round(fixture.ctx, turn.RoundID); err == nil && round.Status.Terminal() {
					return turn
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("retry of %s did not finish", parentID)
	return domain.Turn{}
}

// Review task-1183: model 0 is not agy, fallback 1 is agy and fallback 2 is
// not. A group host in a business read-only Workspace whose model 0 hits a
// limit skips fallback 1 (agy cannot run read-only there) and continues the
// Round on fallback 2. Neither tasks nor task_agents ever point at agy, so the
// next message is not pinned on a model that always fails.
func TestGroupFailoverSkipsAgyInBusinessWorkspace(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	allowGroupAgy(t, fixture)
	second := addGroupProviderModel(t, fixture, "model-channel-fallback-2")
	primary := domain.FallbackModel{ModelSource: domain.ModelSourceProvider, ModelID: fixture.model.ID}
	setGroupChannelChain(t, fixture, primary, groupAgyItem, domain.FallbackModel{ModelSource: domain.ModelSourceProvider, ModelID: second.ID})
	task := groupBusinessHost(t, fixture, "oc_agy_failover")

	// The agy entry is usable on its own; only the group rule skips it.
	current, err := fixture.database.RuntimeSnapshot(fixture.ctx, task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if probe, err := fixture.service.buildRuntimeSnapshot(fixture.ctx, task, current, groupAgyItem, runtimeSnapshotBuildOptions{MarkFallback: true}); err != nil || probe.Backend != "agy" {
		t.Fatalf("agy fallback does not resolve in the fixture: backend=%q err=%v", probe.Backend, err)
	}

	running := groupTurn(t, fixture, task, domain.TurnRunning)
	if !fixture.service.failoverTurn(fixture.ctx, &running, task, errors.New(syntheticUsageLimitError)) {
		t.Fatal("failover found no candidate")
	}
	retry := waitForChildTurn(t, fixture, task.ID, running.ID)
	snapshot, err := fixture.database.RuntimeSnapshot(fixture.ctx, retry.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.ModelID != second.ID || runtimeIsAgy(snapshot) || retry.Status != domain.TurnSucceeded {
		t.Fatalf("retry ran %s/%s status=%s error=%q, want fallback 2 succeeded", snapshot.Backend, snapshot.ModelID, retry.Status, retry.Error)
	}
	assertTaskOffAgy(t, fixture, task.ID, second.ID)
	stored, err := fixture.database.Task(fixture.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertGroupHostRedLines(t, fixture, stored, retry, groupAgyWorkspace)
}

// A channel model 0 changed to agy never lands on a group host in a business
// read-only Workspace: the settings sync keeps its model and says why, and the
// task page's "back to primary" is hidden and refused with a clear error. Once
// the group goes back to the channel Workspace, agy applies as usual.
func TestGroupAgyPrimaryNeverPinsBusinessWorkspaceHost(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	allowGroupAgy(t, fixture)
	task := groupBusinessHost(t, fixture, "oc_agy_primary")
	instance := setGroupChannelChain(t, fixture, groupAgyItem)

	if switched := fixture.service.SyncChannelHostPrimary(fixture.ctx, instance); switched != 0 {
		t.Fatalf("switched=%d, want the group host kept off agy", switched)
	}
	assertTaskOffAgy(t, fixture, task.ID, fixture.model.ID)
	page, err := fixture.database.ConversationPageForAgent(fixture.ctx, task.ID, "main", 0, 0, 300, nil)
	if err != nil {
		t.Fatal(err)
	}
	noted := false
	for _, item := range page.Items {
		noted = noted || item.Kind == "model_primary_refused"
	}
	if !noted {
		t.Fatal("the kept model was not explained in the Task")
	}

	agents, err := fixture.service.TaskAgents(fixture.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range agents {
		if agent.AgentID == "main" && (agent.ModelSlot == nil || agent.ModelSlot.CanReturnToPrimary) {
			t.Fatalf("model slot offers an agy primary: %#v", agent.ModelSlot)
		}
	}
	_, err = fixture.service.ReturnTaskToPrimaryModel(fixture.ctx, task.ID)
	if coded, ok := AsCodedError(err); !ok || coded.Code != "channel_group_runtime_incompatible" || coded.Status != 409 {
		t.Fatalf("return to agy primary err=%v", err)
	}
	assertTaskOffAgy(t, fixture, task.ID, fixture.model.ID)

	// Control: without a business Workspace the same primary applies.
	if _, err := fixture.database.SetChannelGroupAccess(fixture.ctx, fixture.instance.ID, fixture.owner.ID, "oc_agy_primary", "", false, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if switched := fixture.service.SyncChannelHostPrimary(fixture.ctx, instance); switched != 1 {
		t.Fatalf("switched=%d once the group left the business Workspace", switched)
	}
	agent, err := fixture.database.TaskAgent(fixture.ctx, task.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot, err := fixture.database.RuntimeSnapshot(fixture.ctx, agent.RuntimeConfigSnapshotID); err != nil || !runtimeIsAgy(snapshot) {
		t.Fatalf("agy primary not applied in the channel Workspace: %#v err=%v", snapshot, err)
	}
}
