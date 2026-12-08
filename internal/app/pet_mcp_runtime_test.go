package app

import (
	"reflect"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestPetMCPRuntimeEndpoint(t *testing.T) {
	fixture := newPetTaskFixture(t)
	capabilities := agentapi.NewCapabilities()
	const path = "/api/v1/pet/mcp"
	const tokenEnv = "AHA2_AGENT_API_TOKEN"
	for _, tc := range []struct {
		name, agentAPIURL, override string
		capabilities                *agentapi.Capabilities
		want                        backend.MCPServer
	}{
		{
			name: "remote tunnel", agentAPIURL: " http://127.0.0.1:49152/ ", capabilities: capabilities,
			want: backend.MCPServer{
				URL: "http://127.0.0.1:49152" + path, URLFromEnv: "AHA2_AGENT_API_URL",
				URLPath: path, BearerTokenEnv: tokenEnv,
			},
		},
		{
			name: "custom local port", agentAPIURL: "http://127.0.0.1:9766", capabilities: capabilities,
			want: backend.MCPServer{
				URL: "http://127.0.0.1:9766" + path, URLFromEnv: "AHA2_AGENT_API_URL",
				URLPath: path, BearerTokenEnv: tokenEnv,
			},
		},
		{
			name: "explicit override", agentAPIURL: "http://127.0.0.1:49152",
			override: " https://pet.example.test/custom-mcp ", capabilities: capabilities,
			want: backend.MCPServer{URL: "https://pet.example.test/custom-mcp", BearerTokenEnv: tokenEnv},
		},
		{
			name: "empty agent API URL", override: " ", capabilities: capabilities,
			want: backend.MCPServer{URL: "http://127.0.0.1:8766" + path},
		},
		{
			name: "without capabilities", agentAPIURL: "http://127.0.0.1:9766",
			want: backend.MCPServer{
				URL: "http://127.0.0.1:9766" + path, URLFromEnv: "AHA2_AGENT_API_URL", URLPath: path,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AHA2_PET_MCP_URL", tc.override)
			fixture.service.SetAgentAPI(tc.capabilities, "http://127.0.0.1:8766")
			servers, allowed := fixture.service.mcpRuntimeForTurn(fixture.ctx, domain.Task{ID: petTaskID}, "main", tc.agentAPIURL, "")
			var pet backend.MCPServer
			for _, server := range servers {
				if server.Name == "aha2-pet" {
					pet = server
					break
				}
			}
			want := tc.want
			want.Name, want.Transport = "aha2-pet", "http"
			want.Builtin = true
			if !reflect.DeepEqual(pet, want) {
				t.Fatalf("pet MCP = %#v, want %#v", pet, want)
			}
			t.Logf("pet MCP = %#v", pet)
			for _, name := range allowed {
				if strings.HasPrefix(name, "mcp__aha2-pet__") {
					return
				}
			}
			t.Fatalf("pet MCP tools missing from allowlist: %#v", allowed)
		})
	}
}
