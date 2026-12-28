package httpapi

import (
	"encoding/json"
	"slices"
	"testing"
)

// agy 1.5.21 on Windows advertised a 1,723 B tool and omitted a 1,728 B
// tool in the reported pet session. In AHA2 0.5.696 (b0ce1082) on the local
// machine, agy CLI silently dropped exactly the 3 built-in MCP tools above
// 1,500 B (desktop_action 1,563 B, aha_takeover_remote_task 1,582 B,
// browser_action 1,590 B) while loading all other 114 tools (largest:
// aha_task_config at 1,495 B). Keep a hard 1,450 B cap with headroom below
// the 1,495 B–1,563 B drop-off cliff.
const agyMCPToolBudgetBytes = 1450

func agyCachedMCPToolBytes(t *testing.T, tool mcpTool) int {
	t.Helper()
	// agy caches compact UTF-8 JSON with inputSchema renamed to parameters.
	// Field order and Go's HTML escaping match the observed cache files.
	cached := struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  map[string]any `json:"parameters"`
	}{tool.Name, tool.Description, tool.InputSchema}
	data, err := json.Marshal(cached)
	if err != nil {
		t.Fatalf("%s: serialize tool: %v", tool.Name, err)
	}
	return len(data)
}

func mcpToolListBytes(t *testing.T, tool mcpTool) int {
	t.Helper()
	data, err := json.Marshal(tool)
	if err != nil {
		t.Fatalf("%s: serialize tools/list tool: %v", tool.Name, err)
	}
	return len(data)
}

func TestBuiltinMCPToolSizeBudget(t *testing.T) {
	expected := map[string]struct {
		count    int
		required []string
	}{
		"aha2_core": {16, []string{
			"inbox_wait", "task_get", "task_list", "capabilities", "attachment_materialize",
			"memory_update", "progress", "task_message", "attachment_upload", "attachment_bind",
			"app_list", "app_open", "app_observe", "app_action", "app_status", "app_close",
		}},
		"aha2_knowledge": {7, []string{"knowledge_guide", "knowledge_submit"}},
		"aha2_workspace": {6, []string{"workspace_process_list"}},
		"aha2_browser":   {19, []string{"browser_status", "browser_open", "browser_download_materialize", "browser_upload_file"}},
		"aha2_desktop":   {5, []string{"desktop_status"}},
		"aha2_hardware":  {10, []string{"hardware_adb_exec", "hardware_exec", "hardware_file_materialize", "hardware_file_push"}},
		"aha2_mail":      {6, []string{"mail_send"}},
		"aha2_channel":   {9, []string{"channel_reply", "channel_outreach", "channel_doc_write"}},
		"aha2_collab":    {5, []string{"collab_batch_submit", "collab_agent_config", "collab_runtime_options", "collab_message"}},
		"aha2_pet": {57, []string{
			"aha_capabilities", "aha_create_task", "aha_task_config",
			"aha_hardware_resource", "aha_request_code_review",
			"aha_pet_work_state", "aha_takeover_remote_task", "aha_knowledge_write", "channel_doc_write",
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

				size := agyCachedMCPToolBytes(t, tool)
				listSize := mcpToolListBytes(t, tool)
				if tool.Name == "app_open" || tool.Name == "app_action" || tool.Name == "aha_knowledge_write" || tool.Name == "knowledge_submit" ||
					tool.Name == "desktop_action" || tool.Name == "browser_action" ||
					tool.Name == "aha_takeover_remote_task" || tool.Name == "aha_task_config" ||
					tool.Name == "channel_outreach" {
					t.Logf("%s: %d B agy / %d B tools/list (limit %d B)", tool.Name, size, listSize, agyMCPToolBudgetBytes)
				}
				if size > agyMCPToolBudgetBytes {
					t.Errorf("%s: %d UTF-8 bytes (agy cache), budget %d", tool.Name, size, agyMCPToolBudgetBytes)
				}
				if listSize > agyMCPToolBudgetBytes {
					t.Errorf("%s: %d UTF-8 bytes (tools/list), budget %d", tool.Name, listSize, agyMCPToolBudgetBytes)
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

// Budget the whole active, writable pet tool set, including the optional
// browser and mail domains and Feishu topic revocation in the heaviest case.
// Keep the estimated load below the observed 100,672 B (139 tools,
// 61,057 cache bytes plus per-tool summaries). These limits are
// regression limits; ACP measures its own budget in tokens. task-1218 added
// hardware_exec and hardware_file_materialize: +2 tools, +1,773 B schema and
// +2,343 B including summaries in both scenarios (measured on top of
// task-1217), and raised each limit by that increment. Measured after it:
// five_servers 83 tools / 49,810 B / 73,465 B, full_resources 109 tools /
// 59,802 B / 90,867 B. Before task-1231/1232/1233, baseline measured
// five_servers 83 tools / 50,249 B / 73,904 B and full_resources 109 tools /
// 60,241 B / 91,306 B. Combining task-1231 (desktop acceleration), task-1232
// (browser acceleration: +0 tools, +941 B in full_resources) and task-1233
// (hardware_file_push + hardware wait/connect/batch/filter: +1 tool) measures:
// five_servers 84 tools / 51,513 B / 75,453 B, full_resources 110 tools /
// 62,446 B / 93,796 B. task-1237 tightened the per-tool cap to 1,450 B and
// trimmed desktop_action, browser_action, aha_takeover_remote_task,
// aha_task_config and channel_outreach: five_servers measures 84 tools /
// 50,794 B / 74,734 B and full_resources measures 110 tools / 61,198 B /
// 92,548 B (every tool <= 1,450 B in both agy cache and tools/list formats).
// Compared with 6c142c38, task-1260 adds six app tools in both scenarios.
// Raise each limit by just that delta: 6 tools, 2,882 B schema and 4,592 B
// including summaries. The 1,450 B per-tool cap stays unchanged.
// task-1332 adds aha_channel_dead_letters to both scenarios: +1 tool,
// +857 B schema and +1,142 B including the estimated summary.
func TestPetAgyMCPScenarioBudgets(t *testing.T) {
	const estimatedSummaryBytes = 285
	catalog := builtinMCPTools()
	for _, scenario := range []struct {
		name                       string
		maximal                    bool
		tools, schema, withSummary int
	}{
		{"five_servers", false, 94, 55_039, 81_034},
		{"full_resources", true, 117, 65_139, 98_534},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			count, schema := 0, 0
			for _, tools := range petAgyMCPScenario(catalog, scenario.maximal) {
				count += len(tools)
				for _, tool := range tools {
					schema += agyCachedMCPToolBytes(t, tool)
				}
			}
			load := schema + count*estimatedSummaryBytes
			t.Logf("%d tools, %d B schema, %d B including estimated summaries", count, schema, load)
			if count > scenario.tools || schema > scenario.schema || load > scenario.withSummary {
				t.Errorf("budget exceeded; limits: %d tools, %d B schema, %d B including estimated summaries",
					scenario.tools, scenario.schema, scenario.withSummary)
			}
		})
	}
}

func petAgyMCPScenario(catalog map[string][]mcpTool, maximal bool) map[string][]mcpTool {
	servers := map[string][]mcpTool{
		"aha2_pet":      catalog["aha2_pet"],
		"aha2_desktop":  catalog["aha2_desktop"],
		"aha2_hardware": catalog["aha2_hardware"],
		"aha2_core": slices.DeleteFunc(slices.Clone(catalog["aha2_core"]), func(tool mcpTool) bool {
			return tool.Name == "task_message"
		}),
		"aha2_channel": channelRoutingMCPTools(),
	}
	if maximal {
		servers["aha2_channel"] = append(servers["aha2_channel"], channelTopicWakeMCPTool())
		servers["aha2_browser"] = catalog["aha2_browser"]
		servers["aha2_mail"] = catalog["aha2_mail"]
	}
	return servers
}
