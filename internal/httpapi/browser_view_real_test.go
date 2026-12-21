package httpapi

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/browser"
	"github.com/ChinaKai/AHA2/internal/browser/browsertest"
)

// Opt in only. Both browsers use temporary profiles. Test credentials travel
// over anonymous pipes, never command arguments, URLs or test output.
func TestBrowserViewReal(t *testing.T) {
	if os.Getenv("AHA2_BROWSER_VIEW_TEST") != "1" {
		t.Skip("requires local Edge/Chromium and Playwright")
	}
	cmd := exec.Command("node", "../../web/tests/browser_view.real.mjs", t.TempDir())
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}()
	lines := bufio.NewScanner(out)
	if !lines.Scan() {
		t.Fatal("host startup failed")
	}
	var endpoints struct{ Host, Target, Secret string }
	if json.Unmarshal(lines.Bytes(), &endpoints) != nil {
		t.Fatal("invalid host handshake")
	}
	f := newBrowserAPIFixture(t, browsertest.New())
	service := browser.NewService(f.store, browser.NewHTTPHost(endpoints.Host, endpoints.Secret), "local")
	mux := http.NewServeMux()
	mux.Handle("/api/", New(Config{Store: f.store, Auth: auth.NewService(f.store, "setup-test", time.Hour), App: f.app, Browser: service, AgentCapabilities: f.agents}).Handler())
	mux.Handle("/", http.FileServer(http.Dir("../../web/build")))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	f.server = srv
	_, data := f.do(t, "POST", "/api/v1/browser/profiles", map[string]any{"name": "Test", "browser_kind": "edge"})
	profile := data["profile"].(map[string]any)["id"].(string)
	res, data := f.do(t, "POST", "/api/v1/tasks/"+f.task.ID+"/browser-sessions", map[string]any{"profile_id": profile, "shared_window": os.Getenv("AHA2_VIEW_WINDOW") == "1", "capabilities": []string{"open_tab", "navigate", "snapshot", "interact"}})
	if res.StatusCode != 201 {
		t.Fatalf("grant failed %d %v", res.StatusCode, data["error"])
	}
	grant := data["grant"].(map[string]any)["id"].(string)
	res, data = f.do(t, "POST", "/api/v1/browser-grants/"+grant+"/tabs", map[string]any{"url": endpoints.Target})
	if res.StatusCode != 201 {
		t.Fatalf("open failed %d %v", res.StatusCode, data["error"])
	}
	u, _ := url.Parse(srv.URL)
	err = json.NewEncoder(in).Encode(map[string]any{"url": srv.URL, "cookies": f.client.Jar.Cookies(u), "csrf": f.csrf, "task": f.task.ID, "profile": profile, "grant": grant})
	if err != nil {
		t.Fatal(err)
	}
	in.Close()
	for lines.Scan() {
		t.Log(lines.Text())
	}
}
