package knowledgevault

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ChinaKai/AHA2/internal/store"
)

func TestVaultHelpedBackfillAndLiveFeedbackSurviveRestartAndLogEviction(t *testing.T) {
	manager, config, ctx := newWriteTestManager(t)
	path := filepath.Join(config.DataDir, "helped.db")
	database, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	entry, err := manager.WriteKnowledge(ctx, writeTestCreate("历史反馈测试条目"))
	if err != nil {
		t.Fatal(err)
	}
	request := FeedbackRequest{
		EntryID: entry.ID, Scope: entry.Scope, ProjectID: entry.ProjectID,
		Kind: FeedbackHelped, SourceTask: "task-history", IdempotencyKey: "history",
	}
	for _, key := range []string{"history", "", ""} {
		request.IdempotencyKey = key
		if _, err := manager.KnowledgeFeedback(ctx, request); err != nil {
			t.Fatal(err)
		}
	}
	body := writeTestFile(t, config, entry.Path)
	logBefore := writeTestFile(t, config, agentStateRelative)
	var autoCommits atomic.Int32
	manager.SetAutoCommitRequester(func() { autoCommits.Add(1) })
	manager.SetHelpedStore(database)
	assertCount := func(want int) {
		t.Helper()
		if got, err := database.VaultHelpedCount(ctx, entry.ID); err != nil || got != want {
			t.Fatalf("helped count = %d, %v; want %d", got, err, want)
		}
	}
	assertCount(3)
	request.IdempotencyKey = "history"
	if result, err := manager.KnowledgeFeedback(ctx, request); err != nil || !result.IdempotentReplay {
		t.Fatalf("historical replay = %+v, %v", result, err)
	}
	request.IdempotencyKey = "live"
	var callers sync.WaitGroup
	var fresh atomic.Int32
	for range 8 {
		callers.Go(func() {
			result, err := manager.KnowledgeFeedback(ctx, request)
			if err != nil {
				t.Error(err)
			} else if !result.IdempotentReplay {
				fresh.Add(1)
			}
		})
	}
	callers.Wait()
	if fresh.Load() != 1 {
		t.Fatalf("fresh writes = %d, want 1", fresh.Load())
	}
	assertCount(4)
	if writeTestFile(t, config, entry.Path) != body || writeTestFile(t, config, agentStateRelative) != logBefore || autoCommits.Load() != 0 {
		t.Fatal("helped changed the document, feedback log, or auto-commit state")
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := NewManager(config)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopened.SetHelpedStore(database)
	if err := reopened.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	assertCount(4)
	// Evict all historical helped records using a full non-helped log.
	filler := agentWriteState{Feedback: make([]agentFeedbackRecord, maxAgentRecords)}
	for i := range filler.Feedback {
		filler.Feedback[i].Result.Kind = FeedbackStale
	}
	raw, err := json.Marshal(filler)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reopened.agentStatePath(), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"history", "live"} {
		request.IdempotencyKey = key
		if result, err := reopened.KnowledgeFeedback(ctx, request); err != nil || !result.IdempotentReplay || result.ID != entry.ID {
			t.Fatalf("replay after log eviction = %+v, %v", result, err)
		}
	}
	assertCount(4)
	request.SourceTask = "another-task"
	if result, err := reopened.KnowledgeFeedback(ctx, request); err != nil || result.IdempotentReplay {
		t.Fatalf("another task's vote = %+v, %v", result, err)
	}
	assertCount(5)
}

func TestVaultHelpedBackfillToleratesMissingEmptyAndMalformedHistory(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  []byte
		done bool
	}{
		{name: "missing", done: true},
		{name: "empty", raw: []byte(" \n"), done: true},
		{name: "malformed", raw: []byte("{"), done: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager, config, ctx := newWriteTestManager(t)
			entry, err := manager.WriteKnowledge(ctx, writeTestCreate("降级后仍能计数"))
			if err != nil {
				t.Fatal(err)
			}
			path := manager.agentStatePath()
			if tc.raw == nil {
				err = os.Remove(path)
			} else {
				err = os.WriteFile(path, tc.raw, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			database, err := store.Open(ctx, filepath.Join(config.DataDir, "helped.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			manager.SetHelpedStore(database)
			if done, err := database.VaultHelpedBackfilled(ctx); err != nil || done != tc.done {
				t.Fatalf("backfill complete = %v, %v; want %v", done, err, tc.done)
			}
			request := FeedbackRequest{EntryID: entry.ID, Scope: entry.Scope, ProjectID: entry.ProjectID, Kind: FeedbackHelped, IdempotencyKey: "works"}
			if _, err := manager.KnowledgeFeedback(ctx, request); err != nil {
				t.Fatal(err)
			}
			if got, err := database.VaultHelpedCount(ctx, entry.ID); err != nil || got != 1 {
				t.Fatalf("helped count = %d, %v", got, err)
			}
			raw, err := os.ReadFile(path)
			if tc.raw == nil && !os.IsNotExist(err) || tc.raw != nil && (err != nil || !bytes.Equal(tc.raw, raw)) {
				t.Fatalf("feedback history changed: %q, %v", raw, err)
			}
		})
	}
}
