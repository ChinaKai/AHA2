package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestOnboardingMigrationRecoversExistingColumnWithoutVersion(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	dismissedAt := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := db.DismissOnboarding(ctx, dismissedAt); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateProject(ctx, domain.Project{
		ID: "existing_project", Name: "Existing", ProjectType: "folder",
		CreatedAt: dismissedAt, UpdatedAt: dismissedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version=159`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	for attempt := 0; attempt < 2; attempt++ {
		func() {
			reopened, err := Open(ctx, path)
			if err != nil {
				t.Fatalf("open %d: %v", attempt, err)
			}
			defer reopened.Close()
			var recorded int
			if err := reopened.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version=159`).Scan(&recorded); err != nil || recorded != 1 {
				t.Fatalf("open %d: v159 recorded=%d, err=%v", attempt, recorded, err)
			}
			at, automatic, err := reopened.OnboardingVisibility(ctx)
			if err != nil || automatic || at == nil || !at.Equal(dismissedAt) {
				t.Fatalf("open %d: dismissal=%v automatic=%v err=%v", attempt, at, automatic, err)
			}
		}()
	}
}

func TestOnboardingVisibilityUpgradeAndDismissal(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"fresh", "pet", "project", "task", "model", "mirror"} {
		t.Run(kind, func(t *testing.T) {
			db, err := Open(ctx, ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			now := time.Now().UTC()
			project := domain.Project{ID: "project_" + kind, Name: kind, ProjectType: "system", CreatedAt: now, UpdatedAt: now}
			if kind == "project" {
				project.ProjectType = "folder"
			}
			if kind == "pet" {
				project.ID = "project_pet"
			}
			if err := db.CreateProject(ctx, project); err != nil {
				t.Fatal(err)
			}
			workspace := domain.Workspace{ID: "workspace", ProjectID: project.ID, Name: kind, Locality: "local", Transport: "native",
				RootPath: t.TempDir(), ReadOnly: kind == "mirror", CreatedAt: now, UpdatedAt: now}
			if err := db.CreateWorkspace(ctx, workspace); err != nil {
				t.Fatal(err)
			}
			if kind == "model" || kind == "pet" || kind == "task" {
				if err := db.UpsertProvider(ctx, domain.Provider{ID: "provider", Name: kind, CreatedAt: now, UpdatedAt: now}); err == nil {
					err = db.UpsertModel(ctx, domain.Model{ID: "model", ProviderID: "provider", DisplayName: kind, Backend: "codex", CreatedAt: now, UpdatedAt: now})
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if kind == "pet" || kind == "task" {
				if err := db.UpsertEnvGroup(ctx, domain.EnvGroup{ID: "env", ProviderID: "provider", Name: "Env", Backend: "codex",
					CreatedAt: now, UpdatedAt: now, Revision: 1}); err != nil {
					t.Fatal(err)
				}
				snapshot := domain.RuntimeConfigSnapshot{ID: "runtime", WorkspaceID: workspace.ID, ModelID: "model", EnvGroupID: "env", CreatedAt: now}
				_, err := db.CreateTaskWithSnapshot(ctx, snapshot, domain.Task{ID: "task_" + kind, ProjectID: project.ID, WorkspaceID: workspace.ID,
					RuntimeConfigSnapshotID: snapshot.ID, Title: kind, Status: domain.TaskDraft, CreatedAt: now, UpdatedAt: now})
				if err != nil {
					t.Fatal(err)
				}
				if err := db.DeleteModel(ctx, "model"); err != nil {
					t.Fatal(err)
				}
			}
			// Restore the schema as it was immediately before v159.
			if _, err := db.db.ExecContext(ctx, `ALTER TABLE general_settings DROP COLUMN onboarding_dismissed_at;
				DELETE FROM schema_migrations WHERE version=159`); err != nil {
				t.Fatal(err)
			}
			if err := db.migrateOnboarding(ctx); err != nil {
				t.Fatal(err)
			}
			if kind == "pet" {
				assistant, err := db.EnsureOwnerAssistant(ctx, now)
				if err != nil || !assistant.PetEnabled {
					t.Fatalf("legacy pet Task lost its enabled state: %+v, %v", assistant, err)
				}
			}
			at, automatic, err := db.OnboardingVisibility(ctx)
			wantAuto := kind == "fresh" || kind == "pet"
			if err != nil || automatic != wantAuto || (at == nil) != wantAuto {
				t.Fatalf("visibility for %s = %v, %v, %v", kind, at, automatic, err)
			}
			if wantAuto {
				if err := db.DismissOnboarding(ctx, now); err != nil {
					t.Fatal(err)
				}
				if err := db.DismissOnboarding(ctx, now.Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
				at, automatic, err := db.OnboardingVisibility(ctx)
				if err != nil || automatic || at == nil || !at.Equal(now) {
					t.Fatalf("dismissal = %v, %v, %v", at, automatic, err)
				}
			}
		})
	}
}

func TestOnboardingSyncMirrorArrivingAfterUpgradeSuppressesAutomaticCard(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	if err := db.UpsertRemoteTaskObject(ctx, RemoteTaskObject{
		OwnerDeviceID: "remote", ObjectType: "task", ObjectID: "task_remote", TaskID: "task_remote",
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	at, automatic, err := db.OnboardingVisibility(ctx)
	if err != nil || automatic || at != nil {
		t.Fatalf("remote mirror visibility = %v, %v, %v", at, automatic, err)
	}
}

// The guide's "first task" is the owner's own earliest Task. Tasks a channel
// made in an ordinary project don't count (a finished create_task action, one
// still executing before it records its target, an accepted handoff's Task
// and a continuation that took over the conversation), and "earliest" is real time: RFC3339Nano text puts
// "...:00.001Z" before "...:00Z".
func TestOnboardingTasksSkipsChannelTasksAndSortsByRealTime(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	base := createStoreTestTask(t, database)
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	add := func(id string, at time.Time) {
		t.Helper()
		task := base
		task.ID, task.Code, task.Title, task.CreatedAt, task.UpdatedAt = id, "", id, at, at
		if err := database.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	// The fixture's handoff names task_handoff as the Task it created; the
	// base Task held the conversation's route.
	add("task_handoff", start.Add(-5*time.Hour))
	channel := createChannelHistoryFixture(t, database, "task_handoff", base.ID)
	identity, err := database.BindChannelOwnerIdentity(ctx, domain.ChannelIdentityLink{
		ID: "owner-identity", InstanceID: channel.instance.ID, OwnerID: channel.instance.OwnerID,
		ExternalUserID: "owner-open", Role: "owner", Status: "active", LinkedAt: start,
	})
	if err != nil {
		t.Fatal(err)
	}
	action := func(id, target, status string) {
		t.Helper()
		if _, err := database.CreateChannelPendingAction(ctx, domain.ChannelPendingAction{
			ID: id, InstanceID: channel.instance.ID, ConversationID: channel.conversation.ID, ActorIdentityLinkID: identity.ID,
			Operation: "create_task", TargetType: "task", TargetID: target, Status: status,
			CreatedAt: start, UpdatedAt: start, ExpiresAt: start.Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Inserted first, so rowid alone would pick it: 1 ms after task_whole.
	add("task_ms", start.Add(time.Millisecond))
	add("task_whole", start)
	add("task_starter_guide", start.Add(time.Second))
	// Channel-made Tasks in the same ordinary project, all earlier.
	action("action-done", "", "executing")
	add(ChannelCreateTaskID("action-done"), start.Add(-3*time.Hour))
	if err := database.FinishChannelPendingAction(ctx, "action-done", ChannelCreateTaskID("action-done"), "succeeded", map[string]any{}, start); err != nil {
		t.Fatal(err)
	}
	action("action-running", "", "executing")
	add(ChannelCreateTaskID("action-running"), start.Add(-2*time.Hour))
	// The base Task held the conversation; its continuation took over.
	continuation := ChannelContinuationTaskID(base.ID, "inbox-1")
	add(continuation, start.Add(-time.Hour))
	if _, err := database.db.ExecContext(ctx, `UPDATE tasks SET created_at=? WHERE id=?`, timeString(start.Add(-4*time.Hour)), base.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ActivateOwnerChannelTaskRoute(ctx, channel.instance.ID, channel.conversation.ID, continuation, start); err != nil {
		t.Fatal(err)
	}
	template, first, err := database.OnboardingTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The base Task is the owner's: a route into a conversation does not make
	// it a channel Task.
	if first.ID != base.ID || template.ID != "task_starter_guide" {
		t.Fatalf("first = %q, template = %q", first.ID, template.ID)
	}
	// Without the base Task in front (and its continuation after it, as
	// always), real time decides between task_whole and task_ms.
	for id, at := range map[string]time.Time{base.ID: start.Add(time.Hour), continuation: start.Add(2 * time.Hour)} {
		if _, err := database.db.ExecContext(ctx, `UPDATE tasks SET created_at=? WHERE id=?`, timeString(at), id); err != nil {
			t.Fatal(err)
		}
	}
	if _, first, err = database.OnboardingTasks(ctx); err != nil || first.ID != "task_whole" {
		t.Fatalf("first after the base Task moved later = %q, %v", first.ID, err)
	}
	if guide, err := database.OnboardingTask(ctx); err != nil || guide.ID != "task_starter_guide" {
		t.Fatalf("template = %q, %v", guide.ID, err)
	}
}

// Review of task-1104: routes don't tell whether a Task is a channel
// continuation. The Owner can bind an own Task into a conversation a channel
// Task held before, and it stays the owner's; deleting the Task a
// continuation followed takes that Task's routes along, and the continuation
// stays channel-made.
func TestOnboardingTasksTellsChannelTasksByIDNotRoutes(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	base := createStoreTestTask(t, database)
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	add := func(id string, at time.Time) {
		t.Helper()
		task := base
		task.ID, task.Code, task.Title, task.CreatedAt, task.UpdatedAt = id, "", id, at, at
		if err := database.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	// The base Task comes last; the fixture's handoff names task_handoff.
	if _, err := database.db.ExecContext(ctx, `UPDATE tasks SET created_at=? WHERE id=?`, timeString(start.Add(10*time.Hour)), base.ID); err != nil {
		t.Fatal(err)
	}
	add("task_handoff", start.Add(-5*time.Hour))
	// A channel-made Task held the conversation and finished ...
	made := ChannelCreateTaskID("action-made")
	add(made, start.Add(-3*time.Hour))
	channel := createChannelHistoryFixture(t, database, "task_handoff", made)
	identity, err := database.BindChannelOwnerIdentity(ctx, domain.ChannelIdentityLink{
		ID: "owner-identity", InstanceID: channel.instance.ID, OwnerID: channel.instance.OwnerID,
		ExternalUserID: "owner-open", Role: "owner", Status: "active", LinkedAt: start,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.CreateChannelPendingAction(ctx, domain.ChannelPendingAction{
		ID: "action-made", InstanceID: channel.instance.ID, ConversationID: channel.conversation.ID, ActorIdentityLinkID: identity.ID,
		Operation: "create_task", TargetType: "task", TargetID: made, Status: "succeeded",
		CreatedAt: start, UpdatedAt: start, ExpiresAt: start.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	// ... its continuation took over ...
	continuation := ChannelContinuationTaskID(made, "inbox-2")
	add(continuation, start.Add(-2*time.Hour))
	if _, err := database.ActivateOwnerChannelTaskRoute(ctx, channel.instance.ID, channel.conversation.ID, continuation, start); err != nil {
		t.Fatal(err)
	}
	// The Owner's own Task, made after both.
	own := domain.NewTaskID("task-007")
	add(own, start.Add(-time.Hour))
	check := func(stage string) {
		t.Helper()
		if _, first, err := database.OnboardingTasks(ctx); err != nil || first.ID != own {
			t.Fatalf("%s: first = %q, want the Owner's %q (%v)", stage, first.ID, own, err)
		}
	}
	check("a continuation in the conversation")
	// Deleting the Task the continuation followed takes its routes along.
	if err := database.DeleteTask(ctx, made); err != nil {
		t.Fatal(err)
	}
	var routes int
	if err := database.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_task_routes WHERE target_task_id=?`, made).Scan(&routes); err != nil || routes != 0 {
		t.Fatalf("the deleted Task keeps %d routes (%v)", routes, err)
	}
	check("the continued Task deleted")
	// The Owner binds the own Task into the conversation the continuation held.
	if _, err := database.ActivateOwnerChannelTaskRoute(ctx, channel.instance.ID, channel.conversation.ID, own, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	check("the Owner's Task bound to the channel conversation")
}

// Only channels pick Task IDs of the hash shape; the IDs the store, the guide
// and the pet give never have it.
func TestIsChannelTaskIDOnlyMatchesChannelIDs(t *testing.T) {
	for i := 0; i < 200; i++ {
		for _, id := range []string{domain.NewTaskID(fmt.Sprintf("task-%03d", i)), domain.NewID("task"), domain.NewID("task_starter")} {
			if IsChannelTaskID(id) {
				t.Fatalf("%q taken for a channel Task", id)
			}
		}
	}
	for _, id := range []string{"task_pet", "task_0123456789ABCDEF01234567", "task_0123456789abcdef0123456", "task_0123456789abcdef012345678"} {
		if IsChannelTaskID(id) {
			t.Fatalf("%q taken for a channel Task", id)
		}
	}
	if !IsChannelTaskID(ChannelCreateTaskID("a")) || !IsChannelTaskID(ChannelContinuationTaskID("task_1_abcdef", "r")) {
		t.Fatal("channel IDs not recognized")
	}
}
