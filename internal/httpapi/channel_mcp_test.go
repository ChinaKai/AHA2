package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestAgentChannelMCPRequiresCapabilityAndExposesOnlyTwoTools(t *testing.T) {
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
	if response.StatusCode != http.StatusOK || len(listed.Result.Tools) != 4 {
		t.Fatalf("tools status=%d payload=%#v", response.StatusCode, listed)
	}
	if listed.Result.Tools[0].Name != "channel_reply" ||
		listed.Result.Tools[1].Name != "channel_request_permission" ||
		listed.Result.Tools[2].Name != "channel_reply_decision" ||
		listed.Result.Tools[3].Name != "channel_contacts" {
		t.Fatalf("narrow MCP exposed unexpected tools: %#v", listed.Result.Tools)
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
	turn := createCoreTurn(t, h.database, task, "main", "")
	token := h.issue(task.ID, turn.AgentID, turn.ID)
	url := h.server.URL + "/api/v1/agent/channel/mcp"
	args := map[string]any{"url": "https://example.feishu.cn/wiki/mock-token"}
	check := func(token string, listed bool, wantError string) {
		t.Helper()
		status, names, _ := coreMCPToolsList(t, url, token)
		if status != http.StatusOK || slices.Contains(names, app.ChannelDocumentToolName) != listed {
			t.Fatalf("status=%d tools=%v, want listed=%v", status, names, listed)
		}
		call := coreMCPCallTool(t, url, token, app.ChannelDocumentToolName, args)
		if !call.IsError || !strings.HasPrefix(call.Text, wantError) {
			t.Fatalf("call=%#v, want %q", call, wantError)
		}
	}
	check(token, false, app.ErrAgentCallForbidden.Error())

	seedControlChannel(t, h.database, task, turn, "active_route")
	// This real route belongs to the test provider, so passing the gate must
	// reach provider selection, and must not touch the network.
	check(token, true, "channel_doc_unsupported_provider")
	retireCoreTurn(t, h.database, turn)
	sub := createCoreTurn(t, h.database, task, "sub-001", "")
	check(h.issue(task.ID, sub.AgentID, sub.ID), false, app.ErrAgentCallForbidden.Error())
	check(token, false, app.ErrAgentTurnInactive.Error())
}

func TestPetChannelDocumentMCPDispatch(t *testing.T) {
	h := newCoreMCPHarness(t)
	base := createHardwareAPITask(t, h.database)
	pet := createPetDomainHTTPTask(t, h, base)
	turn := createCoreTurn(t, h.database, pet, "main", "")
	token := h.issue(pet.ID, turn.AgentID, turn.ID)
	url := h.server.URL + "/api/v1/pet/mcp"
	args := map[string]any{"url": "https://example.feishu.cn/wiki/mock-token"}

	status, names, _ := coreMCPToolsList(t, url, token)
	if status != http.StatusOK || !slices.Contains(names, app.ChannelDocumentToolName) {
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
	now := time.Now().UTC()
	assistant, err := h.database.EnsureOwnerAssistant(h.ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.database.UpdateOwnerPetPermissions(h.ctx, assistant.ID, false, false, false, false, false, false, false, false, now); err != nil {
		t.Fatal(err)
	}
	status, names, _ = coreMCPToolsList(t, url, token)
	if status != http.StatusOK || slices.Contains(names, app.ChannelDocumentToolName) {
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
