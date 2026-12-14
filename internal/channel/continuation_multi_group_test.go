package channel

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// A finished Task bound to several groups continues one group at a time. A
// mention in group A creates a continuation that takes over only A; group B
// stays with the finished Task until its own mention creates a separate
// continuation. Neither continuation may pick up the other group.
func TestContinueFinishedMultiGroupTaskContinuesOnlySourceGroup(t *testing.T) {
	for _, released := range []bool{false, true} {
		name := "routes still active"
		if released {
			name = "routes released by terminal cleanup"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			fixture := newChannelFallbackFixture(t, func(context.Context, string) (bool, string) { return true, "" })
			database, service := fixture.database, fixture.service
			service.application = app.NewService(database, nil, nil)
			t.Cleanup(func() { _ = service.application.Shutdown(ctx) })
			now := time.Now().UTC()
			owner := domain.Owner{ID: "owner-multi-continuation", Username: "owner", PasswordHash: "hash", CreatedAt: now}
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
			instance, err := service.CreateInstance(ctx, owner.ID, plugin.ID, "Multi continuation", "multi-continuation")
			if err != nil {
				t.Fatal(err)
			}
			native := fixture.nativeModel(t)
			project, err := database.Project(ctx, fallbackOwnerProject)
			if err != nil {
				t.Fatal(err)
			}
			project.ProjectType = "git"
			if err := database.UpdateProject(ctx, project); err != nil {
				t.Fatal(err)
			}
			snapshot := domain.RuntimeConfigSnapshot{
				ID: "multi-finished-snapshot", WorkspaceID: fallbackOwnerWorkspace, Backend: native.Backend,
				ModelID: native.ID, WireModel: native.WireModel, EnvGroupID: native.DefaultEnvGroupID,
				ReasoningEffort: "low", PermissionsJSON: `{"approval":"on-request","filesystem":"read-only"}`, CreatedAt: now,
			}
			if err := database.CreateRuntimeSnapshot(ctx, snapshot); err != nil {
				t.Fatal(err)
			}
			finished := domain.Task{
				ID: "finished-multi-group", ProjectID: fallbackOwnerProject, WorkspaceID: fallbackOwnerWorkspace,
				Title: "Finished multi-group task", OriginalRequest: "Original request", Status: domain.TaskCompleted,
				Isolation: "worktree", WorktreeDir: filepath.Join(t.TempDir(), "worktrees"), TargetBranch: "main", TaskBranch: "multi-task",
				CollaborationMode: "auto", MaxAgents: 2, KnowledgePolicy: "disabled", RuntimeConfigSnapshotID: snapshot.ID,
				CreatedAt: now, UpdatedAt: now, CompletedAt: now,
			}
			if err := database.CreateTask(ctx, finished); err != nil {
				t.Fatal(err)
			}
			endpoint, err := database.ChannelEndpoint(ctx, instance.ID, domain.ChannelEndpointGroupDigitalHuman)
			if err != nil {
				t.Fatal(err)
			}
			groups := map[string]domain.ChannelConversation{}
			routes := map[string]domain.ChannelTaskRoute{}
			for _, key := range []string{"a", "b"} {
				conversation := domain.ChannelConversation{
					ID: "multi-group-" + key, InstanceID: instance.ID, EndpointID: endpoint.ID,
					ScopeKeyVersion: 2, ScopeKey: "scope-" + key, Status: "active", CreatedAt: now, UpdatedAt: now,
				}
				if err := database.CreateChannelConversation(ctx, conversation, domain.ChannelSession{
					ID: "multi-session-" + key, ConversationID: conversation.ID, Generation: 1, Mode: "assistant", Status: "active", StartedAt: now,
				}); err != nil {
					t.Fatal(err)
				}
				route, err := database.ActivateOwnerChannelTaskRoute(ctx, instance.ID, conversation.ID, finished.ID, now)
				if err != nil {
					t.Fatal(err)
				}
				if released {
					if err := database.ExitTerminalChannelTaskRoute(ctx, route.ID, finished.ID, now); err != nil {
						t.Fatal(err)
					}
				}
				groups[key], routes[key] = conversation, route
			}

			if !released {
				// A private-chat takeover card releases no group: it lists the
				// groups as staying bound and sharing the Task's context. It also
				// records who holds the chat now: "" for a free chat.
				effect, releases, shared, occupant, err := service.takeoverEffect(ctx, finished.ID, "private-chat")
				if err != nil || occupant != "" || len(releases) != 0 || len(shared) != 2 || !slices.Contains(shared, routes["a"].ID) || !slices.Contains(shared, routes["b"].ID) ||
					!strings.Contains(effect, "还绑定了 2 个群聊（Multi continuation · 未命名群聊 #roup-a、Multi continuation · 未命名群聊 #roup-b）") || strings.Contains(effect, "解除") {
					t.Fatalf("takeover effect=%q releases=%v shared=%v occupant=%q err=%v", effect, releases, shared, occupant, err)
				}
				if _, releases, shared, occupant, err := service.takeoverEffect(ctx, finished.ID, groups["a"].ID); err != nil || occupant != routes["a"].ID ||
					len(releases) != 0 || len(shared) != 1 || shared[0] != routes["b"].ID {
					t.Fatalf("held conversation: releases=%v shared=%v occupant=%q err=%v", releases, shared, occupant, err)
				}
				// A bind without the confirmed list (an older client) releases nothing it did not name.
				if list := confirmedReleases(BindTaskChannelOptions{ReplaceExclusive: true}); list == nil || len(*list) != 0 {
					t.Fatalf("legacy confirmation list=%v", list)
				}
			}

			mentionRoute := func(key string) domain.ChannelTaskRoute {
				t.Helper()
				route, err := database.ChannelTaskRouteForMention(ctx, groups[key].ID)
				if err != nil {
					t.Fatalf("mention route for %s: %v", key, err)
				}
				return route
			}
			heldBy := func(taskID string) []string {
				t.Helper()
				active, err := database.ActiveChannelTaskRoutesForTask(ctx, taskID)
				if err != nil {
					t.Fatal(err)
				}
				var conversations []string
				for _, route := range active {
					conversations = append(conversations, route.ConversationID)
				}
				return conversations
			}

			continuedA, err := service.continueFinishedChannelTask(ctx, instance, groups["a"], endpoint.Kind, finished, "receipt-group-a", mentionRoute("a"))
			if err != nil {
				t.Fatal(err)
			}
			if continuedA.ID != store.ChannelContinuationTaskID(finished.ID, "receipt-group-a") {
				t.Fatalf("continuation for A has ID %q", continuedA.ID)
			}
			if got := heldBy(continuedA.ID); len(got) != 1 || got[0] != groups["a"].ID {
				t.Fatalf("continuation for A holds %v, want only group A", got)
			}
			if route := mentionRoute("b"); route.ID != routes["b"].ID || route.TargetTaskID != finished.ID {
				t.Fatalf("group B moved with group A: %#v", route)
			}

			continuedB, err := service.continueFinishedChannelTask(ctx, instance, groups["b"], endpoint.Kind, finished, "receipt-group-b", mentionRoute("b"))
			if err != nil {
				t.Fatal(err)
			}
			if continuedB.ID == continuedA.ID {
				t.Fatalf("group B reused group A's continuation %q", continuedB.ID)
			}
			if got := heldBy(continuedB.ID); len(got) != 1 || got[0] != groups["b"].ID {
				t.Fatalf("continuation for B holds %v, want only group B", got)
			}
			if got := heldBy(continuedA.ID); len(got) != 1 || got[0] != groups["a"].ID {
				t.Fatalf("continuation for A now holds %v, want only group A", got)
			}
			if got := heldBy(finished.ID); len(got) != 0 {
				t.Fatalf("finished Task still holds %v", got)
			}

			// A redelivered A mention reuses A's continuation and leaves B alone.
			again, err := service.continueFinishedChannelTask(ctx, instance, groups["a"], endpoint.Kind, finished, "receipt-group-a", routes["a"])
			if err != nil || again.ID != continuedA.ID {
				t.Fatalf("redelivery = %#v, err=%v", again, err)
			}
			if got := heldBy(continuedB.ID); len(got) != 1 || got[0] != groups["b"].ID {
				t.Fatalf("redelivery for A changed B: %v", got)
			}
		})
	}
}
