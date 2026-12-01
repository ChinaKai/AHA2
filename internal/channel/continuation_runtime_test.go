package channel

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestContinueFinishedChannelTaskValidatesClaudeNative(t *testing.T) {
	for _, tc := range []struct {
		name             string
		authenticated    bool
		detail           string
		missingProbe     bool
		emptyWorkspaceID bool
		sourceOnly       bool
		envGroupOnly     bool
		autoFallback     bool
		noFallback       bool
		privateHost      bool
	}{
		{name: "unauthenticated uses official fallback", detail: "Claude Code 当前未登录", sourceOnly: true},
		{name: "authenticated retains inherited runtime", authenticated: true},
		{name: "unknown auth falls back automatically for legacy environment", envGroupOnly: true, autoFallback: true},
		{name: "missing probe uses official fallback", missingProbe: true},
		{name: "empty execution workspace rejects native without probing", emptyWorkspaceID: true, authenticated: true, noFallback: true},
		{name: "no fallback leaves legacy native task completed", detail: "Claude auth status 无法回答", envGroupOnly: true, noFallback: true},
		{name: "private chat native fallback retains permissions", detail: "Claude Code 当前未登录", privateHost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var probedWorkspaces []string
			probe := func(_ context.Context, workspaceID string) (bool, string) {
				probedWorkspaces = append(probedWorkspaces, workspaceID)
				return tc.authenticated, tc.detail
			}
			if tc.missingProbe {
				probe = nil
			}
			fixture := newChannelFallbackFixture(t, probe)
			database, service := fixture.database, fixture.service
			service.application = app.NewService(database, nil, nil)
			t.Cleanup(func() { _ = service.application.Shutdown(ctx) })
			now := time.Now().UTC()
			owner := domain.Owner{ID: "owner-continuation", Username: "owner", PasswordHash: "hash", CreatedAt: now}
			if err := database.CreateOwner(ctx, owner); err != nil {
				t.Fatal(err)
			}
			plugin := domain.ChannelPlugin{
				ID: "feishu", ProviderKey: "feishu", DisplayName: "Feishu", ManifestVersion: 1, PackageVersion: "1",
				ProtocolMin: 1, ProtocolMax: 1, ExecutablePath: "test", ExecutableSHA256: "test",
				InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now,
			}
			if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
				t.Fatal(err)
			}
			instance, err := service.CreateInstance(ctx, owner.ID, plugin.ID, "Continuation", "continuation")
			if err != nil {
				t.Fatal(err)
			}

			const accountID = "continuation-codex"
			const fallbackWireModel = "gpt-6.2-sol"
			const providerModelID = "continuation-provider"
			switch {
			case tc.autoFallback:
				fixture.addProviderRuntime(t, providerModelID, "provider-model")
				instance.Config["runtime_default"] = map[string]any{"reasoning_effort": "xhigh", "proxy_enabled": true}
			case !tc.noFallback:
				if err := database.UpsertCodexAccount(ctx, domain.CodexAccount{
					ID: accountID, Label: "Continuation Codex", Status: "ready", CredentialConfigured: true,
					AvailableModels: []domain.CodexModelOption{{WireModel: fallbackWireModel, DefaultEffort: "medium"}},
					CreatedAt:       now, UpdatedAt: now,
				}); err != nil {
					t.Fatal(err)
				}
				instance.Config["runtime_default"] = map[string]any{
					"model_source": domain.ModelSourceOfficial, "wire_model": fallbackWireModel,
					"codex_account_id": accountID, "reasoning_effort": "xhigh", "proxy_enabled": true,
				}
			}

			native := fixture.nativeModel(t)
			if tc.envGroupOnly {
				native.Source = domain.ModelSourceProvider
				if err := database.UpsertModel(ctx, native); err != nil {
					t.Fatal(err)
				}
			}
			finished := domain.Task{
				ID: "finished-native", ProjectID: fallbackOwnerProject, WorkspaceID: fallbackOwnerWorkspace,
				Title: "Finished native task", OriginalRequest: "Original request", Status: domain.TaskCompleted,
				Isolation: "worktree", WorktreeDir: filepath.Join(t.TempDir(), "worktrees"), TargetBranch: "main", TaskBranch: "native-task",
				CollaborationMode: "auto", MaxAgents: 2, KnowledgePolicy: "disabled",
				CreatedAt: now, UpdatedAt: now, CompletedAt: now,
			}
			endpointKind := domain.ChannelEndpointGroupDigitalHuman
			if tc.privateHost {
				endpointKind = domain.ChannelEndpointAssistantDM
				finished.ProjectID, finished.WorkspaceID = instance.HostProjectID, instance.HostWorkspaceID
				finished.Isolation, finished.WorktreeDir, finished.TargetBranch, finished.TaskBranch = "inplace", "", "", ""
			} else {
				project, err := database.Project(ctx, finished.ProjectID)
				if err != nil {
					t.Fatal(err)
				}
				project.ProjectType = "git"
				if err := database.UpdateProject(ctx, project); err != nil {
					t.Fatal(err)
				}
			}
			previous := domain.RuntimeConfigSnapshot{
				ID: "finished-snapshot", WorkspaceID: finished.WorkspaceID, Backend: native.Backend,
				ModelID: native.ID, WireModel: native.WireModel, EnvGroupID: native.DefaultEnvGroupID,
				ReasoningEffort: "low", PermissionsJSON: `{"approval":"on-request","filesystem":"read-only"}`,
				StreamIdleTimeoutMS: 75000, StreamMaxRetries: 2, CreatedAt: now,
			}
			if tc.sourceOnly {
				previous.EnvGroupID = "historical-claude-env"
				if err := database.UpsertEnvGroup(ctx, domain.EnvGroup{
					ID: previous.EnvGroupID, Name: "Historical Claude", ProviderID: native.ProviderID,
					Backend: native.Backend, Revision: 1, CreatedAt: now, UpdatedAt: now,
				}); err != nil {
					t.Fatal(err)
				}
			}
			finished.RuntimeConfigSnapshotID = previous.ID
			if err := database.CreateRuntimeSnapshot(ctx, previous); err != nil {
				t.Fatal(err)
			}
			if err := database.CreateTask(ctx, finished); err != nil {
				t.Fatal(err)
			}
			endpoint, err := database.ChannelEndpoint(ctx, instance.ID, endpointKind)
			if err != nil {
				t.Fatal(err)
			}
			conversation := domain.ChannelConversation{
				ID: "conversation-continuation", InstanceID: instance.ID, EndpointID: endpoint.ID,
				ScopeKeyVersion: 2, ScopeKey: "scope", Status: "active", CreatedAt: now, UpdatedAt: now,
			}
			if err := database.CreateChannelConversation(ctx, conversation, domain.ChannelSession{
				ID: "session-continuation", ConversationID: conversation.ID, Generation: 1, Mode: "assistant", Status: "active", StartedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			var previousRoute domain.ChannelTaskRoute
			if endpoint.Kind == domain.ChannelEndpointGroupDigitalHuman {
				previousRoute, err = database.ActivateOwnerChannelTaskRoute(ctx, instance.ID, conversation.ID, finished.ID, now)
				if err != nil {
					t.Fatal(err)
				}
			}

			var wantProbedWorkspaces []string
			if !tc.missingProbe && !tc.emptyWorkspaceID {
				wantProbedWorkspaces = []string{finished.WorkspaceID}
			}
			if tc.emptyWorkspaceID {
				// Keep the stored fixture valid and pass the empty ID at the continuation boundary.
				finished.WorkspaceID = ""
			}
			const receiptID = "inbound-continuation"
			continued, err := service.continueFinishedChannelTask(ctx, instance, conversation, endpoint.Kind, finished, receiptID, previousRoute)
			if !slices.Equal(probedWorkspaces, wantProbedWorkspaces) {
				t.Fatalf("probed workspaces=%q, want %q", probedWorkspaces, wantProbedWorkspaces)
			}
			if tc.noFallback {
				if err == nil || !strings.Contains(err.Error(), "claude_native") ||
					!strings.Contains(err.Error(), "登录 Claude Code") || !strings.Contains(err.Error(), "runtime_default") {
					t.Fatalf("expected an actionable native continuation error, got %v", err)
				}
				if tc.detail != "" && !strings.Contains(err.Error(), tc.detail) {
					t.Fatalf("error %q does not include probe detail %q", err, tc.detail)
				}
				id := stableID("task", "channel-continuation", finished.ID, receiptID)
				if _, err := database.Task(ctx, id); !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("continuation lookup: want no task, got %v", err)
				}
				route, err := database.ActiveChannelTaskRoute(ctx, conversation.ID)
				if err != nil || route.ID != previousRoute.ID || route.TargetTaskID != finished.ID {
					t.Fatalf("previous route changed on resolution failure: %#v, err=%v", route, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			route, err := database.ActiveChannelTaskRoute(ctx, conversation.ID)
			if err != nil || route.TargetTaskID != continued.ID {
				t.Fatalf("route did not switch to continuation: %#v, err=%v", route, err)
			}
			if continued.ProjectID != finished.ProjectID || continued.WorkspaceID != finished.WorkspaceID ||
				continued.Isolation != finished.Isolation || continued.WorktreeDir != finished.WorktreeDir ||
				continued.TargetBranch != finished.TargetBranch || continued.TaskBranch != finished.TaskBranch ||
				continued.CollaborationMode != finished.CollaborationMode || continued.MaxAgents != finished.MaxAgents ||
				continued.KnowledgePolicy != finished.KnowledgePolicy {
				t.Fatalf("continuation lost task settings: %#v", continued)
			}
			snapshot, err := database.RuntimeSnapshot(ctx, continued.RuntimeConfigSnapshotID)
			if err != nil {
				t.Fatal(err)
			}
			want := previous
			switch {
			case tc.autoFallback:
				want.Backend, want.ModelID, want.WireModel = "codex", providerModelID, "provider-model"
				want.EnvGroupID, want.ReasoningEffort, want.ProxyEnabled = "env-fallback", "xhigh", true
			case !tc.authenticated:
				want.Backend, want.ModelID, want.WireModel = "codex", domain.OfficialCodexModelID(accountID, fallbackWireModel), fallbackWireModel
				want.EnvGroupID, want.CodexAccountID, want.ReasoningEffort, want.ProxyEnabled = domain.OfficialCodexEnvGroupID, accountID, "xhigh", true
			}
			if snapshot.Backend != want.Backend || snapshot.ModelID != want.ModelID || snapshot.WireModel != want.WireModel ||
				snapshot.EnvGroupID != want.EnvGroupID || snapshot.CodexAccountID != want.CodexAccountID ||
				snapshot.ReasoningEffort != want.ReasoningEffort || snapshot.ProxyEnabled != want.ProxyEnabled ||
				snapshot.PermissionsJSON != want.PermissionsJSON || snapshot.StreamIdleTimeoutMS != want.StreamIdleTimeoutMS ||
				snapshot.StreamMaxRetries != want.StreamMaxRetries {
				t.Fatalf("continuation snapshot = %#v, want runtime and inherited settings from %#v", snapshot, want)
			}

			// A retry must reuse the existing continuation even when runtime resolution
			// would fail now, such as when the default account has been removed.
			instance.Config["runtime_default"] = map[string]any{"model_id": "deleted-model"}
			retried, err := service.continueFinishedChannelTask(ctx, instance, conversation, endpoint.Kind, finished, receiptID, previousRoute)
			if err != nil || retried.ID != continued.ID || retried.RuntimeConfigSnapshotID != snapshot.ID ||
				!slices.Equal(probedWorkspaces, wantProbedWorkspaces) {
				t.Fatalf("redelivery=%#v, err=%v, probes=%v", retried, err, probedWorkspaces)
			}
			retriedRoute, err := database.ActiveChannelTaskRoute(ctx, conversation.ID)
			if err != nil || retriedRoute.ID != route.ID || retriedRoute.Revision != route.Revision {
				t.Fatalf("redelivery changed route: %#v, err=%v", retriedRoute, err)
			}
			tasks, err := database.ListTasks(ctx, finished.ProjectID)
			if err != nil || len(tasks) != 2 {
				t.Fatalf("expected the predecessor and one continuation, got %d tasks, err=%v", len(tasks), err)
			}
		})
	}
}
