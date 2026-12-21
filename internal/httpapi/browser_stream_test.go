package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/browser"
	"github.com/ChinaKai/AHA2/internal/browser/browsertest"
	"github.com/coder/websocket"
)

func TestBrowserStreamOwnerBoundary(t *testing.T) {
	f := newBrowserAPIFixture(t, browsertest.New())
	_, data := f.do(t, "POST", "/api/v1/browser/profiles", map[string]any{"name": "Test", "browser_kind": "edge"})
	profile := data["profile"].(map[string]any)["id"]
	_, data = f.do(t, "POST", "/api/v1/tasks/"+f.task.ID+"/browser-grants", map[string]any{"profile_id": profile, "capabilities": []string{"open_tab", "navigate"}})
	grant := data["grant"].(map[string]any)["id"].(string)
	tab := "any"
	path := "/api/v1/browser-grants/" + grant + "/tabs/" + tab + "/stream"
	for _, tc := range []struct {
		origin string
		client *http.Client
		status int
	}{
		{f.server.URL, http.DefaultClient, 401}, {"", f.client, 403}, {"https://other.invalid", f.client, 403}, {f.server.URL, f.client, 403},
	} {
		req, _ := http.NewRequest("GET", f.server.URL+path, nil)
		req.Header.Set("Origin", tc.origin)
		resp, err := tc.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.status {
			t.Fatalf("got %d want %d", resp.StatusCode, tc.status)
		}
	}
}

func TestBrowserStreamBackpressureAndRevocation(t *testing.T) {
	f := newBrowserAPIFixture(t, browsertest.New())
	grant, tab := agentGrantFixture(t, f, []string{"open_tab", "navigate", "snapshot"})
	var calls atomic.Int32
	burst := make(chan struct{})
	done := make(chan struct{})
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) != 1 || !strings.HasSuffix(r.URL.Path, "/tabs/host-tab-agent/view") ||
			r.Header.Get("X-AHA2-Grant") != grant || r.Header.Get("X-AHA2-View") == "" || r.Header.Get("X-AHA2-Session-ID") == "" {
			t.Error("unexpected host request")
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		send := func(n byte) { w.Write([]byte{0, 0, 0, 2, 5, 0, 3, 32, 255, n}); w.(http.Flusher).Flush() }
		send(1)
		select {
		case <-burst:
		case <-r.Context().Done():
			return
		}
		for i := byte(2); i <= 100; i++ {
			send(i)
		}
		close(done)
		<-r.Context().Done()
	}))
	defer host.Close()
	service := browser.NewService(f.store, browser.NewHTTPHost(host.URL, "test"), "local")
	srv := httptest.NewServer(New(Config{Store: f.store, Auth: auth.NewService(f.store, "setup-test", time.Hour), App: f.app, Browser: service, AgentCapabilities: f.agents}).Handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	path := "/api/v1/browser-grants/" + grant + "/tabs/" + tab + "/stream"
	dial := func(csrf string) *websocket.Conn {
		ws, _, err := websocket.Dial(ctx, srv.URL+path, &websocket.DialOptions{HTTPClient: f.client, HTTPHeader: http.Header{"Origin": {srv.URL}}})
		if err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(browserStreamMessage{Type: "start", CSRF: csrf})
		if err = ws.Write(ctx, websocket.MessageText, payload); err != nil {
			t.Fatal(err)
		}
		return ws
	}
	bad := dial("bad")
	defer bad.CloseNow()
	if _, _, err := bad.Read(ctx); err == nil || calls.Load() != 0 {
		t.Fatal("bad csrf opened host")
	}
	ws := dial(f.csrf)
	defer ws.CloseNow()
	read := func(seq, n byte) {
		kind, data, err := ws.Read(ctx)
		if err != nil || kind != websocket.MessageBinary || len(data) != 10 || data[3] != seq || data[9] != n {
			t.Fatalf("unexpected frame %v %v", data, err)
		}
	}
	read(1, 1)
	close(burst)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Let the independent host reader drain the burst while the viewer stalls.
	time.Sleep(100 * time.Millisecond)
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"ack","seq":1}`)); err != nil {
		t.Fatal(err)
	}
	read(2, 100)
	if err := f.store.RevokeBrowserTaskGrant(ctx, grant, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ws.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("revoked idle socket stayed open")
	}
}

func TestBrowserStreamOrigin(t *testing.T) {
	const public = "https://proxy.example:9443"
	for _, tc := range []struct {
		name, target, origin, external string
		allow                          bool
	}{
		{"http", "http://example.test", "http://example.test", "", true},
		{"tls", "https://example.test", "https://example.test", "", true},
		{"same host wrong scheme", "http://example.test", "https://example.test", "", false},
		{"tls downgrade", "https://example.test", "http://example.test", "", false},
		{"port", "https://example.test:8443", "https://example.test", "", false},
		{"default port", "https://example.test:443", "https://EXAMPLE.test", "", true},
		{"path", public, public + "/", "", false},
		{"query", public, public + "?", "", false},
		{"fragment", public, public + "#", "", false},
		{"user", public, "https://a@proxy.example:9443", "", false},
		{"proxy", "http://proxy.example:9443", public, public, true},
		{"wrong public port", "http://proxy.example", "https://proxy.example", public, false},
		{"wrong host", "http://other.example:9443", public, public, false},
		{"proxy downgrade", "http://proxy.example:9443", "http://proxy.example:9443", public, false},
		{"invalid proxy origin", "http://proxy.example:9443", public, public + "/path", false},
		{"forged forwarded origin", "http://proxy.example:9443", public, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := Server{browserExternalOrigin: tc.external}
			req := httptest.NewRequest("GET", tc.target+"/", nil)
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("X-Forwarded-Proto", "https")
			req.Header.Set("X-Forwarded-Host", "proxy.example:9443")
			req.Header.Set("Forwarded", "proto=https;host=proxy.example:9443")
			for _, peer := range []string{"127.0.0.1:3456", "192.0.2.15:3456"} {
				req.RemoteAddr = peer
				if s.browserStreamOrigin(req) != tc.allow {
					t.Fatalf("allowed != %v", tc.allow)
				}
			}
			req.Header.Add("Origin", tc.origin)
			if s.browserStreamOrigin(req) {
				t.Fatal("multiple Origin headers accepted")
			}
		})
	}
}
