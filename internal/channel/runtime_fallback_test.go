package channel

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

const (
	fallbackOwnerProject   = "project-fallback-owner"
	fallbackOwnerWorkspace = "workspace-fallback-owner"
	fallbackHostProject    = "project-fallback-host"
	fallbackHostWorkspace  = "workspace-fallback-host"
)

// channelFallbackFixture builds a store with one ordinary owner project whose
// Tasks can supply fallback runtime snapshots. Runtime catalogs are added by the
// individual tests so "nothing usable" is a reachable state.
type channelFallbackFixture struct {
	database *store.Store
	service  *Service
}

func newChannelFallbackFixture(t *testing.T, probe func(context.Context, string) (bool, string)) *channelFallbackFixture {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	now := time.Now().UTC()
	project := domain.Project{
		ID: fallbackOwnerProject, Name: "Owner", ProjectType: "standard",
		DefaultWorkspaceID: fallbackOwnerWorkspace, CreatedAt: now, UpdatedAt: now,
	}
	workspace := domain.Workspace{
		ID: fallbackOwnerWorkspace, ProjectID: fallbackOwnerProject, Name: "Owner Workspace",
		Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready",
		Capabilities: map[string]any{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateWorkspace(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	// The native model and its Env Group exist either way; only the login probe
	// decides whether a snapshot referring to them may be selected.
	nativeEnv := domain.EnvGroup{
		ID: domain.ClaudeNativeEnvGroupID, Name: "Claude Native", ProviderID: domain.OfficialClaudeProviderID,
		Backend: "claude", Revision: 1, Environment: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertEnvGroup(ctx, nativeEnv); err != nil {
		t.Fatal(err)
	}
	native := domain.Model{
		ID: domain.ClaudeNativeModelID("opus"), DisplayName: "opus",
		ProviderID: domain.OfficialClaudeProviderID, Source: domain.ModelSourceClaudeNative,
		Backend: "claude", WireModel: "opus", WireAPI: "anthropic_messages",
		DefaultEnvGroupID: domain.ClaudeNativeEnvGroupID, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertModel(ctx, native); err != nil {
		t.Fatal(err)
	}
	service := New(Config{Store: database, DataDir: t.TempDir(), ClaudeNativeAuth: probe})
	return &channelFallbackFixture{database: database, service: service}
}

// addProviderRuntime adds a Provider model with its Env Group, which is the
// runtime a fallback should reach when claude_native cannot authenticate.
func (fixture *channelFallbackFixture) addProviderRuntime(t *testing.T, modelID, wireModel string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	provider := domain.Provider{ID: "provider-fallback", Name: "Fallback Provider", BaseURL: "https://example.test/v1", CreatedAt: now, UpdatedAt: now}
	env := domain.EnvGroup{
		ID: "env-fallback", Name: "Fallback", ProviderID: provider.ID, Backend: "codex", Revision: 1,
		Environment: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: modelID, DisplayName: modelID, ProviderID: provider.ID,
		Source: domain.ModelSourceProvider, Backend: "codex", WireModel: wireModel, WireAPI: "chat",
		DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return fixture.database.UpsertProvider(ctx, provider) },
		func() error { return fixture.database.UpsertEnvGroup(ctx, env) },
		func() error { return fixture.database.UpsertModel(ctx, model) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
}

// seedTask stores one non-managed Task with the given runtime snapshot. Such a
// Task is exactly what the real fallback reuses: a normal Task the owner ran
// earlier, in the owner's project rather than the channel host project.
func (fixture *channelFallbackFixture) seedTask(t *testing.T, taskID string, createdAt time.Time, model domain.Model) {
	t.Helper()
	ctx := context.Background()
	snapshot := domain.RuntimeConfigSnapshot{
		ID: "runtime-" + taskID, WorkspaceID: fallbackOwnerWorkspace,
		Backend: model.Backend, ModelID: model.ID, WireModel: model.WireModel,
		EnvGroupID: model.DefaultEnvGroupID, CodexAccountID: model.CodexAccountID,
		PermissionsJSON: `{"approval":"never","filesystem":"workspace-write"}`, CreatedAt: createdAt,
	}
	if err := fixture.database.CreateRuntimeSnapshot(ctx, snapshot); err != nil {
		t.Fatalf("create runtime snapshot: %v", err)
	}
	task := domain.Task{
		ID: taskID, ProjectID: fallbackOwnerProject, WorkspaceID: fallbackOwnerWorkspace,
		Title: taskID, OriginalRequest: taskID, Status: domain.TaskActive,
		RuntimeConfigSnapshotID: snapshot.ID, CreatedAt: createdAt, UpdatedAt: createdAt,
	}
	if err := fixture.database.CreateTask(ctx, task); err != nil {
		t.Fatalf("create task: %v", err)
	}
}

func (fixture *channelFallbackFixture) nativeModel(t *testing.T) domain.Model {
	t.Helper()
	model, err := fixture.database.Model(context.Background(), domain.ClaudeNativeModelID("opus"))
	if err != nil {
		t.Fatal(err)
	}
	return model
}

func fallbackChannelInstance() domain.ChannelInstance {
	return domain.ChannelInstance{
		ID: "channel-fallback", HostProjectID: fallbackHostProject, HostWorkspaceID: fallbackHostWorkspace,
		Config: map[string]any{},
	}
}

// The task-842 reproduction: the newest non-managed Task carries an
// unauthenticated claude_native snapshot. That snapshot must be skipped, and the
// fallback must land on the Provider runtime that can actually run.
func TestResolveChannelRuntimeFallbackSkipsUnavailableClaudeNative(t *testing.T) {
	cases := []struct {
		name            string
		nativeAvailable bool
		wantSource      string
		wantModelID     string
	}{
		{
			name: "unavailable native snapshot is skipped in favor of provider", nativeAvailable: false,
			wantSource: domain.ModelSourceProvider, wantModelID: "model-fallback-provider",
		},
		{
			name: "available native snapshot remains selectable", nativeAvailable: true,
			wantSource: domain.ModelSourceClaudeNative, wantModelID: domain.ClaudeNativeModelID("opus"),
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			ctx := context.Background()
			var probedWorkspace string
			fixture := newChannelFallbackFixture(t, func(_ context.Context, workspaceID string) (bool, string) {
				probedWorkspace = workspaceID
				return testCase.nativeAvailable, ""
			})
			fixture.addProviderRuntime(t, "model-fallback-provider", "provider-model")
			fixture.seedTask(t, "task-native-newest", time.Now().UTC(), fixture.nativeModel(t))

			choice, err := fixture.service.resolveChannelRuntimeForWorkspace(ctx, fallbackChannelInstance(), fallbackHostWorkspace)
			if err != nil {
				t.Fatal(err)
			}
			if choice.ModelSource != testCase.wantSource || choice.Model.ID != testCase.wantModelID {
				t.Fatalf("choice=%#v, want source=%s model=%s", choice, testCase.wantSource, testCase.wantModelID)
			}
			// The login lives on the machine that runs the Task, so the probe must
			// target the execution Workspace rather than a source Task's.
			if probedWorkspace != fallbackHostWorkspace {
				t.Fatalf("probe workspace=%q, want %q", probedWorkspace, fallbackHostWorkspace)
			}
		})
	}
}

// An explicit claude_native choice is never rewritten. When the login is
// missing the caller gets an error naming the configuration and the fix.
func TestResolveChannelRuntimeExplicitClaudeNativeIsHonored(t *testing.T) {
	cases := []struct {
		name        string
		available   bool
		wantErr     bool
		errContains []string
	}{
		{name: "available native choice is used as written", available: true},
		{
			name: "unavailable native choice fails as configuration error", available: false, wantErr: true,
			errContains: []string{"claude_native", "登录 Claude Code"},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			ctx := context.Background()
			fixture := newChannelFallbackFixture(t, func(context.Context, string) (bool, string) {
				return testCase.available, "Claude Code 当前未登录"
			})
			instance := fallbackChannelInstance()
			instance.Config = map[string]any{"runtime_default": map[string]any{
				"model_source": domain.ModelSourceClaudeNative, "wire_model": "opus",
			}}
			choice, err := fixture.service.resolveChannelRuntimeForWorkspace(ctx, instance, fallbackHostWorkspace)
			if testCase.wantErr {
				if err == nil {
					t.Fatalf("unavailable native runtime resolved to %#v instead of failing", choice)
				}
				for _, fragment := range testCase.errContains {
					if !strings.Contains(err.Error(), fragment) {
						t.Fatalf("error %q does not mention %q", err, fragment)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if choice.ModelSource != domain.ModelSourceClaudeNative || choice.Model.ID != domain.ClaudeNativeModelID("opus") ||
				choice.WireModel != "opus" {
				t.Fatalf("explicit native choice was rewritten: %#v", choice)
			}
		})
	}
}

// No usable source at all must produce an actionable error instead of a Task
// that is certain to fail on its first Turn.
func TestResolveChannelRuntimeFailsWhenNoRuntimeCanAuthenticate(t *testing.T) {
	ctx := context.Background()
	fixture := newChannelFallbackFixture(t, func(context.Context, string) (bool, string) {
		return false, "Claude Code 当前未登录"
	})
	fixture.seedTask(t, "task-native-only", time.Now().UTC(), fixture.nativeModel(t))

	choice, err := fixture.service.resolveChannelRuntimeForWorkspace(ctx, fallbackChannelInstance(), fallbackHostWorkspace)
	if err == nil {
		t.Fatalf("no usable runtime resolved to %#v", choice)
	}
	for _, fragment := range []string{"没有可用的渠道运行时", "runtime_default", "登录 Claude Code"} {
		if !strings.Contains(err.Error(), fragment) {
			t.Fatalf("error %q does not mention %q", err, fragment)
		}
	}
}

// Selection must not depend on the store's incidental ordering: tied creation
// times are broken by task id, descending.
func TestResolveChannelRuntimeFallbackOrderIsDeterministic(t *testing.T) {
	ctx := context.Background()
	fixture := newChannelFallbackFixture(t, func(context.Context, string) (bool, string) { return false, "" })
	fixture.addProviderRuntime(t, "model-fallback-provider-a", "provider-model-a")
	fixture.addProviderRuntime(t, "model-fallback-provider-b", "provider-model-b")
	sameTime := time.Now().UTC().Truncate(time.Second)
	modelA, err := fixture.database.Model(ctx, "model-fallback-provider-a")
	if err != nil {
		t.Fatal(err)
	}
	modelB, err := fixture.database.Model(ctx, "model-fallback-provider-b")
	if err != nil {
		t.Fatal(err)
	}
	fixture.seedTask(t, "task-fallback-a", sameTime, modelA)
	fixture.seedTask(t, "task-fallback-b", sameTime, modelB)

	choice, err := fixture.service.resolveChannelRuntimeForWorkspace(ctx, fallbackChannelInstance(), fallbackHostWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	if choice.Model.ID != "model-fallback-provider-b" {
		t.Fatalf("choice=%#v, want the higher task id (task-fallback-b) to win a tie", choice)
	}
}
