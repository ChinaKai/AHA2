package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/browser/browsertest"
	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestBrowserAutoOpenOwnerHTTPAndMCPFlow(t *testing.T) {
	ctx := context.Background()
	host := browsertest.New()
	f := newBrowserAPIFixture(t, host)

	// Create two profiles.
	res, payload := f.do(t, http.MethodPost, "/api/v1/browser/profiles", map[string]any{"browser_kind": "edge", "name": "Work Edge"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create profile 1: %d %#v", res.StatusCode, payload)
	}
	profile1 := payload["profile"].(map[string]any)["id"].(string)

	res, payload = f.do(t, http.MethodPost, "/api/v1/browser/profiles", map[string]any{"browser_kind": "edge", "name": "Personal Edge"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create profile 2: %d %#v", res.StatusCode, payload)
	}
	profile2 := payload["profile"].(map[string]any)["id"].(string)

	// Initial GET /api/v1/tasks/{id}/browser reports auto_open.enabled = false.
	res, payload = f.do(t, http.MethodGet, "/api/v1/tasks/"+f.task.ID+"/browser", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("initial task browser: %d %#v", res.StatusCode, payload)
	}
	autoOpen := payload["browser"].(map[string]any)["auto_open"].(map[string]any)
	if autoOpen["enabled"] != false {
		t.Fatalf("expected initial auto_open.enabled=false, got %#v", autoOpen)
	}

	// With switch off and no active grant, MCP is rejected with 403.
	turn, token := browserMCPToken(t, f, f.task, "batch-auto-open-off")
	mcpURL := browserMCPURL(f)
	resp := agentRequest(t, mcpURL, http.MethodPost, token, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "browser_open", "arguments": map[string]any{}},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("off browser_open status=%d body=%s", resp.StatusCode, readBody(t, resp))
	}
	resp.Body.Close()

	// Validation: enabled=true without profile_id returns 400.
	res, payload = f.do(t, http.MethodPut, "/api/v1/tasks/"+f.task.ID+"/browser/auto-open", map[string]any{
		"enabled": true, "profile_id": "",
	})
	if res.StatusCode != http.StatusBadRequest || payload["error"] != "browser_auto_open_invalid" {
		t.Fatalf("missing profile status=%d payload=%#v", res.StatusCode, payload)
	}

	// Owner enables auto-open bound to profile1.
	res, payload = f.do(t, http.MethodPut, "/api/v1/tasks/"+f.task.ID+"/browser/auto-open", map[string]any{
		"enabled": true, "profile_id": profile1,
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("enable auto-open: %d %#v", res.StatusCode, payload)
	}
	autoOpen = payload["auto_open"].(map[string]any)
	if autoOpen["enabled"] != true || autoOpen["profile_id"] != profile1 || autoOpen["profile_name"] != "Work Edge" {
		t.Fatalf("enabled auto_open=%#v", autoOpen)
	}

	// Non-Main collaborator sees read-only tools only (no browser_open) and cannot call browser_open.
	retireCoreTurn(t, f.store, turn)
	now := time.Now().UTC()
	if _, err := f.store.UpsertTaskAgent(ctx, domain.TaskAgent{
		TaskID: f.task.ID, AgentID: "sub-001", Role: "sub", Status: "idle", Title: "Reviewer",
		RuntimeConfigSnapshotID: f.task.RuntimeConfigSnapshotID, InheritMain: true,
		CreatedAt:               now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	subTurn := createCoreTurn(t, f.store, f.task, "sub-001", "batch-auto-open-sub")
	subToken, err := f.agents.Issue(f.task.ID, "sub-001", subTurn.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	status, subNames, _ := coreMCPToolsList(t, mcpURL, subToken)
	if status != http.StatusOK {
		t.Fatalf("sub tools/list status=%d", status)
	}
	if slices.Contains(subNames, "browser_open") {
		t.Fatalf("sub-agent must not see browser_open: %v", subNames)
	}
	subCall := agentRequest(t, mcpURL, http.MethodPost, subToken, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "browser_open", "arguments": map[string]any{}},
	})
	if subCall.StatusCode != http.StatusForbidden {
		t.Fatalf("sub browser_open status=%d body=%s", subCall.StatusCode, readBody(t, subCall))
	}
	subCall.Body.Close()

	// Start a fresh writable Main turn now that auto-open is enabled.
	retireCoreTurn(t, f.store, subTurn)
	turn, token = browserMCPToken(t, f, f.task, "batch-auto-open-main")

	// browser_status reports auto_open_enabled=true and no sensitive profile metadata.
	statusCall := coreMCPCallTool(t, mcpURL, token, "browser_status", map[string]any{})
	if statusCall.Status != http.StatusOK || statusCall.IsError {
		t.Fatalf("browser_status=%#v", statusCall)
	}
	if strings.Contains(statusCall.Text, profile1) || strings.Contains(statusCall.Text, "Work Edge") {
		t.Fatalf("browser_status leaked profile info: %s", statusCall.Text)
	}
	var statusBody struct {
		Total           int  `json:"total"`
		AutoOpenEnabled bool `json:"auto_open_enabled"`
	}
	if err := json.Unmarshal([]byte(statusCall.Text), &statusBody); err != nil {
		t.Fatal(err)
	}
	if statusBody.Total != 0 || !statusBody.AutoOpenEnabled {
		t.Fatalf("statusBody=%+v", statusBody)
	}

	// Passing profile_id to browser_open is rejected (no cross-profile escalation).
	escalate := coreMCPCallTool(t, mcpURL, token, "browser_open", map[string]any{"profile_id": profile2})
	if escalate.Status != http.StatusOK || !escalate.IsError {
		t.Fatalf("expected browser_open with profile_id to fail: %#v", escalate)
	}

	// Main calls browser_open without url -> opens shared_window grant on profile1.
	firstOpen := coreMCPCallTool(t, mcpURL, token, "browser_open", map[string]any{})
	if firstOpen.Status != http.StatusOK || firstOpen.IsError {
		t.Fatalf("first browser_open=%#v", firstOpen)
	}
	if strings.Contains(firstOpen.Text, profile1) || strings.Contains(firstOpen.Text, "Work Edge") {
		t.Fatalf("browser_open leaked profile info: %s", firstOpen.Text)
	}
	var openRes struct {
		OK           bool     `json:"ok"`
		GrantID      string   `json:"grant_id"`
		Reused       bool     `json:"reused"`
		SharedWindow bool     `json:"shared_window"`
		Capabilities []string `json:"capabilities"`
	}
	if err := json.Unmarshal([]byte(firstOpen.Text), &openRes); err != nil {
		t.Fatal(err)
	}
	if !openRes.OK || openRes.GrantID == "" || openRes.Reused || !openRes.SharedWindow {
		t.Fatalf("first openRes=%+v", openRes)
	}
	if !slices.Contains(openRes.Capabilities, domain.BrowserCapabilityCookies) {
		t.Fatalf("expected cookies capability, got %v", openRes.Capabilities)
	}

	// Second call idempotently reuses the same grant and opens sanitized optional url.
	secondOpen := coreMCPCallTool(t, mcpURL, token, "browser_open", map[string]any{
		"url": "https://user:secret@example.com/docs?token=abc#top",
	})
	if secondOpen.Status != http.StatusOK || secondOpen.IsError {
		t.Fatalf("second browser_open=%#v", secondOpen)
	}
	if strings.Contains(secondOpen.Text, "secret") || strings.Contains(secondOpen.Text, "token=abc") {
		t.Fatalf("browser_open leaked URL credentials/query: %s", secondOpen.Text)
	}
	var openRes2 struct {
		GrantID string `json:"grant_id"`
		Reused  bool   `json:"reused"`
		Tab     struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		} `json:"tab"`
	}
	if err := json.Unmarshal([]byte(secondOpen.Text), &openRes2); err != nil {
		t.Fatal(err)
	}
	if openRes2.GrantID != openRes.GrantID || !openRes2.Reused || openRes2.Tab.ID == "" || openRes2.Tab.URL != "https://example.com/docs" {
		t.Fatalf("second openRes=%+v", openRes2)
	}

	// Audit row records browser_grant.auto_open.
	audits, err := f.store.BrowserAuditEvents(ctx, "browser_grant.auto_open", 10)
	if err != nil || len(audits) == 0 {
		t.Fatalf("expected browser_grant.auto_open audit, got %+v err=%v", audits, err)
	}

	// Channel-hosted Turn cannot call browser_open even when grant exists.
	retireCoreTurn(t, f.store, turn)
	hostedTurn, hostedToken := browserMCPToken(t, f, f.task, "batch-auto-open-hosted")
	seedKnowledgeMCPInbox(t, filepath.Join(f.store.DataDir(), "aha2.db"), f.task, hostedTurn, "channel:conversation_host")
	hostedCall := agentRequest(t, mcpURL, http.MethodPost, hostedToken, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "browser_open", "arguments": map[string]any{}},
	})
	if hostedCall.StatusCode != http.StatusForbidden {
		t.Fatalf("channel-hosted browser_open status=%d body=%s", hostedCall.StatusCode, readBody(t, hostedCall))
	}
	hostedCall.Body.Close()

	// Turning switch off keeps running session alive and reports has_active_session=true.
	res, payload = f.do(t, http.MethodPut, "/api/v1/tasks/"+f.task.ID+"/browser/auto-open", map[string]any{
		"enabled": false,
	})
	if res.StatusCode != http.StatusOK || payload["has_active_session"] != true {
		t.Fatalf("disable auto-open status=%d payload=%#v", res.StatusCode, payload)
	}
	autoOpen = payload["auto_open"].(map[string]any)
	if autoOpen["enabled"] != false || autoOpen["profile_id"] != profile1 {
		t.Fatalf("expected profile preserved on disable: %#v", autoOpen)
	}

	// Completed (read-only) task rejects PUT /browser/auto-open with 409.
	completedAt := time.Now().UTC().Format(time.RFC3339Nano)
	if err := f.store.UpdateTaskStatus(ctx, f.task.ID, f.task.Status, domain.TaskCompleted, completedAt, completedAt); err != nil {
		t.Fatal(err)
	}
	res, _ = f.do(t, http.MethodPut, "/api/v1/tasks/"+f.task.ID+"/browser/auto-open", map[string]any{
		"enabled": true, "profile_id": profile1,
	})
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("completed task auto-open update status=%d, want 409", res.StatusCode)
	}

	// Read-only workspace task rejects PUT /browser/auto-open with 403 task_read_only.
	roWorkspace := domain.Workspace{
		ID: domain.NewID("workspace"), ProjectID: f.task.ProjectID, Name: "ReadOnly WS",
		Locality: "local", Transport: "native", RootPath: t.TempDir(),
		Health: "ready", ReadOnly: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := f.store.CreateWorkspace(ctx, roWorkspace); err != nil {
		t.Fatal(err)
	}
	roTask := f.task
	roTask.ID = domain.NewID("task")
	roTask.Code = "RO-1"
	roTask.WorkspaceID = roWorkspace.ID
	roTask.Status = domain.TaskActive
	roTask.ReadOnly = true
	if err := f.store.CreateTask(ctx, roTask); err != nil {
		t.Fatal(err)
	}
	res, payload = f.do(t, http.MethodPut, "/api/v1/tasks/"+roTask.ID+"/browser/auto-open", map[string]any{
		"enabled": true, "profile_id": profile1,
	})
	if res.StatusCode != http.StatusForbidden || payload["error"] != "task_read_only" {
		t.Fatalf("read-only task auto-open update status=%d payload=%#v", res.StatusCode, payload)
	}
}

func TestBrowserAutoOpenInvalidURLAndOpenTabFailureLeaveNoOrphanGrant(t *testing.T) {
	ctx := context.Background()
	host := browsertest.New()
	f := newBrowserAPIFixture(t, host)

	res, payload := f.do(t, http.MethodPost, "/api/v1/browser/profiles", map[string]any{"browser_kind": "edge", "name": "Work Edge"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create profile: %d %#v", res.StatusCode, payload)
	}
	profileID := payload["profile"].(map[string]any)["id"].(string)

	res, payload = f.do(t, http.MethodPut, "/api/v1/tasks/"+f.task.ID+"/browser/auto-open", map[string]any{
		"enabled": true, "profile_id": profileID,
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("enable auto-open: %d %#v", res.StatusCode, payload)
	}

	_, token := browserMCPToken(t, f, f.task, "batch-auto-open-bad-url")
	mcpURL := browserMCPURL(f)

	// 1. Invalid URL (javascript:alert(1)) must fail before opening any grant/window.
	badURL := coreMCPCallTool(t, mcpURL, token, "browser_open", map[string]any{
		"url": "javascript:alert(1)",
	})
	if badURL.Status != http.StatusOK || !badURL.IsError || !strings.HasPrefix(badURL.Text, "browser_url_invalid:") {
		t.Fatalf("expected browser_url_invalid, got %#v", badURL)
	}
	grants, err := f.store.BrowserTaskGrants(ctx, f.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	activeCount := 0
	now := time.Now().UTC()
	for _, g := range grants {
		if g.Active(now) {
			activeCount++
		}
	}
	if activeCount != 0 {
		t.Fatalf("expected 0 active grants after invalid URL failure, got %d (%+v)", activeCount, grants)
	}

	// 2. Host OpenTab failure on a brand-new (!reused) grant must revoke that grant cleanly.
	host.FailOpenTab = errors.New("simulated host tab failure")
	tabFail := coreMCPCallTool(t, mcpURL, token, "browser_open", map[string]any{
		"url": "https://example.com/start",
	})
	host.FailOpenTab = nil
	if tabFail.Status != http.StatusOK || !tabFail.IsError {
		t.Fatalf("expected OpenTab failure error, got %#v", tabFail)
	}
	grants, err = f.store.BrowserTaskGrants(ctx, f.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	activeCount = 0
	now = time.Now().UTC()
	for _, g := range grants {
		if g.Active(now) {
			activeCount++
		}
	}
	if activeCount != 0 {
		t.Fatalf("expected 0 active grants after OpenTab rollback, got %d (%+v)", activeCount, grants)
	}
}

func TestBrowserAutoOpenErrorCodeAllowlistAndSSEEvents(t *testing.T) {
	// S3: verify all newly added auto-open error codes pass safeAgentOperationCode intact.
	for _, code := range []string{
		"browser_auth_required",
		"browser_session_not_ready",
		"browser_session_changed",
		"browser_profile_host_mismatch",
		"browser_auto_open_disabled",
		"browser_auto_open_profile_missing",
		"browser_url_invalid",
	} {
		got := safeAgentOperationCode([]byte(`{"ok":false,"error":"` + code + `"}`))
		if got != code {
			t.Fatalf("safeAgentOperationCode(%q) = %q, want %q", code, got, code)
		}
	}

	host := browsertest.New()
	f := newBrowserAPIFixture(t, host)
	res, payload := f.do(t, http.MethodPost, "/api/v1/browser/profiles", map[string]any{"browser_kind": "edge", "name": "Auth Edge"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create profile: %d %#v", res.StatusCode, payload)
	}
	profileID := payload["profile"].(map[string]any)["id"].(string)
	res, payload = f.do(t, http.MethodPut, "/api/v1/tasks/"+f.task.ID+"/browser/auto-open", map[string]any{
		"enabled": true, "profile_id": profileID,
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("enable auto-open: %d %#v", res.StatusCode, payload)
	}
	_, token := browserMCPToken(t, f, f.task, "batch-auto-open-auth")
	mcpURL := browserMCPURL(f)

	// End-to-end S3: host returning auth_required surfaces browser_auth_required (not operation_failed).
	host.OpenState = domain.BrowserSessionStateAuthRequired
	authCall := coreMCPCallTool(t, mcpURL, token, "browser_open", map[string]any{})
	if authCall.Status != http.StatusOK || !authCall.IsError || !strings.HasPrefix(authCall.Text, "browser_auth_required:") {
		t.Fatalf("expected browser_auth_required, got %#v", authCall)
	}

	// Reset profile to ready and subscribe to Task Hub events to verify SSE delivery (Sequence > 0).
	host.OpenState = domain.BrowserSessionStateReady
	_, _ = f.do(t, http.MethodDelete, "/api/v1/browser/profiles/"+profileID+"/session", nil)

	events, unsubscribe := f.app.Hub().Subscribe(f.task.ID)
	defer unsubscribe()
	openCall := coreMCPCallTool(t, mcpURL, token, "browser_open", map[string]any{})
	if openCall.Status != http.StatusOK || openCall.IsError {
		t.Fatalf("browser_open=%#v", openCall)
	}
	var opened struct {
		GrantID string `json:"grant_id"`
	}
	if err := json.Unmarshal([]byte(openCall.Text), &opened); err != nil || opened.GrantID == "" {
		t.Fatalf("decode open=%s err=%v", openCall.Text, err)
	}
	expectGrantEvent := func(label string) {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case ev := <-events:
				if ev.Type == "browser_grant_changed" {
					if ev.Sequence <= 0 {
						t.Fatalf("%s published browser_grant_changed with Sequence=%d, want > 0 for SSE delivery", label, ev.Sequence)
					}
					return
				}
			case <-deadline:
				t.Fatalf("%s did not publish browser_grant_changed event", label)
			}
		}
	}
	expectGrantEvent("browser_open")

	releaseCall := coreMCPCallTool(t, mcpURL, token, "browser_release", map[string]any{"grant_id": opened.GrantID})
	if releaseCall.Status != http.StatusOK || releaseCall.IsError {
		t.Fatalf("browser_release=%#v", releaseCall)
	}
	expectGrantEvent("browser_release")
}
