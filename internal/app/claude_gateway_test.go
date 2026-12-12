package app

import (
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Duplicate spellings must collapse to the canonical key with a value chosen
// the same way every time, whatever the map iteration order.
func TestNormalizeClaudeEnvironmentIsDeterministic(t *testing.T) {
	t.Parallel()
	for range 200 {
		environment := map[string]string{
			"anthropic_model": "lower", "Anthropic_Model": "mixed", "ANTHROPIC_MODEL": "upper",
			"anthropic_base_url": "https://b.example", "Anthropic_Base_Url": "https://a.example",
			"OTHER": "kept",
		}
		NormalizeClaudeEnvironment(environment)
		want := map[string]string{
			// The uppercase key wins when present.
			"ANTHROPIC_MODEL": "upper",
			// Otherwise the variant whose key sorts first ("Anthropic_Base_Url").
			"ANTHROPIC_BASE_URL": "https://a.example",
			"OTHER":              "kept",
		}
		if len(environment) != len(want) {
			t.Fatalf("environment = %#v, want %#v", environment, want)
		}
		for key, value := range want {
			if environment[key] != value {
				t.Fatalf("environment = %#v, want %#v", environment, want)
			}
		}
	}
}

func TestIsOfficialAnthropicBaseURL(t *testing.T) {
	t.Parallel()
	for _, endpoint := range []string{
		"https://api.anthropic.com", "https://api.anthropic.com/", "https://API.Anthropic.com",
		"https://api.anthropic.com/v1", " https://api.anthropic.com:443/ ", "api.anthropic.com",
	} {
		if !IsOfficialAnthropicBaseURL(endpoint) {
			t.Fatalf("%q is Anthropic's own API", endpoint)
		}
	}
	for _, endpoint := range []string{
		"", "https://gateway.example", "https://api.anthropic.com.example", "https://proxy.example/api.anthropic.com",
	} {
		if IsOfficialAnthropicBaseURL(endpoint) {
			t.Fatalf("%q is not Anthropic's own API", endpoint)
		}
	}
}

// A remote run does not inherit AHA's environment, so an endpoint set on the AHA
// process must not be attributed to it; a local run does inherit it.
func TestClaudeRunBaseURLInheritsOnlyOnLocalRuns(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "https://inherited.example")
	local := domain.Workspace{Locality: "local", Transport: "native"}
	if got := ClaudeRunBaseURL(map[string]string{}, local); got != "https://inherited.example" {
		t.Fatalf("local run base URL = %q, want the inherited one", got)
	}
	if got := ClaudeRunBaseURL(map[string]string{"ANTHROPIC_BASE_URL": ""}, local); got != "" {
		t.Fatalf("an explicit blank must override the inherited value, got %q", got)
	}
	for _, remote := range []domain.Workspace{{Locality: "remote", Transport: "ssh"}, {Transport: "ssh"}, {Transport: "wsl"}} {
		if got := ClaudeRunBaseURL(map[string]string{}, remote); got != "" {
			t.Fatalf("%#v inherited AHA's endpoint %q", remote, got)
		}
	}
}

func TestClaudeRunsThroughGateway(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "")
	gatewayEnv := map[string]string{"ANTHROPIC_BASE_URL": "https://gateway.example"}
	provider := domain.Model{ProviderID: "provider-gateway", Source: domain.ModelSourceProvider}
	remote := domain.Workspace{Transport: "ssh"}
	cases := []struct {
		name        string
		snapshot    domain.RuntimeConfigSnapshot
		model       domain.Model
		environment map[string]string
		want        bool
	}{
		{"custom endpoint", domain.RuntimeConfigSnapshot{EnvGroupID: "env"}, provider, gatewayEnv, true},
		{"provider model without an endpoint", domain.RuntimeConfigSnapshot{EnvGroupID: "env"}, provider, map[string]string{}, true},
		{"official endpoint", domain.RuntimeConfigSnapshot{EnvGroupID: "env"}, provider, map[string]string{"ANTHROPIC_BASE_URL": "https://API.anthropic.com/"}, false},
		{"official provider without an endpoint", domain.RuntimeConfigSnapshot{EnvGroupID: "env"}, domain.Model{ProviderID: domain.OfficialClaudeProviderID}, map[string]string{}, false},
		{"no provider, no endpoint", domain.RuntimeConfigSnapshot{EnvGroupID: "env"}, domain.Model{}, map[string]string{}, false},
		{"native env group", domain.RuntimeConfigSnapshot{EnvGroupID: domain.ClaudeNativeEnvGroupID}, provider, gatewayEnv, false},
		{"managed Claude account", domain.RuntimeConfigSnapshot{EnvGroupID: "env", ClaudeAccountID: "acct"}, provider, gatewayEnv, false},
		{"claude_native model", domain.RuntimeConfigSnapshot{EnvGroupID: "env"}, domain.Model{Source: domain.ModelSourceClaudeNative}, gatewayEnv, false},
	}
	for _, tc := range cases {
		if got := ClaudeRunsThroughGateway(tc.snapshot, tc.model, remote, tc.environment); got != tc.want {
			t.Fatalf("%s: gateway = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestClaudeRunModels(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name              string
		wire, env         string
		window            int64
		gateway           bool
		wantWire, wantEnv string
	}{
		{"1M marks both", "glm-5.4", "glm-5.4", 1_000_000, true, "glm-5.4[1m]", "glm-5.4[1m]"},
		{"below 1M leaves both", "glm-5.4", "glm-5.4", 999_999, true, "glm-5.4", "glm-5.4"},
		{"not a gateway leaves both", "opus", "opus", 1_000_000, false, "opus", "opus"},
		{"no double marker", "glm-5.4[1M]", "glm-5.4[1m]", 1_000_000, true, "glm-5.4[1M]", "glm-5.4[1m]"},
		// M1: the model is named only by ANTHROPIC_MODEL.
		{"env-only model is marked", "", "glm-5.4", 1_000_000, true, "", "glm-5.4[1m]"},
		{"env-only model below 1M", "", "glm-5.4", 200_000, true, "", "glm-5.4"},
		{"different env model untouched", "glm-5.4", "other", 1_000_000, true, "glm-5.4[1m]", "other"},
		// S1: model ids are compared exactly, so a case difference is a different model.
		{"case differs means a different model", "GLM-5.4", "glm-5.4", 1_000_000, true, "GLM-5.4[1m]", "glm-5.4"},
		// An operator's marker on either name of the same model marks both.
		{"env marker carries to --model", "glm-5.4", "glm-5.4[1m]", 0, true, "glm-5.4[1m]", "glm-5.4[1m]"},
		{"wire marker carries to env", "glm-5.4[1m]", "glm-5.4", 0, true, "glm-5.4[1m]", "glm-5.4[1m]"},
		{"empty stays empty", "", "", 1_000_000, true, "", ""},
	}
	for _, tc := range cases {
		wire, env := ClaudeRunModels(tc.wire, tc.env, tc.window, tc.gateway)
		if wire != tc.wantWire || env != tc.wantEnv {
			t.Fatalf("%s: got (%q, %q), want (%q, %q)", tc.name, wire, env, tc.wantWire, tc.wantEnv)
		}
	}
	if got := ClaudeRunEffectiveModel("", "glm-5.4[1m]"); got != "glm-5.4[1m]" {
		t.Fatalf("effective model without --model = %q", got)
	}
	if got := ClaudeRunEffectiveModel("a", "b"); got != "a" {
		t.Fatalf("--model must take precedence, got %q", got)
	}
}

// R2-M3: on a local workspace the run inherits AHA's own ANTHROPIC_MODEL when
// neither the wire model nor the env group names one. A 1M gateway model must
// get the marker on that inherited name too, written as an override so the
// child sees the marked value.
func TestResolveClaudeRunMarksInheritedModel(t *testing.T) {
	t.Setenv("ANTHROPIC_MODEL", "glm-5.4")
	t.Setenv("ANTHROPIC_BASE_URL", "https://gateway.example")
	local := domain.Workspace{Transport: "native", Locality: "local"}
	snapshot := domain.RuntimeConfigSnapshot{Backend: "claude", EnvGroupID: "env-gateway"}
	model := domain.Model{ProviderID: "provider-gateway", Source: domain.ModelSourceProvider, ContextWindow: 1_000_000}

	run := ResolveClaudeRun(snapshot, model, local, map[string]string{})
	if !run.Gateway || run.Model != "" || run.EnvModel != "glm-5.4[1m]" || run.Environment["ANTHROPIC_MODEL"] != "glm-5.4[1m]" {
		t.Fatalf("run = %+v, want the inherited model marked as an override", run)
	}
	if got := ClaudeRunContextWindow(run, "", ""); got != 1_000_000 {
		t.Fatalf("window = %d, want 1000000", got)
	}

	// Below 1M nothing is overridden: the child keeps reading the inherited name.
	model.ContextWindow = 200_000
	run = ResolveClaudeRun(snapshot, model, local, map[string]string{})
	if _, set := run.Environment["ANTHROPIC_MODEL"]; set || run.EnvModel != "glm-5.4" {
		t.Fatalf("run = %+v, want the inherited name untouched", run)
	}
	if got := ClaudeRunContextWindow(run, "", ""); got != 200_000 {
		t.Fatalf("window = %d, want the 200000 gateway fallback", got)
	}

	// A marker typed into AHA's own environment is honoured as-is.
	t.Setenv("ANTHROPIC_MODEL", "glm-5.4[1m]")
	model.ContextWindow = 0
	run = ResolveClaudeRun(snapshot, model, local, map[string]string{})
	if run.EnvModel != "glm-5.4[1m]" || ClaudeRunContextWindow(run, "", "") != 1_000_000 {
		t.Fatalf("run = %+v, want the inherited marker to give 1M", run)
	}

	// An explicit wire model or env group value wins over the inherited one.
	model.WireModel, model.ContextWindow = "kimi-k3", 1_000_000
	run = ResolveClaudeRun(snapshot, model, local, map[string]string{"ANTHROPIC_MODEL": "kimi-k3"})
	if run.Model != "kimi-k3[1m]" || run.EnvModel != "kimi-k3[1m]" {
		t.Fatalf("run = %+v, want the explicit names to win", run)
	}

	// A remote run inherits nothing AHA can see.
	model.WireModel = ""
	run = ResolveClaudeRun(snapshot, model, domain.Workspace{Transport: "ssh"}, map[string]string{"ANTHROPIC_BASE_URL": "https://gateway.example"})
	if run.EnvModel != "" {
		t.Fatalf("remote run = %+v, want no inherited model", run)
	}
}

// The native source and managed accounts keep clearing ANTHROPIC_* and are
// never marked, whatever AHA's own process carries.
func TestResolveClaudeRunKeepsOfficialRunsClean(t *testing.T) {
	t.Setenv("ANTHROPIC_MODEL", "glm-5.4")
	t.Setenv("ANTHROPIC_BASE_URL", "https://gateway.example")
	local := domain.Workspace{Transport: "native", Locality: "local"}
	native := ResolveClaudeRun(domain.RuntimeConfigSnapshot{EnvGroupID: domain.ClaudeNativeEnvGroupID},
		domain.Model{WireModel: "default", Source: domain.ModelSourceClaudeNative, ContextWindow: 1_000_000}, local,
		map[string]string{"anthropic_model": "x", "ANTHROPIC_API_KEY": "k"})
	if native.Gateway || native.Model != "" || native.EnvModel != "" {
		t.Fatalf("native run = %+v", native)
	}
	for _, name := range claudeCanonicalEnvironment {
		if value, ok := native.Environment[name]; !ok || value != "" {
			t.Fatalf("native run must blank %s: %#v", name, native.Environment)
		}
	}
	if len(native.Environment) != len(claudeCanonicalEnvironment) {
		t.Fatalf("native run kept another spelling: %#v", native.Environment)
	}
	managed := ResolveClaudeRun(domain.RuntimeConfigSnapshot{EnvGroupID: "env", ClaudeAccountID: "acct"},
		domain.Model{WireModel: "opus", ContextWindow: 1_000_000}, local, map[string]string{})
	if managed.Gateway || managed.Model != "opus" {
		t.Fatalf("managed run = %+v", managed)
	}
}
