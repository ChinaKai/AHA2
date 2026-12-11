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

// A stored model may still carry Claude Code's "[1m]" marker. The gateway serves
// the bare id, so the health check must send that or report a healthy model as
// missing.
func TestCheckModelHealthStripsClaudeOneMillionMarker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ backend, wireAPI, wireModel string }{
		{"claude", "anthropic_messages", "glm-5.4[1m]"},
		{"claude", "anthropic_messages", " glm-5.4[1M] "},
		{"codex", "responses", "glm-5.4[1m]"},
		{"codex", "chat", "glm-5.4[1m]"},
	} {
		client, seen := recordingModelClient()
		health := CheckModelHealth(context.Background(), client, "https://gateway.example/v1", "",
			"secret-key", "bearer", tc.backend, tc.wireModel, tc.wireAPI, 5*time.Second)
		if health.Status != ModelHealthOK {
			t.Fatalf("%s/%s: status=%q detail=%q", tc.backend, tc.wireAPI, health.Status, health.Detail)
		}
		bodies := seen()
		if len(bodies) == 0 {
			t.Fatalf("%s/%s: no request was sent", tc.backend, tc.wireAPI)
		}
		for path, models := range bodies {
			for _, model := range models {
				if model != "glm-5.4" {
					t.Fatalf("%s/%s: %s sent model %q, want glm-5.4", tc.backend, tc.wireAPI, path, model)
				}
			}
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

// The protocol probe sends the same bare id for every wire protocol.
func TestProbeWireAPIStripsClaudeOneMillionMarker(t *testing.T) {
	t.Parallel()
	for _, wireAPI := range []string{"responses", "chat_completions", "anthropic_messages"} {
		client, seen := recordingModelClient()
		status, _, detail := probeWireAPI(context.Background(), client, "https://gateway.example/v1", "secret-key", "bearer", "glm-5.4[1m]", wireAPI)
		if status != "supported" {
			t.Fatalf("%s: status=%q detail=%q", wireAPI, status, detail)
		}
		for path, models := range seen() {
			for _, model := range models {
				if model != "glm-5.4" {
					t.Fatalf("%s: %s sent model %q, want glm-5.4", wireAPI, path, model)
				}
			}
		}
	}
	// Through the public capability probe as well.
	client, seen := recordingModelClient()
	caps, _, _ := ProbeModelCapabilitiesForProviderContext(context.Background(), "https://gateway.example/v1", "",
		"secret-key", "bearer", "glm-5.4[1M]", 5*time.Second, client)
	if caps["anthropic_messages"] != "supported" {
		t.Fatalf("capabilities = %v", caps)
	}
	for path, models := range seen() {
		for _, model := range models {
			if strings.Contains(strings.ToLower(model), "[1m]") {
				t.Fatalf("%s sent marked model %q", path, model)
			}
		}
	}
}
