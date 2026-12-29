package sync

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func graphDelivery(t *testing.T, kind, id, version string, value any) domain.SyncObject {
	t.Helper()
	taskID := "task"
	if kind == TypeProject || kind == TypeWorkspace {
		taskID = ""
	}
	obj := graphObject(t, kind, id, "peer", "project", taskID, value)
	obj.RemoteVersion = version
	obj.IdempotencyKey = kind + ":" + id + ":" + version
	obj.EventID = "event:" + obj.IdempotencyKey
	return obj
}

func checkGraphPull(t *testing.T, db *store.Store, cursor string, conflicts int) []domain.SyncConflict {
	t.Helper()
	state, err := db.SyncState(t.Context(), "default")
	if err != nil || state.Cursor != cursor {
		t.Fatalf("cursor = %q, want %q, err=%v", state.Cursor, cursor, err)
	}
	got, err := db.SyncConflicts(t.Context(), "default")
	if err != nil || len(got) != conflicts {
		t.Fatalf("conflicts = %d, want %d, err=%v", len(got), conflicts, err)
	}
	return got
}

func TestTaskGraphPullReplaysChildrenInOrder(t *testing.T) {
	project := graphDelivery(t, TypeProject, "project", "1", domain.Project{ID: "project", Name: "Shared", ProjectType: "folder"})
	task := graphDelivery(t, TypeTask, "peer:task", "1", domain.Task{ID: "task", ProjectID: "project"})
	children := []domain.SyncObject{
		graphDelivery(t, TypeTaskAgent, "peer:task:main", "1", domain.TaskAgent{TaskID: "task", AgentID: "main"}),
		graphDelivery(t, TypeTaskMemory, "peer:task", "1", domain.TaskMemory{TaskID: "task", Status: "old"}),
		graphDelivery(t, TypeRound, "peer:r", "1", domain.TaskRound{ID: "r", TaskID: "task"}),
		graphDelivery(t, TypeTurn, "peer:t", "1", domain.Turn{ID: "t", TaskID: "task"}),
		graphDelivery(t, TypeConversation, "peer:c", "1", domain.ConversationItem{ID: "c", TaskID: "task"}),
		graphDelivery(t, TypeHardware, "peer:task:h", "1", domain.HardwareGroup{ID: "h", TaskID: "task"}),
	}
	// v2 can run immediately after the task arrives. It must stay behind
	// the waiting v1 or the replay will overwrite it with the older status.
	newer := graphDelivery(t, TypeTaskMemory, "peer:task", "2", domain.TaskMemory{TaskID: "task", Status: "new"})
	for _, name := range []string{"same page", "across pages"} {
		t.Run(name, func(t *testing.T) {
			ctx, db := t.Context(), businessStore(t)
			remote := &pagedRemote{responses: map[string]PullResponse{}}
			engine := Engine{Store: db, Remote: remote, Scope: "default", DeviceID: "local"}
			RegisterBusinessHandlersForDevice(&engine, db, engine.DeviceID)
			if name == "same page" {
				objects := append([]domain.SyncObject{project}, children...)
				remote.responses[""] = PullResponse{Cursor: "end", Objects: append(objects, task, newer)}
			} else {
				remote.responses[""] = PullResponse{Cursor: "more", HasMore: true, Objects: children}
				remote.responses["more"] = PullResponse{Cursor: "end", Objects: []domain.SyncObject{project, task, newer}}
			}
			if err := engine.Pull(ctx); err != nil {
				t.Fatal(err)
			}
			checkGraphPull(t, db, "end", 0)
			mirrors, err := db.RemoteTaskMirrors(ctx, "project")
			if err != nil || len(mirrors) != 1 || mirrors[0].SourceTaskID != "task" {
				t.Fatalf("task mirrors = %d, err=%v", len(mirrors), err)
			}
			m, err := db.RemoteTaskMirror(ctx, mirrors[0].Task.ID)
			if err != nil || len(m.Agents) != 1 || len(m.Rounds) != 1 || len(m.Turns) != 1 ||
				len(m.Conversation) != 1 || len(m.Hardware) != 1 || m.Memory.Status != "new" {
				t.Fatalf("incomplete or stale mirror: %+v, err=%v", m, err)
			}
			for _, child := range children {
				if applied, err := db.SyncWasApplied(ctx, child.EventID); err != nil || !applied {
					t.Fatalf("%s applied=%t, err=%v", child.EventID, applied, err)
				}
			}
		})
	}
}

func TestTaskGraphPullMissingOrDeletedParent(t *testing.T) {
	child := graphDelivery(t, TypeTaskMemory, "peer:task", "1", domain.TaskMemory{TaskID: "task"})
	for _, tc := range []struct {
		name, parent, id string
		deleted          bool
	}{
		{"missing project", TypeProject, "project", false},
		{"missing task", TypeTask, "peer:task", false},
		{"deleted project", TypeProject, "project", true},
		{"deleted task", TypeTask, "peer:task", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, db := t.Context(), businessStore(t)
			if tc.parent == TypeTask {
				if err := db.CreateProject(ctx, domain.Project{ID: "project", Name: "Shared"}); err != nil {
					t.Fatal(err)
				}
			}
			remote := &pagedRemote{responses: map[string]PullResponse{
				"":     {Cursor: "more", HasMore: true, Objects: []domain.SyncObject{child}},
				"more": {Cursor: "end"},
			}}
			engine := Engine{Store: db, Remote: remote, Scope: "default", DeviceID: "local"}
			RegisterBusinessHandlersForDevice(&engine, db, engine.DeviceID)
			if tc.deleted {
				if err := engine.Apply(ctx, domain.SyncObject{Type: tc.parent, ID: tc.id, Operation: "delete", IdempotencyKey: "delete"}); err != nil {
					t.Fatal(err)
				}
			}
			// Interrupt before the last page to distinguish waiting from
			// immediate quarantine and a tombstone skip from either path.
			interrupted := errors.New("interrupted pull")
			remote.errors = map[string]error{"more": interrupted}
			if err := engine.Pull(ctx); !errors.Is(err, interrupted) {
				t.Fatal(err)
			}
			cursor := ""
			if tc.deleted {
				cursor = "more"
			}
			checkGraphPull(t, db, cursor, 0)
			if applied, err := db.SyncWasApplied(ctx, child.EventID); err != nil || applied != tc.deleted {
				t.Fatalf("premature or missing delivery: applied=%t err=%v", applied, err)
			}
			delete(remote.errors, "more")
			if err := engine.Pull(ctx); err != nil {
				t.Fatal(err)
			}
			if tc.deleted {
				checkGraphPull(t, db, "end", 0)
			} else {
				conflicts := checkGraphPull(t, db, "end", 1)
				if conflicts[0].ObjectType != child.Type || conflicts[0].ObjectID != child.ID {
					t.Fatalf("wrong quarantine: %+v", conflicts[0])
				}
			}
			if applied, err := db.SyncWasApplied(ctx, child.EventID); err != nil || !applied {
				t.Fatalf("final delivery applied=%t err=%v", applied, err)
			}
			if objects, err := db.RemoteTaskObjects(ctx, "peer", "task"); err != nil || len(objects) != 0 {
				t.Fatalf("orphaned objects=%d err=%v", len(objects), err)
			}
		})
	}
}

func TestTaskGraphPullLookupFailureIsNotAConflict(t *testing.T) {
	for _, table := range []string{"projects", "sync_tombstones"} {
		t.Run(table, func(t *testing.T) {
			ctx, db := t.Context(), businessStore(t)
			// Break just the graph lookup. Keep the delivery store healthy
			// so accidental quarantine would succeed and be observable.
			graphDB := businessStore(t)
			raw, err := sql.Open("sqlite", filepath.Join(graphDB.DataDir(), "aha2.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			if _, err := raw.Exec("ALTER TABLE " + table + " RENAME TO unavailable"); err != nil {
				t.Fatal(err)
			}
			child := graphDelivery(t, TypeTaskMemory, "peer:task", "1", domain.TaskMemory{TaskID: "task"})
			remote := &fakeRemote{pull: PullResponse{Cursor: "end", Objects: []domain.SyncObject{child}}}
			engine := Engine{Store: db, Remote: remote, Scope: "default"}
			engine.Register(child.Type, func(ctx context.Context, obj domain.SyncObject) error {
				return applyTaskGraphObject(ctx, graphDB, obj)
			})
			var waiting *dependencyError
			if err := engine.Pull(ctx); !errors.Is(err, store.ErrDatabaseUnavailable) || errors.As(err, &waiting) {
				t.Fatalf("expected database error, got %v", err)
			}
			checkGraphPull(t, db, "", 0)
			if applied, err := db.SyncWasApplied(ctx, child.EventID); err != nil || applied {
				t.Fatalf("delivery applied=%t err=%v", applied, err)
			}
		})
	}
}
