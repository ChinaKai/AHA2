package httpapi

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestTaskContextLiveInboxProjection(t *testing.T) {
	fixture := newTaskDetailFixture(t, false)
	ctx, task := t.Context(), fixture.task
	at := time.Now().UTC()
	round, _, _, err := fixture.database.EnqueueOwnerMessage(ctx, domain.Message{
		ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "owner", Content: "line one\nline two", CreatedAt: at,
	}, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.UpsertTaskAgent(ctx, domain.TaskAgent{
		TaskID: task.ID, AgentID: "helper", Role: "worker", Status: "idle", RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.EnqueueAgentRoute(ctx, domain.AgentInboxItem{
		ID: domain.NewID("inbox"), TaskID: task.ID, RoundID: round.ID, TargetAgentID: "main", SourceKind: "peer_task_message",
		Content: "Authorization: Bearer test-only-sensitive", Payload: map[string]any{"private": "payload-should-not-appear"}, Status: "pending", CreatedAt: at,
	}); err != nil {
		t.Fatal(err)
	}
	url := fixture.server.URL + "/api/v1/tasks/" + task.ID
	get := func(client *http.Client, path string) (int, []byte) {
		t.Helper()
		response, err := client.Get(url + path)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, body
	}
	code, body := get(fixture.client, "/context")
	var result struct {
		Context struct {
			LiveInbox store.LiveInboxSnapshot `json:"live_inbox"`
		} `json:"context"`
	}
	if err := json.Unmarshal(body, &result); err != nil || code != http.StatusOK {
		t.Fatalf("context status=%d, err=%v", code, err)
	}
	snapshot := result.Context.LiveInbox
	if snapshot.TurnStatus != "idle" || snapshot.Count != 2 || len(snapshot.Items) != 2 ||
		snapshot.Items[0].Preview != "line one line two" || snapshot.Items[0].DeferReason != "no_active_turn" || snapshot.Items[1].Preview != "" ||
		strings.Contains(string(body), "test-only-sensitive") || strings.Contains(string(body), "payload-should-not-appear") {
		t.Fatalf("unexpected context projection: %+v", snapshot)
	}
	// Each Agent reads its own queue, and only its own.
	if _, err := fixture.database.EnqueueAgentRoute(ctx, domain.AgentInboxItem{
		ID: domain.NewID("inbox"), TaskID: task.ID, RoundID: round.ID, TargetAgentID: "helper", SourceKind: "assignment",
		Content: "helper only assignment", Status: "pending", CreatedAt: at,
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/agents/helper/context", "/context?agent_id=helper"} {
		code, body := get(fixture.client, path)
		if err := json.Unmarshal(body, &result); err != nil || code != http.StatusOK {
			t.Fatalf("%s status=%d, err=%v", path, code, err)
		}
		helper := result.Context.LiveInbox
		if helper.Count != 1 || len(helper.Items) != 1 || helper.Items[0].Preview != "helper only assignment" ||
			helper.Items[0].SourceKind != "assignment" || helper.TurnStatus != "idle" || strings.Contains(string(body), "line one line two") {
			t.Fatalf("%s projection: %+v", path, helper)
		}
		if code, body := get(http.DefaultClient, path); code != http.StatusUnauthorized || strings.Contains(string(body), "helper only") {
			t.Fatalf("unauthenticated %s exposed inbox (status=%d)", path, code)
		}
	}
	for _, path := range []string{"/context?agent_id=main", "/agents/main/context"} {
		code, body := get(fixture.client, path)
		if err := json.Unmarshal(body, &result); err != nil || code != http.StatusOK ||
			result.Context.LiveInbox.Count != 2 || strings.Contains(string(body), "helper only") {
			t.Fatalf("%s status=%d, err=%v: %+v", path, code, err, result.Context.LiveInbox)
		}
	}
	// An id that is not an Agent of this Task has no queue to show.
	for _, path := range []string{"/context?agent_id=stranger", "/agents/stranger/context"} {
		if code, body := get(fixture.client, path); strings.Contains(string(body), `"live_inbox"`) {
			t.Fatalf("%s exposed an inbox (status=%d): %s", path, code, body)
		}
	}
	if code, body := get(http.DefaultClient, "/context"); code != http.StatusUnauthorized || strings.Contains(string(body), `"live_inbox"`) {
		t.Fatalf("unauthenticated context exposed inbox (status=%d)", code)
	}
}

func legacyContextMetrics(
	turn domain.Turn,
	sessions []domain.BackendSession,
	turns []domain.Turn,
) map[string]any {
	backend := ""
	var active domain.BackendSession
	var latestSession domain.BackendSession
	for _, session := range sessions {
		latestSession = session
		if session.Status == "active" {
			active = session
			backend = session.Backend
		}
	}
	inputTokens := float64(0)
	uncachedInputTokens := float64(0)
	cachedTokens := float64(0)
	cacheReadTokens := float64(0)
	cacheWriteTokens := float64(0)
	outputTokens := float64(0)
	reasoningTokens := float64(0)
	currentTotal := float64(0)
	historyTotal := float64(0)
	currentIncluded := false
	for _, session := range sessions {
		var usage map[string]any
		_ = json.Unmarshal([]byte(session.ContextUsageJSON), &usage)
		sessionTurns := make([]domain.Turn, 0)
		for _, candidate := range turns {
			if candidate.BackendSessionID == session.ID && len(candidate.Usage) > 0 {
				sessionTurns = append(sessionTurns, candidate)
			}
		}
		usage = backendSessionUsage(session.Backend, sessionTurns, usage)
		isCurrent := active.ID != "" && session.ID == active.ID
		if isCurrent && session.ID == turn.BackendSessionID && len(usage) > 0 {
			currentIncluded = true
		}
		total := usageTotalTokens(usage, session.Backend)
		if isCurrent {
			currentTotal = total
		} else {
			historyTotal += total
		}
		counters := domain.ReadTokenUsage(usage)
		inputTokens += usageNumber(usage, "input_tokens")
		uncachedInputTokens += counters.UncachedInput(session.Backend)
		cacheReadTokens += counters.CacheReadTokens()
		cacheWriteTokens += counters.CacheWrite
		cachedTokens += usageCachedTokens(usage)
		outputTokens += usageNumber(usage, "output_tokens")
		reasoningTokens += usageNumber(usage, "reasoning_output_tokens")
	}
	if !currentIncluded && len(turn.Usage) > 0 && (active.ID != "" || len(sessions) == 0) {
		counters := domain.ReadTokenUsage(turn.Usage)
		currentTotal = usageTotalTokens(turn.Usage, backend)
		inputTokens += usageNumber(turn.Usage, "input_tokens")
		uncachedInputTokens += counters.UncachedInput(backend)
		cacheReadTokens += counters.CacheReadTokens()
		cacheWriteTokens += counters.CacheWrite
		cachedTokens += usageCachedTokens(turn.Usage)
		outputTokens += usageNumber(turn.Usage, "output_tokens")
		reasoningTokens += usageNumber(turn.Usage, "reasoning_output_tokens")
	}
	contextTokens := usageNumber(turn.Usage, "context_tokens")
	contextPercent := turnContextPercent(turn)
	if active.ID == "" && turn.Status.Terminal() {
		contextTokens = 0
		contextPercent = 0
	}
	contextCollected := contextTokens > 0 && usageNumber(turn.Usage, "context_inconsistent") == 0
	sessionStatus := active.Status
	if sessionStatus == "" {
		sessionStatus = latestSession.Status
	}
	return map[string]any{
		"total_tokens":            historyTotal + currentTotal,
		"history_tokens":          historyTotal,
		"current_total_tokens":    currentTotal,
		"input_tokens":            inputTokens,
		"uncached_input_tokens":   uncachedInputTokens,
		"cached_input_tokens":     cachedTokens,
		"cache_read_tokens":       cacheReadTokens,
		"cache_write_tokens":      cacheWriteTokens,
		"output_tokens":           outputTokens,
		"reasoning_output_tokens": reasoningTokens,
		"aha_prompt_chars":        turn.PromptChars,
		"aha_prompt_tokens":       (turn.PromptChars + 3) / 4,
		"context_tokens":          contextTokens,
		"context_window":          turn.ContextWindow,
		"context_percent":         contextPercent,
		"context_collected":       contextCollected,
		"session_size_bytes":      int64(0),
		"session_exists":          false,
		"session_active":          active.ID != "",
		"session_id":              active.ProviderSession,
		"session_status":          sessionStatus,
		"session_count":           len(sessions),
	}
}

func usageCachedTokens(usage map[string]any) float64 {
	cacheRead := usageNumber(usage, "cached_input_tokens")
	if cacheRead <= 0 {
		cacheRead = usageNumber(usage, "cache_read_input_tokens")
	}
	return cacheRead + usageNumber(usage, "cache_creation_input_tokens")
}

func TestAgentContextReadsSessionUsageWithLargeHistory(t *testing.T) {
	var reading atomic.Bool
	var mu sync.Mutex
	var statements []string
	store.SetSQLQueryObserverForTest(func(query string) {
		if reading.Load() {
			mu.Lock()
			statements = append(statements, strings.Join(strings.Fields(query), " "))
			mu.Unlock()
		}
	})
	defer store.SetSQLQueryObserverForTest(nil)
	f := newTaskDetailFixture(t, false)
	ctx, task := t.Context(), f.task
	snapshot, err := f.database.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	at := task.CreatedAt.Add(time.Minute)
	for _, session := range []domain.BackendSession{
		{ID: "history-claude", Backend: "claude", Status: "superseded", ContextUsageJSON: `{"input_tokens":9999}`, CreatedAt: at},
		{ID: "history-codex", Backend: "codex", Status: "reset", ContextUsageJSON: `{"input_tokens":1000,"cached_input_tokens":800,"output_tokens":100}`, CreatedAt: at.Add(time.Minute)},
		{ID: "current-dsh", Backend: "dsh", Status: "active", ContextUsageJSON: `{"input_tokens":90,"output_tokens":13,"total_tokens":151}`, CreatedAt: at.Add(2 * time.Minute)},
	} {
		session.TaskID, session.AgentID, session.WorkspaceID, session.ModelID = task.ID, "main", task.WorkspaceID, snapshot.ModelID
		if err := f.database.UpsertBackendSession(ctx, session); err != nil {
			t.Fatal(err)
		}
	}
	first := lifecycleTestTurn(t, f, task, "main", "usage-setup", "", "", "", at, 0)
	path := filepath.Join(f.database.DataDir(), "aha2.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	const history = 2048
	if _, err := raw.ExecContext(ctx, `WITH RECURSIVE fixture(n) AS (
		SELECT 1 UNION ALL SELECT n+1 FROM fixture WHERE n<?
	)
	INSERT INTO turns(id,task_id,agent_id,sequence,input_message_id,status,backend_session_id,
		runtime_config_snapshot_id,queued_at,usage_json,prompt_snapshot)
	SELECT 'usage-history-'||n,?, CASE WHEN n=? THEN 'sub-001' ELSE 'main' END,?+n,?,'succeeded',
		CASE n%3 WHEN 0 THEN 'history-claude' WHEN 1 THEN 'history-codex' ELSE 'current-dsh' END,?,'',
		CASE n%3 WHEN 0 THEN '{"input_tokens":10,"cache_read_input_tokens":8,"cache_creation_input_tokens":2,"output_tokens":3,"reasoning_output_tokens":1}'
			WHEN 1 THEN '{"input_tokens":50,"cached_input_tokens":30,"output_tokens":3}'
			ELSE '{"input_tokens":5,"output_tokens":4,"total_tokens":50}' END,?
	FROM fixture`, history, task.ID, history, first.Sequence, first.InputMessageID, snapshot.ID, strings.Repeat("p", 4096)); err != nil {
		t.Fatal(err)
	}
	message := domain.Message{ID: "context-latest-message", TaskID: task.ID, Role: "user", Sender: "owner", CreatedAt: at.Add(3 * time.Minute)}
	round := domain.TaskRound{ID: "context-latest-round", TaskID: task.ID, InputMessageID: message.ID, Status: domain.RoundCompleted, CreatedAt: message.CreatedAt}
	_, latest, err := f.database.CreateMessageRoundAndTurn(ctx, message, round, domain.Turn{
		ID: "context-latest", TaskID: task.ID, AgentID: "main", InputMessageID: message.ID, Status: domain.TurnSucceeded,
		RuntimeConfigSnapshotID: snapshot.ID, BackendSessionID: "current-dsh", QueuedAt: message.CreatedAt,
		ContextWindow: 1000, PromptChars: 13, PromptSnapshot: "latest prompt",
		Usage: map[string]any{"input_tokens": 90, "output_tokens": 13, "total_tokens": 151, "context_used_tokens": 233},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `DELETE FROM backend_session_usage; DELETE FROM schema_migrations WHERE version=174`); err != nil {
		t.Fatal(err)
	}
	upgraded, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Close(); err != nil {
		t.Fatal(err)
	}

	all, err := f.database.ListTurns(ctx, task.ID)
	if err != nil || len(all) != history+2 || all[len(all)-1].ID != latest.ID {
		t.Fatalf("legacy fixture has %d turns, err=%v", len(all), err)
	}
	s := &Server{store: f.database}
	s.applyTurnContextUsage(ctx, all)
	latest = all[len(all)-1]
	sessions, err := f.database.ListBackendSessionsForAgent(ctx, task.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"turn_id": latest.ID, "agent_id": latest.AgentID, "prompt": latest.PromptSnapshot,
		"prompt_chars": latest.PromptChars, "context_window": latest.ContextWindow,
		"usage": latest.Usage, "context_percent": turnContextPercent(latest),
		"metrics":    legacyContextMetrics(latest, sessions, all),
		"live_inbox": store.LiveInboxSnapshot{TurnStatus: "idle", Items: []store.LiveInboxPreviewItem{}},
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	get := func(wantRepair bool) {
		t.Helper()
		mu.Lock()
		statements = nil
		mu.Unlock()
		reading.Store(true)
		response, err := f.client.Get(f.server.URL + "/api/v1/tasks/" + task.ID + "/agents/main/context")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var body struct {
			Context json.RawMessage `json:"context"`
			Turns   []domain.Turn   `json:"turns"`
		}
		if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		reading.Store(false)
		if response.StatusCode != http.StatusOK || string(body.Context) != string(wantJSON) {
			t.Fatalf("context status=%d\ngot  %s\nwant %s", response.StatusCode, body.Context, wantJSON)
		}
		if len(body.Turns) != 1 || body.Turns[0].ID != latest.ID {
			t.Fatalf("latest round returned %+v", body.Turns)
		}
		mu.Lock()
		defer mu.Unlock()
		var latestReads, roundReads, summaryReads, repairReads, activeInboxTurnReads, memoryReads, reviewLinks int
		for _, query := range statements {
			if strings.Contains(query, "FROM pet_code_reviews link") {
				reviewLinks++
			}
			switch {
			case strings.Contains(query, "LEFT JOIN backend_session_usage"):
				summaryReads++
			case strings.Contains(query, "FROM turns WHERE round_id=? ORDER BY sequence"):
				roundReads++
			case strings.Contains(query, "FROM turns WHERE task_id=? AND agent_id=? ORDER BY sequence DESC LIMIT 1"):
				latestReads++
			case strings.Contains(query, "FROM turns INDEXED BY idx_turns_session_usage"):
				repairReads++
			case strings.Contains(query, "SELECT id,round_id,inbox_batch_id,status,backend_finished_at FROM turns"):
				activeInboxTurnReads++
			case strings.Contains(query, "FROM turns INDEXED BY idx_memory_finished") && strings.Count(query, "ORDER BY sequence DESC LIMIT 1") == 2 && strings.Count(query, "SELECT id,sequence,status,finished_at FROM turns") == 2:
				memoryReads++
			case strings.Contains(query, "FROM turns "):
				t.Errorf("unexpected turn query: %s", query)
			}
		}
		if reviewLinks != 1 {
			t.Errorf("expected one review link lookup, got %d", reviewLinks)
		}
		if memoryReads != 1 {
			t.Errorf("expected one bounded memory read, got %d", memoryReads)
		}
		if latestReads != 1 || roundReads != 1 || summaryReads == 0 || (repairReads > 0) != wantRepair || activeInboxTurnReads != 1 {
			t.Fatalf("turn reads: latest=%d round=%d summary=%d repair=%d (want repair=%v) inbox=%d", latestReads, roundReads, summaryReads, repairReads, wantRepair, activeInboxTurnReads)
		}
	}
	get(false)
	if _, err := raw.ExecContext(ctx, `DELETE FROM backend_session_usage WHERE backend_session_id='history-claude'`); err != nil {
		t.Fatal(err)
	}
	get(true)
	get(false)
}

func TestContextMetricsCountsRunningAndHistoricalUsageOnce(t *testing.T) {
	sessions := []store.SessionUsage{
		{BackendSession: domain.BackendSession{ID: "old", Status: "reset", Backend: "claude"},
			Counters: domain.TokenUsage{Input: 10}, Total: 10, SourceTurnSequence: sql.NullInt64{Int64: 1, Valid: true}},
		{BackendSession: domain.BackendSession{ID: "current", Status: "active", Backend: "claude"},
			Counters: domain.TokenUsage{Input: 15}, Total: 15, SourceTurnSequence: sql.NullInt64{Int64: 2, Valid: true}},
	}
	turn := domain.Turn{Sequence: 3, Status: domain.TurnRunning, BackendSessionID: "current", Usage: map[string]any{"input_tokens": 20}}
	check := func(want float64) {
		t.Helper()
		got := contextMetrics(turn, sessions, activeContextSession(sessions))
		if got["total_tokens"] != want || got["input_tokens"] != want {
			t.Fatalf("metrics=%v, want %v tokens", got, want)
		}
	}
	check(45)
	// The latest Turn was read before its summary transaction committed.
	sessions[1].Counters.Input, sessions[1].Total = 35, 35
	sessions[1].SourceTurnSequence.Int64 = 3
	check(45)
	// A terminal turn from a rotated session is already in history.
	turn.Sequence, turn.Status, turn.BackendSessionID = 1, domain.TurnSucceeded, "old"
	turn.Usage["input_tokens"] = 10
	check(45)
}

func TestContextMetricsSessionAccountingBoundaries(t *testing.T) {
	const baseline = `{"input_tokens":100}`
	active := store.SessionUsage{
		BackendSession: domain.BackendSession{ID: "current", Status: "active", Backend: "claude", ContextUsageJSON: baseline},
		Counters:       domain.TokenUsage{Input: 100}, Total: 100,
	}
	historical := store.SessionUsage{
		BackendSession: domain.BackendSession{ID: "history", Status: "reset", Backend: "claude", ContextUsageJSON: `{"input_tokens":30}`},
		Counters:       domain.TokenUsage{Input: 30}, Total: 30, SourceTurnSequence: sql.NullInt64{Int64: 1, Valid: true},
	}
	for _, tc := range []struct {
		name, sessionID string
		usage           map[string]any
		current, total  float64
		legacyTotal     float64
	}{
		{"latest turn with no session", "", map[string]any{"input_tokens": 20}, 120, 150, 50},
		{"latest turn with unknown session", "not-registered", map[string]any{"input_tokens": 20}, 120, 150, 50},
		{"latest turn belongs to history", "history", map[string]any{"input_tokens": 30}, 100, 130, 60},
		{"latest turn has a derived gauge only", "current", map[string]any{"context_tokens": 20}, 100, 130, 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn := domain.Turn{Sequence: 2, BackendSessionID: tc.sessionID, Status: domain.TurnSucceeded, Usage: tc.usage}
			summaries := []store.SessionUsage{historical, active}
			metrics := contextMetrics(turn, summaries, activeContextSession(summaries))
			if metrics["history_tokens"] != float64(30) || metrics["current_total_tokens"] != tc.current ||
				metrics["total_tokens"] != tc.total || metrics["input_tokens"] != tc.total {
				t.Fatalf("metrics=%v, want history=30, current=%v, total and input=%v", metrics, tc.current, tc.total)
			}
			legacy := legacyContextMetrics(turn, []domain.BackendSession{historical.BackendSession, active.BackendSession}, []domain.Turn{turn})
			if legacy["total_tokens"] != tc.legacyTotal {
				t.Fatalf("legacy total=%v, want %v", legacy["total_tokens"], tc.legacyTotal)
			}
		})
	}
}
