package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/selfupdate"
	"github.com/ChinaKai/AHA2/internal/store"
)

type updateFixture struct {
	busy    bool
	force   bool
	applied bool
}

func (f *updateFixture) Snapshot(context.Context) (selfupdate.View, error) {
	return selfupdate.View{CurrentVersion: "0.5.99", LatestVersion: "v0.5.100", ActiveTaskCount: 4}, nil
}

func (f *updateFixture) Check(ctx context.Context, force bool) (selfupdate.View, error) {
	f.force = force
	return f.Snapshot(ctx)
}

func (f *updateFixture) ReleaseChanges(context.Context) (selfupdate.Changes, error) {
	return selfupdate.Changes{From: "v0.5.99", To: "v0.5.100", Releases: []selfupdate.ReleaseNote{{Version: "v0.5.100", Body: "Fixed restart"}}, Complete: true}, nil
}

func (f *updateFixture) Apply(_ context.Context, target string, confirm bool) (selfupdate.View, error) {
	if f.busy {
		return selfupdate.View{}, selfupdate.ErrBusy
	}
	if !confirm {
		return selfupdate.View{}, &selfupdate.ActiveTasksError{Count: 4}
	}
	if target != "v0.5.100" {
		return selfupdate.View{}, selfupdate.ErrTarget
	}
	f.applied, f.busy = true, true
	return selfupdate.View{Status: selfupdate.Status{State: selfupdate.Downloading, TargetVersion: target}}, nil
}

func TestSystemUpdateOwnerAuthentication(t *testing.T) {
	database, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "aha.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	capabilities := agentapi.NewCapabilities()
	token, err := capabilities.Issue("task", "main", "turn", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	update := &updateFixture{}
	server := httptest.NewServer(New(Config{
		Store: database, Auth: auth.NewService(database, "setup-test", time.Hour),
		AgentCapabilities: capabilities, SystemUpdater: update,
	}).Handler())
	defer server.Close()

	for _, route := range []struct{ method, path string }{
		{"GET", "/api/v1/system/update"}, {"GET", "/api/v1/system/update/changes"}, {"GET", "/api/v1/health"},
		{"POST", "/api/v1/system/update/check"}, {"POST", "/api/v1/system/update/apply"},
	} {
		request, err := http.NewRequestWithContext(t.Context(), route.method, server.URL+route.path, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s accepted an Agent token: %d", route.method, route.path, resp.StatusCode)
		}
	}

	client := newCookieClient(t)
	csrf := registerOwner(t, client, server.URL)
	do := func(method, path string, body any, token string, status int) map[string]any {
		t.Helper()
		resp := requestJSON(t, client, method, server.URL+path, body, token)
		var got map[string]any
		decodeResponse(t, resp, &got)
		if resp.StatusCode != status {
			t.Fatalf("%s %s: %d, want %d (%v)", method, path, resp.StatusCode, status, got)
		}
		return got
	}

	const base = "/api/v1/system/update"
	view := do("GET", base, nil, "", http.StatusOK)
	if view["active_task_count"] != float64(4) || view["current_version"] != "0.5.99" {
		t.Fatal(view)
	}
	changes := do("GET", base+"/changes", nil, "", http.StatusOK)
	if len(changes["releases"].([]any)) != 1 || changes["target_version"] != "v0.5.100" {
		t.Fatal(changes)
	}
	do("GET", "/api/v1/health", nil, "", http.StatusOK)
	do("POST", base+"/check", map[string]bool{"force": true}, "", http.StatusForbidden)
	do("POST", base+"/check", map[string]bool{"force": true}, csrf, http.StatusOK)
	if !update.force {
		t.Fatal("force flag did not reach service")
	}
	payload := map[string]any{"target_version": "v0.5.100", "confirm_interrupt_active_tasks": false}
	conflict := do("POST", base+"/apply", payload, csrf, http.StatusConflict)
	if conflict["active_task_count"] != float64(4) || conflict["error"] != "system_update_active_tasks" || update.applied {
		t.Fatal(conflict)
	}
	payload["confirm_interrupt_active_tasks"] = true
	payload["download_url"] = "https://untrusted.example/installer"
	do("POST", base+"/apply", payload, csrf, http.StatusBadRequest)
	delete(payload, "download_url")
	accepted := do("POST", base+"/apply", payload, csrf, http.StatusAccepted)
	if accepted["status"].(map[string]any)["state"] != selfupdate.Downloading {
		t.Fatal(accepted)
	}
	busy := do("POST", base+"/apply", payload, csrf, http.StatusConflict)
	if busy["error"] != "system_update_busy" {
		t.Fatal(busy)
	}
}
