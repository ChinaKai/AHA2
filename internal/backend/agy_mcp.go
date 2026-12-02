package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

type agyMCPValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type agyHTTPMCP struct {
	Type    string        `json:"type"`
	Name    string        `json:"name"`
	URL     string        `json:"url"`
	Headers []agyMCPValue `json:"headers"`
}

// ACP's stdio variant has no type discriminator.
type agyStdioMCP struct {
	Name    string        `json:"name"`
	Command string        `json:"command"`
	Args    []string      `json:"args"`
	Env     []agyMCPValue `json:"env"`
}

var agyMCPServerName = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func agyMCPRegistrations(ctx context.Context, request Request) ([]any, *agyMCPProxy, error) {
	var proxy *agyMCPProxy
	ready := false
	defer func() {
		if !ready {
			proxy.close()
		}
	}()

	servers := make([]any, 0, len(request.MCPServers))
	namespaces := make(map[string]bool)
	for _, server := range request.MCPServers {
		namespaceKey := strings.ToLower(strings.ReplaceAll(server.Name, "-", "_"))
		if !agyMCPServerName.MatchString(server.Name) || namespaces[namespaceKey] {
			return nil, nil, errors.New("agy ACP: invalid or ambiguous MCP server namespace")
		}
		// A flat tool name has no delimiter separating namespaces that
		// share an underscore-delimited prefix. Reject ambiguous
		// registrations even if agy normalizes separators or case.
		for registered := range namespaces {
			if strings.HasPrefix(namespaceKey, registered+"_") || strings.HasPrefix(registered, namespaceKey+"_") {
				return nil, nil, errors.New("agy ACP: ambiguous MCP server namespace prefix")
			}
		}
		namespaces[namespaceKey] = true
		switch server.Transport {
		case "http":
			if proxy == nil {
				proxy = newAgyMCPProxy()
			}
			path, err := proxy.register(server, request.Environment)
			if err != nil {
				return nil, nil, err
			}
			servers = append(servers, &agyHTTPMCP{Type: "http", Name: server.Name, URL: path, Headers: []agyMCPValue{}})
		case "stdio":
			if len(server.Env) != 0 || len(server.Headers) != 0 || server.BearerTokenEnv != "" {
				return nil, nil, errors.New("agy ACP: stdio MCP credentials are disabled because agy persists them in its conversation store")
			}
			if server.Command == "" {
				return nil, nil, fmt.Errorf("agy ACP: missing MCP stdio command for %s", server.Name)
			}
			servers = append(servers, agyStdioMCP{
				Name: server.Name, Command: server.Command, Args: append([]string{}, server.Args...), Env: []agyMCPValue{},
			})
		default:
			return nil, nil, fmt.Errorf("agy ACP: unsupported MCP transport for %s", server.Name)
		}
	}
	if proxy != nil {
		base, err := proxy.start(ctx, request)
		if err != nil {
			return nil, nil, err
		}
		for _, server := range servers {
			if httpServer, ok := server.(*agyHTTPMCP); ok {
				httpServer.URL = base + httpServer.URL
			}
		}
	}
	ready = true
	return servers, proxy, nil
}

type agyPermissionRequest struct {
	SessionID string `json:"sessionId"`
	ToolCall  struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	} `json:"toolCall"`
	Options []struct {
		ID   string `json:"optionId"`
		Kind string `json:"kind"`
	} `json:"options"`
}

func (turn *agyTurn) handlePermission(ctx context.Context, message agyWireMessage) error {
	var params agyPermissionRequest
	valid := json.Unmarshal(message.Params, &params) == nil && turn.prompting &&
		turn.sessionID != "" && params.SessionID == turn.sessionID
	// agy authorizes in-scope edits itself in accept-edits mode. For
	// requests that reach AHA, registered MCP endpoints enforce their own
	// capabilities and native edits or commands require full access.
	allow := valid && (turn.fullAccess ||
		(params.ToolCall.Kind == "other" && strings.HasPrefix(params.ToolCall.Name, "mcp_")))
	ids := make(map[string]int, len(params.Options))
	for _, option := range params.Options {
		ids[option.ID]++
	}
	outcome := map[string]string{"outcome": "cancelled"}
	for _, option := range params.Options {
		if option.ID == "" || ids[option.ID] != 1 {
			continue
		}
		if allow && option.Kind == "allow_once" {
			outcome = map[string]string{"outcome": "selected", "optionId": option.ID}
			break
		}
		if option.Kind == "reject_once" {
			outcome = map[string]string{"outcome": "selected", "optionId": option.ID}
		}
	}
	return turn.rpc.send(ctx, agyRPCMessage{ID: message.ID, Result: map[string]any{"outcome": outcome}})
}
