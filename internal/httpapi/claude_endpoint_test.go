package httpapi

import (
	"context"
	"testing"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// The native source blanks ANTHROPIC_* so the run reaches Anthropic on the
// operator's own login. Reporting the endpoint or model the AHA process happens
// to carry instead would mark an Official run as gateway-routed and budget its
// window at the 200K fallback -- a wrong answer only on a host whose AHA is
// launched with a gateway endpoint, which is exactly where it would be believed.
func TestClaudeRunEnvironmentBlanksNativeSource(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "https://tokens-api.example")
	t.Setenv("ANTHROPIC_MODEL", "glm-5.4[1m]")
	server := &Server{}
	snapshot := domain.RuntimeConfigSnapshot{Backend: "claude", EnvGroupID: domain.ClaudeNativeEnvGroupID, WireModel: "default"}
	for _, item := range []domain.Workspace{
		{Transport: "native", Locality: "local"},
		{Transport: "wsl", Locality: "local"},
	} {
		run := app.ResolveClaudeRun(snapshot, domain.Model{WireModel: "default"}, item, server.claudeRunEnvironment(context.Background(), snapshot))
		if run.Gateway || run.Model != "" || run.EnvModel != "" {
			t.Fatalf("native source resolved as %+v, want a blank direct run", run)
		}
		if got := app.ClaudeRunBaseURL(run.Environment, item); got != "" {
			t.Fatalf("native source reported endpoint %q, want it blanked", got)
		}
		if got := app.ClaudeRunContextWindow(run, "default", ""); got != 1_000_000 {
			t.Fatalf("native default window = %d, want the alias's 1000000", got)
		}
	}
}

// The page reads the env group the way execution does: one spelling per
// variable, the uppercase one winning, so both see the same model and endpoint.
func TestClaudeRunEnvironmentNormalisesVariableSpelling(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, t.TempDir()+"/aha2.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	group := domain.EnvGroup{
		ID: "env-case", Name: "Case", ProviderID: "provider-case", Backend: "claude", Revision: 1,
		Environment: map[string]string{
			"anthropic_base_url": "https://gateway.example",
			"ANTHROPIC_MODEL":    "glm-5.4", "anthropic_model": "glm-5.4-stale", "Anthropic_Model": "other",
		},
		SecretRefs: map[string]string{},
	}
	if err := database.UpsertEnvGroup(ctx, group); err != nil {
		t.Fatal(err)
	}
	server := &Server{store: database}
	snapshot := domain.RuntimeConfigSnapshot{Backend: "claude", EnvGroupID: group.ID}
	remote := domain.Workspace{Transport: "ssh"}
	run := app.ResolveClaudeRun(snapshot, domain.Model{ProviderID: "provider-case"}, remote, server.claudeRunEnvironment(ctx, snapshot))
	want := map[string]string{"ANTHROPIC_BASE_URL": "https://gateway.example", "ANTHROPIC_MODEL": "glm-5.4"}
	if len(run.Environment) != len(want) || !run.Gateway || run.EnvModel != "glm-5.4" {
		t.Fatalf("run = %+v, want environment %#v through a gateway", run, want)
	}
	for key, value := range want {
		if run.Environment[key] != value {
			t.Fatalf("environment = %#v, want %#v", run.Environment, want)
		}
	}
}

// R2-M3: an older Turn on a local workspace whose model name came only from
// AHA's own ANTHROPIC_MODEL is displayed from that inherited name, as the run
// read it. A marker the operator typed there gives 1M; a bare name through a
// gateway gives the fallback.
func TestDisplayWindowReadsInheritedModelOnLocalRuns(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, t.TempDir()+"/aha2.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	group := domain.EnvGroup{
		ID: "env-inherit", Name: "Gateway", ProviderID: "provider-inherit", Backend: "claude", Revision: 1,
		Environment: map[string]string{"ANTHROPIC_BASE_URL": "https://gateway.example"}, SecretRefs: map[string]string{},
	}
	if err := database.UpsertEnvGroup(ctx, group); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertModel(ctx, domain.Model{ID: "model-inherit", DisplayName: "Inherit", ProviderID: "provider-inherit", Source: domain.ModelSourceProvider, Backend: "claude", DefaultEnvGroupID: group.ID}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateProject(ctx, domain.Project{ID: "project-inherit", Name: "Inherit", ProjectType: "folder"}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateWorkspace(ctx, domain.Workspace{ID: "workspace-inherit", ProjectID: "project-inherit", Name: "W", Locality: "local", Transport: "native", RootPath: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	snapshot := domain.RuntimeConfigSnapshot{ID: "snapshot-inherit", WorkspaceID: "workspace-inherit", Backend: "claude", ModelID: "model-inherit", EnvGroupID: group.ID, EnvGroupRevision: 1}
	if err := database.CreateRuntimeSnapshot(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	server := &Server{store: database}
	turn := domain.Turn{RuntimeConfigSnapshotID: snapshot.ID}
	local := domain.Workspace{Transport: "native", Locality: "local"}

	t.Setenv("ANTHROPIC_MODEL", "glm-5.4[1m]")
	if got := server.displayContextWindow(ctx, turn, local); got != 1_000_000 {
		t.Fatalf("inherited marked model: window = %d, want 1000000", got)
	}
	t.Setenv("ANTHROPIC_MODEL", "glm-5.4")
	if got := server.displayContextWindow(ctx, turn, local); got != 200_000 {
		t.Fatalf("inherited bare model: window = %d, want the 200000 fallback", got)
	}
	// A remote run does not inherit AHA's value.
	t.Setenv("ANTHROPIC_MODEL", "glm-5.4[1m]")
	if got := server.displayContextWindow(ctx, turn, domain.Workspace{Transport: "ssh"}); got != 200_000 {
		t.Fatalf("remote run: window = %d, want the 200000 fallback", got)
	}
}
