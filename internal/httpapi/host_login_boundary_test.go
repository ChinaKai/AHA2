package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

// TestHostLoginServiceBoundary verifies that switching the host default CLI
// login strictly binds to the running AHA server process's host, OS and user,
// ignoring browser User-Agent and rejecting forged, unconfirmed, or redirected
// confirmation payloads without mutating the host.
func TestHostLoginServiceBoundary(t *testing.T) {
	f := hostSwitchTestFixture(t)
	info := workspace.CurrentHostRuntimeInfo()
	if info.Host == "" || info.OS == "" || info.User == "" {
		t.Fatalf("incomplete host runtime info: %+v", info)
	}
	for _, provider := range []string{"codex", "claude"} {
		for _, browser := range []string{"Windows NT 10.0", "Macintosh", "Linux"} {
			t.Run(provider+"/"+browser, func(t *testing.T) {
				run := func(body map[string]any, want int, code string) {
					t.Helper()
					data, _ := json.Marshal(body)
					id := provider + "-b"
					req := httptest.NewRequest(http.MethodPost, "http://browser.invalid/api/v1/"+provider+"-accounts/"+id+"/switch-local", strings.NewReader(string(data)))
					req.Header.Set("User-Agent", "Mozilla/5.0 ("+browser+")")
					req.Header.Set("Content-Type", "application/json")
					req.SetPathValue("id", id)
					w := httptest.NewRecorder()
					if provider == "codex" {
						f.server.switchLocalCodexAccount(w, req)
					} else {
						f.server.switchLocalClaudeAccount(w, req)
					}
					if w.Code != want || !strings.Contains(w.Body.String(), code) || strings.Contains(w.Body.String(), "@example.test") {
						t.Fatalf("wrong refusal from %s host: %d %s", runtime.GOOS, w.Code, w.Body.String())
					}
				}

				base := func() map[string]any {
					return map[string]any{
						"host":         info.Host,
						"host_os":      info.OS,
						"host_user":    info.User,
						"email":        "b@example.test",
						"scope":        "team-b",
						"local_state":  "none",
						"switch_token": "forged.token",
						"confirmed":    true,
					}
				}
				// Forged token rejected.
				run(base(), 400, "local_switch_confirmation_invalid")
				// Unconfirmed rejected.
				unconfirmed := base()
				unconfirmed["confirmed"] = false
				run(unconfirmed, 400, "local_switch_confirmation_invalid")
				// Host / OS / User spoofing or extra redirect fields rejected.
				for _, override := range []map[string]any{
					{"host": info.Host + "-other"},
					{"host_os": "other-os"},
					{"host_user": info.User + "-other"},
					{"platform": "other-os"},
					{"workspace_id": "remote-workspace"},
					{"profile": "arbitrary"},
				} {
					body := base()
					for k, v := range override {
						body[k] = v
					}
					run(body, 400, "local_switch_confirmation_invalid")
				}
			})
		}
	}
}
