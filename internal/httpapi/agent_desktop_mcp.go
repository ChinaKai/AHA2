package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/desktop"
)

// MCP observations default to a bounded JPEG preview. A full-size PNG of a
// large monitor can exceed the 2 MiB operation buffer, and the model reads a
// preview just as well. The HTTP Agent API keeps its full-size default.
const (
	desktopMCPDefaultMaxWidth  = 1280
	desktopMCPDefaultMaxHeight = 720
	desktopMCPDefaultQuality   = 70
	desktopMCPMaxWaitMS        = 5000
)

func (s *Server) desktopMCPOperations() []agentMCPOperation {
	base := func(extra map[string]any, required ...string) map[string]any {
		fields := map[string]any{"session_id": mcpString()}
		for key, value := range extra {
			fields[key] = value
		}
		return mcpObject(fields, append([]string{"session_id"}, required...)...)
	}
	number := map[string]any{"type": "number"}
	return []agentMCPOperation{
		{Tool: mcpTool{Name: "desktop_status", Description: "Read this Task's authorized desktop target and status. No new control or targets.", InputSchema: mcpObject(map[string]any{})}, Handler: s.desktopStatus, Method: http.MethodGet},
		{Tool: mcpTool{Name: "desktop_observe", Description: "Observe the shared target: an image block plus JSON metadata. Defaults 1280x720 q70. desktop_action x,y use logical pixels (0..width-1, 0..height-1), not image pixels: x = image_x / scale_x, y = image_y / scale_y. The observation expires in 30s.", InputSchema: base(map[string]any{"view_id": mcpString(), "max_width": mcpInteger(320, 1920), "max_height": mcpInteger(180, 1080), "quality": mcpInteger(35, 85)})}, Handler: s.desktopObserve, Method: http.MethodGet, QueryFields: []string{"session_id", "view_id", "max_width", "max_height", "quality"}},
		{Tool: mcpTool{Name: "desktop_control", Description: "Register this Turn as agent controller of an existing share. Cannot grant access or change target.", InputSchema: base(map[string]any{"revision": mcpInteger(1, 9007199254740991), "controller": mcpEnum("agent")}, "revision", "controller")}, Handler: s.desktopControl, Method: http.MethodPost, Write: true},
		{Tool: mcpTool{Name: "desktop_action", Description: "Input on the shared surface; kind must be in input_actions. Omit element_id. click/double_click/move/scroll need x,y; drag also end_x,end_y; scroll delta_x/delta_y; text value; key keys; focus nothing. x,y are logical pixels from desktop_observe. No action_id: observation single-use; unique action_id: reuse it for 30s. wait_ms waits after.", InputSchema: base(map[string]any{
			"revision": mcpInteger(1, 9007199254740991), "observation_id": mcpString(), "element_id": mcpString(), "view_id": mcpString(), "action_id": mcpString(),
			"kind": mcpEnum("click", "double_click", "move", "drag", "scroll", "text", "key", "focus"), "value": map[string]any{"type": "string", "maxLength": 4096}, "x": number, "y": number, "end_x": number, "end_y": number, "delta_x": number, "delta_y": number, "button": mcpEnum("left", "right", "middle"), "keys": map[string]any{"type": "array", "items": mcpString(), "maxItems": 16},
			"wait_ms": mcpInteger(0, desktopMCPMaxWaitMS),
		}, "revision", "observation_id", "kind")}, Handler: s.desktopAct, Method: http.MethodPost, Write: true, ResultFields: []string{"ok", "status"}},
		{Tool: mcpTool{Name: "desktop_stop", Description: "Stop only this Task's desktop share.", InputSchema: base(nil)}, Handler: s.agentDesktopStop, Method: http.MethodPost, Write: true},
	}
}

func (s *Server) agentDesktopStop(writer http.ResponseWriter, request *http.Request) {
	claims, ok := agentClaimsFromContext(request.Context())
	if !ok {
		writeError(writer, http.StatusUnauthorized, "agent_capability_required")
		return
	}
	call, err := s.app.AgentCallContext(request.Context(), claims, true)
	if err != nil {
		writeAgentControlError(writer, err)
		return
	}
	if !s.app.AgentDesktopMCPWriteAllowed(request.Context(), call) {
		writeError(writer, http.StatusForbidden, "agent_operation_forbidden")
		return
	}
	request.SetPathValue("id", claims.TaskID)
	s.desktopStop(writer, request)
}

func (s *Server) agentDesktopMCP(writer http.ResponseWriter, request *http.Request) {
	if agentCoreMCPForwarded(request) {
		writeError(writer, http.StatusForbidden, "agent_desktop_mcp_forwarded")
		return
	}
	claims, ok := agentClaimsFromContext(request.Context())
	if !ok {
		writeError(writer, http.StatusUnauthorized, "agent_capability_required")
		return
	}
	call, err := s.app.AgentDomainCallContext(request.Context(), claims, "desktop", false)
	if err != nil {
		writeAgentControlError(writer, err)
		return
	}
	if !s.app.AgentDesktopMCPAllowed(request.Context(), call) {
		writeError(writer, http.StatusForbidden, "agent_operation_forbidden")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, 1<<20))
	if err != nil {
		writeError(writer, http.StatusRequestEntityTooLarge, "request_too_large")
		return
	}
	var payload mcpRequest
	if trimmed := bytes.TrimSpace(body); len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(body, &payload) != nil || len(payload.ID) > 256 {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	respond := func(value any) {
		writeJSON(writer, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": payload.ID, "result": value})
	}
	fail := func(message string) {
		respond(map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": message}}})
	}
	write := s.app.AgentDesktopMCPWriteAllowed(request.Context(), call)
	switch payload.Method {
	case "initialize":
		respond(map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "aha2-desktop", "version": "1.0.0"}})
	case "ping":
		respond(map[string]any{})
	case "tools/list":
		items := []mcpTool{}
		for _, op := range s.desktopMCPOperations() {
			if !op.Write || write {
				items = append(items, op.Tool)
			}
		}
		respond(map[string]any{"tools": items})
	case "tools/call":
		var input struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(payload.Params, &input) != nil {
			fail("invalid_arguments: invalid tool call")
			return
		}
		if len(input.Arguments) == 0 {
			input.Arguments = json.RawMessage(`{}`)
		}
		for _, op := range s.desktopMCPOperations() {
			if op.Tool.Name != input.Name {
				continue
			}
			if op.Write && !write {
				writeError(writer, http.StatusForbidden, "agent_operation_forbidden")
				return
			}
			arguments, waitMS, prepareErr := prepareDesktopMCPArguments(op, input.Arguments)
			var result map[string]any
			callErr := prepareErr
			if callErr == nil {
				result, callErr = runAgentMCPOperation(request, op, arguments)
			}
			code, hint := "", ""
			if callErr != nil {
				code, hint = desktopMCPError(callErr)
			}
			s.audit(request, "agent.desktop_mcp.call", "task", call.Task.ID, map[string]any{"tool": input.Name, "turn_id": call.Turn.ID, "argument_keys": coreMCPArgumentKeys(input.Arguments), "success": callErr == nil, "error": code})
			if callErr != nil {
				fail(code + ": " + hint)
				return
			}
			switch op.Tool.Name {
			case "desktop_observe":
				respond(desktopObserveMCPContent(result))
				return
			case "desktop_action":
				if waitMS > 0 {
					result["waited_ms"] = desktopMCPWait(request, waitMS)
				}
			}
			data, encodeErr := json.Marshal(result)
			if encodeErr != nil {
				fail("operation_failed: result unavailable")
				return
			}
			respond(map[string]any{"content": []map[string]any{{"type": "text", "text": string(data)}}})
			return
		}
		fail("invalid_arguments: unknown tool")
	default:
		if strings.HasPrefix(payload.Method, "notifications/") {
			writer.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": payload.ID, "error": map[string]any{"code": -32601, "message": "method not found"}})
	}
}

// desktopMCPArgumentError carries a fixed, model-facing hint for arguments the
// MCP facade rejects before any handler runs.
type desktopMCPArgumentError struct{ hint string }

func (e *desktopMCPArgumentError) Error() string { return "invalid tool arguments" }

// prepareDesktopMCPArguments validates the tool schema, fills observation
// defaults and removes MCP-only fields (wait_ms) before the shared handler,
// whose JSON decoder rejects unknown fields, sees the request.
func prepareDesktopMCPArguments(op agentMCPOperation, raw json.RawMessage) (json.RawMessage, int, error) {
	if op.Tool.Name != "desktop_observe" && op.Tool.Name != "desktop_action" {
		return raw, 0, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var arguments map[string]any
	if decoder.Decode(&arguments) != nil || decoder.Decode(new(any)) != io.EOF || arguments == nil {
		return nil, 0, &desktopMCPArgumentError{hint: "arguments must be one JSON object"}
	}
	if validateMCPOperation(arguments, op.Tool.InputSchema) != nil {
		if op.Tool.Name == "desktop_observe" {
			return nil, 0, &desktopMCPArgumentError{hint: "desktop_observe needs session_id; optional max_width 320-1920, max_height 180-1080, quality 35-85"}
		}
		return nil, 0, &desktopMCPArgumentError{hint: "desktop_action needs session_id, revision, observation_id and kind; element_id must be omitted or non-empty; wait_ms 0-5000; unknown fields are refused"}
	}
	waitMS := 0
	if op.Tool.Name == "desktop_observe" {
		for key, value := range map[string]int{"max_width": desktopMCPDefaultMaxWidth, "max_height": desktopMCPDefaultMaxHeight, "quality": desktopMCPDefaultQuality} {
			if _, ok := arguments[key]; !ok {
				arguments[key] = json.Number(fmt.Sprint(value))
			}
		}
	} else {
		if hint := desktopActionShapeHint(arguments); hint != "" {
			return nil, 0, &desktopMCPArgumentError{hint: hint}
		}
		if value, ok := arguments["wait_ms"].(json.Number); ok {
			n, _ := value.Int64()
			waitMS = int(n)
		}
		delete(arguments, "wait_ms")
	}
	data, err := json.Marshal(arguments)
	if err != nil {
		return nil, 0, &desktopMCPArgumentError{hint: "arguments could not be encoded"}
	}
	return data, waitMS, nil
}

// desktopActionShapeHint refuses calls that would otherwise silently act at a
// zero coordinate or send an empty input. The handler still validates bounds.
func desktopActionShapeHint(arguments map[string]any) string {
	has := func(key string) bool { _, ok := arguments[key]; return ok }
	switch kind, _ := arguments["kind"].(string); kind {
	case "click", "double_click", "move", "drag", "scroll":
		if !has("x") || !has("y") {
			return kind + " needs x and y in logical pixels (see desktop_observe width/height)"
		}
		if kind == "drag" && (!has("end_x") || !has("end_y")) {
			return "drag needs end_x and end_y in logical pixels"
		}
		if kind == "scroll" && !has("delta_x") && !has("delta_y") {
			return "scroll needs delta_x or delta_y (-2400..2400)"
		}
	case "text":
		if !has("value") {
			return "text needs value"
		}
	case "key":
		if !has("keys") {
			return `key needs keys, for example ["CTRL","L"]`
		}
	}
	return ""
}

// desktopMCPWait pauses after a completed action so UI animation or menus can
// render. Cancellation ends the wait early; the action itself already ran.
func desktopMCPWait(request *http.Request, waitMS int) int {
	started := time.Now()
	timer := time.NewTimer(time.Duration(waitMS) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
		return waitMS
	case <-request.Context().Done():
		return int(time.Since(started) / time.Millisecond)
	}
}

// desktopObserveMCPContent returns the frame as a native MCP image block and
// a compact metadata block without base64. Coordinates for desktop_action are
// always the logical target pixels in width/height; the image may be scaled.
func desktopObserveMCPContent(result map[string]any) map[string]any {
	observation, _ := result["observation"].(map[string]any)
	if observation == nil {
		observation = map[string]any{}
	}
	encoded, _ := observation["image"].(string)
	mime, _ := observation["mime"].(string)
	if mime == "" {
		mime = "image/png"
	}
	// Opaque capture/surface tokens and raw capture errors are not needed by
	// the model; element values may contain private text.
	for _, key := range []string{"image", "surface", "capture_error"} {
		delete(observation, key)
	}
	if elements, ok := observation["elements"].([]any); ok {
		for _, raw := range elements {
			if element, ok := raw.(map[string]any); ok {
				delete(element, "value")
			}
		}
	}
	width, height := desktopMCPNumber(observation["width"]), desktopMCPNumber(observation["height"])
	imageWidth, imageHeight := desktopMCPNumber(observation["preview_width"]), desktopMCPNumber(observation["preview_height"])
	if encoded != "" && (imageWidth == 0 || imageHeight == 0) {
		imageWidth, imageHeight = width, height
	}
	if encoded == "" {
		imageWidth, imageHeight = 0, 0
	}
	meta := map[string]any{
		"ok":                 true,
		"observation":        observation,
		"coordinate_space":   "logical",
		"width":              width,
		"height":             height,
		"image_available":    encoded != "",
		"image_width":        imageWidth,
		"image_height":       imageHeight,
		"observation_ttl_ms": desktop.ObservationTTL.Milliseconds(),
	}
	if encoded != "" && width > 0 && height > 0 {
		scaleX := math.Round(imageWidth/width*10000) / 10000
		scaleY := math.Round(imageHeight/height*10000) / 10000
		meta["scale_x"], meta["scale_y"] = scaleX, scaleY
		meta["coordinate_hint"] = fmt.Sprintf("desktop_action x = image_x * %s, y = image_y * %s; valid x 0..%d, y 0..%d",
			desktopMCPRatio(width, imageWidth), desktopMCPRatio(height, imageHeight), int(width)-1, int(height)-1)
	} else {
		meta["coordinate_hint"] = "no image in this observation; observe again before pointer input"
	}
	metaBytes, _ := json.Marshal(meta)
	content := []map[string]any{}
	if encoded != "" {
		content = append(content, map[string]any{"type": "image", "data": encoded, "mimeType": mime})
	}
	content = append(content, map[string]any{"type": "text", "text": string(metaBytes)})
	return map[string]any{"content": content}
}

func desktopMCPNumber(value any) float64 {
	if number, ok := value.(float64); ok && number > 0 && !math.IsInf(number, 0) {
		return number
	}
	return 0
}

func desktopMCPRatio(logical, image float64) string {
	if image <= 0 {
		return "1"
	}
	return fmt.Sprint(math.Round(logical/image*10000) / 10000)
}

type desktopMCPErrorInfo struct{ code, hint string }

const (
	desktopHintInvalid     = "arguments do not fit this action kind; check the tool schema and description"
	desktopHintChanged     = "the shared target moved, changed or lost focus; call desktop_status and desktop_observe, do not replay the action"
	desktopHintBlocked     = "Windows refused or interrupted the input (covered point, disabled window or focus lock); observe again before retrying"
	desktopHintBusy        = "another desktop operation is running and nothing was dispatched; retry shortly"
	desktopHintUnavailable = "desktop control is not available on this host right now"
	desktopHintTarget      = "the target process or session cannot be controlled; ask the owner to share another target"
	desktopHintElement     = "element_id is not in this observation; omit element_id to act on the shared surface by x,y"
	desktopHintElementGone = "that element cannot accept this input; observe again"
)

// desktopMCPErrors is the closed vocabulary that may leave the desktop MCP.
// Keys are server error codes; values never include upstream messages, window
// text, paths or credentials.
var desktopMCPErrors = map[string]desktopMCPErrorInfo{
	"desktop_invalid_request":                   {"invalid_arguments", desktopHintInvalid},
	"desktop_invalid_action":                    {"invalid_arguments", desktopHintInvalid},
	"desktop_invalid_control":                   {"invalid_arguments", "controller must be agent and revision must be current"},
	"desktop_invalid_view":                      {"invalid_arguments", "view_id is for owner views; omit it"},
	"desktop_invalid_mode":                      {"invalid_arguments", desktopHintInvalid},
	"desktop_invalid_target":                    {"invalid_arguments", desktopHintInvalid},
	"desktop_invalid_actor":                     {"invalid_arguments", desktopHintInvalid},
	"desktop_invalid_preview":                   {"invalid_arguments", "max_width 320-1920, max_height 180-1080, quality 35-85"},
	"desktop_invalid_coordinates":               {"invalid_coordinates", "x,y (and end_x,end_y) must be logical pixels inside the observation width/height; convert image pixels with coordinate_hint"},
	"desktop_invalid_key":                       {"invalid_key", "use 1-4 allowed key names with at most one non-modifier key"},
	"desktop_unsafe_key_chord":                  {"invalid_key", "lock, sign-out and desktop switch chords are refused"},
	"desktop_unsupported_action":                {"unsupported_action", "use a kind listed in observation.input_actions; an empty list means input is paused (see control_error)"},
	"desktop_stale_observation":                 {"stale_observation", "observation expired (30s), was already used without action_id, or other input invalidated it; call desktop_observe and use the new observation_id"},
	"desktop_frame_superseded":                  {"stale_observation", "input ran during capture; call desktop_observe again"},
	"desktop_stale_session":                     {"stale_revision", "session_id or revision is outdated; call desktop_status and use session.id and session.revision"},
	"desktop_switching":                         {"stale_revision", "the owner is switching the shared target; wait, then call desktop_status"},
	"desktop_not_shared":                        {"session_revoked", "no active desktop share for this Task (stopped, expired, revoked or never shared); ask the owner to share again"},
	"desktop_task_read_only":                    {"session_revoked", "this Task is finished or read-only, so desktop access is revoked"},
	"task_not_found":                            {"session_revoked", "this Task no longer exists, so desktop access is revoked"},
	"desktop_claim_required":                    {"not_claimed", "call desktop_control with the current session_id and revision first"},
	"desktop_owner_control":                     {"owner_control", "the owner holds this share; ask the owner to re-share with joint control"},
	"desktop_agent_control":                     {"owner_control", "another controller holds this share"},
	"desktop_element_not_found":                 {"element_not_found", desktopHintElement},
	"desktop_element_unavailable":               {"element_not_found", desktopHintElement},
	"desktop_element_disabled":                  {"element_unavailable", desktopHintElementGone},
	"desktop_element_read_only":                 {"element_unavailable", desktopHintElementGone},
	"desktop_element_limit":                     {"element_unavailable", desktopHintElementGone},
	"desktop_password_element":                  {"password_element", "password fields are protected; ask the owner to type it"},
	"desktop_secure_desktop":                    {"secure_desktop", "the host shows a secure desktop (lock screen or UAC); ask the owner to unlock or dismiss it, then observe again"},
	"desktop_elevated_target":                   {"elevated_target", "the target runs as administrator and refuses input"},
	"desktop_action_replayed":                   {"action_replayed", "this action_id was already used; observe and decide again, never repeat an uncertain action"},
	"desktop_action_limit":                      {"action_limit", "too many action_ids in this share; ask the owner to re-share"},
	"desktop_busy":                              {"busy", desktopHintBusy},
	"desktop_input_busy":                        {"busy", desktopHintBusy},
	"desktop_foreground_in_use":                 {"busy", desktopHintBusy},
	"desktop_window_in_use":                     {"busy", desktopHintBusy},
	"desktop_timeout":                           {"timeout", "the operation timed out and may have partly run; observe before deciding, do not blindly repeat"},
	"desktop_cancelled":                         {"cancelled", "the request was cancelled"},
	"desktop_unsupported":                       {"desktop_unavailable", desktopHintUnavailable},
	"desktop_unavailable":                       {"desktop_unavailable", desktopHintUnavailable},
	"desktop_native_unavailable":                {"desktop_unavailable", desktopHintUnavailable},
	"desktop_state_unavailable":                 {"desktop_unavailable", desktopHintUnavailable},
	"desktop_foreground_unavailable":            {"desktop_unavailable", desktopHintUnavailable},
	"desktop_stale_target":                      {"target_changed", desktopHintChanged},
	"desktop_surface_changed":                   {"target_changed", desktopHintChanged},
	"desktop_refresh_required":                  {"target_changed", desktopHintChanged},
	"desktop_foreground_changed":                {"target_changed", desktopHintChanged},
	"desktop_focus_side_effect":                 {"target_changed", desktopHintChanged},
	"desktop_focus_unverifiable":                {"target_changed", desktopHintChanged},
	"desktop_monitor_changed":                   {"target_changed", desktopHintChanged},
	"desktop_monitor_required":                  {"target_changed", desktopHintChanged},
	"desktop_monitor_unavailable":               {"target_changed", desktopHintChanged},
	"desktop_foreground_outside_monitor":        {"target_changed", desktopHintChanged},
	"desktop_changed":                           {"target_changed", desktopHintChanged},
	"desktop_target_mismatch":                   {"target_changed", desktopHintChanged},
	"desktop_window_gone":                       {"target_changed", desktopHintChanged},
	"desktop_point_obscured":                    {"input_blocked", desktopHintBlocked},
	"desktop_input_blocked":                     {"input_blocked", desktopHintBlocked},
	"desktop_input_partial":                     {"input_blocked", "input was interrupted and may have partly landed; observe before deciding"},
	"desktop_target_disabled":                   {"input_blocked", desktopHintBlocked},
	"desktop_foreground_denied":                 {"input_blocked", desktopHintBlocked},
	"desktop_foreground_activation_unconfirmed": {"input_blocked", desktopHintBlocked},
	"desktop_caption_unavailable":               {"input_blocked", desktopHintBlocked},
	"desktop_target_state_unavailable":          {"target_unavailable", desktopHintTarget},
	"desktop_target_process_unavailable":        {"target_unavailable", desktopHintTarget},
	"desktop_target_token_unavailable":          {"target_unavailable", desktopHintTarget},
	"desktop_target_foreign_session":            {"target_unavailable", desktopHintTarget},
	"desktop_target_foreign_user":               {"target_unavailable", desktopHintTarget},
	"desktop_observation_too_large":             {"result_too_large", "lower max_width, max_height or quality"},
	"desktop_native_failed":                     {"native_failed", "the host operation failed; call desktop_status (the revision may have changed) and observe again"},
	"agent_turn_inactive":                       {"turn_inactive", "this Turn is no longer active"},
	"agent_operation_forbidden":                 {"forbidden", "this Turn may not use desktop control"},
	"task_read_only":                            {"session_revoked", "this Task is read-only"},
}

func desktopMCPKnownCode(code string) bool {
	_, ok := desktopMCPErrors[code]
	return ok
}

// desktopMCPError classifies a failure into the fixed public vocabulary.
func desktopMCPError(err error) (string, string) {
	var argument *desktopMCPArgumentError
	if errors.As(err, &argument) {
		return "invalid_arguments", argument.hint
	}
	var operation *agentOperationError
	if errors.As(err, &operation) {
		if info, ok := desktopMCPErrors[operation.Code]; ok {
			return info.code, info.hint
		}
		return "operation_failed", "desktop operation failed; call desktop_status and observe again"
	}
	switch err.Error() {
	case "invalid tool arguments":
		return "invalid_arguments", "arguments do not match the tool schema"
	case "operation response exceeds limit":
		return "result_too_large", "lower max_width, max_height or quality"
	case "operation cancelled", "operation stream interrupted":
		return "cancelled", "the request was cancelled"
	}
	return "operation_failed", "desktop operation failed; call desktop_status and observe again"
}
