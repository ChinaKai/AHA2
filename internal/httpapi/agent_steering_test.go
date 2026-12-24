package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// heldExecutor keeps every backend Turn running until the test ends it.
type heldExecutor struct {
	mu       sync.Mutex
	releases map[string]chan error
	started  chan domain.Turn
}

func newHeldExecutor() *heldExecutor {
	return &heldExecutor{releases: map[string]chan error{}, started: make(chan domain.Turn, 16)}
}

func (e *heldExecutor) release(turnID string) chan error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.releases[turnID] == nil {
		e.releases[turnID] = make(chan error, 1)
	}
	return e.releases[turnID]
}

func (e *heldExecutor) Execute(ctx context.Context, request app.ExecutionRequest, _ func(app.ExecutionEvent)) (app.ExecutionResult, error) {
	release := e.release(request.Turn.ID)
	e.started <- request.Turn
	select {
	case err := <-release:
		return app.ExecutionResult{Reply: "sub report"}, err
	case <-ctx.Done():
		return app.ExecutionResult{}, ctx.Err()
	}
}

type steeringHarness struct {
	*coreMCPHarness
	executor *heldExecutor
	owner    *http.Client
	csrf     string
	task     domain.Task
	main     domain.Turn
	token    string
}

func newSteeringHarness(t *testing.T) *steeringHarness {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	database, err := currentSchemaStoreTemplate.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	executor := newHeldExecutor()
	service := app.NewService(database, nil, executor)
	stopServiceTurns(t, service)
	capabilities := agentapi.NewCapabilities()
	server := httptest.NewServer(New(Config{
		Store: database, Auth: authServiceForTest(database), App: service, AgentCapabilities: capabilities,
	}).Handler())
	t.Cleanup(server.Close)
	jar, _ := cookiejar.New(nil)
	owner := &http.Client{Jar: jar}
	h := &steeringHarness{
		coreMCPHarness: &coreMCPHarness{ctx: ctx, dbPath: path, database: database, service: service, caps: capabilities, server: server},
		executor:       executor, owner: owner,
	}
	h.csrf = registerOwner(t, owner, server.URL)
	h.task = collabMCPTask(t, h.coreMCPHarness, "auto", 4)
	h.main = createCoreTurn(t, database, h.task, "main", "batch-steering-main")
	h.token = h.issue(h.task.ID, "main", h.main.ID)
	return h
}

// dispatch sends a real assignment and returns the sub-agent's running Turn.
func (h *steeringHarness) dispatch(t *testing.T, agentID string) domain.Turn {
	t.Helper()
	call := coreMCPCallTool(t, collabMCPURL(h.coreMCPHarness), h.token, "collab_batch_submit", map[string]any{
		"actions":                  []map[string]any{{"agent_id": agentID, "title": agentID, "assignment": "review the change"}},
		"integration_instructions": "integrate",
	})
	if call.Status != http.StatusOK || call.IsError {
		t.Fatalf("dispatch status=%d body=%s", call.Status, call.Text)
	}
	select {
	case turn := <-h.executor.started:
		if turn.AgentID != agentID || turn.RoundID != h.main.RoundID {
			t.Fatalf("started turn=%#v", turn)
		}
		return turn
	case <-time.After(30 * time.Second):
		t.Fatal("sub-agent Turn did not start")
		return domain.Turn{}
	}
}

func (h *steeringHarness) mcpSend(t *testing.T, token, agentID, message string) coreMCPToolCall {
	t.Helper()
	return coreMCPCallTool(t, collabMCPURL(h.coreMCPHarness), token, "collab_message", map[string]any{
		"agent_id": agentID, "message": message,
	})
}

func (h *steeringHarness) httpSend(t *testing.T, token, agentID, message string) (int, map[string]any) {
	t.Helper()
	response := agentRequest(t, h.server.URL+"/api/v1/agent/collaboration/messages", http.MethodPost, token,
		map[string]any{"agent_id": agentID, "message": message})
	body := map[string]any{}
	decodeResponse(t, response, &body)
	return response.StatusCode, body
}

func (h *steeringHarness) context(t *testing.T, agentID string) store.LiveInboxSnapshot {
	t.Helper()
	response := requestJSON(t, h.owner, http.MethodGet, h.server.URL+"/api/v1/tasks/"+h.task.ID+"/agents/"+agentID+"/context", nil, "")
	var result struct {
		Context struct {
			LiveInbox store.LiveInboxSnapshot `json:"live_inbox"`
		} `json:"context"`
	}
	decodeResponse(t, response, &result)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("context status=%d", response.StatusCode)
	}
	return result.Context.LiveInbox
}

type steeringDelivery struct {
	Messages []struct {
		ID         string `json:"id"`
		SourceKind string `json:"source_kind"`
		Content    string `json:"content"`
		Source     struct {
			Kind      string `json:"kind"`
			Authority string `json:"authority"`
		} `json:"source"`
	} `json:"messages"`
	InjectionText string `json:"injection_text"`
}

func (h *steeringHarness) deliver(t *testing.T, token, operation string, payload map[string]any) steeringDelivery {
	t.Helper()
	response := agentRequest(t, h.server.URL+"/api/v1/agent/turn/inbox/"+operation, http.MethodPost, token, payload)
	var result steeringDelivery
	decodeResponse(t, response, &result)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("%s status=%d", operation, response.StatusCode)
	}
	return result
}

func (h *steeringHarness) scalar(t *testing.T, query string, args ...any) string {
	t.Helper()
	database, err := sql.Open("sqlite", h.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var value string
	if err := database.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

// finish ends a held sub-agent Turn and waits until the batch has its result.
func (h *steeringHarness) finish(t *testing.T, turn domain.Turn, outcome error) domain.CollaborationEvent {
	t.Helper()
	h.executor.release(turn.ID) <- outcome
	batchID := h.scalar(t, `SELECT batch_id FROM collaboration_members WHERE child_turn_id=?`, turn.ID)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		progress, err := h.database.CollaborationProgress(h.ctx, batchID, 0)
		if err != nil {
			t.Fatal(err)
		}
		if progress.Complete && len(progress.Results) == 1 {
			return progress.Results[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("batch %s did not complete", batchID)
	return domain.CollaborationEvent{}
}

func TestOwnerAndMainReachRunningSubAgent(t *testing.T) {
	h := newSteeringHarness(t)
	sub := h.dispatch(t, "sub-001")
	subToken := h.issue(h.task.ID, "sub-001", sub.ID)
	mainQueue := h.context(t, "main").Count

	// The Owner writes to the busy sub-agent: the message is queued for its open
	// Turn, shows up in that sub-agent's context, and starts nothing new.
	response := requestJSON(t, h.owner, http.MethodPost, h.server.URL+"/api/v1/tasks/"+h.task.ID+"/agents/sub-001/messages",
		map[string]any{"content": "owner adds: also cover logs"}, h.csrf)
	submitted := map[string]any{}
	decodeResponse(t, response, &submitted)
	if response.StatusCode != http.StatusAccepted || submitted["started"] != false {
		t.Fatalf("owner message status=%d body=%v", response.StatusCode, submitted)
	}
	snapshot := h.context(t, "sub-001")
	if snapshot.TurnStatus != string(domain.TurnRunning) || snapshot.Count != 1 || len(snapshot.Items) != 1 ||
		snapshot.Items[0].SourceKind != "owner_message" || snapshot.Items[0].Preview != "owner adds: also cover logs" ||
		snapshot.Items[0].DeferReason != "" {
		t.Fatalf("sub context after owner message: %+v", snapshot)
	}
	claimed := h.deliver(t, subToken, "claim", map[string]any{"limit": 10})
	if len(claimed.Messages) != 1 || claimed.Messages[0].Source.Authority != "owner" ||
		!strings.Contains(claimed.InjectionText, "owner adds: also cover logs") {
		t.Fatalf("owner claim: %+v", claimed)
	}
	h.deliver(t, subToken, "ack", map[string]any{"message_ids": []string{claimed.Messages[0].ID}, "outcome": "delivered"})

	// Main corrects the same Turn through the MCP tool and the HTTP endpoint.
	call := h.mcpSend(t, h.token, "sub-001", "main via mcp: skip the docs")
	if call.Status != http.StatusOK || call.IsError || !strings.Contains(call.Text, sub.ID) {
		t.Fatalf("collab_message status=%d body=%s", call.Status, call.Text)
	}
	status, body := h.httpSend(t, h.token, "sub-001", "main via http: keep the API stable")
	if status != http.StatusAccepted || body["turn_id"] != sub.ID || body["agent_id"] != "sub-001" || body["message_id"] == "" {
		t.Fatalf("steering status=%d body=%v", status, body)
	}
	snapshot = h.context(t, "sub-001")
	if snapshot.Count != 2 || len(snapshot.Items) != 2 || snapshot.Items[0].SourceKind != domain.MainSteeringSourceKind ||
		snapshot.Items[0].Preview != "main via mcp: skip the docs" || snapshot.Items[1].Preview != "main via http: keep the API stable" {
		t.Fatalf("sub context after steering: %+v", snapshot)
	}
	if got := h.context(t, "main").Count; got != mainQueue {
		t.Fatalf("steering changed Main's queue: %d -> %d", mainQueue, got)
	}
	claimed = h.deliver(t, subToken, "claim", map[string]any{"limit": 10})
	if len(claimed.Messages) != 2 || claimed.Messages[0].SourceKind != domain.MainSteeringSourceKind ||
		claimed.Messages[0].Source.Kind != "agent" || claimed.Messages[0].Source.Authority != "main_agent" ||
		!strings.Contains(claimed.InjectionText, "authority=main_agent") ||
		strings.Contains(claimed.InjectionText, "authority=owner") {
		t.Fatalf("steering claim: %+v", claimed)
	}
	h.deliver(t, subToken, "ack", map[string]any{
		"message_ids": []string{claimed.Messages[0].ID, claimed.Messages[1].ID}, "outcome": "delivered",
	})

	// The same kind of message also arrives through inbox_wait.
	if call = h.mcpSend(t, h.token, "sub-001", "main via wait"); call.IsError {
		t.Fatal(call.Text)
	}
	waited := h.deliver(t, subToken, "wait", map[string]any{"after_cursor": 0, "timeout_seconds": 1})
	if len(waited.Messages) != 1 || waited.Messages[0].Content != "main via wait" || waited.Messages[0].Source.Authority != "main_agent" {
		t.Fatalf("inbox_wait: %+v", waited)
	}

	// One batch, one member, one result: steering adds no bookkeeping.
	if batches := h.scalar(t, `SELECT COUNT(*) FROM collaboration_batches WHERE task_id=?`, h.task.ID); batches != "1" {
		t.Fatalf("batches=%s", batches)
	}
	if members := h.scalar(t, `SELECT COUNT(*) FROM collaboration_members m JOIN collaboration_batches b ON b.id=m.batch_id WHERE b.task_id=?`, h.task.ID); members != "1" {
		t.Fatalf("members=%s", members)
	}
	result := h.finish(t, sub, nil)
	if result.ChildTurnID != sub.ID || !strings.HasSuffix(result.Content, "sub report") {
		t.Fatalf("result=%#v", result)
	}

	// Nothing can be added once the Turn is over, and nothing is left behind.
	call = h.mcpSend(t, h.token, "sub-001", "too late")
	if !call.IsError || !strings.Contains(call.Text, app.ErrCodeSubTurnInactive) {
		t.Fatalf("late collab_message: %+v", call)
	}
	status, body = h.httpSend(t, h.token, "sub-001", "too late")
	if status != http.StatusConflict || body["error"] != app.ErrCodeSubTurnInactive {
		t.Fatalf("late steering status=%d body=%v", status, body)
	}
	if rows := h.scalar(t, `SELECT COUNT(*) FROM agent_inbox WHERE task_id=? AND content='too late'`, h.task.ID); rows != "0" {
		t.Fatalf("refused steering was stored %s times", rows)
	}
}

// A sub-agent Turn that ends without reading Main's message is reported as such
// and is never started again for it, whether it succeeded or failed.
func TestUnreadSteeringStartsNoFurtherTurn(t *testing.T) {
	h := newSteeringHarness(t)
	sub := h.dispatch(t, "sub-001")
	if status, body := h.httpSend(t, h.token, "sub-001", "never read this"); status != http.StatusAccepted {
		t.Fatalf("status=%d body=%v", status, body)
	}
	result := h.finish(t, sub, nil)
	if !strings.Contains(result.Content, "sub report") || !strings.Contains(result.Content, "[AHA] Not delivered") ||
		!strings.Contains(result.Content, "never read this") {
		t.Fatalf("result=%q", result.Content)
	}
	if status := h.scalar(t, `SELECT status FROM agent_inbox WHERE task_id=? AND source_kind=?`, h.task.ID, domain.MainSteeringSourceKind); status != "cancelled" {
		t.Fatalf("steering status=%s", status)
	}

	// Interrupted: no retry, so the message ends with the Turn.
	interrupted := h.dispatch(t, "sub-002")
	if status, body := h.httpSend(t, h.token, "sub-002", "lost with the turn"); status != http.StatusAccepted {
		t.Fatalf("status=%d body=%v", status, body)
	}
	if err := h.service.InterruptTurn(h.ctx, interrupted.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for h.scalar(t, `SELECT status FROM turns WHERE id=?`, interrupted.ID) != string(domain.TurnInterrupted) {
		if time.Now().After(deadline) {
			t.Fatal("sub-002 was not interrupted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Shutdown waits for the Turn goroutines, so any follow-up Turn they were
	// going to start exists by now.
	shutdownServiceTurns(t, h.service)
	for _, agentID := range []string{"sub-001", "sub-002"} {
		if turns := h.scalar(t, `SELECT COUNT(*) FROM turns WHERE task_id=? AND agent_id=?`, h.task.ID, agentID); turns != "1" {
			t.Fatalf("%s turns=%s", agentID, turns)
		}
	}
	if pending := h.scalar(t, `SELECT COUNT(*) FROM agent_inbox WHERE task_id=? AND source_kind=? AND status IN ('pending','claimed','claimed_in_turn')`, h.task.ID, domain.MainSteeringSourceKind); pending != "0" {
		t.Fatalf("open steering rows=%s", pending)
	}
}

// The automatic retry is the same piece of work, so an unread message goes with
// it and the report that follows has nothing missing.
func TestUnreadSteeringFollowsAutomaticRetry(t *testing.T) {
	h := newSteeringHarness(t)
	sub := h.dispatch(t, "sub-001")
	if status, body := h.httpSend(t, h.token, "sub-001", "carry me over"); status != http.StatusAccepted {
		t.Fatalf("status=%d body=%v", status, body)
	}
	h.executor.release(sub.ID) <- errors.New("backend crashed")
	var retry domain.Turn
	select {
	case retry = <-h.executor.started:
	case <-time.After(30 * time.Second):
		t.Fatal("retry Turn did not start")
	}
	if retry.ID == sub.ID || retry.AgentID != "sub-001" || retry.Attempt != 2 {
		t.Fatalf("retry=%#v", retry)
	}
	claimed := h.deliver(t, h.issue(h.task.ID, "sub-001", retry.ID), "claim", map[string]any{"limit": 10})
	if len(claimed.Messages) != 1 || claimed.Messages[0].Content != "carry me over" {
		t.Fatalf("retry claim: %+v", claimed)
	}
	h.deliver(t, h.issue(h.task.ID, "sub-001", retry.ID), "ack", map[string]any{
		"message_ids": []string{claimed.Messages[0].ID}, "outcome": "delivered",
	})
	result := h.finish(t, retry, nil)
	if strings.Contains(result.Content, "[AHA] Not delivered") {
		t.Fatalf("result=%q", result.Content)
	}
}

func TestSteeringRefusals(t *testing.T) {
	h := newSteeringHarness(t)
	sub := h.dispatch(t, "sub-001")
	subToken := h.issue(h.task.ID, "sub-001", sub.ID)

	// Only Main sends.
	if status, body := h.httpSend(t, subToken, "sub-001", "from a sub"); status != http.StatusForbidden {
		t.Fatalf("sub HTTP status=%d body=%v", status, body)
	}
	if call := h.mcpSend(t, subToken, "sub-001", "from a sub"); call.Status != http.StatusForbidden {
		t.Fatalf("sub MCP status=%d body=%s", call.Status, call.Text)
	}

	// Only to a sub-agent of this Task.
	other := collabMCPTask(t, h.coreMCPHarness, "auto", 4)
	if _, err := h.database.UpsertTaskAgent(h.ctx, domain.TaskAgent{
		TaskID: other.ID, AgentID: "sub-009", Role: "sub", Status: "idle",
		RuntimeConfigSnapshotID: other.RuntimeConfigSnapshotID,
	}); err != nil {
		t.Fatal(err)
	}
	for _, agentID := range []string{"sub-009", "main", "sub-404"} {
		status, body := h.httpSend(t, h.token, agentID, "wrong target")
		if status != http.StatusNotFound || body["error"] != app.ErrCodeAgentNotFound {
			t.Fatalf("%s status=%d body=%v", agentID, status, body)
		}
		if call := h.mcpSend(t, h.token, agentID, "wrong target"); !call.IsError || !strings.Contains(call.Text, app.ErrCodeAgentNotFound) {
			t.Fatalf("%s MCP: %+v", agentID, call)
		}
	}
	for _, message := range []string{"  ", strings.Repeat("长", 4001)} {
		if status, body := h.httpSend(t, h.token, "sub-001", message); status != http.StatusBadRequest {
			t.Fatalf("invalid message status=%d body=%v", status, body)
		}
	}

	// A single-Agent Task has nobody to steer.
	single := collabMCPTask(t, h.coreMCPHarness, "single", 1)
	singleMain := createCoreTurn(t, h.database, single, "main", "batch-steering-single")
	singleToken := h.issue(single.ID, "main", singleMain.ID)
	if status, body := h.httpSend(t, singleToken, "sub-001", "single mode"); status != http.StatusForbidden || body["error"] != "collaboration_requires_auto_mode" {
		t.Fatalf("single HTTP status=%d body=%v", status, body)
	}
	if call := h.mcpSend(t, singleToken, "sub-001", "single mode"); call.Status == http.StatusOK && !call.IsError {
		t.Fatalf("single MCP accepted: %+v", call)
	}

	// Finalizing is its own refusal.
	if _, err := h.database.UpsertTaskAgent(h.ctx, domain.TaskAgent{
		TaskID: h.task.ID, AgentID: "sub-002", Role: "sub", Status: "running",
		RuntimeConfigSnapshotID: h.task.RuntimeConfigSnapshotID,
	}); err != nil {
		t.Fatal(err)
	}
	closing, err := h.database.CreateAgentTurn(h.ctx, domain.Turn{
		ID: domain.NewID("turn"), TaskID: h.task.ID, RoundID: h.main.RoundID, AgentID: "sub-002",
		InputMessageID: h.main.InputMessageID, Status: domain.TurnRunning, Attempt: 1, Required: true,
		RuntimeConfigSnapshotID: h.task.RuntimeConfigSnapshotID, InboxBatchID: "batch-steering-finalizing",
		QueuedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	// The backend has finished but the Turn is not settled yet.
	closing.BackendFinishedAt = time.Now().UTC()
	if err := h.database.UpdateTurn(h.ctx, closing, domain.TurnRunning); err != nil {
		t.Fatal(err)
	}
	status, body := h.httpSend(t, h.token, "sub-002", "finalizing")
	if status != http.StatusConflict || body["error"] != app.ErrCodeSubTurnFinalizing || !strings.Contains(body["message"].(string), "收尾") {
		t.Fatalf("finalizing status=%d body=%v", status, body)
	}
	if call := h.mcpSend(t, h.token, "sub-002", "finalizing"); !call.IsError || !strings.Contains(call.Text, app.ErrCodeSubTurnFinalizing) {
		t.Fatalf("finalizing MCP: %+v", call)
	}
	if rows := h.scalar(t, `SELECT COUNT(*) FROM agent_inbox WHERE source_kind=?`, domain.MainSteeringSourceKind); rows != "0" {
		t.Fatalf("refused steering stored %s rows", rows)
	}

	// Main's own Turn has to be open.
	h.finish(t, sub, nil)
	finished := h.main
	finished.Status, finished.FinishedAt = domain.TurnSucceeded, time.Now().UTC()
	if err := h.database.UpdateTurn(h.ctx, finished, domain.TurnRunning); err != nil {
		t.Fatal(err)
	}
	if status, body := h.httpSend(t, h.token, "sub-001", "main is done"); status < 400 {
		t.Fatalf("finished Main status=%d body=%v", status, body)
	}
}
