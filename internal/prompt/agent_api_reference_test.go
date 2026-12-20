package prompt

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/store"
)

// TestAgentAPIReferenceTellsTheAgentToUseTheVariable pins the contract that keeps
// the Agent API address correct across Turns.
//
// The reachable address is chosen per Turn and, for a remote workspace, is often a
// tunnel port assigned when the Turn starts. The backend session, however, is
// resumed across Turns and carries its own transcript, so an address the Agent
// wrote in an earlier turn is still in its context. If this reference presents a
// single literal address as authoritative, the Agent reuses that stale address and
// every call fails to connect — with the failure appearing as an unreachable
// control plane rather than as a stale value in the Agent's own history.
func TestAgentAPIReferenceTellsTheAgentToUseTheVariable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	engine := NewEngine(database)
	input := sharedSnapshotTestInput()
	input.AgentAPIURL = "http://127.0.0.1:8766"

	result, err := engine.Build(ctx, input)
	if err != nil {
		t.Fatal(err)
	}

	var reference string
	for _, item := range result.SharedManifest {
		if item.ID == "agent-api" {
			reference = item.Content
		}
	}
	short := strings.Index(reference, `{"after_cursor":0,"timeout_seconds":1}`)
	long := strings.Index(reference, `{"after_cursor":0,"timeout_seconds":20}`)
	if short < 0 || long <= short || !strings.Contains(reference[short:long], "POST /api/v1/agent/turn/inbox/wait") || !strings.Contains(reference[short:long], "next_cursor") || !strings.Contains(reference[:short], "1–30 seconds") {
		t.Fatalf("ordinary poll and explicit collaboration wait examples missing or out of order: %d/%d", short, long)
	}
	if reference == "" {
		t.Fatal("the agent-api reference is missing from the shared manifest")
	}

	if !strings.Contains(reference, "AHA2_AGENT_API_URL") {
		t.Fatal("reference does not name the environment variable the agent must use")
	}
	// The stale-address failure this prevents: a lone literal presented as the API.
	if strings.Contains(reference, "exposes a Task-scoped API at http") {
		t.Fatal("reference still presents one fixed address as authoritative")
	}
	// The literal still renders, but only as a hint alongside the variable.
	if !strings.Contains(reference, "http://127.0.0.1:8766") {
		t.Fatal("the literal hint address stopped rendering")
	}
	if !strings.Contains(reference, "stale") {
		t.Fatal("reference does not warn that an earlier address may be stale")
	}
}

func TestAgentAPIMemoryLinesAreDocumented(t *testing.T) {
	t.Parallel()
	docs, err := os.ReadFile(filepath.Join("..", "..", "docs", "agent-api.md"))
	if err != nil {
		t.Fatal(err)
	}
	reference, err := templateFiles.ReadFile("templates/resource-agent-api.md")
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"repo docs": string(docs), "Turn reference": string(reference)} {
		for _, expected := range []string{"PATCH /api/v1/agent/turn/memory", `"lines":[`, `^[a-z0-9][a-z0-9_-]{0,31}$`, "200"} {
			if !strings.Contains(body, expected) {
				t.Fatalf("%s does not document %q", name, expected)
			}
		}
	}
}
