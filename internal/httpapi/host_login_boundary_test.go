package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

// This checks the existing host route's refusal boundary. The stub has no
// sign-in operation. A managed-only row cannot be made the effective login
// by sending a platform, profile, user or account selector from the browser.
func TestHostLoginServiceBoundary(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	host, err := os.Hostname()
	if err != nil || host == "" {
		t.Fatal("missing test hostname")
	}
	for _, provider := range []string{"codex", "claude"} {
		for _, browser := range []string{"Windows NT 10.0", "Macintosh", "Linux"} {
			t.Run(provider+"/"+browser, func(t *testing.T) {
				s := &Server{hostInteractive: func() bool { return false }}
				calls := 0
				check := func(_ context.Context, id, email, scope string, authorize bool) error {
					calls++
					dir, err := os.UserHomeDir()
					if err != nil || dir != root || authorize || id != "B" || email != "b@example.test" || scope != "team-B" {
						t.Fatal("request redirected")
					}
					return workspace.ErrHostLoginMismatch
				}
				run := func(action string, confirmed bool, extra map[string]string, want int, code string) {
					t.Helper()
					body := map[string]any{"host": host, "email": "b@example.test", "scope": "team-B", "action": action, "confirmed": confirmed}
					for key, value := range extra {
						body[key] = value
					}
					data, _ := json.Marshal(body)
					req := httptest.NewRequest(http.MethodPost, "http://browser.invalid/api/v1/"+provider+"-accounts/B/switch-local", strings.NewReader(string(data)))
					req.Header.Set("User-Agent", "Mozilla/5.0 ("+browser+")")
					req.Header.Set("Content-Type", "application/json")
					req.SetPathValue("id", "B")
					w := httptest.NewRecorder()
					s.hostLogin(w, req, provider, check)
					if w.Code != want || !strings.Contains(w.Body.String(), code) || strings.Contains(w.Body.String(), "@example.test") {
						t.Fatalf("wrong refusal from %s host: %d", runtime.GOOS, w.Code)
					}
				}
				run("verify", false, nil, 409, "host_login_mismatch")
				run("switch", true, nil, 400, "confirmation_invalid")
				run("enroll", true, nil, 400, "confirmation_invalid")
				run("authorize", true, nil, 409, "no_desktop")
				for _, extra := range []map[string]string{{"host": host + "-other"}, {"user": "other-user"}, {"platform": "other-os"}, {"workspace_id": "remote-workspace"}, {"profile": "arbitrary"}} {
					run("verify", false, extra, 400, "confirmation_invalid")
				}
				if calls != 1 {
					t.Fatal("unapproved action reached the driver")
				}
			})
		}
	}
}
