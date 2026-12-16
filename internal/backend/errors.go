package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrContextWindowExceeded marks a provider rejection caused by the resumed
// session's context exceeding the model window. Unlike a generic backend
// failure, retrying the same provider session cannot recover: the accumulated
// transcript is already over the limit. Callers use this sentinel to rotate the
// session and retry once with a fresh context.
var ErrContextWindowExceeded = errors.New("context window exceeded")

// ErrNoAgentMessage is reserved for a clean backend run with no final text.
// The application can settle it when a persisted channel action proves closure.
var ErrNoAgentMessage = errors.New("returned no agent message")

var ErrWorkspaceLoginUnavailable = errors.New("authentication required on the workspace host")

// IsWorkspaceAuthenticationError also covers login expiry detected by the
// upstream service after a CLI has accepted its local credentials.
func IsWorkspaceAuthenticationError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrWorkspaceLoginUnavailable) {
		return true
	}
	message := strings.ToLower(err.Error())
	for _, marker := range []string{
		"not logged in", "please run /login", "please run codex login", "authentication required",
		"authentication_error", "invalid_api_key", "token has expired", "invalid oauth token",
		"401 unauthorized", "status code 401", "status: 401",
	} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

// IsAuthOrRateLimitFailoverError reports whether a failure should move a pet or
// channel Round to its next configured fallback model. It covers authentication
// failures (expired credentials, workspace login, rejected API keys) and
// rate/usage/billing exhaustion. It deliberately does not cover cancellation,
// shutdown, context-window rotation, idle timeouts, deleted models/accounts or
// ordinary tool/code errors: those must keep their existing handling.
//
// Matching is intentionally narrower than a raw substring scan. A bare
// "401 Unauthorized" in a shell command is not a model failure, so HTTP status
// codes only count when the same line also names a provider/API context. Test
// names such as TestRateLimit must not trip the rate-limit markers either.
func IsAuthOrRateLimitFailoverError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	// Context-window rotation has its own recovery path and must not consume a
	// fallback slot.
	if errors.Is(err, ErrContextWindowExceeded) {
		return false
	}
	if errors.Is(err, ErrClaudeBilling) || errors.Is(err, ErrWorkspaceLoginUnavailable) {
		return true
	}
	message := strings.ToLower(err.Error())
	return hasFailoverAuthSignal(message) || hasFailoverRateSignal(message)
}

// IsRateLimitFailoverError narrows IsAuthOrRateLimitFailoverError to the
// failures that say a model or account is out of rate, usage or billing quota.
// Callers use it to remember that the same model will keep failing for a while.
// A message that also carries an authentication signal is not counted: a
// credential problem says nothing about quota, and remembering it as a limit
// would keep a healthy model out of rotation.
func IsRateLimitFailoverError(err error) bool {
	if !IsAuthOrRateLimitFailoverError(err) {
		return false
	}
	message := strings.ToLower(err.Error())
	if hasFailoverAuthSignal(message) {
		return false
	}
	return errors.Is(err, ErrClaudeBilling) || hasFailoverRateSignal(message)
}

func hasFailoverAuthSignal(message string) bool {
	if failoverAuthStatusPattern.MatchString(message) {
		return true
	}
	for _, marker := range failoverAuthMarkers {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

func hasFailoverRateSignal(message string) bool {
	if failoverRateLimitPattern.MatchString(message) || failoverRateStatusPattern.MatchString(message) {
		return true
	}
	for _, marker := range failoverRateLimitMarkers {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

// FailoverReason returns the owner-facing category for a failover trigger. The
// raw error is never returned: provider payloads can embed credentials and the
// conversation item is persisted.
func FailoverReason(err error) string {
	if err == nil {
		return ""
	}
	message := strings.ToLower(err.Error())
	if errors.Is(err, ErrClaudeBilling) || hasFailoverRateSignal(message) {
		return "限速或额度不足"
	}
	if hasFailoverAuthSignal(message) {
		return "认证失败"
	}
	return "认证失败"
}

var failoverAuthMarkers = []string{
	"invalid_api_key", "invalid api key", "incorrect api key", "403 forbidden",
	"authentication_error", "authentication failed", "authentication required",
	"not logged in", "please run /login", "please run codex login", "please run claude login",
	"token has expired", "token expired", "expired token", "invalid oauth token", "oauth token expired",
	"login expired", "login required", "credentials have expired",
	"认证失败", "登录已失效", "登录过期", "未登录", "登录不可用", "账号当前不可用",
	"账号尚未配置凭据", "凭据不可用", "凭据已失效",
}

var failoverRateLimitMarkers = []string{
	"usage_limit_reached", "usage limit", "too many requests",
	"insufficient_quota", "quota exceeded", "exceeded your current quota",
	"overloaded", "529 overloaded", "billing", "insufficient balance",
	"payment required", "credit balance is too low",
	"限流", "限速", "配额", "额度不足", "余额不足", "用量已用完",
}

var (
	// Status codes only count with a nearby provider/API context word, and the
	// code family decides the reason category.
	failoverAuthStatusPattern = regexp.MustCompile(`\b(?:status(?:\s*code)?|http|api|provider|upstream|response|openai|anthropic|claude|codex)\b[^\n]{0,48}\b(?:401|403)\b|\b(?:401|403)\b[^\n]{0,48}\b(?:status(?:\s*code)?|http|api|provider|upstream|response)\b`)
	failoverRateStatusPattern = regexp.MustCompile(`\b(?:status(?:\s*code)?|http|api|provider|upstream|response|openai|anthropic|claude|codex)\b[^\n]{0,48}\b(?:429|529)\b|\b(?:429|529)\b[^\n]{0,48}\b(?:status(?:\s*code)?|http|api|provider|upstream|response)\b`)
	// rate_limit / rate limit with a word boundary so TestRateLimit fails closed.
	failoverRateLimitPattern = regexp.MustCompile(`\brate[\s_-]?limit|\busage[\s_-]?limit`)
)

// providerDetailLimit bounds the provider error text carried by an
// agent_error event and the Turn error. Provider payloads can embed whole
// response bodies; the actionable text is at the head, and an unbounded copy
// would flood the stream and the conversation row.
const providerDetailLimit = 4000

// clipError keeps the head of a provider error. Provider messages put the
// actionable text first and often append routing/fallback noise; keeping the
// head preserves the original cause while bounding an exceptionally long line.
func clipError(message string, limit int) string {
	message = strings.TrimSpace(message)
	if limit <= 0 {
		return message
	}
	runes := []rune(message)
	if len(runes) <= limit {
		return message
	}
	return string(runes[:limit]) + "…"
}

// providerErrorText is the single entry point for provider error text that
// reaches events or Turn errors: strip credentials first, then bound the
// length. Keeping this in one place makes it hard to accidentally add a new
// provider error path that leaks a token or dumps a whole payload.
func providerErrorText(message string) string {
	message = strings.TrimSpace(message)
	if message == "" {
		return ""
	}
	for _, redaction := range credentialRedactions {
		message = redaction.pattern.ReplaceAllString(message, redaction.replacement)
	}
	return clipError(message, providerDetailLimit)
}

var credentialRedactions = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	// URL userinfo: https://user:password@host/...
	{regexp.MustCompile(`(?i)(https?://)[^/\s:@]+:[^/\s@]+@`), `${1}[redacted]@`},
	// Authorization / Proxy-Authorization with a standard scheme. Only the
	// credential is replaced so diagnostics on the same line (request_id,
	// status) survive.
	{regexp.MustCompile(`(?i)\b(proxy-authorization|authorization)\b(\s*:\s*)(bearer|basic|token|digest)\s+[^\s;,]+`), `${1}${2}${3} [redacted]`},
	// AWS SigV4 authorization carries several comma-separated credential
	// components; none of them are diagnostic, so redact the whole value.
	{regexp.MustCompile(`(?i)\b(proxy-authorization|authorization)\b(\s*:\s*)AWS4-HMAC-SHA256\b[^\r\n]*`), `${1}${2}[redacted]`},
	// Other Authorization values are bounded at a separator or quote so a
	// same-line request id/status is preserved.
	{regexp.MustCompile(`(?i)\b(proxy-authorization|authorization)\b(\s*:\s*)("[^"]*"|'[^']*'|[^;,\s"']+)`), `${1}${2}[redacted]`},
	// Cookie and Set-Cookie headers.
	{regexp.MustCompile(`(?i)\b(set-cookie|cookie)\b(\s*:\s*)[^\r\n]+`), `${1}${2}[redacted]`},
	// Bare bearer tokens that are not part of a header line.
	{regexp.MustCompile(`(?i)\b(bearer)\s+[A-Za-z0-9._~+/=-]{8,}`), `${1} [redacted]`},
	// Well-known token prefixes.
	{regexp.MustCompile(`\b(sk-ant-[A-Za-z0-9._-]{8,}|sk-[A-Za-z0-9._-]{8,}|ghp_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,}|xox[abprs]-[A-Za-z0-9-]{8,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{35})`), `[redacted]`},
	// key: value / key=value pairs. "tokens" (a count) does not match \btoken\b.
	{regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|refresh[_-]?token|auth[_-]?token|token|client[_-]?secret|secret[_-]?key|password|passwd)\b(\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;&"}]{4,})`), `${1}${2}[redacted]`},
	// JSON string values for generic secret keys.
	{regexp.MustCompile(`(?i)"(authorization|cookie|token|access_token|refresh_token|api_key|apikey|password|secret)"\s*:\s*"[^"]*"`), `"${1}":"[redacted]"`},
}

// errorValueText renders an arbitrary JSON-decoded error value (string,
// object, array, number) as readable text. Objects and arrays keep their JSON
// form, which is what preserves provider codes and nested details that a
// plain string assertion would drop.
func errorValueText(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	case json.RawMessage:
		return jsonValueText(typed)
	case error:
		return strings.TrimSpace(typed.Error())
	case []any:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			if text := errorValueText(item); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	default:
		encoded, err := json.Marshal(typed)
		if err != nil {
			return strings.TrimSpace(fmt.Sprint(typed))
		}
		return string(encoded)
	}
}

// jsonValueText renders a raw JSON value, treating null as absent.
func jsonValueText(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return trimmed
	}
	return errorValueText(value)
}

// compactJSONValue serializes a decoded JSON value back to compact JSON for a
// raw-payload fallback. It returns "" for absent or null values.
func compactJSONValue(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return trimmed
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return trimmed
	}
	return string(encoded)
}
