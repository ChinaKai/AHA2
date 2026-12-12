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

// Responses and Chat Completions probe the id exactly as given.
func TestProbeWireAPIKeepsMarkerForOpenAIProtocols(t *testing.T) {
	t.Parallel()
	for _, wireAPI := range []string{"responses", "chat_completions"} {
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

// An upstream that really serves an id ending in "[1m]" (a DSH gateway, say)
// is probed with that id and found supported, without a stripped retry. The
// DSH health check sends the same id and agrees.
func TestProbeWireAPIProbesRealMarkedIDAsGiven(t *testing.T) {
	t.Parallel()
	client, sent := selectiveModelClient(http.StatusNotFound, "vendor-real-id[1m]")
	status, _, detail := probeWireAPI(context.Background(), client, "https://gateway.example", "secret-key", "x-api-key", "vendor-real-id[1m]", "anthropic_messages")
	if status != "supported" {
		t.Fatalf("status=%q detail=%q, want supported", status, detail)
	}
	for _, model := range sent() {
		if model != "vendor-real-id[1m]" {
			t.Fatalf("sent %v, want only the id as given", sent())
		}
	}
	client, _ = selectiveModelClient(http.StatusNotFound, "vendor-real-id[1m]")
	health := CheckModelHealth(context.Background(), client, "https://gateway.example", "",
		"secret-key", "x-api-key", "dsh", "vendor-real-id[1m]", "anthropic_messages", 5*time.Second)
	if health.Status != ModelHealthOK {
		t.Fatalf("dsh health status=%q detail=%q, want ok like the probe", health.Status, health.Detail)
	}
}

// An older stored Claude model whose name carries a hand-typed marker is not
// served under that name. When the gateway refuses it (400 or 404), the probe
// retries the bare id once and finds it supported, as the Claude health check,
// which always sends the bare id, does.
func TestProbeWireAPIFallsBackToBareIDForHandTypedMarker(t *testing.T) {
	t.Parallel()
	for _, missing := range []int{http.StatusBadRequest, http.StatusNotFound} {
		client, sent := selectiveModelClient(missing, "glm-5.4")
		status, _, detail := probeWireAPI(context.Background(), client, "https://gateway.example", "secret-key", "x-api-key", "glm-5.4[1m] [1M]", "anthropic_messages")
		if status != "supported" {
			t.Fatalf("missing=%d: status=%q detail=%q, want supported via the bare id", missing, status, detail)
		}
		models := sent()
		if models[0] != "glm-5.4[1m] [1M]" || models[len(models)-1] != "glm-5.4" {
			t.Fatalf("missing=%d: sent %v, want the id as given first and the bare id last", missing, models)
		}
		client, _ = selectiveModelClient(missing, "glm-5.4")
		health := CheckModelHealth(context.Background(), client, "https://gateway.example", "",
			"secret-key", "x-api-key", "claude", "glm-5.4[1m] [1M]", "anthropic_messages", 5*time.Second)
		if health.Status != ModelHealthOK {
			t.Fatalf("missing=%d: claude health status=%q detail=%q, want ok like the probe", missing, health.Status, health.Detail)
		}
	}
}

// A refusal that is not about the id (auth, rate limit) is final: retrying the
// bare id would only add a request.
func TestProbeWireAPIDoesNotRetryOnAuthFailure(t *testing.T) {
	t.Parallel()
	client, sent := selectiveModelClient(http.StatusUnauthorized)
	status, _, _ := probeWireAPI(context.Background(), client, "https://gateway.example", "secret-key", "x-api-key", "glm-5.4[1m]", "anthropic_messages")
	if status != "unauthorized" {
		t.Fatalf("status=%q, want unauthorized", status)
	}
	for _, model := range sent() {
		if model != "glm-5.4[1m]" {
			t.Fatalf("sent %v, want no bare-id retry", sent())
		}
	}
}

// On the Claude protocol a marker-only id is rejected before any request.
func TestProbeWireAPIRejectsMarkerOnlyClaudeModel(t *testing.T) {
	t.Parallel()
	client, seen := recordingModelClient()
	status, _, detail := probeWireAPI(context.Background(), client, "https://gateway.example/v1", "secret-key", "bearer", "[1M]", "anthropic_messages")
	if status != "rejected" || !strings.Contains(detail, "[1m]") {
		t.Fatalf("status=%q detail=%q, want a rejection naming the marker", status, detail)
	}
	if sent := seen(); len(sent) != 0 {
		t.Fatalf("requests were sent: %v", sent)
	}
	// Through the public capability probe, the other protocols still run.
	client, seen = recordingModelClient()
	caps, _, errs := ProbeModelCapabilitiesForProviderContext(context.Background(), "https://gateway.example/v1", "",
		"secret-key", "bearer", "[1M]", 5*time.Second, client)
	if caps["anthropic_messages"] != "rejected" || !strings.Contains(errs["anthropic_messages"], "[1m]") {
		t.Fatalf("capabilities = %v errors = %v", caps, errs)
	}
	for path, models := range seen() {
		for _, model := range models {
			if model == "" {
				t.Fatalf("%s sent an empty model", path)
			}
		}
	}
}
