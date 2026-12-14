package channel

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// midwayFixture is one Owner with a group-chat instance, a few Tasks and
// groups. The service clock is the sync point: SetOwnerTaskChannelContacts
// and HandoffTaskChannelRoute read it once, after their own checks and
// right before the store write, so a binding changed from inside the clock
// lands exactly between the check and the transaction.
type midwayFixture struct {
	ctx      context.Context
	database *store.Store
	service  *Service
	now      time.Time
	owner    string
	instance domain.ChannelInstance
	endpoint domain.ChannelEndpoint
	clocks   int
}

func newMidwayFixture(t *testing.T, tasks ...string) *midwayFixture {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	f := &midwayFixture{ctx: ctx, database: database, now: time.Now().UTC(), owner: "owner-midway"}
	f.service = New(Config{Store: database, App: app.NewService(database, nil, nil), DataDir: dataDir})
	now := f.now
	if err := database.CreateOwner(ctx, domain.Owner{ID: f.owner, Username: "midway", PasswordHash: "hash", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	project := domain.Project{ID: "midway-project", Name: "Midway", DefaultWorkspaceID: "midway-workspace", CreatedAt: now, UpdatedAt: now}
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
	provider := domain.Provider{ID: "midway-provider", Name: "Midway", CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertProvider(ctx, provider); err != nil {
		t.Fatal(err)
	}
	env := domain.EnvGroup{
		ID: "midway-env", Name: "Midway", ProviderID: provider.ID, Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertEnvGroup(ctx, env); err != nil {
		t.Fatal(err)
	}
	model := domain.Model{
		ID: "midway-model", DisplayName: "Midway", ProviderID: provider.ID, Backend: "stub",
		WireModel: "stub", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateRuntimeSnapshot(ctx, domain.RuntimeConfigSnapshot{
		ID: "midway-runtime", WorkspaceID: workspace.ID, Backend: model.Backend, ModelID: model.ID,
		WireModel: model.WireModel, EnvGroupID: env.ID, EnvGroupRevision: env.Revision,
		PermissionsJSON: "{}", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range tasks {
		if err := database.CreateTask(ctx, domain.Task{
			ID: id, ProjectID: project.ID, WorkspaceID: workspace.ID, Title: id, OriginalRequest: "request",
			CurrentGoal: "request", Status: domain.TaskActive, RuntimeConfigSnapshotID: "midway-runtime",
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	plugin := domain.ChannelPlugin{
		ID: "midway-plugin", ProviderKey: "feishu", DisplayName: "Feishu", ManifestVersion: 1, PackageVersion: "1",
		ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now,
	}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	hostProject := domain.Project{ID: "midway-host-project", Name: "Channel", ProjectType: "channel", DefaultWorkspaceID: "midway-host-workspace", CreatedAt: now, UpdatedAt: now}
	hostWorkspace := domain.Workspace{
		ID: hostProject.DefaultWorkspaceID, ProjectID: hostProject.ID, Name: "Channel", Locality: "local",
		Transport: "native", RootPath: dataDir, Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	f.instance = domain.ChannelInstance{
		ID: "midway-instance", PluginID: plugin.ID, OwnerID: f.owner, RuntimeDeviceID: "local",
		Name: "团队飞书", Status: "ready", Revision: 1, HostProjectID: hostProject.ID, HostWorkspaceID: hostWorkspace.ID,
		Config: map[string]any{"operation_scope_mode": "all"}, CreatedAt: now, UpdatedAt: now,
	}
	f.endpoint = domain.ChannelEndpoint{
		ID: "midway-endpoint", InstanceID: f.instance.ID, Kind: domain.ChannelEndpointGroupDigitalHuman,
		Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateChannelInstanceWithHost(ctx, hostProject, hostWorkspace, f.instance, []domain.ChannelEndpoint{f.endpoint}); err != nil {
		t.Fatal(err)
	}
	f.service.now = func() time.Time { f.clocks++; return f.now }
	return f
}

func (f *midwayFixture) group(t *testing.T, id, name string, members ...string) domain.ChannelConversation {
	t.Helper()
	conversation := domain.ChannelConversation{
		ID: id, InstanceID: f.instance.ID, EndpointID: f.endpoint.ID, ScopeKeyVersion: 2,
		ScopeKey: "scope-" + id, ExternalChatID: "chat-" + id, DisplayName: name,
		Status: "active", CreatedAt: f.now, UpdatedAt: f.now,
	}
	if err := f.database.CreateChannelConversation(f.ctx, conversation, domain.ChannelSession{
		ID: "session-" + id, ConversationID: id, Generation: 1, Mode: "group_qa", Status: "active", StartedAt: f.now,
	}); err != nil {
		t.Fatal(err)
	}
	for _, member := range members {
		participant, err := f.database.UpsertChannelParticipant(f.ctx, domain.ChannelIdentityLink{
			ID: member, InstanceID: f.instance.ID, ExternalUserID: "user-" + member,
			Role: "participant", DisplayName: member, Status: "active", LinkedAt: f.now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.database.UpsertChannelConversationMember(f.ctx, id, participant.ID, false, f.now); err != nil {
			t.Fatal(err)
		}
	}
	return conversation
}

func (f *midwayFixture) bind(t *testing.T, conversationID, taskID string) domain.ChannelTaskRoute {
	t.Helper()
	route, err := f.database.ActivateOwnerChannelTaskRoute(f.ctx, f.instance.ID, conversationID, taskID, f.now)
	if err != nil {
		t.Fatal(err)
	}
	return route
}

func (f *midwayFixture) unbind(t *testing.T, route domain.ChannelTaskRoute) {
	t.Helper()
	if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, route.ID, route.TargetTaskID, f.now); err != nil {
		t.Fatal(err)
	}
}

// onNextClock runs change once, the next time the service reads its clock.
func (f *midwayFixture) onNextClock(change func()) {
	f.clocks = 0
	fired := false
	f.service.now = func() time.Time {
		f.clocks++
		if !fired {
			fired = true
			change()
		}
		return f.now
	}
}

func (f *midwayFixture) activeRoute(t *testing.T, conversationID string) domain.ChannelTaskRoute {
	t.Helper()
	route, err := f.database.ActiveChannelTaskRoute(f.ctx, conversationID)
	if err != nil {
		t.Fatal(err)
	}
	return route
}

func (f *midwayFixture) contacts(t *testing.T, taskID, conversationID string) string {
	t.Helper()
	contacts, err := f.database.TaskChannelContacts(f.ctx, taskID, f.instance.ID, conversationID)
	if err != nil {
		t.Fatal(err)
	}
	return describeContacts(contacts)
}

func describeContacts(contacts []domain.ChannelContact) string {
	parts := []string{}
	for _, contact := range contacts {
		parts = append(parts, contact.IdentityLinkID+"="+contact.CollaborationRole)
	}
	return strings.Join(parts, ",")
}

func requireChannelRouteError(t *testing.T, err error, code string) *store.ChannelRouteError {
	t.Helper()
	routeErr, ok := store.IsChannelRouteError(err)
	if !ok || routeErr.Code != code {
		t.Fatalf("err=%v, want route error %s", err, code)
	}
	return routeErr
}

// A contacts save whose form passed the service's check, but whose group was
// bound again before the write, is refused by the write itself. The save
// reports the refusal, and the contacts on file are the new binding's,
// whether the group came back to the same Task with new contacts or went to
// another Task. A save drawn for the current binding then returns exactly
// what is on file.
func TestContactsSaveRefusedWhenTheBindingChangesBeforeTheWrite(t *testing.T) {
	t.Parallel()
	f := newMidwayFixture(t, "midway-task", "midway-other")
	group := f.group(t, "midway-group", "研发群", "member-dev", "member-qa")
	first := f.bind(t, group.ID, "midway-task")
	saved, err := f.service.SetOwnerTaskChannelContacts(f.ctx, f.owner, "midway-task", group.ID, first.ID,
		[]store.TaskChannelContactInput{{IdentityLinkID: "member-dev", CollaborationRole: "开发"}})
	if err != nil || describeContacts(saved) != "member-dev=开发" || f.contacts(t, "midway-task", group.ID) != "member-dev=开发" {
		t.Fatalf("first save=%v err=%v on file=%q", describeContacts(saved), err, f.contacts(t, "midway-task", group.ID))
	}

	// Same Task again: the group is unbound and bound back, and the new
	// binding's contacts are saved, all between the old form's check and
	// its write.
	var second domain.ChannelTaskRoute
	f.onNextClock(func() {
		f.unbind(t, first)
		second = f.bind(t, group.ID, "midway-task")
		if err := f.database.ReplaceTaskChannelContactsOnRoute(f.ctx, "midway-task", f.instance.ID, group.ID, second.ID,
			[]store.TaskChannelContactInput{{IdentityLinkID: "member-qa", CollaborationRole: "测试"}}, f.now); err != nil {
			t.Fatal(err)
		}
	})
	saved, err = f.service.SetOwnerTaskChannelContacts(f.ctx, f.owner, "midway-task", group.ID, first.ID,
		[]store.TaskChannelContactInput{{IdentityLinkID: "member-dev", CollaborationRole: "旧表单"}})
	requireChannelRouteError(t, err, store.ChannelRouteErrorRouteChanged)
	if f.clocks != 1 || second.ID == "" || second.ID == first.ID {
		t.Fatalf("the binding did not change between the check and the write: clocks=%d first=%s second=%s", f.clocks, first.ID, second.ID)
	}
	if saved != nil {
		t.Fatalf("a refused save returned contacts %v", describeContacts(saved))
	}
	if got := f.contacts(t, "midway-task", group.ID); got != "member-qa=测试" {
		t.Fatalf("contacts on file after the refused old save=%q, want the new binding's", got)
	}
	if route := f.activeRoute(t, group.ID); route.ID != second.ID || route.TargetTaskID != "midway-task" {
		t.Fatalf("binding after the refused save=%#v", route)
	}
	shown, err := f.service.OwnerTaskChannelContacts(f.ctx, f.owner, "midway-task", group.ID)
	if err != nil || describeContacts(shown) != "member-qa=测试" {
		t.Fatalf("contacts shown after the refused save=%v err=%v", describeContacts(shown), err)
	}

	// Another Task: the group is taken over between the check and the write.
	// Neither Task's contacts change.
	if got := f.contacts(t, "midway-other", group.ID); got != "" {
		t.Fatalf("fixture: the other Task starts with contacts %q", got)
	}
	var taken domain.ChannelTaskRoute
	f.onNextClock(func() {
		f.unbind(t, second)
		taken = f.bind(t, group.ID, "midway-other")
	})
	saved, err = f.service.SetOwnerTaskChannelContacts(f.ctx, f.owner, "midway-task", group.ID, second.ID,
		[]store.TaskChannelContactInput{{IdentityLinkID: "member-dev", CollaborationRole: "旧表单"}})
	requireChannelRouteError(t, err, store.ChannelRouteErrorRouteChanged)
	if f.clocks != 1 || saved != nil {
		t.Fatalf("takeover midway: clocks=%d saved=%v", f.clocks, describeContacts(saved))
	}
	if got := f.contacts(t, "midway-task", group.ID); got != "member-qa=测试" {
		t.Fatalf("the old Task's contacts after a refused save=%q", got)
	}
	if got := f.contacts(t, "midway-other", group.ID); got != "" {
		t.Fatalf("the new holder received contacts %q from a refused save", got)
	}
	if route := f.activeRoute(t, group.ID); route.ID != taken.ID || route.TargetTaskID != "midway-other" {
		t.Fatalf("binding after the takeover=%#v", route)
	}

	// A save drawn for the current binding goes through, and what it
	// returns is what is on file.
	f.onNextClock(func() {})
	saved, err = f.service.SetOwnerTaskChannelContacts(f.ctx, f.owner, "midway-other", group.ID, taken.ID,
		[]store.TaskChannelContactInput{{IdentityLinkID: "member-qa", CollaborationRole: "联调"}})
	if err != nil || describeContacts(saved) != "member-qa=联调" || f.contacts(t, "midway-other", group.ID) != "member-qa=联调" {
		t.Fatalf("save on the current binding=%v err=%v on file=%q", describeContacts(saved), err, f.contacts(t, "midway-other", group.ID))
	}
}

// A handoff checked before the new Task was created, whose selection stops
// matching before the transfer, moves no group at all: the refusal names the
// group that changed, every other picked group stays on the source under the
// same binding, and the new Task gets neither a group nor copied contacts.
// Checked again, the current selection moves completely.
func TestHandoffSelectionChangedAfterTheCheckMovesNoGroup(t *testing.T) {
	t.Parallel()
	f := newMidwayFixture(t, "midway-source", "midway-target", "midway-holder")
	groupA := f.group(t, "midway-a", "研发群", "member-a")
	groupB := f.group(t, "midway-b", "测试群")
	routeA, routeB := f.bind(t, groupA.ID, "midway-source"), f.bind(t, groupB.ID, "midway-source")
	if err := f.database.ReplaceTaskChannelContacts(f.ctx, "midway-source", f.instance.ID, groupA.ID,
		[]store.TaskChannelContactInput{{IdentityLinkID: "member-a", CollaborationRole: "固件"}}, f.now); err != nil {
		t.Fatal(err)
	}
	handoff := func(change func()) ([]domain.ChannelTaskRoute, error) {
		t.Helper()
		picks, err := f.service.ValidateTaskChannelHandoff(f.ctx, f.owner, "midway-source", []string{groupA.ID, groupB.ID}, nil)
		if err != nil || len(picks) != 2 {
			t.Fatalf("pre-create check picks=%#v err=%v", picks, err)
		}
		conversations, routes := []string{}, []string{}
		for _, pick := range picks {
			conversations, routes = append(conversations, pick.ConversationID), append(routes, pick.RouteID)
		}
		// The service reads its clock only for the transfer, after its own
		// selection check passed (a selection that no longer resolves is
		// refused without reading it), so a refusal with the clock read
		// came from the transfer: the change landed in between.
		f.onNextClock(change)
		moved, err := f.service.HandoffTaskChannelRoute(f.ctx, f.owner, "midway-source", "midway-target", conversations, routes)
		if f.clocks == 0 {
			t.Fatal("the service never reached the transfer")
		}
		return moved, err
	}
	targetUntouched := func(when string) {
		t.Helper()
		if routes, err := f.database.ActiveChannelTaskRoutesForTask(f.ctx, "midway-target"); err != nil || len(routes) != 0 {
			t.Fatalf("%s: the new Task holds %#v err=%v", when, routes, err)
		}
		if got := f.contacts(t, "midway-target", groupA.ID); got != "" {
			t.Fatalf("%s: the new Task got contacts %q", when, got)
		}
	}

	// Group B goes to another Task after the check: A, listed first, stays.
	var heldB domain.ChannelTaskRoute
	moved, err := handoff(func() {
		f.unbind(t, routeB)
		heldB = f.bind(t, groupB.ID, "midway-holder")
	})
	refused := requireChannelRouteError(t, err, store.ChannelRouteErrorRouteChanged)
	if len(moved) != 0 || len(refused.Targets) != 1 || refused.Targets[0].ConversationID != groupB.ID ||
		refused.Targets[0].DisplayName != "测试群" || refused.Targets[0].InstanceName != "团队飞书" ||
		err.Error() != "交接期间渠道绑定已变化，没有转移任何渠道：团队飞书 · 测试群 (conversation_id=midway-b)" {
		t.Fatalf("handoff after B changed hands: moved=%#v refused=%#v err=%v", moved, refused, err)
	}
	if route := f.activeRoute(t, groupA.ID); route.ID != routeA.ID || route.TargetTaskID != "midway-source" {
		t.Fatalf("group A after the refused handoff=%#v", route)
	}
	if route := f.activeRoute(t, groupB.ID); route.ID != heldB.ID || route.TargetTaskID != "midway-holder" {
		t.Fatalf("group B after the refused handoff=%#v", route)
	}
	if got := f.contacts(t, "midway-source", groupA.ID); got != "member-a=固件" {
		t.Fatalf("source contacts after the refused handoff=%q", got)
	}
	targetUntouched("after B changed hands")

	// Group B comes back; then group A is unbound and bound to the source
	// again after the check. Still the source's group, but not the binding
	// that was checked, so B does not move either.
	f.unbind(t, heldB)
	routeB = f.bind(t, groupB.ID, "midway-source")
	var reboundA domain.ChannelTaskRoute
	moved, err = handoff(func() {
		f.unbind(t, routeA)
		reboundA = f.bind(t, groupA.ID, "midway-source")
	})
	refused = requireChannelRouteError(t, err, store.ChannelRouteErrorRouteChanged)
	if len(moved) != 0 || len(refused.Targets) != 1 || refused.Targets[0].ConversationID != groupA.ID ||
		err.Error() != "交接期间渠道绑定已变化，没有转移任何渠道：团队飞书 · 研发群 (conversation_id=midway-a)" {
		t.Fatalf("handoff after A was bound again: moved=%#v refused=%#v", moved, refused)
	}
	if route := f.activeRoute(t, groupA.ID); route.ID != reboundA.ID || route.TargetTaskID != "midway-source" {
		t.Fatalf("group A after the refused handoff=%#v", route)
	}
	if route := f.activeRoute(t, groupB.ID); route.ID != routeB.ID || route.TargetTaskID != "midway-source" {
		t.Fatalf("group B after the refused handoff=%#v", route)
	}
	targetUntouched("after A was bound again")

	// Nothing changes after a fresh check: both groups move, with contacts.
	moved, err = handoff(func() {})
	if err != nil || len(moved) != 2 || moved[0].ConversationID != groupA.ID || moved[1].ConversationID != groupB.ID {
		t.Fatalf("handoff=%#v err=%v", moved, err)
	}
	for _, conversation := range []string{groupA.ID, groupB.ID} {
		if route := f.activeRoute(t, conversation); route.TargetTaskID != "midway-target" {
			t.Fatalf("%s after the handoff=%#v", conversation, route)
		}
	}
	if routes, err := f.database.ActiveChannelTaskRoutesForTask(f.ctx, "midway-source"); err != nil || len(routes) != 0 {
		t.Fatalf("source routes after the handoff=%#v err=%v", routes, err)
	}
	if got := f.contacts(t, "midway-target", groupA.ID); got != "member-a=固件" {
		t.Fatalf("target contacts after the handoff=%q", got)
	}
}

// When a pick checked before the create is no longer the source's binding by
// the time the handoff resolves it, the refusal says the bindings changed
// and names only the picked groups that changed: not the pre-create prompt
// to choose, and not the source's other groups. Nothing moves.
func TestHandoffWhosePickNoLongerResolvesNamesOnlyTheChangedPicks(t *testing.T) {
	t.Parallel()
	f := newMidwayFixture(t, "midway-source", "midway-target", "midway-holder")
	groupA := f.group(t, "midway-a", "研发群")
	groupB := f.group(t, "midway-b", "测试群")
	groupC := f.group(t, "midway-c", "产品群")
	routeA, routeB, routeC := f.bind(t, groupA.ID, "midway-source"), f.bind(t, groupB.ID, "midway-source"), f.bind(t, groupC.ID, "midway-source")
	for _, step := range []struct {
		name   string
		change func() domain.ChannelTaskRoute // returns A's binding after the change
	}{
		{"unbound", func() domain.ChannelTaskRoute { f.unbind(t, routeA); return domain.ChannelTaskRoute{} }},
		{"taken over", func() domain.ChannelTaskRoute { return f.bind(t, groupA.ID, "midway-holder") }},
	} {
		picks, err := f.service.ValidateTaskChannelHandoff(f.ctx, f.owner, "midway-source", []string{groupA.ID, groupB.ID}, nil)
		if err != nil || len(picks) != 2 {
			t.Fatalf("%s: pre-create check picks=%#v err=%v", step.name, picks, err)
		}
		afterA := step.change()
		moved, err := f.service.HandoffTaskChannelRoute(f.ctx, f.owner, "midway-source", "midway-target",
			[]string{picks[0].ConversationID, picks[1].ConversationID}, []string{picks[0].RouteID, picks[1].RouteID})
		refused := requireChannelRouteError(t, err, store.ChannelRouteErrorRouteChanged)
		if len(moved) != 0 || refused.Message != "交接期间渠道绑定已变化，没有转移任何渠道" ||
			len(refused.Targets) != 1 || refused.Targets[0].ConversationID != groupA.ID || refused.Targets[0].DisplayName != "研发群" ||
			refused.Targets[0].InstanceName != "团队飞书" {
			t.Fatalf("%s: moved=%#v refused=%#v", step.name, moved, refused)
		}
		if text := err.Error(); strings.Contains(text, groupB.ID) || strings.Contains(text, groupC.ID) || strings.Contains(text, "请从当前绑定的群聊中选择") {
			t.Fatalf("%s: the refusal offers the source's other groups: %s", step.name, text)
		}
		for _, kept := range []domain.ChannelTaskRoute{routeB, routeC} {
			if route := f.activeRoute(t, kept.ConversationID); route.ID != kept.ID || route.TargetTaskID != "midway-source" {
				t.Fatalf("%s: %s after the refused handoff=%#v", step.name, kept.ConversationID, route)
			}
		}
		if routes, err := f.database.ActiveChannelTaskRoutesForTask(f.ctx, "midway-target"); err != nil || len(routes) != 0 {
			t.Fatalf("%s: the new Task holds %#v err=%v", step.name, routes, err)
		}
		// Put A back on the source for the next step.
		if afterA.ID != "" {
			f.unbind(t, afterA)
		}
		routeA = f.bind(t, groupA.ID, "midway-source")
	}
}
