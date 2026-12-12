package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// recordingModelClient answers every request with 200 and records the "model"
// field of each JSON body it receives, keyed by URL path.
func recordingModelClient() (*http.Client, func() map[string][]string) {
	var mu sync.Mutex
	seen := map[string][]string{}
	client := &http.Client{Transport: probeRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		var payload map[string]any
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			return healthJSONResponse(http.StatusBadRequest, `{"error":"bad json"}`, nil), nil
		}
		model, _ := payload["model"].(string)
		mu.Lock()
		seen[request.URL.Path] = append(seen[request.URL.Path], model)
		mu.Unlock()
		return healthJSONResponse(http.StatusOK, `{}`, nil), nil
	})}
	return client, func() map[string][]string {
		mu.Lock()
		defer mu.Unlock()
		copied := make(map[string][]string, len(seen))
		for path, models := range seen {
			copied[path] = append([]string(nil), models...)
		}
		return copied
	}
}

// A stored Claude model may still carry Claude Code's "[1m]" marker, possibly
// more than once. The gateway serves the bare id, so the health check must send
// that or report a healthy model as missing.
func TestCheckModelHealthStripsClaudeOneMillionMarker(t *testing.T) {
	t.Parallel()
	for _, wireModel := range []string{"glm-5.4[1m]", " glm-5.4[1M] ", "glm-5.4[1m] [1M]"} {
		client, seen := recordingModelClient()
		health := CheckModelHealth(context.Background(), client, "https://gateway.example", "",
			"secret-key", "bearer", "claude", wireModel, "anthropic_messages", 5*time.Second)
		if health.Status != ModelHealthOK {
			t.Fatalf("%q: status=%q detail=%q", wireModel, health.Status, health.Detail)
		}
		if got := seen()["/v1/messages"]; len(got) != 1 || got[0] != "glm-5.4" {
			t.Fatalf("%q: sent models = %v, want [glm-5.4]", wireModel, got)
		}
	}
}

// The marker is Claude Code's convention only. A Codex or DSH model id that
// really ends in "[1m]" upstream must reach the gateway unchanged.
func TestCheckModelHealthKeepsMarkerForNonClaudeBackends(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ backend, wireAPI, path string }{
		{"codex", "responses", "/v1/responses"},
		{"codex", "chat", "/v1/chat/completions"},
		{"dsh", "anthropic_messages", "/v1/v1/messages"},
	} {
		client, seen := recordingModelClient()
		health := CheckModelHealth(context.Background(), client, "https://gateway.example/v1", "",
			"secret-key", "bearer", tc.backend, "vendor-model[1m]", tc.wireAPI, 5*time.Second)
		if health.Status != ModelHealthOK {
			t.Fatalf("%s/%s: status=%q detail=%q", tc.backend, tc.wireAPI, health.Status, health.Detail)
		}
		if got := seen()[tc.path]; len(got) != 1 || got[0] != "vendor-model[1m]" {
			t.Fatalf("%s/%s: sent %v, want the id unchanged (all=%v)", tc.backend, tc.wireAPI, got, seen())
		}
	}
}

// A Claude model id that is nothing but markers would leave an empty model.
// The check must refuse it without sending anything upstream.
func TestCheckModelHealthRejectsMarkerOnlyClaudeModel(t *testing.T) {
	t.Parallel()
	for _, wireModel := range []string{"[1M]", " [1m] [1m] "} {
		client, seen := recordingModelClient()
		health := CheckModelHealth(context.Background(), client, "https://gateway.example", "",
			"secret-key", "bearer", "claude", wireModel, "anthropic_messages", 5*time.Second)
		if health.Status != ModelHealthRejected || !strings.Contains(health.Detail, "[1m]") {
			t.Fatalf("%q: status=%q detail=%q, want a rejection naming the marker", wireModel, health.Status, health.Detail)
		}
		if sent := seen(); len(sent) != 0 {
			t.Fatalf("%q: requests were sent: %v", wireModel, sent)
		}
	}
}

// A model name without the marker reaches the gateway exactly as stored.
func TestCheckModelHealthKeepsUnmarkedModelID(t *testing.T) {
	t.Parallel()
	client, seen := recordingModelClient()
	health := CheckModelHealth(context.Background(), client, "https://gateway.example", "",
		"secret-key", "bearer", "claude", "vendor/model-1m", "anthropic_messages", 5*time.Second)
	if health.Status != ModelHealthOK {
		t.Fatalf("status=%q detail=%q", health.Status, health.Detail)
	}
	if got := seen()["/v1/messages"]; len(got) != 1 || got[0] != "vendor/model-1m" {
		t.Fatalf("sent models = %v, want the stored id", got)
	}
}

// Every protocol probe sends the id exactly as given, as DSH and Codex do.
func TestProbeWireAPISendsIDAsGiven(t *testing.T) {
	t.Parallel()
	for _, wireAPI := range []string{"responses", "chat_completions", "anthropic_messages"} {
		client, seen := recordingModelClient()
		status, _, detail := probeWireAPI(context.Background(), client, "https://gateway.example/v1", "secret-key", "bearer", "glm-5.4[1m] [1M]", wireAPI)
		if status != "supported" {
			t.Fatalf("%s: status=%q detail=%q", wireAPI, status, detail)
		}
		for path, models := range seen() {
			for _, model := range models {
				if model != "glm-5.4[1m] [1M]" {
					t.Fatalf("%s: %s sent model %q, want the id unchanged", wireAPI, path, model)
				}
			}
		}
	}
}

// selectiveModelClient serves only the listed model ids on /v1/messages and
// answers any other id with the given status, recording every id it receives.
func selectiveModelClient(missingStatus int, served ...string) (*http.Client, func() []string) {
	var mu sync.Mutex
	var sent []string
	client := &http.Client{Transport: probeRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		var payload map[string]any
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			return healthJSONResponse(http.StatusBadRequest, `{"error":"bad json"}`, nil), nil
		}
		model, _ := payload["model"].(string)
		mu.Lock()
		sent = append(sent, model)
		mu.Unlock()
		if request.URL.Path == "/v1/messages" {
			for _, id := range served {
				if model == id {
					return healthJSONResponse(http.StatusOK, `{}`, nil), nil
				}
			}
		}
		return healthJSONResponse(missingStatus, `{"error":{"message":"model not found"}}`, nil), nil
	})}
	return client, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), sent...)
	}
}

// probeBoth runs the provider probe and both health checks against fresh
// clients serving only the given ids, so their verdicts can be compared.
func probeBoth(t *testing.T, missing int, modelID string, served ...string) (caps map[string]string, errs map[string]string, sent []string, claude, dsh ModelHealth) {
	t.Helper()
	client, sentModels := selectiveModelClient(missing, served...)
	caps, _, errs = ProbeModelCapabilitiesForProviderContext(context.Background(), "https://gateway.example", "",
		"secret-key", "x-api-key", modelID, 5*time.Second, client)
	sent = sentModels()
	for _, backend := range []string{"claude", "dsh"} {
		client, _ := selectiveModelClient(missing, served...)
		health := CheckModelHealth(context.Background(), client, "https://gateway.example", "",
			"secret-key", "x-api-key", backend, modelID, "anthropic_messages", 5*time.Second)
		if backend == "claude" {
			claude = health
		} else {
			dsh = health
		}
	}
	return caps, errs, sent, claude, dsh
}

func supportedStatus(status string) bool { return status == "supported" || status == "rate_limited" }

// The upstream really serves "vendor-model[1m]" and not "vendor-model". DSH
// sends the id as given and works; Claude Code strips the marker and does not.
// The probe must say so per backend, matching both health checks.
func TestProbeSplitsClaudeAndDSHWhenOnlyMarkedIDIsServed(t *testing.T) {
	t.Parallel()
	for _, missing := range []int{http.StatusBadRequest, http.StatusNotFound} {
		caps, _, _, claude, dsh := probeBoth(t, missing, "vendor-model[1m]", "vendor-model[1m]")
		if caps["anthropic_messages"] != "supported" || supportedStatus(caps[ClaudeAnthropicMessagesCapability]) {
			t.Fatalf("missing=%d: capabilities = %v, want DSH supported and Claude not", missing, caps)
		}
		if dsh.Status != ModelHealthOK || claude.Status == ModelHealthOK {
			t.Fatalf("missing=%d: health dsh=%q claude=%q, want them to match the probe", missing, dsh.Status, claude.Status)
		}
	}
}

// The upstream serves only "vendor-model"; the stored id carries a hand-typed
// marker. Claude Code strips it and works; DSH sends it as given and does not.
func TestProbeSplitsClaudeAndDSHWhenOnlyBareIDIsServed(t *testing.T) {
	t.Parallel()
	for _, missing := range []int{http.StatusBadRequest, http.StatusNotFound} {
		caps, _, sent, claude, dsh := probeBoth(t, missing, "vendor-model[1m] [1M]", "vendor-model")
		if supportedStatus(caps["anthropic_messages"]) || caps[ClaudeAnthropicMessagesCapability] != "supported" {
			t.Fatalf("missing=%d: capabilities = %v, want Claude supported and DSH not", missing, caps)
		}
		if claude.Status != ModelHealthOK || dsh.Status == ModelHealthOK {
			t.Fatalf("missing=%d: health claude=%q dsh=%q, want them to match the probe", missing, claude.Status, dsh.Status)
		}
		var bare, marked bool
		for _, model := range sent {
			bare = bare || model == "vendor-model"
			marked = marked || model == "vendor-model[1m] [1M]"
		}
		if !bare || !marked {
			t.Fatalf("missing=%d: sent %v, want both the given and the bare id", missing, sent)
		}
	}
}

// A clean id is probed exactly as before: no Claude-specific key and no
// request beyond the three protocols.
func TestProbeCleanIDHasNoClaudeSpecificProbe(t *testing.T) {
	t.Parallel()
	client, seen := recordingModelClient()
	caps, _, _ := ProbeModelCapabilitiesForProviderContext(context.Background(), "https://gateway.example", "",
		"secret-key", "x-api-key", "glm-5.4", 5*time.Second, client)
	if _, ok := caps[ClaudeAnthropicMessagesCapability]; ok || caps["anthropic_messages"] != "supported" {
		t.Fatalf("capabilities = %v, want no Claude-specific key", caps)
	}
	requests := 0
	for _, models := range seen() {
		requests += len(models)
	}
	if requests != 3 {
		t.Fatalf("sent %d requests (%v), want one per protocol", requests, seen())
	}
}

// An id that is only markers leaves Claude nothing to send: its key is
// rejected without a request, while the as-given probe runs for DSH.
func TestProbeRejectsMarkerOnlyIDForClaude(t *testing.T) {
	t.Parallel()
	client, seen := recordingModelClient()
	caps, _, errs := ProbeModelCapabilitiesForProviderContext(context.Background(), "https://gateway.example", "",
		"secret-key", "x-api-key", "[1M]", 5*time.Second, client)
	if caps[ClaudeAnthropicMessagesCapability] != "rejected" || !strings.Contains(errs[ClaudeAnthropicMessagesCapability], "[1m]") {
		t.Fatalf("capabilities = %v errors = %v, want Claude rejected naming the marker", caps, errs)
	}
	for path, models := range seen() {
		for _, model := range models {
			if model != "[1M]" {
				t.Fatalf("%s sent %q, want only the id as given", path, model)
			}
		}
	}
}

// routedModelClient serves Anthropic Messages per base path: a request to
// "<prefix>/v1/messages" succeeds only for the ids listed under that prefix.
// Everything else is a 404, as from a gateway without that route or model.
func routedModelClient(served map[string][]string) *http.Client {
	return &http.Client{Transport: probeRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		var payload map[string]any
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			return healthJSONResponse(http.StatusBadRequest, `{"error":"bad json"}`, nil), nil
		}
		model, _ := payload["model"].(string)
		for prefix, ids := range served {
			if request.URL.Path != prefix+"/v1/messages" {
				continue
			}
			for _, id := range ids {
				if model == id {
					return healthJSONResponse(http.StatusOK, `{}`, nil), nil
				}
			}
		}
		return healthJSONResponse(http.StatusNotFound, `{"error":{"message":"model not found"}}`, nil), nil
	})}
}

// probeOneAddress probes a marked id against a provider whose Anthropic
// candidates are /configured, /default and /default/anthropic, then runs both
// backends' health checks against the single address the provider would keep.
// Each backend's health must agree with the capability it reads.
func probeOneAddress(t *testing.T, served map[string][]string, wantBase string) map[string]string {
	t.Helper()
	const (
		baseURL       = "https://gateway.example/default"
		configuredURL = "https://gateway.example/configured"
	)
	caps, anthropicBase, errs := ProbeModelCapabilitiesForProviderContext(context.Background(), baseURL, configuredURL,
		"secret-key", "x-api-key", "vendor-model[1m]", 5*time.Second, routedModelClient(served))
	if anthropicBase != wantBase {
		t.Fatalf("anthropic base = %q, want %q (capabilities %v errors %v)", anthropicBase, wantBase, caps, errs)
	}
	effective := configuredURL
	if anthropicBase != "" {
		effective = anthropicBase
	}
	for backend, capability := range map[string]string{"claude": ClaudeAnthropicMessagesCapability, "dsh": "anthropic_messages"} {
		health := CheckModelHealth(context.Background(), routedModelClient(served), baseURL, effective,
			"secret-key", "x-api-key", backend, "vendor-model[1m]", "anthropic_messages", 5*time.Second)
		if (health.Status == ModelHealthOK) != (caps[capability] == "supported") {
			t.Fatalf("%s health on %s = %q (%s), but probe %s = %q: probe and health disagree on one address",
				backend, effective, health.Status, health.Detail, capability, caps[capability])
		}
	}
	return caps
}

// The configured address serves only the marked id and the default base only
// the bare id. DSH works on the configured address, so it is kept, and Claude
// is reported as it behaves there rather than as it would on /default.
func TestProbeLocksConfiguredAddressWhenOnlyMarkedIDIsServedThere(t *testing.T) {
	t.Parallel()
	caps := probeOneAddress(t, map[string][]string{
		"/configured": {"vendor-model[1m]"},
		"/default":    {"vendor-model"},
	}, "")
	if caps["anthropic_messages"] != "supported" || caps[ClaudeAnthropicMessagesCapability] == "supported" {
		t.Fatalf("capabilities = %v, want DSH supported and Claude not on /configured", caps)
	}
}

// The mirror case: Claude works on the configured address, so it is kept and
// DSH is not credited with the default base it would never be sent to.
func TestProbeLocksConfiguredAddressWhenOnlyBareIDIsServedThere(t *testing.T) {
	t.Parallel()
	caps := probeOneAddress(t, map[string][]string{
		"/configured": {"vendor-model"},
		"/default":    {"vendor-model[1m]"},
	}, "")
	if caps[ClaudeAnthropicMessagesCapability] != "supported" || caps["anthropic_messages"] == "supported" {
		t.Fatalf("capabilities = %v, want Claude supported and DSH not on /configured", caps)
	}
}

// When neither id works on the first candidates, both move to the next one
// together, and the address that serves either id is the one returned.
func TestProbeFallsBackToOneAddressForBothIDs(t *testing.T) {
	t.Parallel()
	caps := probeOneAddress(t, map[string][]string{
		"/default/anthropic": {"vendor-model"},
	}, "https://gateway.example/default/anthropic")
	if caps[ClaudeAnthropicMessagesCapability] != "supported" || caps["anthropic_messages"] == "supported" {
		t.Fatalf("capabilities = %v, want Claude supported and DSH not on /default/anthropic", caps)
	}
}
