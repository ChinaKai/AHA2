package app

import (
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// The Claude run environment and the context page must agree on two questions:
// does this run reach a third-party gateway, and which model name does Claude
// Code receive. Both sides answer them here so a run and its display cannot
// drift apart.

// claudeCanonicalEnvironment lists the variables whose spelling is normalised.
// An env group is free-form, so the same variable may appear in several cases;
// the runner merges overrides case-insensitively in map order, so leaving
// duplicates in place lets the child read either value at random.
var claudeCanonicalEnvironment = []string{
	"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_MODEL",
}

// NormalizeClaudeEnvironment rewrites every case variant of the ANTHROPIC_*
// variables Claude Code reads into the canonical uppercase key, in place.
//
// The value is chosen deterministically: the canonical uppercase key wins when
// present (it is also what a Linux child reads when both reach it); otherwise
// the variant whose key sorts first. All other variants are removed.
func NormalizeClaudeEnvironment(environment map[string]string) {
	if environment == nil {
		return
	}
	for _, canonical := range claudeCanonicalEnvironment {
		var variants []string
		for key := range environment {
			if key != canonical && strings.EqualFold(key, canonical) {
				variants = append(variants, key)
			}
		}
		if len(variants) == 0 {
			continue
		}
		sort.Strings(variants)
		if _, ok := environment[canonical]; !ok {
			environment[canonical] = environment[variants[0]]
		}
		for _, key := range variants {
			delete(environment, key)
		}
	}
}

// IsOfficialAnthropicBaseURL reports whether an endpoint is Anthropic's own API
// rather than a gateway. Only the host decides: a path, a trailing slash or the
// letter case do not make api.anthropic.com a gateway, and a host that merely
// contains the name (api.anthropic.com.example) is not Anthropic.
func IsOfficialAnthropicBaseURL(raw string) bool {
	value := strings.TrimSpace(raw)
	if value == "" {
		return false
	}
	if !strings.Contains(value, "://") {
		value = "https://" + value
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return false
	}
	return strings.EqualFold(parsed.Hostname(), "api.anthropic.com")
}

// ClaudeRunInheritsProcessEnv reports whether a Claude run on this workspace
// starts from AHA's own process environment. Local runs do; a run on an SSH,
// WSL or other remote host starts from that host's environment instead.
func ClaudeRunInheritsProcessEnv(workspace domain.Workspace) bool {
	return workspace.Transport != "wsl" && workspace.Transport != "ssh" && workspace.Locality != "remote"
}

// ClaudeRunVariable is the value of an ANTHROPIC_* variable a Claude run's
// process sees. A value the run environment sets (even an empty one) overrides
// the inherited one; when it sets none, a local run inherits AHA's own and a
// remote run inherits nothing AHA can see. Pass a normalised environment.
func ClaudeRunVariable(environment map[string]string, workspace domain.Workspace, name string) string {
	if value, ok := environment[name]; ok {
		return strings.TrimSpace(value)
	}
	if ClaudeRunInheritsProcessEnv(workspace) {
		return strings.TrimSpace(os.Getenv(name))
	}
	return ""
}

// ClaudeRunBaseURL is the ANTHROPIC_BASE_URL a Claude run reaches.
func ClaudeRunBaseURL(environment map[string]string, workspace domain.Workspace) string {
	return ClaudeRunVariable(environment, workspace, "ANTHROPIC_BASE_URL")
}

// ClaudeRunsThroughGateway reports whether a Claude run reaches a third-party
// endpoint rather than Anthropic on the operator's own login, a managed Claude
// account, or Anthropic's own API. Pass a normalised environment.
//
// An explicit base URL decides: Anthropic's own host is not a gateway, anything
// else is. Without one, a model that belongs to a non-official provider is
// still a gateway run; its endpoint may come from a source the environment
// does not show.
func ClaudeRunsThroughGateway(snapshot domain.RuntimeConfigSnapshot, model domain.Model, workspace domain.Workspace, environment map[string]string) bool {
	if snapshot.EnvGroupID == domain.ClaudeNativeEnvGroupID || snapshot.ClaudeAccountID != "" {
		return false
	}
	if model.Source == domain.ModelSourceClaudeNative {
		return false
	}
	if baseURL := ClaudeRunBaseURL(environment, workspace); baseURL != "" {
		return !IsOfficialAnthropicBaseURL(baseURL)
	}
	provider := strings.TrimSpace(model.ProviderID)
	return provider != "" && provider != domain.OfficialClaudeProviderID
}

// ClaudeRunModels decides the names a gateway run passes to Claude Code: the
// --model argument and ANTHROPIC_MODEL. It returns both unchanged for a run that
// is not through a gateway.
//
// The "[1m]" marker is added when the model declares a window of at least 1M,
// or when the operator already marked either name of the same model, so the two
// names always agree about which variant runs. ANTHROPIC_MODEL follows the
// marker only when it names the same model as --model (compared exactly, after
// removing markers), or when there is no --model and it is the model the run
// uses. A name is never marked twice.
func ClaudeRunModels(wireModel, envModel string, contextWindow int64, gateway bool) (string, string) {
	if !gateway {
		return wireModel, envModel
	}
	wire := strings.TrimSpace(wireModel)
	named := strings.TrimSpace(envModel)
	sameModel := wire != "" && named != "" &&
		domain.StripClaudeOneMillionMarker(wire) == domain.StripClaudeOneMillionMarker(named)
	mark := contextWindow >= domain.ClaudeOneMillionWindow
	if sameModel && (domain.HasClaudeOneMillionMarker(wire) || domain.HasClaudeOneMillionMarker(named)) {
		mark = true
	}
	if !mark {
		return wireModel, envModel
	}
	if wire != "" {
		wireModel = domain.ClaudeOneMillionModel(wire, domain.ClaudeOneMillionWindow)
	}
	if named != "" && (wire == "" || sameModel) {
		envModel = domain.ClaudeOneMillionModel(named, domain.ClaudeOneMillionWindow)
	}
	return wireModel, envModel
}

// ClaudeRunEffectiveModel is the model Claude Code actually runs: --model when
// set, which takes precedence over ANTHROPIC_MODEL, and otherwise the variable.
func ClaudeRunEffectiveModel(cliModel, envModel string) string {
	if model := strings.TrimSpace(cliModel); model != "" {
		return model
	}
	return strings.TrimSpace(envModel)
}

// ClaudeRun is how a Claude run is started: the environment overrides handed to
// the process, the --model argument (empty for none), the ANTHROPIC_MODEL the
// process ends up seeing, and whether it reaches a third-party gateway.
type ClaudeRun struct {
	Environment map[string]string
	Model       string
	EnvModel    string
	Gateway     bool
}

// ResolveClaudeRun is the single place that decides how a Claude run starts.
// Execution launches the CLI from it, the Turn records the window it implies,
// and the context page uses it for Turns that recorded none, so the three can
// never disagree. The input environment is not modified.
//
// The native source clears ANTHROPIC_* so the run uses Claude Code's own login
// even when AHA was launched with those variables set. Any other run resolves
// ANTHROPIC_MODEL the way its process will: the run environment first, then,
// for a local run, AHA's inherited value. When a gateway model needs the "[1m]"
// marker on that name, the marked value is written into the overrides so it
// replaces the inherited one.
func ResolveClaudeRun(snapshot domain.RuntimeConfigSnapshot, model domain.Model, workspace domain.Workspace, environment map[string]string) ClaudeRun {
	run := ClaudeRun{Environment: make(map[string]string, len(environment)+1), Model: model.WireModel}
	for key, value := range environment {
		run.Environment[key] = value
	}
	// One spelling per variable: the runner merges overrides case-insensitively
	// in map order, so a second spelling would let the child read either value.
	NormalizeClaudeEnvironment(run.Environment)
	if snapshot.EnvGroupID == domain.ClaudeNativeEnvGroupID {
		for _, name := range claudeCanonicalEnvironment {
			run.Environment[name] = ""
		}
		if run.Model == "default" {
			run.Model = ""
		}
	}
	run.Gateway = ClaudeRunsThroughGateway(snapshot, model, workspace, run.Environment)
	named := ClaudeRunVariable(run.Environment, workspace, "ANTHROPIC_MODEL")
	run.Model, run.EnvModel = ClaudeRunModels(run.Model, named, model.ContextWindow, run.Gateway)
	if _, explicit := run.Environment["ANTHROPIC_MODEL"]; explicit || run.EnvModel != named {
		run.Environment["ANTHROPIC_MODEL"] = run.EnvModel
	}
	return run
}

// ClaudeRunContextWindow is the window a resolved run is budgeted at, for a
// model that declares none. storedWireModel names the model when the run passes
// neither --model nor ANTHROPIC_MODEL (the native "default"), so the alias still
// resolves; resolvedModel is the concrete id the CLI reported, when known.
func ClaudeRunContextWindow(run ClaudeRun, storedWireModel, resolvedModel string) int64 {
	name := ClaudeRunEffectiveModel(run.Model, run.EnvModel)
	if name == "" {
		name = strings.TrimSpace(storedWireModel)
	}
	return ClaudeContextWindow(name, resolvedModel, run.Gateway)
}
