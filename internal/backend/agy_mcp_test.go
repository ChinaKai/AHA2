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

func TestAgyMCPRegistrationsRejectsCaseInsensitiveNamespaceCollisions(t *testing.T) {
	for _, names := range [][]string{
		{"ops", "OPS_admin"},
		{"Ops", "ops"},
		{"OPS", "ops-admin"},
	} {
		t.Run(strings.Join(names, " and "), func(t *testing.T) {
			servers, allowed, proxy, err := agyMCPRegistrations(context.Background(), Request{
				MCPServers: []MCPServer{
					{Name: names[0], Transport: "stdio", Command: "fixture"},
					{Name: names[1], Transport: "stdio", Command: "fixture"},
				},
			})
			if err == nil || !strings.Contains(err.Error(), "ambiguous MCP server namespace") ||
				servers != nil || allowed != nil || proxy != nil {
				t.Fatalf("case-insensitive namespace collision was not rejected: %v", err)
			}
		})
	}
}

func TestAgyMCPRegistrationsAllowsDefaultNamespaces(t *testing.T) {
	servers, allowed, proxy, err := agyMCPRegistrations(context.Background(), Request{
		MCPServers: []MCPServer{
			{Name: "aha2_collab", Transport: "stdio", Command: "fixture"},
			{Name: "aha2_core", Transport: "stdio", Command: "fixture"},
			{Name: "aha2_knowledge", Transport: "stdio", Command: "fixture"},
			{Name: "aha2_workspace", Transport: "stdio", Command: "fixture"},
		},
		AllowedTools: []string{"mcp__aha2_core__inbox_wait"},
	})
	if err != nil || proxy != nil || len(servers) != 4 || !allowed["mcp_aha2_core_inbox_wait"] {
		t.Fatalf("default namespaces or their tool allowlist were rejected: %v", err)
	}
}

func TestAgyMCPRegistrationsAllowsDistinctNamespacePrefixes(t *testing.T) {
	servers, allowed, proxy, err := agyMCPRegistrations(context.Background(), Request{
		MCPServers: []MCPServer{
			{Name: "ops", Transport: "stdio", Command: "fixture"},
			{Name: "Opsadmin", Transport: "stdio", Command: "fixture"},
		},
		AllowedTools: []string{"mcp__ops__admin_read", "mcp__Opsadmin__status"},
	})
	if err != nil || proxy != nil || len(servers) != 2 || !allowed["mcp_ops_admin_read"] ||
		!allowed["mcp_Opsadmin_status"] || allowed["mcp_opsadmin_status"] {
		t.Fatalf("distinct namespaces did not preserve the exact tool allowlist: %v", err)
	}
}
