package app

import (
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestTaskPermissionRequestLifecycle(t *testing.T) {
	fixture := newPetTaskFixture(t)
	now := fixture.service.now().UTC()
	project := domain.Project{ID: "project-permission", Name: "Permission", ProjectType: "local", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-permission", ProjectID: project.ID, Name: "Permission",
		Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := fixture.database.CreateProject(fixture.ctx, project); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.CreateWorkspace(fixture.ctx, workspace); err != nil {
		t.Fatal(err)
	}
	task, err := fixture.service.CreateTask(fixture.ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "Permission task", Request: "request",
		ModelID: fixture.model.ID, Isolation: "inplace", Filesystem: "workspace-write",
		Approval: "never", CollaborationMode: "single", MaxAgents: 1,
		KnowledgePolicy: "inherit", StartMode: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := fixture.service.CreateTaskPermissionRequest(fixture.ctx, TaskPermissionRequestInput{
		TaskID: task.ID, ChannelInstanceID: "instance-1", ChannelConversationID: "conversation-1",
		ApplicantIdentityLinkID: "member-1", ApplicantName: "张三", ApplicantIsBot: true,
		Action: "push main", Scope: "origin/main", Reason: "联调需要", Risk: "high",
	})
	if err != nil {
		t.Fatal(err)
	}
	if request.Status != "pending" || request.ApplicantName != "张三" {
		t.Fatalf("request=%#v", request)
	}
	if _, err := fixture.service.CreateTaskPermissionRequest(fixture.ctx, TaskPermissionRequestInput{
		TaskID: task.ID, Action: "second action", Reason: "should be blocked",
	}); err == nil {
		t.Fatal("second pending permission request was accepted")
	}
	resolved, changed, err := fixture.service.ResolveTaskPermissionRequest(
		fixture.ctx, request.ID, "approve", "owner-1", "Owner", "同意",
	)
	if err != nil || !changed || resolved.Status != "approved" {
		t.Fatalf("resolved=%#v changed=%v err=%v", resolved, changed, err)
	}
	if _, changed, err := fixture.service.ResolveTaskPermissionRequest(
		fixture.ctx, request.ID, "reject", "owner-1", "Owner", "重复",
	); err != nil || changed {
		t.Fatalf("second resolve changed=%v err=%v", changed, err)
	}
}

func TestTaskPermissionApprovalContinuationKeepsChannelRoute(t *testing.T) {
	fixture := newPetTaskFixture(t)
	now := fixture.service.now().UTC()
	project := domain.Project{
		ID: "project-permission-continuation", Name: "Permission continuation",
		ProjectType: "local", CreatedAt: now, UpdatedAt: now,
	}
	workspace := domain.Workspace{
		ID: "workspace-permission-continuation", ProjectID: project.ID, Name: "Permission continuation",
		Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := fixture.database.CreateProject(fixture.ctx, project); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.CreateWorkspace(fixture.ctx, workspace); err != nil {
		t.Fatal(err)
	}
	task, err := fixture.service.CreateTask(fixture.ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "Permission continuation", Request: "request",
		ModelID: fixture.model.ID, Isolation: "inplace", Filesystem: "workspace-write",
		Approval: "never", CollaborationMode: "single", MaxAgents: 1,
		KnowledgePolicy: "inherit", StartMode: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.StartTask(fixture.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{
		ID: "continuation-plugin", ProviderKey: "feishu", DisplayName: "Feishu",
		ManifestVersion: 1, PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1,
		InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now,
	}
	if err := fixture.database.UpsertChannelPlugin(fixture.ctx, plugin); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.CreateOwner(fixture.ctx, domain.Owner{
		ID: "continuation-owner", Username: "continuation-owner", PasswordHash: "hash", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	instance := domain.ChannelInstance{
		ID: "continuation-instance", PluginID: plugin.ID, OwnerID: "continuation-owner",
		RuntimeDeviceID: "device", Name: "Continuation", Status: "ready", Revision: 1,
		HostProjectID: project.ID, HostWorkspaceID: workspace.ID,
		OwnerBound: true, CredentialConfigured: true,
		CreatedAt: now, UpdatedAt: now,
	}
	endpoint := domain.ChannelEndpoint{
		ID: "continuation-endpoint", InstanceID: instance.ID,
		Kind: domain.ChannelEndpointGroupDigitalHuman, Enabled: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := fixture.database.CreateChannelInstance(fixture.ctx, instance, []domain.ChannelEndpoint{endpoint}); err != nil {
		t.Fatal(err)
	}
	conversation := domain.ChannelConversation{
		ID: "continuation-conversation", InstanceID: instance.ID, EndpointID: endpoint.ID,
		ScopeKeyVersion: 1, ScopeKey: "scope", DisplayName: "Continuation Group",
		HostTaskID: task.ID, Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := fixture.database.CreateChannelConversation(fixture.ctx, conversation, domain.ChannelSession{
		ID: "continuation-session", ConversationID: conversation.ID, Generation: 1,
		Mode: "task_route", Status: "active", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.ActivateOwnerChannelTaskRoute(
		fixture.ctx, instance.ID, conversation.ID, task.ID, now,
	); err != nil {
		t.Fatal(err)
	}
	// A group message received under the current binding, stored the way
	// inbound processing stores it (the group receipt row names the binding).
	// pinned=false leaves out that record, like data from before bindings
	// were recorded.
	receive := func(id string, at time.Time, pinned bool) domain.ChannelInboxReceipt {
		t.Helper()
		item := domain.ChannelInboxReceipt{
			ID: id, InstanceID: instance.ID, ExternalEventID: "event-" + id,
			EventType: "message", PayloadDigest: "digest-" + id, NormalizedPayload: map[string]any{"mentioned_bot": true},
			State: "processed", ConversationID: conversation.ID, Outcome: "delivered_to_task",
			OccurredAt: at, ReceivedAt: at, ProcessedAt: at,
		}
		var stored domain.ChannelInboxReceipt
		var err error
		if pinned {
			route, routeErr := fixture.database.ActiveChannelTaskRoute(fixture.ctx, conversation.ID)
			if routeErr != nil {
				t.Fatal(routeErr)
			}
			stored, _, err = fixture.database.ReceiveChannelGroupMessage(fixture.ctx, item, route, domain.ChannelInboundEnvelope{ExternalChatID: conversation.ExternalChatID, MentionedBot: true})
		} else {
			stored, _, err = fixture.database.ReceiveChannelInbox(fixture.ctx, item)
		}
		if err != nil {
			t.Fatal(err)
		}
		return stored
	}
	receipt := receive("continuation-receipt", now, true)
	request, err := fixture.service.CreateTaskPermissionRequest(fixture.ctx, TaskPermissionRequestInput{
		TaskID: task.ID, InboundReceiptID: receipt.ID, ChannelInstanceID: instance.ID,
		ChannelConversationID: conversation.ID, ApplicantIdentityLinkID: "continuation-member",
		ApplicantName: "张三", Action: "push main", Reason: "联调需要", Risk: "medium",
	})
	if err != nil {
		t.Fatal(err)
	}
	resolved, changed, err := fixture.service.ResolveTaskPermissionRequest(
		fixture.ctx, request.ID, "approve", "", "Owner", "同意",
	)
	if err != nil || !changed {
		t.Fatalf("resolved=%#v changed=%v err=%v", resolved, changed, err)
	}
	turn, err := fixture.service.SubmitTaskPermissionApprovalContinuation(
		fixture.ctx, resolved, "Owner 已批准权限申请，请继续执行。",
	)
	if err != nil {
		t.Fatal(err)
	}
	channelContext, err := fixture.database.ChannelContextForReceipt(fixture.ctx, task.ID, turn.ID, receipt.ID)
	if err != nil {
		t.Fatal(err)
	}
	route, _ := channelContext["route"].(map[string]any)
	permission, _ := channelContext["permission_request"].(map[string]any)
	if route["mode"] != "task_route" || channelContext["endpoint"] != domain.ChannelEndpointGroupDigitalHuman ||
		channelContext["inbound_receipt_id"] != receipt.ID ||
		permission["decision"] != "approved" ||
		permission["applicant_identity_link_id"] != "continuation-member" ||
		permission["applicant_receipt_id"] != receipt.ID {
		t.Fatalf("continuation channel context=%#v", channelContext)
	}
	if conversationStatus, err := fixture.database.ChannelInboxReceipt(
		fixture.ctx, instance.ID, receipt.ID,
	); err != nil || conversationStatus.State != "processed" {
		t.Fatalf("continuation changed receipt state=%#v err=%v", conversationStatus, err)
	}
	binding, err := fixture.database.ChannelDocumentRoute(fixture.ctx, task.ID, turn)
	if err != nil {
		t.Fatal(err)
	}
	if scope, err := fixture.database.ChannelDocumentWriteTurnScope(fixture.ctx, turn, binding); err != nil || scope.OwnerOnly || !scope.WriteAllowed {
		t.Fatalf("Web continuation scope = %+v, %v", scope, err)
	}
	if route["route_id"] == "" || route["route_id"] == nil {
		t.Fatalf("continuation does not name its binding: %#v", route)
	}

	// A request raised before the group was unbound and bound again cannot be
	// tied to the new binding: approving it resumes nothing, and the earlier
	// approval's Turn no longer grants document writes.
	raise := func(name string, at time.Time, pinned bool) domain.TaskPermissionRequest {
		t.Helper()
		item := receive("continuation-receipt-"+name, at, pinned)
		request, err := fixture.service.CreateTaskPermissionRequest(fixture.ctx, TaskPermissionRequestInput{
			TaskID: task.ID, InboundReceiptID: item.ID, ChannelInstanceID: instance.ID,
			ChannelConversationID: conversation.ID, ApplicantIdentityLinkID: "continuation-member",
			ApplicantName: "张三", Action: "push " + name, Reason: "联调需要", Risk: "medium",
		})
		if err != nil {
			t.Fatal(err)
		}
		approved, changed, err := fixture.service.ResolveTaskPermissionRequest(fixture.ctx, request.ID, "approve", "", "Owner", "同意")
		if err != nil || !changed {
			t.Fatalf("resolve %s: %#v changed=%v err=%v", name, approved, changed, err)
		}
		return approved
	}
	stale := raise("before-rebind", now.Add(time.Second), true)
	oldRoute, err := fixture.database.ActiveChannelTaskRoute(fixture.ctx, conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.ExitOwnerChannelTaskRoute(fixture.ctx, oldRoute.ID, task.ID, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.ActivateOwnerChannelTaskRoute(fixture.ctx, instance.ID, conversation.ID, task.ID, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.SubmitTaskPermissionApprovalContinuation(fixture.ctx, stale, "Owner 已批准权限申请，请继续执行。"); err == nil || !strings.Contains(err.Error(), "重新申请") {
		t.Fatalf("continuation of a request from the earlier binding: %v", err)
	}
	if rebound, err := fixture.database.ChannelDocumentRoute(fixture.ctx, task.ID, turn); err == nil {
		if scope, err := fixture.database.ChannelDocumentWriteTurnScope(fixture.ctx, turn, rebound); err == nil && scope.WriteAllowed {
			t.Fatalf("earlier approval still grants writes on the new binding: %+v", scope)
		}
	}
	// A request whose receipt never recorded a binding is refused even though
	// it arrived after the current binding started.
	unproven := raise("unproven", now.Add(3*time.Second), false)
	if _, err := fixture.service.SubmitTaskPermissionApprovalContinuation(fixture.ctx, unproven, "Owner 已批准权限申请，请继续执行。"); err == nil || !strings.Contains(err.Error(), "重新申请") {
		t.Fatalf("continuation of a request without a recorded binding: %v", err)
	}
	// A request raised under the current binding still resumes and writes.
	fresh := raise("after-rebind", now.Add(4*time.Second), true)
	freshTurn, err := fixture.service.SubmitTaskPermissionApprovalContinuation(fixture.ctx, fresh, "Owner 已批准权限申请，请继续执行。")
	if err != nil {
		t.Fatal(err)
	}
	freshBinding, err := fixture.database.ChannelDocumentRoute(fixture.ctx, task.ID, freshTurn)
	if err != nil {
		t.Fatal(err)
	}
	if scope, err := fixture.database.ChannelDocumentWriteTurnScope(fixture.ctx, freshTurn, freshBinding); err != nil || !scope.WriteAllowed {
		t.Fatalf("current-binding continuation scope = %+v, %v", scope, err)
	}
}
