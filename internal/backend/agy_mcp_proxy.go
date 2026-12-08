package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

// MCPProxyExpose carries a control-plane loopback listener to the workspace.
// The returned URL and connection are used only during the current Turn.
type MCPProxyExpose func(context.Context, string) (string, io.Closer, error)

const agyMCPReadyTimeout = 3 * time.Second

type agyMCPProxy struct {
	routes    map[string]http.Handler
	builtin   []*agyMCPReadiness
	transport *http.Transport
	server    *http.Server
	done      chan struct{}
	remote    io.Closer
	stop      func() bool
	closeOnce sync.Once
}

func newAgyMCPProxy() *agyMCPProxy {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// The upstream is fixed by registration. Do not let a process proxy
	// configuration copy its Authorization header to a separate HTTP proxy.
	transport.Proxy = nil
	return &agyMCPProxy{routes: make(map[string]http.Handler), transport: transport}
}

func (proxy *agyMCPProxy) register(server MCPServer, environment map[string]string) (string, error) {
	endpoint := server.URL
	if base := environment[server.URLFromEnv]; server.URLFromEnv != "" && base != "" {
		endpoint = strings.TrimRight(base, "/") + server.URLPath
	}
	target, err := url.Parse(endpoint)
	if err != nil || target.Hostname() == "" || target.User != nil || target.Fragment != "" ||
		(target.Scheme != "http" && target.Scheme != "https") || target.RawQuery != "" {
		return "", fmt.Errorf("agy ACP: invalid MCP HTTP endpoint for %s", server.Name)
	}
	headers := make(http.Header)
	for name, value := range server.Headers {
		if isAgyMCPConnectionHeader(name) {
			return "", fmt.Errorf("agy ACP: MCP endpoint %s configures a reserved transport header", server.Name)
		}
		headers.Set(name, value)
	}
	if server.BearerTokenEnv != "" {
		token := strings.TrimSpace(environment[server.BearerTokenEnv])
		if token == "" {
			return "", fmt.Errorf("agy ACP: MCP bearer is missing for %s", server.Name)
		}
		headers.Set("Authorization", "Bearer "+token)
	}
	if len(headers) != 0 && target.Scheme == "http" && !isAgyLoopback(target.Hostname()) {
		return "", fmt.Errorf("agy ACP: MCP credentials require an HTTPS or loopback upstream for %s", server.Name)
	}
	path := "/mcp/" + rand.Text()
	route := &httputil.ReverseProxy{
		Transport: proxy.transport,
		ErrorLog:  log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "MCP upstream unavailable", http.StatusBadGateway)
		},
		Rewrite: func(request *httputil.ProxyRequest) {
			address := *target
			request.Out.URL, request.Out.Host = &address, ""
			// Carry only the MCP transport headers, then apply this route's
			// configured headers. The client cannot override them or select
			// a different upstream path.
			out := make(http.Header)
			for _, name := range []string{"Accept", "Content-Type", "Mcp-Session-Id", "Mcp-Protocol-Version", "Last-Event-ID"} {
				for _, value := range request.Out.Header.Values(name) {
					out.Add(name, value)
				}
			}
			for name, values := range headers {
				out[name] = values
			}
			request.Out.Header = out
		},
		ModifyResponse: func(response *http.Response) error {
			if response.StatusCode >= 300 && response.StatusCode < 400 {
				return errors.New("MCP upstream redirects are disabled")
			}
			for _, name := range []string{"Set-Cookie", "Authorization", "WWW-Authenticate", "Proxy-Authenticate"} {
				response.Header.Del(name)
			}
			if observation, _ := response.Request.Context().Value(agyMCPObservationKey{}).(*agyMCPRequestBody); observation != nil {
				observation.responseOK = response.StatusCode == http.StatusOK
			}
			return nil
		},
	}
	proxy.routes[path] = route
	if server.Builtin {
		ready := &agyMCPReadiness{name: server.Name, done: make(chan struct{})}
		proxy.builtin = append(proxy.builtin, ready)
		proxy.routes[path] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ready.forward(route, w, r)
		})
	}
	return path, nil
}

type agyMCPReadiness struct {
	name    string
	started atomic.Bool
	done    chan struct{}
	once    sync.Once
}

type agyMCPObservationKey struct{}

type agyMCPRequestBody struct {
	io.ReadCloser
	readiness  *agyMCPReadiness
	prefix     []byte
	classified bool
	toolsList  atomic.Bool
	responseOK bool // only read and written by the proxy handler goroutine
}

func (body *agyMCPRequestBody) Read(p []byte) (int, error) {
	n, err := body.ReadCloser.Read(p)
	if !body.classified && n != 0 {
		// Inspect only small discovery envelopes, as the transport reads them.
		// Large tool calls and streamed bodies still pass through unchanged.
		const limit = 4096
		body.prefix = append(body.prefix, p[:min(n, limit-len(body.prefix))]...)
		var rpc struct {
			Version string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
		}
		if json.Unmarshal(body.prefix, &rpc) == nil {
			if rpc.Version == "2.0" && rpc.Method == "tools/list" && len(rpc.ID) != 0 && string(rpc.ID) != "null" {
				body.readiness.started.Store(true)
				body.toolsList.Store(true)
			}
			body.classified = true
		}
		if body.classified || len(body.prefix) == limit {
			body.prefix = nil
			body.classified = true
		}
	}
	return n, err
}

func (ready *agyMCPReadiness) forward(route http.Handler, w http.ResponseWriter, r *http.Request) {
	select {
	case <-ready.done:
		route.ServeHTTP(w, r)
		return
	default:
	}
	if r.Method != http.MethodPost || r.Body == nil {
		route.ServeHTTP(w, r)
		return
	}
	body := &agyMCPRequestBody{ReadCloser: r.Body, readiness: ready}
	r = r.WithContext(context.WithValue(r.Context(), agyMCPObservationKey{}, body))
	r.Body = body
	route.ServeHTTP(w, r)
	// ServeHTTP has forwarded the response body. Flush small JSON responses
	// before unblocking ACP, while leaving regular streaming to ReverseProxy.
	if body.responseOK && body.toolsList.Load() && http.NewResponseController(w).Flush() == nil {
		ready.once.Do(func() { close(ready.done) })
	}
}

func (proxy *agyMCPProxy) waitForTools(ctx context.Context, timeout time.Duration) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if proxy == nil || len(proxy.builtin) == 0 {
		return nil
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for _, ready := range proxy.builtin {
		select {
		case <-ready.done:
			continue
		default:
		}
		select {
		case <-ready.done:
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-deadline.C:
			if err := context.Cause(ctx); err != nil {
				return err
			}
			var pending []string
			for _, route := range proxy.builtin {
				select {
				case <-route.done:
				default:
					state := "not started"
					if route.started.Load() {
						state = "started, no successful response completed"
					}
					pending = append(pending, route.name+" ("+state+")")
				}
			}
			if len(pending) != 0 {
				slices.Sort(pending)
				log.Printf("agy ACP: MCP tools/list readiness timed out after %s; starting prompt with pending built-ins: %s", timeout, strings.Join(pending, ", "))
			}
			return nil
		}
	}
	return context.Cause(ctx)
}

func isAgyMCPConnectionHeader(name string) bool {
	name = http.CanonicalHeaderKey(name)
	switch name {
	case "Connection", "Content-Length", "Forwarded", "Host", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade":
		return true
	}
	return strings.HasPrefix(name, "X-Forwarded-") || strings.HasPrefix(name, "Proxy-")
}

func isAgyLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	return net.ParseIP(host).IsLoopback()
}

func (proxy *agyMCPProxy) start(ctx context.Context, request Request) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", context.Cause(ctx)
	}
	if request.MCPProxyExpose == nil {
		switch request.Runner.(type) {
		case *workspace.SSHRunner, workspace.WSLRunner:
			return "", errors.New("agy ACP: this workspace needs a loopback MCP tunnel")
		}
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", errors.New("agy ACP: could not open the loopback MCP listener")
	}
	base := "http://" + listener.Addr().String()
	if request.MCPProxyExpose != nil {
		base, proxy.remote, err = request.MCPProxyExpose(ctx, listener.Addr().String())
		if err != nil || proxy.remote == nil || ctx.Err() != nil {
			_ = listener.Close()
			if ctx.Err() != nil {
				return "", context.Cause(ctx)
			}
			return "", errors.New("agy ACP: could not open the workspace loopback MCP tunnel")
		}
	}
	address, err := url.Parse(base)
	if err != nil || address.Scheme != "http" || address.Hostname() != "127.0.0.1" ||
		address.Port() == "" || address.User != nil || address.Path != "" ||
		address.RawQuery != "" || address.Fragment != "" {
		_ = listener.Close()
		return "", errors.New("agy ACP: the MCP tunnel did not return an IPv4 loopback URL")
	}
	proxy.server = &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Reject browser origins, guessed paths and authority changes.
			// A workspace SSH tunnel preserves the original loopback Host.
			route := proxy.routes[r.URL.EscapedPath()]
			if r.Host != address.Host || r.Header.Get("Origin") != "" ||
				r.URL.IsAbs() || r.URL.RawQuery != "" || r.URL.ForceQuery || route == nil {
				http.NotFound(w, r)
				return
			}
			switch r.Method {
			case http.MethodPost, http.MethodGet, http.MethodDelete:
				route.ServeHTTP(w, r)
			default:
				w.WriteHeader(http.StatusMethodNotAllowed)
			}
		}),
	}
	proxy.done = make(chan struct{})
	go func() {
		defer close(proxy.done)
		_ = proxy.server.Serve(listener)
	}()
	// Close the listener and cancel upstream requests as soon as the Turn is
	// interrupted, even while ACP is still settling session/cancel.
	proxy.stop = context.AfterFunc(ctx, proxy.destroy)
	return base, nil
}

func (proxy *agyMCPProxy) close() {
	if proxy == nil {
		return
	}
	if proxy.stop != nil {
		proxy.stop()
	}
	proxy.destroy()
}

func (proxy *agyMCPProxy) destroy() {
	proxy.closeOnce.Do(func() {
		if proxy.server != nil {
			_ = proxy.server.Close()
			<-proxy.done
		}
		if proxy.remote != nil {
			_ = proxy.remote.Close()
		}
		proxy.transport.CloseIdleConnections()
	})
}
