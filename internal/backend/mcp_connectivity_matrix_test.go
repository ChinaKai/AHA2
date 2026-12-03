package backend

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

// mcpConnectionModes are the three ways a Turn reaches AHA. Native and SSH
// stdio runs dial the configured address, so the rendered config is the same;
// the reverse tunnel is different because the reachable port only exists once
// the Turn starts.
var mcpConnectionModes = []struct {
	name    string
	baseURL string
	reverse *workspace.ReverseForward
}{
	{name: "native", baseURL: "http://127.0.0.1:9766"},
	{name: "ssh stdio", baseURL: "http://127.0.0.1:49152"},
	{name: "reverse tunnel", baseURL: "http://127.0.0.1:8766", reverse: &workspace.ReverseForward{
		Target: "127.0.0.1:8766", EnvName: "AHA2_AGENT_API_URL",
	}},
}

func mcpMatrixHTTPServers(baseURL string) []MCPServer {
	return []MCPServer{
		{
			Name: "aha2_channel", Transport: "http",
			URL:            baseURL + "/api/v1/agent/channel/mcp",
			URLFromEnv:     "AHA2_AGENT_API_URL",
			URLPath:        "/api/v1/agent/channel/mcp",
			BearerTokenEnv: "AHA2_AGENT_API_TOKEN",
		},
		{
			Name: "aha2-pet", Transport: "http",
			URL:            baseURL + "/api/v1/pet/mcp",
			URLFromEnv:     "AHA2_AGENT_API_URL",
			URLPath:        "/api/v1/pet/mcp",
			BearerTokenEnv: "AHA2_AGENT_API_TOKEN",
		},
	}
}

// TestMCPConfigMatrixAcrossBackendsAndConnectionModes pins the address rule for
// Claude, DSH and Codex in each connection mode. Claude and DSH resolve the AHA
// address inside the workspace and keep the env placeholder under a reverse tunnel.
// Codex renders config.toml literally and must drop an env-resolved server
// rather than bake in an address the tunnel never exposes.
func TestMCPConfigMatrixAcrossBackendsAndConnectionModes(t *testing.T) {
	t.Parallel()
	for _, mode := range mcpConnectionModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			httpServers := mcpMatrixHTTPServers(mode.baseURL)
			servers := append(httpServers, MCPServer{
				Name: "mcp_local", Transport: "stdio", Command: "node",
				Args: []string{"server.mjs"}, Env: map[string]string{"MODE": "test"},
			})

			t.Run("claude", func(t *testing.T) {
				config := claudeMCPConfig(servers)
				var rendered struct {
					MCPServers map[string]struct {
						URL     string
						Command string
						Headers map[string]string
					}
				}
				if err := json.Unmarshal([]byte(config), &rendered); err != nil {
					t.Fatal(err)
				}
				if rendered.MCPServers["mcp_local"].Command != "node" {
					t.Fatalf("Claude lost the stdio server: %s", config)
				}
				for _, server := range httpServers {
					entry := rendered.MCPServers[server.Name]
					if entry.URL != "${AHA2_AGENT_API_URL}"+server.URLPath ||
						entry.Headers["Authorization"] != "Bearer ${AHA2_AGENT_API_TOKEN}" {
						t.Fatalf("Claude did not render the runtime URL and bearer for %s: %s", server.Name, config)
					}
				}
			})

			t.Run("dsh", func(t *testing.T) {
				patch, err := dshProfilePatch(Request{
					Model: "model-test", WireAPI: "responses",
					Environment: map[string]string{
						"OPENAI_BASE_URL": "https://example.test/v1",
						"OPENAI_API_KEY":  "test-key",
					},
					MCPServers: servers,
				}, "/tmp/plugin.mjs", "/tmp/inbox.mjs")
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(patch, `command: "node"`) {
					t.Fatalf("DSH lost the stdio server:\n%s", patch)
				}
				for _, server := range httpServers {
					want := "serverName: " + server.Name + "\n" +
						"        transport: streamable-http\n" +
						"        url: !!js '`${process.env.AHA2_AGENT_API_URL}" + server.URLPath + "`'"
					if !strings.Contains(patch, want) || strings.Contains(patch, server.URL) {
						t.Fatalf("DSH did not render the runtime URL for %s:\n%s", server.Name, patch)
					}
				}
			})

			t.Run("codex", func(t *testing.T) {
				kept, skipped := codexMCPServersForRequest(Request{
					MCPServers: servers, ReverseForward: mode.reverse,
				})
				config := codexMCPConfigTOML(kept)
				if !strings.Contains(config, `command = "node"`) {
					t.Fatalf("Codex lost the stdio server:\n%s", config)
				}
				if mode.reverse == nil {
					if len(skipped) != 0 {
						t.Fatalf("Codex skipped %v without a reverse tunnel", skipped)
					}
					for _, server := range httpServers {
						table := "[mcp_servers." + strings.ReplaceAll(server.Name, "-", "_") + "]"
						want := table + "\n" + `default_tools_approval_mode = "approve"` + "\n" +
							`url = "` + server.URL + `"` + "\n" + `bearer_token_env_var = "AHA2_AGENT_API_TOKEN"`
						if !strings.Contains(config, want) {
							t.Fatalf("Codex lost the reachable URL for %s:\n%s", server.Name, config)
						}
					}
					return
				}
				if len(skipped) != len(httpServers) {
					t.Fatalf("skipped=%v, want both env-resolved servers", skipped)
				}
				for i, server := range httpServers {
					if !strings.Contains(skipped[i], server.Name) || !strings.Contains(skipped[i], "AHA2_AGENT_API_URL") {
						t.Fatalf("skipped=%v, want a diagnostic entry for %s", skipped, server.Name)
					}
					if strings.Contains(config, server.URL) ||
						strings.Contains(config, "mcp_servers."+strings.ReplaceAll(server.Name, "-", "_")) {
						t.Fatalf("Codex wrote an unreachable MCP registration:\n%s", config)
					}
				}
				event := codexMCPDiagnosticEvent(skipped)
				message, _ := event.Data["message"].(string)
				if event.Type != "agent_progress" || event.Data["diagnostic"] != "codex_mcp_address_unresolved" ||
					!strings.Contains(message, "aha2_channel") || !strings.Contains(message, "aha2-pet") {
					t.Fatalf("diagnostic event=%#v", event)
				}
			})
		})
	}
}

// TestCodexKeepsLiteralMCPURLsUnderReverseTunnel makes sure the filter only
// drops servers whose address is deferred to the environment. User servers
// and explicit pet URL overrides retain their configured addresses.
func TestCodexKeepsLiteralMCPURLsUnderReverseTunnel(t *testing.T) {
	t.Parallel()
	kept, skipped := codexMCPServersForRequest(Request{
		ReverseForward: &workspace.ReverseForward{Target: "127.0.0.1:8766", EnvName: "AHA2_AGENT_API_URL"},
		MCPServers: []MCPServer{
			{Name: "user_http", Transport: "http", URL: "http://127.0.0.1:9000/mcp"},
			{Name: "aha2-pet", Transport: "http", URL: "https://pet.example.test/custom-mcp"},
			{Name: "aha2_mail", Transport: "http", URL: "http://127.0.0.1:8766/api/v1/agent/mail/mcp",
				URLFromEnv: "AHA2_AGENT_API_URL", URLPath: "/api/v1/agent/mail/mcp"},
		},
	})
	if len(skipped) != 1 || !strings.Contains(skipped[0], "aha2_mail") {
		t.Fatalf("skipped=%v, want only the mail server", skipped)
	}
	if len(kept) != 2 || kept[0].Name != "user_http" || kept[1].Name != "aha2-pet" {
		t.Fatalf("kept=%#v", kept)
	}
}
