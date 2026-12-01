package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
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

func validateAgyMCPCredentials(servers []MCPServer) error {
	for _, server := range servers {
		// agy 1.5.20 serializes MCP registration credentials into its
		// conversation database even with ACP logging disabled.
		if server.BearerTokenEnv != "" || len(server.Headers) != 0 || len(server.Env) != 0 {
			return errors.New("agy ACP: MCP credentials are disabled because agy persists them in its conversation store")
		}
	}
	return nil
}

func agyMCPRegistrations(request Request, environment map[string]string) ([]any, map[string]bool, error) {
	servers := make([]any, 0, len(request.MCPServers))
	allowed := make(map[string]bool)
	namespaces := make(map[string]bool)
	for _, server := range request.MCPServers {
		namespace := strings.ReplaceAll(server.Name, "-", "_")
		if !agyToolIdentifier.MatchString(server.Name) || namespaces[namespace] {
			return nil, nil, errors.New("agy ACP: invalid or ambiguous MCP server namespace")
		}
		namespaces[namespace] = true
		switch server.Transport {
		case "http":
			endpoint := server.URL
			if server.URLFromEnv != "" {
				if base := environment[server.URLFromEnv]; base != "" {
					endpoint = strings.TrimRight(base, "/") + server.URLPath
				}
			}
			address, err := url.Parse(endpoint)
			if err != nil || address.Hostname() == "" || address.User != nil ||
				(address.Scheme != "http" && address.Scheme != "https") || address.RawQuery != "" {
				return nil, nil, fmt.Errorf("agy ACP: invalid MCP HTTP endpoint for %s", server.Name)
			}
			servers = append(servers, agyHTTPMCP{Type: "http", Name: server.Name, URL: endpoint, Headers: []agyMCPValue{}})
		case "stdio":
			if server.Command == "" {
				return nil, nil, fmt.Errorf("agy ACP: missing MCP stdio command for %s", server.Name)
			}
			servers = append(servers, agyStdioMCP{
				Name: server.Name, Command: server.Command, Args: append([]string{}, server.Args...), Env: []agyMCPValue{},
			})
		default:
			return nil, nil, fmt.Errorf("agy ACP: unsupported MCP transport for %s", server.Name)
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
	return servers, allowed, nil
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
	allow := valid && params.ToolCall.Kind == "other" && turn.allowedTools[params.ToolCall.Name]
	kind := "reject_once"
	if allow {
		kind = "allow_once"
	}
	outcome := map[string]string{"outcome": "cancelled"}
	for _, option := range params.Options {
		if option.Kind == kind && option.ID != "" {
			outcome = map[string]string{"outcome": "selected", "optionId": option.ID}
			break
		}
	}
	return turn.rpc.send(ctx, agyRPCMessage{ID: message.ID, Result: map[string]any{"outcome": outcome}})
}
