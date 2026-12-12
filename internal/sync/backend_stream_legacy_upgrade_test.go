package sync_test

import (
	"context"
	"database/sql"
	"encoding/json"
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

type legacyStreamDevice struct {
	store  *store.Store
	runner syncer.Runner
	dbPath string
}

// reopen closes the device database and opens it again, as an upgraded build
// starting on the same file.
func (d *legacyStreamDevice) reopen(t *testing.T) {
	t.Helper()
	if err := d.store.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(context.Background(), d.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	d.store = database
	d.runner.Store = database
}

type legacyStreamFixture struct {
	center      *centersync.Store
	source      legacyStreamDevice
	destination legacyStreamDevice
	project     domain.Project
	task        domain.Task
	now         time.Time
}

// newLegacyStreamFixture builds a source and a destination device on one real
// center with one Task owned by the source.
func newLegacyStreamFixture(t *testing.T) legacyStreamFixture {
	t.Helper()
	ctx := context.Background()
	center, err := centersync.Open(ctx, filepath.Join(t.TempDir(), "center.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = center.Close() })
	server := httptest.NewServer(center.Handler())
	t.Cleanup(server.Close)
	makeDevice := func(id, token string) legacyStreamDevice {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "aha2.db")
		database, err := store.Open(ctx, dbPath)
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
		return legacyStreamDevice{store: database, runner: syncer.Runner{Store: database, Secrets: secretStore, TokenRef: syncer.DefaultTokenRef}, dbPath: dbPath}
	}
	f := legacyStreamFixture{center: center, source: makeDevice("legacy-owner", "owner-token"), destination: makeDevice("legacy-reader", "reader-token"), now: time.Now().UTC()}
	now := f.now
	f.project = domain.Project{ID: "legacy-project", Name: "Legacy", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{ID: "legacy-workspace", ProjectID: f.project.ID, Name: "local", Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now}
	env := domain.EnvGroup{ID: "legacy-env", Name: "Env", ProviderID: "stub", Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	model := domain.Model{ID: "legacy-model", DisplayName: "Model", ProviderID: "stub", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now}
	snapshot := domain.RuntimeConfigSnapshot{ID: "legacy-runtime", WorkspaceID: workspace.ID, Backend: "stub", ModelID: model.ID, WireModel: "stub", EnvGroupID: env.ID, EnvGroupRevision: 1, CreatedAt: now}
	f.task = domain.Task{ID: "legacy-task", ProjectID: f.project.ID, WorkspaceID: workspace.ID, Title: "Task", OriginalRequest: "sync", CurrentGoal: "sync", Status: domain.TaskWaitingUser, RuntimeConfigSnapshotID: snapshot.ID, CollaborationMode: "single", MaxAgents: 1, CreatedAt: now, UpdatedAt: now}
	for _, operation := range []func() error{
		func() error { return f.source.store.CreateProject(ctx, f.project) },
		func() error { return f.source.store.CreateWorkspace(ctx, workspace) },
		func() error { return f.source.store.UpsertEnvGroup(ctx, env) },
		func() error { return f.source.store.UpsertModel(ctx, model) },
		func() error { _, err := f.source.store.CreateTaskWithSnapshot(ctx, snapshot, f.task); return err },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f legacyStreamFixture) sync(t *testing.T, step string) {
	t.Helper()
	ctx := context.Background()
	if err := f.source.runner.RunOnce(ctx); err != nil {
		t.Fatalf("%s: source sync: %v", step, err)
	}
	if err := f.destination.runner.RunOnce(ctx); err != nil {
		t.Fatalf("%s: destination sync: %v", step, err)
	}
}

func (f legacyStreamFixture) addDurable(t *testing.T, kind, category, text string, offset int) {
	t.Helper()
	if _, err := f.source.store.AddConversationItem(context.Background(), domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: f.task.ID, RoundID: "legacy-round", TurnID: "legacy-turn", AgentID: "main",
		Category: category, Kind: kind, Summary: text, CreatedAt: f.now.Add(time.Duration(offset) * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
}

// rawDB opens a second connection to a device database to plant rows that only
// a build from before task-1098 could have written.
func rawDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// Upgrade path 1: a device that synced before task-1098 holds a mirrored
// backend_stream placeholder. Readers hide it, opening the database with the
// upgraded build removes it once (schema v192), and the final reply then
// arrives without it ever showing on the updates page.
func TestBackendStreamLegacyMirrorPlaceholderIsHiddenAndCleaned(t *testing.T) {
	ctx := context.Background()
	f := newLegacyStreamFixture(t)
	f.addDurable(t, "agent_message_update", "update", "durable progress", 1)
	f.sync(t, "durable update")

	db := rawDB(t, f.destination.dbPath)
	if _, err := db.ExecContext(ctx, `INSERT INTO sync_remote_task_objects(owner_device_id,object_type,object_id,task_id,project_id,payload_json,created_at,updated_at)
		SELECT owner_device_id,object_type,owner_device_id||':legacy-placeholder',task_id,project_id,
			json_set(payload_json,'$.id','legacy-placeholder','$.route_kind','backend_stream','$.summary','legacy draft'),created_at,updated_at
		FROM sync_remote_task_objects WHERE object_type='conversation' LIMIT 1;
		DELETE FROM schema_migrations WHERE version=192`); err != nil {
		t.Fatal(err)
	}
	countPlaceholders := func() int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_remote_task_objects WHERE object_type='conversation' AND json_extract(payload_json,'$.route_kind')='backend_stream'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if countPlaceholders() != 1 {
		t.Fatal("legacy placeholder was not planted")
	}
	mirrors, err := f.destination.store.RemoteTaskMirrors(ctx, f.project.ID)
	if err != nil || len(mirrors) != 1 {
		t.Fatalf("task mirror=%#v err=%v", mirrors, err)
	}
	publicID := mirrors[0].Task.ID
	updates := func(step string) []string {
		t.Helper()
		page, err := f.destination.store.RemoteConversationPageForAgent(ctx, publicID, "main", 0, 0, 100, []string{"update"})
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		var rows []string
		for _, item := range page.Items {
			if item.RouteKind == "backend_stream" {
				t.Fatalf("%s: updates page returned the legacy placeholder: %#v", step, item)
			}
			rows = append(rows, item.Kind+":"+item.Summary)
		}
		return rows
	}
	if rows := updates("before final reply"); len(rows) != 1 || rows[0] != "agent_message_update:durable progress" {
		t.Fatalf("before final reply rows=%q", rows)
	}
	detail, err := f.destination.store.RemoteTaskMirror(ctx, publicID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range detail.Conversation {
		if item.RouteKind == "backend_stream" {
			t.Fatalf("task mirror detail returned the legacy placeholder: %#v", item)
		}
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	f.destination.reopen(t)
	db = rawDB(t, f.destination.dbPath)
	f.addDurable(t, "agent_message", "chat", "final answer", 2)
	f.sync(t, "final reply")
	if rows := updates("after final reply"); len(rows) != 1 || rows[0] != "agent_message_update:durable progress" {
		t.Fatalf("after final reply rows=%q", rows)
	}
	if n := countPlaceholders(); n != 0 {
		t.Fatalf("mirror still holds %d legacy placeholders after the final reply", n)
	}
}

// Upgrade path 2: the outbox was filled before task-1098 and still holds a
// backend_stream placeholder. RunOnce drops it instead of uploading it and the
// queue drains.
func TestBackendStreamLegacyOutboxPlaceholderIsDropped(t *testing.T) {
	ctx := context.Background()
	f := newLegacyStreamFixture(t)
	f.sync(t, "initial")
	value, err := json.Marshal(domain.ConversationItem{
		ID: "legacy-queued", TaskID: f.task.ID, RoundID: "legacy-round", TurnID: "legacy-turn", AgentID: "main",
		RouteKind: "backend_stream", Category: "update", Kind: "agent_message_update", Summary: "queued legacy draft", CreatedAt: f.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(map[string]any{"owner_device_id": "legacy-owner", "project_id": f.project.ID, "task_id": f.task.ID, "value": json.RawMessage(value)})
	if err != nil {
		t.Fatal(err)
	}
	objectID := "legacy-owner:legacy-queued"
	if err := f.source.store.EnqueueSync(ctx, domain.SyncOutboxItem{Scope: "default", Object: domain.SyncObject{
		Type: syncer.TypeConversation, ID: objectID, Operation: "upsert", Payload: envelope, RemoteVersion: "v1", IdempotencyKey: syncer.TypeConversation + ":" + objectID + ":v1",
	}}); err != nil {
		t.Fatal(err)
	}
	if n, err := f.source.store.SyncOutboxCount(ctx, "default"); err != nil || n == 0 {
		t.Fatalf("outbox count=%d err=%v before upgrade push", n, err)
	}
	f.addDurable(t, "agent_message", "chat", "final answer", 1)
	f.sync(t, "after upgrade")

	if n, err := f.source.store.SyncOutboxCount(ctx, "default"); err != nil || n != 0 {
		t.Fatalf("outbox count=%d err=%v after RunOnce", n, err)
	}
	var after int64
	sawFinal := false
	for {
		events, cursor, err := f.center.Pull(ctx, "legacy-probe", after, 1000)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			if event.ObjectID == objectID || strings.Contains(string(event.Payload), "backend_stream") {
				t.Fatalf("center received the legacy placeholder: %s %s", event.ObjectID, event.Payload)
			}
			if strings.Contains(string(event.Payload), "final answer") {
				sawFinal = true
			}
		}
		if len(events) == 0 || cursor == after {
			break
		}
		after = cursor
	}
	if !sawFinal {
		t.Fatal("center never received the final reply; the push was not exercised")
	}
}
