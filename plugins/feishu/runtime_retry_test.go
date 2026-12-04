package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type runtimeRoundTripper func(*http.Request) (*http.Response, error)

func (f runtimeRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestRuntimeInboundRetriesIdenticalEvent(t *testing.T) {
	for _, first := range []int{http.StatusServiceUnavailable, 0} {
		t.Run(http.StatusText(first)+" recovery", func(t *testing.T) {
			var bodies []string
			client := runtimeClient{baseURL: "http://core.invalid", instanceID: "instance", groupTopics: true}
			client.http = &http.Client{Transport: runtimeRoundTripper(func(req *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(req.Body)
				if err != nil {
					t.Fatal(err)
				}
				bodies = append(bodies, string(body))
				status := http.StatusAccepted
				if len(bodies) == 1 {
					if first == 0 {
						return nil, errors.New("transport failed after sending")
					}
					status = first
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("{}"))}, nil
			})}
			if err := client.inbound(context.Background(), map[string]any{"external_event_id": "event-1", "content": "hello"}); err != nil {
				t.Fatal(err)
			}
			if len(bodies) != 2 || bodies[0] != bodies[1] || !strings.Contains(bodies[0], `"external_event_id":"event-1"`) {
				t.Fatalf("request bodies: %q", bodies)
			}
		})
	}
}

func TestRuntimeInboundRetryPolicy(t *testing.T) {
	for _, status := range []runtimeStatusError{400, 401, 403, 409, 429, 503} {
		t.Run(status.Error(), func(t *testing.T) {
			attempts := 0
			var delays []time.Duration
			hint := runtimeRetryHint{status: status, delay: 3 * time.Second}
			err := retryRuntimeInbound(context.Background(), func(context.Context) error {
				attempts++
				return hint
			}, func(_ context.Context, delay time.Duration) bool {
				delays = append(delays, delay)
				return true
			})
			if !errors.Is(err, status) {
				t.Fatalf("retry error=%v", err)
			}
			if status == 429 || status == 503 {
				if attempts != runtimeInboundAttempts || !reflect.DeepEqual(delays, []time.Duration{3 * time.Second, 3 * time.Second, 3 * time.Second}) {
					t.Fatalf("attempts=%d delays=%v", attempts, delays)
				}
			} else if attempts != 1 || len(delays) != 0 {
				t.Fatalf("attempts=%d delays=%v", attempts, delays)
			}
		})
	}
	t.Run("retry hint exceeds budget", func(t *testing.T) {
		hint := runtimeRetryHint{status: 429, delay: time.Minute}
		attempts := 0
		err := retryRuntimeInbound(context.Background(), func(context.Context) error {
			attempts++
			return hint
		}, func(context.Context, time.Duration) bool {
			t.Fatal("wait would exceed retry budget")
			return false
		})
		if attempts != 1 || !errors.Is(err, runtimeStatusError(429)) {
			t.Fatalf("attempts=%d err=%v", attempts, err)
		}
	})
}

func TestRuntimeRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC)
	for value, want := range map[string]time.Duration{
		"1": time.Second, "60": time.Minute, "300": 5 * time.Minute, "301": 5 * time.Minute,
		"999999999999999999999999":                    5 * time.Minute,
		now.Add(time.Minute).Format(http.TimeFormat):  time.Minute,
		now.Add(time.Hour).Format(http.TimeFormat):    5 * time.Minute,
		now.Add(-time.Minute).Format(http.TimeFormat): 0,
		"garbage": 0, "-1": 0, now.Format(http.TimeFormat): 0,
	} {
		if got := runtimeRetryAfter(value, now); got != want {
			t.Errorf("Retry-After %q = %v, want %v", value, got, want)
		}
	}
}

func TestRuntimeClaimBackoffResetsAfterSuccess(t *testing.T) {
	var backoff runtimePollBackoff
	for _, window := range []time.Duration{2, 4, 8, 16, 30, 30} {
		window *= time.Second
		if delay := backoff.next(runtimeStatusError(503), time.Second); delay < window/2 || delay >= window {
			t.Fatalf("delay=%v, window=%v", delay, window)
		}
	}
	if delay := backoff.next(runtimeRetryHint{status: 429, delay: time.Minute}, time.Second); delay != time.Minute {
		t.Fatalf("Retry-After delay=%v", delay)
	}
	if delay := backoff.next(nil, 500*time.Millisecond); delay != 500*time.Millisecond {
		t.Fatalf("healthy delay=%v", delay)
	}
	if delay := backoff.next(context.DeadlineExceeded, time.Second); delay < time.Second || delay >= 2*time.Second {
		t.Fatalf("reset delay=%v", delay)
	}
	if delay := backoff.next(runtimeStatusError(401), time.Second); delay != time.Second {
		t.Fatalf("401 delay=%v", delay)
	}
}
