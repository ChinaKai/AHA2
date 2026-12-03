package channel

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestChannelRuntimeWorkspaceRefreshesDefaultHosts(t *testing.T) {
	ctx := context.Background()
	db, service, model, _ := newChannelRuntimeStore(t)
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	service.secrets = secretStore
	release := make(chan struct{})
	executor := channelRuntimeSwitchExecutor{release: release}
	service.application = app.NewService(db, secretStore, executor)
	t.Cleanup(func() { _ = service.application.Shutdown(ctx) })
	now := time.Now().UTC()
	owner := domain.Owner{ID: "runtime-owner", Username: "owner", PasswordHash: "fixture", CreatedAt: now}
	if err := db.CreateOwner(ctx, owner); err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{ID: "feishu", ProviderKey: "feishu", DisplayName: "Feishu",
		ManifestVersion: 1, ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed", Enabled: true,
		ExecutablePath: "test", ExecutableSHA256: "test", PackageVersion: "1", DiscoveredAt: now, UpdatedAt: now}
	if err := db.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	instance, err := service.CreateInstance(ctx, owner.ID, plugin.ID, "Runtime", "runtime-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.BindChannelOwnerIdentity(ctx, domain.ChannelIdentityLink{ID: "channel-owner", InstanceID: instance.ID,
		OwnerID: owner.ID, ExternalUserID: "owner-open", Role: "owner", Status: "active", LinkedAt: now}); err != nil {
		t.Fatal(err)
	}
	instance.Status = "ready"
	instance, err = db.UpdateChannelInstance(ctx, instance, instance.Revision)
	if err != nil {
		t.Fatal(err)
	}
	defaultWorkspace, err := db.Workspace(ctx, instance.HostWorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	custom := domain.Workspace{ID: "runtime-custom", ProjectID: instance.HostProjectID, Name: "Custom",
		RootPath: t.TempDir(), Locality: "local", Transport: "native", CreatedAt: now, UpdatedAt: now,
		Capabilities: map[string]any{"codex": map[string]any{"status": "ready"}}}
	if err := db.CreateWorkspace(ctx, custom); err != nil {
		t.Fatal(err)
	}
	claims := RuntimeClaims{InstanceID: instance.ID, Scopes: map[string]bool{"channel.inbound.write": true}}
	send := func(kind, chat, id string) {
		t.Helper()
		envelope := domain.ChannelInboundEnvelope{SchemaVersion: 1, RequestID: id, InstanceID: instance.ID,
			ExternalEventID: id, EventType: "message", OccurredAt: now, ChatType: kind, MentionedBot: kind == "group",
			ExternalChatID: chat, ExternalSenderID: "owner-open", ExternalMessageID: id, Content: "message " + id}
		if _, duplicate, err := service.ReceiveInbound(ctx, claims, envelope); err != nil || duplicate {
			t.Fatalf("inbound %s: duplicate=%v error=%v", id, duplicate, err)
		}
		if err := service.processInboundBatch(ctx); err != nil {
			t.Fatal(err)
		}
	}
	groupEndpoint, err := db.ChannelEndpoint(ctx, instance.ID, domain.ChannelEndpointGroupDigitalHuman)
	if err != nil {
		t.Fatal(err)
	}
	lookup := func(chat string) domain.ChannelConversation {
		t.Helper()
		var result domain.ChannelConversation
		var err error
		if chat == "dm" {
			result, err = db.OwnerChannelConversation(ctx, instance.ID)
		} else {
			result, err = db.PreferredChannelGroupConversation(ctx, groupEndpoint.ID, chat)
		}
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	send("p2p", "dm", "dm-before")
	send("group", "qa", "qa-before")
	send("group", "bound", "bound-before")
	dm, qa, bound := lookup("dm"), lookup("qa"), lookup("bound")
	for _, conv := range []domain.ChannelConversation{dm, qa, bound} {
		if conv.HostTaskID == "" {
			t.Fatalf("expected existing host for %#v", conv)
		}
	}
	project := domain.Project{ID: "business", Name: "Business", ProjectType: "folder", KnowledgePolicy: "none", CreatedAt: now, UpdatedAt: now}
	businessWorkspace := domain.Workspace{ID: "business-workspace", ProjectID: project.ID, Name: "Business",
		RootPath: t.TempDir(), Transport: "native", CreatedAt: now, UpdatedAt: now}
	if err := db.CreateProjectWithWorkspace(ctx, project, businessWorkspace); err != nil {
		t.Fatal(err)
	}
	business, err := service.application.CreateTask(ctx, app.CreateTaskInput{ProjectID: project.ID, WorkspaceID: businessWorkspace.ID,
		Title: "Business Task", Request: "Business request", ModelID: model.ID, Isolation: "inplace", StartMode: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.application.StartTask(ctx, business.ID); err != nil {
		t.Fatal(err)
	}
	route, err := db.ActivateOwnerChannelTaskRoute(ctx, instance.ID, bound.ID, business.ID, now)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := service.UpdateInstance(ctx, owner.ID, instance.ID, "", nil, instance.Revision, businessWorkspace.ID); !errors.Is(err, store.ErrInvalidRuntimeWorkspace) {
		t.Fatalf("accepted another project's Workspace: %v", err)
	}
	defaultWorkspace.Capabilities = map[string]any{"codex": map[string]any{"status": "not_installed"}}
	if err := db.UpdateWorkspaceDetection(ctx, defaultWorkspace); err != nil {
		t.Fatal(err)
	}
	settings := map[string]any{"runtime_default": map[string]any{"model_source": "provider", "model_id": model.ID}}
	if _, err := service.UpdateInstance(ctx, owner.ID, instance.ID, "", settings, instance.Revision, custom.ID); !errors.Is(err, store.ErrActiveTurn) {
		t.Fatalf("switch while default hosts are busy: %v", err)
	}
	if got := lookup("dm"); got.HostTaskID != dm.HostTaskID {
		t.Fatalf("busy switch detached the default host: %+v", got)
	}
	current, err := db.ChannelInstance(ctx, instance.ID)
	if err != nil || current.ExecutionWorkspaceID() != defaultWorkspace.ID || current.Revision != instance.Revision {
		t.Fatalf("busy switch wrote settings: %+v, %v", current, err)
	}
	close(release)
	waitForChannelRuntimeSwitchRound(t, db, dm.HostTaskID)
	waitForChannelRuntimeSwitchRound(t, db, qa.HostTaskID)
	waitForChannelRuntimeSwitchRound(t, db, bound.HostTaskID)
	instance, err = service.UpdateInstance(ctx, owner.ID, instance.ID, "", settings, instance.Revision, custom.ID)
	if err != nil || instance.HostWorkspaceID != defaultWorkspace.ID || instance.ExecutionWorkspaceID() != custom.ID {
		t.Fatalf("channel switch: %#v, %v", instance, err)
	}
	if _, err := service.resolveChannelRuntime(ctx, instance); err != nil {
		t.Fatalf("runtime probe used the old host: %v", err)
	}
	for _, old := range []domain.ChannelConversation{dm, qa} {
		after := lookup(old.ExternalChatID)
		if after.ID != old.ID || after.HostTaskID != "" {
			t.Fatalf("conversation metadata changed or old host survived: %#v", after)
		}
		if _, err := db.Task(ctx, old.HostTaskID); err != nil {
			t.Fatalf("old host history missing: %v", err)
		}
	}
	if after := lookup("bound"); after.HostTaskID != bound.HostTaskID {
		t.Fatalf("bound group's host metadata changed: %#v", after)
	}
	if after, err := db.ActiveChannelTaskRoute(ctx, bound.ID); err != nil || after.ID != route.ID || after.TargetTaskID != business.ID {
		t.Fatalf("business route changed: %#v, %v", after, err)
	}

	send("p2p", "dm", "dm-after")
	send("group", "qa", "qa-after")
	for _, old := range []domain.ChannelConversation{dm, qa} {
		after := lookup(old.ExternalChatID)
		host, err := db.Task(ctx, after.HostTaskID)
		if err != nil || host.ID == old.HostTaskID || host.WorkspaceID != custom.ID {
			t.Fatalf("first inbound on new runtime: %#v, %v", host, err)
		}
	}
	custom.Capabilities["codex"] = map[string]any{"status": "not_installed"}
	if err := db.UpdateWorkspaceDetection(ctx, custom); err != nil {
		t.Fatal(err)
	}
	if _, err := service.resolveChannelRuntime(ctx, instance); err == nil || !strings.Contains(err.Error(), "未安装 codex") {
		t.Fatalf("selected host's missing CLI not reported: %v", err)
	}
}

type channelRuntimeSwitchExecutor struct {
	release <-chan struct{}
}

func (e channelRuntimeSwitchExecutor) Execute(ctx context.Context, request app.ExecutionRequest, emit func(app.ExecutionEvent)) (app.ExecutionResult, error) {
	select {
	case <-ctx.Done():
		return app.ExecutionResult{}, ctx.Err()
	case <-e.release:
		return (app.StubExecutor{}).Execute(ctx, request, emit)
	}
}

func waitForChannelRuntimeSwitchRound(t *testing.T, db *store.Store, taskID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if round, err := db.LatestRound(ctx, taskID); err == nil && round.Status.Terminal() {
			if round.Status != domain.RoundCompleted {
				t.Fatalf("host %s finished with round status %s", taskID, round.Status)
			}
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("host %s did not settle", taskID)
		}
	}
}
