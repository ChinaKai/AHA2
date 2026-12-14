package channel

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// privateChatActionFixture: the Owner private chat bound to Task One, whose
// running Turn took one message from it. Task Two is another normal Task.
type privateChatActionFixture struct {
	ctx              context.Context
	now              time.Time
	database         *store.Store
	service          *Service
	instance         domain.ChannelInstance
	chat             domain.ChannelConversation
	taskOne, taskTwo domain.Task
	routeOne         domain.ChannelTaskRoute
	claims           agentapi.Claims
	receiptID        string
}

func newPrivateChatActionFixture(t *testing.T) *privateChatActionFixture {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	now := time.Now().UTC()
	f := &privateChatActionFixture{ctx: ctx, now: now, database: database}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(database.CreateOwner(ctx, domain.Owner{ID: "owner-dm", Username: "owner", PasswordHash: "hash", CreatedAt: now}))
	project := domain.Project{ID: "project-dm", Name: "DM", CreatedAt: now, UpdatedAt: now}
	must(database.CreateProject(ctx, project))
	workspace := domain.Workspace{ID: "workspace-dm", ProjectID: project.ID, Name: "DM", Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now}
	must(database.CreateWorkspace(ctx, workspace))
	plugin := domain.ChannelPlugin{ID: "feishu", ProviderKey: "feishu", DisplayName: "Feishu", ManifestVersion: 1, PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1,
		ExecutablePath: "test", ExecutableSHA256: "test", Manifest: map[string]any{}, InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now}
	must(database.UpsertChannelPlugin(ctx, plugin))
	f.instance = domain.ChannelInstance{ID: "instance-dm", PluginID: plugin.ID, OwnerID: "owner-dm", Name: "团队飞书", Status: "ready", Revision: 1,
		HostProjectID: project.ID, HostWorkspaceID: workspace.ID, CreatedAt: now, UpdatedAt: now}
	endpoint := domain.ChannelEndpoint{ID: "endpoint-dm", InstanceID: f.instance.ID, Kind: domain.ChannelEndpointAssistantDM, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now}
	must(database.CreateChannelInstance(ctx, f.instance, []domain.ChannelEndpoint{endpoint}))
	identity, err := database.BindChannelOwnerIdentity(ctx, domain.ChannelIdentityLink{ID: "owner-identity-dm", InstanceID: f.instance.ID, OwnerID: "owner-dm",
		ExternalUserID: "owner-open", Role: "owner", DisplayName: "Owner", Status: "active", LinkedAt: now})
	must(err)
	envGroup := domain.EnvGroup{ID: "env-dm", Name: "DM", ProviderID: "provider-dm", Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	must(database.UpsertEnvGroup(ctx, envGroup))
	model := domain.Model{ID: "model-dm", DisplayName: "Stub", ProviderID: "provider-dm", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now}
	must(database.UpsertModel(ctx, model))
	snapshot := domain.RuntimeConfigSnapshot{ID: "runtime-dm", WorkspaceID: workspace.ID, Backend: "stub", ModelID: model.ID, WireModel: "stub", EnvGroupID: envGroup.ID, EnvGroupRevision: 1,
		PermissionsJSON: `{"filesystem":"workspace-write","approval":"never"}`, CreatedAt: now}
	must(database.CreateRuntimeSnapshot(ctx, snapshot))
	task := func(id string) domain.Task {
		item := domain.Task{ID: id, Code: id, ProjectID: project.ID, WorkspaceID: workspace.ID, Title: id, OriginalRequest: "request", CurrentGoal: "request", Status: domain.TaskActive,
			RuntimeConfigSnapshotID: snapshot.ID, CollaborationMode: "single", MaxAgents: 1, CreatedAt: now, UpdatedAt: now}
		must(database.CreateTask(ctx, item))
		return item
	}
	f.taskOne, f.taskTwo = task("task-one"), task("task-two")
	f.chat = domain.ChannelConversation{ID: "conversation-dm", InstanceID: f.instance.ID, EndpointID: endpoint.ID, ScopeKeyVersion: 2, ScopeKey: "scope-dm",
		ExternalChatID: "chat-owner", Status: "active", CreatedAt: now, UpdatedAt: now}
	must(database.CreateChannelConversation(ctx, f.chat, domain.ChannelSession{ID: "session-dm", ConversationID: f.chat.ID, Generation: 1, Mode: "assistant", Status: "active", StartedAt: now}))
	f.routeOne, err = database.ActivateOwnerChannelTaskRoute(ctx, f.instance.ID, f.chat.ID, f.taskOne.ID, now)
	must(err)

	// Task One's running Turn took one private-chat message under that binding.
	message := domain.Message{ID: "message-dm", TaskID: f.taskOne.ID, Role: "user", Sender: "owner", Content: "start", CreatedAt: now}
	round := domain.TaskRound{ID: "round-dm", TaskID: f.taskOne.ID, InputMessageID: message.ID, Status: domain.RoundRunning, CreatedAt: now, StartedAt: now}
	turn := domain.Turn{ID: "turn-dm", TaskID: f.taskOne.ID, RoundID: round.ID, AgentID: "main", InputMessageID: message.ID, Status: domain.TurnRunning,
		RuntimeConfigSnapshotID: snapshot.ID, InboxBatchID: "batch-dm", Attempt: 1, Required: true, QueuedAt: now}
	_, _, err = database.CreateMessageRoundAndTurn(ctx, message, round, turn)
	must(err)
	f.receiptID = "channel_inbox_dm_1"
	_, err = database.EnqueueAgentRoute(ctx, domain.AgentInboxItem{
		ID: "inbox-dm-1", TaskID: f.taskOne.ID, RoundID: round.ID, TargetAgentID: "main", SourceAgentID: "owner", SourceKind: "owner_message",
		Content: "私聊：退出这个任务", Status: "pending", CreatedAt: now,
		Payload: map[string]any{"channel_receipt_id": f.receiptID, "channel_context": map[string]any{
			"endpoint": domain.ChannelEndpointAssistantDM, "instance_id": f.instance.ID, "instance_name": f.instance.Name, "conversation_id": f.chat.ID,
			"inbound_receipt_id": f.receiptID, "route": map[string]any{"mode": "task_route", "route_id": f.routeOne.ID, "target_task_id": f.taskOne.ID},
			"actor": map[string]any{"identity_link_id": identity.ID, "role": "owner", "is_owner": true, "display_name": "Owner"},
		}},
	})
	must(err)
	taken, err := database.ClaimOwnerInboxForTurn(ctx, f.taskOne.ID, "main", round.ID, turn.ID, 0, 20)
	if err != nil || len(taken) != 1 {
		t.Fatalf("the Turn took %d messages err=%v", len(taken), err)
	}
	appService := app.NewService(database, nil, nil)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = appService.Shutdown(shutdownCtx)
	})
	f.service = New(Config{Store: database, App: appService, DataDir: t.TempDir()})
	f.claims = agentapi.Claims{TaskID: f.taskOne.ID, AgentID: "main", TurnID: turn.ID}
	return f
}

// cards counts the confirmation cards queued for the private chat.
func (f *privateChatActionFixture) cards(t *testing.T) int {
	t.Helper()
	deliveries, err := f.database.ChannelDeliveries(f.ctx, f.instance.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, delivery := range deliveries {
		if delivery.ConversationID == f.chat.ID && delivery.SemanticPayload["kind"] == "confirmation" {
			count++
		}
	}
	return count
}

// A private-chat handoff can land while Task One's Turn is asking for a card
// (after the service checked the binding, before the card is written). Here
// the clock read that stamps the card runs the handoff: the chat moves to
// Task Two, which already shows its own exit card. The old Turn's request,
// with its message named or by default, writes nothing: no card, no
// delivery, Task Two's card stays pending and the chat stays with Task Two.
// Without a handoff the same requests write their card as before.
func TestPrivateChatCardIsWrittenOnlyUnderTheBindingItsMessageCameUnder(t *testing.T) {
	cases := []struct {
		name      string
		input     func(f *privateChatActionFixture) ActionPreviewInput
		handoff   bool
		wantOwner string
	}{
		{"exit, message named", func(f *privateChatActionFixture) ActionPreviewInput {
			return ActionPreviewInput{Operation: "exit", InboundReceiptID: f.receiptID}
		}, true, ""},
		{"exit, by default", func(f *privateChatActionFixture) ActionPreviewInput {
			return ActionPreviewInput{Operation: "exit"}
		}, true, ""},
		{"status change, message named", func(f *privateChatActionFixture) ActionPreviewInput {
			return ActionPreviewInput{Operation: "status_change", TargetID: f.taskOne.ID, InboundReceiptID: f.receiptID, Intent: map[string]any{"action": "complete"}}
		}, true, ""},
		{"exit, no handoff", func(f *privateChatActionFixture) ActionPreviewInput {
			return ActionPreviewInput{Operation: "exit", InboundReceiptID: f.receiptID}
		}, false, "task-one"},
		{"exit by default, no handoff", func(f *privateChatActionFixture) ActionPreviewInput {
			return ActionPreviewInput{Operation: "exit"}
		}, false, "task-one"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newPrivateChatActionFixture(t)
			var taskTwoCard domain.ChannelPendingAction
			fired := false
			f.service.now = func() time.Time {
				if tc.handoff && !fired {
					fired = true
					if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, f.routeOne.ID, f.taskOne.ID, f.now); err != nil {
						t.Fatal(err)
					}
					routeTwo, err := f.database.ActivateOwnerChannelTaskRoute(f.ctx, f.instance.ID, f.chat.ID, f.taskTwo.ID, f.now)
					if err != nil {
						t.Fatal(err)
					}
					taskTwoCard, err = f.database.CreateChannelPendingAction(f.ctx, domain.ChannelPendingAction{
						ID: "task-two-card", InstanceID: f.instance.ID, ConversationID: f.chat.ID, ActorIdentityLinkID: "owner-identity-dm",
						Operation: "exit", TargetType: "task_route", TargetID: f.taskTwo.ID, Intent: map[string]any{},
						Preview:      map[string]any{"operation": "exit", "task_id": f.taskTwo.ID},
						Precondition: map[string]any{"route_id": routeTwo.ID, "task_id": f.taskTwo.ID}, PreconditionHash: "task-two",
						Status: "pending", ExpiresAt: f.now.Add(time.Hour), CreatedAt: f.now, UpdatedAt: f.now,
					})
					if err != nil {
						t.Fatal(err)
					}
				}
				return f.now
			}
			cardsBefore := f.cards(t)
			action, err := f.service.PreviewAgentAction(f.ctx, f.claims, tc.input(f))
			holder, holderErr := f.database.ActiveChannelTaskRoute(f.ctx, f.chat.ID)
			if holderErr != nil {
				t.Fatal(holderErr)
			}
			if !tc.handoff {
				if err != nil || action.TargetID != tc.wantOwner || f.cards(t) != cardsBefore+1 || holder.TargetTaskID != f.taskOne.ID {
					t.Fatalf("normal card: action=%+v err=%v cards %d→%d holder=%s", action, err, cardsBefore, f.cards(t), holder.TargetTaskID)
				}
				if action.Operation == "exit" && action.Precondition["route_id"] != f.routeOne.ID {
					t.Fatalf("exit card releases %v, want %s", action.Precondition["route_id"], f.routeOne.ID)
				}
				t.Logf("evidence %s: card %s target=%s cards %d→%d", tc.name, action.Operation, action.TargetID, cardsBefore, f.cards(t))
				return
			}
			routeErr, isRouteErr := store.IsChannelRouteError(err)
			if !fired || !isRouteErr || routeErr.Code != store.ChannelRouteErrorRouteChanged {
				t.Fatalf("after the handoff: fired=%v action=%+v err=%v", fired, action, err)
			}
			current, lookupErr := f.database.ChannelPendingAction(f.ctx, taskTwoCard.ID)
			if lookupErr != nil || current.Status != "pending" {
				t.Fatalf("Task Two's card=%+v err=%v, want it still pending", current, lookupErr)
			}
			// Only Task Two's card was queued; the chat stays with Task Two.
			if got := f.cards(t); got != cardsBefore+1 || holder.TargetTaskID != f.taskTwo.ID {
				t.Fatalf("cards %d→%d holder=%s", cardsBefore, got, holder.TargetTaskID)
			}
			t.Logf("evidence %s with a handoff mid-request: %s; Task Two card %s; cards %d→%d (Task Two's only); holder=%s",
				tc.name, routeErr.Code, current.Status, cardsBefore, f.cards(t), holder.TargetTaskID)
		})
	}
}
