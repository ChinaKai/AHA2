package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// seedBrowserMCPGrant inserts a profile, session and grant straight into the
// store. The injection gate only reads these rows, so no browser host is
// needed. state selects an active, revoked, expired or closed-session lease.
func seedBrowserMCPGrant(t *testing.T, ctx context.Context, database *store.Store, task domain.Task, id, state string) {
	t.Helper()
	now := time.Now().UTC()
	profileID := "profile-" + id
	sessionID := "session-" + id
	if err := database.UpsertBrowserProfile(ctx, domain.BrowserProfile{
		ID: profileID, Name: profileID, BrowserKind: "edge", HostID: "local", State: "ready",
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	sessionState := domain.BrowserSessionStateReady
	if state == "closed" {
		sessionState = domain.BrowserSessionStateClosed
	}
	if err := database.CreateBrowserSession(ctx, domain.BrowserSession{
		ID: sessionID, ProfileID: profileID, HostID: "local", HostSessionID: "host-" + sessionID,
		State: sessionState, StartedAt: now, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	expiresAt := now.Add(time.Hour)
	revokedAt := time.Time{}
	switch state {
	case "revoked":
		revokedAt = now
	case "expired":
		expiresAt = now.Add(-time.Minute)
	}
	if err := database.CreateBrowserTaskGrant(ctx, domain.BrowserTaskGrant{
		ID: id, TaskID: task.ID, ProfileID: profileID, SessionID: sessionID,
		Capabilities: []string{"open_tab", "navigate", "snapshot"},
		ExpiresAt:    expiresAt, RevokedAt: revokedAt, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

func seedHardwareMCPGroup(t *testing.T, ctx context.Context, database *store.Store, task domain.Task) {
	t.Helper()
	now := time.Now().UTC()
	if err := database.ReplaceHardwareGroups(ctx, task.ID, []domain.HardwareGroup{{
		TaskID: task.ID, ID: "board", Position: 0, Description: "Main board",
		Mode:   domain.HardwareModeSerial,
		Serial: domain.HardwareSerialConfig{Device: "COM3", Baudrate: 115200},
		Access: domain.HardwareAccessReadWrite, CreatedAt: now, UpdatedAt: now,
	}}); err != nil {
		t.Fatal(err)
	}
}

func mcpDomainTools(allowed []string, name string) []string {
	result := make([]string, 0)
	for _, item := range allowed {
		if strings.HasPrefix(item, "mcp__"+name+"__") {
			result = append(result, item)
		}
	}
	return result
}

func hasMCPServer(servers []backend.MCPServer, name string) bool {
	for _, server := range servers {
		if server.Name == name {
			return true
		}
	}
	return false
}

func TestBrowserAndHardwareMCPAreIndependentBuiltins(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	service := NewService(database, nil, nil)

	servers, err := service.MCPServers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]domain.MCPServer{}
	for _, item := range servers {
		byID[item.ID] = item
	}
	for id, wantTools := range map[string]int{
		browserMCPName:  len(BrowserMCPToolNames()),
		hardwareMCPName: len(HardwareMCPToolNames()),
	} {
		item, ok := byID[id]
		if !ok {
			t.Fatalf("%s is missing from the catalog", id)
		}
		if !item.Builtin || !item.AutoInject || !item.Enabled || item.Health != "ok" {
			t.Fatalf("unexpected %s catalog entry: %#v", id, item)
		}
		if len(item.Tools) != wantTools {
			t.Fatalf("%s tools=%#v", id, item.Tools)
		}
		detail, err := service.MCPServerByID(ctx, id)
		if err != nil || len(detail.Tools) != wantTools {
			t.Fatalf("%s detail=%#v err=%v", id, detail, err)
		}
		if _, err := service.SaveMCPServer(ctx, domain.MCPServer{
			ID: id, Name: "x", Transport: "http", URL: "https://example.test",
		}); err == nil {
			t.Fatalf("reserved %s save was allowed", id)
		}
		if err := service.DeleteMCPServer(ctx, id); err == nil {
			t.Fatalf("%s delete was allowed", id)
		}
		normalized, err := service.normalizeTaskMCPServers(ctx, domain.Project{ID: "project-normal"}, []string{id})
		if err != nil || len(normalized) != 0 {
			t.Fatalf("%s was assignable: %#v err=%v", id, normalized, err)
		}
	}
	// Pin the published surface independently from the catalog implementation.
	// Read subsets must stay separate so adding write tools never advertises
	// device I/O to read-only or non-Main callers.
	wantHardware := []string{"hardware_list", "hardware_terminal_read", "hardware_file_materialize", "hardware_connect", "hardware_disconnect", "hardware_send", "hardware_login", "hardware_adb_exec", "hardware_exec", "hardware_file_push"}
	wantBrowser := []string{"browser_status", "browser_tabs_list", "browser_snapshot", "browser_frame", "browser_downloads_list", "browser_download_get", "browser_download_materialize", "browser_bookmarks_list", "browser_cookie_metadata", "browser_open", "browser_tab_open", "browser_tab_bind_current", "browser_tab_activate", "browser_tab_close", "browser_navigate", "browser_action", "browser_upload", "browser_upload_file", "browser_release"}
	if strings.Join(HardwareMCPToolNames(), ",") != strings.Join(wantHardware, ",") || strings.Join(BrowserMCPToolNames(), ",") != strings.Join(wantBrowser, ",") {
		t.Fatalf("published tools changed: browser=%v hardware=%v", BrowserMCPToolNames(), HardwareMCPToolNames())
	}
	if len(HardwareMCPToolNamesFor(false)) != 3 || len(BrowserMCPToolNamesFor(false)) != 9 {
		t.Fatal("write tools escaped the read subset")
	}

}

// TestBrowserHardwareMCPInjectionUsesIndependentTriggers proves the two
// domains are not merged into one condition: a hardware binding alone injects
// only hardware, a browser lease alone injects only browser, and channel input
// does not revoke either binding.
func TestBrowserHardwareMCPInjectionUsesIndependentTriggers(t *testing.T) {
	ctx, database, service, task, model := newStreamCompatFixture(t)
	const apiURL = "http://127.0.0.1:8766"
	sharedTaskID := task.ID
	desktopAvailable := false
	service.SetDesktopMCPAvailability(func(id string) bool { return desktopAvailable && id == task.ID })

	check := func(label string, task domain.Task, batchID string, wantBrowser, wantHardware bool) {
		t.Helper()
		servers, allowed := service.mcpRuntimeForTurn(ctx, task, "main", apiURL, batchID)
		if got, want := hasMCPServer(servers, desktopMCPName), desktopAvailable && task.ID == sharedTaskID; got != want {
			t.Fatalf("%s desktop server=%v want=%v", label, got, want)
		}
		if got := hasMCPServer(servers, browserMCPName); got != wantBrowser {
			t.Fatalf("%s browser server=%v want=%v servers=%#v", label, got, wantBrowser, servers)
		}
		browserTools := mcpDomainTools(allowed, browserMCPName)
		if len(browserTools) != len(BrowserMCPToolNames()) && wantBrowser {
			t.Fatalf("%s browser tools=%#v", label, browserTools)
		}
		if !wantBrowser && len(browserTools) != 0 {
			t.Fatalf("%s unexpected browser tools=%#v", label, browserTools)
		}
		if got := hasMCPServer(servers, hardwareMCPName); got != wantHardware {
			t.Fatalf("%s hardware server=%v want=%v servers=%#v", label, got, wantHardware, servers)
		}
		hardwareTools := mcpDomainTools(allowed, hardwareMCPName)
		if len(hardwareTools) != len(HardwareMCPToolNames()) && wantHardware {
			t.Fatalf("%s hardware tools=%#v", label, hardwareTools)
		}
		if !wantHardware && len(hardwareTools) != 0 {
			t.Fatalf("%s unexpected hardware tools=%#v", label, hardwareTools)
		}
	}

	check("no trigger", task, "", false, false)

	seedHardwareMCPGroup(t, ctx, database, task)
	check("hardware only", task, "", false, true)

	seedBrowserMCPGrant(t, ctx, database, task, "grant-both", "active")
	desktopAvailable = true
	check("both triggers", task, "", true, true)

	browserOnly, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: task.ProjectID, WorkspaceID: task.WorkspaceID, Title: "browser only",
		Request: "browser", ModelID: model.ID, CollaborationMode: "single", MaxAgents: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	seedBrowserMCPGrant(t, ctx, database, browserOnly, "grant-browser-only", "active")
	check("browser only", browserOnly, "", true, false)

	for _, state := range []string{"revoked", "expired", "closed"} {
		inactive, err := service.CreateTask(ctx, CreateTaskInput{
			ProjectID: task.ProjectID, WorkspaceID: task.WorkspaceID, Title: "inactive " + state,
			Request: "browser", ModelID: model.ID, CollaborationMode: "single", MaxAgents: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		seedBrowserMCPGrant(t, ctx, database, inactive, "grant-"+state, state)
		check(state+" grant", inactive, "", false, false)
	}

	// Resource grants remain valid for pure channel and mixed batches.
	raw, err := sql.Open("sqlite", filepath.Join(database.DataDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	insertInbox := func(batchID string, kinds ...string) {
		t.Helper()
		for _, kind := range kinds {
			payload := `{}`
			sourceAgent, sourceKind := "owner", "owner_message"
			if kind != "plain" {
				mode := strings.TrimPrefix(kind, "channel:")
				encoded, err := json.Marshal(map[string]any{
					"channel_context": map[string]any{
						"schema":          "aha2.channel.v1",
						"instance_id":     "instance-browser-hardware",
						"provider":        "test",
						"endpoint":        domain.ChannelEndpointGroupDigitalHuman,
						"conversation_id": "conversation-browser-hardware",
						"route":           map[string]any{"mode": mode},
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				payload = string(encoded)
				sourceAgent, sourceKind = "channel", "channel_message"
			}
			now := time.Now().UTC().Format(time.RFC3339Nano)
			if _, err := raw.ExecContext(ctx, `
				INSERT INTO agent_inbox(
					id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,message_id,
					content,payload_json,status,batch_id,created_at,claimed_at,processed_at
				) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				domain.NewID("inbox"), task.ID, "round-browser-hardware", "main", sourceAgent, sourceKind,
				"", "", "hello", payload, "claimed", batchID, now, now, "",
			); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, mode := range []string{"conversation_host", "task_route"} {
		batchID := "batch-browser-hardware-" + strings.ReplaceAll(mode, "_", "-")
		insertInbox(batchID, "channel:"+mode)
		check(mode+" batch", task, batchID, true, true)
		insertInbox(batchID+"-mixed", "plain", "channel:"+mode)
		check(mode+" mixed batch", task, batchID+"-mixed", true, true)
	}
	insertInbox("batch-browser-hardware-plain", "plain")
	check("plain batch", task, "batch-browser-hardware-plain", true, true)
	insertInbox("batch-browser-hardware-malformed", "raw:not-json")
	check("malformed batch", task, "batch-browser-hardware-malformed", true, true)

	check("pet task", domain.Task{ID: petTaskID}, "", false, false)
	check("pet project", domain.Task{ID: "task-pet-project", ProjectID: petProjectID}, "", false, false)
}

// TestBrowserHardwareMCPGatesRejectDirectCalls proves tool visibility is not
// authorization: the server-side gate refuses a Task whose triggers are absent
// even when a caller supplies a fully valid AgentCallContext.
func TestBrowserHardwareMCPGatesRejectDirectCalls(t *testing.T) {
	ctx, database, service, task, _ := newStreamCompatFixture(t)
	call := AgentCallContext{Task: task, Project: domain.Project{ID: task.ProjectID}}
	if service.AgentBrowserMCPAllowed(ctx, call) {
		t.Fatal("browser gate passed without an active grant")
	}
	if service.AgentHardwareMCPAllowed(ctx, call) {
		t.Fatal("hardware gate passed without a bound group")
	}
	seedHardwareMCPGroup(t, ctx, database, task)
	seedBrowserMCPGrant(t, ctx, database, task, "grant-direct", "active")
	if !service.AgentBrowserMCPAllowed(ctx, call) || !service.AgentHardwareMCPAllowed(ctx, call) {
		t.Fatal("gates rejected a Task holding both triggers")
	}
	other := domain.Task{ID: "task-without-triggers", ProjectID: task.ProjectID}
	otherCall := AgentCallContext{Task: other, Project: call.Project}
	if service.AgentBrowserMCPAllowed(ctx, otherCall) || service.AgentHardwareMCPAllowed(ctx, otherCall) {
		t.Fatal("gate borrowed another Task's triggers")
	}
}

func TestBrowserAutoOpenMCPInjectionAndVisibility(t *testing.T) {
	ctx, database, service, task, _ := newStreamCompatFixture(t)
	const apiURL = "http://127.0.0.1:8766"
	now := time.Now().UTC()

	// Without grant and without auto-open: aha2_browser is not injected.
	servers, allowed := service.mcpRuntimeForTurn(ctx, task, "main", apiURL, "")
	if hasMCPServer(servers, browserMCPName) || len(mcpDomainTools(allowed, browserMCPName)) != 0 {
		t.Fatalf("expected no browser MCP before auto-open: servers=%#v", servers)
	}

	profile := domain.BrowserProfile{
		ID: "profile-auto-open", Name: "Auto Edge", BrowserKind: domain.BrowserKindEdge,
		HostID: "local", State: domain.BrowserProfileStateIdle, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertBrowserProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpsertBrowserTaskAutoOpen(ctx, domain.BrowserTaskAutoOpen{
		TaskID: task.ID, Enabled: true, ProfileID: profile.ID, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Writable Main receives aha2_browser with all write tools including browser_open.
	servers, allowed = service.mcpRuntimeForTurn(ctx, task, "main", apiURL, "")
	if !hasMCPServer(servers, browserMCPName) {
		t.Fatalf("expected browser MCP when auto-open is enabled: servers=%#v", servers)
	}
	browserTools := mcpDomainTools(allowed, browserMCPName)
	if len(browserTools) != len(BrowserMCPToolNames()) {
		t.Fatalf("writable main browser tools=%d want=%d (%v)", len(browserTools), len(BrowserMCPToolNames()), browserTools)
	}
	if !strings.Contains(strings.Join(browserTools, ","), "mcp__aha2_browser__browser_open") {
		t.Fatalf("writable main missing browser_open: %v", browserTools)
	}

	// Non-Main collaborator sees read-only browser tools only (no browser_open).
	if _, err := database.UpsertTaskAgent(ctx, domain.TaskAgent{
		TaskID: task.ID, AgentID: "sub-001", Role: "sub", Status: "idle", Title: "Reviewer",
		RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, InheritMain: true,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	servers, allowed = service.mcpRuntimeForTurn(ctx, task, "sub-001", apiURL, "")
	if !hasMCPServer(servers, browserMCPName) {
		t.Fatalf("expected read-only browser MCP for collaborator: servers=%#v", servers)
	}
	subTools := mcpDomainTools(allowed, browserMCPName)
	if len(subTools) != len(BrowserMCPToolNamesFor(false)) {
		t.Fatalf("sub-agent browser tools=%v want read-only subset", subTools)
	}
	if strings.Contains(strings.Join(subTools, ","), "browser_open") {
		t.Fatalf("sub-agent must not see browser_open: %v", subTools)
	}

	// Channel-hosted Turn is excluded from auto-open injection.
	raw, err := sql.Open("sqlite", filepath.Join(database.DataDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	hostedPayload, err := json.Marshal(map[string]any{
		"channel_context": map[string]any{
			"schema":          "aha2.channel.v1",
			"instance_id":     "inst-hosted",
			"provider":        "test",
			"endpoint":        domain.ChannelEndpointGroupDigitalHuman,
			"conversation_id": "conv-hosted",
			"route":           map[string]any{"mode": "conversation_host"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `
		INSERT INTO agent_inbox(
			id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,message_id,
			content,payload_json,status,batch_id,created_at,claimed_at,processed_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		domain.NewID("inbox"), task.ID, "round-hosted", "main", "channel", "channel_message",
		"", "", "hello", string(hostedPayload), "claimed", "batch-hosted-auto-open",
		now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), "",
	); err != nil {
		t.Fatal(err)
	}
	servers, allowed = service.mcpRuntimeForTurn(ctx, task, "main", apiURL, "batch-hosted-auto-open")
	if hasMCPServer(servers, browserMCPName) || len(mcpDomainTools(allowed, browserMCPName)) != 0 {
		t.Fatalf("channel-hosted turn must not receive auto-open browser MCP: servers=%#v", servers)
	}

	// Deleting the profile cleans up auto-open and stops injection.
	if err := database.DeleteBrowserProfile(ctx, profile.ID); err != nil {
		t.Fatal(err)
	}
	servers, allowed = service.mcpRuntimeForTurn(ctx, task, "main", apiURL, "")
	if hasMCPServer(servers, browserMCPName) || len(mcpDomainTools(allowed, browserMCPName)) != 0 {
		t.Fatalf("expected no browser MCP after bound profile deletion: servers=%#v", servers)
	}
}
