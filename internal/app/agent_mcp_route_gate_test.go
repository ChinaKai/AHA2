package app

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type routeGateState struct{ collab, knowledge, workspace bool }

// routeGate reads the three domain gates on both paths: the per-call check
// (AgentXxxMCPAllowed) and the runtime injection (mcpRuntimeForTurn). The two
// must agree, or a Turn is offered tools its calls are refused, or the reverse.
func routeGate(t *testing.T, f *collabMCPFixture, task domain.Task, turn domain.Turn, name string) routeGateState {
	t.Helper()
	call := AgentCallContext{Task: task, Turn: turn, Project: domain.Project{ID: task.ProjectID}}
	state := routeGateState{
		collab:    f.service.AgentCollabMCPAllowed(f.ctx, call),
		knowledge: f.service.AgentKnowledgeMCPAllowed(f.ctx, call),
		workspace: f.service.AgentWorkspaceMCPAllowed(f.ctx, call),
	}
	servers, _ := f.service.mcpRuntimeForTurn(f.ctx, task, turn.AgentID, "http://127.0.0.1:8766", turn.InboxBatchID)
	injected := routeGateState{
		collab:    hasMCPServer(servers, collabMCPName),
		knowledge: hasMCPServer(servers, knowledgeMCPName),
		workspace: hasMCPServer(servers, workspaceMCPName),
	}
	if state != injected {
		t.Fatalf("%s: call gate %+v differs from runtime injection %+v", name, state, injected)
	}
	return state
}

func routeGateExec(t *testing.T, f *collabMCPFixture, query string, args ...any) {
	t.Helper()
	raw, err := sql.Open("sqlite", filepath.Join(f.database.DataDir(), "aha2.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// TestRoutedTaskKeepsKnowledgeAndWorkspaceDomains is the case that used to be
// refused: an ordinary Task bound to a group lost aha2_collab, aha2_knowledge
// and aha2_workspace on every Turn, including one the owner started from the
// Web. A task_route binding no longer closes any of them — on a Web Turn, on a
// Turn the group started, or on a batch that mixes both. Only input from a
// hosted conversation, or a payload that cannot be read, closes the knowledge
// and workspace domains; collaboration follows its mode throughout.
func TestRoutedTaskKeepsKnowledgeAndWorkspaceDomains(t *testing.T) {
	f := newCollabMCPFixture(t, "auto", 3)
	open, hostedInput := routeGateState{true, true, true}, routeGateState{collab: true}
	turnWith := func(name string, kinds ...string) domain.Turn {
		t.Helper()
		turn := f.turn
		turn.InboxBatchID = "batch-route-" + name
		collabInsertInbox(t, f.database, f.task, f.turn.RoundID, turn.InboxBatchID, kinds...)
		return turn
	}
	scenarios := []struct {
		name  string
		kinds []string
		want  routeGateState
	}{
		{"web", []string{"plain"}, open},
		{"group", []string{"channel:task_route"}, open},
		{"web-then-group", []string{"plain", "channel:task_route"}, open},
		{"group-then-web", []string{"channel:task_route", "plain"}, open},
		{"hosted", []string{"channel:conversation_host"}, hostedInput},
		{"web-then-hosted", []string{"plain", "channel:conversation_host"}, hostedInput},
		{"hosted-then-group", []string{"channel:conversation_host", "channel:task_route"}, hostedInput},
		{"malformed", []string{"plain", "raw:not-json"}, hostedInput},
	}
	turns := map[string]domain.Turn{}
	for _, scenario := range scenarios {
		turns[scenario.name] = turnWith(scenario.name, scenario.kinds...)
	}
	check := func(stage string) {
		t.Helper()
		for _, scenario := range scenarios {
			if got := routeGate(t, f, f.task, turns[scenario.name], stage+"/"+scenario.name); got != scenario.want {
				t.Fatalf("%s/%s: %+v, want %+v", stage, scenario.name, got, scenario.want)
			}
		}
		// A Turn without a starting batch is an ordinary Turn.
		if got := routeGate(t, f, f.task, domain.Turn{TaskID: f.task.ID, AgentID: "main"}, stage+"/no batch"); got != open {
			t.Fatalf("%s/no batch: %+v", stage, got)
		}
		// A sub-agent never has the collab domain; the other two are its own.
		sub := turns["group"]
		sub.AgentID = "sub-001"
		if got := routeGate(t, f, f.task, sub, stage+"/sub"); got != (routeGateState{knowledge: true, workspace: true}) {
			t.Fatalf("%s/sub: %+v", stage, got)
		}
	}
	check("no route")

	// The conversation is hosted by another Task, as every production route is.
	collabRouteTask(t, f.database, f.task.ID, "task-route-host")
	servers, _ := f.service.mcpRuntimeForTurn(f.ctx, f.task, "main", "http://127.0.0.1:8766", turns["web"].InboxBatchID)
	if !hasMCPServer(servers, channelMCPName) {
		t.Fatal("route fixture did not bring the channel MCP")
	}
	check("active route")

	// Each domain still answers to its own switch on the routed Task.
	single := f.task
	single.CollaborationMode = "single"
	if got := routeGate(t, f, single, turns["group"], "single mode"); got != (routeGateState{knowledge: true, workspace: true}) {
		t.Fatalf("single-mode routed Task: %+v", got)
	}
	noKnowledge := f.task
	noKnowledge.KnowledgePolicy = "disabled"
	if domain.KnowledgeEnabled(noKnowledge) {
		t.Fatal("fixture did not switch knowledge off")
	}
	if got := routeGate(t, f, noKnowledge, turns["group"], "knowledge off"); got != (routeGateState{collab: true, workspace: true}) {
		t.Fatalf("routed Task with knowledge off: %+v", got)
	}
	noWorkspace := f.task
	noWorkspace.WorkspaceID = ""
	if got := routeGate(t, f, noWorkspace, turns["group"], "no workspace"); got != (routeGateState{collab: true, knowledge: true}) {
		t.Fatalf("routed Task without a Workspace: %+v", got)
	}
}

// TestChannelHostedTaskNeverGetsProjectDomains keeps the host boundary: a Task
// in a channel host Project answers an external conversation, so even a Turn
// the owner starts from the Web runs without the knowledge and workspace
// domains. Collaboration is the Task's own setting and is not affected.
func TestChannelHostedTaskNeverGetsProjectDomains(t *testing.T) {
	for _, hostedBy := range []string{"project type", "instance host project", "conversation host"} {
		t.Run(hostedBy, func(t *testing.T) {
			f := newCollabMCPFixture(t, "auto", 3)
			collabInsertInbox(t, f.database, f.task, f.turn.RoundID, f.turn.InboxBatchID, "plain")
			if got := routeGate(t, f, f.task, f.turn, "before hosting"); got != (routeGateState{true, true, true}) {
				t.Fatalf("ordinary Task: %+v", got)
			}
			switch hostedBy {
			case "project type":
				routeGateExec(t, f, `UPDATE projects SET project_type='channel' WHERE id=?`, f.task.ProjectID)
			case "instance host project":
				routeGateExec(t, f, `PRAGMA foreign_keys=OFF; INSERT INTO channel_instances(id,plugin_id,owner_id,runtime_device_id,name,status,revision,host_project_id,host_workspace_id,config_json,created_at,updated_at) VALUES('hosted-instance','plugin','owner','device','Fixture','ready',1,'`+f.task.ProjectID+`','','{}','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
			case "conversation host":
				routeGateExec(t, f, `PRAGMA foreign_keys=OFF; INSERT INTO channel_conversations(id,instance_id,endpoint_id,scope_key_version,scope_key,host_task_id,status,created_at,updated_at) VALUES('hosted-conversation','instance','endpoint',1,'scope','`+f.task.ID+`','active','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
			}
			for _, turn := range []domain.Turn{f.turn, {TaskID: f.task.ID, AgentID: "main"}} {
				if got := routeGate(t, f, f.task, turn, hostedBy); got != (routeGateState{collab: true}) {
					t.Fatalf("channel-hosted Task: %+v, want collab only", got)
				}
			}
		})
	}
}

// TestKnowledgeAndWorkspaceGatesFailClosedOnStoreError closes the database: a
// gate that cannot tell whether the Task is channel-hosted must refuse.
func TestKnowledgeAndWorkspaceGatesFailClosedOnStoreError(t *testing.T) {
	f := newCollabMCPFixture(t, "auto", 3)
	if !f.service.AgentKnowledgeMCPAllowed(f.ctx, f.callContext()) || !f.service.AgentWorkspaceMCPAllowed(f.ctx, f.callContext()) {
		t.Fatal("ordinary Task was refused before the store closed")
	}
	if f.service.agentMCPChannelBound(f.ctx, f.task, "") {
		t.Fatal("ordinary Task was reported channel-bound")
	}
	if err := f.database.Close(); err != nil {
		t.Fatal(err)
	}
	for _, batchID := range []string{"", f.turn.InboxBatchID} {
		if !f.service.agentMCPChannelBound(f.ctx, f.task, batchID) {
			t.Fatalf("store error with batch %q did not fail closed", batchID)
		}
	}
	if f.service.AgentKnowledgeMCPAllowed(f.ctx, f.callContext()) || f.service.AgentWorkspaceMCPAllowed(f.ctx, f.callContext()) {
		t.Fatal("a closed store left a domain open")
	}
}
