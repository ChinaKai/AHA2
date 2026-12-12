package sync_test

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/centersync"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
	syncer "github.com/ChinaKai/AHA2/internal/sync"
)

// task-1098 review M1: a Turn's backend_stream placeholder is replaced and
// deleted on the source within the Turn, and conversation rows have no delete
// propagation. It must stay a local display: after streaming, conversion to a
// durable update and the final reply, the mirror holds exactly the durable
// rows and no ghost placeholder.
func TestBackendStreamPlaceholdersNeverReachTheMirror(t *testing.T) {
	ctx := context.Background()
	center, err := centersync.Open(ctx, filepath.Join(t.TempDir(), "center.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer center.Close()
	server := httptest.NewServer(center.Handler())
	defer server.Close()
	type device struct {
		store  *store.Store
		runner syncer.Runner
	}
	makeDevice := func(id, token string) device {
		dir := t.TempDir()
		database, err := store.Open(ctx, filepath.Join(dir, "aha2.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.Close() })
		secretStore, err := secrets.Open(filepath.Join(dir, "secrets.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := secretStore.PutMany(map[string]string{syncer.DefaultTokenRef: token}); err != nil {
			t.Fatal(err)
		}
		if err := database.PutSyncSettings(ctx, domain.SyncSettings{Scope: "default", Enabled: true, Endpoint: server.URL, DeviceID: id, IntervalSeconds: 60}); err != nil {
			t.Fatal(err)
		}
		if err := center.PutDeviceToken(ctx, id, token); err != nil {
			t.Fatal(err)
		}
		return device{store: database, runner: syncer.Runner{Store: database, Secrets: secretStore, TokenRef: syncer.DefaultTokenRef}}
	}
	source := makeDevice("stream-owner", "owner-token")
	destination := makeDevice("stream-reader", "reader-token")
	now := time.Now().UTC()
	project := domain.Project{ID: "stream-project", Name: "Stream", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{ID: "stream-workspace", ProjectID: project.ID, Name: "local", Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now}
	env := domain.EnvGroup{ID: "stream-env", Name: "Env", ProviderID: "stub", Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	model := domain.Model{ID: "stream-model", DisplayName: "Model", ProviderID: "stub", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now}
	snapshot := domain.RuntimeConfigSnapshot{ID: "stream-runtime", WorkspaceID: workspace.ID, Backend: "stub", ModelID: model.ID, WireModel: "stub", EnvGroupID: env.ID, EnvGroupRevision: 1, CreatedAt: now}
	task := domain.Task{ID: "stream-task", ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "Task", OriginalRequest: "sync", CurrentGoal: "sync", Status: domain.TaskWaitingUser, RuntimeConfigSnapshotID: snapshot.ID, CollaborationMode: "single", MaxAgents: 1, CreatedAt: now, UpdatedAt: now}
	for _, operation := range []func() error{
		func() error { return source.store.CreateProject(ctx, project) },
		func() error { return source.store.CreateWorkspace(ctx, workspace) },
		func() error { return source.store.UpsertEnvGroup(ctx, env) },
		func() error { return source.store.UpsertModel(ctx, model) },
		func() error { _, err := source.store.CreateTaskWithSnapshot(ctx, snapshot, task); return err },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	const turnID = "stream-turn"
	at := func(offset int) time.Time { return now.Add(time.Duration(offset) * time.Second) }
	sync := func(step string) {
		t.Helper()
		if err := source.runner.RunOnce(ctx); err != nil {
			t.Fatalf("%s: source sync: %v", step, err)
		}
		if err := destination.runner.RunOnce(ctx); err != nil {
			t.Fatalf("%s: destination sync: %v", step, err)
		}
	}
	stream := func(text string, offset int) {
		t.Helper()
		if _, err := source.store.UpsertBackendStreamItem(ctx, domain.ConversationItem{
			ID: domain.NewID("conversation"), TaskID: task.ID, RoundID: "stream-round", TurnID: turnID, AgentID: "main",
			Category: "update", Kind: "agent_message_update", Summary: text, CreatedAt: at(offset),
		}); err != nil {
			t.Fatal(err)
		}
	}
	stream("first draft", 1)
	// The exporter itself skips the placeholder; the receiver's guard is only
	// for senders from before this change.
	exported, err := syncer.ExportBusinessObjectsForDevice(ctx, source.store, "stream-owner")
	if err != nil {
		t.Fatal(err)
	}
	for _, object := range exported {
		if object.Type == syncer.TypeConversation && strings.Contains(string(object.Payload), "backend_stream") {
			t.Fatalf("exported a stream placeholder: %s", object.Payload)
		}
	}
	sync("first placeholder")
	stream("first draft, longer", 2)
	sync("growing placeholder")
	if _, err := source.store.ReplaceBackendStreamItem(ctx, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: task.ID, RoundID: "stream-round", TurnID: turnID, AgentID: "main",
		StreamAgentID: "main", FromAgentID: "main", ToAgentID: "owner", RouteKind: "agent_progress",
		Category: "update", Kind: "agent_message_update", Summary: "first draft, longer", CreatedAt: at(3),
	}); err != nil {
		t.Fatal(err)
	}
	sync("durable update")
	stream("final answer", 4)
	sync("second segment placeholder")
	if _, err := source.store.FinalizeTurnReply(ctx, domain.Message{
		ID: domain.NewID("message"), TaskID: task.ID, TurnID: turnID, Role: "assistant", Sender: "main", Content: "final answer", CreatedAt: at(5),
	}, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: task.ID, RoundID: "stream-round", TurnID: turnID, AgentID: "main",
		Category: "chat", Kind: "agent_message", Summary: "final answer", CreatedAt: at(5),
	}); err != nil {
		t.Fatal(err)
	}
	sync("final reply")

	summarize := func(items []domain.ConversationItem) (placeholders int, rows []string) {
		for _, item := range items {
			if item.TurnID != turnID {
				continue
			}
			if item.RouteKind == "backend_stream" {
				placeholders++
			}
			rows = append(rows, item.Kind+":"+item.Summary)
		}
		return placeholders, rows
	}
	page, err := source.store.ConversationPageForAgent(ctx, task.ID, "main", 0, 0, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	sourcePlaceholders, sourceRows := summarize(page.Items)
	mirrors, err := destination.store.RemoteTaskMirrors(ctx, project.ID)
	if err != nil || len(mirrors) != 1 {
		t.Fatalf("task mirror=%#v err=%v", mirrors, err)
	}
	detail, err := destination.store.RemoteTaskMirror(ctx, mirrors[0].Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	remotePlaceholders, remoteRows := summarize(detail.Conversation)
	want := []string{"agent_message_update:first draft, longer", "agent_message:final answer"}
	if sourcePlaceholders != 0 || remotePlaceholders != 0 {
		t.Fatalf("placeholders source=%d remote=%d; remote rows %q", sourcePlaceholders, remotePlaceholders, remoteRows)
	}
	if len(sourceRows) != len(want) || len(remoteRows) != len(want) {
		t.Fatalf("rows source=%q remote=%q want %q", sourceRows, remoteRows, want)
	}
	for i := range want {
		if sourceRows[i] != want[i] || remoteRows[i] != want[i] {
			t.Fatalf("rows source=%q remote=%q want %q", sourceRows, remoteRows, want)
		}
	}
}
