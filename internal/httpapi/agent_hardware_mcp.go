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
	"slices"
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
			opRequest := request.WithContext(withAgentHardwareMCPRequestID(request.Context(), payload.ID))
			result, err := runAgentMCPOperation(opRequest, operation, input.Arguments)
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
		var args hardwareTerminalReadArguments
		if err := decodeCoreToolArguments(input.Arguments, &args); err != nil {
			auditResult = "invalid"
			invalidToolError("hardware_terminal_read accepts hardware_id, transport, after, limit, encoding, direction, coalesce, strip_ansi, grep, grep_regex, tail_lines, wait_for, wait_regex and timeout_seconds")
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
		options, problem := args.terminalReadOptions(encoding)
		if problem != "" {
			auditResult = "invalid"
			invalidToolError(problem)
			return
		}
		result, canonicalID, err := s.agentHardwareMCPTerminalRead(request.Context(), call, payload.ID, hardwareID, transport, encoding, args.After, limit, options)
		if err != nil {
			auditResult = "error"
			fail(err)
			return
		}
		auditIDs["hardware_id"] = canonicalID
		respondJSON(result)

	case "hardware_file_materialize":
		var args hardwareMaterializeInput
		if err := decodeCoreToolArguments(input.Arguments, &args); err != nil || args.Transport != "" {
			auditResult = "invalid"
			invalidToolError("hardware_file_materialize accepts hardware_id, source, remote_path, args, filename and timeout_seconds")
			return
		}
		hardwareID := strings.TrimSpace(args.HardwareID)
		if !agentHardwareMCPIDPattern.MatchString(hardwareID) {
			auditResult = "invalid"
			invalidToolError("hardware_id must be a bound hardware ID")
			return
		}
		auditIDs["hardware_id"] = hardwareID
		auditIDs["source"] = args.Source
		result, err := s.agentHardwareMaterialize(request.Context(), call, func() bool {
			return s.app.AgentHardwareMCPWriteAllowed(request.Context(), call)
		}, hardwareID, args)
		if err != nil {
			auditResult = "error"
			fail(err)
			return
		}
		respondJSON(result)

	default:
		auditResult = "invalid"
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": payload.ID,
			"error": map[string]any{"code": -32602, "message": "unknown tool"},
		})
	}
}

// agentHardwareMCPTransport is the per-transport health view. It names the
// protocol and the login state so the caller can pick the right tool, but it
// never carries an endpoint, host, port, device path, ADB serial, username,
// credential reference or host diagnostic.
type agentHardwareMCPTransport struct {
	Transport string `json:"transport"`
	// Protocol is serial, ssh, telnet, adb or raw.
	Protocol string `json:"protocol"`
	// ADBConnection is usb, tcp or wireless for ADB only.
	ADBConnection string `json:"adb_connection,omitempty"`
	Status        string `json:"status"`
	Connected     bool   `json:"connected"`
	// LoginConfigured reports whether stored credentials can log in (or, for
	// SSH, authenticate). ADB has no login and reports false.
	LoginConfigured bool `json:"login_configured"`
	// LoginState is the live login status while connected (authenticated,
	// waiting, username_sent, credentials_sent, login_required, failed,
	// timeout, cancelled, not_configured, read_only) or "disconnected".
	LoginState    string `json:"login_state"`
	Authenticated bool   `json:"authenticated"`
	// ExecTool is the tool that runs one command on this transport.
	ExecTool string `json:"exec_tool"`
}

// agentHardwareMCPItem is the non-sensitive resource shape. Serial device,
// network host/port, ssh auth, username, credential ref and password state
// are deliberately absent.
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
			transports = append(transports, hardwareMCPTransportView(group, transport, status))
		}
		items = append(items, agentHardwareMCPItem{
			HardwareID: group.ID, ResourceID: group.ResourceID, Description: group.Description, Notes: group.Notes,
			Mode: group.Mode, Access: group.Access, ReadOnly: readOnly, Transports: transports,
		})
	}
	return map[string]any{"hardware": items, "total": len(items)}, nil
}

// hardwareMCPTransportView derives the public transport fields. Only
// booleans and fixed vocabulary leave this function.
func hardwareMCPTransportView(group domain.HardwareGroup, transport string, status domain.HardwareTerminalStatus) agentHardwareMCPTransport {
	protocol := hardwareProtocol(group, transport)
	view := agentHardwareMCPTransport{
		Transport: transport, Protocol: protocol, Status: status.Status, Connected: status.Connected,
		ExecTool: "hardware_exec",
	}
	switch protocol {
	case domain.HardwareProtocolADB:
		view.ADBConnection = group.Network.NormalizedADB().ADBConnection
		view.ExecTool = "hardware_adb_exec"
	case domain.HardwareProtocolSSH:
		view.LoginConfigured = group.Username != "" &&
			(group.PasswordConfigured || normalizeHardwareSSHAuth(group.Network.SSHAuth) != domain.HardwareSSHAuthPassword)
	default:
		view.LoginConfigured = group.Username != "" || group.PasswordConfigured
	}
	view.LoginState = "disconnected"
	if status.Connected {
		view.LoginState = status.LoginStatus
		if view.LoginState == "" {
			view.LoginState = "not_configured"
		}
		view.Authenticated = view.LoginState == "authenticated"
	}
	return view
}

func normalizeHardwareSSHAuth(value string) string {
	switch strings.TrimSpace(value) {
	case domain.HardwareSSHAuthPassword, domain.HardwareSSHAuthKey:
		return strings.TrimSpace(value)
	default:
		return domain.HardwareSSHAuthAuto
	}
}

// agentHardwareMCPEvent is the terminal row shape. TaskID and HardwareID are
// already known from the enclosing result, so they are not repeated per row.
type agentHardwareMCPEvent struct {
	Sequence int64 `json:"sequence"`
	// FirstSequence is set on a coalesced row: it covers first_sequence
	// through sequence. The cursor always uses sequence.
	FirstSequence int64     `json:"first_sequence,omitempty"`
	Direction     string    `json:"direction"`
	Data          string    `json:"data"`
	Encoding      string    `json:"encoding"`
	Source        string    `json:"source,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

type agentHardwareMCPTerminal struct {
	HardwareID string                  `json:"hardware_id"`
	Transport  string                  `json:"transport"`
	Items      []agentHardwareMCPEvent `json:"items"`
	// Lines replaces items when grep or tail_lines is used.
	Lines          []string `json:"lines,omitempty"`
	TotalItems     *int     `json:"total_items,omitempty"`
	MatchedLines   *int     `json:"matched_lines,omitempty"`
	LinesTruncated bool     `json:"lines_truncated,omitempty"`
	Truncated      bool     `json:"truncated"`
	NextAfter      int64    `json:"next_after"`
	Matched        *bool    `json:"matched,omitempty"`
	TimedOut       *bool    `json:"timed_out,omitempty"`
	// lineStarts holds the starting row sequence of each line for the fit.
	lineStarts []int64
}

// agentHardwareMCPTerminalRead mirrors the HTTP terminal handler: the same
// bound-group lookup, transport default and IO page query. Unbound hardware,
// another Task's hardware and a cross-Project hardware ID all return the same
// hardware_group_not_found, so the tool cannot probe existence. The second
// return value is the canonical bound group ID for the audit row.
func (s *Server) agentHardwareMCPTerminalRead(ctx context.Context, call app.AgentCallContext, requestID json.RawMessage, hardwareID, transport, encoding string, after int64, limit int, options hardwareTerminalReadOptions) (agentHardwareMCPTerminal, string, error) {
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
	if options.waitMode() {
		view, waitErr := s.agentHardwareMCPTerminalWait(ctx, group, transport, requestID, after, limit, options)
		if waitErr != nil {
			return agentHardwareMCPTerminal{}, "", waitErr
		}
		return view, group.ID, nil
	}
	page, err := s.hardwareHistoryPage(ctx, group, transport, after, limit)
	if err != nil {
		return agentHardwareMCPTerminal{}, "", &hardwareMCPError{
			code: "hardware_io_failed", message: "terminal output could not be read",
		}
	}
	var view agentHardwareMCPTerminal
	switch {
	case encoding != "text":
		scanned := after
		for _, item := range page.Items {
			scanned = max(scanned, item.Sequence)
		}
		if options.Direction != "" && options.Direction != "all" {
			page = filterHardwareIODirection(page, options.Direction)
		}
		view = agentHardwareMCPTerminalView(group.ID, transport, encoding, after, page)
		// Rows of the other direction were scanned too; never rescan them.
		view.NextAfter = max(view.NextAfter, scanned)
		view, err = fitHardwareMCPTerminalResponse(requestID, view, after)
	case options.lineMode():
		view = agentHardwareMCPTerminalTextView(group.ID, transport, after, page, options)
		view, err = fitHardwareMCPTerminalLines(requestID, view, after, options.TailLines > 0)
	default:
		view = agentHardwareMCPTerminalTextView(group.ID, transport, after, page, options)
		view, err = fitHardwareMCPTerminalResponse(requestID, view, after)
	}
	if err != nil {
		return agentHardwareMCPTerminal{}, "", err
	}
	return view, group.ID, nil
}

// agentHardwareMCPTerminalWait waits read-only for new terminal output after
// cursor `after` to match options.WaitFor/WaitRegex, never transmitting any
// bytes to the device. Both read_only and read_write bindings are supported.
func (s *Server) agentHardwareMCPTerminalWait(ctx context.Context, group domain.HardwareGroup, transport string, requestID json.RawMessage, after int64, limit int, options hardwareTerminalReadOptions) (agentHardwareMCPTerminal, error) {
	var liveEvents <-chan hardware.LiveEvent
	if s.hardware != nil {
		if events, cancelSub, err := s.hardware.Subscribe(group.TaskID, group.ID, transport); err == nil {
			liveEvents = events
			defer cancelSub()
		}
	}
	deadline := time.Now().Add(time.Duration(options.TimeoutSeconds) * time.Second)
	scanAfter := after
	firstPoll := true
	var raw []domain.HardwareIOEvent
	rawBytes := 0
	dropped := false
	matched := false
	matchOpts := options
	if matchOpts.Direction == "all" {
		matchOpts.Direction = "rx"
	}
	for {
		if ctx.Err() != nil {
			return agentHardwareMCPTerminal{}, ctx.Err()
		}
		grew := false
		if firstPoll && scanAfter == 0 {
			page, err := s.store.HardwareIOPage(ctx, group.TaskID, group.ID, transport, 0, limit)
			if err != nil {
				if ctx.Err() != nil {
					return agentHardwareMCPTerminal{}, ctx.Err()
				}
				return agentHardwareMCPTerminal{}, &hardwareMCPError{
					code: "hardware_io_failed", message: "terminal output could not be read",
				}
			}
			firstPoll = false
			if page.LatestSequence > scanAfter {
				scanAfter = page.LatestSequence
			}
			for _, item := range page.Items {
				if item.Sequence > scanAfter {
					scanAfter = item.Sequence
				}
				raw = append(raw, item)
				rawBytes += len(item.Data)
				grew = true
			}
			for rawBytes > hardwareWaitBufferBytes && len(raw) > 1 {
				rawBytes -= len(raw[0].Data)
				raw = raw[1:]
				dropped = true
			}
		} else {
			firstPoll = false
			for {
				page, err := s.store.HardwareIOPage(ctx, group.TaskID, group.ID, transport, scanAfter, 500)
				if err != nil {
					if ctx.Err() != nil {
						return agentHardwareMCPTerminal{}, ctx.Err()
					}
					return agentHardwareMCPTerminal{}, &hardwareMCPError{
						code: "hardware_io_failed", message: "terminal output could not be read",
					}
				}
				if len(page.Items) == 0 {
					break
				}
				advanced := false
				for _, item := range page.Items {
					if item.Sequence <= scanAfter {
						continue
					}
					scanAfter = item.Sequence
					advanced = true
					raw = append(raw, item)
					rawBytes += len(item.Data)
					grew = true
				}
				for rawBytes > hardwareWaitBufferBytes && len(raw) > 1 {
					rawBytes -= len(raw[0].Data)
					raw = raw[1:]
					dropped = true
				}
				if !page.HasMore || !advanced {
					break
				}
			}
		}
		if grew {
			redacted := s.redactHardwareHistory(group, domain.HardwareIOPage{Items: slices.Clone(raw)})
			textPage := hardware.TextHistory(redacted)
			items := hardwareTerminalTextItems(textPage.Items, matchOpts)
			for _, line := range hardwareTerminalLines(items) {
				if options.matchesWait(line.text) {
					matched = true
					break
				}
			}
		}
		if matched {
			break
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		timer := time.NewTimer(min(hardwareWaitPollInterval, remaining))
		select {
		case <-ctx.Done():
			timer.Stop()
			return agentHardwareMCPTerminal{}, ctx.Err()
		case <-liveEvents:
			timer.Stop()
		case <-timer.C:
		}
	}
	finalPage := s.redactHardwareHistory(group, domain.HardwareIOPage{Items: slices.Clone(raw), HasMore: dropped})
	view := agentHardwareMCPTerminalTextView(group.ID, transport, after, finalPage, options)
	if scanAfter > view.NextAfter {
		view.NextAfter = scanAfter
	}
	matchedVal := matched
	timedOutVal := !matched
	view.Matched = &matchedVal
	view.TimedOut = &timedOutVal
	if options.lineMode() {
		return fitHardwareMCPTerminalLines(requestID, view, after, options.TailLines > 0)
	}
	return fitHardwareMCPTerminalResponse(requestID, view, after)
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
			Encoding: item.Encoding, Source: hardware.PublicIOSource(item.Source), CreatedAt: item.CreatedAt,
		})
		if item.Sequence > result.NextAfter {
			result.NextAfter = item.Sequence
		}
	}
	result.Truncated = page.HasMore
	return result
}

// filterHardwareIODirection keeps exact rows of one direction unchanged.
func filterHardwareIODirection(page domain.HardwareIOPage, direction string) domain.HardwareIOPage {
	items := make([]domain.HardwareIOEvent, 0, len(page.Items))
	for _, item := range page.Items {
		if item.Direction == direction {
			items = append(items, item)
		}
	}
	page.Items = items
	return page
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
	if errors.Is(err, context.Canceled) {
		return "operation_cancelled", "hardware operation was cancelled"
	}
	if errors.Is(err, errHardwareMCPResponseTooLarge) {
		return "hardware_response_too_large", "response exceeds the size budget"
	}
	if errors.Is(err, app.ErrAgentCallForbidden) {
		return "agent_operation_forbidden", "this call may not perform hardware writes"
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
			Description: "List bound hardware, access, transport protocol, login state, exec_tool and health. No credentials, device paths or network settings.",
			InputSchema: object(map[string]any{}),
		},
		{
			Name:        "hardware_terminal_read",
			Description: "Read terminal history (64 KiB cap); continue with next_after. text merges rows, strips ANSI; wait_for waits read-only (0 TX); grep/tail_lines return lines; base64/hex exact rows.",
			InputSchema: object(map[string]any{
				"hardware_id": map[string]any{
					"type": "string", "minLength": 1, "maxLength": 64,
					"pattern": "^[a-z0-9][a-z0-9_-]{0,63}$", "description": "ID from hardware_list.",
				},
				"transport": map[string]any{
					"type": "string", "enum": []string{"serial", "network"}, "description": "Defaults to group transport.",
				},
				"encoding": map[string]any{"type": "string", "enum": []string{"text", "base64", "hex"}, "default": "text"},
				"after": map[string]any{
					"type": "integer", "minimum": 0, "description": "Use next_after; 0 reads latest.",
				},
				"limit": map[string]any{
					"type": "integer", "minimum": 1, "maximum": agentHardwareMCPMaxLimit, "default": agentHardwareMCPDefaultLimit,
				},
				"direction":       map[string]any{"type": "string", "enum": []string{"all", "rx", "tx"}},
				"coalesce":        map[string]any{"type": "boolean"},
				"strip_ansi":      map[string]any{"type": "boolean"},
				"grep":            map[string]any{"type": "string", "maxLength": hardwareMCPMaxGrepBytes},
				"grep_regex":      map[string]any{"type": "boolean"},
				"tail_lines":      map[string]any{"type": "integer", "minimum": 1, "maximum": hardwareMCPMaxTailLines},
				"wait_for":        map[string]any{"type": "string", "maxLength": hardwareMCPMaxWaitForBytes},
				"wait_regex":      map[string]any{"type": "boolean"},
				"timeout_seconds": map[string]any{"type": "integer", "minimum": 1, "maximum": hardwareMCPMaxWaitTimeoutSec},
			}, "hardware_id"),
		},
		{
			Name:        "hardware_file_materialize",
			Description: "Save a device file (adb_pull, ssh_pull) or ADB stdout (adb_exec, writable only) to your scratch. Returns path, size, sha256, media_type.",
			InputSchema: object(map[string]any{
				"hardware_id": map[string]any{
					"type": "string", "minLength": 1, "maxLength": 64, "pattern": "^[a-z0-9][a-z0-9_-]{0,63}$",
				},
				"source":          map[string]any{"type": "string", "enum": []string{"adb_pull", "adb_exec", "ssh_pull"}},
				"remote_path":     map[string]any{"type": "string", "maxLength": hardwareMaterializeMaxPathBytes},
				"args":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 64},
				"filename":        map[string]any{"type": "string", "maxLength": 128},
				"timeout_seconds": map[string]any{"type": "integer", "minimum": 1, "maximum": hardwareMaterializeMaxTimeout},
			}, "hardware_id", "source"),
		},
	}
}
