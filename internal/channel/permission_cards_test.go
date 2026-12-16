package channel

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/cmd/aha/assembly"
	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

type permissionCardFixture struct {
	ctx          context.Context
	database     *store.Store
	appService   *app.Service
	service      *Service
	instance     domain.ChannelInstance
	conversation domain.ChannelConversation
	task         domain.Task
	identity     domain.ChannelIdentityLink
	now          time.Time
	path         string
}

func newPermissionCardFixture(t *testing.T, executor app.Executor) *permissionCardFixture {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	database, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.CreateOwner(ctx, domain.Owner{ID: "owner-card", Username: "owner", PasswordHash: "hash", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	project := domain.Project{ID: "project-card", Name: "Card", CreatedAt: now, UpdatedAt: now}
	if err := database.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	workspace := domain.Workspace{
		ID: "workspace-card", ProjectID: project.ID, Name: "Card", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateWorkspace(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{
		ID: "feishu", ProviderKey: "feishu", DisplayName: "Feishu", ManifestVersion: 1,
		PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1, ExecutablePath: "test",
		ExecutableSHA256: "test", Manifest: map[string]any{}, InstallState: "installed",
		Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now,
	}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	instance := domain.ChannelInstance{
		ID: "instance-card", PluginID: plugin.ID, OwnerID: "owner-card", Name: "Card",
		Status: "ready", Revision: 1, HostProjectID: project.ID, HostWorkspaceID: workspace.ID,
		CreatedAt: now, UpdatedAt: now,
	}
	endpoint := domain.ChannelEndpoint{
		ID: "endpoint-card", InstanceID: instance.ID, Kind: domain.ChannelEndpointGroupDigitalHuman,
		Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateChannelInstance(ctx, instance, []domain.ChannelEndpoint{endpoint}); err != nil {
		t.Fatal(err)
	}
	identity, err := database.BindChannelOwnerIdentity(ctx, domain.ChannelIdentityLink{
		ID: "owner-identity", InstanceID: instance.ID, OwnerID: "owner-card",
		ExternalUserID: "owner-open", Role: "owner", Status: "active", LinkedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	envGroup := domain.EnvGroup{ID: "env-card", Name: "Card", ProviderID: "provider-card", Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertEnvGroup(ctx, envGroup); err != nil {
		t.Fatal(err)
	}
	model := domain.Model{ID: "model-card", DisplayName: "Stub", ProviderID: "provider-card", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	snapshot := domain.RuntimeConfigSnapshot{ID: "runtime-card", WorkspaceID: workspace.ID, Backend: "stub", ModelID: model.ID, WireModel: "stub", EnvGroupID: envGroup.ID, EnvGroupRevision: 1, PermissionsJSON: `{"filesystem":"workspace-write","approval":"never"}`, CreatedAt: now}
	if err := database.CreateRuntimeSnapshot(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	task := domain.Task{ID: "task-card", ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "Card", OriginalRequest: "request", CurrentGoal: "request", Status: domain.TaskActive, RuntimeConfigSnapshotID: snapshot.ID, CollaborationMode: "single", MaxAgents: 1, CreatedAt: now, UpdatedAt: now}
	if err := database.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	conversation := domain.ChannelConversation{
		ID: "conversation-card", InstanceID: instance.ID, EndpointID: endpoint.ID,
		ScopeKeyVersion: 2, ScopeKey: "scope-card", ExternalChatID: "chat-card",
		HostTaskID: task.ID, DisplayName: "Group", Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	session := domain.ChannelSession{
		ID: "session-card", ConversationID: conversation.ID, Generation: 1,
		Mode: "task_route", Status: "active", StartedAt: now,
	}
	if err := database.CreateChannelConversation(ctx, conversation, session); err != nil {
		t.Fatal(err)
	}
	appService := assembly.NewService(database, secretStore, executor)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := appService.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	return &permissionCardFixture{
		ctx: ctx, database: database, appService: appService,
		service:  New(Config{Store: database, App: appService, Secrets: secretStore, DataDir: t.TempDir()}),
		instance: instance, conversation: conversation, task: task, identity: identity, now: now, path: path,
	}
}

func (f *permissionCardFixture) processingReceipt(t *testing.T, id string) domain.ChannelInboxReceipt {
	t.Helper()
	receipt, _, err := f.database.ReceiveChannelInbox(f.ctx, domain.ChannelInboxReceipt{
		ID: id, InstanceID: f.instance.ID, ExternalEventID: "event-" + id,
		EventType: "message", PayloadDigest: "digest-" + id,
		NormalizedPayload: map[string]any{"mentioned_bot": false},
		State:             "processing", LeaseID: "lease-" + id,
		ConversationID: f.conversation.ID, OccurredAt: f.now, ReceivedAt: f.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

// groupReceipt is a group message received under route the way inbound
// processing stores it: the group receipt row records the binding.
func (f *permissionCardFixture) groupReceipt(t *testing.T, id string, route domain.ChannelTaskRoute) domain.ChannelInboxReceipt {
	t.Helper()
	receipt, duplicate, err := f.database.ReceiveChannelGroupMessage(f.ctx, domain.ChannelInboxReceipt{
		ID: id, InstanceID: f.instance.ID, ExternalEventID: "event-" + id,
		EventType: "message", PayloadDigest: "digest-" + id,
		NormalizedPayload: map[string]any{"mentioned_bot": true, "external_chat_id": f.conversation.ExternalChatID},
		State:             "processing", LeaseID: "lease-" + id,
		ConversationID: f.conversation.ID, OccurredAt: f.now, ReceivedAt: f.now,
	}, route, domain.ChannelInboundEnvelope{ExternalChatID: f.conversation.ExternalChatID, MentionedBot: true})
	if err != nil || duplicate {
		t.Fatalf("group receipt %s: duplicate=%v err=%v", id, duplicate, err)
	}
	return receipt
}

func (f *permissionCardFixture) resultCount(t *testing.T, text string) int {
	t.Helper()
	page, err := f.database.ConversationPage(f.ctx, f.task.ID, 0, 0, 200, nil)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, item := range page.Items {
		if item.Kind == "agent_message" && strings.Contains(item.Summary, text) {
			count += 1
		}
	}
	return count
}

func TestSendTaskPermissionRequestCardCreatesOwnerAction(t *testing.T) {
	f := newPermissionCardFixture(t, app.StubExecutor{})
	request := domain.TaskPermissionRequest{
		ID: "task_permission_card", TaskID: f.task.ID, ApplicantName: "张三",
		Action: "push main", Scope: "origin/main", Reason: "联调", Risk: "high",
		Status: "pending", CreatedAt: f.now, UpdatedAt: f.now,
	}
	actionID, err := f.service.SendTaskPermissionRequestCard(f.ctx, f.instance.ID, f.conversation.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	action, err := f.database.ChannelPendingAction(f.ctx, actionID)
	if err != nil || action.Operation != "task_permission" || action.ActorIdentityLinkID != "owner-identity" ||
		action.TargetID != request.ID || !action.ExpiresAt.IsZero() {
		t.Fatalf("action=%#v err=%v", action, err)
	}
}

// Channel card decisions write the same result message the Web path writes.
// The fixture Task is terminal so the test can assert the history-only record
// without depending on a running Agent.
func TestTaskPermissionCardDecisionsNotifyTerminalTask(t *testing.T) {
	f := newPermissionCardFixture(t, app.StubExecutor{})
	clock := f.now
	f.service.now = func() time.Time { return clock }
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := f.database.UpdateTaskStatus(f.ctx, f.task.ID, domain.TaskActive, domain.TaskCompleted, now, now); err != nil {
		t.Fatal(err)
	}
	for index, item := range []struct {
		decision string
		input    string
		want     string
	}{
		{decision: "approved", input: "confirm", want: "owner 已批准"},
		{decision: "rejected", input: "cancel", want: "owner 已拒绝"},
	} {
		clock = f.now
		expectedResults := index + 1
		request, err := f.appService.CreateTaskPermissionRequest(f.ctx, app.TaskPermissionRequestInput{
			TaskID: f.task.ID, ChannelInstanceID: f.instance.ID, ChannelConversationID: f.conversation.ID,
			ApplicantIdentityLinkID: "member-1", ApplicantName: "张三",
			Action: "push main", Reason: "联调", Risk: "medium",
		})
		if err != nil {
			t.Fatal(err)
		}
		actionID, err := f.service.SendTaskPermissionRequestCard(f.ctx, f.instance.ID, f.conversation.ID, request)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.appService.SetTaskPermissionRequestChannelAction(f.ctx, request.ID, actionID); err != nil {
			t.Fatal(err)
		}
		messageID := "message-" + item.decision
		if err := f.database.BindChannelActionProviderMessage(f.ctx, actionID, f.instance.ID, f.conversation.ID, messageID); err != nil {
			t.Fatal(err)
		}
		// New confirmations in the same group must leave this request active.
		other, err := f.database.CreateChannelPendingAction(f.ctx, domain.ChannelPendingAction{
			ID: "exit-" + item.decision, InstanceID: f.instance.ID, ConversationID: f.conversation.ID,
			ActorIdentityLinkID: f.identity.ID, Operation: "exit", TargetType: "task_route",
			Status: "pending", ExpiresAt: f.now.Add(time.Minute), CreatedAt: f.now, UpdatedAt: f.now,
		})
		if err != nil {
			t.Fatal(err)
		}
		clock = f.now.Add(72 * time.Hour)
		if _, claimed, err := f.database.BeginChannelPendingAction(
			f.ctx, other.ID, f.instance.ID, f.conversation.ID, f.identity.ID, "", f.service.now(),
		); claimed || !errors.Is(err, store.ErrChannelRevision) {
			t.Fatalf("claim expired exit confirmation: claimed = %v, err = %v", claimed, err)
		}
		envelope := domain.ChannelInboundEnvelope{
			ExternalChatID: f.conversation.ExternalChatID, ExternalSenderID: f.identity.ExternalUserID,
			CardAction: map[string]any{"action_id": actionID, "provider_message_id": messageID, "decision": item.input},
		}
		receipt := f.processingReceipt(t, "receipt-"+item.decision)
		if err := f.service.processCardAction(f.ctx, receipt, f.instance, envelope); err != nil {
			t.Fatal(err)
		}
		resolved, err := f.database.TaskPermissionRequest(f.ctx, request.ID)
		if err != nil || resolved.Status != item.decision {
			t.Fatalf("resolved request = %#v, err = %v", resolved, err)
		}
		repeat := f.processingReceipt(t, "repeat-"+item.decision)
		if err := f.service.processCardAction(f.ctx, repeat, f.instance, envelope); err != nil {
			t.Fatal(err)
		}
		finished, err := f.database.ChannelInboxReceipt(f.ctx, f.instance.ID, repeat.ID)
		if err != nil || finished.State != "processed" || finished.Outcome != "duplicate_action" {
			t.Fatalf("%s repeat receipt = %#v, err = %v", item.decision, finished, err)
		}
		if count := f.resultCount(t, "渠道权限申请「push main」"); count != expectedResults {
			t.Fatalf("%s result messages = %d, want %d", item.decision, count, expectedResults)
		}
		if count := f.resultCount(t, item.want); count != 1 {
			t.Fatalf("%s decision messages = %d, want 1", item.decision, count)
		}
	}
}

type permissionCardBlockingExecutor struct{ started chan struct{} }

func (e permissionCardBlockingExecutor) Execute(ctx context.Context, _ app.ExecutionRequest, _ func(app.ExecutionEvent)) (app.ExecutionResult, error) {
	close(e.started)
	<-ctx.Done()
	return app.ExecutionResult{}, ctx.Err()
}

func TestTaskPermissionCardApprovalAuthorizesDocumentContinuation(t *testing.T) {
	executor := permissionCardBlockingExecutor{started: make(chan struct{})}
	f := newPermissionCardFixture(t, executor)
	route, err := f.database.ActivateOwnerChannelTaskRoute(f.ctx, f.instance.ID, f.conversation.ID, f.task.ID, f.now)
	if err != nil {
		t.Fatal(err)
	}
	applicant := f.groupReceipt(t, "document-applicant-receipt", route)
	if err := f.database.FinishChannelInbox(f.ctx, applicant.ID, applicant.LeaseID, "processed", f.conversation.ID, "", "delivered_to_task", f.now); err != nil {
		t.Fatal(err)
	}
	request, err := f.appService.CreateTaskPermissionRequest(f.ctx, app.TaskPermissionRequestInput{
		TaskID: f.task.ID, ChannelInstanceID: f.instance.ID, ChannelConversationID: f.conversation.ID,
		InboundReceiptID: applicant.ID, ApplicantIdentityLinkID: "member-1", ApplicantName: "申请人",
		Action: "上传飞书文档附件", Scope: "fixture-doc / report.txt", Reason: "提供审阅附件", Risk: "medium",
	})
	if err != nil {
		t.Fatal(err)
	}
	actionID, err := f.service.SendTaskPermissionRequestCard(f.ctx, f.instance.ID, f.conversation.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.appService.SetTaskPermissionRequestChannelAction(f.ctx, request.ID, actionID); err != nil {
		t.Fatal(err)
	}
	const messageID = "permission-confirmation-card"
	if err := f.database.BindChannelActionProviderMessage(f.ctx, actionID, f.instance.ID, f.conversation.ID, messageID); err != nil {
		t.Fatal(err)
	}
	cardReceipt := f.processingReceipt(t, "document-card-receipt")
	if err := f.service.processCardAction(f.ctx, cardReceipt, f.instance, domain.ChannelInboundEnvelope{
		ExternalChatID: f.conversation.ExternalChatID, ExternalSenderID: f.identity.ExternalUserID,
		CardAction: map[string]any{"action_id": actionID, "provider_message_id": messageID, "decision": "confirm"},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-executor.started:
	case <-time.After(5 * time.Second):
		turn, err := f.database.LatestTurnForAgent(f.ctx, f.task.ID, "main")
		t.Fatalf("continuation did not reach the executor: status=%s error=%s lookup=%v", turn.Status, turn.Error, err)
	}
	turn, err := f.database.LatestTurnForAgent(f.ctx, f.task.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	channelCtx, err := f.database.ChannelContextForReceipt(f.ctx, f.task.ID, turn.ID, cardReceipt.ID)
	if err != nil {
		t.Fatal(err)
	}
	permission, _ := channelCtx["permission_request"].(map[string]any)
	if permission["id"] != request.ID || permission["applicant_receipt_id"] != applicant.ID {
		t.Fatalf("bad card continuation context: %+v", channelCtx)
	}
	binding, err := f.database.ChannelDocumentRoute(f.ctx, f.task.ID, turn)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := f.database.ChannelDocumentWriteTurnScope(f.ctx, turn, binding)
	if err != nil || scope.OwnerOnly || !scope.WriteAllowed || len(scope.PermissionRequestIDs) != 1 || scope.PermissionRequestIDs[0] != request.ID {
		t.Fatalf("Feishu approval scope = %+v, %v", scope, err)
	}
	claims := agentapi.Claims{TaskID: f.task.ID, AgentID: turn.AgentID, TurnID: turn.ID}
	args := []byte(`{"action":"delete_blocks","kind":"docx","token":"test-doc","start_index":0,"end_index":1}`)
	checkWriteResult := func(want string) {
		t.Helper()
		_, err := f.appService.AgentChannelDocumentWrite(f.ctx, claims, false, args)
		var coded interface{ ResultCode() string }
		if !errors.As(err, &coded) || coded.ResultCode() != want {
			t.Fatalf("write result = %v, want %s", err, want)
		}
	}
	// The fixture has no connected Feishu instance. Reaching instance
	// selection proves the write passed the approval gate without any I/O.
	checkWriteResult("channel_doc_instance_unavailable")

	live := f.processingReceipt(t, "unapproved-live-receipt")
	_, item, _, _, err := f.database.EnqueueChannelOwnerMessage(f.ctx, live.ID, live.LeaseID, f.conversation.ID, domain.Message{
		ID: domain.NewID("message"), TaskID: f.task.ID, Role: "user", Sender: "member-1",
		Content: "another operation", CreatedAt: f.now,
	}, turn.AgentID, map[string]any{
		"instance_id": f.instance.ID, "conversation_id": f.conversation.ID, "inbound_receipt_id": live.ID,
		"actor": map[string]any{"identity_link_id": "member-1", "role": "participant"},
		"route": map[string]any{"mode": "task_route", "target_task_id": f.task.ID, "route_id": route.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	delivered, err := f.database.ClaimOwnerInboxForTurn(f.ctx, f.task.ID, turn.AgentID, turn.RoundID, turn.ID, 0, 10)
	if err != nil || len(delivered) != 1 || delivered[0].ID != item.ID {
		t.Fatalf("live delivery = %v, %v", delivered, err)
	}
	checkWriteResult("channel_doc_permission_required")
	audit, err := f.database.BrowserAuditEvents(f.ctx, app.ChannelDocumentWriteToolName, 2)
	if err != nil || len(audit) != 2 ||
		audit[0].Data["result_code"] != "channel_doc_permission_required" || audit[0].Data["permission_request_id"] != nil ||
		audit[1].Data["result_code"] != "channel_doc_instance_unavailable" || audit[1].Data["permission_request_id"] != request.ID {
		t.Fatalf("unexpected document write audit: %+v, %v", audit, err)
	}
}

// A card approval continues on the group's current binding, so a request
// raised under an earlier binding of the group, or one whose receipt never
// recorded a binding, is not approved: it stays pending and has to be raised
// again. A request raised under the current binding is approved.
func TestTaskPermissionCardApprovalNeedsTheRequestsBinding(t *testing.T) {
	executor := permissionCardBlockingExecutor{started: make(chan struct{})}
	f := newPermissionCardFixture(t, executor)
	first, err := f.database.ActivateOwnerChannelTaskRoute(f.ctx, f.instance.ID, f.conversation.ID, f.task.ID, f.now)
	if err != nil {
		t.Fatal(err)
	}
	raise := func(name string, applicant domain.ChannelInboxReceipt) (domain.TaskPermissionRequest, string) {
		t.Helper()
		if err := f.database.FinishChannelInbox(f.ctx, applicant.ID, applicant.LeaseID, "processed", f.conversation.ID, "", "delivered_to_task", f.now); err != nil {
			t.Fatal(err)
		}
		request, err := f.appService.CreateTaskPermissionRequest(f.ctx, app.TaskPermissionRequestInput{
			TaskID: f.task.ID, ChannelInstanceID: f.instance.ID, ChannelConversationID: f.conversation.ID,
			InboundReceiptID: applicant.ID, ApplicantIdentityLinkID: "member-1", ApplicantName: "申请人",
			Action: "push " + name, Reason: "联调", Risk: "medium",
		})
		if err != nil {
			t.Fatal(err)
		}
		actionID, err := f.service.SendTaskPermissionRequestCard(f.ctx, f.instance.ID, f.conversation.ID, request)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.appService.SetTaskPermissionRequestChannelAction(f.ctx, request.ID, actionID); err != nil {
			t.Fatal(err)
		}
		if err := f.database.BindChannelActionProviderMessage(f.ctx, actionID, f.instance.ID, f.conversation.ID, "card-"+name); err != nil {
			t.Fatal(err)
		}
		return request, actionID
	}
	decide := func(name, decision string, request domain.TaskPermissionRequest, actionID string) (error, string) {
		t.Helper()
		err := f.service.processCardAction(f.ctx, f.processingReceipt(t, decision+"-"+name), f.instance, domain.ChannelInboundEnvelope{
			ExternalChatID: f.conversation.ExternalChatID, ExternalSenderID: f.identity.ExternalUserID,
			CardAction: map[string]any{"action_id": actionID, "provider_message_id": "card-" + name, "decision": decision},
		})
		current, lookupErr := f.database.TaskPermissionRequest(f.ctx, request.ID)
		if lookupErr != nil {
			t.Fatal(lookupErr)
		}
		return err, current.Status
	}
	refused := func(name string, request domain.TaskPermissionRequest, actionID string) {
		t.Helper()
		if err, status := decide(name, "confirm", request, actionID); err == nil || !strings.Contains(err.Error(), "重新申请") || status != "pending" {
			t.Fatalf("%s approval err=%v status=%s, want a refusal that leaves it pending", name, err, status)
		}
		// Rejecting it is still possible and clears the way for a new request.
		if err, status := decide(name, "cancel", request, actionID); err != nil || status != "rejected" {
			t.Fatalf("%s rejection err=%v status=%s", name, err, status)
		}
	}

	// Raised under the first binding; the group is then unbound and bound again.
	stale, staleAction := raise("stale", f.groupReceipt(t, "stale-applicant", first))
	if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, first.ID, f.task.ID, f.now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	second, err := f.database.ActivateOwnerChannelTaskRoute(f.ctx, f.instance.ID, f.conversation.ID, f.task.ID, f.now.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	refused("stale", stale, staleAction)
	// A receipt with no group row and no Task inbox context never named a
	// binding, even though it arrived after the current one started.
	late, _, err := f.database.ReceiveChannelInbox(f.ctx, domain.ChannelInboxReceipt{
		ID: "legacy-applicant", InstanceID: f.instance.ID, ExternalEventID: "event-legacy-applicant",
		EventType: "message", PayloadDigest: "digest-legacy-applicant", NormalizedPayload: map[string]any{"mentioned_bot": true},
		State: "processing", LeaseID: "lease-legacy-applicant", ConversationID: f.conversation.ID,
		OccurredAt: f.now.Add(3 * time.Second), ReceivedAt: f.now.Add(3 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy, legacyAction := raise("legacy", late)
	refused("legacy", legacy, legacyAction)
	current, currentAction := raise("current", f.groupReceipt(t, "current-applicant", second))
	if err, status := decide("current", "confirm", current, currentAction); err != nil || status != "approved" {
		t.Fatalf("current approval err=%v status=%s", err, status)
	}
	select {
	case <-executor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the current request's continuation did not start")
	}
}
