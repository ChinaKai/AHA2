package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// agentMCPOperation binds one named, schema-checked tool to an existing Agent
// handler. Neither a URL nor an HTTP method is accepted from the model. The
// original capability context is retained; no owner identity is manufactured.
type agentMCPOperation struct {
	Tool         mcpTool
	Handler      http.HandlerFunc
	Method       string
	PathFields   map[string]string
	QueryFields  []string
	Write        bool
	ResultFields []string
	Binary       bool
}

type agentOperationContextKey struct{}
type agentOperationError struct {
	Status int
	Code   string
}

func (e *agentOperationError) Error() string { return e.Code }

// Codes are copied only from this fixed vocabulary, never from an upstream
// message, response header or arbitrary provider error.
func safeAgentOperationCode(body []byte) string {
	var failure struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &failure)
	switch failure.Error {
	case "browser_tab_not_active", "browser_auto_open_disabled", "browser_auto_open_profile_missing", "browser_auto_open_invalid", "browser_task_ended", "browser_url_invalid", "browser_host_unavailable", "browser_host_timeout", "browser_unavailable", "browser_profile_in_use", "browser_task_profile_limit", "browser_auth_required", "browser_session_not_ready", "browser_session_changed", "browser_profile_host_mismatch", "browser_grant_not_found", "browser_download_not_found", "browser_download_failed", "browser_download_too_large", "browser_download_scratch_unavailable", "browser_download_transfer_interrupted", "browser_download_workspace_unsupported", "browser_download_materialize_failed", "browser_upload_invalid", "browser_upload_failed", "browser_upload_too_large", "browser_upload_path_invalid", "browser_upload_file_unavailable", "browser_upload_workspace_unsupported", "browser_upload_transfer_interrupted", "browser_element_not_found", "browser_element_stale", "browser_action_invalid", "browser_action_failed":
		return failure.Error
	case "hardware_not_connected", "hardware_credentials_not_configured", "hardware_login_options_invalid", "hardware_login_retry_limit", "hardware_encoding_invalid", "adb_output_limit_may_have_executed", "adb_timeout_may_have_executed", "hardware_read_only", "hardware_runtime_unavailable", "hardware_group_not_found", "hardware_transport_invalid", "hardware_connect_failed", "hardware_send_failed", "hardware_login_failed", "hardware_login_timeout", "ssh_host_key_unknown", "adb_exec_unavailable", "adb_command_not_allowed", "adb_forward_remove_all_not_allowed", "adb_forward_remove_not_allowed", "adb_args_invalid", "adb_stdin_invalid", "adb_timeout_invalid", "adb_exec_failed", "adb_encoding_invalid", "hardware_wait_invalid", "hardware_exec_command_invalid", "hardware_exec_filter_invalid", "hardware_exec_timeout_invalid", "hardware_exec_unavailable", "hardware_exec_busy", "hardware_exec_failed", "hardware_login_pending", "hardware_login_required", "hardware_push_unavailable", "hardware_push_path_invalid", "hardware_push_file_unavailable", "hardware_file_too_large", "hardware_push_workspace_unsupported", "hardware_push_failed", "hardware_push_verify_failed", "hardware_timeout", "hardware_remote_file_invalid", "invalid_arguments", "operation_cancelled", "managed_process_not_found", "managed_process_already_running", "managed_process_start_failed", "browser_capability_denied", "browser_grant_forbidden", "browser_grant_revoked", "browser_grant_expired", "browser_tab_not_found", "agent_operation_forbidden", "agent_turn_inactive", "task_read_only":
		return failure.Error
	default:
		if desktopMCPKnownCode(failure.Error) {
			return failure.Error
		}
		return "operation_failed"
	}
}

func mcpObject(properties map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}

func mcpString() map[string]any {
	return map[string]any{"type": "string", "minLength": 1, "maxLength": 4096}
}
func mcpEnum(values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values}
}
func mcpInteger(min, max int64) map[string]any {
	return map[string]any{"type": "integer", "minimum": min, "maximum": max}
}

func mcpIntegerBound(value any) (int64, bool) {
	switch bound := value.(type) {
	case int64:
		return bound, true
	case int:
		return int64(bound), true
	default:
		return 0, false
	}
}

// validateMCPOperation enforces the supported schema vocabulary server-side.
// All operation schemas use this finite subset. Unknown input keys, nulls,
// wrong types and out-of-range values fail before any business handler runs.
func validateMCPOperation(value any, schema map[string]any) error {
	fail := errors.New("invalid tool arguments")
	switch schema["type"] {
	case "object":
		object, ok := value.(map[string]any)
		if !ok {
			return fail
		}
		properties, ok := schema["properties"].(map[string]any)
		if !ok {
			return fail
		}
		for key, child := range object {
			spec, ok := properties[key].(map[string]any)
			if !ok {
				spec, ok = schema["additionalProperties"].(map[string]any)
				if !ok {
					return fail
				}
			}
			if err := validateMCPOperation(child, spec); err != nil {
				return fail
			}
		}
		if max, ok := schema["maxProperties"].(int); ok && len(object) > max {
			return fail
		}
		for _, key := range schema["required"].([]string) {
			if _, ok := object[key]; !ok {
				return fail
			}
		}
	case "string":
		text, ok := value.(string)
		if !ok {
			return fail
		}
		if min, ok := schema["minLength"].(int); ok && len([]rune(text)) < min {
			return fail
		}
		if max, ok := schema["maxLength"].(int); ok && len([]rune(text)) > max {
			return fail
		}
		if values, ok := schema["enum"].([]string); ok {
			found := false
			for _, item := range values {
				if text == item {
					found = true
				}
			}
			if !found {
				return fail
			}
		}
	case "integer":
		number, ok := value.(json.Number)
		if !ok {
			return fail
		}
		n, err := number.Int64()
		if err != nil {
			return fail
		}
		if min, ok := mcpIntegerBound(schema["minimum"]); ok && n < min {
			return fail
		}
		if max, ok := mcpIntegerBound(schema["maximum"]); ok && n > max {
			return fail
		}
	case "number":
		number, ok := value.(json.Number)
		if !ok {
			return fail
		}
		n, err := number.Float64()
		if err != nil {
			return fail
		}
		if min, ok := schema["minimum"].(int); ok && n < float64(min) {
			return fail
		}
		if max, ok := schema["maximum"].(int); ok && n > float64(max) {
			return fail
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fail
		}
	case "array":
		items, ok := value.([]any)
		if !ok {
			return fail
		}
		if min, ok := schema["minItems"].(int); ok && len(items) < min {
			return fail
		}
		if max, ok := schema["maxItems"].(int); ok && len(items) > max {
			return fail
		}
		child, ok := schema["items"].(map[string]any)
		if !ok {
			return fail
		}
		for _, item := range items {
			if validateMCPOperation(item, child) != nil {
				return fail
			}
		}
	default:
		return fail
	}
	return nil
}

// mcpOperationResponse bounds buffered results even if a handler writes more
// than the model-facing budget. Headers (including cookies) are never copied.
type mcpOperationResponse struct {
	header   http.Header
	status   int
	body     bytes.Buffer
	overflow bool
}

func (r *mcpOperationResponse) Header() http.Header { return r.header }
func (r *mcpOperationResponse) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}
func (r *mcpOperationResponse) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if r.body.Len()+len(p) > 2<<20 {
		r.overflow = true
		return 0, io.ErrShortBuffer
	}
	return r.body.Write(p)
}

func runAgentMCPOperation(request *http.Request, op agentMCPOperation, raw json.RawMessage) (result map[string]any, err error) {
	if request.Context().Err() != nil {
		return nil, errors.New("operation cancelled")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var arguments map[string]any
	if decoder.Decode(&arguments) != nil || validateMCPOperation(arguments, op.Tool.InputSchema) != nil {
		return nil, errors.New("invalid tool arguments")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid tool arguments")
	}
	child := request.Clone(context.WithValue(request.Context(), agentOperationContextKey{}, op.Tool.Name))
	child.Method = op.Method
	child.Header = make(http.Header)
	child.URL = &url.URL{Path: request.URL.Path}
	query := url.Values{}
	for field, pathName := range op.PathFields {
		if value, ok := arguments[field]; ok {
			child.SetPathValue(pathName, fmt.Sprint(value))
			delete(arguments, field)
		}
	}
	for _, field := range op.QueryFields {
		if value, ok := arguments[field]; ok {
			query.Set(field, fmt.Sprint(value))
			delete(arguments, field)
		}
	}
	child.URL.RawQuery = query.Encode()
	body, err := json.Marshal(arguments)
	if err != nil {
		return nil, errors.New("invalid tool arguments")
	}
	child.Header.Set("Content-Type", "application/json")
	child.Body = io.NopCloser(bytes.NewReader(body))
	child.ContentLength = int64(len(body))
	response := &mcpOperationResponse{header: make(http.Header)}
	defer func() {
		if recovered := recover(); recovered != nil {
			if recovered == http.ErrAbortHandler {
				result = nil
				err = errors.New("operation stream interrupted")
				return
			}
			panic(recovered)
		}
	}()
	op.Handler(response, child)
	// Raw runtime errors can contain endpoints or credentials. Only a fixed
	// classification leaves this boundary, and no body is logged here.
	if response.status >= 400 {
		return nil, &agentOperationError{Status: response.status, Code: safeAgentOperationCode(response.body.Bytes())}
	}
	if response.overflow {
		return nil, errors.New("operation response exceeds limit")
	}
	if op.Binary {
		rawBytes := response.body.Bytes()
		out := map[string]any{
			"media_type":     response.header.Get("Content-Type"),
			"content_base64": base64.StdEncoding.EncodeToString(rawBytes),
		}
		if op.Tool.Name == "browser_frame" {
			vw := parsePositiveHeaderInt(response.header, "X-AHA2-Viewport-Width", "X-AHA-Viewport-Width")
			vh := parsePositiveHeaderInt(response.header, "X-AHA2-Viewport-Height", "X-AHA-Viewport-Height")
			out["viewport_width"] = vw
			out["viewport_height"] = vh
			var iw, ih int
			if cfg, _, decodeErr := image.DecodeConfig(bytes.NewReader(rawBytes)); decodeErr == nil && cfg.Width > 0 && cfg.Height > 0 {
				iw, ih = cfg.Width, cfg.Height
			}
			out["image_width"] = iw
			out["image_height"] = ih
		}
		return out, nil
	}
	if json.Unmarshal(response.body.Bytes(), &result) != nil {
		return nil, errors.New("operation result unavailable")
	}
	if op.ResultFields != nil {
		view := map[string]any{}
		for _, key := range op.ResultFields {
			if value, ok := result[key]; ok {
				view[key] = value
			}
		}
		return view, nil
	}
	return result, nil
}

func parsePositiveHeaderInt(headers http.Header, keys ...string) int {
	for _, key := range keys {
		raw := strings.TrimSpace(headers.Get(key))
		if raw == "" {
			continue
		}
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return 0
}
