package claudeaccount

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

type missingClaudeRunner struct{}

func (missingClaudeRunner) Run(context.Context, workspace.Command, workspace.LineHandler) (workspace.Result, error) {
	return workspace.Result{}, errors.New("missing CLI")
}

func TestClaudeDecodeUsage(t *testing.T) {
	usage, err := decodeUsage(strings.NewReader(`{
		"five_hour":{"utilization":25.125,"resets_at":"2026-12-08T02:00:00+08:00"},
		"seven_day":{"utilization":200,"resets_at":"sk-ant-response-fixture"},
		"seven_day_opus":{"utilization":-1},
		"seven_day_sonnet":null,
		"extra_usage":{"is_enabled":true,"utilization":0,"monthly_limit":1000}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	want := &domain.ClaudeAccountUsage{
		FiveHour:     &domain.ClaudeUsageWindow{Utilization: 25.125, RemainingPercent: 74.875, ResetsAt: "2026-12-07T18:00:00Z"},
		SevenDay:     &domain.ClaudeUsageWindow{Utilization: 200},
		SevenDayOpus: &domain.ClaudeUsageWindow{Utilization: -1, RemainingPercent: 100},
		ExtraUsage:   &domain.ClaudeUsageWindow{RemainingPercent: 100},
	}
	if !reflect.DeepEqual(usage, want) {
		t.Fatalf("unexpected normalized quota: %+v", usage)
	}
	usage, err = decodeUsage(strings.NewReader(`{
		"five_hour":{"utilization":0},"seven_day":{},"seven_day_opus":{"utilization":null},
		"seven_day_sonnet":{"utilization":90},"extra_usage":{"is_enabled":false,"utilization":0}
	}`))
	if err != nil || usage.FiveHour.RemainingPercent != 100 || usage.SevenDay != nil || usage.SevenDayOpus != nil ||
		usage.ExtraUsage != nil || usage.SevenDaySonnet.RemainingPercent != 10 {
		t.Fatalf("unexpected optional windows: %+v, %v", usage, err)
	}
	for _, body := range []string{
		`null`, `{}`, `{"five_hour":{"utilization":"sk-ant-response-fixture"}}`,
		`{"five_hour":{"utilization":0}} true`,
		`{"five_hour":{"utilization":0}}` + strings.Repeat(" ", 1<<20),
	} {
		if usage, err := decodeUsage(strings.NewReader(body)); usage != nil || !errors.Is(err, errUsageResponse) {
			t.Fatal("an invalid, empty or oversized response was accepted")
		}
	}
}

func TestClaudeUsageRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ header, suffix string }{
		{"30", "（30 秒后）"}, {now.Add(2 * time.Minute).Format(http.TimeFormat), "（120 秒后）"},
		{"0", ""}, {"-12", ""}, {"99999999999999999999", ""}, {"sk-ant-response-fixture", ""},
	} {
		if got := usageRateLimitError(tc.header, now).Error(); got != "额度查询过于频繁，请稍后重试"+tc.suffix {
			t.Fatalf("unexpected retry message: %q", got)
		}
	}
}

func TestClaudeUsageRefreshPreservesSnapshotAndValidatesCredentials(t *testing.T) {
	m, _, _ := fixtureManager(t)
	ctx := t.Context()
	account, err := m.ImportJSON(ctx, fixtureCredential, "")
	if err != nil || account.Usage == nil || account.UsageUpdatedAt == "" {
		t.Fatalf("could not seed usage: %v", err)
	}
	var response atomic.Int32
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(int(response.Load()))
		if response.Load() == http.StatusOK {
			_, _ = io.WriteString(w, `{"five_hour":{"utilization":90},"seven_day":{"utilization":33}}`)
			return
		}
		_, _ = io.WriteString(w, fixtureCredential+"sk-ant-response-fixture")
	}))
	defer upstream.Close()
	m.usageEndpoint = upstream.URL
	read := func(wantStatus, wantError string, previous domain.ClaudeAccount) domain.ClaudeAccount {
		t.Helper()
		got, err := m.Refresh(ctx, account.ID)
		if err != nil || got.Status != wantStatus || !strings.Contains(got.UsageError, wantError) ||
			strings.Contains(got.UsageError, "fixture") || !reflect.DeepEqual(got.Usage, previous.Usage) || got.UsageUpdatedAt != previous.UsageUpdatedAt {
			t.Fatalf("failed refresh did not preserve the snapshot: %+v, %v", got, err)
		}
		return got
	}
	response.Store(http.StatusTooManyRequests)
	read("ready", "额度查询过于频繁", account)
	response.Store(http.StatusUnauthorized)
	read("invalid", "请重新登录或导入", account)
	response.Store(http.StatusOK)
	updated, err := m.Refresh(ctx, account.ID)
	if err != nil || updated.Status != "ready" || updated.UsageError != "" || updated.Usage == nil || updated.Usage.FiveHour.RemainingPercent != 10 {
		t.Fatalf("successful refresh did not recover the account: %+v, %v", updated, err)
	}
	upstream.Close()
	read("ready", "无法连接", updated)
	if err := m.secrets.PutClaudeCredential(account.CredentialRef, strings.Replace(fixtureCredential, "4102444800000", "1", 1)); err != nil {
		t.Fatal(err)
	}
	read("invalid", "请重新登录或导入", updated)
	if requests.Load() != 3 {
		t.Fatalf("got %d upstream requests, wanted 3", requests.Load())
	}
}

func TestClaudeUsageRefreshDoesNotWaitForAccount(t *testing.T) {
	m, _, _ := fixtureManager(t)
	account, err := m.ImportJSON(t.Context(), fixtureCredential, "")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	finish := make(chan struct{})
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-finish:
			_, _ = io.WriteString(w, `{"five_hour":{"utilization":20}}`)
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	m.usageEndpoint = upstream.URL
	assertBusy := func() {
		t.Helper()
		short, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		defer cancel()
		if _, err := m.Refresh(short, account.ID); !errors.Is(err, store.ErrClaudeAccountInUse) {
			t.Fatalf("busy refresh should return without waiting for the lock: %v", err)
		}
	}
	unlock, err := m.LockAccount(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer unlock()
		assertBusy()
	}()
	if requests.Load() != 0 {
		t.Fatal("refresh queried usage while a Turn held the account lock")
	}
	done := make(chan error, 1)
	go func() {
		_, err := m.Refresh(ctx, account.ID)
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("refresh never reached the upstream")
	}
	assertBusy()
	close(finish)
	if err := <-done; err != nil || requests.Load() != 1 {
		t.Fatalf("concurrent refreshes got %d upstream requests, error %v", requests.Load(), err)
	}
}

func TestClaudeUsageSharedProxyAndFallbackVersion(t *testing.T) {
	m, _, _ := fixtureManager(t)
	m.runner = missingClaudeRunner{}
	var redirected atomic.Bool
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirected.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer destination.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "usage.example.test" || r.Header.Get("User-Agent") != "claude-code/"+fallbackClaudeVersion {
			t.Error("request did not receive the fallback user agent through the shared proxy")
		}
		http.Redirect(w, r, destination.URL, http.StatusFound)
	}))
	defer proxy.Close()
	settings, err := m.store.ProxySettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	settings.Mode, settings.HTTPProxy = "external", proxy.URL
	if _, err := m.store.UpdateProxySettings(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	m.usageEndpoint = "http://usage.example.test/api/oauth/usage"
	if _, err := m.queryUsage(t.Context(), fixtureCredential); err == nil || !strings.Contains(err.Error(), "HTTP 302") || redirected.Load() {
		t.Fatalf("configured proxy or redirect restriction failed: %v", err)
	}
}
