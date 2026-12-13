package channel

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestHandoffTaskChannelRouteCopiesContactsAndPreservesSingleActiveTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	application := app.NewService(database, nil, nil)
	service := New(Config{Store: database, App: application, DataDir: dataDir})
	now := time.Now().UTC()
	if err := database.CreateOwner(ctx, domain.Owner{
		ID: "owner-clone", Username: "clone", PasswordHash: "hash", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	project := domain.Project{ID: "clone-channel-project", Name: "Clone", DefaultWorkspaceID: "clone-channel-workspace", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: project.DefaultWorkspaceID, ProjectID: project.ID, Name: "Local", Locality: "local",
		Transport: "native", RootPath: dataDir, Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateWorkspace(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	provider := domain.Provider{ID: "clone-channel-provider", Name: "Clone", CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertProvider(ctx, provider); err != nil {
		t.Fatal(err)
	}
	env := domain.EnvGroup{
		ID: "clone-channel-env", Name: "Clone", ProviderID: provider.ID, Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertEnvGroup(ctx, env); err != nil {
		t.Fatal(err)
	}
	model := domain.Model{
		ID: "clone-channel-model", DisplayName: "Clone", ProviderID: provider.ID, Backend: "stub",
		WireModel: "stub", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateRuntimeSnapshot(ctx, domain.RuntimeConfigSnapshot{
		ID: "clone-channel-runtime", WorkspaceID: workspace.ID, Backend: model.Backend, ModelID: model.ID,
		WireModel: model.WireModel, EnvGroupID: env.ID, EnvGroupRevision: env.Revision,
		PermissionsJSON: "{}", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	createTask := func(id string) {
		t.Helper()
		if err := database.CreateTask(ctx, domain.Task{
			ID: id, ProjectID: project.ID, WorkspaceID: workspace.ID, Title: id, OriginalRequest: "request",
			CurrentGoal: "request", Status: domain.TaskActive, RuntimeConfigSnapshotID: "clone-channel-runtime",
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	createTask("clone-channel-source")
	createTask("clone-channel-target")

	plugin := domain.ChannelPlugin{
		ID: "clone-channel-plugin", ProviderKey: "feishu", DisplayName: "Feishu", ManifestVersion: 1, PackageVersion: "1",
		ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now,
	}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	hostProject := domain.Project{ID: "clone-channel-host-project", Name: "Channel", ProjectType: "channel", DefaultWorkspaceID: "clone-channel-host-workspace", CreatedAt: now, UpdatedAt: now}
	hostWorkspace := domain.Workspace{
		ID: hostProject.DefaultWorkspaceID, ProjectID: hostProject.ID, Name: "Channel", Locality: "local",
		Transport: "native", RootPath: dataDir, Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	instance := domain.ChannelInstance{
		ID: "clone-channel-instance", PluginID: plugin.ID, OwnerID: "owner-clone", RuntimeDeviceID: "local",
		Name: "Team", Status: "ready", Revision: 1, HostProjectID: hostProject.ID, HostWorkspaceID: hostWorkspace.ID,
		Config: map[string]any{"operation_scope_mode": "all"}, CreatedAt: now, UpdatedAt: now,
	}
	endpoint := domain.ChannelEndpoint{
		ID: "clone-channel-endpoint", InstanceID: instance.ID, Kind: domain.ChannelEndpointGroupDigitalHuman,
		Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateChannelInstanceWithHost(ctx, hostProject, hostWorkspace, instance, []domain.ChannelEndpoint{endpoint}); err != nil {
		t.Fatal(err)
	}
	conversation := domain.ChannelConversation{
		ID: "clone-channel-conversation", InstanceID: instance.ID, EndpointID: endpoint.ID, ScopeKeyVersion: 2,
		ScopeKey: "scope", ExternalChatID: "chat", DisplayName: "Group", HostTaskID: "clone-channel-source",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateChannelConversation(ctx, conversation, domain.ChannelSession{
		ID: "clone-channel-session", ConversationID: conversation.ID, Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureConversationHostSubscription(ctx, instance.ID, conversation.ID, conversation.HostTaskID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ActivateOwnerChannelTaskRoute(ctx, instance.ID, conversation.ID, "clone-channel-source", now); err != nil {
		t.Fatal(err)
	}
	participant, err := database.UpsertChannelParticipant(ctx, domain.ChannelIdentityLink{
		ID: "clone-channel-participant", InstanceID: instance.ID, ExternalUserID: "user-1",
		Role: "participant", DisplayName: "Builder", Status: "active", LinkedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertChannelConversationMember(ctx, conversation.ID, participant.ID, false, now); err != nil {
		t.Fatal(err)
	}
	if err := database.ReplaceTaskChannelContacts(ctx, "clone-channel-source", instance.ID, conversation.ID, []store.TaskChannelContactInput{
		{IdentityLinkID: participant.ID, CollaborationRole: "firmware"},
	}, now); err != nil {
		t.Fatal(err)
	}

	// A second group on the source Task: without a selection the handoff
	// moves nothing instead of picking one, and a selection moves only the
	// chosen group.
	second := domain.ChannelConversation{
		ID: "clone-channel-second", InstanceID: instance.ID, EndpointID: endpoint.ID, ScopeKeyVersion: 2,
		ScopeKey: "scope-second", ExternalChatID: "chat-second", DisplayName: "Group",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateChannelConversation(ctx, second, domain.ChannelSession{
		ID: "clone-channel-second-session", ConversationID: second.ID, Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ActivateOwnerChannelTaskRoute(ctx, instance.ID, second.ID, "clone-channel-source", now); err != nil {
		t.Fatal(err)
	}
	if moved, err := service.HandoffTaskChannelRoute(ctx, instance.OwnerID, "clone-channel-source", "clone-channel-target", nil, nil); !isRouteError(err, store.ChannelRouteErrorTargetRequired) || len(moved) != 0 {
		t.Fatalf("unselected handoff moved=%#v err=%v", moved, err)
	}
	// One stale name in the selection refuses the whole handoff before any
	// group moves, and the check alone moves nothing either.
	if _, err := service.ValidateTaskChannelHandoff(ctx, instance.OwnerID, "clone-channel-source", []string{conversation.ID, "clone-channel-gone"}, nil); !isRouteError(err, store.ChannelRouteErrorTargetInvalid) {
		t.Fatalf("stale selection check err=%v", err)
	}
	if moved, err := service.HandoffTaskChannelRoute(ctx, instance.OwnerID, "clone-channel-source", "clone-channel-target", []string{conversation.ID, "clone-channel-gone"}, nil); !isRouteError(err, store.ChannelRouteErrorTargetInvalid) || len(moved) != 0 {
		t.Fatalf("stale selection moved=%#v err=%v", moved, err)
	}
	picks, err := service.ValidateTaskChannelHandoff(ctx, instance.OwnerID, "clone-channel-source", []string{conversation.ID}, nil)
	if err != nil || len(picks) != 1 || picks[0].ConversationID != conversation.ID || picks[0].RouteID == "" {
		t.Fatalf("picks=%#v err=%v", picks, err)
	}
	// The route the Owner picked must still be the group's binding: a stale
	// route ID, or route IDs that do not pair with the groups, are refused.
	if _, err := service.ValidateTaskChannelHandoff(ctx, instance.OwnerID, "clone-channel-source", []string{conversation.ID}, []string{"channel_route_earlier"}); !isRouteError(err, store.ChannelRouteErrorRouteChanged) {
		t.Fatalf("stale route pick err=%v", err)
	}
	if moved, err := service.HandoffTaskChannelRoute(ctx, instance.OwnerID, "clone-channel-source", "clone-channel-target", []string{conversation.ID}, []string{"channel_route_earlier"}); !isRouteError(err, store.ChannelRouteErrorRouteChanged) || len(moved) != 0 {
		t.Fatalf("stale route handoff moved=%#v err=%v", moved, err)
	}
	if _, err := service.ValidateTaskChannelHandoff(ctx, instance.OwnerID, "clone-channel-source", []string{conversation.ID, second.ID}, []string{picks[0].RouteID}); !isRouteError(err, store.ChannelRouteErrorTargetInvalid) {
		t.Fatalf("unpaired route picks err=%v", err)
	}
	// The lists are read by one set of rules: a group named with spaces is
	// still checked against the route paired with it, and a blank item in a
	// group list is not read as the default choice.
	padded := []string{" " + conversation.ID + " "}
	if _, err := service.ValidateTaskChannelHandoff(ctx, instance.OwnerID, "clone-channel-source", padded, []string{"channel_route_earlier"}); !isRouteError(err, store.ChannelRouteErrorRouteChanged) {
		t.Fatalf("padded stale route pick err=%v", err)
	}
	if moved, err := service.HandoffTaskChannelRoute(ctx, instance.OwnerID, "clone-channel-source", "clone-channel-target", padded, []string{"channel_route_earlier"}); !isRouteError(err, store.ChannelRouteErrorRouteChanged) || len(moved) != 0 {
		t.Fatalf("padded stale route handoff moved=%#v err=%v", moved, err)
	}
	if moved, err := service.HandoffTaskChannelRoute(ctx, instance.OwnerID, "clone-channel-source", "clone-channel-target", []string{conversation.ID, "  "}, nil); !isRouteError(err, store.ChannelRouteErrorTargetInvalid) || len(moved) != 0 {
		t.Fatalf("blank group item handoff moved=%#v err=%v", moved, err)
	}
	if again, err := service.ValidateTaskChannelHandoff(ctx, instance.OwnerID, "clone-channel-source", padded, []string{" " + picks[0].RouteID}); err != nil || len(again) != 1 || again[0] != picks[0] {
		t.Fatalf("padded current pick=%#v err=%v", again, err)
	}
	if routes, err := database.ActiveChannelTaskRoutesForTask(ctx, "clone-channel-source"); err != nil || len(routes) != 2 {
		t.Fatalf("source routes after refused handoffs=%#v err=%v", routes, err)
	}
	moved, err := service.HandoffTaskChannelRoute(ctx, instance.OwnerID, "clone-channel-source", "clone-channel-target", []string{picks[0].ConversationID}, []string{picks[0].RouteID})
	if err != nil {
		t.Fatal(err)
	}
	if len(moved) != 1 || moved[0].TargetTaskID != "clone-channel-target" || moved[0].ConversationID != conversation.ID {
		t.Fatalf("moved=%#v", moved)
	}
	if kept, err := database.ActiveChannelTaskRouteForTask(ctx, "clone-channel-source"); err != nil || kept.ConversationID != second.ID {
		t.Fatalf("source kept route=%#v err=%v", kept, err)
	}
	contacts, err := database.TaskChannelContacts(ctx, "clone-channel-target", instance.ID, conversation.ID)
	if err != nil || len(contacts) != 1 || contacts[0].IdentityLinkID != participant.ID || contacts[0].CollaborationRole != "firmware" {
		t.Fatalf("target contacts=%#v err=%v", contacts, err)
	}
}
