package httpapi

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/gateway"
)

// petMCPMaxRequestBytes bounds one JSON-RPC request. A 200MiB attachment is
// about 267MiB once base64-encoded, so keep headroom above the storage cap.
// The model's own output limit is the practical ceiling for MCP uploads.
const petMCPMaxRequestBytes int64 = 300 << 20

type petMCPRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type petMCPTool = mcpTool

// petMCP is the MCP endpoint for the pet Task backend. It is loopback-only and
// requires every request to carry a valid Turn capability for the pet Task:
// read-only tools are not anonymous either, because the loopback address is
// reachable by the SSH stdio proxy, the reverse tunnel and any local process.
func (s *Server) petMCP(writer http.ResponseWriter, request *http.Request) {
	if !petMCPLocalRequest(request) {
		writeError(writer, http.StatusForbidden, "pet_mcp_local_only")
		return
	}
	claims, ok := agentClaimsFromContext(request.Context())
	if !ok {
		// The route is mounted behind withAgentCapability; reaching the handler
		// without claims means it was called directly rather than through it.
		writeError(writer, http.StatusUnauthorized, "agent_capability_required")
		return
	}
	if !app.IsPetTaskID(claims.TaskID) {
		writeError(writer, http.StatusForbidden, app.ErrCodePetIdentityRequired)
		return
	}
	callerTaskID := claims.TaskID
	request.Body = http.MaxBytesReader(writer, request.Body, petMCPMaxRequestBytes)
	var payload petMCPRequest
	if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	respond := func(result any, rpcErr map[string]any) {
		body := map[string]any{"jsonrpc": "2.0", "id": payload.ID}
		if rpcErr != nil {
			body["error"] = rpcErr
		} else {
			body["result"] = result
		}
		writeJSON(writer, http.StatusOK, body)
	}
	switch payload.Method {
	case "initialize":
		respond(map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "aha2-pet", "version": "1.0.0"},
		}, nil)
	case "notifications/initialized", "notifications/cancelled", "notifications/progress":
		// A JSON-RPC notification must not receive a response. Codex's rmcp
		// client treats a JSON result here as a protocol error and drops the
		// whole MCP server, so acknowledge with 202 and an empty body.
		writer.WriteHeader(http.StatusAccepted)
	case "tools/list":
		tools := make([]petMCPTool, 0)
		for _, tool := range s.app.PetMCPTools(request.Context()) {
			if (tool.Name == app.ChannelDocumentToolName || tool.Name == app.ChannelDocumentWriteToolName) && !s.petChannelDocumentAllowed(request, tool.Name == app.ChannelDocumentWriteToolName) {
				continue
			}
			tools = append(tools, petMCPTool{Name: tool.Name, Description: tool.Description, InputSchema: tool.Parameters})
		}
		respond(map[string]any{"tools": tools}, nil)
	case "tools/call":
		var call struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(payload.Params, &call); err != nil || strings.TrimSpace(call.Name) == "" {
			respond(nil, map[string]any{"code": -32602, "message": "invalid tool call"})
			return
		}
		if len(call.Arguments) == 0 {
			call.Arguments = json.RawMessage(`{}`)
		}
		if strings.EqualFold(strings.TrimSpace(call.Name), "aha_send_task_message") {
			current, err := s.app.AgentCallContext(request.Context(), claims, true)
			if err != nil {
				writeAgentControlError(writer, err)
				return
			}
			if !s.app.AgentWriteAllowed(request.Context(), current) {
				writeAgentControlError(writer, app.ErrAgentCallForbidden)
				return
			}
		}
		var text string
		var err error
		switch strings.ToLower(strings.TrimSpace(call.Name)) {
		case app.ChannelDocumentWriteToolName:
			doc, writeErr := s.app.AgentChannelDocumentWrite(request.Context(), claims, true, call.Arguments)
			if errors.Is(writeErr, app.ErrAgentCallForbidden) || errors.Is(writeErr, app.ErrAgentTurnInactive) {
				writeAgentControlError(writer, writeErr)
				return
			}
			err = writeErr
			if err == nil {
				raw, _ := json.Marshal(doc)
				text = string(raw)
			}
		case app.ChannelDocumentToolName:
			current, contextErr := s.app.AgentCallContext(request.Context(), claims, true)
			if contextErr != nil {
				writeAgentControlError(writer, contextErr)
				return
			}
			doc, readErr := s.app.AgentReadPetChannelDocument(request.Context(), current, call.Arguments)
			if errors.Is(readErr, app.ErrAgentCallForbidden) {
				writeAgentControlError(writer, readErr)
				return
			}
			err = readErr
			if err == nil {
				raw, _ := json.Marshal(doc)
				text = string(raw)
			}
		default:
			text, err = s.app.PetMCPToolForTask(request.Context(), callerTaskID, call.Name, call.Arguments)
		}
		if err != nil {
			respond(map[string]any{
				"isError": true,
				"content": []map[string]any{{"type": "text", "text": err.Error()}},
			}, nil)
			return
		}
		respond(map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
		}, nil)
	case "ping":
		respond(map[string]any{}, nil)
	default:
		if strings.HasPrefix(payload.Method, "notifications/") {
			writer.WriteHeader(http.StatusAccepted)
			return
		}
		respond(nil, map[string]any{"code": -32601, "message": "method not found"})
	}
}

func (s *Server) petChannelDocumentAllowed(request *http.Request, write bool) bool {
	claims, _ := agentClaimsFromContext(request.Context())
	call, err := s.app.AgentCallContext(request.Context(), claims, true)
	if err != nil {
		return false
	}
	if write {
		return s.app.PetChannelDocumentWriteTurnAllowed(request.Context(), call)
	}
	return s.app.PetChannelDocumentTurnAllowed(request.Context(), call)
}

func isLoopbackHost(host string) bool {
	ip := net.ParseIP(strings.TrimSpace(host))
	return ip != nil && ip.IsLoopback()
}

// petMCPLocalRequest reports whether the request arrived directly over a
// loopback socket. Proxy headers are rejected as well: a same-host reverse proxy
// or the Agent API tunnel would otherwise make a LAN or workspace request look
// local, and the transport must not launder the source address.
func petMCPLocalRequest(request *http.Request) bool {
	host, _, err := net.SplitHostPort(request.RemoteAddr)
	if err != nil || !isLoopbackHost(host) {
		return false
	}
	if request.Header.Get("Forwarded") != "" ||
		request.Header.Get("X-Forwarded-For") != "" ||
		request.Header.Get("X-Real-IP") != "" {
		return false
	}
	return true
}

// compile-time guard that MCP schemas stay compatible with gateway tools.
var _ = gateway.ChatTool{}
var _ = app.PetToolInfo{}
