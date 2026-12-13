package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestAgentChannelMCPRequiresCapabilityAndLiveTurn(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	appService := app.NewService(database, nil, nil)
	capabilities := agentapi.NewCapabilities()
	server := httptest.NewServer(New(Config{
		Store: database, App: appService, AgentCapabilities: capabilities,
	}).Handler())
	defer server.Close()

	response := agentRequest(t, server.URL+"/api/v1/agent/channel/mcp", http.MethodPost, "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
	})
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()

	response = agentRequest(t, server.URL+"/api/v1/agent/channel/mcp", http.MethodPost, "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
	})
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized tools/list status=%d", response.StatusCode)
	}
	response.Body.Close()

	token, err := capabilities.Issue("task-mcp", "main", "turn-mcp", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	response = agentRequest(t, server.URL+"/api/v1/agent/channel/mcp", http.MethodPost, token, map[string]any{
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
	if response.StatusCode != http.StatusOK || initialized.Result.ServerInfo.Name != "aha2-channel" {
		t.Fatalf("initialize status=%d payload=%#v", response.StatusCode, initialized)
	}

	response = agentRequest(t, server.URL+"/api/v1/agent/channel/mcp", http.MethodPost, token, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/list",
	})
	var listed struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	decodeResponse(t, response, &listed)
	if response.StatusCode != http.StatusOK || len(listed.Result.Tools) != 0 {
		t.Fatalf("tools status=%d payload=%#v", response.StatusCode, listed)
	}
	response = agentRequest(t, server.URL+"/api/v1/agent/channel/mcp", http.MethodPost, token, map[string]any{
		"jsonrpc": "2.0", "method": "notifications/initialized",
	})
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("notification status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()

	// A token without a live group-routed Turn cannot silently reply. The call
	// reports a tool error instead of writing a delivery.
	response = agentRequest(t, server.URL+"/api/v1/agent/channel/mcp", http.MethodPost, token, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{
			"name": "channel_reply", "arguments": map[string]any{"message": "不应发送"},
		},
	})
	var called struct {
		Result struct {
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	decodeResponse(t, response, &called)
	if response.StatusCode != http.StatusOK || !called.Result.IsError {
		t.Fatalf("unrouted reply status=%d payload=%#v", response.StatusCode, called)
	}
}

func TestChannelDocumentMCPDispatch(t *testing.T) {
	h := newCoreMCPHarness(t)
	task := createHardwareAPITask(t, h.database)
	turn := createCoreTurn(t, h.database, task, "main", "batch-document-web")
	seedKnowledgeMCPInbox(t, h.dbPath, task, turn, `raw:{"source":"owner_web"}`)
	token := h.issue(task.ID, turn.AgentID, turn.ID)
	url := h.server.URL + "/api/v1/agent/channel/mcp"
	args := map[string]any{"url": "https://example.feishu.cn/wiki/mock-token"}
	check := func(token string, listed bool, wantError string) {
		t.Helper()
		status, names, _ := coreMCPToolsList(t, url, token)
		for _, name := range []string{app.ChannelDocumentToolName, app.ChannelDocumentMediaToolName, app.ChannelDocumentWriteToolName} {
			if status != http.StatusOK || slices.Contains(names, name) != listed {
				t.Fatalf("status=%d tools=%v, want %s listed=%v", status, names, name, listed)
			}
			toolArgs := args
			if name == app.ChannelDocumentWriteToolName {
				toolArgs = maps.Clone(args)
				toolArgs["action"] = "list_blocks"
			}
			call := coreMCPCallTool(t, url, token, name, toolArgs)
			if !call.IsError || !strings.HasPrefix(call.Text, wantError) {
				t.Fatalf("%s call=%#v, want %q", name, call, wantError)
			}
		}
		t.Logf("tools/list status=%d tools=%v outcome=%s", status, names, wantError)
	}
	check(token, true, "channel_doc_instance_unavailable:")
	if _, names, _ := coreMCPToolsList(t, url, token); !slices.Equal(names, []string{app.ChannelDocumentToolName, app.ChannelDocumentMediaToolName, app.ChannelDocumentWriteToolName}) {
		t.Fatalf("unbound Main tools=%v, want only the document tools", names)
	}

	seedControlChannel(t, h.database, task, turn, "active_route")
	// This real route belongs to the test provider, so passing the gate must
	// reach provider selection, and must not touch the network.
	check(token, true, "channel_doc_unsupported_provider")
	route, other := alternateDocumentInstance(t, h, task)
	args["channel_instance_id"] = other.InstanceID
	check(token, true, "channel_doc_unsupported_provider") // Owner's Web input can select another owned instance.

	// A live group message confines even a Turn with Owner input to its route.
	seedDocumentChannelInbox(t, h, task, turn, route, true)
	check(token, true, "channel_doc_instance_forbidden")
	args["channel_instance_id"] = route.InstanceID
	check(token, true, "channel_doc_unsupported_provider")
	delete(args, "channel_instance_id")
	check(token, true, "channel_doc_unsupported_provider")

	// A second group on another instance joins the Task. The Turn that came
	// from the first group keeps that group's instance and still cannot pick
	// the other one.
	rebound, err := h.database.ActivateOwnerChannelTaskRoute(h.ctx, other.InstanceID, other.ID, task.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	check(token, true, "channel_doc_unsupported_provider")
	args["channel_instance_id"] = other.InstanceID
	check(token, true, "channel_doc_instance_forbidden")
	delete(args, "channel_instance_id")
	// Unbinding the source group cannot hand the remaining group's
	// credentials to a Turn with provenance from the old conversation, even
	// when both are the same owner.
	if err := h.database.ExitOwnerChannelTaskRoute(h.ctx, route.ID, task.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	check(token, false, app.ErrAgentCallForbidden.Error())
	if err := h.database.ExitOwnerChannelTaskRoute(h.ctx, rebound.ID, task.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Once unbound, neither a live channel message nor an initial one can use
	// the ordinary Task's unbound fallback, even alongside the owner's Web input.
	check(token, false, app.ErrAgentCallForbidden.Error())
	retireCoreTurn(t, h.database, turn)
	channelTurn := createCoreTurn(t, h.database, task, "main", "batch-document-channel")
	seedDocumentChannelInbox(t, h, task, channelTurn, route, false)
	check(h.issue(task.ID, channelTurn.AgentID, channelTurn.ID), false, app.ErrAgentCallForbidden.Error())
	retireCoreTurn(t, h.database, channelTurn)
	legacyTurn := createCoreTurn(t, h.database, task, "main", "batch-document-legacy-channel")
	seedDocumentInbox(t, h, task, legacyTurn, "owner", "owner_message", `{"channel_receipt_id":"fixture"}`, false)
	check(h.issue(task.ID, legacyTurn.AgentID, legacyTurn.ID), false, app.ErrAgentCallForbidden.Error())
	retireCoreTurn(t, h.database, legacyTurn)
	sub := createCoreTurn(t, h.database, task, "sub-001", "")
	check(h.issue(task.ID, sub.AgentID, sub.ID), false, app.ErrAgentCallForbidden.Error())
	check(token, false, app.ErrAgentTurnInactive.Error())
}

func TestPetChannelDocumentMCPDispatch(t *testing.T) {
	h := newCoreMCPHarness(t)
	base := createHardwareAPITask(t, h.database)
	pet := createPetDomainHTTPTask(t, h, base)
	turn := createCoreTurn(t, h.database, pet, "main", "batch-pet-document")
	seedKnowledgeMCPInbox(t, h.dbPath, pet, turn, `raw:{"source":"owner_web"}`)
	token := h.issue(pet.ID, turn.AgentID, turn.ID)
	url := h.server.URL + "/api/v1/pet/mcp"
	args := map[string]any{"url": "https://example.feishu.cn/wiki/mock-token"}

	status, names, _ := coreMCPToolsList(t, url, token)
	if status != http.StatusOK || !slices.Contains(names, app.ChannelDocumentToolName) || slices.Contains(names, app.ChannelDocumentMediaToolName) {
		t.Fatalf("pet channel document tool missing: status=%d tools=%v", status, names)
	}
	call := coreMCPCallTool(t, url, token, app.ChannelDocumentToolName, args)
	if !call.IsError || !strings.HasPrefix(call.Text, "channel_doc_instance_unavailable:") {
		t.Fatalf("unbound pet did not reach instance selection: %#v", call)
	}
	seedControlChannel(t, h.database, pet, turn, "active_route")
	call = coreMCPCallTool(t, url, token, app.ChannelDocumentToolName, args)
	if !call.IsError || !strings.HasPrefix(call.Text, "channel_doc_unsupported_provider:") {
		t.Fatalf("bound pet did not use its binding: %#v", call)
	}
	route, other := alternateDocumentInstance(t, h, pet)
	seedDocumentChannelInbox(t, h, pet, turn, route, false)
	args["channel_instance_id"] = other.InstanceID
	call = coreMCPCallTool(t, url, token, app.ChannelDocumentToolName, args)
	if !call.IsError || !strings.HasPrefix(call.Text, "channel_doc_instance_forbidden:") {
		t.Fatalf("channel-sourced pet Turn selected another instance: %#v", call)
	}
	delete(args, "channel_instance_id")
	// An inconsistent active route cannot turn into the pet's unbound
	// fallback, even if a second ready instance belongs to the same owner.
	// No service path can create such a route, so the fixture writes it.
	raw, err := sql.Open("sqlite", h.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(h.ctx, `UPDATE channel_task_routes SET instance_id=? WHERE id=?`, other.InstanceID, route.ID); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	status, names, _ = coreMCPToolsList(t, url, token)
	if status != http.StatusOK || slices.Contains(names, app.ChannelDocumentToolName) ||
		slices.Contains(names, app.ChannelDocumentWriteToolName) {
		t.Fatalf("pet exposed document tools with a mismatched route: status=%d tools=%v", status, names)
	}
	call = coreMCPCallTool(t, url, token, app.ChannelDocumentToolName, args)
	if call.Status != http.StatusForbidden {
		t.Fatalf("mismatched route used another instance: %#v", call)
	}
	if _, err := h.database.ActivateOwnerChannelTaskRoute(h.ctx, route.InstanceID, route.ConversationID, pet.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	assistant, err := h.database.EnsureOwnerAssistant(h.ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.database.UpdateOwnerPetPermissions(h.ctx, assistant.ID, false, false, false, false, false, false, false, false, now); err != nil {
		t.Fatal(err)
	}
	status, names, _ = coreMCPToolsList(t, url, token)
	if status != http.StatusOK || slices.Contains(names, app.ChannelDocumentToolName) ||
		slices.Contains(names, app.ChannelDocumentWriteToolName) {
		t.Fatalf("pet tool exposed after permission revocation: status=%d tools=%v", status, names)
	}
	call = coreMCPCallTool(t, url, token, app.ChannelDocumentToolName, args)
	if call.Status != http.StatusForbidden {
		t.Fatalf("permission revocation did not block manual call: %#v", call)
	}

	// A live ordinary Task's capability is insufficient on the pet endpoint.
	foreign := createCoreTurn(t, h.database, base, "main", "")
	call = coreMCPCallTool(t, url, h.issue(base.ID, foreign.AgentID, foreign.ID), app.ChannelDocumentToolName, args)
	if call.Status != http.StatusForbidden {
		t.Fatalf("foreign capability entered pet dispatch: %#v", call)
	}
}

func alternateDocumentInstance(t *testing.T, h *coreMCPHarness, task domain.Task) (domain.ChannelTaskRoute, domain.ChannelConversation) {
	t.Helper()
	route, err := h.database.ActiveChannelTaskRouteForTask(h.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	instance, err := h.database.ChannelInstance(h.ctx, route.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	instance.ID, instance.ProviderTenantID, instance.Name = domain.NewID("channel"), "other-tenant", "Other channel"
	endpoint := domain.ChannelEndpoint{ID: domain.NewID("endpoint"), InstanceID: instance.ID,
		Kind: domain.ChannelEndpointGroupDigitalHuman, Enabled: true, CreatedAt: now, UpdatedAt: now}
	if err := h.database.CreateChannelInstance(h.ctx, instance, []domain.ChannelEndpoint{endpoint}); err != nil {
		t.Fatal(err)
	}
	conversation := domain.ChannelConversation{ID: domain.NewID("conversation"), InstanceID: instance.ID, EndpointID: endpoint.ID,
		ScopeKeyVersion: 1, ScopeKey: "alternate", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := h.database.CreateChannelConversation(h.ctx, conversation, domain.ChannelSession{ID: domain.NewID("session"),
		ConversationID: conversation.ID, Generation: 1, Mode: "task_route", Status: "active", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	return route, conversation
}

func seedDocumentChannelInbox(t *testing.T, h *coreMCPHarness, task domain.Task, turn domain.Turn, route domain.ChannelTaskRoute, live bool) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"channel_context": map[string]any{
			"instance_id": route.InstanceID, "conversation_id": route.ConversationID,
			"route": map[string]any{"mode": "task_route", "target_task_id": task.ID, "route_id": route.ID},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	seedDocumentInbox(t, h, task, turn, "channel", "channel_group_message", string(payload), live)
}

func seedDocumentInbox(t *testing.T, h *coreMCPHarness, task domain.Task, turn domain.Turn, sender, source, payload string, live bool) {
	t.Helper()
	db, err := sql.Open("sqlite", h.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	batchID, deliveredTurn, status := turn.InboxBatchID, "", "claimed"
	if live {
		batchID, deliveredTurn, status = "", turn.ID, "delivered_in_turn"
	}
	_, err = db.ExecContext(h.ctx, `
		INSERT INTO agent_inbox(
			id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,message_id,
			content,payload_json,status,batch_id,created_at,claimed_at,processed_at,delivered_turn_id
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		domain.NewID("inbox"), task.ID, turn.RoundID, turn.AgentID, sender, source, "", turn.InputMessageID,
		"fixture", payload, status, batchID, time.Now().UTC().Format(time.RFC3339Nano), "", "", deliveredTurn)
	if err != nil {
		t.Fatal(err)
	}
}

func TestChannelDocumentNonWebInstanceSelection(t *testing.T) {
	for _, tc := range []struct {
		name, sender, source string
		pet                  bool
	}{
		{name: "pet delegation", sender: "pet", source: "pet_delegate_message"},
		{name: "internal owner label", sender: "owner", source: "owner_message"},
		{name: "unbound pet wake", sender: "aha", source: domain.PetWakeSourceKind, pet: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCoreMCPHarness(t)
			base := createHardwareAPITask(t, h.database)
			seedControlChannel(t, h.database, base, domain.Turn{}, "active_route")
			_, other := alternateDocumentInstance(t, h, base)
			task := base
			path := "/api/v1/agent/channel/mcp"
			if tc.pet {
				task = createPetDomainHTTPTask(t, h, base)
				path = "/api/v1/pet/mcp"
			}

			turn := createCoreTurn(t, h.database, task, "main", "batch-non-web")
			seedDocumentInbox(t, h, task, turn, tc.sender, tc.source, `{}`, false)
			token := h.issue(task.ID, turn.AgentID, turn.ID)
			args := map[string]any{"url": "https://example.feishu.cn/docx/mock-token", "channel_instance_id": other.InstanceID}
			call := coreMCPCallTool(t, h.server.URL+path, token, app.ChannelDocumentToolName, args)
			if !call.IsError || !strings.HasPrefix(call.Text, "channel_doc_instance_forbidden:") {
				t.Fatalf("non-Web input selected another instance: %#v", call)
			}
			delete(args, "channel_instance_id")
			call = coreMCPCallTool(t, h.server.URL+path, token, app.ChannelDocumentToolName, args)
			want := "channel_doc_unsupported_provider:"
			if tc.pet {
				want = "channel_doc_instance_unavailable:"
			}
			if !call.IsError || !strings.HasPrefix(call.Text, want) {
				t.Fatalf("default instance selection failed: %#v", call)
			}
		})
	}
}

func TestChannelDocumentOwnerWebProvenance(t *testing.T) {
	h := newCoreMCPHarness(t)
	server := httptest.NewServer(New(Config{
		Store: h.database, App: h.service, Auth: auth.NewService(h.database, "setup-test", time.Hour),
	}).Handler())
	defer server.Close()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	base := createHardwareAPITask(t, h.database)
	for _, task := range []domain.Task{base, createPetDomainHTTPTask(t, h, base)} {
		if task.Status == domain.TaskDraft {
			stamp := time.Now().UTC().Format(time.RFC3339Nano)
			if err := h.database.UpdateTaskStatus(h.ctx, task.ID, domain.TaskDraft, domain.TaskPreparing, stamp, ""); err != nil {
				t.Fatal(err)
			}
			if err := h.database.UpdateTaskStatus(h.ctx, task.ID, domain.TaskPreparing, domain.TaskActive, stamp, ""); err != nil {
				t.Fatal(err)
			}
		}
		turn := createCoreTurn(t, h.database, task, "main", "")
		response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/tasks/"+task.ID+"/messages",
			map[string]any{"content": "Read the mock document"}, csrf)
		if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusAccepted {
			t.Fatalf("owner Web message status=%d body=%s", response.StatusCode, readBody(t, response))
		}
		response.Body.Close()
		if _, err := h.database.ClaimOwnerInboxForTurn(h.ctx, task.ID, turn.AgentID, turn.RoundID, turn.ID, 0, 10); err != nil {
			t.Fatal(err)
		}
		ownerOnly, err := h.database.ChannelDocumentTurnScope(h.ctx, turn, store.ChannelDocumentBinding{})
		if err != nil || !ownerOnly {
			t.Fatalf("Owner Web message lost its provenance: ownerOnly=%v err=%v", ownerOnly, err)
		}
	}
}
