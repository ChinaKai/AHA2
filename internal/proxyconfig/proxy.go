package proxyconfig

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func Normalize(input domain.ProxySettings) (domain.ProxySettings, error) {
	return NormalizeUpdate(input, domain.ProxySettings{})
}

// NormalizeUpdate is Normalize for a save over current: an HTTP or HTTPS
// proxy URL left exactly as stored is kept verbatim even if it carries
// credentials saved before they were refused, so turning the proxy off and on
// again neither fails nor drops them. Every new value is fully validated.
func NormalizeUpdate(input, current domain.ProxySettings) (domain.ProxySettings, error) {
	input.Mode = strings.TrimSpace(input.Mode)
	if input.Mode == "" {
		// The historical default was "external" with a local 127.0.0.1:7897
		// preset. An omitted mode now means the owner never asked for a proxy,
		// so the safe default is a direct connection.
		input.Mode = "off"
	}
	if input.Mode != "off" && input.Mode != "external" && input.Mode != "managed_hysteria2" {
		return domain.ProxySettings{}, fmt.Errorf("unsupported proxy mode")
	}
	if input.ManagedRefreshIntervalMins == 0 {
		input.ManagedRefreshIntervalMins = 1440
	}
	if input.ManagedRefreshIntervalMins < 15 || input.ManagedRefreshIntervalMins > 10080 {
		return domain.ProxySettings{}, fmt.Errorf("managed refresh interval must be between 15 and 10080 minutes")
	}
	input.HTTPProxy = strings.TrimSpace(input.HTTPProxy)
	input.HTTPSProxy = strings.TrimSpace(input.HTTPSProxy)
	input.NoProxy = strings.TrimSpace(input.NoProxy)
	stored := map[string]string{"HTTP_PROXY": strings.TrimSpace(current.HTTPProxy), "HTTPS_PROXY": strings.TrimSpace(current.HTTPSProxy)}
	for name, value := range map[string]string{"HTTP_PROXY": input.HTTPProxy, "HTTPS_PROXY": input.HTTPSProxy} {
		if value == "" || value == stored[name] {
			continue
		}
		parsed, err := url.Parse(value)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return domain.ProxySettings{}, fmt.Errorf("%s must be an http:// or https:// URL", name)
		}
		if parsed.User != nil {
			return domain.ProxySettings{}, fmt.Errorf("%s credentials are not supported in phase one", name)
		}
	}
	return input, nil
}

func ApplyEnvironment(environment map[string]string, settings domain.ProxySettings) {
	// Only an explicit external proxy may inject HTTP_PROXY/HTTPS_PROXY. Off,
	// an omitted mode, and managed mode (which reaches this point through a
	// loopback bridge with Mode "external") must never leak a stored address.
	if settings.Mode != "external" {
		settings.HTTPProxy = ""
		settings.HTTPSProxy = ""
	}
	for key, value := range map[string]string{
		"HTTP_PROXY": settings.HTTPProxy, "HTTPS_PROXY": settings.HTTPSProxy, "NO_PROXY": settings.NoProxy,
	} {
		if value != "" {
			environment[key] = value
		} else {
			delete(environment, key)
		}
	}
}

// Off reports whether settings connect directly (mode off or omitted).
func Off(settings domain.ProxySettings) bool {
	mode := strings.TrimSpace(settings.Mode)
	return mode == "" || mode == "off"
}

func Client(base *http.Client, settings domain.ProxySettings) (*http.Client, error) {
	normalized := domain.ProxySettings{Mode: "off"}
	if !Off(settings) {
		// Only a proxy in use is validated; off ignores stored addresses.
		var err error
		if normalized, err = Normalize(settings); err != nil {
			return nil, err
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = proxyFunc(normalized)
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	if base != nil && base.Timeout > 0 {
		client.Timeout = base.Timeout
	}
	return client, nil
}

func proxyFunc(settings domain.ProxySettings) func(*http.Request) (*url.URL, error) {
	return func(request *http.Request) (*url.URL, error) {
		// Off means direct even if a historical address is still stored. This
		// keeps callers that build a client straight from the stored row (for
		// example the Codex account path) from using the old 127.0.0.1 preset.
		if settings.Mode != "external" {
			return nil, nil
		}
		if bypassProxy(request.URL.Hostname(), request.URL.Port(), settings.NoProxy) {
			return nil, nil
		}
		value := settings.HTTPProxy
		if request.URL.Scheme == "https" {
			value = settings.HTTPSProxy
		}
		if value == "" {
			return nil, nil
		}
		return url.Parse(value)
	}
}

func bypassProxy(host, port, noProxy string) bool {
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "" {
		return false
	}
	for _, raw := range strings.Split(noProxy, ",") {
		entry := strings.TrimSpace(strings.ToLower(raw))
		if entry == "" {
			continue
		}
		if entry == "*" {
			return true
		}
		if _, network, err := net.ParseCIDR(entry); err == nil {
			if address := net.ParseIP(host); address != nil && network.Contains(address) {
				return true
			}
			continue
		}
		entryHost, entryPort := entry, ""
		if parsedHost, parsedPort, err := net.SplitHostPort(entry); err == nil {
			entryHost, entryPort = strings.Trim(parsedHost, "[]"), parsedPort
		}
		if entryPort != "" && entryPort != port {
			continue
		}
		entryHost = strings.TrimPrefix(entryHost, ".")
		if host == entryHost || strings.HasSuffix(host, "."+entryHost) {
			return true
		}
	}
	return false
}
