package httpapi

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

func TestSSHTranscriptIsolationAndSettlement(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX transcript fixture")
	}
	w := domain.Workspace{ID: "first", RootPath: t.TempDir()}
	counts := newTranscriptSSH(t, &w)
	var s Server
	session := domain.BackendSession{ID: "backend", Backend: "claude", ProviderSession: "test", TaskID: "task", AgentID: "main"}
	turn := domain.Turn{ID: "1", Status: domain.TurnRunning}
	read := func() sshTranscript { return s.readSSHTranscript(t.Context(), w, w.RootPath, session, turn) }
	if read().exists {
		t.Fatal("missing transcript reported present")
	}
	root := isolatedClaudeSessionRoot(session, w, w.RootPath)
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	const line = `{"message":{"usage":{"input_tokens":34,"cache_read_input_tokens":5}}}` + "\n"
	if err := os.WriteFile(filepath.Join(root, "test.jsonl"), []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	if read().exists {
		t.Fatal("missing sample was not cached")
	}
	turn.Status = domain.TurnSucceeded
	for _, change := range []func(){
		func() {}, func() { w.ID = "second" }, func() { session.ClaudeAccountID = "other" },
		func() { turn.ID = "2" }, func() { w.SSHCredentialRef = "new" },
		func() { session.AgentID = "other" }, func() { session.TaskID = "other" },
		func() { w.UpdatedAt = time.Now() },
	} {
		before := counts.commands.Load()
		change()
		for range 2 {
			got := read()
			if !got.exists || got.size != int64(len(line)) || got.sample.InputTokens != 39 {
				t.Fatal("incorrect Claude metrics")
			}
		}
		if counts.commands.Load() != before+1 {
			t.Fatal("metrics crossed a scope boundary or were not reused")
		}
	}
	password := w.SSHPassword
	w.SSHPassword = ""
	if read().exists {
		t.Fatal("reused result after credential removal")
	}
	w.SSHPassword = password
	before := counts.commands.Load()
	for _, backend := range []string{"agy", "dsh"} {
		session.Backend = backend
		if read().exists {
			t.Fatal("unexpected transcript")
		}
	}
	if counts.commands.Load() != before {
		t.Fatal("searched unsupported transcripts")
	}
}

func TestSSHTranscriptConcurrentReadsAndExpiry(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var cache sshTranscriptCache
	key := sshTranscriptKey{session: "one"}
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	load := func() sshTranscript {
		if calls.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return sshTranscript{exists: true, size: 10}
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if v := cache.read(ctx, key, load); v.size != 10 {
				t.Error("missing shared result")
			}
		})
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waiter, stop := context.WithTimeout(ctx, 25*time.Millisecond)
	defer stop()
	if cache.read(waiter, key, load).exists || waiter.Err() == nil {
		t.Fatal("waiter did not cancel independently")
	}
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal("duplicate concurrent load")
	}
	cache.reads[key].expires = time.Now().Add(-time.Second)
	if !cache.read(ctx, key, load).exists || calls.Load() != 2 {
		t.Fatal("expired sample was reused")
	}

	key.session = "cancelled"
	leader, abort := context.WithCancel(ctx)
	cache.read(leader, key, func() sshTranscript { abort(); return sshTranscript{} })
	if !cache.read(ctx, key, load).exists {
		t.Fatal("cancellation cached as a miss")
	}
	for i := range 150 {
		key.port = i
		cache.read(ctx, key, load)
	}
	if len(cache.reads) > 128 {
		t.Fatal("cache grew beyond limit")
	}
}

func TestSSHTranscriptWindowsArguments(t *testing.T) {
	r := &workspace.SSHRunner{Platform: "windows/amd64"}
	session := "session ' with spaces"
	cmd := sessionArtifactCommand(r, "work", "root", "isolated", session, true)
	if cmd.Env["AHA2_TRANSCRIPT_SESSION"] != session || cmd.Env["AHA2_TRANSCRIPT_ISOLATED"] != "isolated" ||
		strings.Contains(strings.Join(cmd.Args, " "), session) || !strings.Contains(strings.Join(cmd.Args, " "), "-EncodedCommand") {
		t.Fatal("transcript arguments mixed with PowerShell code")
	}
}

func TestSSHTranscriptOversizedLineKeepsFileMetrics(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX transcript fixture")
	}
	w := domain.Workspace{ID: "fixture", RootPath: t.TempDir()}
	counts := newTranscriptSSH(t, &w)
	session := domain.BackendSession{ID: "backend", Backend: "codex", ProviderSession: "large", TaskID: "task", AgentID: "main"}
	root := filepath.Join(os.Getenv("HOME"), ".codex", "sessions")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	// The earlier, valid usage must not be presented as the latest sample
	// once a subsequent record exceeds the 4 MiB scanner limit.
	const valid = `{"payload":{"type":"token_count","info":{"model_context_window":200,"last_token_usage":{"input_tokens":50}}}}` + "\n"
	data := valid + strings.Repeat("x", 5<<20) + "\n"
	if err := os.WriteFile(filepath.Join(root, "large.jsonl"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	var s Server
	got := s.readSSHTranscript(t.Context(), w, w.RootPath, session, domain.Turn{ID: "1", Status: domain.TurnRunning})
	if !got.exists || got.size != int64(len(data)) || got.sample != (runtimeContextSample{}) {
		t.Fatalf("exists=%v, size=%d (want %d), unexpected usage=%v", got.exists, got.size, len(data), got.sample.InputTokens)
	}
	if counts.commands.Load() != 1 {
		t.Fatal("size required a second read")
	}
}
