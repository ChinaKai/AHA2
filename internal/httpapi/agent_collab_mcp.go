package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
)

// agentCollabMCPMaxRequestBytes bounds one JSON-RPC request. Collaboration
// payloads are small assignments; batch results never travel back through this
// endpoint as an upload.
const agentCollabMCPMaxRequestBytes int64 = 1 << 20

// agentCollabMCP is the HTTP MCP facade for the collaboration domain. Every
// method — including initialize and tools/list — is mounted behind
// withAgentCapability and revalidates AgentCallContext plus the domain gate, so
// a caller that knows the URL cannot use tool visibility as an authorization
// shortcut. The domain exists only for a Main agent in auto collaboration mode;
// the input that started the Turn, channel or Web, does not change that.
func (s *Server) agentCollabMCP(writer http.ResponseWriter, request *http.Request) {
	if agentCoreMCPForwarded(request) {
		writeError(writer, http.StatusForbidden, "agent_collab_mcp_forwarded")
		return
	}
	claims, ok := agentClaimsFromContext(request.Context())
	if !ok {
		writeError(writer, http.StatusUnauthorized, "agent_capability_required")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, agentCollabMCPMaxRequestBytes))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			writeError(writer, http.StatusRequestEntityTooLarge, "request_too_large")
			return
		}
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	trimmed := bytes.TrimLeft(body, " \t\r\n")
	if len(trimmed) == 0 || trimmed[0] != '{' {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	var payload mcpRequest
	if json.Unmarshal(body, &payload) != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	call, err := s.app.AgentCallContext(request.Context(), claims, false)
	if err != nil {
		writeAgentControlError(writer, err)
		return
	}
	if !s.app.AgentCollabMCPAllowed(request.Context(), call) {
		writeError(writer, http.StatusForbidden, "agent_operation_forbidden")
		return
	}
	respond := func(result any) {
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": payload.ID, "result": result,
		})
	}
	respondError := func(code int, message string) {
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": payload.ID,
			"error": map[string]any{"code": code, "message": message},
		})
	}
	switch payload.Method {
	case "initialize":
		respond(map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "aha2-collab", "version": "1.0.0"},
		})
	case "notifications/initialized", "notifications/cancelled", "notifications/progress":
		writer.WriteHeader(http.StatusAccepted)
	case "ping":
		respond(map[string]any{})
	case "tools/list":
		respond(map[string]any{"tools": agentCollabMCPTools()})
	case "tools/call":
		s.callAgentCollabMCPTool(writer, request, claims, call, payload)
	default:
		if strings.HasPrefix(payload.Method, "notifications/") {
			writer.WriteHeader(http.StatusAccepted)
			return
		}
		respondError(-32601, "method not found")
	}
}

func (s *Server) callAgentCollabMCPTool(writer http.ResponseWriter, request *http.Request, claims agentapi.Claims, call app.AgentCallContext, payload mcpRequest) {
	respond := func(result any) {
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": payload.ID, "result": result,
		})
	}
	var input struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	invalidToolError := func(message string) {
		respond(map[string]any{
			"isError": true,
			"content": []map[string]any{{"type": "text", "text": "invalid_arguments: " + message}},
		})
	}
	respondText := func(text string, isError bool) {
		result := map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
		}
		if isError {
			result["isError"] = true
		}
		respond(result)
	}
	respondJSON := func(value any) {
		data, err := json.Marshal(value)
		if err != nil {
			respondText("collaboration_operation_failed: result could not be encoded", true)
			return
		}
		respondText(string(data), false)
	}
	respondJSONError := func(value any) {
		data, err := json.Marshal(value)
		if err != nil {
			respondText("collaboration_operation_failed: result could not be encoded", true)
			return
		}
		respondText(string(data), true)
	}
	toolError := func(err error) {
		// Tool text is model-visible. Store errors and assignment messages can
		// carry Turn identifiers or other Task detail; operators get the error in
		// the server log and the model gets only the stable classification.
		log.Printf("agent collab mcp tool %s failed: %v", input.Name, err)
		var rejected *app.CollaborationAssignmentError
		if errors.As(err, &rejected) {
			// The existing HTTP contract reports a partial batch as a conflict.
			// Expose the accepted batch and per-action rejection metadata, but
			// never the server-side message text.
			respondJSONError(map[string]any{
				"error":           rejected.Code(),
				"batch_id":        rejected.BatchID,
				"created_agents":  rejected.Created,
				"accepted_agents": rejected.Accepted,
				"rejected_agents": app.CollabMCPRejectionViews(rejected.Rejected),
			})
			return
		}
		code, message := collabMCPErrorCode(err)
		respondText(code+": "+message, true)
	}
	fail := func(err error) {
		switch {
		case errors.Is(err, app.ErrAgentCallForbidden):
			writeError(writer, http.StatusForbidden, "agent_operation_forbidden")
		case errors.Is(err, app.ErrAgentTurnInactive):
			writeError(writer, http.StatusConflict, "agent_turn_inactive")
		default:
			toolError(err)
		}
	}

	if err := json.Unmarshal(payload.Params, &input); err != nil || strings.TrimSpace(input.Name) == "" {
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": payload.ID,
			"error": map[string]any{"code": -32602, "message": "invalid tool call"},
		})
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if len(input.Arguments) == 0 {
		input.Arguments = json.RawMessage(`{}`)
	}
	if !app.CollabMCPToolIsKnown(input.Name) {
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": payload.ID,
			"error": map[string]any{"code": -32602, "message": "unknown tool"},
		})
		return
	}
	auditResult := "ok"
	auditData := map[string]any{}
	started := time.Now()
	defer func() {
		// Batch calls audit metadata only. Config calls also record the verified
		// target and the safe before/after model settings returned by the service.
		auditData["tool"], auditData["turn_id"], auditData["result"] = input.Name, call.Turn.ID, auditResult
		auditData["duration_ms"] = time.Since(started).Milliseconds()
		auditData["argument_keys"] = coreMCPArgumentKeys(input.Arguments)
		s.audit(request, "agent.collab_mcp.call", "task", call.Task.ID, auditData)
	}()

	switch input.Name {
	case "collab_batch_submit":
		var args app.AgentCollabMCPSubmitInput
		if err := decodeCoreToolArguments(input.Arguments, &args); err != nil {
			auditResult = "invalid"
			invalidToolError("collab_batch_submit received an unknown field or malformed action")
			return
		}
		// Record which actions asked for a model, never the selection values
		// of a refused request: the applied runtime is audited by the config
		// events the service emits.
		configured := 0
		for _, action := range args.Actions {
			if action.AgentModelConfigInput != (app.AgentModelConfigInput{}) {
				configured++
			}
		}
		auditData["model_actions"] = configured
		result, err := s.app.AgentCollabMCPSubmit(request.Context(), claims, args)
		if err != nil {
			auditResult = "error"
			fail(err)
			return
		}
		respondJSON(result)

	case "collab_message":
		var args app.AgentSteeringInput
		if err := decodeCoreToolArguments(input.Arguments, &args); err != nil {
			auditResult = "invalid"
			invalidToolError("collab_message accepts only agent_id and message")
			return
		}
		result, err := s.app.SendAgentSteering(request.Context(), claims, args)
		if err != nil {
			auditResult = "error"
			fail(err)
			return
		}
		auditData["target_turn_id"] = result.TurnID
		respondJSON(result)

	case "collab_runtime_options":
		var args struct {
			Backend string `json:"backend"`
		}
		if err := decodeCoreToolArguments(input.Arguments, &args); err != nil {
			auditResult = "invalid"
			invalidToolError("collab_runtime_options accepts only backend")
			return
		}
		options, err := s.app.AgentCollabMCPRuntimeOptions(request.Context(), claims, args.Backend)
		if err != nil {
			auditResult = "error"
			fail(err)
			return
		}
		respondJSON(options)

	case "collab_batch_wait":
		var args struct {
			BatchID        string `json:"batch_id"`
			AfterCursor    int64  `json:"after_cursor"`
			TimeoutSeconds int    `json:"timeout_seconds"`
		}
		if err := decodeCoreToolArguments(input.Arguments, &args); err != nil {
			auditResult = "invalid"
			invalidToolError("collab_batch_wait received an unknown field")
			return
		}
		if strings.TrimSpace(args.BatchID) == "" {
			auditResult = "invalid"
			invalidToolError("collab_batch_wait requires a batch_id")
			return
		}
		if args.AfterCursor < 0 || args.TimeoutSeconds < 0 || args.TimeoutSeconds > 30 {
			auditResult = "invalid"
			invalidToolError("after_cursor must be non-negative and timeout_seconds must be 0-30")
			return
		}
		timeout := time.Duration(args.TimeoutSeconds) * time.Second
		progress, err := s.app.AgentCollabMCPWait(request.Context(), claims, args.BatchID, args.AfterCursor, timeout)
		if err != nil {
			auditResult = "error"
			fail(err)
			return
		}
		respondJSON(progress)

	case "collab_agent_config":
		var args app.AgentCollabMCPConfigInput
		if err := decodeCoreToolArguments(input.Arguments, &args); err != nil || strings.TrimSpace(args.AgentID) == "" {
			auditResult = "invalid"
			invalidToolError("collab_agent_config requires agent_id and accepts only model settings")
			return
		}
		result, err := s.app.AgentCollabMCPConfig(request.Context(), claims, args)
		if err != nil {
			auditResult = "error"
			if coded, ok := app.AsCodedError(err); ok {
				if coded.Code == app.ErrCodeAgentTurnActive {
					writeError(writer, coded.Status, coded.Code)
				} else {
					respondText(coded.Code+": sub-agent model configuration was rejected", true)
				}
				return
			}
			fail(err)
			return
		}
		agent := result.Agent
		auditData["agent_id"], auditData["changed"] = agent.AgentID, result.Changed
		auditData["previous"], auditData["current"] = result.Previous, result.Current
		respondJSON(map[string]any{
			"agent_id": agent.AgentID, "backend": agent.Backend, "model_source": agent.ModelSource,
			"model_id": agent.ModelID, "wire_model": agent.WireModel,
			"reasoning_effort": agent.ReasoningEffort, "fast_mode": agent.FastMode,
		})

	default:
		auditResult = "invalid"
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": payload.ID,
			"error": map[string]any{"code": -32602, "message": "unknown tool"},
		})
	}
}

// collabMCPErrorCode produces a stable machine classification plus a safe
// message. No assignment text, batch result body or store error is included.
func collabMCPErrorCode(err error) (string, string) {
	if coded, ok := app.IsAgentSteeringError(err); ok {
		return coded.Code, coded.Message
	}
	switch {
	case errors.Is(err, app.ErrAgentCallForbidden):
		return "agent_operation_forbidden", "agent operation is forbidden"
	case errors.Is(err, app.ErrAgentTurnInactive):
		return "agent_turn_inactive", "agent turn is not active"
	case errors.Is(err, app.ErrAgentCollaborationRequiresAuto):
		return "collaboration_requires_auto_mode", "collaboration requires auto mode"
	case errors.Is(err, app.ErrAgentLimitReached):
		return "collaboration_agent_limit_reached", "the Task reached its Max Agents limit; no sub-agent was queued"
	case errors.Is(err, app.ErrAgentCollabMCPInvalidInput):
		return "collaboration_input_invalid", "actions must contain 1 to 8 entries with agent_id, title and assignment, and integration_instructions is required"
	case errors.Is(err, app.ErrAgentCollabMCPNothingQueued):
		return "collaboration_no_agents_queued", "no agent assignment was queued"
	case errors.Is(err, app.ErrAgentCollabMCPBatchInvalid):
		return "collaboration_batch_invalid", "batch id is invalid"
	default:
		// A fixed copy here is deliberate: assignment and store errors can carry
		// Turn identifiers or other Task detail, which stay in the server log.
		return "collaboration_operation_failed", "collaboration operation failed"
	}
}

func agentCollabMCPTools() []mcpTool {
	object := func(properties map[string]any, required ...string) map[string]any {
		if required == nil {
			required = []string{}
		}
		return map[string]any{
			"type": "object", "properties": properties,
			"required": required, "additionalProperties": false,
		}
	}
	// The model settings are one set of fields, shared by a batch action and
	// collab_agent_config so both tools select a runtime the same way.
	modelProperties := func(properties map[string]any) map[string]any {
		for name, schema := range map[string]any{
			"backend":           map[string]any{"type": "string"},
			"model_source":      map[string]any{"type": "string", "enum": []string{"provider", "official", "claude_native", "agy_native", "env", "codex_official"}},
			"model_id":          map[string]any{"type": "string"},
			"wire_model":        map[string]any{"type": "string"},
			"codex_account_id":  map[string]any{"type": "string"},
			"agy_account_id":    map[string]any{"type": "string"},
			"claude_account_id": map[string]any{"type": "string"},
			"account_mode":      map[string]any{"type": "string", "enum": []string{"workspace", "managed"}},
			"reasoning_effort":  map[string]any{"type": "string"},
			"fast_mode":         map[string]any{"type": "boolean"},
			"inherit_main":      map[string]any{"type": "boolean"},
		} {
			properties[name] = schema
		}
		return properties
	}
	actionProperties := modelProperties(map[string]any{
		"agent_id":   map[string]any{"type": "string", "description": "Empty selects next free slot."},
		"title":      map[string]any{"type": "string"},
		"assignment": map[string]any{"type": "string", "description": "Self-contained assignment."},
		"required":   map[string]any{"type": "boolean", "description": "Legacy field."},
	})
	return []mcpTool{
		{
			Name:        "collab_batch_submit",
			Description: "Submit a batch as Main in auto mode. Reassign a sub after its terminal outcome. Model fields are optional; omitted, a new sub follows Main.",
			InputSchema: object(map[string]any{
				"actions": map[string]any{
					"type": "array", "minItems": 1, "maxItems": 8,
					"items": object(actionProperties, "agent_id", "title", "assignment"),
				},
				"integration_instructions": map[string]any{
					"type": "string",
				},
			}, "actions", "integration_instructions"),
		},
		{
			Name:        "collab_batch_wait",
			Description: "Read sub-agent results and completion for this batch. Outcomes already claimed with inbox_wait are omitted. Reuse the batch cursor.",
			InputSchema: object(map[string]any{
				"batch_id": map[string]any{
					"type": "string", "minLength": 1, "description": "Use ID from collab_batch_submit.",
				},
				"after_cursor": map[string]any{
					"type": "integer", "minimum": 0, "default": 0,
				},
				"timeout_seconds": map[string]any{
					"type": "integer", "minimum": 0, "maximum": 30, "default": 20,
				},
			}, "batch_id"),
		},
		{
			Name:        "collab_agent_config",
			Description: "Main edits an existing idle sub in this Task for future Turns. Active sub Turns return agent_turn_active. Only model settings are editable.",
			InputSchema: object(modelProperties(map[string]any{
				"agent_id": map[string]any{"type": "string", "minLength": 1},
			}), "agent_id"),
		},
		{
			Name:        "collab_runtime_options",
			Description: "Read-only: this Task's agents with their runtime, selectable models, and Codex/Agy/Claude managed accounts (id, label, status, quota). Use the IDs in collab_batch_submit or collab_agent_config.",
			InputSchema: object(map[string]any{
				"backend": map[string]any{"type": "string", "description": "Only models of this backend."},
			}),
		},
		{
			Name:        "collab_message",
			Description: "Main sends a short correction or addition to a sub-agent whose Turn is still open in this round, via its live inbox. No new batch or Turn. Refused once that Turn is finalizing or finished. Queued is not yet read: the sub's result says if it was not delivered.",
			InputSchema: object(map[string]any{
				"agent_id": map[string]any{"type": "string", "minLength": 1},
				"message":  map[string]any{"type": "string", "minLength": 1, "maxLength": 4000},
			}, "agent_id", "message"),
		},
	}
}
