package codexaccount

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// cooldownRecordingStore is the account store plus the optional cooldown
// clearer the real store implements.
type cooldownRecordingStore struct {
	*fakeAccountStore
	mu      sync.Mutex
	cleared []string
}

func (store *cooldownRecordingStore) ClearModelCooldownsForCodexAccount(_ context.Context, id string) (bool, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.cleared = append(store.cleared, id)
	return true, nil
}

func (store *cooldownRecordingStore) clearedIDs() []string {
	store.mu.Lock()
	defer store.mu.Unlock()
	return append([]string(nil), store.cleared...)
}

// A quota refresh that reports allowed=true and limit_reached=false ends the
// shared cooldown of the account's models; an exhausted or failed refresh
// leaves it alone.
func TestRefreshClearsModelCooldownOnlyWhenQuotaAvailable(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	allowed, reached, failUsage := false, true, false
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/usage":
			mu.Lock()
			payload := map[string]any{"plan_type": "pro", "rate_limit": map[string]any{
				"allowed": allowed, "limit_reached": reached,
				"primary_window": map[string]any{"used_percent": 40, "limit_window_seconds": 18000},
			}}
			fail := failUsage
			mu.Unlock()
			if fail || strings.HasPrefix(request.Header.Get("Authorization"), "Bearer stale-") {
				writer.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(writer).Encode(payload)
		case "/models":
			_ = json.NewEncoder(writer).Encode(map[string]any{"models": []map[string]any{}})
		case "/oauth/token":
			var body map[string]string
			_ = json.NewDecoder(request.Body).Decode(&body)
			account := strings.TrimPrefix(body["refresh_token"], "refresh-")
			_ = json.NewEncoder(writer).Encode(map[string]string{"access_token": "fresh-access-" + account, "refresh_token": "refresh-" + account})
		default:
			http.NotFound(writer, request)
		}
	}))
	t.Cleanup(server.Close)
	base, _, secrets := newVersionTestManager(&fakeVersionSource{version: "0.166.0"}, &fakeClock{now: time.Unix(1_800_000_000, 0)})
	store := &cooldownRecordingStore{fakeAccountStore: &fakeAccountStore{items: map[string]domain.CodexAccount{}}}
	manager := New(ctx, store, secrets, "", "test-codex-binary-unavailable")
	manager.detectVersion, manager.clock = base.detectVersion, base.clock
	manager.SetHTTPEndpoints(server.URL+"/oauth/token", server.URL+"/usage", server.URL+"/models")
	addVersionTestAccount(store.fakeAccountStore, secrets, "acct-1")

	if _, err := manager.RefreshAccount(ctx, "acct-1"); err != nil {
		t.Fatal(err)
	}
	if cleared := store.clearedIDs(); len(cleared) != 0 {
		t.Fatalf("exhausted quota cleared cooldowns: %v", cleared)
	}
	mu.Lock()
	allowed, reached = true, false
	mu.Unlock()
	if _, err := manager.RefreshAccount(ctx, "acct-1"); err != nil {
		t.Fatal(err)
	}
	if cleared := store.clearedIDs(); len(cleared) != 1 || cleared[0] != "acct-1" {
		t.Fatalf("available quota cleared=%v", cleared)
	}
}

func TestCodexUsageAvailable(t *testing.T) {
	for _, test := range []struct {
		usage *domain.CodexUsage
		want  bool
	}{
		{nil, false},
		{&domain.CodexUsage{}, false},
		{&domain.CodexUsage{RateLimits: []domain.CodexRateLimit{{ID: "codex", Allowed: true}}}, true},
		{&domain.CodexUsage{RateLimits: []domain.CodexRateLimit{{ID: "codex", Allowed: true, LimitReached: true}}}, false},
		{&domain.CodexUsage{RateLimits: []domain.CodexRateLimit{{ID: "codex", Allowed: false}}}, false},
		{&domain.CodexUsage{RateLimits: []domain.CodexRateLimit{{ID: "code_review", Allowed: true}}}, false},
	} {
		if got := CodexUsageAvailable(test.usage); got != test.want {
			t.Fatalf("CodexUsageAvailable(%#v)=%v, want %v", test.usage, got, test.want)
		}
	}
}
