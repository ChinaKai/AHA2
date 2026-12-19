package httpapi

import "net/http"

func (s *Server) hardwareMCPOperations() []agentMCPOperation {
	base := func(extra map[string]any) map[string]any {
		fields := map[string]any{"hardware_id": mcpString(), "transport": mcpEnum("serial", "network")}
		for key, value := range extra {
			fields[key] = value
		}
		return fields
	}
	operation := func(name, description string, handler http.HandlerFunc, fields map[string]any, required ...string) agentMCPOperation {
		return agentMCPOperation{
			Tool:    mcpTool{Name: name, Description: description, InputSchema: mcpObject(base(fields), append([]string{"hardware_id"}, required...)...)},
			Handler: handler, Method: http.MethodPost, Write: true,
			PathFields: map[string]string{"hardware_id": "hardware"}, QueryFields: []string{"transport"}, ResultFields: []string{"ok"},
		}
	}
	connect := operation("hardware_connect", "Connect a bound device with stored credentials. Writable Main only. Unknown SSH host keys need owner confirmation. Returns next_after.", s.agentConnectHardware, nil)
	connect.ResultFields = []string{"ok", "next_after", "login_status"}
	disconnect := operation("hardware_disconnect", "Disconnect one bound transport without changing bindings or credentials.", s.agentDisconnectHardware, nil)
	send := operation("hardware_send", "Send to a connected writable device (add your newline). wait_ms or expect returns new output, matched, timed_out.", s.agentSendHardware, map[string]any{
		"data": map[string]any{"type": "string", "minLength": 1, "maxLength": 65536}, "encoding": mcpEnum("text", "base64"),
		"wait_ms": mcpInteger(0, 15000), "expect": map[string]any{"type": "string", "maxLength": hardwareExpectMaxBytes},
		"expect_regex": map[string]any{"type": "boolean"},
	}, "data")
	send.ResultFields = []string{"ok", "before_after", "next_after", "output", "output_truncated", "matched", "timed_out"}
	login := operation("hardware_login", "Log in to a bound writable device with stored credentials only. Active attempts are idempotent. Retries per cycle: 1-3, default 1.", s.agentLoginHardware, map[string]any{
		"cancel": map[string]any{"type": "boolean", "description": "Disarm pending login. Keep authenticated session."},
		"force":  map[string]any{"type": "boolean", "description": "Start a login attempt even when already authenticated."},
		"wakeup": map[string]any{"type": "boolean"}, "line_ending": mcpEnum("lf", "crlf", "cr"),
		"timeout_seconds": mcpInteger(3, 300), "retries": mcpInteger(1, 3),
	})
	login.ResultFields = []string{"ok", "next_after", "login_status"}
	adb := operation("hardware_adb_exec", "Run ADB on a bound writable device. No host commands, pairing or credentials. Text output returns as stdout. On adb_*_may_have_executed, check state before retry.", s.agentADBExec, map[string]any{
		"args":         map[string]any{"type": "array", "items": mcpString(), "minItems": 1, "maxItems": 64},
		"stdin_base64": map[string]any{"type": "string", "maxLength": 65536}, "timeout_seconds": mcpInteger(1, 120),
		"encoding": mcpEnum("auto", "text", "base64"),
	}, "args")
	adb.ResultFields = []string{"ok", "exit_code", "stdout", "stderr", "stdout_base64", "stderr_base64", "stdout_encoding", "stderr_encoding", "stdout_invalid_utf8", "stderr_invalid_utf8", "duration_ms", "stdout_truncated", "stderr_truncated", "stdout_bytes", "stderr_bytes"}
	exec := operation("hardware_exec", "Run one shell command on a connected serial/Telnet/SSH device; returns output and exit_code, or timed_out.", s.agentExecHardware, map[string]any{
		"command":         map[string]any{"type": "string", "maxLength": hardwareExecMaxCommandBytes},
		"timeout_seconds": mcpInteger(1, hardwareExecMaxTimeout), "line_ending": mcpEnum("lf", "crlf", "cr"),
	}, "command")
	exec.ResultFields = []string{"ok", "mode", "completed", "timed_out", "exit_code", "stdout", "stderr", "stdout_truncated", "stderr_truncated", "stdout_bytes", "stderr_bytes", "output", "output_truncated", "before_after", "next_after", "duration_ms"}
	return []agentMCPOperation{connect, disconnect, send, login, adb, exec}
}

func (s *Server) hardwareMCPToolsFor(write bool) []mcpTool {
	tools := agentHardwareMCPTools()
	if write {
		for _, op := range s.hardwareMCPOperations() {
			tools = append(tools, op.Tool)
		}
	}
	return tools
}
