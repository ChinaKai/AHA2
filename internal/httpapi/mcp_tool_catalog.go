package httpapi

import (
	"context"

	"github.com/ChinaKai/AHA2/internal/app"
)

// MCPToolCatalog lists every tool each built-in MCP server can advertise,
// before any per-Turn gate. Coverage tooling checks ledger evidence against
// it; it carries names only, which tools/list already publishes.
func MCPToolCatalog() map[string][]string {
	catalog := make(map[string][]string)
	for server, tools := range builtinMCPTools() {
		names := make([]string, 0, len(tools))
		for _, tool := range tools {
			names = append(names, tool.Name)
		}
		catalog[server] = names
	}
	return catalog
}

// builtinMCPTools is the union of each server's tools/list declarations.
// The handlers apply per-Turn visibility rules to these definitions.
func builtinMCPTools() map[string][]mcpTool {
	s := &Server{}
	desktopOps := s.desktopMCPOperations()
	desktop := make([]mcpTool, 0, len(desktopOps))
	for _, op := range desktopOps {
		desktop = append(desktop, op.Tool)
	}
	petSpecs := (&app.Service{}).PetMCPTools(context.Background())
	pet := make([]mcpTool, 0, len(petSpecs))
	for _, spec := range petSpecs {
		pet = append(pet, petMCPTool{Name: spec.Name, Description: spec.Description, InputSchema: spec.Parameters})
	}
	return map[string][]mcpTool{
		"aha2_core":      coreMCPTools(),
		"aha2_knowledge": knowledgeMCPTools(),
		"aha2_workspace": s.workspaceMCPToolsFor(true),
		"aha2_browser":   s.browserMCPToolsFor(true),
		"aha2_desktop":   desktop,
		"aha2_hardware":  s.hardwareMCPToolsFor(true),
		"aha2_mail":      mailMCPTools(),
		"aha2_channel":   channelMCPTools(),
		"aha2_collab":    agentCollabMCPTools(),
		"aha2_pet":       pet,
	}
}
