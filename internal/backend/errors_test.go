package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Authorization redaction must remove the credential without swallowing the
// diagnostics that share the line.
func TestProviderErrorTextRedactsAuthorizationAndKeepsDiagnostics(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		input   string
		secrets []string
	}{
		{
			name:    "bearer",
			input:   "authorization: Bearer abc.def.ghi; request_id=req_9 status=401",
			secrets: []string{"abc.def.ghi"},
		},
		{
			name:    "basic",
			input:   "Authorization: Basic dXNlcjpwYXNz; request_id=req_10",
			secrets: []string{"dXNlcjpwYXNz"},
		},
	}
	for _, test := range cases {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got := providerErrorText(test.input)
			for _, secret := range test.secrets {
				if strings.Contains(got, secret) {
					t.Fatalf("credential leaked: %s", got)
				}
			}
			for _, want := range []string{"[redacted]", "request_id=req_"} {
				if !strings.Contains(got, want) {
					t.Fatalf("diagnostic %q was lost: %s", want, got)
				}
			}
		})
	}
}

func TestProviderErrorTextRedactsCommonProviderKeyPrefixes(t *testing.T) {
	t.Parallel()
	aws := "AKIAIOSFODNN7EXAMPLE"
	google := "AIza" + strings.Repeat("A", 35)
	anthropic := "sk-ant-api03-abcdefghijklmnop"
	got := providerErrorText("keys " + aws + " " + google + " " + anthropic)
	for _, secret := range []string{aws, google, anthropic} {
		if strings.Contains(got, secret) {
			t.Fatalf("credential %q leaked: %s", secret, got)
		}
	}
	if !strings.Contains(got, "[redacted]") {
		t.Fatalf("redaction marker missing: %s", got)
	}
}

func TestIsAuthOrRateLimitFailoverError(t *testing.T) {
	t.Parallel()
	included := []struct {
		name string
		err  error
	}{
		{"401", errors.New("API error: status code 401")},
		{"403", errors.New("403 Forbidden")},
		{"429", errors.New("429 Too Many Requests")},
		{"rate limit", errors.New("rate_limit_exceeded")},
		{"usage limit", errors.New("usage_limit_reached")},
		{"quota", errors.New("insufficient_quota: quota exceeded")},
		{"overloaded", errors.New("529 overloaded")},
		{"invalid api key", errors.New("invalid_api_key")},
		{"auth error", errors.New("authentication_error")},
		{"not logged in", errors.New("not logged in; run claude login")},
		{"workspace auth", ErrWorkspaceLoginUnavailable},
		{"billing sentinel", fmt.Errorf("wrapped: %w", ErrClaudeBilling)},
		{"billing text", errors.New("Claude 上游余额不足，请充值")},
		{"credit balance", errors.New("credit balance is too low")},
	}
	for _, test := range included {
		if !IsAuthOrRateLimitFailoverError(test.err) {
			t.Errorf("%s: %v was not classified as failover", test.name, test.err)
		}
	}
	excluded := []struct {
		name string
		err  error
	}{
		{"nil", nil},
		{"canceled", context.Canceled},
		{"deadline", context.DeadlineExceeded},
		{"wrapped canceled", fmt.Errorf("turn: %w", context.Canceled)},
		{"context window", fmt.Errorf("provider: %w", ErrContextWindowExceeded)},
		{"idle timeout", ErrBackendIdleTimeout},
		{"tool error", errors.New("tool call failed: no such file")},
		{"exit code", errors.New("backend exited with code 2")},
		{"deleted model", errors.New("所选模型已删除，请重新选择模型")},
		{"deleted account", errors.New("所选 Claude 官方账号已删除，请重新选择账号")},
		{"deleted codex account", errors.New("所选 Codex 官方账号已删除")},
		{"go test name", errors.New("go test failed: TestRateLimit FAIL")},
		{"curl status", errors.New("curl -sS https://example.test returned 401 Unauthorized")},
		{"canceled with auth text", fmt.Errorf("429 rate limit: 401 unauthorized: %w", context.Canceled)},
		{"deadline with usage text", fmt.Errorf("usage_limit_reached: %w", context.DeadlineExceeded)},
		{"context window with 429", fmt.Errorf("429 rate limit: %w", ErrContextWindowExceeded)},
	}
	for _, test := range excluded {
		if IsAuthOrRateLimitFailoverError(test.err) {
			t.Errorf("%s: %v was classified as failover", test.name, test.err)
		}
	}
	if got := FailoverReason(errors.New("429 Too Many Requests")); got != "限速或额度不足" {
		t.Errorf("rate-limit reason=%q", got)
	}
	if got := FailoverReason(errors.New("invalid_api_key")); got != "认证失败" {
		t.Errorf("auth reason=%q", got)
	}
	if got := FailoverReason(errors.New("credit balance is too low")); got != "限速或额度不足" {
		t.Errorf("credit-balance reason=%q", got)
	}
	if got := FailoverReason(errors.New("API error: status code 401")); got != "认证失败" {
		t.Errorf("401 reason=%q", got)
	}
	if got := FailoverReason(errors.New("API error: 429 Too Many Requests")); got != "限速或额度不足" {
		t.Errorf("429 reason=%q", got)
	}
}

// Token counts are diagnostics, not credentials: redaction must not mangle
// ordinary provider text such as "requested 1055361 tokens".
func TestProviderErrorTextKeepsTokenCounts(t *testing.T) {
	t.Parallel()
	input := "maximum context length: requested 1055361 tokens, max_tokens=8192"
	if got := providerErrorText(input); got != input {
		t.Fatalf("benign token counts were redacted: %s", got)
	}
}

func TestIsRateLimitFailoverError(t *testing.T) {
	t.Parallel()
	limited := []struct {
		name string
		err  error
	}{
		{"codex usage limit", errors.New("You've hit your usage limit. (codexErrorInfo=usageLimitExceeded)")},
		{"429", errors.New("429 Too Many Requests")},
		{"rate limit", errors.New("rate_limit_exceeded")},
		{"usage limit", errors.New("usage_limit_reached")},
		{"quota", errors.New("insufficient_quota: quota exceeded")},
		{"overloaded", errors.New("529 overloaded")},
		{"billing sentinel", fmt.Errorf("wrapped: %w", ErrClaudeBilling)},
		{"billing text", errors.New("Claude 上游余额不足，请充值")},
		{"exhausted chain summary", errors.New("主模型和备用模型均不可用（本 Round 已尝试 2 个模型）：usage_limit_reached")},
	}
	for _, test := range limited {
		if !IsRateLimitFailoverError(test.err) {
			t.Errorf("%s: %v was not classified as a rate limit", test.name, test.err)
		}
	}
	other := []struct {
		name string
		err  error
	}{
		{"nil", nil},
		{"401", errors.New("API error: status code 401")},
		{"403", errors.New("403 Forbidden")},
		{"invalid api key", errors.New("invalid_api_key")},
		{"auth error", errors.New("authentication_error")},
		{"not logged in", errors.New("not logged in; run claude login")},
		{"workspace auth", ErrWorkspaceLoginUnavailable},
		{"auth with rate text", errors.New("API error: status code 401 Unauthorized after rate limit retry")},
		{"canceled with rate text", fmt.Errorf("429 rate limit: %w", context.Canceled)},
		{"deadline with usage text", fmt.Errorf("usage_limit_reached: %w", context.DeadlineExceeded)},
		{"context window", fmt.Errorf("429 rate limit: %w", ErrContextWindowExceeded)},
		{"tool error", errors.New("tool call failed: no such file")},
		{"go test name", errors.New("go test failed: TestRateLimit FAIL")},
		{"deleted model", errors.New("所选模型已删除，请重新选择模型")},
	}
	for _, test := range other {
		if IsRateLimitFailoverError(test.err) {
			t.Errorf("%s: %v was classified as a rate limit", test.name, test.err)
		}
	}
}
