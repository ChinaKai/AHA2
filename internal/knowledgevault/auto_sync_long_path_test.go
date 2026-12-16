package knowledgevault

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These cases pin the sync classification to a remote path that is long on
// its own, so they do not depend on how long TMPDIR happens to be. git prints
// "From <remote path>" before its real error; with a path this long the
// error text starts after the 320-rune display cut of GitCommandError.Detail.

const longRemoteTailMarker = "tail-beyond-display-cut"

// longBareRemote creates a bare remote whose absolute path is at least 400
// bytes. segments are placed right after the temp dir, so they land inside
// the displayed (truncated) part of git's "From" line; the tail marker sits
// past the cut and must never reach status, events or saved state.
func longBareRemote(t *testing.T, segments ...string) string {
	t.Helper()
	parts := append([]string{t.TempDir()}, segments...)
	for len(filepath.Join(parts...)) < 400 {
		parts = append(parts, strings.Repeat("p", 60))
	}
	parts = append(parts, longRemoteTailMarker)
	parent := filepath.Join(parts...)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(parent, "remote.git")
	testGitCommand(t, t.TempDir(), "init", "--bare", "-b", "main", remote)
	return remote
}

// newLongPathSyncer is newTestSyncer plus a Recovered counter.
func newLongPathSyncer(t *testing.T, manager *Manager, events *[]SyncEvent, recovered *int) (*Syncer, *testClock) {
	t.Helper()
	clock := newTestClock()
	syncer := NewSyncer(manager, &testAutoSyncSettings{enabled: true}, SyncerConfig{
		Now: clock.Now, QuietPeriod: 30 * time.Second, WriteDebounce: time.Second,
		RemoteInterval: time.Minute, RetryBase: 10 * time.Millisecond, RetryMax: time.Second,
		MaxFailures: 2,
		Emit:        func(event SyncEvent) { *events = append(*events, event) },
		Recovered:   func() { *recovered++ },
	})
	if err := syncer.SetEnabled(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	markPreflightDone(syncer)
	return syncer, clock
}

// assertNoTailBeyondDisplayCut checks the visible status, every event and
// the saved state file for text that only the untruncated git output has.
func assertNoTailBeyondDisplayCut(t *testing.T, syncer *Syncer, events []SyncEvent) {
	t.Helper()
	status := syncer.Status()
	for _, text := range []string{status.LastError, status.ConflictDetail} {
		if strings.Contains(text, longRemoteTailMarker) {
			t.Fatalf("status kept text past the display cut: %q", text)
		}
	}
	for _, event := range events {
		if strings.Contains(event.Detail, longRemoteTailMarker) {
			t.Fatalf("event kept text past the display cut: %+v", event)
		}
	}
	if data, err := os.ReadFile(syncer.statePath()); err == nil && strings.Contains(string(data), longRemoteTailMarker) {
		t.Fatalf("saved sync state kept text past the display cut: %s", data)
	}
}

func TestSyncerLongRemotePathDivergenceConflictsOnceAndRecovers(t *testing.T) {
	for _, tc := range []struct {
		name      string
		adviceOff bool
	}{
		{name: "with_hint"},
		// advice.diverging=false drops the "hint: Diverging branches" lines;
		// git's fatal line alone must still be recognized.
		{name: "advice_diverging_off", adviceOff: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			config, manager := newAutoSyncTestManager(t)
			git := manager.Git()
			remote := longBareRemote(t)
			if _, err := git.SetRemote(ctx, remote, "main"); err != nil {
				t.Fatal(err)
			}
			if tc.adviceOff {
				testGitCommand(t, config.VaultPath, "config", "advice.diverging", "false")
			}
			writeGitTestFile(t, config.VaultPath, "global/general/base.md", "# Base\n")
			if _, err := git.Commit(ctx, "base"); err != nil {
				t.Fatal(err)
			}
			if _, err := git.Push(ctx); err != nil {
				t.Fatal(err)
			}
			clone := cloneRemote(t, remote, "other-writer")
			writeGitTestFile(t, clone, "global/general/remote.md", "# Remote\n")
			testGitCommand(t, clone, "add", "-A")
			testGitCommand(t, clone, "commit", "-m", "remote side")
			testGitCommand(t, clone, "push", "origin", "main")
			writeGitTestFile(t, config.VaultPath, "global/general/local.md", "# Local\n")
			if _, err := git.Commit(ctx, "local side"); err != nil {
				t.Fatal(err)
			}
			localHead := headSHA(t, config.VaultPath)

			// The manual pull shares the classification.
			if _, err := git.Pull(ctx); !errors.Is(err, ErrGitDiverged) {
				t.Fatalf("manual pull error = %v, want ErrGitDiverged", err)
			}

			var events []SyncEvent
			recovered := 0
			syncer, clock := newLongPathSyncer(t, manager, &events, &recovered)
			syncer.RunOnce(ctx)
			if len(events) != 1 || events[0].Kind != SyncEventConflict {
				t.Fatalf("events = %+v, want one conflict", events)
			}
			status := syncer.Status()
			if !status.Paused || !status.Conflict || status.PauseReason != "conflict" {
				t.Fatalf("expected a conflict pause: %+v", status)
			}
			if recovered != 0 {
				t.Fatalf("conflict cycle reported recovery %d times", recovered)
			}
			if head := headSHA(t, config.VaultPath); head != localHead {
				t.Fatalf("conflict handling moved local HEAD: %s -> %s", localHead, head)
			}

			// The same pair pauses again but does not notify twice.
			syncer.ResetPause()
			syncer.RunOnce(ctx)
			if len(events) != 1 {
				t.Fatalf("same conflict pair emitted another event: %+v", events)
			}
			if status := syncer.Status(); !status.Paused || !status.Conflict || status.PauseReason != "conflict" {
				t.Fatalf("unchanged divergence did not pause again: %+v", status)
			}
			assertNoTailBeyondDisplayCut(t, syncer, events)

			// The owner resolves the divergence outside AHA2; the next cycle
			// syncs and reports recovery.
			testGitCommand(t, config.VaultPath, "fetch", "origin", "main")
			testGitCommand(t, config.VaultPath, "merge", "--no-edit", "origin/main")
			syncer.ResetPause()
			clock.Advance(time.Minute)
			syncer.RunOnce(ctx)
			status = syncer.Status()
			if status.Paused || status.Conflict || status.LastError != "" {
				t.Fatalf("sync did not recover: %+v", status)
			}
			if recovered == 0 {
				t.Fatal("successful sync did not report recovery")
			}
			if remoteHead, head := testGitCommand(t, remote, "rev-parse", "refs/heads/main"), headSHA(t, config.VaultPath); remoteHead != head {
				t.Fatalf("recovered sync did not push the merge: remote=%s local=%s", remoteHead, head)
			}
			if len(events) != 1 {
				t.Fatalf("recovery emitted events: %+v", events)
			}
		})
	}
}

func TestSyncerLongRemotePathBlockedPullStillPushes(t *testing.T) {
	ctx := context.Background()
	config, manager := newAutoSyncTestManager(t)
	git := manager.Git()
	remote := longBareRemote(t)
	if _, err := git.SetRemote(ctx, remote, "main"); err != nil {
		t.Fatal(err)
	}
	writeGitTestFile(t, config.VaultPath, "global/general/base.md", "# Base\n")
	if _, err := git.Commit(ctx, "base"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Push(ctx); err != nil {
		t.Fatal(err)
	}
	writeGitTestFile(t, config.VaultPath, "global/general/local.md", "# Local\n")
	if _, err := git.Commit(ctx, "local commit"); err != nil {
		t.Fatal(err)
	}
	localHead := headSHA(t, config.VaultPath)
	// An untracked local file that auto-commit refuses.
	writeGitTestFile(t, config.VaultPath, ".env", "TOKEN=secret\n")

	var events []SyncEvent
	recovered := 0
	syncer, clock := newLongPathSyncer(t, manager, &events, &recovered)
	syncer.RunOnce(ctx)
	if remoteHead := testGitCommand(t, remote, "rev-parse", "refs/heads/main"); remoteHead != localHead {
		t.Fatalf("blocked file prevented pushing local commits: remote=%s local=%s", remoteHead, localHead)
	}
	if status := syncer.Status(); status.Paused || status.Blocked != 1 || status.LastSyncAt == "" || status.LastError != "" {
		t.Fatalf("unexpected status after blocked-file push: %+v", status)
	}

	// A remote commit that adds the same path: git refuses to overwrite the
	// local file. That is a retryable local block, not a remote failure.
	clone := cloneRemote(t, remote, "remote-writer")
	writeGitTestFile(t, clone, ".env", "REMOTE=1\n")
	testGitCommand(t, clone, "add", "-f", ".env")
	testGitCommand(t, clone, "commit", "-m", "remote env")
	testGitCommand(t, clone, "push", "origin", "main")
	remoteHead := testGitCommand(t, remote, "rev-parse", "refs/heads/main")
	clock.Advance(time.Minute)
	syncer.RunOnce(ctx)

	status := syncer.Status()
	if status.Paused || status.Conflict || status.Failures != 0 {
		t.Fatalf("safe pull refusal paused or failed the syncer: %+v", status)
	}
	if !strings.HasPrefix(status.LastError, "拉取被本地文件阻止") {
		t.Fatalf("safe pull refusal was not reported as blocked: %+v", status)
	}
	if len(events) != 0 {
		t.Fatalf("safe pull refusal emitted events: %+v", events)
	}
	if head := headSHA(t, config.VaultPath); head != localHead {
		t.Fatalf("safe pull refusal moved local HEAD: %s -> %s", localHead, head)
	}
	if data, err := os.ReadFile(filepath.Join(config.VaultPath, ".env")); err != nil || string(data) != "TOKEN=secret\n" {
		t.Fatalf("pull touched the blocked local file: %q, %v", data, err)
	}
	if after := testGitCommand(t, remote, "rev-parse", "refs/heads/main"); after != remoteHead {
		t.Fatalf("remote moved: %s -> %s", remoteHead, after)
	}
	if recovered == 0 {
		t.Fatal("first successful push did not report recovery")
	}
	assertNoTailBeyondDisplayCut(t, syncer, events)
}

// A plain pull failure behind the same long remote path must stay
// pull_failed: it is neither a divergence nor a blocked worktree, and its
// display text stays capped. Remote paths cannot contain spaces, so paths
// that spell git's phrases are covered by
// TestClassifyGitFailureReadsGitMessagesNotPaths.
func TestSyncerPlainPullFailureWithLongRemotePathStaysPullFailed(t *testing.T) {
	ctx := context.Background()
	config, manager := newAutoSyncTestManager(t)
	git := manager.Git()
	remote := longBareRemote(t, "Not-possible-to-fast-forward", "diverging-branches", "would-be-overwritten")
	if _, err := git.SetRemote(ctx, remote, "main"); err != nil {
		t.Fatal(err)
	}
	writeGitTestFile(t, config.VaultPath, "global/general/base.md", "# Base\n")
	if _, err := git.Commit(ctx, "base"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Push(ctx); err != nil {
		t.Fatal(err)
	}
	writeGitTestFile(t, config.VaultPath, "global/general/local.md", "# Local\n")
	if _, err := git.Commit(ctx, "local commit"); err != nil {
		t.Fatal(err)
	}
	localHead := headSHA(t, config.VaultPath)
	// The remote disappears: git fails with "'<path>' does not appear to be
	// a git repository".
	if err := os.RemoveAll(filepath.Dir(remote)); err != nil {
		t.Fatal(err)
	}

	if _, err := git.Pull(ctx); err == nil || errors.Is(err, ErrGitDiverged) || errors.Is(err, ErrGitRemoteBranchMissing) {
		t.Fatalf("manual pull error = %v, want a plain git failure", err)
	}

	var events []SyncEvent
	recovered := 0
	syncer, clock := newLongPathSyncer(t, manager, &events, &recovered)
	syncer.RunOnce(ctx)
	status := syncer.Status()
	if status.Conflict || status.Paused || status.Failures != 1 {
		t.Fatalf("plain pull failure was misclassified: %+v", status)
	}
	if !strings.HasPrefix(status.LastError, "pull_failed: git pull 失败：") {
		t.Fatalf("plain pull failure was not reported as pull_failed: %+v", status)
	}
	// Display stays bounded: the git detail keeps its 320-rune cap.
	if limit := len([]rune("pull_failed: git pull 失败：")) + 321; len([]rune(status.LastError)) > limit {
		t.Fatalf("pull error is %d runes, want at most %d", len([]rune(status.LastError)), limit)
	}
	if len(events) != 0 {
		t.Fatalf("first plain pull failure emitted events: %+v", events)
	}

	// The second failure pauses through the normal backoff, still without a
	// conflict.
	clock.Advance(time.Minute)
	syncer.RunOnce(ctx)
	status = syncer.Status()
	if !status.Paused || status.Conflict || status.PauseReason != "pull_failed" {
		t.Fatalf("repeated plain pull failure did not pause as pull_failed: %+v", status)
	}
	if len(events) != 1 || events[0].Kind != SyncEventPaused {
		t.Fatalf("events = %+v, want one paused event", events)
	}
	if recovered != 0 {
		t.Fatalf("failing sync reported recovery %d times", recovered)
	}
	if head := headSHA(t, config.VaultPath); head != localHead {
		t.Fatalf("plain pull failure moved local HEAD: %s -> %s", localHead, head)
	}
	assertNoTailBeyondDisplayCut(t, syncer, events)
}
