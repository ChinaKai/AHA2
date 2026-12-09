package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestTaskChannelRoutesTopics(t *testing.T) {
	ctx := context.Background()
	fixture := newTaskDetailFixture(t, false)
	database, task := fixture.database, fixture.task
	authService := authServiceForTest(database)
	channels := channel.New(channel.Config{Store: database, App: fixture.app, DataDir: t.TempDir()})
	handler := New(Config{Store: database, Auth: authService, App: fixture.app, Channels: channels}).Handler()
	server := httptest.NewServer(handler)
	defer server.Close()
	path := "/api/v1/tasks/" + task.ID + "/channel-routes"

	response := requestJSON(t, http.DefaultClient, http.MethodGet, server.URL+path, nil, "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous channel routes request status=%d", response.StatusCode)
	}
	response.Body.Close()

	read := func() ([]domain.TaskChannelTopic, *domain.ChannelTaskRoute) {
		t.Helper()
		var result struct {
			Topics []domain.TaskChannelTopic `json:"topics"`
			Route  *domain.ChannelTaskRoute  `json:"route"`
		}
		response := requestJSON(t, fixture.client, http.MethodGet, server.URL+path, nil, "")
		decodeResponse(t, response, &result)
		if response.StatusCode != http.StatusOK || result.Topics == nil {
			t.Fatalf("channel routes status=%d body=%+v", response.StatusCode, result)
		}
		return result.Topics, result.Route
	}
	if topics, route := read(); len(topics) != 0 || route != nil {
		t.Fatalf("unbound Task returned topics=%+v route=%+v", topics, route)
	}

	ownerID, err := database.PrimaryOwnerID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	plugin := domain.ChannelPlugin{
		ID: "feishu-topic-test", ProviderKey: "feishu", DisplayName: "Feishu", ManifestVersion: 1, PackageVersion: "1",
		ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed", Enabled: true, DiscoveredAt: now, UpdatedAt: now,
	}
	instance := domain.ChannelInstance{
		ID: "instance-topic-test", PluginID: plugin.ID, OwnerID: ownerID, RuntimeDeviceID: "local",
		Name: "Topics", Status: "ready", HostProjectID: task.ProjectID, HostWorkspaceID: task.WorkspaceID,
		CreatedAt: now, UpdatedAt: now,
	}
	endpoint := domain.ChannelEndpoint{
		ID: "endpoint-topic-test", InstanceID: instance.ID, Kind: domain.ChannelEndpointGroupDigitalHuman,
		Enabled: true, CreatedAt: now, UpdatedAt: now,
	}
	conversation := domain.ChannelConversation{
		ID: "group-topic-test", InstanceID: instance.ID, EndpointID: endpoint.ID, ScopeKeyVersion: 2, ScopeKey: "topic-test",
		ExternalChatID: "oc_topic_test", DisplayName: "Topic group", Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateChannelInstance(ctx, instance, []domain.ChannelEndpoint{endpoint}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateChannelConversation(ctx, conversation, domain.ChannelSession{
		ID: "session-topic-test", ConversationID: conversation.ID, Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	active, err := database.ActivateOwnerChannelTaskRoute(ctx, instance.ID, conversation.ID, task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if topics, route := read(); len(topics) != 0 || route == nil || route.ID != active.ID {
		t.Fatalf("empty group returned topics=%+v route=%+v", topics, route)
	}

	receipt := domain.ChannelInboxReceipt{
		ID: "receipt-topic-test", InstanceID: instance.ID, ConversationID: conversation.ID, ExternalEventID: "event-topic-test",
		EventType: "message", PayloadDigest: "digest", State: "processing", LeaseID: "lease", ReceivedAt: now, OccurredAt: now,
		NormalizedPayload: map[string]any{"thread_id": "omt_topic", "sender_display_name": "Alice", "content": "Discuss the build"},
	}
	if _, _, err := database.ReceiveChannelInbox(ctx, receipt); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := database.EnqueueChannelOwnerMessage(ctx, receipt.ID, receipt.LeaseID, conversation.ID, domain.Message{
		ID: "message-topic-test", TaskID: task.ID, Role: "user", Sender: "Alice", Content: "Discuss the build", CreatedAt: now,
	}, "main", nil); err != nil {
		t.Fatal(err)
	}
	topics, _ := read()
	want := domain.TaskChannelTopic{ThreadID: "omt_topic", SenderName: "Alice", Summary: "Discuss the build", LastActivityAt: now, InboundCount: 1}
	if len(topics) != 1 || topics[0] != want {
		t.Fatalf("topics=%+v want=%+v", topics, want)
	}

	// A session for another owner cannot read this channel's Task history.
	password := "another-owner-test-password"
	hash, err := auth.HashPassword(password, auth.DefaultPasswordParams)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CreateOwner(ctx, domain.Owner{ID: "other-owner", Username: "other-owner", PasswordHash: hash, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	session, err := authService.Login(ctx, "other-owner", password)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.SessionToken})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("foreign owner channel routes status=%d", recorder.Code)
	}
}
