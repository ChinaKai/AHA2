package codexaccount

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type quotaTransport func(*http.Request) (*http.Response, error)

func (f quotaTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRefreshReasonsAndLastSuccess(t *testing.T) {
	m, store, secrets := newVersionTestManager(&fakeVersionSource{version: "0.166.0"}, &fakeClock{now: time.Now()})
	addVersionTestAccount(store, secrets, "a")
	m.SetHTTPEndpoints("https://fixture.invalid/token", "https://fixture.invalid/usage", "https://fixture.invalid/models")
	old := time.Unix(1700000000, 0).UTC()
	item := store.items["a"]
	item.Usage = &domain.CodexUsage{ResetCreditsAvailable: 3}
	item.UsageUpdatedAt, item.ModelsUpdatedAt = old, old
	item.UsageError = "Get https://fixture.invalid/usage: dial tcp [::1]: connectex: i/o timeout"
	item.ModelsError = "private-marker"
	store.items["a"] = item
	list, err := m.List(t.Context())
	if err != nil || list[0].UsageError != "timeout" || list[0].ModelsError != "failed" {
		t.Fatal("legacy errors reached the list")
	}
	for _, tc := range []struct {
		name                     string
		usage, models            int
		usageReason, modelReason string
		warnings                 int
	}{
		{"timeout", 0, 0, "timeout", "timeout", 1},
		{"limited", 429, 200, "rate_limit", "", 1},
		{"network", -1, 403, "network", "forbidden", 2},
		{"catalog", 200, 504, "", "timeout", 1},
		{"expired", 401, 401, "auth", "auth", 1},
		{"unknown", 500, 500, "failed", "failed", 1},
		{"success", 200, 200, "", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store.items["a"] = item
			m.httpClient.Transport = quotaTransport(func(r *http.Request) (*http.Response, error) {
				status := tc.usage
				body := `{"rate_limit":{"primary_window":{"used_percent":50}}}`
				if r.URL.Path == "/models" {
					if tc.usage == 401 {
						t.Fatal("sent a catalog request after OAuth failure")
					}
					status = tc.models
					body = `{"models":[{"slug":"test","visibility":"list"}]}`
				}
				if status == 0 {
					return nil, context.DeadlineExceeded
				}
				if status == -1 {
					return nil, &net.DNSError{Err: "private-marker", Name: "fixture.invalid"}
				}
				if status != 200 {
					body = `{"error":{"message":"private-marker"}}`
				}
				if r.URL.Path == "/token" {
					status = 400
					body = `{"error":"invalid_grant","error_description":"private-marker"}`
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			})
			got, err := m.RefreshAccount(t.Context(), "a")
			if err != nil || got.Account.UsageError != tc.usageReason || got.Account.ModelsError != tc.modelReason || len(got.Warnings) != tc.warnings {
				t.Fatal("wrong refresh classification")
			}
			data, _ := json.Marshal(got)
			if strings.Contains(string(data), "private-marker") || strings.Contains(string(data), "fixture.invalid") {
				t.Fatal("unsafe API result")
			}
			saved := store.items["a"]
			if saved.UsageUpdatedAt.Equal(old) != (tc.usageReason != "") || saved.ModelsUpdatedAt.Equal(old) != (tc.modelReason != "") {
				t.Fatal("incorrect success timestamps")
			}
			if tc.usageReason != "" && saved.Usage.ResetCreditsAvailable != 3 {
				t.Fatal("lost cached quota")
			}
		})
	}
	if refreshReason(errors.New("private-marker")) != "failed" {
		t.Fatal("unsafe fallback")
	}
}
