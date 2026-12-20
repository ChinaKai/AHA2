package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type multiGroupFixture struct {
	ctx                  context.Context
	database             *Store
	path                 string
	now                  time.Time
	instanceA, instanceB domain.ChannelInstance
	groupA1, groupA2     domain.ChannelConversation // same instance, same name
	groupB1              domain.ChannelConversation // other instance, same name
	privateA, privateB   domain.ChannelConversation // Owner private chats of instances A and B
	taskOne, taskTwo     domain.Task
}

func newMultiGroupFixture(t *testing.T) *multiGroupFixture {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	database, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	now := time.Now().UTC()
	f := &multiGroupFixture{ctx: ctx, database: database, path: path, now: now}
	f.taskOne = createStoreTestTask(t, database)
	f.taskTwo = createStoreTestTask(t, database)
	if err := database.CreateOwner(ctx, domain.Owner{ID: "multi-owner", Username: "multi-owner", PasswordHash: "hash", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{
		ID: domain.NewID("plugin"), ProviderKey: "feishu", DisplayName: "Feishu",
		ManifestVersion: 1, PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1,
		InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now,
	}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	makeInstance := func(name string) (domain.ChannelInstance, domain.ChannelEndpoint, domain.ChannelEndpoint) {
		hostProject := domain.Project{
			ID: domain.NewID("project"), Name: name, ProjectType: "channel",
			DefaultWorkspaceID: domain.NewID("workspace"), KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now,
		}
		hostWorkspace := domain.Workspace{
			ID: hostProject.DefaultWorkspaceID, ProjectID: hostProject.ID, Name: name,
			Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
		}
		instance := domain.ChannelInstance{
			ID: domain.NewID("instance"), PluginID: plugin.ID, OwnerID: "multi-owner",
			RuntimeDeviceID: "local", Name: name, Status: "ready", Revision: 1,
			HostProjectID: hostProject.ID, HostWorkspaceID: hostWorkspace.ID,
			Config: map[string]any{}, CreatedAt: now, UpdatedAt: now,
		}
		group := domain.ChannelEndpoint{ID: domain.NewID("endpoint"), InstanceID: instance.ID, Kind: domain.ChannelEndpointGroupDigitalHuman, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now}
		private := domain.ChannelEndpoint{ID: domain.NewID("endpoint"), InstanceID: instance.ID, Kind: domain.ChannelEndpointAssistantDM, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now}
		if err := database.CreateChannelInstanceWithHost(ctx, hostProject, hostWorkspace, instance, []domain.ChannelEndpoint{group, private}); err != nil {
			t.Fatal(err)
		}
		return instance, group, private
	}
	makeConversation := func(instance domain.ChannelInstance, endpoint domain.ChannelEndpoint, scope, name, mode string) domain.ChannelConversation {
		conversation := domain.ChannelConversation{
			ID: domain.NewID("conversation"), InstanceID: instance.ID, EndpointID: endpoint.ID,
			ScopeKeyVersion: 2, ScopeKey: scope, ExternalChatID: "oc_" + scope,
			DisplayName: name, Status: "active", CreatedAt: now, UpdatedAt: now,
		}
		if err := database.CreateChannelConversation(ctx, conversation, domain.ChannelSession{
			ID: domain.NewID("session"), ConversationID: conversation.ID, Generation: 1, Mode: mode, Status: "active", StartedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		return conversation
	}
	var groupA, privateA, groupB, privateB domain.ChannelEndpoint
	f.instanceA, groupA, privateA = makeInstance("飞书 A")
	f.instanceB, groupB, privateB = makeInstance("飞书 B")
	f.groupA1 = makeConversation(f.instanceA, groupA, "a1", "研发群", "group_qa")
	f.groupA2 = makeConversation(f.instanceA, groupA, "a2", "研发群", "group_qa")
	f.groupB1 = makeConversation(f.instanceB, groupB, "b1", "研发群", "group_qa")
	f.privateA = makeConversation(f.instanceA, privateA, "dm", "", "assistant")
	f.privateB = makeConversation(f.instanceB, privateB, "dm-b", "", "assistant")
	return f
}

func (f *multiGroupFixture) bind(t *testing.T, input ChannelRouteBindInput) (ChannelRouteBindResult, error) {
	t.Helper()
	if input.OwnerID == "" {
		input.OwnerID = "multi-owner"
	}
	return f.database.BindOwnerChannelTaskRoute(f.ctx, input, f.now)
}

func requireRouteError(t *testing.T, err error, code string) *ChannelRouteError {
	t.Helper()
	routeErr, ok := IsChannelRouteError(err)
	if !ok || routeErr.Code != code {
		t.Fatalf("err=%v, want %s", err, code)
	}
	return routeErr
}

func activeRouteConversations(t *testing.T, f *multiGroupFixture, taskID string) []string {
	t.Helper()
	routes, err := f.database.ActiveChannelTaskRoutesForTask(f.ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(routes))
	for _, route := range routes {
		out = append(out, route.ConversationID)
	}
	return out
}

func TestMultiGroupBindKeepsOtherGroupsAndRefusesToGuessTargets(t *testing.T) {
	f := newMultiGroupFixture(t)
	first, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupA1.ID, RequireSharedContextAck: true})
	if err != nil || first.Route.ConversationID != f.groupA1.ID {
		t.Fatalf("first bind=%#v err=%v", first, err)
	}
	// A legacy single-route Task still resolves without a target.
	if route, err := f.database.ActiveChannelTaskRouteForTask(f.ctx, f.taskOne.ID); err != nil || route.ID != first.Route.ID {
		t.Fatalf("single route fallback=%#v err=%v", route, err)
	}
	// Same name, same instance: still a different group, and the second one
	// needs the shared-context acknowledgement.
	routeErr := requireRouteError(t, func() error {
		_, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupA2.ID, RequireSharedContextAck: true})
		return err
	}(), ChannelRouteErrorSharedContext)
	if routeErr.Message != ChannelSharedContextNotice || len(routeErr.Targets) != 1 || routeErr.Targets[0].ConversationID != f.groupA1.ID {
		t.Fatalf("shared context refusal=%#v", routeErr)
	}
	if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupA2.ID, RequireSharedContextAck: true, SharedContextAcknowledged: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupB1.ID, RequireSharedContextAck: true, SharedContextAcknowledged: true}); err != nil {
		t.Fatal(err)
	}
	again, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupA1.ID, RequireSharedContextAck: true})
	if err != nil || !again.Unchanged || again.Route.ID != first.Route.ID {
		t.Fatalf("repeat bind=%#v err=%v", again, err)
	}
	got := activeRouteConversations(t, f, f.taskOne.ID)
	if strings.Join(got, ",") != strings.Join([]string{f.groupA1.ID, f.groupA2.ID, f.groupB1.ID}, ",") {
		t.Fatalf("active routes=%v", got)
	}
	var subscriptions int
	if err := f.database.db.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM channel_subscriptions WHERE source_task_id=? AND kind='task_route' AND state='active'`, f.taskOne.ID).Scan(&subscriptions); err != nil || subscriptions != 3 {
		t.Fatalf("active subscriptions=%d err=%v", subscriptions, err)
	}

	if _, err := f.database.ActiveChannelTaskRouteForTask(f.ctx, f.taskOne.ID); err == nil {
		t.Fatal("several routes resolved without a target")
	}
	_, _, err = f.database.ResolveTaskChannelRoute(f.ctx, f.taskOne.ID, "", true)
	routeErr = requireRouteError(t, err, ChannelRouteErrorTargetRequired)
	if len(routeErr.Targets) != 3 || routeErr.Targets[0].InstanceName != "飞书 A" || routeErr.Targets[2].InstanceName != "飞书 B" {
		t.Fatalf("target list=%#v", routeErr.Targets)
	}
	_, _, err = f.database.ResolveTaskChannelRoute(f.ctx, f.taskOne.ID, f.privateA.ID, true)
	if routeErr := requireRouteError(t, err, ChannelRouteErrorTargetInvalid); !strings.Contains(routeErr.Message, "没有绑定") || len(routeErr.Targets) != 3 {
		t.Fatal(routeErr)
	}
	route, target, err := f.database.ResolveTaskChannelRoute(f.ctx, f.taskOne.ID, f.groupA2.ID, true)
	if err != nil || route.ConversationID != f.groupA2.ID || target.DisplayName != "研发群" || target.InstanceID != f.instanceA.ID {
		t.Fatalf("explicit target route=%#v target=%#v err=%v", route, target, err)
	}

	// Unbinding one group leaves the others and the Task alone.
	a2, _ := f.database.ActiveChannelTaskRoute(f.ctx, f.groupA2.ID)
	if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, a2.ID, f.taskOne.ID, f.now); err != nil {
		t.Fatal(err)
	}
	got = activeRouteConversations(t, f, f.taskOne.ID)
	if strings.Join(got, ",") != f.groupA1.ID+","+f.groupB1.ID {
		t.Fatalf("after unbind routes=%v", got)
	}
}

func TestMultiGroupTakeoverMovesOnlyTheNamedGroup(t *testing.T) {
	f := newMultiGroupFixture(t)
	for i, conversation := range []domain.ChannelConversation{f.groupA1, f.groupA2, f.groupB1} {
		if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: conversation.ID, SharedContextAcknowledged: i > 0, RequireSharedContextAck: true}); err != nil {
			t.Fatal(err)
		}
	}
	// The routes the Owner would pick from for a later handoff.
	selected := map[string]string{}
	for _, conversation := range []domain.ChannelConversation{f.groupA1, f.groupA2, f.groupB1} {
		route, err := f.database.ActiveChannelTaskRoute(f.ctx, conversation.ID)
		if err != nil {
			t.Fatal(err)
		}
		selected[conversation.ID] = route.ID
	}
	pick := func(conversations ...domain.ChannelConversation) []ChannelRouteHandoff {
		items := make([]ChannelRouteHandoff, 0, len(conversations))
		for _, conversation := range conversations {
			items = append(items, ChannelRouteHandoff{ConversationID: conversation.ID, RouteID: selected[conversation.ID]})
		}
		return items
	}
	member, err := f.database.UpsertChannelParticipant(f.ctx, domain.ChannelIdentityLink{
		ID: "takeover-member", InstanceID: f.instanceA.ID, ExternalUserID: "u-takeover", Role: "participant", DisplayName: "小李", Status: "active", LinkedAt: f.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpsertChannelConversationMember(f.ctx, f.groupA2.ID, member.ID, false, f.now); err != nil {
		t.Fatal(err)
	}
	if err := f.database.ReplaceTaskChannelContacts(f.ctx, f.taskOne.ID, f.instanceA.ID, f.groupA2.ID, []TaskChannelContactInput{{IdentityLinkID: member.ID, CollaborationRole: "测试"}}, f.now); err != nil {
		t.Fatal(err)
	}
	// The client saw the group as free; it is not, so the bind is refused.
	free := ""
	_, err = f.bind(t, ChannelRouteBindInput{TaskID: f.taskTwo.ID, ConversationID: f.groupA2.ID, ExpectedOccupantTaskID: &free})
	if routeErr := requireRouteError(t, err, ChannelRouteErrorOccupantChanged); routeErr.OccupantTaskID != f.taskOne.ID {
		t.Fatalf("occupant=%q", routeErr.OccupantTaskID)
	}
	stale := f.taskTwo.ID
	_, err = f.bind(t, ChannelRouteBindInput{TaskID: f.taskTwo.ID, ConversationID: f.groupA2.ID, ExpectedOccupantTaskID: &stale})
	requireRouteError(t, err, ChannelRouteErrorOccupantChanged)
	occupant := f.taskOne.ID
	moved, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskTwo.ID, ConversationID: f.groupA2.ID, ExpectedOccupantTaskID: &occupant, CopyContacts: true})
	if err != nil || moved.PreviousTaskID != f.taskOne.ID {
		t.Fatalf("takeover=%#v err=%v", moved, err)
	}
	if got := activeRouteConversations(t, f, f.taskOne.ID); strings.Join(got, ",") != f.groupA1.ID+","+f.groupB1.ID {
		t.Fatalf("source routes after takeover=%v", got)
	}
	if got := activeRouteConversations(t, f, f.taskTwo.ID); strings.Join(got, ",") != f.groupA2.ID {
		t.Fatalf("target routes after takeover=%v", got)
	}
	contacts, err := f.database.TaskChannelContacts(f.ctx, f.taskTwo.ID, f.instanceA.ID, f.groupA2.ID)
	if err != nil || len(contacts) != 1 || contacts[0].CollaborationRole != "测试" {
		t.Fatalf("copied contacts=%#v err=%v", contacts, err)
	}
	// A handoff of several groups is all or nothing: A2 no longer belongs
	// to the source, so A1 (listed first) must not move either.
	successor := createStoreTestTask(t, f.database)
	_, err = f.database.TransferOwnerChannelTaskRoutes(f.ctx, "multi-owner", f.taskOne.ID, successor.ID, pick(f.groupA1, f.groupA2), f.now)
	if refused := requireRouteError(t, err, ChannelRouteErrorRouteChanged); len(refused.Targets) != 1 || refused.Targets[0].ConversationID != f.groupA2.ID {
		t.Fatalf("partial handoff refusal=%#v", refused)
	}
	if got := activeRouteConversations(t, f, f.taskOne.ID); strings.Join(got, ",") != f.groupA1.ID+","+f.groupB1.ID {
		t.Fatalf("source routes after a refused handoff=%v", got)
	}
	if got := activeRouteConversations(t, f, successor.ID); len(got) != 0 {
		t.Fatalf("refused handoff moved %v", got)
	}
	// Naming a group twice (already moved) is refused the same way.
	if _, err := f.database.TransferOwnerChannelTaskRoutes(f.ctx, "multi-owner", f.taskOne.ID, successor.ID, pick(f.groupB1, f.groupB1), f.now); err == nil {
		t.Fatal("duplicate conversation in one handoff was accepted")
	}
	if got := activeRouteConversations(t, f, successor.ID); len(got) != 0 {
		t.Fatalf("refused duplicate handoff moved %v", got)
	}
	// A1 is unbound and bound to the same source Task again after it was
	// picked: the group is still the source's, but not the binding the Owner
	// chose, so the handoff is refused and B1 does not move either.
	if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, selected[f.groupA1.ID], f.taskOne.ID, f.now); err != nil {
		t.Fatal(err)
	}
	rebound, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupA1.ID, SharedContextAcknowledged: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.database.TransferOwnerChannelTaskRoutes(f.ctx, "multi-owner", f.taskOne.ID, successor.ID, pick(f.groupB1, f.groupA1), f.now)
	if refused := requireRouteError(t, err, ChannelRouteErrorRouteChanged); len(refused.Targets) != 1 || refused.Targets[0].ConversationID != f.groupA1.ID {
		t.Fatalf("rebind handoff refusal=%#v", refused)
	}
	if got := activeRouteConversations(t, f, successor.ID); len(got) != 0 {
		t.Fatalf("handoff after a same-Task rebind moved %v", got)
	}
	// A pick without a route ID cannot be checked and is refused too.
	if _, err := f.database.TransferOwnerChannelTaskRoutes(f.ctx, "multi-owner", f.taskOne.ID, successor.ID,
		[]ChannelRouteHandoff{{ConversationID: f.groupB1.ID}}, f.now); err == nil {
		t.Fatal("a handoff without the picked route was accepted")
	}
	selected[f.groupA1.ID] = rebound.Route.ID
	moved2, err := f.database.TransferOwnerChannelTaskRoutes(f.ctx, "multi-owner", f.taskOne.ID, successor.ID, pick(f.groupA1, f.groupB1), f.now)
	if err != nil || len(moved2) != 2 || moved2[0].ConversationID != f.groupA1.ID || moved2[1].ConversationID != f.groupB1.ID {
		t.Fatalf("handoff=%#v err=%v", moved2, err)
	}
	if got := activeRouteConversations(t, f, f.taskOne.ID); len(got) != 0 {
		t.Fatalf("source routes after handoff=%v", got)
	}
	if got := activeRouteConversations(t, f, f.taskTwo.ID); strings.Join(got, ",") != f.groupA2.ID {
		t.Fatalf("an unrelated Task's group moved: %v", got)
	}
}

// A Task holds the Owner private chat and groups together. Adding either
// kind keeps the other bound and asks for the shared-context acknowledgement;
// a second private chat (another instance) replaces only the first one.
func TestPrivateChatAndGroupsCoexistAndReplaceOnlyThePrivateChat(t *testing.T) {
	f := newMultiGroupFixture(t)
	a1, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupA1.ID, RequireSharedContextAck: true})
	if err != nil {
		t.Fatal(err)
	}
	// Private chat joining a Task with a group: shared context, nothing released.
	_, err = f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.privateA.ID, RequireSharedContextAck: true})
	if routeErr := requireRouteError(t, err, ChannelRouteErrorSharedContext); len(routeErr.Targets) != 1 || routeErr.Targets[0].RouteID != a1.Route.ID {
		t.Fatalf("private chat shared-context refusal targets=%#v", routeErr.Targets)
	}
	privateA, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.privateA.ID, RequireSharedContextAck: true, SharedContextAcknowledged: true})
	if err != nil || len(privateA.Released) != 0 {
		t.Fatalf("private chat with groups=%#v err=%v", privateA, err)
	}
	// Group joining a Task with a private chat and a group, both directions.
	_, err = f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupB1.ID, RequireSharedContextAck: true})
	if routeErr := requireRouteError(t, err, ChannelRouteErrorSharedContext); len(routeErr.Targets) != 2 {
		t.Fatalf("group shared-context refusal targets=%#v", routeErr.Targets)
	}
	b1, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupB1.ID, RequireSharedContextAck: true, SharedContextAcknowledged: true})
	if err != nil || len(b1.Released) != 0 {
		t.Fatalf("group with private chat=%#v err=%v", b1, err)
	}
	if got := strings.Join(activeRouteConversations(t, f, f.taskOne.ID), ","); got != f.groupA1.ID+","+f.privateA.ID+","+f.groupB1.ID {
		t.Fatalf("coexisting routes=%v", got)
	}
	// Idempotent repeat of the private chat keeps the same route.
	if again, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.privateA.ID, RequireSharedContextAck: true}); err != nil || !again.Unchanged || again.Route.ID != privateA.Route.ID {
		t.Fatalf("private repeat=%#v err=%v", again, err)
	}
	// Without a target, a send cannot guess between a private chat and groups.
	if _, _, err := f.database.ResolveTaskChannelRoute(f.ctx, f.taskOne.ID, "", false); err == nil {
		t.Fatal("a send without a target picked one of several conversations")
	} else if routeErr := requireRouteError(t, err, ChannelRouteErrorTargetRequired); len(routeErr.Targets) != 3 {
		t.Fatalf("target-required targets=%#v", routeErr.Targets)
	}
	if route, _, err := f.database.ResolveTaskChannelRoute(f.ctx, f.taskOne.ID, f.privateA.ID, false); err != nil || route.ID != privateA.Route.ID {
		t.Fatalf("explicit private target=%#v err=%v", route, err)
	}
	if _, _, err := f.database.ResolveTaskChannelRoute(f.ctx, f.taskOne.ID, f.privateA.ID, true); err == nil {
		t.Fatal("a group-only target accepted the private chat")
	} else if target := requireRouteError(t, err, ChannelRouteErrorTargetInvalid); !strings.Contains(target.Message, "仅支持群聊") || len(target.Targets) != 2 {
		t.Fatalf("unsupported private chat: %+v", target)
	}

	// A second private chat replaces only the first one.
	_, err = f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.privateB.ID, RequireSharedContextAck: true, SharedContextAcknowledged: true})
	if routeErr := requireRouteError(t, err, ChannelRouteErrorPrivateExclusive); len(routeErr.Targets) != 1 || routeErr.Targets[0].RouteID != privateA.Route.ID {
		t.Fatalf("second private chat refusal targets=%#v", routeErr.Targets)
	}
	// An older Web client's confirmation also lists the groups it expected
	// to release. It covers the old private chat, so the bind goes ahead, but
	// only the private chat is released.
	stale := []string{privateA.Route.ID, a1.Route.ID}
	replaced, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.privateB.ID, ReplaceExclusive: true, ConfirmedReleaseRouteIDs: &stale,
		RequireSharedContextAck: true, SharedContextAcknowledged: true})
	if err != nil || len(replaced.Released) != 1 || replaced.Released[0].ID != privateA.Route.ID {
		t.Fatalf("private chat replacement=%#v err=%v", replaced, err)
	}
	if got := strings.Join(activeRouteConversations(t, f, f.taskOne.ID), ","); got != f.groupA1.ID+","+f.groupB1.ID+","+f.privateB.ID {
		t.Fatalf("routes after replacing the private chat=%v", got)
	}
	// The groups kept their routes, subscriptions and sessions.
	for _, route := range []ChannelRouteBindResult{a1, b1} {
		var state, mode string
		if err := f.database.db.QueryRowContext(f.ctx, `SELECT sub.state,session.mode FROM channel_subscriptions sub
			JOIN channel_sessions session ON session.conversation_id=sub.conversation_id AND session.status='active'
			WHERE sub.route_id=? AND sub.kind='task_route'`, route.Route.ID).Scan(&state, &mode); err != nil || state != "active" || mode != "task_route" {
			t.Fatalf("group %s subscription=%q session=%q err=%v", route.Route.ConversationID, state, mode, err)
		}
	}
	var releasedState, releasedMode string
	if err := f.database.db.QueryRowContext(f.ctx, `SELECT route.state,session.mode FROM channel_task_routes route
		JOIN channel_sessions session ON session.conversation_id=route.conversation_id AND session.status='active'
		WHERE route.id=?`, privateA.Route.ID).Scan(&releasedState, &releasedMode); err != nil || releasedState != "superseded" || releasedMode != "assistant" {
		t.Fatalf("replaced private chat route=%q session=%q err=%v", releasedState, releasedMode, err)
	}
	// A confirmation that did not name the current private chat releases nothing.
	onlyGroups := []string{a1.Route.ID}
	_, err = f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.privateA.ID, ReplaceExclusive: true, ConfirmedReleaseRouteIDs: &onlyGroups,
		RequireSharedContextAck: true, SharedContextAcknowledged: true})
	requireRouteError(t, err, ChannelRouteErrorPrivateExclusive)
	if got := strings.Join(activeRouteConversations(t, f, f.taskOne.ID), ","); got != f.groupA1.ID+","+f.groupB1.ID+","+f.privateB.ID {
		t.Fatalf("refused switch changed routes=%v", got)
	}
}

// Taking the private chat or a group from another Task moves only that
// conversation: the previous Task keeps its other private chat or groups.
func TestPrivateChatTakeoverMovesOnlyThatConversation(t *testing.T) {
	f := newMultiGroupFixture(t)
	for _, conversationID := range []string{f.privateA.ID, f.groupA1.ID, f.groupA2.ID} {
		if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: conversationID, SharedContextAcknowledged: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskTwo.ID, ConversationID: f.groupB1.ID}); err != nil {
		t.Fatal(err)
	}
	one := f.taskOne.ID
	moved, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskTwo.ID, ConversationID: f.privateA.ID, ExpectedOccupantTaskID: &one,
		RequireSharedContextAck: true, SharedContextAcknowledged: true})
	if err != nil || moved.PreviousTaskID != f.taskOne.ID || len(moved.Released) != 0 {
		t.Fatalf("private takeover=%#v err=%v", moved, err)
	}
	if got := strings.Join(activeRouteConversations(t, f, f.taskOne.ID), ","); got != f.groupA1.ID+","+f.groupA2.ID {
		t.Fatalf("previous Task routes=%v", got)
	}
	if got := strings.Join(activeRouteConversations(t, f, f.taskTwo.ID), ","); got != f.groupB1.ID+","+f.privateA.ID {
		t.Fatalf("new Task routes=%v", got)
	}
	moved, err = f.bind(t, ChannelRouteBindInput{TaskID: f.taskTwo.ID, ConversationID: f.groupA1.ID, ExpectedOccupantTaskID: &one,
		RequireSharedContextAck: true, SharedContextAcknowledged: true})
	if err != nil || moved.PreviousTaskID != f.taskOne.ID || len(moved.Released) != 0 {
		t.Fatalf("group takeover=%#v err=%v", moved, err)
	}
	if got := strings.Join(activeRouteConversations(t, f, f.taskTwo.ID), ","); got != f.groupB1.ID+","+f.privateA.ID+","+f.groupA1.ID {
		t.Fatalf("new Task routes after group takeover=%v", got)
	}
}

// Concurrent binds of private chats and groups to one Task never leave two
// private chats active: each bind checks and inserts in one immediate write
// transaction. Groups and one private chat may all end up bound.
func TestConcurrentBindsKeepOnePrivateChatPerTask(t *testing.T) {
	f := newMultiGroupFixture(t)
	for round := 0; round < 10; round++ {
		conversations := []string{f.privateA.ID, f.privateB.ID, f.groupA1.ID, f.groupA2.ID, f.groupB1.ID}
		errs := make(chan error, len(conversations))
		start := make(chan struct{})
		for _, conversationID := range conversations {
			go func(conversationID string) {
				<-start
				_, err := f.database.BindOwnerChannelTaskRoute(f.ctx, ChannelRouteBindInput{
					OwnerID: "multi-owner", TaskID: f.taskOne.ID, ConversationID: conversationID, SharedContextAcknowledged: true,
				}, time.Now().UTC())
				errs <- err
			}(conversationID)
		}
		close(start)
		for range conversations {
			if err := <-errs; err != nil {
				if routeErr, ok := IsChannelRouteError(err); !ok || routeErr.Code != ChannelRouteErrorPrivateExclusive {
					t.Fatalf("round %d unexpected err=%v", round, err)
				}
			}
		}
		got := activeRouteConversations(t, f, f.taskOne.ID)
		privates := 0
		for _, conversationID := range got {
			if conversationID == f.privateA.ID || conversationID == f.privateB.ID {
				privates++
			}
		}
		if privates != 1 || len(got) != 4 {
			t.Fatalf("round %d routes=%v privates=%d", round, got, privates)
		}
		routes, _ := f.database.ActiveChannelTaskRoutesForTask(f.ctx, f.taskOne.ID)
		for _, route := range routes {
			if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, route.ID, f.taskOne.ID, f.now); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestMultiGroupOutreachNeedsAnExplicitTarget(t *testing.T) {
	f := newMultiGroupFixture(t)
	if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupA1.ID}); err != nil {
		t.Fatal(err)
	}
	send := func(requestID, conversationID, expectedRouteID string, mentions []string) (domain.ChannelDelivery, error) {
		delivery, _, _, err := f.database.EnqueueTaskChannelOutreachTo(f.ctx, TaskChannelOutreachRequest{
			TaskID: f.taskOne.ID, TurnID: "turn-outreach", RequestID: requestID, Purpose: "blocker",
			Message: "请看一下", ConversationID: conversationID, ExpectedRouteID: expectedRouteID, IdentityIDs: mentions, At: f.now,
		})
		return delivery, err
	}
	// Single group: an old caller without a target keeps working.
	single, err := send("single", "", "", nil)
	if err != nil || single.ConversationID != f.groupA1.ID {
		t.Fatalf("single-group send=%#v err=%v", single, err)
	}
	if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupA2.ID, SharedContextAcknowledged: true}); err != nil {
		t.Fatal(err)
	}
	_, err = send("missing", "", "", nil)
	if routeErr := requireRouteError(t, err, ChannelRouteErrorTargetRequired); len(routeErr.Targets) != 2 {
		t.Fatalf("missing target refusal=%#v", routeErr)
	}
	_, err = send("unbound", f.groupB1.ID, "", nil)
	requireRouteError(t, err, ChannelRouteErrorTargetInvalid)
	// A contact of group A1 cannot be mentioned in group A2.
	member, err := f.database.UpsertChannelParticipant(f.ctx, domain.ChannelIdentityLink{
		ID: "outreach-member", InstanceID: f.instanceA.ID, ExternalUserID: "u-outreach", Role: "participant", DisplayName: "小王", Status: "active", LinkedAt: f.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpsertChannelConversationMember(f.ctx, f.groupA1.ID, member.ID, false, f.now); err != nil {
		t.Fatal(err)
	}
	if err := f.database.ReplaceTaskChannelContacts(f.ctx, f.taskOne.ID, f.instanceA.ID, f.groupA1.ID, []TaskChannelContactInput{{IdentityLinkID: member.ID}}, f.now); err != nil {
		t.Fatal(err)
	}
	if _, err := send("wrong-group-mention", f.groupA2.ID, "", []string{member.ID}); err == nil || !strings.Contains(err.Error(), "no longer available") {
		t.Fatalf("cross-group mention err=%v", err)
	}
	a2Route, _ := f.database.ActiveChannelTaskRoute(f.ctx, f.groupA2.ID)
	delivery, err := send("explicit", f.groupA2.ID, a2Route.ID, nil)
	if err != nil || delivery.ConversationID != f.groupA2.ID {
		t.Fatalf("explicit send=%#v err=%v", delivery, err)
	}
	// A retry keeps its group; reusing the request for another group fails.
	if retry, err := send("explicit", f.groupA2.ID, "", nil); err != nil || retry.ID != delivery.ID {
		t.Fatalf("retry=%#v err=%v", retry, err)
	}
	if _, err := send("explicit", f.groupA1.ID, "", nil); err == nil || !strings.Contains(err.Error(), "different group") {
		t.Fatalf("request reused for another group err=%v", err)
	}
	// An approval fixed to route A2 is void once A2 is rebound.
	if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, a2Route.ID, f.taskOne.ID, f.now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupA2.ID, SharedContextAcknowledged: true}); err != nil {
		t.Fatal(err)
	}
	_, err = send("approved-before-rebind", f.groupA2.ID, a2Route.ID, nil)
	requireRouteError(t, err, ChannelRouteErrorRouteChanged)
}

func TestMultiGroupMigrationUpgradesLegacyDatabaseAndRestarts(t *testing.T) {
	f := newMultiGroupFixture(t)
	if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupA1.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskTwo.ID, ConversationID: f.privateA.ID}); err != nil {
		t.Fatal(err)
	}
	// Put the schema back to v193: per-Task unique index.
	if _, err := f.database.db.ExecContext(f.ctx, `
		CREATE UNIQUE INDEX idx_channel_task_routes_one_active_task ON channel_task_routes(target_task_id) WHERE state='active';
		DELETE FROM schema_migrations WHERE version=194;`); err != nil {
		t.Fatal(err)
	}
	third := createStoreTestTask(t, f.database)
	if err := f.database.Close(); err != nil {
		t.Fatal(err)
	}
	for restart := 0; restart < 3; restart++ {
		database, err := Open(f.ctx, f.path)
		if err != nil {
			t.Fatalf("restart %d: %v", restart, err)
		}
		f.database = database
		var perTask, perConversation bool
		if err := database.db.QueryRowContext(f.ctx, `SELECT
			EXISTS(SELECT 1 FROM sqlite_master WHERE type='index' AND name='idx_channel_task_routes_one_active_task'),
			EXISTS(SELECT 1 FROM sqlite_master WHERE type='index' AND name='idx_channel_task_routes_one_active')`).Scan(&perTask, &perConversation); err != nil {
			t.Fatal(err)
		}
		if perTask || !perConversation {
			t.Fatalf("restart %d indexes per-task=%v per-conversation=%v", restart, perTask, perConversation)
		}
		want := f.groupA1.ID
		if restart > 0 {
			want += "," + f.groupB1.ID
		}
		if got := activeRouteConversations(t, f, f.taskOne.ID); strings.Join(got, ",") != want {
			t.Fatalf("restart %d routes=%v want %s", restart, got, want)
		}
		if got := activeRouteConversations(t, f, f.taskTwo.ID); strings.Join(got, ",") != f.privateA.ID {
			t.Fatalf("restart %d lost the legacy private route: %v", restart, got)
		}
		if restart == 0 {
			if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupB1.ID, SharedContextAcknowledged: true}); err != nil {
				t.Fatalf("second group after upgrade: %v", err)
			}
		}
		// A second group stays bound across restarts; the per-conversation
		// index still refuses a second Task on the same group.
		if _, err := database.db.ExecContext(f.ctx, `INSERT INTO channel_task_routes(id,instance_id,conversation_id,target_task_id,state,revision,activated_at,exited_at,exit_reason) VALUES(?,?,?,?,'active',1,?,'','')`,
			domain.NewID("channel_route"), f.instanceA.ID, f.groupA1.ID, third.ID, timeString(f.now)); err == nil || !strings.Contains(err.Error(), "UNIQUE") {
			t.Fatalf("restart %d: two Tasks on one group err=%v", restart, err)
		}
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
	}
	database, err := Open(f.ctx, f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.database = database
	t.Cleanup(func() { database.Close() })
	if got := activeRouteConversations(t, f, f.taskOne.ID); strings.Join(got, ",") != f.groupA1.ID+","+f.groupB1.ID {
		t.Fatalf("multi-group routes after restarts=%v", got)
	}
}

// A private-chat takeover card releases only the Task's previous private
// chat, and only when its preview listed it. It also lists the conversations
// the private chat will share the Task with: a group bound to the Task after
// the card was shown refuses it, and so does a card from before private chats
// and groups could coexist (it listed groups for release, or nothing to share).
func TestPrivateChatTakeoverCardReleasesOnlyWhatItShowed(t *testing.T) {
	f := newMultiGroupFixture(t)
	owner, err := f.database.UpsertChannelParticipant(f.ctx, domain.ChannelIdentityLink{
		ID: "owner-link", InstanceID: f.instanceA.ID, ExternalUserID: "u-owner", Role: "owner", DisplayName: "Owner", Status: "active", LinkedAt: f.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The card is posted into the private chat, which needs a host Task.
	if _, err := f.database.db.ExecContext(f.ctx, `UPDATE channel_conversations SET host_task_id=? WHERE id=?`, f.taskOne.ID, f.privateA.ID); err != nil {
		t.Fatal(err)
	}
	action := func(id string, precondition map[string]any) domain.ChannelPendingAction {
		t.Helper()
		item := domain.ChannelPendingAction{
			ID: id, InstanceID: f.instanceA.ID, ConversationID: f.privateA.ID, ActorIdentityLinkID: owner.ID,
			Operation: "takeover", TargetType: "task", TargetID: f.taskTwo.ID, Intent: map[string]any{}, Preview: map[string]any{},
			Precondition: precondition, PreconditionHash: "hash-" + id, Status: "pending", ExpiresAt: f.now.Add(time.Hour), CreatedAt: f.now, UpdatedAt: f.now,
		}
		created, err := f.database.CreateChannelPendingAction(f.ctx, item)
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	// The card was shown while Task two held nothing; A2 is bound afterwards.
	shownEmpty := action("card-empty", map[string]any{"release_route_ids": []any{}, "shared_route_ids": []any{}, "occupant_route_id": ""})
	a2, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskTwo.ID, ConversationID: f.groupA2.ID})
	if err != nil {
		t.Fatal(err)
	}
	requireRouteError(t, f.database.ActivateChannelTaskRoute(f.ctx, shownEmpty, f.now), ChannelRouteErrorSharedContext)
	// A card from before shared_route_ids was recorded showed no sharing.
	unlisted := action("card-unlisted", map[string]any{"release_route_ids": []any{}, "occupant_route_id": ""})
	requireRouteError(t, f.database.ActivateChannelTaskRoute(f.ctx, unlisted, f.now), ChannelRouteErrorSharedContext)
	// A card from before coexistence listed the group for release.
	releasedGroup := action("card-old-release", map[string]any{"release_route_ids": []any{a2.Route.ID}, "occupant_route_id": ""})
	requireRouteError(t, f.database.ActivateChannelTaskRoute(f.ctx, releasedGroup, f.now), ChannelRouteErrorPrivateExclusive)
	legacy := action("card-legacy", map[string]any{})
	requireRouteError(t, f.database.ActivateChannelTaskRoute(f.ctx, legacy, f.now), ChannelRouteErrorOccupantChanged)
	if got := activeRouteConversations(t, f, f.taskTwo.ID); strings.Join(got, ",") != f.groupA2.ID {
		t.Fatalf("refused cards changed routes: %v", got)
	}
	// Task two also gets instance B's private chat. The current card names it
	// for release and A2 for sharing: only the old private chat leaves.
	privateB, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskTwo.ID, ConversationID: f.privateB.ID, SharedContextAcknowledged: true})
	if err != nil {
		t.Fatal(err)
	}
	withoutRelease := action("card-no-release", map[string]any{"release_route_ids": []any{}, "shared_route_ids": []any{a2.Route.ID}, "occupant_route_id": ""})
	requireRouteError(t, f.database.ActivateChannelTaskRoute(f.ctx, withoutRelease, f.now), ChannelRouteErrorPrivateExclusive)
	current := action("card-current", map[string]any{"release_route_ids": []any{privateB.Route.ID}, "shared_route_ids": []any{a2.Route.ID}, "occupant_route_id": ""})
	if err := f.database.ActivateChannelTaskRoute(f.ctx, current, f.now); err != nil {
		t.Fatal(err)
	}
	if got := activeRouteConversations(t, f, f.taskTwo.ID); strings.Join(got, ",") != f.groupA2.ID+","+f.privateA.ID {
		t.Fatalf("routes after the confirmed takeover: %v", got)
	}
}

// The confirming transaction checks the private chat's holder and the
// release list the card showed. A chat that was free when shown but taken
// since, a holder rebound to the same Task, or a listed group that is no
// longer bound all refuse the card and leave every binding where it was.
func TestPrivateChatTakeoverCardChecksTheSnapshotItShowed(t *testing.T) {
	f := newMultiGroupFixture(t)
	owner, err := f.database.UpsertChannelParticipant(f.ctx, domain.ChannelIdentityLink{
		ID: "owner-link", InstanceID: f.instanceA.ID, ExternalUserID: "u-owner", Role: "owner", DisplayName: "Owner", Status: "active", LinkedAt: f.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.db.ExecContext(f.ctx, `UPDATE channel_conversations SET host_task_id=? WHERE id=?`, f.taskOne.ID, f.privateA.ID); err != nil {
		t.Fatal(err)
	}
	holder := createStoreTestTask(t, f.database)
	action := func(id, occupant string, shared []string, releases ...string) domain.ChannelPendingAction {
		t.Helper()
		listed, sharing := []any{}, []any{}
		for _, routeID := range releases {
			listed = append(listed, routeID)
		}
		for _, routeID := range shared {
			sharing = append(sharing, routeID)
		}
		created, err := f.database.CreateChannelPendingAction(f.ctx, domain.ChannelPendingAction{
			ID: id, InstanceID: f.instanceA.ID, ConversationID: f.privateA.ID, ActorIdentityLinkID: owner.ID,
			Operation: "takeover", TargetType: "task", TargetID: f.taskTwo.ID, Intent: map[string]any{}, Preview: map[string]any{},
			Precondition:     map[string]any{"release_route_ids": listed, "shared_route_ids": sharing, "occupant_route_id": occupant},
			PreconditionHash: "hash-" + id, Status: "pending", ExpiresAt: f.now.Add(time.Hour), CreatedAt: f.now, UpdatedAt: f.now,
		})
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	privateHolder := func() string {
		t.Helper()
		route, err := f.database.ActiveChannelTaskRoute(f.ctx, f.privateA.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		return route.ID
	}
	unchanged := func(wantPrivate string, wantTwo string) {
		t.Helper()
		if got := privateHolder(); got != wantPrivate {
			t.Fatalf("private chat holder = %q, want %q", got, wantPrivate)
		}
		if got := strings.Join(activeRouteConversations(t, f, f.taskTwo.ID), ","); got != wantTwo {
			t.Fatalf("task two routes = %q, want %q", got, wantTwo)
		}
	}

	// Shown while the private chat was free; another Task took it since.
	shownFree := action("card-free", "", nil)
	first, err := f.bind(t, ChannelRouteBindInput{TaskID: holder.ID, ConversationID: f.privateA.ID})
	if err != nil {
		t.Fatal(err)
	}
	requireRouteError(t, f.database.ActivateChannelTaskRoute(f.ctx, shownFree, f.now), ChannelRouteErrorOccupantChanged)
	unchanged(first.Route.ID, "")

	// Shown with that holder; the chat was unbound and bound to the same
	// Task again, which is a different binding.
	shownFirst := action("card-first", first.Route.ID, nil)
	if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, first.Route.ID, holder.ID, f.now); err != nil {
		t.Fatal(err)
	}
	second, err := f.bind(t, ChannelRouteBindInput{TaskID: holder.ID, ConversationID: f.privateA.ID})
	if err != nil || second.Route.ID == first.Route.ID {
		t.Fatalf("rebind = %+v, %v", second, err)
	}
	requireRouteError(t, f.database.ActivateChannelTaskRoute(f.ctx, shownFirst, f.now), ChannelRouteErrorOccupantChanged)
	unchanged(second.Route.ID, "")

	// Shown listing instance B's private chat for release; it was unbound
	// since, so the release the card described no longer matches.
	privateB, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskTwo.ID, ConversationID: f.privateB.ID})
	if err != nil {
		t.Fatal(err)
	}
	shownB := action("card-b", second.Route.ID, nil, privateB.Route.ID)
	if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, privateB.Route.ID, f.taskTwo.ID, f.now); err != nil {
		t.Fatal(err)
	}
	requireRouteError(t, f.database.ActivateChannelTaskRoute(f.ctx, shownB, f.now), ChannelRouteErrorPrivateExclusive)
	unchanged(second.Route.ID, "")

	// A card matching the current holder, release list and shared groups
	// moves the chat and keeps the group.
	b, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskTwo.ID, ConversationID: f.groupA2.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.ActivateChannelTaskRoute(f.ctx, action("card-current", second.Route.ID, []string{b.Route.ID}), f.now); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(activeRouteConversations(t, f, f.taskTwo.ID), ","); got != f.groupA2.ID+","+f.privateA.ID {
		t.Fatalf("routes after the confirmed takeover: %v", got)
	}
	if routes := activeRouteConversations(t, f, holder.ID); len(routes) != 0 {
		t.Fatalf("the previous holder kept the private chat: %v", routes)
	}
}

// A contacts form carries the binding it was drawn for, and the store checks
// it in the transaction that writes. After the group is unbound and bound to
// the same Task again, the old form is refused and the contacts stay as they
// were; a form drawn for the new binding saves.
func TestContactsFormWritesOnlyToTheBindingItWasDrawnFor(t *testing.T) {
	f := newMultiGroupFixture(t)
	first, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupA1.ID})
	if err != nil {
		t.Fatal(err)
	}
	member, err := f.database.UpsertChannelParticipant(f.ctx, domain.ChannelIdentityLink{
		ID: "form-member", InstanceID: f.instanceA.ID, ExternalUserID: "u-form", Role: "participant", DisplayName: "小王", Status: "active", LinkedAt: f.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpsertChannelConversationMember(f.ctx, f.groupA1.ID, member.ID, false, f.now); err != nil {
		t.Fatal(err)
	}
	save := func(routeID, role string) error {
		return f.database.ReplaceTaskChannelContactsOnRoute(f.ctx, f.taskOne.ID, f.instanceA.ID, f.groupA1.ID, routeID,
			[]TaskChannelContactInput{{IdentityLinkID: member.ID, CollaborationRole: role}}, f.now)
	}
	role := func() string {
		t.Helper()
		contacts, err := f.database.TaskChannelContacts(f.ctx, f.taskOne.ID, f.instanceA.ID, f.groupA1.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(contacts) != 1 {
			return fmt.Sprintf("%d contacts", len(contacts))
		}
		return contacts[0].CollaborationRole
	}
	if err := save(first.Route.ID, "开发"); err != nil {
		t.Fatal(err)
	}
	if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, first.Route.ID, f.taskOne.ID, f.now); err != nil {
		t.Fatal(err)
	}
	second, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupA1.ID})
	if err != nil || second.Route.ID == first.Route.ID {
		t.Fatalf("rebind = %+v, %v", second, err)
	}
	requireRouteError(t, save(first.Route.ID, "旧表单"), ChannelRouteErrorRouteChanged)
	if got := role(); got != "开发" {
		t.Fatalf("a refused old form changed the contacts: %q", got)
	}
	if err := save(second.Route.ID, "测试"); err != nil {
		t.Fatal(err)
	}
	if got := role(); got != "测试" {
		t.Fatalf("contacts after saving on the current binding: %q", got)
	}
	// Once unbound, a form for the last binding has nowhere to land.
	if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, second.Route.ID, f.taskOne.ID, f.now); err != nil {
		t.Fatal(err)
	}
	requireRouteError(t, save(second.Route.ID, "解绑后"), ChannelRouteErrorRouteChanged)
}

// The clone source list follows the Task channel detail's Owner rule: only
// the current Owner's routes are listed, and a Task with any route on another
// Owner's instance lists none, so no other Owner's group name or route leaks.
func TestCloneSourceRoutesFollowTheDetailOwnerRule(t *testing.T) {
	f := newMultiGroupFixture(t)
	for _, step := range []struct {
		task         domain.Task
		conversation domain.ChannelConversation
	}{{f.taskOne, f.groupA1}, {f.taskTwo, f.groupA2}, {f.taskTwo, f.groupB1}} {
		if _, err := f.bind(t, ChannelRouteBindInput{TaskID: step.task.ID, ConversationID: step.conversation.ID, SharedContextAcknowledged: true}); err != nil {
			t.Fatal(err)
		}
	}
	listed := func(ownerID string) map[string][]ChannelRouteTarget {
		t.Helper()
		routes, err := f.database.OwnerActiveChannelRouteTargetsByTask(f.ctx, ownerID)
		if err != nil {
			t.Fatal(err)
		}
		return routes
	}
	if routes := listed("multi-owner"); len(routes[f.taskOne.ID]) != 1 || len(routes[f.taskTwo.ID]) != 2 {
		t.Fatalf("own routes = %#v", routes)
	}
	if err := f.database.CreateOwner(f.ctx, domain.Owner{ID: "other-owner", Username: "other-owner", PasswordHash: "hash", CreatedAt: f.now}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.db.ExecContext(f.ctx, `UPDATE channel_instances SET owner_id='other-owner' WHERE id=?`, f.instanceB.ID); err != nil {
		t.Fatal(err)
	}
	mine := listed("multi-owner")
	if len(mine) != 1 || len(mine[f.taskOne.ID]) != 1 || mine[f.taskOne.ID][0].ConversationID != f.groupA1.ID {
		t.Fatalf("routes for the Owner of instance A = %#v", mine)
	}
	if theirs := listed("other-owner"); len(theirs) != 0 {
		t.Fatalf("a Task bound across Owners leaked to the other Owner: %#v", theirs)
	}
	if nobody := listed(""); len(nobody) != 0 {
		t.Fatalf("routes without an Owner = %#v", nobody)
	}
}

// A create handoff can carry the Owner private chat together with groups: the
// picked conversations move to the new Task, the rest stay, and a target that
// already holds another private chat refuses the whole handoff instead of
// releasing that private chat without the Owner's confirmation.
func TestHandoffMovesThePrivateChatWithPickedGroupsOnly(t *testing.T) {
	f := newMultiGroupFixture(t)
	routeOf := map[string]string{}
	for index, conversation := range []domain.ChannelConversation{f.groupA1, f.privateA, f.groupA2} {
		bound, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: conversation.ID, SharedContextAcknowledged: index > 0, RequireSharedContextAck: true})
		if err != nil {
			t.Fatal(err)
		}
		routeOf[conversation.ID] = bound.Route.ID
	}
	privateB, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskTwo.ID, ConversationID: f.privateB.ID})
	if err != nil {
		t.Fatal(err)
	}
	routeOf[f.privateB.ID] = privateB.Route.ID
	pick := func(conversations ...domain.ChannelConversation) []ChannelRouteHandoff {
		items := []ChannelRouteHandoff{}
		for _, conversation := range conversations {
			items = append(items, ChannelRouteHandoff{ConversationID: conversation.ID, RouteID: routeOf[conversation.ID]})
		}
		return items
	}
	sorted := func(taskID string) string {
		got := activeRouteConversations(t, f, taskID)
		sort.Strings(got)
		return strings.Join(got, ",")
	}
	join := func(ids ...string) string {
		sort.Strings(ids)
		return strings.Join(ids, ",")
	}
	// Task Two already holds instance B's private chat: moving instance A's
	// private chat in would need the Owner's replacement confirmation.
	_, err = f.database.TransferOwnerChannelTaskRoutes(f.ctx, "multi-owner", f.taskOne.ID, f.taskTwo.ID, pick(f.groupA1, f.privateA), f.now)
	requireRouteError(t, err, ChannelRouteErrorPrivateExclusive)
	if sorted(f.taskOne.ID) != join(f.groupA1.ID, f.privateA.ID, f.groupA2.ID) || sorted(f.taskTwo.ID) != f.privateB.ID {
		t.Fatalf("refused handoff moved something: one=%s two=%s", sorted(f.taskOne.ID), sorted(f.taskTwo.ID))
	}
	successor := createStoreTestTask(t, f.database)
	moved, err := f.database.TransferOwnerChannelTaskRoutes(f.ctx, "multi-owner", f.taskOne.ID, successor.ID, pick(f.privateA, f.groupA1), f.now)
	if err != nil || len(moved) != 2 {
		t.Fatalf("handoff=%#v err=%v", moved, err)
	}
	if sorted(successor.ID) != join(f.privateA.ID, f.groupA1.ID) || sorted(f.taskOne.ID) != f.groupA2.ID || sorted(f.taskTwo.ID) != f.privateB.ID {
		t.Fatalf("after handoff: successor=%s one=%s two=%s", sorted(successor.ID), sorted(f.taskOne.ID), sorted(f.taskTwo.ID))
	}
	// Unbinding the private chat leaves the group bound.
	for _, route := range moved {
		if route.ConversationID == f.privateA.ID {
			if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, route.ID, successor.ID, f.now); err != nil {
				t.Fatal(err)
			}
		}
	}
	if sorted(successor.ID) != f.groupA1.ID {
		t.Fatalf("after unbinding the private chat: successor=%s", sorted(successor.ID))
	}
}
