package sync_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/centersync"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
	syncer "github.com/ChinaKai/AHA2/internal/sync"
	_ "modernc.org/sqlite"
)

func TestExistingCursorUpgradeLeavesDivergentKnowledgeLocal(t *testing.T) {
	ctx := context.Background()
	center, err := centersync.Open(ctx, filepath.Join(t.TempDir(), "center.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer center.Close()
	server := httptest.NewServer(center.Handler())
	defer server.Close()

	type device struct {
		path    string
		store   *store.Store
		secrets *secrets.FileStore
		runner  syncer.Runner
	}
	makeDevice := func(id, token string) device {
		dir := t.TempDir()
		path := filepath.Join(dir, "aha2.db")
		database, err := store.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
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
		return device{path: path, store: database, secrets: secretStore, runner: syncer.Runner{Store: database, Secrets: secretStore, TokenRef: syncer.DefaultTokenRef}}
	}
	source := makeDevice("source", "source-token")
	destination := makeDevice("destination", "destination-token")
	defer source.store.Close()
	now := time.Now().UTC()
	project := domain.Project{ID: "shared-project", Name: "Shared", ProjectType: "folder", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	for _, database := range []*store.Store{source.store, destination.store} {
		if err := database.CreateProject(ctx, project); err != nil {
			t.Fatal(err)
		}
		if err := database.CreateKnowledge(ctx, domain.KnowledgeEntry{ID: "shared-knowledge", Scope: "project", ProjectID: project.ID, Type: "practice", Title: "Shared", Body: "canonical", Status: domain.KnowledgeVerified, Revision: 1, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if err := source.runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := destination.runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	entry, err := destination.store.Knowledge(ctx, "shared-knowledge")
	if err != nil {
		t.Fatal(err)
	}
	globalRoot, err := destination.store.EnsureKnowledgeRoot(ctx, "global", "")
	if err != nil {
		t.Fatal(err)
	}
	entry.Scope, entry.ProjectID, entry.ParentID = "global", "", globalRoot.ID
	if err := destination.store.UpdateKnowledge(ctx, entry); err != nil {
		t.Fatal(err)
	}
	state, err := destination.store.SyncState(ctx, "default")
	if err != nil || state.Cursor == "" {
		t.Fatalf("destination did not establish an old cursor: %#v err=%v", state, err)
	}
	// An upgrade can encounter all three at once: a backed-off outbox,
	// old conflicts and a page of stale events before a valid update.
	var history []centersync.Event
	for _, kind := range []string{"knowledge", "skill", "knowledge_proposal", "knowledge_binding", "knowledge_library"} {
		for _, op := range []string{"upsert", "delete"} {
			var payload json.RawMessage
			if op == "upsert" {
				payload = json.RawMessage(`{"scope":"global","title":"old","body":"old","revision":55,"resurrect":"old"}`)
			}
			key := kind + "-" + op
			obj := domain.SyncObject{Type: kind, ID: entry.ID, Operation: op, IdempotencyKey: key, Payload: payload}
			if err := destination.store.EnqueueSync(ctx, domain.SyncOutboxItem{ID: key, Scope: "default", Object: obj}); err != nil {
				t.Fatal(err)
			}
			if op == "delete" {
				if err := destination.store.FailSync(ctx, key, "retry", now.Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			if err := destination.store.AddSyncConflict(ctx, domain.SyncConflict{Scope: "default", ObjectType: kind, ObjectID: entry.ID, RemotePayload: payload}); err != nil {
				t.Fatal(err)
			}
			history = append(history, centersync.Event{EventID: "old-" + key, ObjectType: kind, ObjectID: entry.ID, Operation: op, Payload: payload, Version: 1})
		}
	}
	for i := 0; i < 101; i++ {
		history = append(history, centersync.Event{EventID: fmt.Sprintf("old-skill-%d", i), ObjectID: "old-skill", ObjectType: "skill", Operation: "delete", Version: int64(i + 1)})
	}
	history = append(history, centersync.Event{EventID: "valid", ObjectType: "provider", ObjectID: "after-old", Operation: "upsert", Payload: json.RawMessage(`{"name":"after-old"}`), Version: 1})
	if _, err := center.Push(ctx, "legacy", history); err != nil {
		t.Fatal(err)
	}
	preview, err := destination.runner.Preview(ctx)
	if err != nil || preview.Pending != 0 || preview.Conflicts != 0 || preview.RemoteUpserts != 1 || preview.RemoteDeletes != 0 {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	if err := destination.store.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", destination.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`DELETE FROM schema_migrations WHERE version=35; ALTER TABLE sync_state DROP COLUMN replay_required`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	destination.store, err = store.Open(ctx, destination.path)
	if err != nil {
		t.Fatal(err)
	}
	defer destination.store.Close()
	destination.runner.Store = destination.store
	state, err = destination.store.SyncState(ctx, "default")
	if err != nil || !state.ReplayRequired || state.Cursor != "" {
		t.Fatalf("upgrade did not schedule replay: %#v err=%v", state, err)
	}
	if err := destination.runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	entry, err = destination.store.Knowledge(ctx, "shared-knowledge")
	if err != nil || entry.Scope != "global" || entry.ProjectID != "" || entry.Body != "canonical" {
		t.Fatalf("replay changed local knowledge: %#v err=%v", entry, err)
	}
	state, err = destination.store.SyncState(ctx, "default")
	if err != nil || state.ReplayRequired || state.Cursor == "" {
		t.Fatalf("replay did not finish: %#v err=%v", state, err)
	}
	if _, err := destination.store.Provider(ctx, "after-old"); err != nil {
		t.Fatal(err)
	}
	if err := destination.runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	preview, err = destination.runner.Preview(ctx)
	if err != nil || preview.Pending != 0 || preview.Conflicts != 0 || preview.RemoteUpserts+preview.RemoteDeletes != 0 {
		t.Fatalf("after replay=%+v err=%v", preview, err)
	}
	events, _, err := center.Pull(ctx, "audit", 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.DeviceID != "legacy" && (event.ObjectType == "knowledge" || event.ObjectType == "skill" || event.ObjectType == "knowledge_binding" || event.ObjectType == "knowledge_proposal" || event.ObjectType == "knowledge_library") {
			t.Fatal("legacy knowledge was published")
		}
	}
}
