package codexaccount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestParseCodexVersion(t *testing.T) {
	cases := []struct {
		name, output, want string
		ok                 bool
	}{
		{"plain", "codex-cli 0.177.3\n", "0.177.3", true},
		{"v prefix", "codex-cli v0.177.3", "0.177.3", true},
		{"surrounding whitespace", "  \r\n\tcodex-cli 0.177.3  \r\n\r\n", "0.177.3", true},
		{"prerelease", "codex-cli 0.178.0-alpha.2\n", "0.178.0-alpha.2", true},
		{"noise around the version line",
			"WARNING: node v20.1.0 is deprecated\nUpdate available: 0.180.0\ncodex-cli 0.177.3\ndone\n", "0.177.3", true},
		{"bare version line", "\n0.177.3\n", "0.177.3", true},
		{"bare v version line", "v0.177.3", "0.177.3", true},
		{"windows crlf", "codex-cli 0.177.3\r\n", "0.177.3", true},
		{"empty", "", "", false},
		{"error text", "'codex' is not recognized as an internal or external command,\r\noperable program or batch file.\r\n", "", false},
		{"version only inside a warning", "WARNING: node v20.1.0 is deprecated\n", "", false},
		{"update notice before the version line",
			"WARNING: codex-cli 0.180.0 is available\ncodex-cli 0.177.3\n", "0.177.3", true},
		{"update notice alone", "WARNING: codex-cli 0.180.0 is available\n", "", false},
		{"labelled line with a suffix", "codex-cli 0.180.0 is available\n", "", false},
		{"not a version", "codex-cli unknown\n", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseCodexVersion(tc.output)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("parseCodexVersion(%q) = %q, %v; want %q, %v", tc.output, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// fakeVersionSource stands in for the local codex binary: tests change what it
// reports to simulate an upgrade or a broken install.
type fakeVersionSource struct {
	mu      sync.Mutex
	version string
	err     error
	calls   atomic.Int32
	// gate, when set, holds every probe until it is closed (a slow codex).
	gate    chan struct{}
	started chan struct{}
}

func (f *fakeVersionSource) set(version string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.version, f.err = version, err
}

func (f *fakeVersionSource) detect(ctx context.Context, _ string) (string, error) {
	f.calls.Add(1)
	f.mu.Lock()
	gate, started := f.gate, f.started
	f.mu.Unlock()
	if started != nil {
		started <- struct{}{}
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.version, f.err
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newVersionTestManager(source *fakeVersionSource, clock *fakeClock) (*Manager, *fakeAccountStore, *fakeSecretStore) {
	store := &fakeAccountStore{items: map[string]domain.CodexAccount{}}
	secrets := &fakeSecretStore{items: map[string]string{}}
	manager := New(context.Background(), store, secrets, "", "test-codex-binary-unavailable")
	manager.detectVersion = source.detect
	manager.clock = clock.Now
	return manager, store, secrets
}

func staleCredentials(account string) string {
	return string(mustJSON(map[string]any{"tokens": map[string]any{
		"access_token": "stale-access-" + account, "refresh_token": "refresh-" + account, "account_id": account,
	}}))
}

type seenVersions struct {
	mu   sync.Mutex
	seen map[string][]string // endpoint -> versions in arrival order
}

func (s *seenVersions) add(endpoint, version string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen[endpoint] = append(s.seen[endpoint], version)
}

func (s *seenVersions) last(endpoint string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.seen[endpoint]
	if len(items) == 0 {
		return ""
	}
	return items[len(items)-1]
}

// versionRecordingServer answers usage, models and token refresh. A stale
// access token gets 401 so that every refresh round also exercises
// requestRefresh. It records the client_version query and the User-Agent.
func versionRecordingServer(t *testing.T, seen *seenVersions) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		userAgent := strings.TrimPrefix(request.Header.Get("User-Agent"), "codex-cli/")
		switch request.URL.Path {
		case "/usage":
			seen.add("usage-ua", userAgent)
			if strings.HasPrefix(request.Header.Get("Authorization"), "Bearer stale-") {
				writer.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{"plan_type": "pro", "rate_limit": map[string]any{"primary_window": map[string]int{"used_percent": 0}}})
		case "/models":
			seen.add("models-ua", userAgent)
			seen.add("models-query", request.URL.Query().Get("client_version"))
			_ = json.NewEncoder(writer).Encode(map[string]any{"models": []map[string]any{
				{"slug": "gpt-6.3-astra", "display_name": "GPT-6.3-Astra", "visibility": "list"},
			}})
		case "/oauth/token":
			seen.add("token-ua", userAgent)
			var payload map[string]string
			_ = json.NewDecoder(request.Body).Decode(&payload)
			account := strings.TrimPrefix(payload["refresh_token"], "refresh-")
			_ = json.NewEncoder(writer).Encode(map[string]string{
				"access_token": "fresh-access-" + account, "refresh_token": "refresh-" + account,
			})
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func addVersionTestAccount(store *fakeAccountStore, secrets *fakeSecretStore, id string) {
	ref := "codex-account:" + id
	store.items[id] = domain.CodexAccount{ID: id, CredentialRef: ref}
	secrets.items[ref] = staleCredentials(id)
}

func TestRefreshAccountSendsUpgradedCodexVersionWithoutRestart(t *testing.T) {
	ctx := context.Background()
	source := &fakeVersionSource{version: "0.166.0"}
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	manager, store, secrets := newVersionTestManager(source, clock)
	seen := &seenVersions{seen: map[string][]string{}}
	server := versionRecordingServer(t, seen)
	manager.SetHTTPEndpoints(server.URL+"/oauth/token", server.URL+"/usage", server.URL+"/models")
	addVersionTestAccount(store, secrets, "acct-1")

	check := func(want string) {
		t.Helper()
		result, err := manager.RefreshAccount(ctx, "acct-1")
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Warnings) != 0 {
			t.Fatalf("refresh warnings: %v", result.Warnings)
		}
		for _, endpoint := range []string{"usage-ua", "token-ua", "models-ua", "models-query"} {
			if got := seen.last(endpoint); got != want {
				t.Fatalf("%s = %q, want %q (all: %v)", endpoint, got, want, seen.seen)
			}
		}
	}
	check("0.166.0")

	// The operator upgrades codex and clicks refresh again; the Manager is
	// not rebuilt.
	source.set("0.177.3", nil)
	clock.Advance(codexVersionProbeTTL)
	secrets.items["codex-account:acct-1"] = staleCredentials("acct-1")
	check("0.177.3")
}

func TestClientVersionKeepsLastKnownVersionWhenProbeFails(t *testing.T) {
	source := &fakeVersionSource{err: errors.New("codex: not found")}
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	manager, _, _ := newVersionTestManager(source, clock)
	ctx := context.Background()

	if got := manager.currentClientVersion(ctx); got != fallbackCodexClientVersion {
		t.Fatalf("never detected: got %q, want fallback %q", got, fallbackCodexClientVersion)
	}

	source.set("0.177.3", nil)
	clock.Advance(codexVersionProbeTTL)
	if got := manager.currentClientVersion(ctx); got != "0.177.3" {
		t.Fatalf("after detection: got %q", got)
	}

	for _, failure := range []struct {
		version string
		err     error
	}{
		{"", context.DeadlineExceeded}, // probe timed out
		{"", errors.New("exit status 1")},
		{"   ", nil}, // ran but reported nothing usable
	} {
		source.set(failure.version, failure.err)
		clock.Advance(codexVersionProbeTTL)
		if got := manager.currentClientVersion(ctx); got != "0.177.3" {
			t.Fatalf("failed probe (%q, %v) replaced the known version with %q", failure.version, failure.err, got)
		}
	}

}

// M1: the probe runs outside the lock. A caller whose ctx ends stops waiting
// for a slow codex at once, while uncancelled callers share that one probe
// and the probe itself is not failed by the cancelled caller.
func TestSlowProbeDoesNotHoldCancelledCallers(t *testing.T) {
	source := &fakeVersionSource{version: "0.166.0"}
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	manager, _, _ := newVersionTestManager(source, clock)
	ctx := context.Background()
	if got := manager.currentClientVersion(ctx); got != "0.166.0" {
		t.Fatalf("initial version %q", got)
	}

	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	source.mu.Lock()
	source.version, source.gate, source.started = "0.177.3", gate, started
	source.mu.Unlock()
	released := false
	defer func() {
		if !released {
			close(gate)
		}
	}()
	clock.Advance(codexVersionProbeTTL)
	before := source.calls.Load()

	const waiters = 8
	results := make(chan string, waiters)
	for range waiters {
		go func() { results <- manager.currentClientVersion(ctx) }()
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("probe did not start")
	}

	// The lock is free while codex runs: a cancelled caller returns the
	// last known version without waiting for the probe.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if got, elapsed := versionWithin(t, manager, cancelled); got != "0.166.0" || elapsed > 200*time.Millisecond {
		t.Fatalf("cancelled caller got %q after %s, want last known 0.166.0 at once", got, elapsed)
	}
	// A caller whose deadline passes mid-wait also gives up promptly.
	short, cancelShort := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancelShort()
	if got, elapsed := versionWithin(t, manager, short); got != "0.166.0" || elapsed > 300*time.Millisecond {
		t.Fatalf("timed-out caller got %q after %s", got, elapsed)
	}
	select {
	case got := <-results:
		t.Fatalf("an uncancelled caller returned %q before the probe finished", got)
	default:
	}

	close(gate)
	released = true
	for range waiters {
		select {
		case got := <-results:
			if got != "0.177.3" {
				t.Fatalf("waiter got %q, want 0.177.3", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("waiter never returned")
		}
	}
	if calls := source.calls.Load() - before; calls != 1 {
		t.Fatalf("concurrent callers started %d probes, want 1 shared probe", calls)
	}
}

// versionWithin calls currentClientVersion but fails instead of hanging when
// the call blocks, e.g. on a lock held by a slow probe.
func versionWithin(t *testing.T, manager *Manager, ctx context.Context) (string, time.Duration) {
	t.Helper()
	start := time.Now()
	result := make(chan string, 1)
	go func() { result <- manager.currentClientVersion(ctx) }()
	select {
	case got := <-result:
		return got, time.Since(start)
	case <-time.After(2 * time.Second):
		t.Fatal("currentClientVersion blocked behind the running probe despite a done ctx")
		return "", 0
	}
}

// A probe cut short by the Manager's own context (AHA shutting down) is not
// a check of the binary, so the next caller probes again.
func TestProbeStoppedByManagerContextIsNotAFailure(t *testing.T) {
	source := &fakeVersionSource{version: "0.177.3"}
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	manager, _, _ := newVersionTestManager(source, clock)
	managerCtx, stop := context.WithCancel(context.Background())
	manager.ctx = managerCtx
	stop()
	if got := manager.currentClientVersion(context.Background()); got != fallbackCodexClientVersion {
		t.Fatalf("stopped manager got %q", got)
	}
	manager.ctx = context.Background()
	if got := manager.currentClientVersion(context.Background()); got != "0.177.3" {
		t.Fatalf("probe after restart got %q, want 0.177.3 without waiting for the TTL", got)
	}
}

func TestClientVersionProbeIsMergedOnlyWithinTTL(t *testing.T) {
	source := &fakeVersionSource{version: "0.177.3"}
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	manager, _, _ := newVersionTestManager(source, clock)
	ctx := context.Background()

	for range 5 {
		manager.currentClientVersion(ctx)
	}
	if calls := source.calls.Load(); calls != 1 {
		t.Fatalf("probes within the TTL = %d, want 1", calls)
	}
	clock.Advance(codexVersionProbeTTL - time.Millisecond)
	manager.currentClientVersion(ctx)
	if calls := source.calls.Load(); calls != 1 {
		t.Fatalf("probes just before the TTL = %d, want 1", calls)
	}
	clock.Advance(time.Millisecond)
	manager.currentClientVersion(ctx)
	if calls := source.calls.Load(); calls != 2 {
		t.Fatalf("probes after the TTL = %d, want 2", calls)
	}
	if codexVersionProbeTTL > 5*time.Second {
		t.Fatalf("probe TTL %s would hide an upgrade from the next refresh click", codexVersionProbeTTL)
	}
}

// Run with -race: many accounts refresh concurrently while the detected
// version changes underneath them.
func TestConcurrentRefreshesReadClientVersionSafely(t *testing.T) {
	ctx := context.Background()
	source := &fakeVersionSource{version: "0.166.0"}
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	manager, store, secrets := newVersionTestManager(source, clock)
	seen := &seenVersions{seen: map[string][]string{}}
	server := versionRecordingServer(t, seen)
	manager.SetHTTPEndpoints(server.URL+"/oauth/token", server.URL+"/usage", server.URL+"/models")
	const accounts = 8
	for i := range accounts {
		addVersionTestAccount(store, secrets, fmt.Sprintf("acct-%d", i))
	}
	// Refreshing rewrites the secret; fakeSecretStore is not safe for
	// concurrent writers, so give each refresh its own locked store.
	locked := &lockedSecretStore{items: secrets.items}
	manager.secrets = locked

	var wg sync.WaitGroup
	for round := range 3 {
		if round == 1 {
			source.set("0.177.3", nil)
		}
		clock.Advance(codexVersionProbeTTL)
		for i := range accounts {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				if _, err := manager.RefreshAccount(ctx, id); err != nil {
					t.Error(err)
				}
			}(fmt.Sprintf("acct-%d", i))
		}
		wg.Wait()
	}
	if got := seen.last("models-query"); got != "0.177.3" {
		t.Fatalf("last models client_version = %q", got)
	}
	if calls := source.calls.Load(); calls > 3 {
		t.Fatalf("concurrent refreshes started %d probes in 3 TTL windows", calls)
	}
}

type lockedSecretStore struct {
	revisions map[string]uint64
	mu        sync.Mutex
	items     map[string]string
}

func (s *lockedSecretStore) PutMany(values map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, value := range values {
		if s.revisions == nil {
			s.revisions = map[string]uint64{}
		}
		s.revisions[key]++
		s.items[key] = value
	}
	return nil
}

func (s *lockedSecretStore) DeleteMany(keys []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, key := range keys {
		if s.revisions == nil {
			s.revisions = map[string]uint64{}
		}
		s.revisions[key]++
		delete(s.items, key)
	}
	return nil
}

func (s *lockedSecretStore) Get(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.items[key]
	return value, ok
}

func TestDetectCodexClientVersionRunsTheBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell scripts as fake codex binaries")
	}
	dir := t.TempDir()
	script := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	ctx := context.Background()

	noisy := script("codex-noisy", `echo "WARNING: node v20.1.0 is deprecated" >&2
printf '\n  codex-cli v0.177.3  \n'`)
	if got, err := detectCodexClientVersion(ctx, noisy); err != nil || got != "0.177.3" {
		t.Fatalf("noisy output: %q, %v", got, err)
	}
	stderrOnly := script("codex-stderr", `echo "codex-cli 0.177.4" >&2`)
	if got, err := detectCodexClientVersion(ctx, stderrOnly); err != nil || got != "0.177.4" {
		t.Fatalf("stderr output: %q, %v", got, err)
	}
	failing := script("codex-failing", `echo "codex-cli 0.177.3"; exit 3`)
	if got, err := detectCodexClientVersion(ctx, failing); err == nil {
		t.Fatalf("non-zero exit accepted version %q", got)
	}
	garbage := script("codex-garbage", `echo "Segmentation fault"`)
	if got, err := detectCodexClientVersion(ctx, garbage); err == nil {
		t.Fatalf("garbage output accepted as %q", got)
	}

	start := time.Now()
	if got, err := detectCodexClientVersion(ctx, "test-codex-binary-unavailable"); err == nil {
		t.Fatalf("missing binary reported %q", got)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("missing binary took %s to fail", elapsed)
	}

	hanging := script("codex-hanging", `sleep 30`)
	cancelled, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	start = time.Now()
	if _, err := detectCodexClientVersion(cancelled, hanging); err == nil {
		t.Fatal("hanging binary reported a version")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("caller cancellation was ignored for %s", elapsed)
	}
}

func TestNewDoesNotProbeTheCodexBinary(t *testing.T) {
	start := time.Now()
	manager := New(context.Background(), &fakeAccountStore{items: map[string]domain.CodexAccount{}},
		&fakeSecretStore{items: map[string]string{}}, "", "test-codex-binary-unavailable")
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("New took %s", elapsed)
	}
	if !manager.versionCheckedAt.IsZero() || manager.codexBinary != "test-codex-binary-unavailable" {
		t.Fatal("New should keep the binary and probe lazily")
	}
}

// S1: a models request reads the version once, so its client_version query
// and User-Agent agree even when the TTL lapses between building the two.
func TestModelsRequestUsesOneVersionForQueryAndUserAgent(t *testing.T) {
	ctx := context.Background()
	var probes atomic.Int32
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	manager, store, secrets := newVersionTestManager(&fakeVersionSource{}, clock)
	manager.detectVersion = func(context.Context, string) (string, error) {
		return fmt.Sprintf("0.177.%d", probes.Add(1)), nil
	}
	// Every clock read jumps a whole TTL: each version lookup re-probes.
	manager.clock = func() time.Time {
		clock.Advance(codexVersionProbeTTL)
		return clock.Now()
	}
	seen := &seenVersions{seen: map[string][]string{}}
	server := versionRecordingServer(t, seen)
	manager.SetHTTPEndpoints(server.URL+"/oauth/token", server.URL+"/usage", server.URL+"/models")
	addVersionTestAccount(store, secrets, "acct-1")
	if _, err := manager.RefreshAccount(ctx, "acct-1"); err != nil {
		t.Fatal(err)
	}
	query, userAgent := seen.last("models-query"), seen.last("models-ua")
	if query == "" || query != userAgent {
		t.Fatalf("models client_version %q != User-Agent %q", query, userAgent)
	}
}

// A probe that succeeds after the Manager context was cancelled must not
// write its result or refresh the check time, but it still clears the
// in-flight probe and releases waiters.
func TestProbeSucceedingAfterManagerCancelDoesNotWriteBack(t *testing.T) {
	source := &fakeVersionSource{version: "0.166.0"}
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	manager, _, _ := newVersionTestManager(source, clock)
	managerCtx, stop := context.WithCancel(context.Background())
	defer stop()
	manager.ctx = managerCtx
	if got := manager.currentClientVersion(context.Background()); got != "0.166.0" {
		t.Fatalf("initial version %q", got)
	}
	manager.versionMu.Lock()
	checkedAt := manager.versionCheckedAt
	manager.versionMu.Unlock()

	started, gate := make(chan struct{}), make(chan struct{})
	// Unlike a real probe this one ignores its ctx and reports success, the
	// way a codex that exits just as AHA stops would.
	manager.detectVersion = func(context.Context, string) (string, error) {
		close(started)
		<-gate
		return "0.177.3", nil
	}
	clock.Advance(codexVersionProbeTTL)
	result := make(chan string, 1)
	go func() { result <- manager.currentClientVersion(context.Background()) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(gate)
		t.Fatal("probe did not start")
	}
	stop()
	close(gate)

	select {
	case got := <-result:
		if got != "0.166.0" {
			t.Fatalf("waiter got %q, want the unchanged 0.166.0", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiter was not released")
	}
	manager.versionMu.Lock()
	defer manager.versionMu.Unlock()
	if manager.clientVersion != "0.166.0" || !manager.versionCheckedAt.Equal(checkedAt) {
		t.Fatalf("cancelled probe wrote back: version=%q checkedAt=%v (was %v)",
			manager.clientVersion, manager.versionCheckedAt, checkedAt)
	}
	if manager.versionProbe != nil {
		t.Fatal("in-flight probe was not cleared")
	}
}

func (s *lockedSecretStore) Revision(key string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revisions[key]
}
func (s *lockedSecretStore) ReplaceIfVersion(key string, rev uint64, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revisions[key] != rev || s.items[key] == "" {
		return context.Canceled
	}
	if s.revisions == nil {
		s.revisions = make(map[string]uint64)
	}
	s.revisions[key]++
	s.items[key] = v
	return nil
}
