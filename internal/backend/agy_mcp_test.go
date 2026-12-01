package backend

import (
	"context"
	"strings"
	"testing"
)

func TestAgyMCPRegistrationsRejectsAmbiguousNamespacePrefix(t *testing.T) {
	for _, names := range [][]string{
		{"ops", "ops_admin"},
		{"ops_admin", "ops"},
		{"ops", "ops-admin"},
	} {
		t.Run(strings.Join(names, " and "), func(t *testing.T) {
			// Only ops/admin_read is allowed. The other server's read tool
			// has the same flat name even though it is absent from this list.
			servers, allowed, proxy, err := agyMCPRegistrations(context.Background(), Request{
				MCPServers: []MCPServer{
					{Name: names[0], Transport: "stdio", Command: "fixture"},
					{Name: names[1], Transport: "stdio", Command: "fixture"},
				},
				AllowedTools: []string{"mcp__ops__admin_read"},
			})
			if err == nil || !strings.Contains(err.Error(), "ambiguous MCP server namespace prefix") ||
				proxy != nil || servers != nil || allowed != nil {
				t.Fatalf("ambiguous namespaces must be rejected before any registrations are exposed, got %v", err)
			}
		})
	}
}

func TestAgyMCPRegistrationsAllowsDistinctNamespacePrefixes(t *testing.T) {
	servers, allowed, proxy, err := agyMCPRegistrations(context.Background(), Request{
		MCPServers: []MCPServer{
			{Name: "ops", Transport: "stdio", Command: "fixture"},
			{Name: "opsadmin", Transport: "stdio", Command: "fixture"},
		},
		AllowedTools: []string{"mcp__ops__admin_read"},
	})
	if err != nil || proxy != nil || len(servers) != 2 || !allowed["mcp_ops_admin_read"] || allowed["mcp_opsadmin_read"] {
		t.Fatalf("distinct namespaces did not preserve the exact tool allowlist: %v", err)
	}
}
