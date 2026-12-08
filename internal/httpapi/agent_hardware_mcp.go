package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/hardware"
)

// agentHardwareMCPMaxRequestBytes bounds one JSON-RPC request. Terminal output
// only travels in the response; the request carries identifiers and cursors.
const agentHardwareMCPMaxRequestBytes int64 = 1 << 20

// agentHardwareMCPMaxRequestIDBytes bounds the JSON-RPC id that is copied
// verbatim into every response. A request body up to 1 MiB can otherwise carry
// an id large enough that the fixed response envelope alone exceeds the 64 KiB
// response budget, no matter how the terminal result is trimmed.
const agentHardwareMCPMaxRequestIDBytes = 256

// The terminal read returns a bounded page so one call cannot fill a context
// window. Truncation is explicit and the caller can continue from next_after.
const (
	agentHardwareMCPMaxResponseBytes = 64 << 10
	agentHardwareMCPDefaultLimit     = 100
	agentHardwareMCPMaxLimit         = 1000
)

// agentHardwareMCPIDPattern is the stored hardware group grammar after
// hardwareconfig.NormalizeID: lowercase letters, digits, underscore and hyphen,
// never starting with a separator. Anything else is rejected before a store
// lookup, so traversal fragments never reach the query.
var agentHardwareMCPIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// agentHardwareMCP is the HTTP MCP facade for the read-only Task hardware
// domain. Its injection trigger is independent from the browser domain: the
// Task needs at least one bound hardware group. Every method revalidates the
// Turn capability, AgentCallContext and this domain gate server-side.
func (s *Server) agentHardwareMCP(writer http.ResponseWriter, request *http.Request) {
	if agentCoreMCPForwarded(request) {
		writeError(writer, http.StatusForbidden, "agent_hardware_mcp_forwarded")
		return
	}
	claims, ok := agentClaimsFromContext(request.Context())
	if !ok {
		writeError(writer, http.StatusUnauthorized, "agent_capability_required")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, agentHardwareMCPMaxRequestBytes))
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
	call, err := s.app.AgentDomainCallContext(request.Context(), claims, "hardware", false)
	if err != nil {
		writeAgentControlError(writer, err)
		return
	}
	if !s.app.AgentHardwareMCPAllowed(request.Context(), call) {
		writeError(writer, http.StatusForbidden, "agent_operation_forbidden")
		return
	}
	// The id is echoed into every JSON-RPC response. Reject an oversized one
	// before any tool work with a bounded error that does not echo it.
	if len(payload.ID) > agentHardwareMCPMaxRequestIDBytes {
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": nil,
			"error": map[string]any{"code": -32600, "message": "request id too large"},
		})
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
			"serverInfo":      map[string]any{"name": "aha2-hardware", "version": "1.0.0"},
		})
	case "notifications/initialized", "notifications/cancelled", "notifications/progress":
		writer.WriteHeader(http.StatusAccepted)
	case "ping":
		respond(map[string]any{})
	case "tools/list":
		respond(map[string]any{"tools": s.hardwareMCPToolsFor(s.app.AgentHardwareMCPWriteAllowed(request.Context(), call))})
	case "tools/call":
		s.callAgentHardwareMCPTool(writer, request, call, payload)
	default:
		if strings.HasPrefix(payload.Method, "notifications/") {
			writer.WriteHeader(http.StatusAccepted)
			return
		}
		respondError(-32601, "method not found")
	}
}

func (s *Server) callAgentHardwareMCPTool(writer http.ResponseWriter, request *http.Request, call app.AgentCallContext, payload mcpRequest) {
	respond := func(result any) {
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": payload.ID, "result": result,
		})
	}
	var input struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	// hardwareMCPError is a stable classification with a fixed public message.
	// Store errors, host details and terminal output stay in the server log.
	hardwareMCPError := func(code, message string) {
		respond(map[string]any{
			"isError": true,
			"content": []map[string]any{{"type": "text", "text": code + ": " + message}},
		})
	}
	toolError := func(err error) {
		var operation *agentOperationError
		if errors.As(err, &operation) && operation.Status == http.StatusForbidden {
			writeError(writer, http.StatusForbidden, operation.Code)
			return
		}
		code, message := hardwareMCPErrorCode(err)
		// Only the fixed classification is safe to log: store and host errors
		// can carry terminal content, device paths or credentials.
		log.Printf("agent hardware mcp tool %s failed: %s", input.Name, code)
		hardwareMCPError(code, message)
	}
	invalidToolError := func(message string) {
		respond(map[string]any{
			"isError": true,
			"content": []map[string]any{{"type": "text", "text": "invalid_arguments: " + message}},
		})
	}
	respondJSON := func(value any) {
		data, err := json.Marshal(value)
		if err != nil {
			toolError(errors.New("result could not be encoded"))
			return
		}
		respond(map[string]any{
			"content": []map[string]any{{"type": "text", "text": string(data)}},
		})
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
	if !app.HardwareMCPToolIsKnown(input.Name) {
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": payload.ID,
			"error": map[string]any{"code": -32602, "message": "unknown tool"},
		})
		return
	}
	auditResult := "ok"
	started := time.Now()
	auditIDs := map[string]any{}
	defer func() {
		data := map[string]any{
			"tool": input.Name, "turn_id": call.Turn.ID, "result": auditResult,
			"duration_ms": time.Since(started).Milliseconds(), "argument_keys": coreMCPArgumentKeys(input.Arguments),
		}
		for key, value := range auditIDs {
			data[key] = value
		}
		s.audit(request, "agent.hardware_mcp.call", "task", call.Task.ID, data)
	}()

	if !app.HardwareMCPToolIsRead(input.Name) {
		if !s.app.AgentHardwareMCPWriteAllowed(request.Context(), call) {
			auditResult = "denied"
			writeError(writer, http.StatusForbidden, "agent_operation_forbidden")
			return
		}
		for _, operation := range s.hardwareMCPOperations() {
			if operation.Tool.Name != input.Name {
				continue
			}
			result, err := runAgentMCPOperation(request, operation, input.Arguments)
			if err != nil {
				auditResult = "error"
				toolError(err)
				return
			}
			respondJSON(result)
			return
		}
	}

	switch input.Name {
	case "hardware_list":
		if err := decodeCoreToolArguments(input.Arguments, &struct{}{}); err != nil {
			auditResult = "invalid"
			invalidToolError("hardware_list takes no arguments")
			return
		}
		result, err := s.agentHardwareMCPList(request.Context(), call)
		if err != nil {
			auditResult = "error"
			fail(err)
			return
		}
		respondJSON(result)

	case "hardware_terminal_read":
		var args struct {
			HardwareID string `json:"hardware_id"`
			Transport  string `json:"transport"`
			Encoding   string `json:"encoding"`
			After      int64  `json:"after"`
			Limit      int    `json:"limit"`
		}
		if err := decodeCoreToolArguments(input.Arguments, &args); err != nil {
			auditResult = "invalid"
			invalidToolError("hardware_terminal_read accepts hardware_id, transport, after, limit and encoding")
			return
		}
		hardwareID := strings.TrimSpace(args.HardwareID)
		if !agentHardwareMCPIDPattern.MatchString(hardwareID) {
			auditResult = "invalid"
			invalidToolError("hardware_id must be a bound hardware ID")
			return
		}
		transport := strings.TrimSpace(args.Transport)
		if transport != "" && transport != domain.HardwareTransportSerial && transport != domain.HardwareTransportNetwork {
			auditResult = "invalid"
			invalidToolError("transport must be serial or network")
			return
		}
		if args.After < 0 {
			auditResult = "invalid"
			invalidToolError("after must be a non-negative cursor")
			return
		}
		encoding := args.Encoding
		if encoding == "" {
			encoding = "text"
		}
		if encoding != "text" && encoding != "base64" && encoding != "hex" {
			auditResult = "invalid"
			invalidToolError("encoding must be text, base64 or hex")
			return
		}
		limit := args.Limit
		if limit == 0 {
			limit = agentHardwareMCPDefaultLimit
		}
		if limit < 1 || limit > agentHardwareMCPMaxLimit {
			auditResult = "invalid"
			invalidToolError("limit must be between 1 and 1000")
			return
		}
		result, canonicalID, err := s.agentHardwareMCPTerminalRead(request.Context(), call, payload.ID, hardwareID, transport, encoding, args.After, limit)
		if err != nil {
			auditResult = "error"
			fail(err)
			return
		}
		auditIDs["hardware_id"] = canonicalID
		respondJSON(result)

	default:
		auditResult = "invalid"
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": payload.ID,
			"error": map[string]any{"code": -32602, "message": "unknown tool"},
		})
	}
}

// agentHardwareMCPTransport is the per-transport health view. It never carries
// an endpoint, login status or host diagnostic.
type agentHardwareMCPTransport struct {
	Transport string `json:"transport"`
	Status    string `json:"status"`
	Connected bool   `json:"connected"`
}

// agentHardwareMCPItem is the non-sensitive resource shape. Serial device,
// network host/port/protocol/ssh auth, username, credential ref and password
// state are deliberately absent.
type agentHardwareMCPItem struct {
	HardwareID  string                      `json:"hardware_id"`
	ResourceID  string                      `json:"resource_id,omitempty"`
	Description string                      `json:"description,omitempty"`
	Notes       string                      `json:"notes,omitempty"`
	Mode        string                      `json:"mode"`
	Access      string                      `json:"access"`
	ReadOnly    bool                        `json:"read_only"`
	Transports  []agentHardwareMCPTransport `json:"transports"`
}

// agentHardwareMCPList returns only the groups bound to the calling Task. The
// system-level resource list that the Owner UI uses is never exposed.
func (s *Server) agentHardwareMCPList(ctx context.Context, call app.AgentCallContext) (map[string]any, error) {
	groups, err := s.store.HardwareGroups(ctx, call.Task.ID)
	if err != nil {
		return nil, err
	}
	readOnlyTask := call.Task.Status.Terminal()
	items := make([]agentHardwareMCPItem, 0, len(groups))
	for _, group := range groups {
		readOnly := readOnlyTask || call.Task.ReadOnly || !group.Writable()
		transports := make([]agentHardwareMCPTransport, 0, 2)
		for _, transport := range []string{domain.HardwareTransportSerial, domain.HardwareTransportNetwork} {
			if !group.Supports(transport) {
				continue
			}
			status := disconnectedHardwareStatus(call.Task.ID, group.ID, transport, readOnly)
			if s.hardware != nil {
				status = s.hardware.Status(call.Task.ID, group.ID, transport, readOnly)
			}
			transports = append(transports, agentHardwareMCPTransport{
				Transport: transport, Status: status.Status, Connected: status.Connected,
			})
		}
		items = append(items, agentHardwareMCPItem{
			HardwareID: group.ID, ResourceID: group.ResourceID, Description: group.Description, Notes: group.Notes,
			Mode: group.Mode, Access: group.Access, ReadOnly: readOnly, Transports: transports,
		})
	}
	return map[string]any{"hardware": items, "total": len(items)}, nil
}

// agentHardwareMCPEvent is the terminal row shape. TaskID and HardwareID are
// already known from the enclosing result, so they are not repeated per row.
type agentHardwareMCPEvent struct {
	Sequence  int64     `json:"sequence"`
	Direction string    `json:"direction"`
	Data      string    `json:"data"`
	Encoding  string    `json:"encoding"`
	Source    string    `json:"source,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type agentHardwareMCPTerminal struct {
	HardwareID string                  `json:"hardware_id"`
	Transport  string                  `json:"transport"`
	Items      []agentHardwareMCPEvent `json:"items"`
	Truncated  bool                    `json:"truncated"`
	NextAfter  int64                   `json:"next_after"`
}

// agentHardwareMCPTerminalRead mirrors the HTTP terminal handler: the same
// bound-group lookup, transport default and IO page query. Unbound hardware,
// another Task's hardware and a cross-Project hardware ID all return the same
// hardware_group_not_found, so the tool cannot probe existence. The second
// return value is the canonical bound group ID for the audit row.
func (s *Server) agentHardwareMCPTerminalRead(ctx context.Context, call app.AgentCallContext, requestID json.RawMessage, hardwareID, transport, encoding string, after int64, limit int) (agentHardwareMCPTerminal, string, error) {
	group, err := s.store.HardwareGroup(ctx, call.Task.ID, hardwareID)
	if errors.Is(err, sql.ErrNoRows) {
		return agentHardwareMCPTerminal{}, "", &hardwareMCPError{
			code: "hardware_group_not_found", message: "hardware group is not bound to this Task",
		}
	}
	if err != nil {
		return agentHardwareMCPTerminal{}, "", err
	}
	if transport == "" {
		if group.Supports(domain.HardwareTransportSerial) {
			transport = domain.HardwareTransportSerial
		} else {
			transport = domain.HardwareTransportNetwork
		}
	}
	if !group.Supports(transport) {
		return agentHardwareMCPTerminal{}, "", &hardwareMCPError{
			code: "hardware_transport_invalid", message: "hardware group does not configure that transport",
		}
	}
	page, err := s.hardwareHistoryPage(ctx, group, transport, after, limit)
	if err != nil {
		return agentHardwareMCPTerminal{}, "", &hardwareMCPError{
			code: "hardware_io_failed", message: "terminal output could not be read",
		}
	}
	view := agentHardwareMCPTerminalView(group.ID, transport, encoding, after, page)
	view, err = fitHardwareMCPTerminalResponse(requestID, view, after)
	if err != nil {
		return agentHardwareMCPTerminal{}, "", err
	}
	return view, group.ID, nil
}

// agentHardwareMCPTerminalView bounds one page. NextAfter starts at the
// caller's cursor, so an empty page or a page that exactly catches up never
// moves the cursor backwards; it only advances by events actually returned.
func agentHardwareMCPTerminalView(hardwareID, transport, encoding string, after int64, page domain.HardwareIOPage) agentHardwareMCPTerminal {
	if after < 0 {
		after = 0
	}
	result := agentHardwareMCPTerminal{
		HardwareID: hardwareID, Transport: transport,
		Items: make([]agentHardwareMCPEvent, 0, len(page.Items)), NextAfter: after,
	}
	if encoding == "text" {
		page = hardware.TextHistory(page)
	}
	for _, item := range page.Items {
		if item.Direction == "rx" {
			switch encoding {
			case "base64":
				item.Data = base64.StdEncoding.EncodeToString([]byte(item.Data))
				item.Encoding = encoding
			case "hex":
				item.Data = hex.EncodeToString([]byte(item.Data))
				item.Encoding = encoding
			}
		}
		result.Items = append(result.Items, agentHardwareMCPEvent{
			Sequence: item.Sequence, Direction: item.Direction, Data: item.Data,
			Encoding: item.Encoding, Source: item.Source, CreatedAt: item.CreatedAt,
		})
		if item.Sequence > result.NextAfter {
			result.NextAfter = item.Sequence
		}
	}
	result.Truncated = page.HasMore
	return result
}

// fitHardwareMCPTerminalResponse enforces the 64 KiB cap on the complete
// JSON-RPC response, not just the inner result: the inner JSON is embedded in
// content.text and escaped a second time. Whole trailing events are dropped
// first; a single oversized text event is trimmed in place. Both paths set the
// explicit truncated flag. floor is the caller's cursor, so dropping every
// event never rewinds next_after below it. A candidate that does not fit is
// never returned as success: if even the fixed envelope is over budget
// (for example with an oversized request ID), the read fails closed.
func fitHardwareMCPTerminalResponse(requestID json.RawMessage, result agentHardwareMCPTerminal, floor int64) (agentHardwareMCPTerminal, error) {
	if floor < 0 {
		floor = 0
	}
	fits := func(candidate agentHardwareMCPTerminal) bool {
		inner, err := json.Marshal(candidate)
		if err != nil {
			return false
		}
		return hardwareMCPResponseSize(requestID, inner) <= agentHardwareMCPMaxResponseBytes
	}
	if fits(result) {
		return result, nil
	}
	result.Truncated = true
	// An empty page that still does not fit means the envelope itself exceeds
	// the budget; reject it instead of emitting an oversized success.
	if len(result.Items) == 0 {
		return agentHardwareMCPTerminal{}, errHardwareMCPResponseTooLarge
	}
	prefixCount := sort.Search(len(result.Items), func(index int) bool {
		candidate := result
		candidate.Items = result.Items[:index+1]
		candidate.NextAfter = candidate.Items[index].Sequence
		return !fits(candidate)
	})
	if prefixCount > 0 {
		result.Items = result.Items[:prefixCount]
		result.NextAfter = result.Items[prefixCount-1].Sequence
		return result, nil
	}
	result.Items = result.Items[:1]
	item := result.Items[0]
	result.NextAfter = item.Sequence
	if item.Direction == "rx" && (item.Encoding == "base64" || item.Encoding == "hex") {
		// Never advance the cursor past bytes that could not be returned.
		return agentHardwareMCPTerminal{}, errHardwareMCPResponseTooLarge
	}
	// One event still exceeds the cap. The outer escaping can cost up to four
	// bytes per input byte (quote-heavy output is the worst case), so the byte
	// overrun is not a safe prefix length. Binary-search the longest prefix of
	// Data whose complete response fits, keeping the cursor on this event.
	originalData := item.Data
	prefix := func(length int) string {
		if length >= len(originalData) {
			return originalData
		}
		if length < 0 {
			length = 0
		}
		data := originalData[:length]
		// Never split a UTF-8 sequence at the truncation point.
		for back := 0; back < utf8.UTFMax && len(data) > 0 && !utf8.ValidString(data); back++ {
			data = data[:len(data)-1]
		}
		return data
	}
	best := ""
	low, high := 0, len(item.Data)
	for low <= high {
		middle := low + (high-low)/2
		item.Data = prefix(middle)
		result.Items[0] = item
		if fits(result) {
			best = item.Data
			low = middle + 1
		} else {
			high = middle - 1
		}
	}
	item.Data = best
	result.Items[0] = item
	if fits(result) {
		return result, nil
	}
	// Drop the event and retry the fixed envelope, keeping the cursor at the
	// caller's floor so the page is not replayed. Reject when even that fails.
	result.Items = nil
	result.NextAfter = floor
	if fits(result) {
		return result, nil
	}
	return agentHardwareMCPTerminal{}, errHardwareMCPResponseTooLarge
}

// hardwareMCPResponseSize returns the exact byte count writeJSON emits for one
// text content block, including the trailing newline.
func hardwareMCPResponseSize(requestID json.RawMessage, text []byte) int {
	payload := map[string]any{
		"jsonrpc": "2.0", "id": requestID,
		"result": map[string]any{
			"content": []map[string]any{{"type": "text", "text": string(text)}},
		},
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return agentHardwareMCPMaxResponseBytes + 1
	}
	return len(encoded) + 1
}

// errHardwareMCPResponseTooLarge means the fixed JSON-RPC envelope alone
// exceeds the response budget. The read fails closed rather than emitting a
// result that violates the cap.
var errHardwareMCPResponseTooLarge = errors.New("hardware mcp response exceeds the size budget")

// hardwareMCPError is the stable classification used by the hardware tools.
type hardwareMCPError struct {
	code    string
	message string
}

func (e *hardwareMCPError) Error() string {
	return e.code + ": " + e.message
}

func hardwareMCPErrorCode(err error) (string, string) {
	var operation *agentOperationError
	if errors.As(err, &operation) {
		return operation.Code, operation.Code
	}
	if errors.Is(err, errHardwareMCPResponseTooLarge) {
		return "hardware_response_too_large", "response exceeds the size budget"
	}
	var typed *hardwareMCPError
	if errors.As(err, &typed) {
		return typed.code, typed.message
	}
	// Store and runtime errors can name hosts, devices or credentials; only
	// the server log sees them.
	return "hardware_operation_failed", "hardware operation failed"
}

func agentHardwareMCPTools() []mcpTool {
	object := func(properties map[string]any, required ...string) map[string]any {
		if required == nil {
			required = []string{}
		}
		return map[string]any{
			"type": "object", "properties": properties,
			"required": required, "additionalProperties": false,
		}
	}
	return []mcpTool{
		{
			Name:        "hardware_list",
			Description: "List bound hardware, access and transport health. No credentials, device paths or network settings.",
			InputSchema: object(map[string]any{}),
		},
		{
			Name:        "hardware_terminal_read",
			Description: "Read-only bound terminal history (64 KiB cap). Use base64 or hex for exact received bytes. Continue with next_after.",
			InputSchema: object(map[string]any{
				"hardware_id": map[string]any{
					"type": "string", "minLength": 1, "maxLength": 64,
					"pattern": "^[a-z0-9][a-z0-9_-]{0,63}$", "description": "ID from hardware_list.",
				},
				"transport": map[string]any{
					"type": "string", "enum": []string{"serial", "network"}, "description": "Defaults to the group's transport.",
				},
				"encoding": map[string]any{"type": "string", "enum": []string{"text", "base64", "hex"}, "default": "text"},
				"after": map[string]any{
					"type": "integer", "minimum": 0, "description": "Use next_after; zero reads latest.",
				},
				"limit": map[string]any{
					"type": "integer", "minimum": 1, "maximum": agentHardwareMCPMaxLimit, "default": agentHardwareMCPDefaultLimit,
				},
			}, "hardware_id"),
		},
	}
}
