package httpapi

import "net/http"

func (s *Server) workspaceMCPOperations() []agentMCPOperation {
	return []agentMCPOperation{
		{Tool: mcpTool{Name: "workspace_process_start", Description: "Main starts a managed process in the writable Task Workspace. Keep cwd within Task root and env free of secrets.", InputSchema: mcpObject(map[string]any{
			"name": mcpString(), "executable": mcpString(), "args": map[string]any{"type": "array", "items": mcpString(), "maxItems": 128}, "cwd": mcpString(),
			"env": map[string]any{"type": "object", "properties": map[string]any{}, "required": []string{}, "maxProperties": 64, "additionalProperties": map[string]any{"type": "string", "maxLength": 8192}},
		}, "name", "executable")}, Handler: s.startAgentProcess, Method: http.MethodPost, Write: true, ResultFields: []string{"ok"}},
		{Tool: mcpTool{Name: "workspace_process_stop", Description: "Main stops a named process belonging to this Task.", InputSchema: mcpObject(map[string]any{"name": mcpString()}, "name")}, Handler: s.stopAgentProcess, Method: http.MethodPost, Write: true, PathFields: map[string]string{"name": "name"}, ResultFields: []string{"ok"}},
	}
}

func (s *Server) workspaceMCPToolsFor(write bool) []mcpTool {
	tools := agentWorkspaceMCPTools()
	if write {
		for _, op := range s.workspaceMCPOperations() {
			tools = append(tools, op.Tool)
		}
	}
	return tools
}
