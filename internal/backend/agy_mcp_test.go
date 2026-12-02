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
			servers, proxy, err := agyMCPRegistrations(context.Background(), Request{
				MCPServers: []MCPServer{
					{Name: names[0], Transport: "stdio", Command: "fixture"},
					{Name: names[1], Transport: "stdio", Command: "fixture"},
				},
			})
			if err == nil || !strings.Contains(err.Error(), "ambiguous MCP server namespace prefix") ||
				proxy != nil || servers != nil {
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
			servers, proxy, err := agyMCPRegistrations(context.Background(), Request{
				MCPServers: []MCPServer{
					{Name: names[0], Transport: "stdio", Command: "fixture"},
					{Name: names[1], Transport: "stdio", Command: "fixture"},
				},
			})
			if err == nil || !strings.Contains(err.Error(), "ambiguous MCP server namespace") ||
				servers != nil || proxy != nil {
				t.Fatalf("case-insensitive namespace collision was not rejected: %v", err)
			}
		})
	}
}

func TestAgyMCPRegistrationsAllowsDefaultNamespaces(t *testing.T) {
	servers, proxy, err := agyMCPRegistrations(context.Background(), Request{
		MCPServers: []MCPServer{
			{Name: "aha2-pet", Transport: "stdio", Command: "fixture"},
			{Name: "aha2_collab", Transport: "stdio", Command: "fixture"},
			{Name: "aha2_core", Transport: "stdio", Command: "fixture"},
			{Name: "aha2_knowledge", Transport: "stdio", Command: "fixture"},
			{Name: "aha2_workspace", Transport: "stdio", Command: "fixture"},
		},
	})
	if err != nil || proxy != nil || len(servers) != 5 || servers[0].(agyStdioMCP).Name != "aha2-pet" {
		t.Fatalf("default namespaces were not registered with their original names: %v", err)
	}
}

func TestAgyMCPRegistrationsAllowsDistinctNamespacePrefixes(t *testing.T) {
	servers, proxy, err := agyMCPRegistrations(context.Background(), Request{
		MCPServers: []MCPServer{
			{Name: "ops", Transport: "stdio", Command: "fixture"},
			{Name: "Opsadmin", Transport: "stdio", Command: "fixture"},
		},
	})
	if err != nil || proxy != nil || len(servers) != 2 {
		t.Fatalf("distinct namespaces were not registered: %v", err)
	}
}
