package claudeaccount

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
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
		`{"limits":[{"kind":"weekly_scoped","percent":1e500,"scope":{"model":{"display_name":"Overflow"}}}]}`,
		`{"five_hour":{"utilization":0}} true`,
		`{"five_hour":{"utilization":0}}` + strings.Repeat(" ", 1<<20),
	} {
		if usage, err := decodeUsage(strings.NewReader(body)); usage != nil || !errors.Is(err, errUsageResponse) {
			t.Fatal("an invalid, empty or oversized response was accepted")
		}
	}
}

func TestClaudeDecodeScopedUsage(t *testing.T) {
	longName := strings.Repeat("模", 64)
	usage, err := decodeUsage(strings.NewReader(`{
		"five_hour": null,
		"seven_day": {},
		"limits": [
			{"kind":"weekly_scoped","percent":77,"percent_precise":77.3,"resets_at":"2026-10-17T22:00:00.123+02:00","scope":{"model":{"id":null,"display_name":" \tFa\u0000b\u200ble  "}}},
			{"kind":"weekly_scoped","percent":99,"scope":{"model":{"display_name":"fABLE"}}},
			{"kind":"weekly_scoped","percent":105,"percent_precise":1e500,"resets_at":"sk-ant-response-fixture","scope":{"model":{"display_name":"Sonnet"}}},
			{"kind":"weekly_scoped","percent":-2,"percent_precise":"NaN","scope":{"model":{"display_name":"Haiku"}}},
			{"kind":"weekly_scoped","percent":99,"percent_precise":0,"resets_at":42,"scope":{"model":{"display_name":"` + longName + `型"}}},
			{"kind":"weekly_scoped","percent":0,"scope":{"model":{"display_name":" \u0000\u202e "}}},
			{"kind":"weekly_scoped","scope":{"model":{"display_name":"Missing percent"}}},
			{"kind":"weekly_scoped","percent_precise":"Infinity","percent":"0","scope":{"model":{"display_name":"Invalid percent"}}},
			{"kind":"weekly_scoped","percent":0,"scope":{"model":{"display_name":42}}},
			{"kind":"weekly_scoped","percent":0,"scope":{"model":null}},
			{"kind":"weekly_scoped","percent":0,"scope":null},
			null,
			{"kind":"other_kind","percent":0,"scope":{"model":{"display_name":"Ignored kind"}}}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	fableUtilization := 77.3
	want := &domain.ClaudeAccountUsage{ModelLimits: []domain.ClaudeScopedUsageWindow{
		{DisplayName: "Fable", Utilization: fableUtilization, RemainingPercent: 100 - fableUtilization, ResetsAt: "2026-10-17T20:00:00.123Z"},
		{DisplayName: "Sonnet", Utilization: 105},
		{DisplayName: "Haiku", Utilization: -2, RemainingPercent: 100},
		{DisplayName: longName, RemainingPercent: 100},
	}}
	if !reflect.DeepEqual(usage, want) {
		t.Fatalf("unexpected model limits: %+v", usage.ModelLimits)
	}
}

func TestClaudeDecodeScopedUsageWithLegacyWindows(t *testing.T) {
	usage, err := decodeUsage(strings.NewReader(`{
		"seven_day_opus":{"utilization":0},
		"seven_day_sonnet":{"utilization":45},
		"limits":[
			{"kind":"weekly_scoped","percent_precise":22,"scope":{"model":{"display_name":" oPus "}}},
			{"kind":"weekly_scoped","percent_precise":33,"scope":{"model":{"display_name":"sONNet"}}},
			{"kind":"weekly_scoped","percent_precise":44,"scope":{"model":{"display_name":"Opus Next"}}}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	want := &domain.ClaudeAccountUsage{
		SevenDayOpus:   &domain.ClaudeUsageWindow{RemainingPercent: 100},
		SevenDaySonnet: &domain.ClaudeUsageWindow{Utilization: 45, RemainingPercent: 55},
		ModelLimits:    []domain.ClaudeScopedUsageWindow{{DisplayName: "Opus Next", Utilization: 44, RemainingPercent: 56}},
	}
	if !reflect.DeepEqual(usage, want) {
		t.Fatalf("unexpected normalized quota: %+v", usage)
	}
	usage, err = decodeUsage(strings.NewReader(`{"five_hour":{"utilization":20},"limits":{"unknown_shape":true}}`))
	if err != nil || usage.FiveHour.RemainingPercent != 80 || len(usage.ModelLimits) != 0 {
		t.Fatalf("unsupported limits shape affected the legacy window: %+v, %v", usage, err)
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
	read("ready", "Claude 拒绝了当前 access token", account)
	if err := m.Select(ctx, account.ID); err != nil {
		t.Fatal("401 blocked account selection")
	}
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
	read("ready", "下次运行 Task 时 Claude CLI 会尝试自动续期", updated)
	if err := m.Select(ctx, account.ID); err != nil {
		t.Fatal("expired access token blocked account selection")
	}
	if requests.Load() != 4 {
		t.Fatalf("got %d upstream requests, wanted 4", requests.Load())
	}
}

type timedOutClaudeAuthRunner struct{ workspace.Runner }

func (r timedOutClaudeAuthRunner) Run(ctx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
	if len(command.Args) > 0 && command.Args[0] == "auth" {
		return workspace.Result{Stdout: `{"loggedIn":false}`, Stderr: fixtureCredential}, context.DeadlineExceeded
	}
	return r.Runner.Run(ctx, command, onLine)
}

func TestClaudeUsageRefreshCredentialRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, cliStatus         string
		expired, noRefresh      bool
		timeout, renews         bool
		checks, requests        int32
		wantStatus, wantMessage string
	}{
		{name: "renew expired token", cliStatus: "renew", expired: true, renews: true, checks: 1, requests: 1, wantStatus: "ready"},
		{name: "renew rejected token", cliStatus: "renew", renews: true, checks: 1, requests: 2, wantStatus: "ready"},
		{name: "CLI confirms logout", cliStatus: "logged-out", expired: true, checks: 1, wantStatus: "invalid", wantMessage: "请重新登录或导入"},
		{name: "CLI omits login status", cliStatus: "missing-status", expired: true, checks: 1, wantStatus: "ready", wantMessage: "暂时无法校验"},
		{name: "CLI times out", expired: true, timeout: true, wantStatus: "ready", wantMessage: "暂时无法校验"},
		{name: "expired without refresh token", expired: true, noRefresh: true, wantStatus: "invalid", wantMessage: "请重新登录或导入"},
		{name: "rejected without refresh token", noRefresh: true, requests: 1, wantStatus: "invalid", wantMessage: "请重新登录或导入"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, tmp, _ := fixtureManager(t)
			ctx := t.Context()
			previous, err := m.ImportJSON(ctx, fixtureCredential, "")
			if err != nil || previous.Usage == nil {
				t.Fatalf("could not seed quota: %v", err)
			}
			raw := fixtureCredential
			if tc.expired {
				raw = strings.Replace(raw, "4102444800000", "1", 1)
			}
			if tc.noRefresh {
				raw = strings.Replace(raw, `"refreshToken":"fixture-refresh",`, "", 1)
			}
			if err := m.secrets.PutClaudeCredential(previous.CredentialRef, raw); err != nil {
				t.Fatal(err)
			}
			trace := filepath.Join(t.TempDir(), "auth-checks")
			t.Setenv("CLAUDE_FIXTURE_AUTH_TRACE", trace)
			t.Setenv("CLAUDE_FIXTURE_AUTH_STATUS", tc.cliStatus)
			if tc.timeout {
				m.runner = timedOutClaudeAuthRunner{m.runner}
			}
			var requests atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				switch r.Header.Get("Authorization") {
				case "Bearer fixture-renewed-access":
					_, _ = io.WriteString(w, `{"five_hour":{"utilization":42}}`)
				case "Bearer fixture-access":
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, fixtureCredential)
				default:
					t.Error("unexpected usage credential")
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer upstream.Close()
			m.usageEndpoint = upstream.URL
			got, err := m.Refresh(ctx, previous.ID)
			if err != nil || got.Status != tc.wantStatus || !strings.Contains(got.UsageError, tc.wantMessage) || strings.Contains(got.UsageError, "fixture") {
				t.Fatalf("refresh had status %q and usage error %q, error %v", got.Status, got.UsageError, err)
			}
			if got := requests.Load(); got != tc.requests {
				t.Fatalf("got %d usage requests, want %d", got, tc.requests)
			}
			checks, err := os.ReadFile(trace)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if got := int32(strings.Count(string(checks), "checked")); got != tc.checks {
				t.Fatalf("got %d CLI auth status checks, want %d", got, tc.checks)
			}
			stored, ok := m.secrets.ClaudeCredential(previous.CredentialRef)
			if tc.renews {
				if !ok || stored != renewedFixtureCredential || got.UsageError != "" || got.Usage == nil ||
					got.Usage.FiveHour == nil || got.Usage.FiveHour.RemainingPercent != 58 || got.UsageUpdatedAt == previous.UsageUpdatedAt {
					t.Fatal("renewal did not persist both rotated credentials and refreshed quota")
				}
			} else if !ok || stored != raw || !reflect.DeepEqual(got.Usage, previous.Usage) || got.UsageUpdatedAt != previous.UsageUpdatedAt {
				t.Fatal("failed usage refresh changed the credentials or the previous snapshot")
			}
			if err := m.Select(ctx, previous.ID); (err == nil) != (tc.wantStatus == "ready") {
				t.Fatalf("account selection did not match status %q: %v", tc.wantStatus, err)
			}
			requireCleanProfiles(t, tmp)
		})
	}
}

func TestClaudeUsageBestEffortImportAndScope(t *testing.T) {
	m, _, _ := fixtureManager(t)
	ctx := t.Context()
	previous, err := m.ImportJSON(ctx, fixtureCredential, "")
	if err != nil || previous.Usage == nil {
		t.Fatalf("could not seed quota: %v", err)
	}
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer upstream.Close()
	m.usageEndpoint = upstream.URL
	trace := filepath.Join(t.TempDir(), "auth-checks")
	t.Setenv("CLAUDE_FIXTURE_AUTH_TRACE", trace)
	assertRetained := func(account domain.ClaudeAccount, message string) {
		t.Helper()
		if account.ID != previous.ID || account.Status != "ready" || !strings.Contains(account.UsageError, message) ||
			!reflect.DeepEqual(account.Usage, previous.Usage) || account.UsageUpdatedAt != previous.UsageUpdatedAt {
			t.Fatalf("account did not retain ready state and quota: %+v", account)
		}
	}
	expired := strings.Replace(fixtureCredential, "4102444800000", "1", 1)
	account, err := m.ImportJSON(ctx, expired, "")
	if err != nil {
		t.Fatal(err)
	}
	assertRetained(account, "下次运行 Task 时 Claude CLI 会尝试自动续期")
	restricted := strings.NewReplacer(`"refreshToken":"fixture-refresh",`, "", `,"user:profile"`, "").Replace(fixtureCredential)
	account, err = m.ImportJSON(ctx, restricted, "")
	if err != nil {
		t.Fatal(err)
	}
	assertRetained(account, "缺少 user:profile 权限")
	account, err = m.Refresh(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertRetained(account, "缺少 user:profile 权限")
	if err := m.Select(ctx, account.ID); err != nil {
		t.Fatal("scope restriction blocked account selection")
	}
	checks, err := os.ReadFile(trace)
	if err != nil || string(checks) != "checked\nchecked\n" || requests.Load() != 0 {
		t.Fatal("expected one CLI validation per import and no upstream usage requests")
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
		if _, err := m.Refresh(short, account.ID); !errors.Is(err, ErrInUse) {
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

func TestClaudeDeleteDuringUsageRefresh(t *testing.T) {
	m, _, _ := fixtureManager(t)
	account, err := m.ImportJSON(t.Context(), fixtureCredential, "")
	if err != nil {
		t.Fatal(err)
	}
	started, finish := make(chan struct{}, 1), make(chan struct{})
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
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	m.usageEndpoint = upstream.URL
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
	deleteCtx, cancelDelete := context.WithTimeout(ctx, time.Second)
	defer cancelDelete()
	if err := m.Delete(deleteCtx, account.ID); err != nil {
		t.Fatalf("deletion did not return while refresh was running: %v", err)
	}
	if _, ok := m.secrets.ClaudeCredential(account.CredentialRef); !ok {
		t.Fatal("deletion removed the credential during an active refresh")
	}
	if _, err := m.Refresh(ctx, account.ID); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a new refresh accepted the pending account: %v", err)
	}
	if items, err := m.List(ctx); err != nil || len(items) != 0 {
		t.Fatalf("account remained listed during deletion: %v", err)
	}
	close(finish)
	if err := <-done; !errors.Is(err, ErrUnavailable) || requests.Load() != 1 {
		t.Fatalf("refresh completed against a deleted account: %d requests, error %v", requests.Load(), err)
	}
	awaitClaudeAccountDeleted(t, m, account)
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
	credential, err := parseCredential(fixtureCredential)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.queryUsage(t.Context(), credential); err == nil || !strings.Contains(err.Error(), "HTTP 302") || redirected.Load() {
		t.Fatalf("configured proxy or redirect restriction failed: %v", err)
	}
}
