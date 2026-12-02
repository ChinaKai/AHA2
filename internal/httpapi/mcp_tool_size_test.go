package httpapi

import (
	"encoding/json"
	"testing"
)

// agy 1.5.21 on Windows advertised a 1,723 B tool and omitted a 1,728 B
// tool in the reported pet session. Leave about 7% headroom in that case.
// The effective cutoff can shift with the registered tool set.
const agyMCPToolBudgetBytes = 1600

func TestBuiltinMCPToolSizeBudget(t *testing.T) {
	expected := map[string]struct {
		count    int
		required []string
	}{
		"aha2_core":      {10, []string{"inbox_wait", "memory_update"}},
		"aha2_knowledge": {7, []string{"knowledge_guide", "knowledge_submit"}},
		"aha2_workspace": {6, []string{"workspace_process_list"}},
		"aha2_browser":   {16, []string{"browser_status"}},
		"aha2_desktop":   {5, []string{"desktop_status"}},
		"aha2_hardware":  {7, []string{"hardware_adb_exec"}},
		"aha2_mail":      {6, []string{"mail_send"}},
		"aha2_channel":   {7, []string{"channel_reply"}},
		"aha2_collab":    {2, []string{"collab_batch_submit"}},
		"aha2_pet": {119, []string{
			"aha_capabilities", "aha_create_task", "aha_update_task_agent",
			"aha_create_hardware_resource", "aha_update_hardware_resource",
			"aha_pet_work_state", "aha_takeover_remote_task",
		}},
	}
	catalog := builtinMCPTools()
	if len(catalog) != len(expected) {
		t.Errorf("built-in MCP server count = %d, want %d", len(catalog), len(expected))
	}
	for server, want := range expected {
		t.Run(server, func(t *testing.T) {
			tools := catalog[server]
			if len(tools) != want.count {
				t.Errorf("tool count = %d, want %d", len(tools), want.count)
			}
			names := make(map[string]bool, len(tools))
			for _, tool := range tools {
				if tool.Name == "" || names[tool.Name] {
					t.Errorf("empty or duplicate tool name %q", tool.Name)
				}
				names[tool.Name] = true

				// agy 1.5.21 caches the tools/list object as compact UTF-8
				// JSON with inputSchema renamed to parameters. Field order
				// and Go's HTML escaping match the observed cache files.
				cached := struct {
					Name        string         `json:"name"`
					Description string         `json:"description"`
					Parameters  map[string]any `json:"parameters"`
				}{tool.Name, tool.Description, tool.InputSchema}
				data, err := json.Marshal(cached)
				if err != nil {
					t.Errorf("%s: serialize tool: %v", tool.Name, err)
					continue
				}
				if len(data) > agyMCPToolBudgetBytes {
					t.Errorf("%s: %d UTF-8 bytes, budget %d", tool.Name, len(data), agyMCPToolBudgetBytes)
				}
			}
			for _, name := range want.required {
				if !names[name] {
					t.Errorf("missing required tool %q", name)
				}
			}
		})
	}
}
