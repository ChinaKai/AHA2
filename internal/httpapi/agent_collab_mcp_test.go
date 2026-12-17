package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
)

func collabMCPURL(h *coreMCPHarness) string {
	return h.server.URL + "/api/v1/agent/collab/mcp"
}

// collabMCPTask creates an ordinary Task and switches it to the requested
// collaboration mode. createHardwareAPITask supplies the Project, Workspace,
// env group and model the rest of the harness expects.
func collabMCPTask(t *testing.T, h *coreMCPHarness, mode string, maxAgents int) domain.Task {
	t.Helper()
	task := createHardwareAPITask(t, h.database)
	updated, err := h.service.UpdateTaskCollaboration(h.ctx, task.ID, mode, maxAgents)
	if err != nil {
		t.Fatal(err)
	}
	return updated
}

func TestAgentCollabMCPRequiresCapabilityAndDomainGate(t *testing.T) {
	h := newCoreMCPHarness(t)
	task := collabMCPTask(t, h, "auto", 4)
	turn := createCoreTurn(t, h.database, task, "main", "batch-collab-auth")
	token := h.issue(task.ID, "main", turn.ID)
	url := collabMCPURL(h)

	response := agentRequest(t, url, http.MethodPost, "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
	})
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous initialize status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()

	response = agentRequest(t, url, http.MethodPost, "not-a-real-token", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
	})
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("invalid capability status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()

	missingTurnToken := h.issue(task.ID, "main", "turn-does-not-exist")
	response = agentRequest(t, url, http.MethodPost, missingTurnToken, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
	})
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("missing turn status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()

	otherTask := collabMCPTask(t, h, "auto", 4)
	otherTurn := createCoreTurn(t, h.database, otherTask, "main", "batch-collab-other-task")
	mismatchedToken := h.issue(task.ID, "main", otherTurn.ID)
	response = agentRequest(t, url, http.MethodPost, mismatchedToken, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
	})
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("other-task turn status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()

	response = agentRequest(t, url, http.MethodPost, token, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "initialize",
	})
	var initialized struct {
		Result struct {
			ServerInfo struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	decodeResponse(t, response, &initialized)
	if response.StatusCode != http.StatusOK || initialized.Result.ServerInfo.Name != "aha2-collab" {
		t.Fatalf("initialize status=%d payload=%#v", response.StatusCode, initialized)
	}

	status, names, schemas := coreMCPToolsList(t, url, token)
	want := app.CollabMCPToolNames()
	if status != http.StatusOK || len(names) != len(want) {
		t.Fatalf("tools/list status=%d names=%#v want=%#v", status, names, want)
	}
	for index, name := range want {
		if names[index] != name {
			t.Fatalf("tools/list names=%#v want=%#v", names, want)
		}
		schema, ok := schemas[name]
		if !ok || schema["additionalProperties"] != false {
			t.Fatalf("tool %s schema=%#v", name, schema)
		}
	}
	submitSchema := schemas["collab_batch_submit"]
	actions, _ := submitSchema["properties"].(map[string]any)["actions"].(map[string]any)
	item, _ := actions["items"].(map[string]any)
	if item["additionalProperties"] != false {
		t.Fatalf("action schema accepts unknown fields: %#v", item)
	}
	required, _ := item["required"].([]any)
	if len(required) != 3 {
		t.Fatalf("action required fields=%#v", required)
	}
	configSchema := schemas["collab_agent_config"]
	configFields := configSchema["properties"].(map[string]any)
	allowed := []string{"agent_id", "backend", "model_source", "model_id", "wire_model",
		"codex_account_id", "agy_account_id", "claude_account_id", "account_mode",
		"reasoning_effort", "fast_mode", "inherit_main"}
	if len(configFields) != len(allowed) {
		t.Fatalf("unexpected config fields: %#v", configFields)
	}
	for _, name := range allowed {
		if _, ok := configFields[name]; !ok {
			t.Errorf("config schema missing %s", name)
		}
	}

	for _, header := range []string{"Forwarded", "X-Forwarded-For", "X-Real-IP", "X-Forwarded-Host", "X-Forwarded-Proto"} {
		request, err := http.NewRequest(http.MethodPost, url,
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(header, "203.0.113.9")
		response, err = http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusForbidden {
			t.Fatalf("%s status=%d body=%s", header, response.StatusCode, readBody(t, response))
		}
		response.Body.Close()
	}

	oversized := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":"` +
		strings.Repeat("x", int(agentCollabMCPMaxRequestBytes)+1024) + `"}`)
	response = agentRequestRaw(t, url, http.MethodPost, token, oversized)
	if response.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()

	response = agentRequestRaw(t, url, http.MethodPost, token, []byte(`null`))
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("null body status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()
}

// TestAgentCollabMCPRejectsSingleModeAndNonMain proves the refusal is
// server-side, not just hidden tools: a single-agent Task and a non-Main Turn
// both fail initialize and tools/call, and the shared HTTP submit endpoint
// refuses the single-agent Task with the same classification.
func TestAgentCollabMCPRejectsSingleModeAndNonMain(t *testing.T) {
	h := newCoreMCPHarness(t)
	url := collabMCPURL(h)

	single := createHardwareAPITask(t, h.database)
	singleTurn := createCoreTurn(t, h.database, single, "main", "batch-collab-single")
	singleToken := h.issue(single.ID, "main", singleTurn.ID)
	if call := coreMCPCallTool(t, url, singleToken, "collab_batch_submit", map[string]any{
		"actions": []map[string]any{{
			"agent_id": "sub-001", "title": "Worker", "assignment": "work",
		}},
		"integration_instructions": "integrate",
	}); call.Status != http.StatusForbidden {
		t.Fatalf("single-mode MCP submit payload=%#v", call)
	}
	response := agentRequest(t, url, http.MethodPost, singleToken, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
	})
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("single-mode initialize status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()

	response = agentRequest(t, h.server.URL+"/api/v1/agent/collaboration/batches", http.MethodPost, singleToken, map[string]any{
		"actions": []map[string]any{{"agent_id": "sub-001", "title": "Worker", "assignment": "work"}},
	})
	var rejected struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	decodeResponse(t, response, &rejected)
	if response.StatusCode != http.StatusForbidden || rejected.OK || rejected.Error != "collaboration_requires_auto_mode" {
		t.Fatalf("single-mode HTTP submit=%d %#v", response.StatusCode, rejected)
	}

	auto := collabMCPTask(t, h, "auto", 4)
	subTurn := createCoreTurn(t, h.database, auto, "sub-001", "batch-collab-non-main")
	subToken := h.issue(auto.ID, "sub-001", subTurn.ID)
	if call := coreMCPCallTool(t, url, subToken, "collab_batch_submit", map[string]any{
		"actions": []map[string]any{{
			"agent_id": "sub-002", "title": "Worker", "assignment": "work",
		}},
		"integration_instructions": "integrate",
	}); call.Status != http.StatusForbidden {
		t.Fatalf("non-main submit payload=%#v", call)
	}
	if call := coreMCPCallTool(t, url, subToken, "collab_batch_wait", map[string]any{
		"batch_id": "batch-collab-non-main",
	}); call.Status != http.StatusForbidden {
		t.Fatalf("non-main wait payload=%#v", call)
	}
	for _, token := range []string{singleToken, subToken} {
		if call := coreMCPCallTool(t, url, token, "collab_agent_config", map[string]any{
			"agent_id": "sub-001", "reasoning_effort": "high",
		}); call.Status != http.StatusForbidden {
			t.Fatalf("config bypassed collaboration gate: %#v", call)
		}
	}
	response = agentRequest(t, url, http.MethodPost, subToken, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
	})
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("non-main initialize status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()
}

func TestAgentCollabMCPConfigEditsOnlyAnIdleLocalSub(t *testing.T) {
	h := newCoreMCPHarness(t)
	task := collabMCPTask(t, h, "auto", 4)
	foreign := collabMCPTask(t, h, "auto", 4)
	main := createCoreTurn(t, h.database, task, "main", "config-main")
	seedConfigTestAgent(t, h, task, "sub-001", "sub")
	sub := domain.Turn{
		ID: domain.NewID("turn"), TaskID: task.ID, RoundID: main.RoundID, ParentTurnID: main.ID,
		AgentID: "sub-001", InputMessageID: main.InputMessageID, Sequence: 2, Status: domain.TurnRunning,
		RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, Attempt: 1, Required: true, QueuedAt: time.Now().UTC(),
	}
	if err := h.database.CreateTurn(h.ctx, sub); err != nil {
		t.Fatal(err)
	}
	foreignSub := createCoreTurn(t, h.database, foreign, "sub-foreign", "config-foreign")
	seedConfigTestAgent(t, h, task, "non-sub", "main")
	token := h.issue(task.ID, "main", main.ID)
	url := collabMCPURL(h)

	for _, tc := range []struct {
		name string
		args map[string]any
		code string
	}{
		{"main", map[string]any{"agent_id": "main"}, app.ErrCodeAgentRoleInvalid},
		{"non-sub", map[string]any{"agent_id": "non-sub"}, app.ErrCodeAgentRoleInvalid},
		{"unknown", map[string]any{"agent_id": "absent"}, app.ErrCodeAgentNotFound},
		{"foreign ID", map[string]any{"agent_id": foreignSub.AgentID}, app.ErrCodeAgentNotFound},
		{"cross-task field", map[string]any{"agent_id": foreignSub.AgentID, "task_id": foreign.ID}, "invalid_arguments"},
		{"missing ID", map[string]any{"reasoning_effort": "high"}, "invalid_arguments"},
		{"filesystem", map[string]any{"agent_id": sub.AgentID, "filesystem": "danger-full-access"}, "invalid_arguments"},
		{"approval", map[string]any{"agent_id": sub.AgentID, "approval": "auto"}, "invalid_arguments"},
		{"proxy", map[string]any{"agent_id": sub.AgentID, "proxy_enabled": true}, "invalid_arguments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := coreMCPCallTool(t, url, token, "collab_agent_config", tc.args)
			if call.Status != http.StatusOK || !call.IsError || !strings.HasPrefix(call.Text, tc.code+":") {
				t.Fatalf("wanted %s, got %#v", tc.code, call)
			}
		})
	}

	base, err := h.database.RuntimeSnapshot(h.ctx, sub.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	model, err := h.database.Model(h.ctx, base.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	model.ID, model.WireModel = "model-config-target", "stub-config-target"
	if err := h.database.UpsertModel(h.ctx, model); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"agent_id": sub.AgentID, "model_id": model.ID, "reasoning_effort": "high", "fast_mode": true}
	response := agentRequest(t, url, http.MethodPost, token, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "collab_agent_config", "arguments": args},
	})
	var conflict struct {
		Error string `json:"error"`
	}
	decodeResponse(t, response, &conflict)
	if response.StatusCode != http.StatusConflict || conflict.Error != app.ErrCodeAgentTurnActive {
		t.Fatalf("active sub status=%d error=%q", response.StatusCode, conflict.Error)
	}
	before, err := h.database.TaskAgent(h.ctx, task.ID, sub.AgentID)
	if err != nil || before.RuntimeConfigSnapshotID != base.ID || !before.InheritMain {
		t.Fatalf("rejected requests changed the sub: %#v err=%v", before, err)
	}
	sub, err = h.database.Turn(h.ctx, sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	sub.Status, sub.FinishedAt = domain.TurnSucceeded, time.Now().UTC()
	if err := h.database.UpdateTurn(h.ctx, sub, domain.TurnRunning); err != nil {
		t.Fatal(err)
	}
	badModel := map[string]any{"agent_id": sub.AgentID, "model_id": model.ID, "model_source": "bogus"}
	if call := coreMCPCallTool(t, url, token, "collab_agent_config", badModel); !call.IsError || !strings.HasPrefix(call.Text, app.ErrCodeModelSourceInvalid+":") {
		t.Fatalf("invalid model source accepted: %#v", call)
	}
	call := coreMCPCallTool(t, url, token, "collab_agent_config", args)
	var result map[string]any
	if err := json.Unmarshal([]byte(call.Text), &result); err != nil || call.IsError ||
		len(result) != 7 || result["agent_id"] != sub.AgentID || result["model_id"] != model.ID ||
		result["wire_model"] != model.WireModel || result["model_source"] != domain.ModelSourceProvider ||
		result["backend"] != model.Backend || result["reasoning_effort"] != "high" || result["fast_mode"] != true {
		t.Fatalf("unexpected config result: %#v err=%v", call, err)
	}
	after, err := h.database.TaskAgent(h.ctx, task.ID, sub.AgentID)
	if err != nil || after.InheritMain || after.RuntimeConfigSnapshotID == base.ID {
		t.Fatalf("requested sub config not saved: %#v err=%v", after, err)
	}
	frozen, err := h.database.Turn(h.ctx, sub.ID)
	if err != nil || frozen.RuntimeConfigSnapshotID != base.ID {
		t.Fatalf("finished Turn snapshot changed: %#v err=%v", frozen, err)
	}
	for _, target := range []domain.Turn{main, foreignSub} {
		unchanged, err := h.database.TaskAgent(h.ctx, target.TaskID, target.AgentID)
		if err != nil || unchanged.RuntimeConfigSnapshotID != target.RuntimeConfigSnapshotID {
			t.Fatalf("unrelated agent changed: %#v err=%v", unchanged, err)
		}
	}

	audit := waitForCollabMCPAudit(t, h.dbPath, "collab_agent_config")
	var record struct {
		AgentID  string                        `json:"agent_id"`
		Previous app.AgentRuntimeConfigSummary `json:"previous"`
		Current  app.AgentRuntimeConfigSummary `json:"current"`
	}
	if err := json.Unmarshal([]byte(audit), &record); err != nil || record.AgentID != sub.AgentID ||
		record.Previous.ModelID != base.ModelID || record.Current.ModelID != model.ID ||
		record.Previous.FastMode == nil || *record.Previous.FastMode ||
		record.Current.ReasoningEffort != "high" || record.Current.FastMode == nil || !*record.Current.FastMode {
		t.Fatalf("audit missing before/after model settings: %s err=%v", audit, err)
	}
	raw, err := sql.Open("sqlite", h.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var actors, cards, events int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM audit_events WHERE owner_id='agent:main' AND resource_id=? AND data_json=?`, task.ID, audit).Scan(&actors); err != nil || actors != 1 {
		t.Fatalf("matching Main audit rows=%d err=%v", actors, err)
	}
	if err := raw.QueryRow(`SELECT COUNT(*) FROM conversation_items WHERE task_id=? AND kind='agent_config_updated'`, task.ID).Scan(&cards); err != nil || cards != 1 {
		t.Fatalf("config conversation items=%d err=%v", cards, err)
	}
	if err := raw.QueryRow(`SELECT COUNT(*) FROM events WHERE aggregate_id=? AND type='agent_config_updated'`, task.ID).Scan(&events); err != nil || events != 1 {
		t.Fatalf("config events=%d err=%v", events, err)
	}

	inherit := map[string]any{"agent_id": sub.AgentID, "inherit_main": true}
	if call := coreMCPCallTool(t, url, token, "collab_agent_config", inherit); call.Status != http.StatusOK || call.IsError {
		t.Fatalf("inherit_main=true failed with matching permissions: %#v", call)
	}
	inherited, err := h.database.TaskAgent(h.ctx, task.ID, sub.AgentID)
	if err != nil || !inherited.InheritMain || inherited.RuntimeConfigSnapshotID != main.RuntimeConfigSnapshotID {
		t.Fatalf("sub did not reattach to Main: %#v err=%v", inherited, err)
	}
	// A model-only caller cannot use inheritance to grant the child stronger
	// permissions even when the new permissions would be within Main's ceiling.
	restricted, err := h.service.UpdateAgentConfig(h.ctx, task.ID, sub.AgentID, app.UpdateAgentConfigInput{
		Filesystem: "read-only", Approval: "never",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.service.UpdateAgentConfig(h.ctx, task.ID, "main", app.UpdateAgentConfigInput{
		Filesystem: "danger-full-access", Approval: "auto",
	}); err != nil {
		t.Fatal(err)
	}
	if call := coreMCPCallTool(t, url, token, "collab_agent_config", inherit); !call.IsError ||
		!strings.HasPrefix(call.Text, app.ErrCodeAgentConfigForbidden+":") {
		t.Fatalf("inherit_main expanded permissions: %#v", call)
	}
	saved, err := h.database.TaskAgent(h.ctx, task.ID, sub.AgentID)
	if err != nil || saved.InheritMain || saved.RuntimeConfigSnapshotID != restricted.RuntimeConfigSnapshotID {
		t.Fatalf("rejected inheritance changed the sub: %#v err=%v", saved, err)
	}
}

func seedConfigTestAgent(t *testing.T, h *coreMCPHarness, task domain.Task, id, role string) {
	t.Helper()
	if _, err := h.database.UpsertTaskAgent(h.ctx, domain.TaskAgent{
		TaskID: task.ID, AgentID: id, Role: role, Status: "idle", Title: id,
		RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, InheritMain: role == "sub",
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAgentCollabMCPSubmitAndWait(t *testing.T) {
	h := newCoreMCPHarness(t)
	task := collabMCPTask(t, h, "auto", 4)
	turn := createCoreTurn(t, h.database, task, "main", "batch-collab-submit")
	token := h.issue(task.ID, "main", turn.ID)
	url := collabMCPURL(h)
	const assignment = "implement the approved collab slice"
	const instructions = "integrate the approved collab result"

	call := coreMCPCallTool(t, url, token, "collab_batch_submit", map[string]any{
		"actions": []map[string]any{{
			"agent_id": "sub-001", "title": "Worker", "assignment": assignment, "required": true,
		}},
		"integration_instructions": instructions,
	})
	if call.Status != http.StatusOK || call.IsError {
		t.Fatalf("submit payload=%#v", call)
	}
	var submitted struct {
		BatchID       string `json:"batch_id"`
		CreatedAgents int    `json:"created_agents"`
	}
	if err := json.Unmarshal([]byte(call.Text), &submitted); err != nil {
		t.Fatal(err)
	}
	if submitted.BatchID == "" || submitted.CreatedAgents != 1 {
		t.Fatalf("submit result=%#v", submitted)
	}
	reassign := map[string]any{
		"actions": []map[string]any{{
			"agent_id": "sub-001", "title": "Review", "assignment": "review the implementation",
		}},
		"integration_instructions": "integrate",
	}
	if call := coreMCPCallTool(t, url, token, "collab_batch_submit", reassign); call.Status != http.StatusOK || !call.IsError ||
		!strings.Contains(call.Text, app.CollaborationAssignmentDuplicate) {
		t.Fatalf("duplicate submit before reading the result: payload=%#v", call)
	}

	call = coreMCPCallTool(t, url, token, "collab_batch_wait", map[string]any{
		"batch_id": submitted.BatchID, "after_cursor": 0, "timeout_seconds": 15,
	})
	if call.Status != http.StatusOK || call.IsError {
		t.Fatalf("wait payload=%#v", call)
	}
	var progress struct {
		BatchID    string            `json:"batch_id"`
		Complete   bool              `json:"complete"`
		Results    []json.RawMessage `json:"results"`
		NextCursor int64             `json:"next_cursor"`
	}
	if err := json.Unmarshal([]byte(call.Text), &progress); err != nil {
		t.Fatal(err)
	}
	if progress.BatchID != submitted.BatchID || !progress.Complete || len(progress.Results) != 1 {
		t.Fatalf("wait result=%#v, want completed batch %q with one result", progress, submitted.BatchID)
	}

	audit := waitForCollabMCPAudit(t, h.dbPath, "collab_batch_submit")
	for _, leak := range []string{assignment, instructions, "sub-001", "integrate"} {
		if strings.Contains(audit, leak) {
			t.Fatalf("audit leaked %q: %s", leak, audit)
		}
	}
	if !strings.Contains(audit, `"argument_keys":["actions","integration_instructions"]`) {
		t.Fatalf("audit shape=%s", audit)
	}
	waitAudit := waitForCollabMCPAudit(t, h.dbPath, "collab_batch_wait")
	if !strings.Contains(waitAudit, `"argument_keys":["after_cursor","batch_id","timeout_seconds"]`) ||
		strings.Contains(waitAudit, submitted.BatchID) || strings.Contains(waitAudit, `"results"`) {
		t.Fatalf("wait audit shape=%s", waitAudit)
	}

	call = coreMCPCallTool(t, url, token, "collab_batch_submit", reassign)
	var reassigned struct {
		BatchID       string `json:"batch_id"`
		CreatedAgents int    `json:"created_agents"`
	}
	if call.Status != http.StatusOK || call.IsError || json.Unmarshal([]byte(call.Text), &reassigned) != nil ||
		reassigned.BatchID == "" || reassigned.BatchID == submitted.BatchID || reassigned.CreatedAgents != 1 {
		t.Fatalf("reassign after batch wait: payload=%#v", call)
	}

	// An action may name a model, but the fields that move a sub-agent's
	// permissions are not part of this surface and are refused as unknown.
	for field, value := range map[string]any{
		"filesystem": "danger-full-access", "approval": "auto", "proxy_enabled": true,
		"stream_max_retries": 3, "task_id": "task-other",
	} {
		if call := coreMCPCallTool(t, url, token, "collab_batch_submit", map[string]any{
			"actions": []map[string]any{{
				"agent_id": "sub-002", "title": "Unknown field", "assignment": "work", field: value,
			}},
			"integration_instructions": "integrate",
		}); call.Status != http.StatusOK || !call.IsError ||
			!strings.Contains(call.Text, "invalid_arguments") {
			t.Fatalf("unknown field %s payload=%#v", field, call)
		}
	}
	if call := coreMCPCallTool(t, url, token, "collab_batch_submit", map[string]any{
		"actions": []map[string]any{}, "integration_instructions": "integrate",
	}); !call.IsError || !strings.Contains(call.Text, "collaboration_input_invalid") {
		t.Fatalf("empty actions payload=%#v", call)
	}
	if call := coreMCPCallTool(t, url, token, "collab_batch_submit", map[string]any{
		"actions":                  []map[string]any{{"agent_id": "sub-002", "title": "Missing assignment"}},
		"integration_instructions": "integrate",
	}); !call.IsError || !strings.Contains(call.Text, "collaboration_input_invalid") {
		t.Fatalf("missing assignment payload=%#v", call)
	}
	if call := coreMCPCallTool(t, url, token, "collab_batch_submit", map[string]any{
		"actions": []map[string]any{{"agent_id": "sub-002", "title": "No instructions", "assignment": "work"}},
	}); !call.IsError || !strings.Contains(call.Text, "collaboration_input_invalid") {
		t.Fatalf("missing instructions payload=%#v", call)
	}
	tooMany := make([]map[string]any, 0, 9)
	for index := 0; index < 9; index++ {
		tooMany = append(tooMany, map[string]any{
			"agent_id": "sub-00" + string(rune('1'+index)), "title": "Worker", "assignment": "work",
		})
	}
	if call := coreMCPCallTool(t, url, token, "collab_batch_submit", map[string]any{
		"actions": tooMany, "integration_instructions": "integrate",
	}); !call.IsError || !strings.Contains(call.Text, "collaboration_input_invalid") {
		t.Fatalf("oversized actions payload=%#v", call)
	}
	if call := coreMCPCallTool(t, url, token, "collab_batch_submit", map[string]any{
		"actions": []any{"not-an-object"}, "integration_instructions": "integrate",
	}); !call.IsError || !strings.Contains(call.Text, "invalid_arguments") {
		t.Fatalf("malformed action payload=%#v", call)
	}

	capped := collabMCPTask(t, h, "auto", 1)
	cappedTurn := createCoreTurn(t, h.database, capped, "main", "batch-collab-capped")
	cappedToken := h.issue(capped.ID, "main", cappedTurn.ID)
	if call := coreMCPCallTool(t, url, cappedToken, "collab_batch_submit", map[string]any{
		"actions": []map[string]any{{
			"agent_id": "sub-001", "title": "Capped", "assignment": "work",
		}},
		"integration_instructions": "integrate",
	}); !call.IsError || !strings.Contains(call.Text, "collaboration_agent_limit_reached") {
		t.Fatalf("max agents payload=%#v", call)
	}

	if call := coreMCPCallTool(t, url, token, "unknown_tool", map[string]any{}); call.Code != -32602 {
		t.Fatalf("unknown tool payload=%#v", call)
	}
	if call := coreMCPCallTool(t, url, token, "collab_batch_wait", map[string]any{
		"batch_id": submitted.BatchID, "after_cursor": -1,
	}); !call.IsError || !strings.Contains(call.Text, "invalid_arguments") {
		t.Fatalf("negative cursor payload=%#v", call)
	}
	if call := coreMCPCallTool(t, url, token, "collab_batch_wait", map[string]any{
		"batch_id": submitted.BatchID, "timeout_seconds": 31,
	}); !call.IsError || !strings.Contains(call.Text, "invalid_arguments") {
		t.Fatalf("oversized timeout payload=%#v", call)
	}
	if call := coreMCPCallTool(t, url, token, "collab_batch_wait", map[string]any{
		"batch_id": "  ",
	}); !call.IsError || !strings.Contains(call.Text, "invalid_arguments") {
		t.Fatalf("empty batch id payload=%#v", call)
	}
	if call := coreMCPCallTool(t, url, token, "collab_batch_wait", map[string]any{
		"batch_id": submitted.BatchID, "results": []any{},
	}); !call.IsError || !strings.Contains(call.Text, "invalid_arguments") {
		t.Fatalf("unknown wait field payload=%#v", call)
	}
}

// TestAgentCollabMCPWaitScopesBatches covers an unknown id, another Task's
// batch and an owned batch that never completes, and compares the MCP and HTTP
// classification for the same identifiers.
func TestAgentCollabMCPWaitScopesBatches(t *testing.T) {
	h := newCoreMCPHarness(t)
	task := collabMCPTask(t, h, "auto", 4)
	turn := createCoreTurn(t, h.database, task, "main", "batch-collab-wait")
	token := h.issue(task.ID, "main", turn.ID)
	url := collabMCPURL(h)
	now := time.Now().UTC()
	for _, batch := range []domain.CollaborationBatch{
		{ID: "batch-collab-foreign", TaskID: "task-foreign", RoundID: "round-foreign", ParentTurnID: "turn-foreign"},
		{ID: "batch-collab-unknown", TaskID: "task-unknown", RoundID: "round-unknown", ParentTurnID: "turn-unknown"},
	} {
		batch.Status = domain.CollaborationBatchPending
		batch.CreatedAt, batch.UpdatedAt = now, now
		if err := h.database.CreateCollaborationBatch(h.ctx, batch, []domain.CollaborationMember{{
			BatchID: batch.ID, AgentID: "sub-001", Required: true,
			Status: domain.CollaborationMemberQueued, CreatedAt: now, UpdatedAt: now,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, batchID := range []string{"batch-collab-foreign", "batch-collab-unknown"} {
		if call := coreMCPCallTool(t, url, token, "collab_batch_wait", map[string]any{
			"batch_id": batchID, "timeout_seconds": 1,
		}); call.Status != http.StatusForbidden {
			t.Fatalf("%s MCP wait payload=%#v", batchID, call)
		}
		response := agentRequest(t, h.server.URL+"/api/v1/agent/collaboration/batches/"+batchID+"/wait",
			http.MethodPost, token, map[string]any{"after_cursor": 0, "timeout_seconds": 1})
		if response.StatusCode != http.StatusForbidden {
			t.Fatalf("%s HTTP wait status=%d body=%s", batchID, response.StatusCode, readBody(t, response))
		}
		response.Body.Close()
	}

	if err := h.database.CreateCollaborationBatch(h.ctx, domain.CollaborationBatch{
		ID: "batch-collab-pending", TaskID: task.ID, RoundID: turn.RoundID, ParentTurnID: turn.ID,
		Status: domain.CollaborationBatchPending, CreatedAt: now, UpdatedAt: now,
	}, []domain.CollaborationMember{{
		BatchID: "batch-collab-pending", AgentID: "sub-001", Required: true,
		Status: domain.CollaborationMemberQueued, CreatedAt: now, UpdatedAt: now,
	}}); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	call := coreMCPCallTool(t, url, token, "collab_batch_wait", map[string]any{
		"batch_id": "batch-collab-pending", "timeout_seconds": 1,
	})
	if call.Status != http.StatusOK || call.IsError {
		t.Fatalf("pending wait payload=%#v", call)
	}
	var progress struct {
		BatchID  string `json:"batch_id"`
		Complete bool   `json:"complete"`
	}
	if err := json.Unmarshal([]byte(call.Text), &progress); err != nil {
		t.Fatal(err)
	}
	if progress.Complete {
		t.Fatalf("pending batch reported complete: %s", call.Text)
	}
	if time.Since(started) < 900*time.Millisecond {
		t.Fatalf("wait returned before its timeout: %s", time.Since(started))
	}
	if progress.BatchID != "batch-collab-pending" {
		t.Fatalf("pending batch id=%q", progress.BatchID)
	}
}

// collabCapabilities reads the two collaboration flags a Turn is told about.
func collabCapabilities(t *testing.T, h *coreMCPHarness, token string) (collaboration, collabMCP bool) {
	t.Helper()
	response := agentRequest(t, h.server.URL+"/api/v1/agent/capabilities", http.MethodGet, token, nil)
	var payload struct {
		Capabilities map[string]bool `json:"capabilities"`
	}
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("capabilities status=%d", response.StatusCode)
	}
	if _, reported := payload.Capabilities["collab_mcp"]; !reported {
		t.Fatalf("capabilities did not report collab_mcp: %v", payload.Capabilities)
	}
	return payload.Capabilities["collaboration"], payload.Capabilities["collab_mcp"]
}

// TestAgentCollabMCPFollowsCollaborationModeOnChannelTurns is the case the
// domain used to get wrong: an auto-mode Task bound to a group reported
// collaboration as available while aha2_collab was refused. The collaboration
// mode is now the only switch, so a channel batch, a mixed batch, a malformed
// payload and an active route all serve the domain, capabilities says so, and
// a single-mode Task or a sub-agent is still refused on the same Turns.
func TestAgentCollabMCPFollowsCollaborationModeOnChannelTurns(t *testing.T) {
	h := newCoreMCPHarness(t)
	url := collabMCPURL(h)
	submit := map[string]any{
		"actions": []map[string]any{{
			"agent_id": "sub-002", "title": "Channel", "assignment": "work",
		}},
		"integration_instructions": "integrate",
	}
	initialize := func(t *testing.T, token string) int {
		t.Helper()
		response := agentRequest(t, url, http.MethodPost, token, map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "initialize",
		})
		defer response.Body.Close()
		return response.StatusCode
	}
	route := func(t *testing.T, task domain.Task) {
		t.Helper()
		raw, err := sql.Open("sqlite", h.dbPath+"?_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		raw.SetMaxOpenConns(1)
		if _, err := raw.ExecContext(h.ctx, `PRAGMA foreign_keys=OFF`); err != nil {
			t.Fatal(err)
		}
		instance := "collab-mcp-" + task.ID
		for _, statement := range []string{
			`INSERT INTO channel_endpoints(id,instance_id,kind,enabled,config_json,created_at,updated_at) VALUES('` + instance + `-endpoint','` + instance + `','group_digital_human',1,'{}','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
			`INSERT INTO channel_conversations(id,instance_id,endpoint_id,scope_key_version,scope_key,host_task_id,status,created_at,updated_at) VALUES('` + instance + `-conversation','` + instance + `','` + instance + `-endpoint',1,'` + instance + `-scope','host-of-` + task.ID + `','active','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
			`INSERT INTO channel_task_routes(id,instance_id,conversation_id,target_task_id,state,revision,activated_at,exited_at,exit_reason) VALUES('` + instance + `-route','` + instance + `','` + instance + `-conversation','` + task.ID + `','active',1,'2026-01-01T00:00:00Z','','')`,
		} {
			if _, err := raw.ExecContext(h.ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		if routed, err := h.database.HasActiveChannelTaskRoute(h.ctx, task.ID); err != nil || !routed {
			t.Fatalf("route fixture is not active: routed=%v err=%v", routed, err)
		}
	}

	for _, scenario := range []struct {
		name   string
		kinds  []string
		routed bool
	}{
		{name: "web-with-route", kinds: []string{"plain"}, routed: true},
		{name: "channel-with-route", kinds: []string{"channel:task_route"}, routed: true},
		{name: "plain-first", kinds: []string{"plain", "channel:task_route"}},
		{name: "channel-first", kinds: []string{"channel:task_route", "plain"}},
		{name: "hosted-conversation", kinds: []string{"channel:conversation_host"}},
		{name: "malformed", kinds: []string{"raw:not-json"}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			task := collabMCPTask(t, h, "auto", 4)
			turn := createCoreTurn(t, h.database, task, "main", "batch-collab-channel-"+scenario.name)
			token := h.issue(task.ID, "main", turn.ID)
			seedKnowledgeMCPInbox(t, h.dbPath, task, turn, scenario.kinds...)
			if scenario.routed {
				route(t, task)
			}
			if collaboration, collabMCP := collabCapabilities(t, h, token); !collaboration || !collabMCP {
				t.Fatalf("capabilities collaboration=%v collab_mcp=%v, want both", collaboration, collabMCP)
			}
			if status := initialize(t, token); status != http.StatusOK {
				t.Fatalf("initialize status=%d", status)
			}
			// The same Turn shape with collaboration switched off, and a
			// sub-agent on the auto Task: the mode is the switch, not the input.
			single := collabMCPTask(t, h, "single", 1)
			singleTurn := createCoreTurn(t, h.database, single, "main", "batch-collab-single-"+scenario.name)
			singleToken := h.issue(single.ID, "main", singleTurn.ID)
			seedKnowledgeMCPInbox(t, h.dbPath, single, singleTurn, scenario.kinds...)
			if collaboration, collabMCP := collabCapabilities(t, h, singleToken); collaboration || collabMCP {
				t.Fatalf("single mode capabilities collaboration=%v collab_mcp=%v", collaboration, collabMCP)
			}
			if status := initialize(t, singleToken); status != http.StatusForbidden {
				t.Fatalf("single mode initialize status=%d", status)
			}
			subTask := collabMCPTask(t, h, "auto", 4)
			subTurn := createCoreTurn(t, h.database, subTask, "sub-001", "batch-collab-sub-"+scenario.name)
			subToken := h.issue(subTask.ID, "sub-001", subTurn.ID)
			seedKnowledgeMCPInbox(t, h.dbPath, subTask, subTurn, scenario.kinds...)
			if collaboration, collabMCP := collabCapabilities(t, h, subToken); collaboration || collabMCP {
				t.Fatalf("sub capabilities collaboration=%v collab_mcp=%v", collaboration, collabMCP)
			}
			if status := initialize(t, subToken); status != http.StatusForbidden {
				t.Fatalf("sub initialize status=%d", status)
			}

			// Last, because the dispatch starts a sub-agent Turn in the
			// background.
			call := coreMCPCallTool(t, url, token, "collab_batch_submit", submit)
			if call.Status != http.StatusOK || call.IsError || !strings.Contains(call.Text, `"created_agents":1`) {
				t.Fatalf("submit payload=%#v", call)
			}
			waitCollabBatchDone(t, url, token, call.Text)
		})
	}
}

// waitCollabBatchDone waits for the batch a submit result names to finish. A
// dispatched sub-agent Turn writes its context files into the Task's
// Workspace; a test that returns while it still runs lets that Turn re-create
// the Workspace's TempDir after cleanup removed it, leaving it behind.
func waitCollabBatchDone(t *testing.T, url, token, submitResult string) {
	t.Helper()
	var submitted struct {
		BatchID string `json:"batch_id"`
	}
	if err := json.Unmarshal([]byte(submitResult), &submitted); err != nil || submitted.BatchID == "" {
		t.Fatalf("submit result has no batch_id: %s (%v)", submitResult, err)
	}
	call := coreMCPCallTool(t, url, token, "collab_batch_wait", map[string]any{
		"batch_id": submitted.BatchID, "after_cursor": 0, "timeout_seconds": 15,
	})
	if call.Status != http.StatusOK || call.IsError || !strings.Contains(call.Text, `"complete":true`) {
		t.Fatalf("batch %s did not finish: %#v", submitted.BatchID, call)
	}
}

func waitForCollabMCPAudit(t *testing.T, path, tool string) string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		var data string
		err := db.QueryRow(
			`SELECT data_json FROM audit_events WHERE action='agent.collab_mcp.call' AND data_json LIKE ? ORDER BY sequence DESC LIMIT 1`,
			`%"tool":"`+tool+`"%`,
		).Scan(&data)
		if err == nil && data != "" {
			return data
		}
		if time.Now().After(deadline) {
			t.Fatalf("no collab MCP audit row: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// collabConcurrentOutcome is one response from a concurrent submission. The
// request helper never touches *testing.T inside a goroutine; the test asserts
// on the collected outcomes after every request has finished.
type collabConcurrentOutcome struct {
	Status  int
	IsError bool
	Text    string
	OK      bool
	Error   string
	BatchID string
	Created int
	Err     error
}

func postCollabJSON(url, token string, body any) collabConcurrentOutcome {
	raw, err := json.Marshal(body)
	if err != nil {
		return collabConcurrentOutcome{Err: err}
	}
	request, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return collabConcurrentOutcome{Err: err}
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return collabConcurrentOutcome{Err: err}
	}
	defer response.Body.Close()
	var payload struct {
		Result *struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
		BatchID string `json:"batch_id"`
		Created int    `json:"created_agents"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return collabConcurrentOutcome{Status: response.StatusCode, Err: err}
	}
	outcome := collabConcurrentOutcome{
		Status: response.StatusCode, OK: payload.OK, Error: payload.Error,
		BatchID: payload.BatchID, Created: payload.Created,
	}
	if payload.Result != nil {
		outcome.IsError = payload.Result.IsError
		if len(payload.Result.Content) > 0 {
			outcome.Text = payload.Result.Content[0].Text
		}
	}
	return outcome
}

// TestCollabConcurrentSubmitsRespectMaxAgents reproduces the review finding:
// eight submissions race for the single free slot of a MaxAgents=2 Task. Both
// the MCP facade and the existing batches endpoint must stop at the server-side
// cap, report every rejected submission instead of a silent empty batch, and
// leave no agent row that is absent from the one winning batch.
func TestCollabConcurrentSubmitsRespectMaxAgents(t *testing.T) {
	const submissions = 8

	run := func(t *testing.T, kind string) {
		t.Helper()
		h := newCoreMCPHarness(t)
		// The winning submission starts a child Turn, which keeps writing under
		// the Workspace after the assertions. Stop the service before this
		// subtest returns, ahead of every TempDir cleanup, so teardown cannot
		// race a live child.
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = h.service.Shutdown(ctx)
		}()
		task := collabMCPTask(t, h, "auto", 2)
		turn := createCoreTurn(t, h.database, task, "main", "batch-collab-concurrent-"+kind)
		token := h.issue(task.ID, "main", turn.ID)
		url := collabMCPURL(h)
		if kind == "batches" {
			url = h.server.URL + "/api/v1/agent/collaboration/batches"
		}

		outcomes := make([]collabConcurrentOutcome, submissions)
		start := make(chan struct{})
		var wait sync.WaitGroup
		for index := 0; index < submissions; index++ {
			wait.Add(1)
			go func(index int) {
				defer wait.Done()
				<-start
				agentID := fmt.Sprintf("sub-%03d", index+1)
				if kind == "mcp" {
					outcomes[index] = postCollabJSON(url, token, map[string]any{
						"jsonrpc": "2.0", "id": index + 1, "method": "tools/call",
						"params": map[string]any{
							"name": "collab_batch_submit",
							"arguments": map[string]any{
								"actions": []map[string]any{{
									"agent_id": agentID, "title": "Concurrent worker",
									"assignment": "concurrent work",
								}},
								"integration_instructions": "integrate",
							},
						},
					})
					return
				}
				outcomes[index] = postCollabJSON(url, token, map[string]any{
					"actions": []map[string]any{{
						"agent_id": agentID, "title": "Concurrent worker",
						"assignment": "concurrent work", "required": true,
					}},
					"integration_instructions": "integrate",
				})
			}(index)
		}
		close(start)
		wait.Wait()

		agents, err := h.database.ListTaskAgents(h.ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(agents) != 2 {
			t.Fatalf("%s concurrent submissions created %d agents, want main + 1: %#v", kind, len(agents), agents)
		}

		successes, limitFailures := 0, 0
		winnerBatch := ""
		for index, outcome := range outcomes {
			if outcome.Err != nil {
				t.Fatalf("%s submission %d: %v", kind, index, outcome.Err)
			}
			if kind == "mcp" {
				if outcome.Status != http.StatusOK {
					t.Fatalf("%s submission %d status=%d", kind, index, outcome.Status)
				}
				if !outcome.IsError {
					var result struct {
						BatchID       string `json:"batch_id"`
						CreatedAgents int    `json:"created_agents"`
					}
					if err := json.Unmarshal([]byte(outcome.Text), &result); err != nil {
						t.Fatalf("%s submission %d result %q: %v", kind, index, outcome.Text, err)
					}
					if result.BatchID == "" || result.CreatedAgents != 1 {
						t.Fatalf("%s submission %d result=%#v", kind, index, result)
					}
					successes++
					winnerBatch = result.BatchID
					continue
				}
				if !strings.Contains(outcome.Text, "collaboration_agent_limit_reached") {
					t.Fatalf("%s submission %d was rejected without a clear limit error: %q", kind, index, outcome.Text)
				}
				limitFailures++
				continue
			}
			switch {
			case outcome.Status == http.StatusAccepted && outcome.OK:
				if outcome.BatchID == "" || outcome.Created != 1 {
					t.Fatalf("%s submission %d result=%#v", kind, index, outcome)
				}
				successes++
				winnerBatch = outcome.BatchID
			case outcome.Status == http.StatusConflict && outcome.Error == "agent_limit_reached":
				limitFailures++
			default:
				t.Fatalf("%s submission %d unexpected response: %#v", kind, index, outcome)
			}
		}
		if successes != 1 || limitFailures != submissions-1 {
			t.Fatalf("%s successes=%d limitFailures=%d, want 1 and %d", kind, successes, limitFailures, submissions-1)
		}
		if winnerBatch == "" {
			t.Fatalf("%s winning submission returned no batch", kind)
		}

		members, err := h.database.CollaborationMembers(h.ctx, winnerBatch)
		if err != nil {
			t.Fatal(err)
		}
		if len(members) != 1 {
			t.Fatalf("%s winning batch members=%#v", kind, members)
		}
		var subAgent string
		for _, agent := range agents {
			if agent.AgentID != "main" {
				subAgent = agent.AgentID
			}
		}
		if subAgent == "" || members[0].AgentID != subAgent {
			t.Fatalf("%s sub agent=%q members=%#v (orphan agent or missing assignment)", kind, subAgent, members)
		}
	}

	t.Run("mcp", func(t *testing.T) { run(t, "mcp") })
	t.Run("batches", func(t *testing.T) { run(t, "batches") })
}

// TestCollabConcurrentSubmitsHonorDowngradedMaxAgents reproduces the second
// review finding: a submission that read MaxAgents=8 must not keep creating
// agents after the Owner lowers the limit to 2 while it is in flight. The
// create seam is an observable phase barrier: every submission reads its
// MaxAgents=8 Task snapshot, parks before the atomic create transaction, and
// only wakes after the downgrade committed. Each creation then has to observe
// the new limit inside its own transaction instead of the request snapshot.
func TestCollabConcurrentSubmitsHonorDowngradedMaxAgents(t *testing.T) {
	const (
		submissions   = 8
		downgradedCap = 2
	)

	run := func(t *testing.T, kind string) {
		t.Helper()
		h := newCoreMCPHarness(t)
		// The winning submission starts a child Turn, which keeps writing under
		// the Workspace after the assertions. Stop the service before this
		// subtest returns, ahead of every TempDir cleanup.
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = h.service.Shutdown(ctx)
		}()
		task := collabMCPTask(t, h, "auto", submissions)
		turn := createCoreTurn(t, h.database, task, "main", "batch-collab-downgrade-"+kind)
		token := h.issue(task.ID, "main", turn.ID)
		url := collabMCPURL(h)
		if kind == "batches" {
			url = h.server.URL + "/api/v1/agent/collaboration/batches"
		}

		// Observable phase barrier: the seam runs after the submission read its
		// Task snapshot and resolved the new agent, immediately before the
		// atomic create transaction. It holds the dispatch there until the test
		// has performed the downgrade. Nothing is held while parked: the seam
		// runs before the create transaction acquires a connection.
		createWindow := make(chan struct{}, submissions)
		release := make(chan struct{})
		h.service.SetTaskAgentCreateHook(func() {
			// Non-blocking: a later dispatch after the barrier must not stall.
			select {
			case createWindow <- struct{}{}:
			default:
			}
			<-release
		})
		defer h.service.SetTaskAgentCreateHook(nil)

		outcomes := make([]collabConcurrentOutcome, submissions)
		start := make(chan struct{})
		var wait sync.WaitGroup
		for index := 0; index < submissions; index++ {
			wait.Add(1)
			go func(index int) {
				defer wait.Done()
				<-start
				agentID := fmt.Sprintf("sub-%03d", index+1)
				if kind == "mcp" {
					outcomes[index] = postCollabJSON(url, token, map[string]any{
						"jsonrpc": "2.0", "id": index + 1, "method": "tools/call",
						"params": map[string]any{
							"name": "collab_batch_submit",
							"arguments": map[string]any{
								"actions": []map[string]any{{
									"agent_id": agentID, "title": "Downgrade worker",
									"assignment": "concurrent work",
								}},
								"integration_instructions": "integrate",
							},
						},
					})
					return
				}
				outcomes[index] = postCollabJSON(url, token, map[string]any{
					"actions": []map[string]any{{
						"agent_id": agentID, "title": "Downgrade worker",
						"assignment": "concurrent work", "required": true,
					}},
					"integration_instructions": "integrate",
				})
			}(index)
		}
		close(start)

		// Wait until every submission has read its MaxAgents=8 snapshot and is
		// parked in the create window, then perform the real Owner downgrade.
		for index := 0; index < submissions; index++ {
			select {
			case <-createWindow:
			case <-time.After(10 * time.Second):
				t.Fatalf("%s %d of %d submissions reached the agent create window", kind, index, submissions)
			}
		}
		if _, err := h.service.UpdateTaskCollaboration(h.ctx, task.ID, "auto", downgradedCap); err != nil {
			t.Fatalf("%s downgrade: %v", kind, err)
		}
		close(release)
		wait.Wait()

		reloaded, err := h.database.Task(h.ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if reloaded.MaxAgents != downgradedCap {
			t.Fatalf("%s task max_agents=%d, want the downgrade to %d", kind, reloaded.MaxAgents, downgradedCap)
		}
		agents, err := h.database.ListTaskAgents(h.ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		subAgents := 0
		var subAgent string
		for _, agent := range agents {
			if agent.AgentID != "main" {
				subAgents++
				subAgent = agent.AgentID
			}
		}
		if subAgents >= downgradedCap {
			// Max Agents counts main too, so the downgraded cap leaves exactly
			// one sub-agent slot.
			t.Fatalf("%s created %d sub-agents after downgrading to %d: %#v", kind, subAgents, downgradedCap, agents)
		}
		if len(agents) != 2 {
			t.Fatalf("%s agents=%#v, want main plus one sub-agent", kind, agents)
		}

		successes, limitFailures := 0, 0
		winnerBatch := ""
		for index, outcome := range outcomes {
			if outcome.Err != nil {
				t.Fatalf("%s submission %d: %v", kind, index, outcome.Err)
			}
			if kind == "mcp" {
				if outcome.Status != http.StatusOK {
					t.Fatalf("%s submission %d status=%d", kind, index, outcome.Status)
				}
				if !outcome.IsError {
					var result struct {
						BatchID       string `json:"batch_id"`
						CreatedAgents int    `json:"created_agents"`
					}
					if err := json.Unmarshal([]byte(outcome.Text), &result); err != nil {
						t.Fatalf("%s submission %d result %q: %v", kind, index, outcome.Text, err)
					}
					if result.BatchID == "" || result.CreatedAgents != 1 {
						t.Fatalf("%s submission %d result=%#v", kind, index, result)
					}
					successes++
					winnerBatch = result.BatchID
					continue
				}
				if !strings.Contains(outcome.Text, "collaboration_agent_limit_reached") {
					t.Fatalf("%s submission %d was rejected without a clear limit error: %q", kind, index, outcome.Text)
				}
				limitFailures++
				continue
			}
			switch {
			case outcome.Status == http.StatusAccepted && outcome.OK:
				if outcome.BatchID == "" || outcome.Created != 1 {
					t.Fatalf("%s submission %d result=%#v", kind, index, outcome)
				}
				successes++
				winnerBatch = outcome.BatchID
			case outcome.Status == http.StatusConflict && outcome.Error == "agent_limit_reached":
				limitFailures++
			default:
				t.Fatalf("%s submission %d unexpected response: %#v", kind, index, outcome)
			}
		}
		if successes != 1 || limitFailures != submissions-1 {
			t.Fatalf("%s successes=%d limitFailures=%d, want 1 and %d", kind, successes, limitFailures, submissions-1)
		}
		if winnerBatch == "" {
			t.Fatalf("%s winning submission returned no batch", kind)
		}
		members, err := h.database.CollaborationMembers(h.ctx, winnerBatch)
		if err != nil {
			t.Fatal(err)
		}
		if len(members) != 1 || members[0].AgentID != subAgent {
			t.Fatalf("%s sub agent=%q members=%#v (orphan agent or missing assignment)", kind, subAgent, members)
		}
	}

	t.Run("mcp", func(t *testing.T) { run(t, "mcp") })
	t.Run("batches", func(t *testing.T) { run(t, "batches") })
}

// TestAgentCollabMCPRuntimeOptionsAndModelChoiceOnSubmit drives the loop the
// way Main does over JSON-RPC: read the options, pick a model from them when a
// sub-agent is first created, and get a per-action rejection for a choice the
// server refuses.
func TestAgentCollabMCPRuntimeOptionsAndModelChoiceOnSubmit(t *testing.T) {
	h := newCoreMCPHarness(t)
	task := collabMCPTask(t, h, "auto", 4)
	// A second Task brings a second catalog model for Main to choose.
	other := collabMCPTask(t, h, "single", 1)
	otherSnapshot, err := h.database.RuntimeSnapshot(h.ctx, other.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	turn := createCoreTurn(t, h.database, task, "main", "batch-collab-options")
	token := h.issue(task.ID, "main", turn.ID)
	url := collabMCPURL(h)

	call := coreMCPCallTool(t, url, token, "collab_runtime_options", map[string]any{})
	if call.Status != http.StatusOK || call.IsError {
		t.Fatalf("options payload=%#v", call)
	}
	var options struct {
		Agents []struct {
			AgentID string `json:"agent_id"`
			ModelID string `json:"model_id"`
		} `json:"agents"`
		Models []struct {
			ModelID string `json:"model_id"`
			Backend string `json:"backend"`
		} `json:"models"`
		CodexAccounts  []json.RawMessage `json:"codex_accounts"`
		AgyAccounts    []json.RawMessage `json:"agy_accounts"`
		ClaudeAccounts []json.RawMessage `json:"claude_accounts"`
	}
	if err := json.Unmarshal([]byte(call.Text), &options); err != nil {
		t.Fatal(err)
	}
	offered := false
	for _, model := range options.Models {
		offered = offered || model.ModelID == otherSnapshot.ModelID
	}
	if len(options.Agents) != 1 || options.Agents[0].AgentID != "main" || options.Agents[0].ModelID == otherSnapshot.ModelID || !offered {
		t.Fatalf("options=%s", call.Text)
	}
	// The three pools are always present as arrays, so an empty pool reads as
	// "no managed account", not as a missing feature.
	for _, key := range []string{`"codex_accounts":[]`, `"agy_accounts":[]`, `"claude_accounts":[]`} {
		if !strings.Contains(call.Text, key) {
			t.Fatalf("options miss %s: %s", key, call.Text)
		}
	}
	for _, leak := range []string{"credential", "secret", "token", "password", "env_group", "base_url"} {
		if strings.Contains(strings.ToLower(call.Text), leak) {
			t.Fatalf("options mention %q: %s", leak, call.Text)
		}
	}
	if call := coreMCPCallTool(t, url, token, "collab_runtime_options", map[string]any{"task_id": other.ID}); call.Status != http.StatusOK || !call.IsError {
		t.Fatalf("options accepted another Task's id: %#v", call)
	}

	call = coreMCPCallTool(t, url, token, "collab_batch_submit", map[string]any{
		"actions": []map[string]any{
			{"agent_id": "sub-001", "title": "Chosen", "assignment": "work", "model_id": otherSnapshot.ModelID},
			{"agent_id": "sub-002", "title": "Refused", "assignment": "work", "model_id": "model-that-does-not-exist"},
		},
		"integration_instructions": "integrate",
	})
	if call.Status != http.StatusOK || !call.IsError || !strings.Contains(call.Text, app.CollaborationAssignmentModelRejected) ||
		!strings.Contains(call.Text, "sub-002") || !strings.Contains(call.Text, app.ErrCodeModelNotFound) {
		t.Fatalf("partial submit payload=%#v", call)
	}
	var partial struct {
		Error          string `json:"error"`
		BatchID        string `json:"batch_id"`
		CreatedAgents  int    `json:"created_agents"`
		RejectedAgents []struct {
			AgentID string `json:"agent_id"`
			Code    string `json:"code"`
			Reason  string `json:"reason"`
		} `json:"rejected_agents"`
	}
	if err := json.Unmarshal([]byte(call.Text), &partial); err != nil {
		t.Fatal(err)
	}
	if partial.Error != app.CollaborationAssignmentModelRejected || partial.BatchID == "" || partial.CreatedAgents != 1 {
		t.Fatalf("partial result=%s", call.Text)
	}
	// The field the docs name: one entry per refused action.
	if len(partial.RejectedAgents) != 1 || partial.RejectedAgents[0].AgentID != "sub-002" ||
		partial.RejectedAgents[0].Code != app.CollaborationAssignmentModelRejected ||
		partial.RejectedAgents[0].Reason != app.ErrCodeModelNotFound {
		t.Fatalf("rejected_agents=%+v in %s", partial.RejectedAgents, call.Text)
	}
	waitCollabBatchDone(t, url, token, call.Text)
	chosen, err := h.database.TaskAgent(h.ctx, task.ID, "sub-001")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := h.database.RuntimeSnapshot(h.ctx, chosen.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	mainSnapshot, err := h.database.RuntimeSnapshot(h.ctx, task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if chosen.InheritMain || snapshot.ModelID != otherSnapshot.ModelID || snapshot.PermissionsJSON != mainSnapshot.PermissionsJSON {
		t.Fatalf("chosen sub: inherit=%v model=%q permissions=%s", chosen.InheritMain, snapshot.ModelID, snapshot.PermissionsJSON)
	}
	if _, err := h.database.TaskAgent(h.ctx, task.ID, "sub-002"); err == nil {
		t.Fatal("the refused action created its sub-agent")
	}
	// The audit row records that a model was chosen, not which one.
	audit := waitForCollabMCPAudit(t, h.dbPath, "collab_batch_submit")
	if !strings.Contains(audit, "model_actions") || strings.Contains(audit, otherSnapshot.ModelID) {
		t.Fatalf("submit audit=%s", audit)
	}

	// Single-agent Tasks and sub-agents get no options.
	single := createCoreTurn(t, h.database, other, "main", "batch-collab-options-single")
	if call := coreMCPCallTool(t, url, h.issue(other.ID, "main", single.ID), "collab_runtime_options", map[string]any{}); call.Status == http.StatusOK && !call.IsError {
		t.Fatalf("single-mode options payload=%#v", call)
	}
}
