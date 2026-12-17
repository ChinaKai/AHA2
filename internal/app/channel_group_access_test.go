package app

import (
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// groupHostTask creates the channel group host Task the channel runtime would
// create: channel Project, read-only, never, single Agent. A non-empty
// workspaceID outside the channel Project uses the group Workspace gate.
func groupHostTask(t *testing.T, fixture *channelKnowledgeFixture, workspaceID string) domain.Task {
	t.Helper()
	if workspaceID == "" {
		workspaceID = fixture.instance.HostWorkspaceID
	}
	task, err := fixture.service.CreateTask(fixture.ctx, CreateTaskInput{
		ProjectID: fixture.hostProject.ID, WorkspaceID: workspaceID, Title: "group", Request: "group",
		ModelID: fixture.model.ID, StartMode: "manual", Isolation: "inplace", Filesystem: "read-only", Approval: "never",
		CollaborationMode: "single", MaxAgents: 1, AllowSystemProject: true,
		ChannelGroupWorkspace: workspaceID != fixture.instance.HostWorkspaceID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func hostGroupConversation(t *testing.T, fixture *channelKnowledgeFixture, chatID, hostTaskID string) string {
	t.Helper()
	now := time.Now().UTC()
	conversation := domain.ChannelConversation{
		ID: domain.NewID("channel_conversation"), InstanceID: fixture.instance.ID, EndpointID: "channel-endpoint-group",
		ScopeKeyVersion: 2, ScopeKey: "group:" + chatID, ExternalChatID: chatID, HostTaskID: hostTaskID,
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	session := domain.ChannelSession{ID: domain.NewID("channel_session"), Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now}
	if err := fixture.database.CreateChannelConversation(fixture.ctx, conversation, session); err != nil {
		t.Fatal(err)
	}
	return conversation.ID
}

// groupTurn queues a main Turn with the Task's current snapshot in status.
func groupTurn(t *testing.T, fixture *channelKnowledgeFixture, task domain.Task, status domain.TurnStatus) domain.Turn {
	t.Helper()
	now := time.Now().UTC()
	message := domain.Message{ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "channel", Content: "hi", CreatedAt: now}
	round := domain.TaskRound{ID: domain.NewID("round"), TaskID: task.ID, InputMessageID: message.ID, Status: domain.RoundRunning, CreatedAt: now, StartedAt: now}
	turn := domain.Turn{
		ID: domain.NewID("turn"), TaskID: task.ID, RoundID: round.ID, AgentID: "main",
		InputMessageID: message.ID, Status: status, RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID,
		Attempt: 1, Required: true, QueuedAt: now, PreparedAt: now,
	}
	if _, _, err := fixture.database.CreateMessageRoundAndTurn(fixture.ctx, message, round, turn); err != nil {
		t.Fatal(err)
	}
	stored, err := fixture.database.Turn(fixture.ctx, turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

// finishGroupTurn settles a Turn and its Round so the next message can open.
func finishGroupTurn(t *testing.T, fixture *channelKnowledgeFixture, turn domain.Turn) {
	t.Helper()
	for _, step := range [][2]domain.TurnStatus{{domain.TurnPreparing, domain.TurnStarting}, {domain.TurnStarting, domain.TurnRunning}} {
		if turn.Status == step[0] {
			turn.Status = step[1]
			if err := fixture.database.UpdateTurn(fixture.ctx, turn, step[0]); err != nil {
				t.Fatal(err)
			}
		}
	}
	from := turn.Status
	turn.Status = domain.TurnSucceeded
	turn.FinishedAt = time.Now().UTC()
	if err := fixture.database.UpdateTurn(fixture.ctx, turn, from); err != nil {
		t.Fatal(err)
	}
	round, err := fixture.database.Round(fixture.ctx, turn.RoundID)
	if err != nil {
		t.Fatal(err)
	}
	roundFrom := round.Status
	round.Status = domain.RoundCompleted
	round.FinishedAt = time.Now().UTC()
	if err := fixture.database.UpdateRound(fixture.ctx, round, roundFrom); err != nil {
		t.Fatal(err)
	}
}

func assertGroupHostRedLines(t *testing.T, fixture *channelKnowledgeFixture, task domain.Task, turn domain.Turn, wantWorkspace string) {
	t.Helper()
	if task.WorkspaceID != wantWorkspace || task.ProjectID != fixture.hostProject.ID {
		t.Fatalf("task project/workspace = %s/%s, want %s/%s", task.ProjectID, task.WorkspaceID, fixture.hostProject.ID, wantWorkspace)
	}
	if task.CollaborationMode != "single" || task.MaxAgents != 1 {
		t.Fatalf("group host collaboration = %s/%d", task.CollaborationMode, task.MaxAgents)
	}
	for _, id := range []string{task.RuntimeConfigSnapshotID, turn.RuntimeConfigSnapshotID} {
		snapshot, err := fixture.database.RuntimeSnapshot(fixture.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if snapshot.WorkspaceID != wantWorkspace || !strings.Contains(snapshot.PermissionsJSON, `"filesystem":"read-only"`) ||
			!strings.Contains(snapshot.PermissionsJSON, `"approval":"never"`) {
			t.Fatalf("snapshot %s workspace=%s permissions=%s", id, snapshot.WorkspaceID, snapshot.PermissionsJSON)
		}
	}
	hosted, err := fixture.database.TaskChannelHosted(fixture.ctx, task.ID, task.ProjectID)
	if err != nil || !hosted {
		t.Fatalf("group host is no longer channel hosted: hosted=%v err=%v", hosted, err)
	}
	call := AgentCallContext{Task: task, Turn: turn}
	if fixture.service.AgentKnowledgeMCPAllowed(fixture.ctx, call) {
		t.Fatal("group host mounts aha2_knowledge")
	}
	if fixture.service.AgentWorkspaceMCPAllowed(fixture.ctx, call) {
		t.Fatal("group host mounts aha2_workspace")
	}
	if fixture.service.AgentCollabMCPAllowed(fixture.ctx, call) {
		t.Fatal("group host mounts aha2_collab")
	}
}

// A Workspace change saved while a Turn runs never touches that Turn. The next
// Turn moves the host Task onto the selected Workspace before it starts, with
// read-only/never/single kept, the old backend session retired, the Task still
// channel hosted and the knowledge, workspace and collaboration MCP domains
// still closed. Switching back to "none" returns it to the channel Workspace.
func TestChannelGroupHostSwitchesWorkspaceOnTheNextTurn(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	task := groupHostTask(t, fixture, "")
	hostGroupConversation(t, fixture, "oc_switch", task.ID)
	running := groupTurn(t, fixture, task, domain.TurnRunning)
	session := domain.BackendSession{
		ID: domain.NewID("session"), TaskID: task.ID, AgentID: "main", WorkspaceID: task.WorkspaceID,
		Backend: "codex", ModelID: fixture.model.ID, Status: "active", CreatedAt: time.Now().UTC(), LastUsedAt: time.Now().UTC(),
	}
	if err := fixture.database.UpsertBackendSession(fixture.ctx, session); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.SetChannelGroupAccess(fixture.ctx, fixture.instance.ID, fixture.owner.ID, "oc_switch", "workspace-channel-vault", true, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	// Saving never touches the running Turn or the Task under it.
	stored, err := fixture.database.Task(fixture.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	runningAfter, err := fixture.database.Turn(fixture.ctx, running.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.WorkspaceID != fixture.instance.HostWorkspaceID || runningAfter.RuntimeConfigSnapshotID != running.RuntimeConfigSnapshotID || runningAfter.Status != domain.TurnRunning {
		t.Fatalf("running Turn was disturbed: task workspace=%s turn=%#v", stored.WorkspaceID, runningAfter)
	}
	if _, err := fixture.database.ReusableBackendSession(fixture.ctx, task.ID, "main", task.WorkspaceID, "codex", fixture.model.ID, 0, "", ""); err != nil {
		t.Fatalf("running Turn lost its backend session: %v", err)
	}

	finishGroupTurn(t, fixture, running)
	if _, err := fixture.database.ReusableBackendSession(fixture.ctx, task.ID, "main", task.WorkspaceID, "codex", fixture.model.ID, 0, "", ""); err != nil {
		t.Fatalf("finished Turn closed its backend session before the switch: %v", err)
	}
	next := groupTurn(t, fixture, task, domain.TurnPreparing)
	if err := fixture.service.prepareChannelGroupHostTurn(fixture.ctx, &task, &next); err != nil {
		t.Fatal(err)
	}
	assertGroupHostRedLines(t, fixture, task, next, "workspace-channel-vault")
	sessions, err := fixture.database.ListBackendSessionsForAgent(fixture.ctx, task.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range sessions {
		if item.Status == "active" {
			t.Fatalf("old backend session survived the workspace switch: %#v", item)
		}
	}
	finished, err := fixture.database.Turn(fixture.ctx, running.ID)
	if err != nil {
		t.Fatal(err)
	}
	if finished.RuntimeConfigSnapshotID != running.RuntimeConfigSnapshotID {
		t.Fatal("historical Turn snapshot was rewritten")
	}

	// Knowledge follows the latest access row on every read.
	conversationID := groupConversationID(t, fixture, "oc_switch")
	if !knowledgeEntryIDs(groupEntries(t, fixture, conversationID))["knowledge_pet_note"] {
		t.Fatal("group knowledge did not follow the saved access")
	}

	// Back to "none": the next Turn returns to the channel Workspace.
	finishGroupTurn(t, fixture, next)
	if _, err := fixture.database.SetChannelGroupAccess(fixture.ctx, fixture.instance.ID, fixture.owner.ID, "oc_switch", "", false, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	third := groupTurn(t, fixture, task, domain.TurnPreparing)
	if err := fixture.service.prepareChannelGroupHostTurn(fixture.ctx, &task, &third); err != nil {
		t.Fatal(err)
	}
	assertGroupHostRedLines(t, fixture, task, third, fixture.instance.HostWorkspaceID)
	if entries := groupEntries(t, fixture, conversationID); len(entries) != 0 {
		t.Fatalf("group still reads knowledge after access was cleared: %#v", entries)
	}
}

// A saved Workspace that is no longer valid sends the host Task back to the
// channel Workspace instead of keeping or widening access.
func TestChannelGroupHostFailsClosedToChannelWorkspace(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	task := groupHostTask(t, fixture, "workspace-channel-vault")
	first := groupTurn(t, fixture, task, domain.TurnRunning)
	assertGroupHostRedLines(t, fixture, task, first, "workspace-channel-vault")
	finishGroupTurn(t, fixture, first)
	hostGroupConversation(t, fixture, "oc_invalid", task.ID)
	if _, err := fixture.database.SetChannelGroupAccess(fixture.ctx, fixture.instance.ID, fixture.owner.ID, "oc_invalid", "workspace-does-not-exist", true, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	turn := groupTurn(t, fixture, task, domain.TurnPreparing)
	if err := fixture.service.prepareChannelGroupHostTurn(fixture.ctx, &task, &turn); err != nil {
		t.Fatal(err)
	}
	assertGroupHostRedLines(t, fixture, task, turn, fixture.instance.HostWorkspaceID)
}

// Only a channel group host may run in another Project's Workspace, and only
// read-only, never-approve and single-Agent.
func TestCreateTaskGroupWorkspaceGate(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	base := CreateTaskInput{
		ProjectID: fixture.hostProject.ID, WorkspaceID: "workspace-channel-vault", Title: "group", Request: "group",
		ModelID: fixture.model.ID, StartMode: "manual", Isolation: "inplace", Filesystem: "read-only", Approval: "never",
		CollaborationMode: "single", MaxAgents: 1, AllowSystemProject: true, ChannelGroupWorkspace: true,
	}
	cases := map[string]func(*CreateTaskInput){
		"without the group flag": func(input *CreateTaskInput) { input.ChannelGroupWorkspace = false },
		"writable":               func(input *CreateTaskInput) { input.Filesystem = "workspace-write" },
		"approval":               func(input *CreateTaskInput) { input.Approval = "on-request" },
		"collaboration":          func(input *CreateTaskInput) { input.CollaborationMode = "auto"; input.MaxAgents = 3 },
		"not a channel project":  func(input *CreateTaskInput) { input.ProjectID = fixture.legacyProject.ID },
		"missing workspace":      func(input *CreateTaskInput) { input.WorkspaceID = "workspace-does-not-exist" },
	}
	for name, mutate := range cases {
		input := base
		mutate(&input)
		if _, err := fixture.service.CreateTask(fixture.ctx, input); err == nil {
			t.Fatalf("%s: cross-project group Task was accepted", name)
		}
	}
	task, err := fixture.service.CreateTask(fixture.ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if task.ProjectID != fixture.hostProject.ID || task.WorkspaceID != "workspace-channel-vault" {
		t.Fatalf("group host Task = %s/%s", task.ProjectID, task.WorkspaceID)
	}
}

func groupConversationID(t *testing.T, fixture *channelKnowledgeFixture, chatID string) string {
	t.Helper()
	conversation, err := fixture.database.PreferredChannelGroupConversation(fixture.ctx, "channel-endpoint-group", chatID)
	if err != nil {
		t.Fatal(err)
	}
	return conversation.ID
}

// Deleting the business Workspace a group host reads keeps the host Task: it
// moves back to the channel Workspace (historical Turn snapshots included), the
// group's access is reset to the default, and the Task stays read-only.
func TestDeletingGroupWorkspaceReleasesHostTask(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	task := groupHostTask(t, fixture, "workspace-channel-legacy")
	hostGroupConversation(t, fixture, "oc_release", task.ID)
	if _, err := fixture.database.SetChannelGroupAccess(fixture.ctx, fixture.instance.ID, fixture.owner.ID, "oc_release", "workspace-channel-legacy", true, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	turn := groupTurn(t, fixture, task, domain.TurnRunning)

	// A running Turn blocks the move outright.
	if _, err := fixture.database.MoveChannelGroupHostWorkspace(fixture.ctx, task.ID, "", fixture.instance.HostWorkspaceID, time.Now().UTC()); err == nil {
		t.Fatal("group host moved under a running Turn")
	}
	finishGroupTurn(t, fixture, turn)

	if err := fixture.database.DeleteWorkspaceWithSyncTombstone(fixture.ctx, "workspace-channel-legacy"); err != nil {
		t.Fatal(err)
	}
	stored, err := fixture.database.Task(fixture.ctx, task.ID)
	if err != nil {
		t.Fatalf("workspace delete removed the group host Task: %v", err)
	}
	historical, err := fixture.database.Turn(fixture.ctx, turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertGroupHostRedLines(t, fixture, stored, historical, fixture.instance.HostWorkspaceID)
	access, err := fixture.database.ChannelGroupAccess(fixture.ctx, fixture.instance.ID, "oc_release")
	if err != nil || access.WorkspaceID != "" || access.KnowledgeEnabled {
		t.Fatalf("access after delete = %+v err=%v", access, err)
	}
}

// A group continuation lives in the channel Project and is bound as a Task
// route; it still answers the group, so its knowledge follows the group's
// access. A group bound to an ordinary Task and every private-chat route keep
// their own rules.
func TestChannelKnowledgeScopedForGroupContinuation(t *testing.T) {
	fixture := newChannelKnowledgeFixture(t)
	hostTask := groupHostTask(t, fixture, "")
	ordinary, _ := fixture.runningTurn(t, fixture.legacyProject, "workspace-channel-legacy")
	route := func(mode, endpoint string) map[string]any {
		return map[string]any{"endpoint": endpoint, "route": map[string]any{"mode": mode}}
	}
	cases := []struct {
		name    string
		task    domain.Task
		context map[string]any
		want    bool
	}{
		{"no channel input", ordinary, nil, false},
		{"group host", hostTask, route("group_qa", domain.ChannelEndpointGroupDigitalHuman), true},
		{"group continuation route", hostTask, route("task_route", domain.ChannelEndpointGroupDigitalHuman), true},
		{"group bound to ordinary Task", ordinary, route("task_route", domain.ChannelEndpointGroupDigitalHuman), false},
		{"private chat bound to Task", ordinary, route("task_route", domain.ChannelEndpointAssistantDM), false},
	}
	for _, testCase := range cases {
		if got := fixture.service.channelKnowledgeScoped(fixture.ctx, testCase.task, testCase.context); got != testCase.want {
			t.Fatalf("%s: scoped=%v want %v", testCase.name, got, testCase.want)
		}
	}
}
