package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/outboundproxy"
	"github.com/ChinaKai/AHA2/internal/store"
)

type onboardingHTTPFixture struct {
	db     *store.Store
	server *Server
	client *http.Client
	base   string
	csrf   string
}

func newOnboardingHTTPFixture(t *testing.T) onboardingHTTPFixture {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := currentSchemaStoreTemplate.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	executor := onboardingTestExecutor{codex: filepath.Join(dataDir, "missing-codex"), missing: filepath.Join(dataDir, "missing-cli")}
	service := app.NewService(database, nil, executor)
	api := New(Config{Store: database, App: service, Auth: auth.NewService(database, "setup-test", time.Hour)})
	server := httptest.NewServer(api.Handler())
	t.Cleanup(func() { server.Close(); _ = service.Shutdown(ctx); _ = database.Close() })
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	return onboardingHTTPFixture{db: database, server: api, client: client, base: server.URL + "/api/v1/onboarding", csrf: csrf}
}

func (f onboardingHTTPFixture) saveProxy(t *testing.T, payload map[string]any) (int, map[string]any) {
	t.Helper()
	response := requestJSON(t, f.client, http.MethodPut, f.base+"/proxy", payload, f.csrf)
	var body map[string]any
	decodeResponse(t, response, &body)
	return response.StatusCode, body
}

func (f onboardingHTTPFixture) storedProxy(t *testing.T) domain.ProxySettings {
	t.Helper()
	settings, err := f.db.ProxySettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return settings
}

// The guide only knows a summary, so switching the proxy must keep distinct
// HTTP/HTTPS proxies and stored credentials; only an explicit new address or
// an explicit clear rewrites them.
func TestOnboardingProxySwitchKeepsStoredAddresses(t *testing.T) {
	f := newOnboardingHTTPFixture(t)
	ctx := context.Background()
	stored := domain.ProxySettings{
		Mode: "external", HTTPProxy: "http://127.0.0.1:7890", HTTPSProxy: "http://user:secret-pass@10.0.0.2:8443",
		NoProxy: "localhost,.internal", ManagedRefreshIntervalMins: 1440,
	}
	if _, err := f.db.UpdateProxySettings(ctx, stored); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		status, body := f.saveProxy(t, map[string]any{"enabled": enabled})
		if status != http.StatusOK {
			t.Fatalf("switch enabled=%v: %d %v", enabled, status, body)
		}
		got := f.storedProxy(t)
		if got.HTTPProxy != stored.HTTPProxy || got.HTTPSProxy != stored.HTTPSProxy || got.NoProxy != stored.NoProxy {
			t.Fatalf("switch enabled=%v rewrote the addresses: %+v", enabled, got)
		}
		if want := map[bool]string{false: "off", true: "external"}[enabled]; got.Mode != want {
			t.Fatalf("mode = %q, want %q", got.Mode, want)
		}
		if strings.Contains(strings.ToLower(toJSON(t, body)), "secret-pass") || strings.Contains(toJSON(t, body), "user:") {
			t.Fatalf("the response leaked proxy credentials: %v", body)
		}
	}
	// The generic settings PUT may also re-save the unchanged legacy value.
	response := requestJSON(t, f.client, http.MethodPut, strings.TrimSuffix(f.base, "/onboarding")+"/settings/proxy", stored, f.csrf)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("re-saving unchanged settings = %d", response.StatusCode)
	}
	// New credentials are still refused.
	status, _ := f.saveProxy(t, map[string]any{"enabled": true, "url": "http://other:pw@10.0.0.3:8080"})
	if status != http.StatusBadRequest || f.storedProxy(t).HTTPSProxy != stored.HTTPSProxy {
		t.Fatalf("new credentials: %d %+v", status, f.storedProxy(t))
	}
	// An explicit address replaces both.
	if status, body := f.saveProxy(t, map[string]any{"enabled": true, "url": "http://127.0.0.1:7897"}); status != http.StatusOK {
		t.Fatalf("explicit address: %d %v", status, body)
	}
	if got := f.storedProxy(t); got.HTTPProxy != "http://127.0.0.1:7897" || got.HTTPSProxy != "http://127.0.0.1:7897" || got.NoProxy != stored.NoProxy {
		t.Fatalf("explicit address: %+v", got)
	}
	// An explicit clear needs the proxy off; on, it asks for an address.
	if status, body := f.saveProxy(t, map[string]any{"enabled": true, "url": ""}); status != http.StatusBadRequest || body["error"] != "proxy_address_required" {
		t.Fatalf("clear while on: %d %v", status, body)
	}
	if status, body := f.saveProxy(t, map[string]any{"enabled": false, "url": ""}); status != http.StatusOK {
		t.Fatalf("clear while off: %d %v", status, body)
	}
	if got := f.storedProxy(t); got.Mode != "off" || got.HTTPProxy != "" || got.HTTPSProxy != "" {
		t.Fatalf("explicit clear: %+v", got)
	}
}

// The network check probes the overseas APIs in parallel through the stored
// proxy and reports reachable when any answers.
func TestOnboardingNetworkCheckUsesInjectedProbe(t *testing.T) {
	f := newOnboardingHTTPFixture(t)
	var calls atomic.Int32
	var via sync.Map
	answer := map[string]error{}
	f.server.onboardingNetworkProbe = func(ctx context.Context, client *http.Client, target string) error {
		calls.Add(1)
		if _, ok := ctx.Deadline(); !ok || client == nil {
			t.Error("the probe must run with a deadline and a client")
			return errors.New("no client")
		}
		// Record which proxy this client would use for the target.
		proxy := ""
		if transport, ok := client.Transport.(*http.Transport); ok && transport.Proxy != nil {
			probe, _ := http.NewRequest(http.MethodHead, target, nil)
			if address, err := transport.Proxy(probe); err == nil && address != nil {
				proxy = address.Host
			}
		}
		via.Store(target, proxy)
		return answer[target]
	}
	proxyUsed := func() []string {
		used := []string{}
		for _, target := range onboardingNetworkTargets {
			value, _ := via.Load(target)
			used = append(used, fmt.Sprint(value))
		}
		return used
	}
	check := func() map[string]any {
		t.Helper()
		response := requestJSON(t, f.client, http.MethodPost, f.base+"/network-check", nil, f.csrf)
		var body map[string]any
		decodeResponse(t, response, &body)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("network check: %d %v", response.StatusCode, body)
		}
		return body
	}
	unreachable := errors.New("unreachable")
	answer["https://api.openai.com/"], answer["https://api.anthropic.com/"] = unreachable, unreachable
	if body := check(); body["reachable"] != false || body["proxy_enabled"] != false {
		t.Fatalf("all down: %v", body)
	}
	answer["https://api.anthropic.com/"] = nil
	if body := check(); body["reachable"] != true {
		t.Fatalf("one reachable: %v", body)
	}
	if calls.Load() != 4 {
		t.Fatalf("probe calls = %d", calls.Load())
	}
	if used := proxyUsed(); used[0] != "" || used[1] != "" {
		t.Fatalf("proxy off still routed through %v", used)
	}
	if _, err := f.db.UpdateProxySettings(context.Background(), domain.ProxySettings{Mode: "external", HTTPSProxy: "http://127.0.0.1:7897", ManagedRefreshIntervalMins: 1440}); err != nil {
		t.Fatal(err)
	}
	if body := check(); body["proxy_enabled"] != true {
		t.Fatalf("proxy flag: %v", body)
	}
	if used := proxyUsed(); used[0] != "127.0.0.1:7897" || used[1] != "127.0.0.1:7897" {
		t.Fatalf("the probes must use the proxy in effect, got %v", used)
	}
	response := requestJSON(t, f.client, http.MethodPost, f.base+"/network-check", nil, "")
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("network check without CSRF = %d", response.StatusCode)
	}
}

func toJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// With the proxy off, a stored legacy address with credentials (refused by
// today's validation) must not block the check: it probes directly.
func TestOnboardingNetworkCheckOffIgnoresLegacyProxy(t *testing.T) {
	for _, withController := range []bool{false, true} {
		f := newOnboardingHTTPFixture(t)
		if withController {
			f.server.outboundProxy = outboundproxy.New(f.db, nil)
		}
		if _, err := f.db.UpdateProxySettings(context.Background(), domain.ProxySettings{Mode: "off", HTTPProxy: "http://user:secret-pass@10.0.0.2:8443", HTTPSProxy: "http://user:secret-pass@10.0.0.2:8443", ManagedRefreshIntervalMins: 1440}); err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int32
		f.server.onboardingNetworkProbe = func(_ context.Context, client *http.Client, target string) error {
			calls.Add(1)
			if transport, ok := client.Transport.(*http.Transport); ok && transport.Proxy != nil {
				probe, _ := http.NewRequest(http.MethodHead, target, nil)
				if address, _ := transport.Proxy(probe); address != nil {
					t.Errorf("off probe routed through a proxy (controller=%v)", withController)
				}
			}
			return nil
		}
		response := requestJSON(t, f.client, http.MethodPost, f.base+"/network-check", nil, f.csrf)
		var body map[string]any
		decodeResponse(t, response, &body)
		if response.StatusCode != http.StatusOK || body["reachable"] != true || body["proxy_enabled"] != false || body["error"] != nil {
			t.Fatalf("controller=%v: %d %v", withController, response.StatusCode, body)
		}
		if calls.Load() != int32(len(onboardingNetworkTargets)) {
			t.Fatalf("controller=%v: probe calls = %d", withController, calls.Load())
		}
		if strings.Contains(toJSON(t, body), "secret-pass") {
			t.Fatal("the check echoed the stored credentials")
		}
	}
}
