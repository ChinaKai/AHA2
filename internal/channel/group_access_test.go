package channel

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// businessWorkspace adds an ordinary Project with one Workspace a group may
// read.
func businessWorkspace(t *testing.T, service *Service, id string) domain.Workspace {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	project := domain.Project{ID: "project-" + id, Name: "Biz " + id, ProjectType: "folder", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	if err := service.store.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	workspace := domain.Workspace{
		ID: "workspace-" + id, ProjectID: project.ID, Name: "main", Locality: "local", Transport: "native",
		RootPath: t.TempDir(), Health: "ready", AgentAPIMode: "auto", CreatedAt: now, UpdatedAt: now,
	}
	if err := service.store.CreateWorkspace(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	return workspace
}

func assertReadOnlyGroupHost(t *testing.T, service *Service, instance domain.ChannelInstance, taskID, wantWorkspace string) domain.Task {
	t.Helper()
	ctx := context.Background()
	task, err := service.store.Task(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.ProjectID != instance.HostProjectID || task.WorkspaceID != wantWorkspace {
		t.Fatalf("group host project/workspace = %s/%s, want %s/%s", task.ProjectID, task.WorkspaceID, instance.HostProjectID, wantWorkspace)
	}
	if task.CollaborationMode != "single" || task.MaxAgents != 1 {
		t.Fatalf("group host collaboration = %s/%d", task.CollaborationMode, task.MaxAgents)
	}
	snapshot, err := service.store.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.WorkspaceID != wantWorkspace || filesystemOf(snapshot.PermissionsJSON) != "read-only" || approvalOf(snapshot.PermissionsJSON) != "never" {
		t.Fatalf("group host snapshot workspace=%s permissions=%s", snapshot.WorkspaceID, snapshot.PermissionsJSON)
	}
	hosted, err := service.store.TaskChannelHosted(ctx, task.ID, task.ProjectID)
	if err != nil || !hosted {
		t.Fatalf("group host is not channel hosted: %v %v", hosted, err)
	}
	return task
}

// A group configured before it ever talked gets its host Task created in the
// selected business Workspace by its first message, read-only and still a
// channel-hosted Task.
func TestGroupAccessPreconfiguredBeforeFirstMessage(t *testing.T) {
	service, instance, claims := mediaTestService(t)
	ctx := context.Background()
	workspace := businessWorkspace(t, service, "pre")
	const chat = "oc_preconfigured"
	if _, err := service.SetGroupAccess(ctx, instance.OwnerID, instance.ID, chat, workspace.ID, true); !errors.Is(err, store.ErrChannelGroupUnknown) {
		t.Fatalf("unknown group access error = %v", err)
	}
	syncTestFeishuGroups(t, service, claims, chat)

	summaries, err := service.OwnerConversationSummaries(ctx, instance.OwnerID, instance.ID)
	if err != nil || len(summaries) != 1 || summaries[0].GroupAccess == nil {
		t.Fatalf("listed group has no access view: %+v %v", summaries, err)
	}
	if access := summaries[0].GroupAccess; access.WorkspaceID != "" || access.KnowledgeEnabled || access.ManagedByTask {
		t.Fatalf("new group does not default to zero access: %+v", access)
	}

	result, err := service.SetGroupAccess(ctx, instance.OwnerID, instance.ID, chat, workspace.ID, true)
	if err != nil || !result.Changed {
		t.Fatalf("save group access: %+v %v", result, err)
	}
	if result.Access.WorkspaceName != "main" || result.Access.ProjectID != "project-pre" || result.Access.ProjectName != "Biz pre" ||
		!result.Access.KnowledgeEnabled || !result.Access.WorkspaceAvailable {
		t.Fatalf("saved access view = %+v", result.Access)
	}
	summaries, err = service.OwnerConversationSummaries(ctx, instance.OwnerID, instance.ID)
	if err != nil || len(summaries) != 1 || summaries[0].GroupAccess == nil || summaries[0].GroupAccess.WorkspaceID != workspace.ID {
		t.Fatalf("summary did not show the saved access: %+v %v", summaries, err)
	}

	conversation := startFeishuMentionHost(t, service, instance, claims, chat, time.Now().UTC())
	assertReadOnlyGroupHost(t, service, instance, conversation.HostTaskID, workspace.ID)
	turns, err := service.store.ListTurns(ctx, conversation.HostTaskID)
	if err != nil || len(turns) == 0 {
		t.Fatalf("first message did not start a Turn: %v %v", turns, err)
	}
	snapshot, err := service.store.RuntimeSnapshot(ctx, turns[0].RuntimeConfigSnapshotID)
	if err != nil || snapshot.WorkspaceID != workspace.ID || filesystemOf(snapshot.PermissionsJSON) != "read-only" {
		t.Fatalf("first Turn snapshot = %+v %v", snapshot, err)
	}

	// The next message reuses the same host Task: it is not replaced because
	// it now runs outside the channel Workspace.
	waitForTaskTurnsTerminal(t, service, conversation.HostTaskID)
	followUp := domain.ChannelInboundEnvelope{
		SchemaVersion: 1, InstanceID: instance.ID, EventType: "message", ChatType: "group",
		ExternalChatID: chat, ChatDisplayName: "回归测试群", ExternalSenderID: "ou_human",
		ExternalEventID: "follow-" + chat, ExternalMessageID: "om_follow-" + chat, Content: "again",
		MentionedBot: true, SenderType: "user", OccurredAt: time.Now().UTC(),
	}
	if _, _, err := service.ReceiveInbound(ctx, claims, followUp); err != nil {
		t.Fatal(err)
	}
	if err := service.processInboundBatch(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := service.store.ChannelConversation(ctx, conversation.ID)
	if err != nil || after.HostTaskID != conversation.HostTaskID {
		t.Fatalf("follow-up replaced the group host: before=%s after=%+v err=%v", conversation.HostTaskID, after, err)
	}
	waitForTaskTurnsTerminal(t, service, conversation.HostTaskID)
	if turns, err := service.store.ListTurns(ctx, conversation.HostTaskID); err != nil || len(turns) < 2 {
		t.Fatalf("follow-up did not reach the host Task: %d turns err=%v", len(turns), err)
	}

	// An unconfigured group of the same instance still starts in the
	// channel's own empty Workspace.
	other := startFeishuMentionHost(t, service, instance, claims, "oc_unconfigured", time.Now().UTC())
	assertReadOnlyGroupHost(t, service, instance, other.HostTaskID, instance.ExecutionWorkspaceID())
}

// The server refuses knowledge without a Workspace, Workspaces a group may not
// read, malformed chats and another owner; nothing is saved.
func TestGroupAccessValidation(t *testing.T) {
	service, instance, claims := mediaTestService(t)
	ctx := context.Background()
	workspace := businessWorkspace(t, service, "valid")
	const chat = "oc_validation"
	syncTestFeishuGroups(t, service, claims, chat)
	cases := []struct {
		name, owner, chat, workspace string
		knowledge                    bool
		want                         error
	}{
		{"knowledge without workspace", instance.OwnerID, chat, "", true, ErrGroupKnowledgeNeedsWorkspace},
		{"channel workspace", instance.OwnerID, chat, instance.HostWorkspaceID, false, app.ErrChannelGroupWorkspaceInvalid},
		{"missing workspace", instance.OwnerID, chat, "workspace-missing", true, app.ErrChannelGroupWorkspaceInvalid},
		{"malformed chat", instance.OwnerID, "not-a-chat", workspace.ID, false, ErrGroupChatInvalid},
	}
	for _, testCase := range cases {
		if _, err := service.SetGroupAccess(ctx, testCase.owner, instance.ID, testCase.chat, testCase.workspace, testCase.knowledge); !errors.Is(err, testCase.want) {
			t.Fatalf("%s: error = %v, want %v", testCase.name, err, testCase.want)
		}
	}
	if _, err := service.SetGroupAccess(ctx, "another-owner", instance.ID, chat, workspace.ID, false); err == nil {
		t.Fatal("another owner changed the group access")
	}
	access, err := service.store.ChannelGroupAccess(ctx, instance.ID, chat)
	if err != nil || access.WorkspaceID != "" || access.KnowledgeEnabled {
		t.Fatalf("refused saves changed access: %+v %v", access, err)
	}
}

// A group bound to an ordinary Task is run by that Task: its access is shown
// as managed and cannot be changed, and the Task keeps its own Workspace.
func TestGroupAccessRefusedForGroupBoundToOrdinaryTask(t *testing.T) {
	service, instance, claims := mediaTestService(t)
	ctx := context.Background()
	workspace := businessWorkspace(t, service, "bound")
	const chat = "oc_bound_task"
	host := startFeishuMentionHost(t, service, instance, claims, chat, time.Now().UTC())
	task, err := service.application.CreateTask(ctx, app.CreateTaskInput{
		ProjectID: "project-bound", WorkspaceID: workspace.ID, Title: "Ordinary", Request: "Ordinary",
		Isolation: "inplace", Backend: "stub", ModelID: "model-stub", Filesystem: "workspace-write", Approval: "never",
		CollaborationMode: "single", MaxAgents: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.store.ActivateOwnerChannelTaskRoute(ctx, instance.ID, host.ID, task.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := service.SetGroupAccess(ctx, instance.OwnerID, instance.ID, chat, workspace.ID, true); !errors.Is(err, ErrGroupManagedByTask) {
		t.Fatalf("bound group access error = %v", err)
	}
	summaries, err := service.OwnerConversationSummaries(ctx, instance.OwnerID, instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range summaries {
		if item.ID == host.ID {
			found = true
			if item.GroupAccess == nil || !item.GroupAccess.ManagedByTask {
				t.Fatalf("bound group is not shown as managed: %+v", item.GroupAccess)
			}
		}
	}
	if !found {
		t.Fatalf("bound group missing from summaries: %+v", summaries)
	}
	if _, err := service.store.ChannelGroupHostForTask(ctx, task.ID); err == nil {
		t.Fatal("an ordinary bound Task was treated as a group host")
	}
	stored, err := service.store.Task(ctx, task.ID)
	if err != nil || stored.WorkspaceID != workspace.ID || stored.ProjectID != "project-bound" {
		t.Fatalf("ordinary Task changed: %+v %v", stored, err)
	}
}

// A finished group host continues in a new channel Task that runs where the
// group's access points now, read-only and single-Agent.
func TestGroupContinuationUsesLatestWorkspace(t *testing.T) {
	service, instance, claims := mediaTestService(t)
	ctx := context.Background()
	workspace := businessWorkspace(t, service, "continue")
	const chat = "oc_continuation"
	host := startFeishuMentionHost(t, service, instance, claims, chat, time.Now().UTC())
	waitForTaskTurnsTerminal(t, service, host.HostTaskID)
	if _, err := service.SetGroupAccess(ctx, instance.OwnerID, instance.ID, chat, workspace.ID, false); err != nil {
		t.Fatal(err)
	}
	finished, err := service.store.Task(ctx, host.HostTaskID)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.store.UpdateTaskStatus(ctx, finished.ID, finished.Status, domain.TaskCompleted, time.Now().UTC().Format(time.RFC3339Nano), ""); err != nil {
		t.Fatal(err)
	}
	envelope := domain.ChannelInboundEnvelope{
		SchemaVersion: 1, InstanceID: instance.ID, EventType: "message", ChatType: "group",
		ExternalChatID: chat, ChatDisplayName: "回归测试群", ExternalSenderID: "ou_human",
		ExternalEventID: "continue-" + chat, ExternalMessageID: "om_continue-" + chat, Content: "again",
		MentionedBot: true, SenderType: "user", OccurredAt: time.Now().UTC(),
	}
	if _, _, err := service.ReceiveInbound(ctx, claims, envelope); err != nil {
		t.Fatal(err)
	}
	if err := service.processInboundBatch(ctx); err != nil {
		t.Fatal(err)
	}
	route, err := service.store.ActiveChannelTaskRoute(ctx, host.ID)
	if err != nil || route.TargetTaskID == finished.ID {
		t.Fatalf("finished group host was not continued: route=%+v err=%v", route, err)
	}
	continuation := assertReadOnlyGroupHost(t, service, instance, route.TargetTaskID, workspace.ID)
	if continuation.Isolation != "inplace" || continuation.TaskBranch != "" {
		t.Fatalf("group continuation isolation=%s branch=%s", continuation.Isolation, continuation.TaskBranch)
	}
	groupHost, err := service.store.ChannelGroupHostForTask(ctx, continuation.ID)
	if err != nil || groupHost.ChatID != chat {
		t.Fatalf("continuation is not the group's host: %+v %v", groupHost, err)
	}
}

func waitForTaskTurnsTerminal(t *testing.T, service *Service, taskID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		turns, err := service.store.ListTurns(context.Background(), taskID)
		if err != nil {
			t.Fatal(err)
		}
		done := len(turns) > 0
		for _, turn := range turns {
			done = done && turn.Status.Terminal()
		}
		if done {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("turns of %s did not finish", taskID)
}
