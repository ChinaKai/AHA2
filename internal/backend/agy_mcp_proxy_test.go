package backend

import (
	"context"
	"encoding/json"
	"errors"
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
	const petPath = "/api/v1/pet/mcp"
	var called atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		called.Add(1)
		if req.URL.Path != petPath || req.URL.RawQuery != "" || req.Header.Get("Authorization") != "Bearer "+rawToken ||
			req.Header.Get("X-Test-Auth") != "synthetic-header" || req.Header.Get("Forwarded") != "" ||
			req.Header.Get("X-Forwarded-For") != "" || req.Header.Get("X-Real-IP") != "" || req.Header.Get("Cookie") != "" ||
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
	var exposedBase string
	request := Request{
		Runner:      &workspace.SSHRunner{},
		Environment: map[string]string{"AHA2_AGENT_API_URL": upstream.URL + "/", "AHA2_AGENT_API_TOKEN": rawToken},
		MCPProxyExpose: func(_ context.Context, listener string) (string, io.Closer, error) {
			exposedBase = "http://" + listener
			return exposedBase, io.NopCloser(strings.NewReader("")), nil
		},
		MCPServers: []MCPServer{{
			Name: "aha2-pet", Transport: "http", URL: "http://127.0.0.1:1" + petPath,
			URLFromEnv: "AHA2_AGENT_API_URL", URLPath: petPath,
			BearerTokenEnv: "AHA2_AGENT_API_TOKEN",
			Headers:        map[string]string{"X-Test-Auth": "synthetic-header", "Authorization": "stale"},
		}},
	}
	registrations, proxy, err := agyMCPRegistrations(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.close()
	registration := registrations[0].(*agyHTTPMCP)
	address, err := url.Parse(registration.URL)
	if err != nil || registration.Name != "aha2-pet" || exposedBase == "" ||
		!strings.HasPrefix(registration.URL, exposedBase+"/mcp/") || len(registration.Headers) != 0 ||
		address.Path == petPath || address.RawQuery != "" {
		t.Fatal("ACP did not receive a credential-free pet MCP registration at the exposed address")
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
		req.Header.Set("X-Real-IP", "192.0.2.1")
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
		{http.MethodPost, petPath, "", "", http.StatusNotFound},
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
		_, proxy, err := agyMCPRegistrations(context.Background(), Request{MCPServers: []MCPServer{test.server}, Runner: test.runner})
		if proxy != nil || err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("expected fail-closed error containing %q, got %v", test.want, err)
		}
	}
}

func TestAgyMCPProxyClosesDuringACPCancel(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	proxyURL := make(chan string, 1)
	promptStarted := make(chan struct{})
	cancelStarted := make(chan struct{})
	finishCancel := make(chan struct{}, 1)
	releaseCancel := func() {
		select {
		case finishCancel <- struct{}{}:
		default:
		}
	}
	runner := &agyTestRunner{run: func(processCtx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
		var promptID json.RawMessage
		for line := range command.Input {
			var request agyWireMessage
			if err := json.Unmarshal([]byte(line), &request); err != nil {
				return workspace.Result{}, err
			}
			switch request.Method {
			case "initialize":
				agyTestEncode(t, onLine, agyRPCMessage{ID: request.ID, Result: map[string]int{"protocolVersion": 1}})
			case "session/new":
				var params struct {
					MCPServers []agyHTTPMCP `json:"mcpServers"`
				}
				if json.Unmarshal(request.Params, &params) != nil || len(params.MCPServers) != 1 {
					return workspace.Result{}, errors.New("missing ACP proxy registration")
				}
				proxyURL <- params.MCPServers[0].URL
				agyTestEncode(t, onLine, agyRPCMessage{ID: request.ID, Result: map[string]any{
					"sessionId": "fixture",
					"modes":     map[string]any{"availableModes": []map[string]string{{"id": "plan"}}},
				}})
			case "session/set_mode":
				agyTestEncode(t, onLine, agyRPCMessage{ID: request.ID, Result: map[string]any{}})
			case "session/prompt":
				promptID = request.ID
				close(promptStarted)
			case "session/cancel":
				close(cancelStarted)
				select {
				case <-finishCancel:
				case <-processCtx.Done():
					return workspace.Result{}, processCtx.Err()
				}
				agyTestEncode(t, onLine, agyRPCMessage{ID: promptID, Result: map[string]string{"stopReason": "cancelled"}})
			default:
				t.Errorf("unexpected ACP method %s", request.Method)
				return workspace.Result{}, errors.New("unexpected ACP method")
			}
		}
		return workspace.Result{}, nil
	}}
	finished := make(chan struct{})
	var executeErr error
	go func() {
		defer close(finished)
		_, executeErr = (Agy{}).Execute(ctx, Request{
			Runner: runner, WorkDir: "/task", Filesystem: "read-only",
			MCPServers: []MCPServer{{Name: "fixture", Transport: "http", URL: upstream.URL}},
		}, nil)
	}()
	defer func() {
		cancel()
		releaseCancel()
		<-finished
	}()

	select {
	case <-promptStarted:
	case <-finished:
		t.Fatalf("ACP stopped before prompting: %v", executeErr)
	case <-ctx.Done():
		t.Fatal("ACP did not start prompting")
	}
	address, err := url.Parse(<-proxyURL)
	if err != nil {
		t.Fatal("invalid ACP proxy URL")
	}
	client := &http.Client{Timeout: time.Second}
	response, err := client.Get(address.String())
	if err != nil {
		t.Fatal("proxy could not be reached before cancelling")
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("proxy returned %d before cancelling", response.StatusCode)
	}

	cancel()
	timer := time.NewTimer(agyShutdownGrace / 2)
	defer timer.Stop()
	select {
	case <-cancelStarted:
	case <-finished:
		t.Fatalf("ACP exited before session/cancel: %v", executeErr)
	case <-timer.C:
		t.Fatal("ACP did not reach the cancellation grace window")
	}

	// The fake still owes session/prompt a response. Execute cannot reach
	// its deferred proxy cleanup while we hold that response.
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		conn, err := net.DialTimeout("tcp", address.Host, 50*time.Millisecond)
		if err == nil {
			_ = conn.Close()
		} else if netErr, ok := err.(net.Error); !ok || !netErr.Timeout() {
			break
		}
		select {
		case <-finished:
			t.Fatal("ACP exited before the listener closure could be verified")
		case <-timer.C:
			t.Fatal("the MCP proxy accepted connections during ACP cancellation")
		case <-ticker.C:
		}
	}
	select {
	case <-finished:
		t.Fatal("listener closure was observed after Execute returned")
	default:
	}
	releaseCancel()
	<-finished
	if !errors.Is(executeErr, context.Canceled) {
		t.Fatalf("Execute did not report cancellation: %v", executeErr)
	}
}
