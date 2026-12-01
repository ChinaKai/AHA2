package backend

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

func TestAgyMCPProxyScopesHTTPAndInjectsCredentials(t *testing.T) {
	const rawToken = "synthetic-authorization"
	var called atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		called.Add(1)
		if req.URL.Path != "/registered" || req.URL.RawQuery != "" || req.Header.Get("Authorization") != "Bearer "+rawToken ||
			req.Header.Get("X-Test-Auth") != "synthetic-header" || req.Header.Get("Forwarded") != "" ||
			req.Header.Get("X-Forwarded-For") != "" || req.Header.Get("Cookie") != "" ||
			req.Header.Get("Mcp-Session-Id") != "test-session" {
			t.Error("proxy did not preserve the registered target, credentials and MCP headers")
		}
		if req.Method == http.MethodDelete {
			http.Redirect(w, req, "/redirect", http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Mcp-Session-Id", "new-session")
		w.Header().Set("Set-Cookie", "synthetic=cookie")
		_, _ = io.WriteString(w, "data: test\n\n")
	}))
	defer upstream.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := Request{
		Environment: map[string]string{"AHA2_AGENT_API_URL": upstream.URL, "AHA2_AGENT_API_TOKEN": rawToken},
		MCPServers: []MCPServer{{
			Name: "core", Transport: "http", URLFromEnv: "AHA2_AGENT_API_URL", URLPath: "/registered",
			BearerTokenEnv: "AHA2_AGENT_API_TOKEN",
			Headers:        map[string]string{"X-Test-Auth": "synthetic-header", "Authorization": "stale"},
		}},
	}
	registrations, _, proxy, err := agyMCPRegistrations(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.close()
	registration := registrations[0].(*agyHTTPMCP)
	address, err := url.Parse(registration.URL)
	if err != nil || address.Hostname() != "127.0.0.1" || len(registration.Headers) != 0 ||
		address.Path == "/registered" || address.RawQuery != "" {
		t.Fatal("ACP did not receive a credential-free loopback registration")
	}
	processEnvironment := agyProcessEnvironment(request, true)
	if processEnvironment["AHA2_AGENT_API_TOKEN"] != "" || processEnvironment["AHA2_AGENT_API_URL"] != "" {
		t.Fatal("AHA Agent API capability or upstream was passed to the CLI")
	}
	client := &http.Client{Timeout: 2 * time.Second}
	do := func(method, path, host, origin string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+address.Host+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if host != "" {
			req.Host = host
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		req.Header.Set("Authorization", "Bearer unwanted")
		req.Header.Set("Cookie", "unwanted=cookie")
		req.Header.Set("Forwarded", "for=192.0.2.1")
		req.Header.Set("X-Forwarded-For", "192.0.2.1")
		req.Header.Set("Mcp-Session-Id", "test-session")
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	for _, tt := range []struct {
		method, path, host, origin string
		want                       int
	}{
		{http.MethodPost, "/registered", "", "", http.StatusNotFound},
		{http.MethodPost, address.Path + "?extra=1", "", "", http.StatusNotFound},
		{http.MethodPost, address.Path + "/suffix", "", "", http.StatusNotFound},
		{http.MethodPost, address.Path, "unknown.example", "", http.StatusNotFound},
		{http.MethodGet, address.Path, "", "https://unknown.example", http.StatusNotFound},
		{http.MethodPut, address.Path, "", "", http.StatusMethodNotAllowed},
		{http.MethodDelete, address.Path, "", "", http.StatusBadGateway},
		{http.MethodPost, address.Path, "", "", http.StatusOK},
		{http.MethodGet, address.Path, "", "", http.StatusOK},
	} {
		response := do(tt.method, tt.path, tt.host, tt.origin)
		if response.StatusCode != tt.want {
			t.Errorf("%s returned %d, want %d", tt.method, response.StatusCode, tt.want)
		}
		if tt.want == http.StatusOK {
			data, err := io.ReadAll(response.Body)
			if err != nil || string(data) != "data: test\n\n" ||
				response.Header.Get("Mcp-Session-Id") != "new-session" || response.Header.Get("Set-Cookie") != "" {
				t.Error("proxy did not preserve the MCP response and strip cookies")
			}
		}
		response.Body.Close()
	}
	if called.Load() != 3 {
		t.Fatalf("upstream received %d requests, want 3", called.Load())
	}

	cancel()
	proxy.close()
	if conn, err := net.DialTimeout("tcp", address.Host, time.Second); err == nil {
		conn.Close()
		t.Fatal("proxy listener survived Turn cancellation")
	}
}

func TestAgyMCPProxyFailsClosedWithoutSecureRoute(t *testing.T) {
	for _, test := range []struct {
		server MCPServer
		runner workspace.Runner
		want   string
	}{
		{MCPServer{Name: "core", Transport: "http", URL: "http://127.0.0.1/mcp", BearerTokenEnv: "SYNTHETIC"}, nil, "MCP bearer is missing"},
		{MCPServer{Name: "core", Transport: "http", URL: "http://example.invalid/mcp", Headers: map[string]string{"X-Auth": "synthetic"}}, nil, "HTTPS or loopback upstream"},
		{MCPServer{Name: "core", Transport: "http", URL: "http://127.0.0.1/mcp", Headers: map[string]string{"Forwarded": "synthetic"}}, nil, "reserved transport header"},
		{MCPServer{Name: "core", Transport: "http", URL: "http://127.0.0.1/mcp"}, &workspace.SSHRunner{}, "loopback MCP tunnel"},
	} {
		_, _, proxy, err := agyMCPRegistrations(context.Background(), Request{MCPServers: []MCPServer{test.server}, Runner: test.runner})
		if proxy != nil || err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("expected fail-closed error containing %q, got %v", test.want, err)
		}
	}
}
