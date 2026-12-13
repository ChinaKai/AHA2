package app

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

type stubPetChannelSender struct {
	calls          int
	taskID         string
	turnID         string
	requestID      string
	message        string
	mentions       []string
	request        PetChannelSendRequest
	enabledCalls   int
	enabled        bool
	revision       int
	lifecycleCalls int
	lifecycle      string
}

func (s *stubPetChannelSender) SendPetTaskChannelMessage(_ context.Context, request PetChannelSendRequest) (domain.ChannelDelivery, error) {
	s.calls++
	s.request = request
	s.taskID, s.turnID, s.requestID, s.message, s.mentions = request.TaskID, request.TurnID, request.RequestID, request.Message, request.MentionIDs
	return domain.ChannelDelivery{ID: "delivery-test"}, nil
}

func (s *stubPetChannelSender) SetInstanceEnabled(_ context.Context, _, id string, enabled bool, expectedRevision int) (domain.ChannelInstance, error) {
	s.enabledCalls++
	s.enabled, s.revision = enabled, expectedRevision
	return domain.ChannelInstance{ID: id, Status: "disabled"}, nil
}

func (s *stubPetChannelSender) ResetBinding(_ context.Context, _, id string, expectedRevision int) (domain.ChannelInstance, error) {
	s.lifecycleCalls++
	s.lifecycle, s.revision = "reset", expectedRevision
	return domain.ChannelInstance{ID: id}, nil
}

func (s *stubPetChannelSender) ArchiveInstance(_ context.Context, _, id string, expectedRevision int) (domain.ChannelInstance, error) {
	s.lifecycleCalls++
	s.lifecycle, s.revision = "archive", expectedRevision
	return domain.ChannelInstance{ID: id, Retired: true}, nil
}

func (s *stubPetChannelSender) PurgeInstance(_ context.Context, _, id string, expectedRevision int) (domain.ChannelInstance, error) {
	s.lifecycleCalls++
	s.lifecycle, s.revision = "purge", expectedRevision
	return domain.ChannelInstance{ID: id}, nil
}

type stubPetSecurityApplier struct {
	calls          int
	validateOrigin bool
	accessScope    string
}

func (s *stubPetSecurityApplier) ApplyPetSecuritySettings(_ context.Context, validateOrigin bool, accessScope string) (domain.SecuritySettings, error) {
	s.calls++
	s.validateOrigin, s.accessScope = validateOrigin, accessScope
	return domain.SecuritySettings{ValidateOrigin: validateOrigin, AccessScope: accessScope}, nil
}

func TestPetMCPChannelContactsTimesOutWaitingForDatabase(t *testing.T) {
	acquired := make(chan struct{}, 1)
	release := make(chan struct{})
	store.SetSQLQueryObserverForTest(func(query string) {
		if !strings.Contains(query, "SELECT id FROM owners ORDER BY") {
			return
		}
		select {
		case acquired <- struct{}{}:
			<-release
		case <-release:
		}
	})
	defer store.SetSQLQueryObserverForTest(nil)
	fixture := newPetTaskFixture(t)
	defer close(release)
	ctx, cancel := context.WithTimeout(fixture.ctx, 8*time.Second)
	defer cancel()
	for range fixture.database.PoolStats().MaxOpenConnections {
		go func() { _, _ = fixture.database.PrimaryOwnerID(ctx) }()
		select {
		case <-acquired:
		case <-ctx.Done():
			t.Fatal("database connection was not held")
		}
	}

	start := time.Now()
	_, err := fixture.service.PetMCPToolForTask(ctx, petTaskID, "aha_channel_contacts", json.RawMessage(`{"conversation_id":"conversation-test"}`))
	t.Logf("contact lookup waiting for database took %s", time.Since(start))
	if code, ok := AsCodedError(err); !ok || code.Code != "channel_contacts_unavailable" || ctx.Err() != nil {
		t.Fatalf("got %v with caller context %v, want channel_contacts_unavailable before caller deadline", err, ctx.Err())
	}
}

func TestPetChannelSendRequiresApprovalAndExecutes(t *testing.T) {
	fixture := newPetTaskFixture(t)
	if _, err := fixture.service.OwnerAssistant(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.UpdateOwnerPetSettings(fixture.ctx, PetSettingsInput{
		Enabled: true, ChatModelID: fixture.model.ID, Actions: []string{"walk"},
		IdleMinutes: 5, QuietStart: 22, QuietEnd: 8, HourlyLimit: 2,
		AllowViewTasks: boolPointer(true), AllowCreateTasks: boolPointer(true),
		AllowCreateWorkspaces: boolPointer(true), AllowMessageTasks: boolPointer(true),
		AllowManageModels: boolPointer(true), AllowManageKnowledge: boolPointer(true),
		AllowManageChannels: boolPointer(true),
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	owner := domain.Owner{ID: "owner-channel", Username: "owner", CreatedAt: now}
	if err := fixture.database.CreateOwner(fixture.ctx, owner); err != nil {
		t.Fatal(err)
	}
	project, err := fixture.service.PetCreateProject(fixture.ctx, PetCreateProjectInput{Name: "渠道项目"})
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := fixture.service.PetCreateWorkspace(fixture.ctx, PetCreateWorkspaceInput{
		ProjectID: project.ID, Name: "渠道 Workspace", RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "渠道任务",
		Request: "等待渠道消息", Start: boolPointer(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{
		ID: "feishu-test", ProviderKey: "feishu", DisplayName: "Feishu Test",
		ManifestVersion: 1, PackageVersion: "1.0.0", ProtocolMin: 1, ProtocolMax: 1,
		InstallState: "installed", Enabled: true, Revision: 1,
		DiscoveredAt: now, UpdatedAt: now,
	}
	if err := fixture.database.UpsertChannelPlugin(fixture.ctx, plugin); err != nil {
		t.Fatal(err)
	}
	instance := domain.ChannelInstance{
		ID: "channel-test", PluginID: plugin.ID, OwnerID: owner.ID, RuntimeDeviceID: "device-test",
		Name: "团队渠道", Status: "ready", Revision: 1, HostProjectID: project.ID,
		HostWorkspaceID: workspace.ID, OwnerBound: true, CredentialConfigured: true,
		CreatedAt: now, UpdatedAt: now,
	}
	endpoint := domain.ChannelEndpoint{
		ID: "endpoint-test", InstanceID: instance.ID, Kind: domain.ChannelEndpointGroupDigitalHuman,
		Enabled: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := fixture.database.CreateChannelInstance(fixture.ctx, instance, []domain.ChannelEndpoint{endpoint}); err != nil {
		t.Fatal(err)
	}
	conversation := domain.ChannelConversation{
		ID: "conversation-test", InstanceID: instance.ID, EndpointID: endpoint.ID,
		ScopeKeyVersion: 1, ScopeKey: "scope-test", DisplayName: "测试群", Status: "active",
		HostTaskID: task.ID, CreatedAt: now, UpdatedAt: now,
	}
	session := domain.ChannelSession{
		ID: "session-test", ConversationID: conversation.ID, Generation: 1,
		Mode: "task_route", Status: "active", StartedAt: now,
	}
	if err := fixture.database.CreateChannelConversation(fixture.ctx, conversation, session); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.ActivateOwnerChannelTaskRoute(fixture.ctx, instance.ID, conversation.ID, task.ID, now); err != nil {
		t.Fatal(err)
	}

	people := []struct{ id, name string }{{"contact-wang", "王小二"}, {"contact-li", "李四"}}
	var chosen []store.TaskChannelContactInput
	for _, person := range people {
		contact, err := fixture.database.UpsertChannelParticipant(fixture.ctx, domain.ChannelIdentityLink{
			ID: person.id, InstanceID: instance.ID, ExternalUserID: "provider-" + person.id,
			DisplayName: person.name, Role: "participant", Status: "active", LinkedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := fixture.database.UpsertChannelConversationMember(fixture.ctx, conversation.ID, contact.ID, false, now); err != nil {
			t.Fatal(err)
		}
		chosen = append(chosen, store.TaskChannelContactInput{IdentityLinkID: contact.ID})
	}
	if err := fixture.database.ReplaceTaskChannelContacts(fixture.ctx, task.ID, instance.ID, conversation.ID, chosen, now); err != nil {
		t.Fatal(err)
	}

	channels, err := fixture.service.PetListChannels(fixture.ctx)
	if err != nil || len(channels) != 1 || channels[0].ID != instance.ID || channels[0].Status != "ready" {
		t.Fatalf("channels=%#v err=%v", channels, err)
	}
	detail, err := fixture.service.PetChannelDetail(fixture.ctx, instance.ID)
	if err != nil || len(detail.Endpoints) != 1 || detail.Endpoints[0].Kind != domain.ChannelEndpointGroupDigitalHuman {
		t.Fatalf("detail=%#v err=%v", detail, err)
	}
	destinations, err := fixture.service.PetListChannelDestinations(fixture.ctx)
	if err != nil || len(destinations) != 1 || destinations[0].TargetTaskID != task.ID {
		t.Fatalf("destinations=%#v err=%v", destinations, err)
	}
	t.Run("observed contacts without provider roster", func(t *testing.T) {
		contacts, err := fixture.service.PetChannelContacts(fixture.ctx, conversation.ID)
		if err != nil || contacts.Channel.DisplayName != "测试群" || len(contacts.Contacts) != len(people) {
			t.Fatalf("contacts=%#v err=%v", contacts, err)
		}
	})
	t.Run("contacts from local membership without message history", func(t *testing.T) {
		bot, err := fixture.database.UpsertChannelParticipant(fixture.ctx, domain.ChannelIdentityLink{
			ID: "contact-bot", InstanceID: instance.ID, ExternalUserID: "provider-bot",
			DisplayName: "测试机器人", LinkedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := fixture.database.ReplaceProviderChannelMembers(fixture.ctx, conversation.ID, []store.ChannelMemberInput{
			{IdentityLinkID: bot.ID, IsBot: true},
			{IdentityLinkID: people[0].id},
			{IdentityLinkID: people[1].id},
		}, now); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		raw, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "aha_channel_contacts", json.RawMessage(`{"conversation_id":"conversation-test"}`))
		t.Logf("local contact lookup took %s", time.Since(start))
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Contacts []struct {
				PetChannelContactBrief
				ProviderActive *bool   `json:"provider_active"`
				LastSeenAt     *string `json:"last_seen_at"`
			} `json:"contacts"`
		}
		if err := json.Unmarshal([]byte(raw), &result); err != nil || len(result.Contacts) != 3 {
			t.Fatalf("unexpected contacts: %s (err=%v)", raw, err)
		}
		for _, contact := range result.Contacts {
			if contact.IdentityLinkID != bot.ID {
				continue
			}
			if contact.DisplayName != bot.DisplayName || contact.Role != "participant" || !contact.IsBot ||
				contact.ProviderActive == nil || !*contact.ProviderActive || contact.LastSeenAt != nil {
				t.Fatalf("unexpected bot contact: %s", raw)
			}
			return
		}
		t.Fatalf("provider-only bot is missing: %s", raw)
	})

	sender := &stubPetChannelSender{}
	fixture.service.SetPetChannelSender(sender)
	if _, err := fixture.service.PetRequestChannelSend(fixture.ctx, PetChannelSendInput{TaskID: task.ID, Message: "缺少原因"}); err == nil || !strings.Contains(err.Error(), "reason") {
		t.Fatalf("channel send without reason was accepted: %v", err)
	}
	input := PetChannelSendInput{TaskID: task.ID, Message: "王小二，这是宠物申请发送的测试消息", Reason: "主人需要这条测试消息"}
	if _, err := fixture.service.PetRequestChannelSend(fixture.ctx, input); err == nil ||
		!strings.Contains(err.Error(), "mention_none: true") ||
		!strings.Contains(err.Error(), `"王小二" (identity_link_id="contact-wang")`) ||
		!strings.Contains(err.Error(), `"李四" (identity_link_id="contact-li")`) {
		t.Fatalf("missing mention choice should return the current contacts: %v", err)
	}
	if _, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "pet_request_approval", json.RawMessage(
		`{"kind":" external_channel_send ","title":"绕过专用入口","summary":"测试通用入口"}`)); err == nil || !strings.Contains(err.Error(), "aha_send_channel_message") {
		t.Fatalf("generic approval tool accepted channel send: %v", err)
	}

	announcementInput := input
	announcementInput.MentionNone = true
	args, err := json.Marshal(announcementInput)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := fixture.service.PetMCPToolForTask(fixture.ctx, petTaskID, "aha_send_channel_message", args)
	if err != nil {
		t.Fatal(err)
	}
	var announcement domain.PetApproval
	if err := json.Unmarshal([]byte(raw), &announcement); err != nil {
		t.Fatal(err)
	}
	var announcementPayload struct {
		MentionNone bool     `json:"mention_none"`
		IDs         []string `json:"mention_identity_link_ids"`
	}
	if err := json.Unmarshal([]byte(announcement.Payload), &announcementPayload); err != nil ||
		!announcementPayload.MentionNone || len(announcementPayload.IDs) != 0 {
		t.Fatalf("explicit announcement was not stored: payload=%s err=%v", announcement.Payload, err)
	}
	input.MentionIdentityLinkIDs = []string{"not-in-group"}
	if _, err := fixture.service.PetRequestChannelSend(fixture.ctx, input); err == nil || !strings.Contains(err.Error(), "不在当前群聊") {
		t.Fatalf("mention for a nonmember was accepted: %v", err)
	}
	input.MentionIdentityLinkIDs = []string{"contact-li", "contact-wang"}
	contradictory := input
	contradictory.MentionNone = true
	if _, err := fixture.service.PetRequestChannelSend(fixture.ctx, contradictory); err == nil {
		t.Fatal("accepted both mention_none and a mention list")
	}
	input.TaskID = " " + task.Code + " "
	approval, err := fixture.service.PetRequestChannelSend(fixture.ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if approval.Kind != "external_channel_send" || approval.Status != petApprovalPending {
		t.Fatalf("approval=%#v", approval)
	}
	wantNames := []string{"李四", "王小二"}
	var payload struct {
		IDs   []string `json:"mention_identity_link_ids"`
		Names []string `json:"mention_display_names"`
	}
	if err := json.Unmarshal([]byte(approval.Payload), &payload); err != nil ||
		!slices.Equal(payload.IDs, input.MentionIdentityLinkIDs) || !slices.Equal(payload.Names, wantNames) {
		t.Fatalf("approval payload=%s err=%v", approval.Payload, err)
	}
	if sender.calls != 0 {
		t.Fatal("channel send happened before approval")
	}
	resolved, err := fixture.service.ResolvePetApproval(fixture.ctx, approval.ID, "approve", "")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Status != petApprovalApproved || sender.calls != 1 {
		t.Fatalf("resolved=%#v calls=%d", resolved, sender.calls)
	}
	if sender.taskID != task.ID || sender.message != input.Message || sender.requestID == "" ||
		!slices.Equal(sender.mentions, input.MentionIdentityLinkIDs) {
		t.Fatalf("sender args task=%q message=%q request=%q mentions=%v", sender.taskID, sender.message, sender.requestID, sender.mentions)
	}

	t.Run("an approval that never recorded its binding is refused", func(t *testing.T) {
		legacy := func() domain.PetApproval {
			t.Helper()
			payload, _ := json.Marshal(map[string]any{
				"task_id": task.ID, "request_id": domain.NewID("pet_channel_send"), "turn_id": domain.NewID("pet_channel"),
				"purpose": "blocker", "message": "旧审批消息", "mention_none": true,
			})
			approval, err := fixture.service.CreatePetApproval(fixture.ctx, PetApprovalInput{
				Kind: "external_channel_send", Title: "对外渠道发送：测试群", Summary: "旧版审批", Reason: "升级前留下的审批", Risk: "high", Payload: string(payload),
			})
			if err != nil {
				t.Fatal(err)
			}
			return approval
		}
		route, err := fixture.database.ActiveChannelTaskRoute(fixture.ctx, conversation.ID)
		if err != nil {
			t.Fatal(err)
		}
		refused := func(approval domain.PetApproval) {
			t.Helper()
			before := sender.calls
			resolved, err := fixture.service.ResolvePetApproval(fixture.ctx, approval.ID, "approve", "")
			if sender.calls != before {
				t.Fatalf("legacy approval was sent: %#v", sender.request)
			}
			if err == nil && resolved.Status == petApprovalApproved {
				t.Fatalf("legacy approval succeeded: %#v", resolved)
			}
			if text := fmt.Sprint(err) + resolved.Resolution + resolved.DecisionReason; !strings.Contains(text, "重新申请") {
				t.Fatalf("legacy approval outcome lacks a re-request hint: %q", text)
			}
		}
		// Even with a single binding older than the approval, time order and the
		// group count do not prove which binding it was made for.
		refused(legacy())
		// After an unbind and rebind it is refused the same way.
		stale := legacy()
		if err := fixture.service.PetUnbindTaskChannel(fixture.ctx, task.ID, route.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.service.PetBindTaskChannel(fixture.ctx, PetBindTaskChannelInput{TaskID: task.ID, InstanceID: instance.ID, ConversationID: conversation.ID}); err != nil {
			t.Fatal(err)
		}
		refused(stale)
		// A current request names the new binding and is sent.
		fresh, err := fixture.service.PetRequestChannelSend(fixture.ctx, PetChannelSendInput{TaskID: task.ID, Message: "新审批消息", Reason: "在当前绑定下重新申请", MentionNone: true})
		if err != nil {
			t.Fatal(err)
		}
		rebound, err := fixture.database.ActiveChannelTaskRoute(fixture.ctx, conversation.ID)
		if err != nil {
			t.Fatal(err)
		}
		before := sender.calls
		if resolved, err := fixture.service.ResolvePetApproval(fixture.ctx, fresh.ID, "approve", ""); err != nil || resolved.Status != petApprovalApproved {
			t.Fatalf("fresh approval: %#v err=%v", resolved, err)
		}
		if sender.calls != before+1 || sender.request.RouteID != rebound.ID {
			t.Fatalf("fresh send request=%#v calls=%d", sender.request, sender.calls)
		}
	})

	t.Run("second group needs an explicit target and fixes it in the approval", func(t *testing.T) {
		second := domain.ChannelConversation{
			ID: "conversation-second", InstanceID: instance.ID, EndpointID: endpoint.ID,
			ScopeKeyVersion: 1, ScopeKey: "scope-second", ExternalChatID: "oc_second", DisplayName: "测试群", Status: "active",
			CreatedAt: now, UpdatedAt: now,
		}
		if err := fixture.database.CreateChannelConversation(fixture.ctx, second, domain.ChannelSession{
			ID: "session-second", ConversationID: second.ID, Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		bind := PetBindTaskChannelInput{TaskID: task.ID, InstanceID: instance.ID, ConversationID: second.ID}
		if _, err := fixture.service.PetBindTaskChannel(fixture.ctx, bind); err == nil || !strings.Contains(err.Error(), store.ChannelSharedContextNotice) {
			t.Fatalf("second group without the shared-context acknowledgement: %v", err)
		}
		bind.SharedContextAcknowledged = true
		secondRoute, err := fixture.service.PetBindTaskChannel(fixture.ctx, bind)
		if err != nil {
			t.Fatal(err)
		}
		view, err := fixture.service.PetTaskChannelRoute(fixture.ctx, task.ID)
		if err != nil || len(view.Routes) != 2 || view.ChannelTaskRoute.ID != "" {
			t.Fatalf("multi-group route view=%#v err=%v", view, err)
		}
		// Both groups are named 测试群: without conversation_id nothing is sent
		// and the pet gets both groups to choose from.
		mentionless := PetChannelSendInput{TaskID: task.ID, Message: "多群消息", Reason: "主人要发到第二个群", MentionNone: true}
		if _, err := fixture.service.PetRequestChannelSend(fixture.ctx, mentionless); err == nil ||
			!strings.Contains(err.Error(), "conversation_id") || !strings.Contains(err.Error(), conversation.ID) || !strings.Contains(err.Error(), second.ID) {
			t.Fatalf("missing target: %v", err)
		}
		mentionless.ConversationID = "conversation-unbound"
		if _, err := fixture.service.PetRequestChannelSend(fixture.ctx, mentionless); err == nil || !strings.Contains(err.Error(), "没有绑定") {
			t.Fatalf("unbound target: %v", err)
		}
		// A contact of the first group is not a contact of the second one.
		wrongMention := PetChannelSendInput{TaskID: task.ID, ConversationID: second.ID, Message: "@王小二", Reason: "主人要发到第二个群", MentionIdentityLinkIDs: []string{"contact-wang"}}
		if _, err := fixture.service.PetRequestChannelSend(fixture.ctx, wrongMention); err == nil {
			t.Fatal("mention from the other group was accepted")
		}
		mentionless.ConversationID = second.ID
		approval, err := fixture.service.PetRequestChannelSend(fixture.ctx, mentionless)
		if err != nil {
			t.Fatal(err)
		}
		var fixed struct {
			ConversationID string `json:"conversation_id"`
			RouteID        string `json:"route_id"`
			InstanceName   string `json:"instance_name"`
		}
		if err := json.Unmarshal([]byte(approval.Payload), &fixed); err != nil || fixed.ConversationID != second.ID || fixed.RouteID != secondRoute.ID || fixed.InstanceName != instance.Name {
			t.Fatalf("approval payload=%s err=%v", approval.Payload, err)
		}
		if !strings.Contains(approval.Summary+approval.Title, "团队渠道 · 测试群") {
			t.Fatalf("approval does not show its target: %q / %q", approval.Title, approval.Summary)
		}
		// The group is rebound while the approval waits. Execution still
		// carries the approved route, so the channel service refuses it
		// (store.ChannelRouteErrorRouteChanged) instead of sending on the
		// new binding.
		if err := fixture.service.PetUnbindTaskChannel(fixture.ctx, task.ID, secondRoute.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.service.PetBindTaskChannel(fixture.ctx, bind); err != nil {
			t.Fatal(err)
		}
		before := sender.calls
		if _, err := fixture.service.ResolvePetApproval(fixture.ctx, approval.ID, "approve", ""); err != nil {
			t.Fatal(err)
		}
		if sender.calls != before+1 || sender.request.ConversationID != second.ID || sender.request.RouteID != secondRoute.ID {
			t.Fatalf("sender request=%#v calls=%d", sender.request, sender.calls)
		}

		// Another Task takes over only the second group, and only when it
		// names the current holder.
		other, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
			ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "接管任务", Request: "接管第二个群", Start: boolPointer(false),
		})
		if err != nil {
			t.Fatal(err)
		}
		takeover := PetBindTaskChannelInput{TaskID: other.ID, InstanceID: instance.ID, ConversationID: second.ID}
		if _, err := fixture.service.PetBindTaskChannel(fixture.ctx, takeover); err == nil || !strings.Contains(err.Error(), "takeover_from_task_id") {
			t.Fatalf("implicit takeover: %v", err)
		}
		wrong := other.ID
		takeover.TakeoverFromTaskID = &wrong
		if _, err := fixture.service.PetBindTaskChannel(fixture.ctx, takeover); err == nil {
			t.Fatal("takeover naming the wrong holder was accepted")
		}
		holder := task.ID
		takeover.TakeoverFromTaskID = &holder
		if moved, err := fixture.service.PetBindTaskChannel(fixture.ctx, takeover); err != nil || moved.TargetTaskID != other.ID {
			t.Fatalf("takeover=%#v err=%v", moved, err)
		}
		remaining, err := fixture.database.ActiveChannelTaskRoutesForTask(fixture.ctx, task.ID)
		if err != nil || len(remaining) != 1 || remaining[0].ConversationID != conversation.ID {
			t.Fatalf("source Task routes after takeover=%#v err=%v", remaining, err)
		}
	})

	enableApproval, err := fixture.service.PetRequestChannelEnabled(fixture.ctx, instance.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.ResolvePetApproval(fixture.ctx, enableApproval.ID, "approve", ""); err != nil {
		t.Fatal(err)
	}
	if sender.enabledCalls != 1 || sender.enabled || sender.revision != instance.Revision {
		t.Fatalf("channel enable calls=%d enabled=%v revision=%d", sender.enabledCalls, sender.enabled, sender.revision)
	}

	if _, err := fixture.service.PetRequestChannelLifecycle(fixture.ctx, instance.ID, "reset"); err == nil || !strings.Contains(err.Error(), "reason") {
		t.Fatalf("channel reset without reason was accepted: %v", err)
	}
	resetApproval, err := fixture.service.PetRequestChannelLifecycle(fixture.ctx, instance.ID, "reset", "重置渠道绑定测试")
	if err != nil || resetApproval.Kind != "channel_reset_binding" {
		t.Fatalf("reset approval=%#v err=%v", resetApproval, err)
	}
	if _, err := fixture.service.ResolvePetApproval(fixture.ctx, resetApproval.ID, "approve", ""); err != nil {
		t.Fatal(err)
	}
	if sender.lifecycleCalls != 1 || sender.lifecycle != "reset" {
		t.Fatalf("lifecycle calls=%d action=%q", sender.lifecycleCalls, sender.lifecycle)
	}
	if _, err := fixture.service.PetRequestChannelLifecycle(fixture.ctx, instance.ID, "purge", "清理已归档渠道"); err == nil {
		t.Fatal("purging a non-archived channel was accepted")
	}
}

func TestPetChannelSendToolAndWakeExplainMentions(t *testing.T) {
	found := false
	for _, tool := range ahaPetTools() {
		if tool.Name != "aha_send_channel_message" {
			continue
		}
		for _, text := range []string{"Typed names do not mention people", "mention_identity_link_ids", "mention_none"} {
			if !strings.Contains(tool.Description, text) {
				t.Fatalf("tool description missing %q: %s", text, tool.Description)
			}
		}
		props := tool.Parameters["properties"].(map[string]any)
		none, _ := props["mention_none"].(map[string]any)
		if none["type"] != "boolean" || !strings.Contains(none["description"].(string), "untargeted group announcements") {
			t.Fatalf("tool schema is missing boolean mention_none: %v", none)
		}
		found = true
		break
	}
	if !found {
		t.Fatal("aha_send_channel_message tool is missing")
	}
	for _, test := range []struct {
		english bool
		phrases []string
	}{
		{false, []string{"@ 被催的人", "联系人不在群里", "不发消息"}},
		{true, []string{"@ the person you are following up with", "contact is not in the group", "do not send"}},
	} {
		rules := petTaskAdvanceRules(test.english, domain.OwnerAssistant{})
		for _, phrase := range test.phrases {
			if !strings.Contains(rules, phrase) {
				t.Fatalf("wake rule missing %q", phrase)
			}
		}
	}
}
