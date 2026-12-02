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

var agyToolIdentifier = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func agyMCPRegistrations(ctx context.Context, request Request) ([]any, map[string]bool, *agyMCPProxy, error) {
	var proxy *agyMCPProxy
	ready := false
	defer func() {
		if !ready {
			proxy.close()
		}
	}()

	servers := make([]any, 0, len(request.MCPServers))
	allowed := make(map[string]bool)
	namespaces := make(map[string]bool)
	for _, server := range request.MCPServers {
		namespace := strings.ReplaceAll(server.Name, "-", "_")
		namespaceKey := strings.ToLower(namespace)
		if !agyToolIdentifier.MatchString(server.Name) || namespaces[namespaceKey] {
			return nil, nil, nil, errors.New("agy ACP: invalid or ambiguous MCP server namespace")
		}
		// A flat tool name has no delimiter separating namespaces that
		// share an underscore-delimited prefix. This ambiguity exists even
		// when only one of the two tools appears in AllowedTools. Compare
		// case-insensitively in case agy also folds names to lowercase.
		for registered := range namespaces {
			if strings.HasPrefix(namespaceKey, registered+"_") || strings.HasPrefix(registered, namespaceKey+"_") {
				return nil, nil, nil, errors.New("agy ACP: ambiguous MCP server namespace prefix")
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
				return nil, nil, nil, err
			}
			servers = append(servers, &agyHTTPMCP{Type: "http", Name: server.Name, URL: path, Headers: []agyMCPValue{}})
		case "stdio":
			if len(server.Env) != 0 || len(server.Headers) != 0 || server.BearerTokenEnv != "" {
				return nil, nil, nil, errors.New("agy ACP: stdio MCP credentials are disabled because agy persists them in its conversation store")
			}
			if server.Command == "" {
				return nil, nil, nil, fmt.Errorf("agy ACP: missing MCP stdio command for %s", server.Name)
			}
			servers = append(servers, agyStdioMCP{
				Name: server.Name, Command: server.Command, Args: append([]string{}, server.Args...), Env: []agyMCPValue{},
			})
		default:
			return nil, nil, nil, fmt.Errorf("agy ACP: unsupported MCP transport for %s", server.Name)
		}
		prefix := "mcp__" + server.Name + "__"
		for _, name := range request.AllowedTools {
			tool, matched := strings.CutPrefix(name, prefix)
			if !matched || !agyToolIdentifier.MatchString(tool) {
				continue
			}
			// agy flattens ACP's MCP server and tool names for its permission
			// requests. Ambiguous flattened names cannot authorize a call.
			alias := "mcp_" + namespace + "_" + strings.ReplaceAll(tool, "-", "_")
			_, collision := allowed[alias]
			allowed[alias] = !collision
		}
	}
	if proxy != nil {
		base, err := proxy.start(ctx, request)
		if err != nil {
			return nil, nil, nil, err
		}
		for _, server := range servers {
			if httpServer, ok := server.(*agyHTTPMCP); ok {
				httpServer.URL = base + httpServer.URL
			}
		}
	}
	ready = true
	return servers, allowed, proxy, nil
}

type agyPermissionRequest struct {
	SessionID string                `json:"sessionId"`
	ToolCall  agyPermissionToolCall `json:"toolCall"`
	Options   []struct {
		ID   string `json:"optionId"`
		Kind string `json:"kind"`
	} `json:"options"`
}

func (turn *agyTurn) handlePermission(ctx context.Context, message agyWireMessage) error {
	var params agyPermissionRequest
	valid := json.Unmarshal(message.Params, &params) == nil && turn.prompting &&
		turn.sessionID != "" && params.SessionID == turn.sessionID
	tool := params.ToolCall
	allow := false
	if valid {
		switch tool.Kind {
		case "other":
			allow = turn.allowedTools[tool.Name]
		case "edit":
			allow = turn.allowsNativeWrite(ctx, tool)
		case "execute":
			// agy uses this kind for run_command. Keep MCP aliases and
			// write_file subject to their own permission rules.
			allow = turn.fullAccess && tool.Name != "write_file" &&
				agyToolIdentifier.MatchString(tool.Name) && !strings.HasPrefix(strings.ToLower(tool.Name), "mcp_")
		}
	}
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
