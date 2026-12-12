package httpapi

import (
	"context"
	"testing"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// The native source blanks ANTHROPIC_* so the run reaches Anthropic on the
// operator's own login. Reporting the endpoint the AHA process happens to carry
// instead would mark an Official run as gateway-routed and budget its window at
// the 200K fallback -- a wrong answer only on a host whose AHA is launched with
// a gateway endpoint, which is exactly where it would be believed.
func TestClaudeRunEnvironmentBlanksNativeSource(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "https://tokens-api.example")
	server := &Server{}
	snapshot := domain.RuntimeConfigSnapshot{EnvGroupID: domain.ClaudeNativeEnvGroupID}
	for _, item := range []domain.Workspace{
		{Transport: "native", Locality: "local"},
		{Transport: "wsl", Locality: "local"},
	} {
		environment := server.claudeRunEnvironment(context.Background(), snapshot, item)
		if got := app.ClaudeRunBaseURL(environment, item); got != "" {
			t.Fatalf("native source reported endpoint %q, want it blanked", got)
		}
		if app.ClaudeRunsThroughGateway(snapshot, domain.Model{}, item, environment) {
			t.Fatalf("native source resolved as gateway-routed: %v", environment)
		}
		if got := environment["ANTHROPIC_MODEL"]; got != "" {
			t.Fatalf("native source reported model %q, want it blanked", got)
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
	environment := server.claudeRunEnvironment(ctx, domain.RuntimeConfigSnapshot{EnvGroupID: group.ID}, domain.Workspace{Transport: "ssh"})
	want := map[string]string{"ANTHROPIC_BASE_URL": "https://gateway.example", "ANTHROPIC_MODEL": "glm-5.4"}
	if len(environment) != len(want) {
		t.Fatalf("environment = %#v, want %#v", environment, want)
	}
	for key, value := range want {
		if environment[key] != value {
			t.Fatalf("environment = %#v, want %#v", environment, want)
		}
	}
}
