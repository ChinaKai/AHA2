package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

type handoffFixture struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	server   *Server
	url      string
	client   *http.Client
	csrf     string
	project  domain.Project
	model    domain.Model
	source   domain.Task
	group    map[string]string
}

// newHandoffFixture makes a source Task and registered groups a, b, c, d on
// one channel instance, and binds the named ones to the source.
func newHandoffFixture(t *testing.T, bound ...string) *handoffFixture {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := currentSchemaStoreTemplate.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	appService := app.NewService(database, nil, app.StubExecutor{})
	// Runs before the database closes and the data directory is removed, so
	// a started Turn is not still writing there.
	t.Cleanup(func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = appService.Shutdown(shutdown)
	})
	channelService := channel.New(channel.Config{Store: database, App: appService, DataDir: dataDir})
	server := New(Config{Store: database, Auth: auth.NewService(database, "setup-test", time.Hour), App: appService, Channels: channelService})
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)
	jar, _ := cookiejar.New(nil)
	f := &handoffFixture{t: t, ctx: ctx, database: database, server: server, url: httpServer.URL, client: &http.Client{Jar: jar}, group: map[string]string{}}
	f.csrf = registerOwner(t, f.client, f.url)
	owner, err := database.OwnerByUsername(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	env := domain.EnvGroup{ID: "ho-env", Name: "Ho", ProviderID: "stub", Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	f.model = domain.Model{ID: "ho-model", DisplayName: "Ho", ProviderID: "stub", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now}
	f.project = domain.Project{ID: "ho-project", Name: "Firmware", DefaultWorkspaceID: "ho-workspace", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{ID: f.project.DefaultWorkspaceID, ProjectID: f.project.ID, Name: "Firmware", Locality: "local", Transport: "native", RootPath: dataDir, Health: "ready", AgentAPIMode: "global", AgentAPIStatus: "unknown", CreatedAt: now, UpdatedAt: now}
	plugin := domain.ChannelPlugin{ID: "ho-plugin", ProviderKey: "feishu", DisplayName: "飞书", ManifestVersion: 1, PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now}
	hostProject := domain.Project{ID: "ho-host-project", Name: "Channel", ProjectType: "channel", DefaultWorkspaceID: "ho-host-workspace", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	hostWorkspace := domain.Workspace{ID: hostProject.DefaultWorkspaceID, ProjectID: hostProject.ID, Name: "Channel", Locality: "local", Transport: "native", RootPath: dataDir, Health: "ready", AgentAPIMode: "global", AgentAPIStatus: "unknown", CreatedAt: now, UpdatedAt: now}
	instance := domain.ChannelInstance{ID: "ho-instance", PluginID: plugin.ID, OwnerID: owner.ID, RuntimeDeviceID: "local", Name: "团队飞书", Status: "ready", Revision: 1, HostProjectID: hostProject.ID, HostWorkspaceID: hostWorkspace.ID, Config: map[string]any{"operation_scope_mode": "all"}, CreatedAt: now, UpdatedAt: now}
	endpoint := domain.ChannelEndpoint{ID: "ho-endpoint", InstanceID: instance.ID, Kind: domain.ChannelEndpointGroupDigitalHuman, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now}
	for _, op := range []func() error{
		func() error { return database.UpsertEnvGroup(ctx, env) },
		func() error { return database.UpsertModel(ctx, f.model) },
		func() error { return database.CreateProject(ctx, f.project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertChannelPlugin(ctx, plugin) },
		func() error {
			return database.CreateChannelInstanceWithHost(ctx, hostProject, hostWorkspace, instance, []domain.ChannelEndpoint{endpoint})
		},
	} {
		if err := op(); err != nil {
			t.Fatal(err)
		}
	}
	f.source, err = appService.CreateTask(ctx, app.CreateTaskInput{
		ProjectID: f.project.ID, WorkspaceID: workspace.ID, Title: "来源", Request: "来源",
		Isolation: "inplace", Backend: f.model.Backend, ModelSource: f.model.Source, ModelID: f.model.ID, WireModel: f.model.WireModel,
		Filesystem: "workspace-write", Approval: "never", CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "inherit",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"a", "b", "c", "d"} {
		conversation := domain.ChannelConversation{ID: "ho-conv-" + suffix, InstanceID: instance.ID, EndpointID: endpoint.ID, ScopeKeyVersion: 2, ScopeKey: "scope-" + suffix,
			ExternalChatID: "chat-" + suffix, DisplayName: "群" + suffix, Status: "active", CreatedAt: now, UpdatedAt: now}
		if err := database.CreateChannelConversation(ctx, conversation, domain.ChannelSession{ID: "ho-session-" + suffix, ConversationID: conversation.ID, Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now}); err != nil {
			t.Fatal(err)
		}
		f.group[suffix] = conversation.ID
	}
	for _, suffix := range bound {
		f.bindSource(suffix)
	}
	return f
}

func (f *handoffFixture) bindSource(suffix string) {
	f.t.Helper()
	response := requestJSON(f.t, f.client, http.MethodPost, f.url+"/api/v1/tasks/"+f.source.ID+"/channel-routes",
		map[string]any{"conversation_id": f.group[suffix], "takeover_from_task_id": "", "shared_context_acknowledged": true}, f.csrf)
	if response.StatusCode != http.StatusCreated {
		f.t.Fatalf("bind %s status=%d %s", suffix, response.StatusCode, readBody(f.t, response))
	}
	response.Body.Close()
}

func (f *handoffFixture) unbindSource(suffix string) {
	f.t.Helper()
	if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, f.routeOf(suffix), f.source.ID, time.Now().UTC()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *handoffFixture) routeOf(suffix string) string {
	f.t.Helper()
	route, err := f.database.ActiveChannelTaskRoute(f.ctx, f.group[suffix])
	if err != nil {
		f.t.Fatal(err)
	}
	return route.ID
}

// holds lists the group suffixes a Task holds an active binding for.
func (f *handoffFixture) holds(taskID string) map[string]bool {
	f.t.Helper()
	targets, err := f.database.ActiveChannelRouteTargetsForTask(f.ctx, taskID)
	if err != nil {
		f.t.Fatal(err)
	}
	held := map[string]bool{}
	for _, target := range targets {
		for suffix, id := range f.group {
			if target.ConversationID == id {
				held[suffix] = true
			}
		}
	}
	return held
}

func sameHeld(got map[string]bool, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	for _, suffix := range want {
		if !got[suffix] {
			return false
		}
	}
	return true
}

func (f *handoffFixture) tasks() int {
	f.t.Helper()
	items, err := f.database.ListTaskCloneSources(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	return len(items)
}

func (f *handoffFixture) turns(taskID string) int {
	f.t.Helper()
	count, err := f.database.TaskTurnCount(f.ctx, taskID)
	if err != nil {
		f.t.Fatal(err)
	}
	return count
}

// ownerMessages counts the Owner messages queued on a Task: a repeated start
// of a busy Task adds a message without a Turn.
func (f *handoffFixture) ownerMessages(taskID string) int {
	f.t.Helper()
	messages, err := f.database.ListMessages(f.ctx, taskID)
	if err != nil {
		f.t.Fatal(err)
	}
	count := 0
	for _, message := range messages {
		if message.Role != "assistant" && message.Role != "system" && message.Role != "tool" {
			count++
		}
	}
	return count
}

type handoffReply struct {
	status int
	body   map[string]any
	err    error
}

// create posts a guide create; safe from goroutines.
func (f *handoffFixture) create(op string, extra map[string]any) handoffReply {
	body := map[string]any{
		"project_id": f.project.ID, "workspace_id": f.project.DefaultWorkspaceID, "title": "接续", "request": "接续",
		"isolation": "inplace", "backend": f.model.Backend, "model_source": f.model.Source, "model_id": f.model.ID, "wire_model": f.model.WireModel,
		"source_task_id": f.source.ID, "clone_channel": true, "start_mode": "immediate", "onboarding_operation_id": op,
	}
	for key, value := range extra {
		if value == nil {
			delete(body, key)
		} else {
			body[key] = value
		}
	}
	data, _ := json.Marshal(body)
	request, err := http.NewRequest(http.MethodPost, f.url+"/api/v1/tasks", bytes.NewReader(data))
	if err != nil {
		return handoffReply{err: err}
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", f.csrf)
	response, err := f.client.Do(request)
	if err != nil {
		return handoffReply{err: err}
	}
	defer response.Body.Close()
	reply := handoffReply{status: response.StatusCode}
	reply.err = json.NewDecoder(response.Body).Decode(&reply.body)
	return reply
}

func (r handoffReply) taskID() string {
	task, _ := r.body["task"].(map[string]any)
	id, _ := task["id"].(string)
	return id
}

func (r handoffReply) warnings() []any {
	warnings, _ := r.body["clone_warnings"].([]any)
	return warnings
}

func (r handoffReply) missing() []any {
	handoff, _ := r.body["channel_handoff"].(map[string]any)
	missing, _ := handoff["missing_conversation_ids"].([]any)
	return missing
}

func (f *handoffFixture) pick(suffixes ...string) map[string]any {
	f.t.Helper()
	convs, routes := []string{}, []string{}
	for _, suffix := range suffixes {
		convs, routes = append(convs, f.group[suffix]), append(routes, f.routeOf(suffix))
	}
	return map[string]any{"clone_channel_conversation_ids": convs, "clone_channel_route_ids": routes}
}

var defaultChoice = map[string]any{"clone_channel_conversation_ids": nil, "clone_channel_route_ids": nil}

// A guide create that hands groups over is one operation: the same pairs in
// any order replay the Task it made without moving or starting anything
// again, and a different choice is refused without effect.
func TestOnboardingTaskHandoffIsPartOfTheOperation(t *testing.T) {
	f := newHandoffFixture(t, "a", "b", "c")
	ra, rb, rc := f.routeOf("a"), f.routeOf("b"), f.routeOf("c")
	a, b, c := f.group["a"], f.group["b"], f.group["c"]
	pairs := func(items ...string) map[string]any {
		convs, routes := []string{}, []string{}
		for i := 0; i < len(items); i += 2 {
			convs, routes = append(convs, items[i]), append(routes, items[i+1])
		}
		return map[string]any{"clone_channel_conversation_ids": convs, "clone_channel_route_ids": routes}
	}
	tasks0 := f.tasks()
	first := f.create("op_handoff_0001", pairs(a, ra, b, rb))
	if first.status != http.StatusCreated || (first.body["started"] != true || first.body["start_state"] != "started") || !sameHeld(f.holds(first.taskID()), "a", "b") {
		t.Fatalf("first create = %d %v", first.status, first.body)
	}
	retry := f.create("op_handoff_0001", pairs(b, rb, a, ra))
	if retry.status != http.StatusOK || retry.body["replayed"] != true || retry.taskID() != first.taskID() || (retry.body["started"] != true || retry.body["start_state"] != "started") || len(retry.warnings()) != 0 {
		t.Fatalf("reordered retry = %d %v", retry.status, retry.body)
	}
	for name, extra := range map[string]map[string]any{
		"other group":   pairs(a, ra, c, rc),
		"other route":   pairs(a, ra, b, "channel_route_other"),
		"crossed pairs": pairs(a, rb, b, ra),
		"subset":        pairs(a, ra),
		"default":       defaultChoice,
		"no handoff":    {"clone_channel": false, "clone_channel_conversation_ids": nil, "clone_channel_route_ids": nil},
	} {
		reply := f.create("op_handoff_0001", extra)
		if reply.status != http.StatusConflict || reply.body["error"] != "onboarding_operation_conflict" || reply.body["object_id"] != first.taskID() {
			t.Fatalf("%s retry = %d %v", name, reply.status, reply.body)
		}
	}
	if f.tasks() != tasks0+1 || f.turns(first.taskID()) != 1 || f.ownerMessages(first.taskID()) != 1 || !sameHeld(f.holds(f.source.ID), "c") {
		t.Fatalf("after retries tasks=%d turns=%d messages=%d source holds %v", f.tasks()-tasks0, f.turns(first.taskID()), f.ownerMessages(first.taskID()), f.holds(f.source.ID))
	}
	plain := f.create("op_handoff_0002", map[string]any{"clone_channel": false})
	if plain.status != http.StatusCreated {
		t.Fatalf("plain create = %d %v", plain.status, plain.body)
	}
	if again := f.create("op_handoff_0002", map[string]any{"clone_channel": false}); again.status != http.StatusOK || again.taskID() != plain.taskID() || len(f.holds(plain.taskID())) != 0 {
		t.Fatalf("plain retry = %d %v", again.status, again.body)
	}
	if asks := f.create("op_handoff_0002", map[string]any{}); asks.status != http.StatusConflict || len(f.holds(plain.taskID())) != 0 || !f.holds(f.source.ID)["c"] {
		t.Fatalf("plain retry asking for the default group = %d %v", asks.status, asks.body)
	}
	if stale := f.create("op_handoff_0003", pairs(a, ra)); stale.status == http.StatusCreated || stale.status == http.StatusOK || f.tasks() != tasks0+2 {
		t.Fatalf("stale first create = %d %v", stale.status, stale.body)
	}
	third := f.create("op_handoff_0003", pairs(c, rc))
	if third.status != http.StatusCreated || !f.holds(third.taskID())["c"] {
		t.Fatalf("corrected create = %d %v", third.status, third.body)
	}
}

// Two first attempts of one operation arriving together make one Task, one
// start and one handoff; the same pairs in another order are the same
// request, and of two different choices only the first takes effect.
func TestOnboardingTaskHandoffConcurrentFirstAttempts(t *testing.T) {
	run := func(t *testing.T, second func(f *handoffFixture) map[string]any, wantSecond int) {
		f := newHandoffFixture(t, "a", "b", "c")
		tasks0 := f.tasks()
		firstPick, secondPick := f.pick("a", "b"), second(f)
		reached, release, arrived := make(chan struct{}), make(chan struct{}), make(chan struct{}, 4)
		var once, releaseOnce sync.Once
		// A failure must not leave the held attempt blocking the server's shutdown.
		defer releaseOnce.Do(func() { close(release) })
		f.server.onboardingCreates.hook = func(stage string, _ store.OnboardingCreate) {
			switch stage {
			case "arrived":
				arrived <- struct{}{}
			case "reserved":
				held := false
				once.Do(func() { held = true })
				if held {
					close(reached)
					<-release
				}
			}
		}
		firstReply, secondReply := make(chan handoffReply, 1), make(chan handoffReply, 1)
		go func() { firstReply <- f.create("op_handoff_race1", firstPick) }()
		waitFor(t, arrived, "first attempt arrived")
		waitFor(t, reached, "first attempt holds the operation")
		go func() { secondReply <- f.create("op_handoff_race1", secondPick) }()
		waitFor(t, arrived, "second attempt arrived")
		releaseOnce.Do(func() { close(release) })
		one, two := <-firstReply, <-secondReply
		if one.err != nil || one.status != http.StatusCreated || (one.body["started"] != true || one.body["start_state"] != "started") {
			t.Fatalf("first attempt = %d %v %v", one.status, one.body, one.err)
		}
		taskID := one.taskID()
		switch wantSecond {
		case http.StatusOK:
			if two.status != http.StatusOK || two.body["replayed"] != true || two.taskID() != taskID || len(two.warnings()) != 0 {
				t.Fatalf("second attempt = %d %v", two.status, two.body)
			}
		case http.StatusConflict:
			if two.status != http.StatusConflict || two.body["error"] != "onboarding_operation_conflict" || two.body["object_id"] != taskID {
				t.Fatalf("second attempt = %d %v", two.status, two.body)
			}
		}
		if f.tasks() != tasks0+1 || f.turns(taskID) != 1 || f.ownerMessages(taskID) != 1 {
			t.Fatalf("tasks=%d turns=%d owner messages=%d", f.tasks()-tasks0, f.turns(taskID), f.ownerMessages(taskID))
		}
		if !sameHeld(f.holds(taskID), "a", "b") || !sameHeld(f.holds(f.source.ID), "c") {
			t.Fatalf("new Task holds %v, source holds %v", f.holds(taskID), f.holds(f.source.ID))
		}
	}
	t.Run("same pairs in another order", func(t *testing.T) {
		run(t, func(f *handoffFixture) map[string]any { return f.pick("b", "a") }, http.StatusOK)
	})
	t.Run("another choice", func(t *testing.T) {
		run(t, func(f *handoffFixture) map[string]any { return f.pick("a", "c") }, http.StatusConflict)
	})
	t.Run("default against explicit", func(t *testing.T) {
		run(t, func(*handoffFixture) map[string]any { return defaultChoice }, http.StatusConflict)
	})
	// Unordered: four attempts, two orders of one choice and one other choice.
	t.Run("unordered", func(t *testing.T) {
		f := newHandoffFixture(t, "a", "b", "c")
		tasks0 := f.tasks()
		picks := []map[string]any{f.pick("a", "b"), f.pick("b", "a"), f.pick("a", "b"), f.pick("a", "c")}
		replies := make([]handoffReply, len(picks))
		var wg sync.WaitGroup
		for index := range picks {
			wg.Add(1)
			go func() { defer wg.Done(); replies[index] = f.create("op_handoff_race2", picks[index]) }()
		}
		wg.Wait()
		created := ""
		for _, reply := range replies {
			if reply.status == http.StatusCreated {
				if created != "" {
					t.Fatalf("two Tasks created: %v", replies)
				}
				created = reply.taskID()
			}
		}
		if created == "" || f.tasks() != tasks0+1 || f.turns(created) != 1 || f.ownerMessages(created) != 1 {
			t.Fatalf("created=%q tasks=%d replies=%v", created, f.tasks()-tasks0, replies)
		}
		held := f.holds(created)
		for index, reply := range replies {
			if reply.status == http.StatusCreated {
				continue
			}
			sameChoice := index < 3
			if sameHeld(held, "a", "c") {
				sameChoice = index == 3
			}
			if sameChoice && (reply.status != http.StatusOK || reply.taskID() != created) || !sameChoice && reply.status != http.StatusConflict {
				t.Fatalf("attempt %d = %d %v (new Task holds %v)", index, reply.status, reply.body, held)
			}
		}
		if !sameHeld(held, "a", "b") && !sameHeld(held, "a", "c") {
			t.Fatalf("new Task holds %v", held)
		}
	})
}

// A first attempt that stops after the Task exists and before the handoff
// is answered on retry with that Task: no second Task, one start, no group
// moved by the retry, and the response says the handoff did not happen.
func TestOnboardingTaskHandoffInterruptedBeforeHandoff(t *testing.T) {
	interruptOnce := func(f *handoffFixture) {
		var once sync.Once
		f.server.onboardingCreates.hook = func(stage string, _ store.OnboardingCreate) {
			if stage == "created" {
				hit := false
				once.Do(func() { hit = true })
				if hit {
					panic(http.ErrAbortHandler)
				}
			}
		}
	}
	interrupted := func(f *handoffFixture, op string, choice map[string]any) string {
		t.Helper()
		tasks0 := f.tasks()
		if reply := f.create(op, choice); reply.err == nil {
			t.Fatalf("interrupted attempt answered %d %v", reply.status, reply.body)
		}
		if f.tasks() != tasks0+1 {
			t.Fatalf("interrupted attempt made %d Tasks", f.tasks()-tasks0)
		}
		items, err := f.database.ListTaskCloneSources(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.ID != f.source.ID && item.Title == "接续" && f.turns(item.ID) == 0 {
				if len(f.holds(item.ID)) != 0 {
					t.Fatalf("interrupted Task holds %v", f.holds(item.ID))
				}
				return item.ID
			}
		}
		t.Fatal("interrupted Task not found")
		return ""
	}
	t.Run("explicit choice", func(t *testing.T) {
		f := newHandoffFixture(t, "a", "b", "c")
		choice := f.pick("a", "b")
		interruptOnce(f)
		taskID := interrupted(f, "op_handoff_cut1", choice)
		tasks := f.tasks()
		// The source changes: b leaves, d arrives.
		f.unbindSource("b")
		f.bindSource("d")
		for attempt := 1; attempt <= 2; attempt++ {
			reply := f.create("op_handoff_cut1", choice)
			if reply.status != http.StatusOK || reply.taskID() != taskID || (reply.body["started"] != true || reply.body["start_state"] != "started") || len(reply.missing()) != 2 || len(reply.warnings()) != 1 {
				t.Fatalf("retry %d = %d %v", attempt, reply.status, reply.body)
			}
		}
		for name, extra := range map[string]map[string]any{"default": defaultChoice, "other choice": f.pick("a", "c")} {
			if reply := f.create("op_handoff_cut1", extra); reply.status != http.StatusConflict || reply.body["object_id"] != taskID {
				t.Fatalf("%s retry = %d %v", name, reply.status, reply.body)
			}
		}
		if f.tasks() != tasks || f.turns(taskID) != 1 || f.ownerMessages(taskID) != 1 || len(f.holds(taskID)) != 0 || !sameHeld(f.holds(f.source.ID), "a", "c", "d") {
			t.Fatalf("tasks=%d turns=%d messages=%d Task holds %v source holds %v", f.tasks()-tasks, f.turns(taskID), f.ownerMessages(taskID), f.holds(taskID), f.holds(f.source.ID))
		}
	})
	t.Run("default choice", func(t *testing.T) {
		f := newHandoffFixture(t, "a")
		interruptOnce(f)
		taskID := interrupted(f, "op_handoff_cut2", defaultChoice)
		tasks := f.tasks()
		// The source now holds another single group; it is not the one meant.
		f.unbindSource("a")
		f.bindSource("b")
		for attempt := 1; attempt <= 2; attempt++ {
			reply := f.create("op_handoff_cut2", defaultChoice)
			handoff, _ := reply.body["channel_handoff"].(map[string]any)
			if reply.status != http.StatusOK || reply.taskID() != taskID || (reply.body["started"] != true || reply.body["start_state"] != "started") || handoff["selection"] != "default" || len(reply.warnings()) != 1 {
				t.Fatalf("retry %d = %d %v", attempt, reply.status, reply.body)
			}
		}
		for name, extra := range map[string]map[string]any{"explicit new group": f.pick("b"), "no handoff": {"clone_channel": false}} {
			if reply := f.create("op_handoff_cut2", extra); reply.status != http.StatusConflict || reply.body["object_id"] != taskID {
				t.Fatalf("%s retry = %d %v", name, reply.status, reply.body)
			}
		}
		if f.tasks() != tasks || f.turns(taskID) != 1 || f.ownerMessages(taskID) != 1 || len(f.holds(taskID)) != 0 || !sameHeld(f.holds(f.source.ID), "b") {
			t.Fatalf("tasks=%d turns=%d messages=%d Task holds %v source holds %v", f.tasks()-tasks, f.turns(taskID), f.ownerMessages(taskID), f.holds(taskID), f.holds(f.source.ID))
		}
	})
	t.Run("explicit then default after the source kept its group", func(t *testing.T) {
		f := newHandoffFixture(t, "a")
		choice := f.pick("a")
		interruptOnce(f)
		taskID := interrupted(f, "op_handoff_cut3", choice)
		// The default would point at the same group a, but it is another request.
		if reply := f.create("op_handoff_cut3", defaultChoice); reply.status != http.StatusConflict || reply.body["object_id"] != taskID {
			t.Fatalf("default retry = %d %v", reply.status, reply.body)
		}
		if f.turns(taskID) != 0 || len(f.holds(taskID)) != 0 || !sameHeld(f.holds(f.source.ID), "a") {
			t.Fatalf("after conflict turns=%d Task holds %v source holds %v", f.turns(taskID), f.holds(taskID), f.holds(f.source.ID))
		}
		// The ordinary Start action shares the one first message: whatever it
		// answers for this Task (not a draft), it sends nothing a later check
		// or replay would send again.
		if reply := f.post("/api/v1/tasks/"+taskID+"/start", map[string]any{}); reply.err != nil || (reply.status != http.StatusOK && reply.status != http.StatusConflict) {
			t.Fatalf("start = %d %v %v", reply.status, reply.body, reply.err)
		}
		// The guide's re-verify entry starts the first Turn once and never
		// completes the handoff that was cut off.
		for attempt := 1; attempt <= 2; attempt++ {
			reply := f.onboardingStart(taskID, "op_handoff_cut3")
			if reply.err != nil || reply.status != http.StatusOK || reply.body["start_state"] != "started" {
				t.Fatalf("re-verify %d = %d %v %v", attempt, reply.status, reply.body, reply.err)
			}
		}
		if f.turns(taskID) != 1 || f.ownerMessages(taskID) != 1 || len(f.holds(taskID)) != 0 || !sameHeld(f.holds(f.source.ID), "a") {
			t.Fatalf("after re-verify turns=%d messages=%d Task holds %v source holds %v", f.turns(taskID), f.ownerMessages(taskID), f.holds(taskID), f.holds(f.source.ID))
		}
		// A replay of the same request after all that: the same Task, started,
		// still one message and one Turn, nothing moved.
		if reply := f.create("op_handoff_cut3", choice); reply.status != http.StatusOK || reply.taskID() != taskID || reply.body["start_state"] != "started" || len(reply.missing()) != 1 {
			t.Fatalf("replay after start = %d %v", reply.status, reply.body)
		}
		if f.turns(taskID) != 1 || f.ownerMessages(taskID) != 1 || len(f.holds(taskID)) != 0 || !sameHeld(f.holds(f.source.ID), "a") {
			t.Fatalf("after replay turns=%d messages=%d Task holds %v source holds %v", f.turns(taskID), f.ownerMessages(taskID), f.holds(taskID), f.holds(f.source.ID))
		}
	})
}

// onboardingStart posts the guide's re-verify entry for a Task.
func (f *handoffFixture) onboardingStart(taskID, op string) handoffReply {
	return f.post("/api/v1/tasks/"+taskID+"/onboarding-start", map[string]any{"onboarding_operation_id": op})
}

// post sends a JSON POST as the owner.
func (f *handoffFixture) post(path string, payload map[string]any) handoffReply {
	data, _ := json.Marshal(payload)
	request, err := http.NewRequest(http.MethodPost, f.url+path, bytes.NewReader(data))
	if err != nil {
		return handoffReply{err: err}
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", f.csrf)
	response, err := f.client.Do(request)
	if err != nil {
		return handoffReply{err: err}
	}
	defer response.Body.Close()
	reply := handoffReply{status: response.StatusCode}
	reply.err = json.NewDecoder(response.Body).Decode(&reply.body)
	return reply
}
