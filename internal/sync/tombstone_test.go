package sync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestSharedTombstonesExportDeletesAndBlockOldUpserts(t *testing.T) {
	t.Parallel()
	ctx, database, now := context.Background(), businessStore(t), time.Now().UTC()
	types := []string{TypeProject, TypeProductLine, TypeProvider, TypeModel, TypeEnvGroup, TypeCodexAccount, TypePromptOverride}
	for index, objectType := range types {
		id := "deleted-" + objectType
		key := "delete-key-" + objectType
		if _, err := database.ApplySyncTombstone(ctx, objectType, id, key, "1", now.Add(time.Duration(index)*time.Millisecond)); err != nil {
			t.Fatalf("apply tombstone %s: %v", objectType, err)
		}
		old := domain.SyncObject{Type: objectType, ID: id, Operation: "upsert", Payload: json.RawMessage(`{"old":true}`), SourceVersion: "1", IdempotencyKey: "old-" + objectType}
		if err := applyBusinessObject(ctx, database, old); err != nil {
			t.Fatalf("old upsert %s was not safely ignored: %v", objectType, err)
		}
	}
	objects, err := ExportBusinessObjects(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	deletes := map[string]domain.SyncObject{}
	for _, object := range objects {
		if object.Operation == "delete" {
			deletes[object.Type] = object
		}
	}
	if len(deletes) != len(types) {
		t.Fatalf("exported deletes=%#v", deletes)
	}
	for _, objectType := range types {
		object := deletes[objectType]
		if object.ID != "deleted-"+objectType || object.RemoteVersion != "1" || object.IdempotencyKey != "delete-key-"+objectType || len(object.Payload) != 0 {
			t.Fatalf("delete object %s=%#v", objectType, object)
		}
	}
}

func TestCreateSkillClearsSupersededTombstone(t *testing.T) {
	ctx, database, now := context.Background(), businessStore(t), time.Now().UTC()
	if err := database.CreateSkill(ctx, domain.Skill{ID: "skill-rebuilt", Scope: "global", Name: "demo", Description: "demo", Instructions: "old body", Version: 1, Status: "active", Enabled: true, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := database.DeleteSkill(ctx, "skill-rebuilt"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.SyncTombstone(ctx, TypeSkill, "skill-rebuilt"); err != nil {
		t.Fatalf("delete did not write a tombstone: %v", err)
	}
	if err := database.CreateSkill(ctx, domain.Skill{ID: "skill-rebuilt", Scope: "global", Name: "demo", Description: "demo", Instructions: "rebuilt body", Version: 1, Status: "active", Enabled: true, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.SyncTombstone(ctx, TypeSkill, "skill-rebuilt"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("superseded tombstone survived the rebuild: %v", err)
	}
	rebuilt, err := database.Skill(ctx, "skill-rebuilt")
	if err != nil {
		t.Fatal(err)
	}
	if rebuilt.Version != 2 || rebuilt.Instructions != "rebuilt body" {
		t.Fatalf("rebuilt skill=%#v", rebuilt)
	}
	for _, operation := range []string{"upsert", "delete"} {
		if err := applyBusinessObject(ctx, database, domain.SyncObject{Type: TypeSkill, ID: rebuilt.ID, Operation: operation, SourceVersion: "99", Payload: json.RawMessage(`{"resurrect":"legacy"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := database.Skill(ctx, rebuilt.ID); err != nil || got.Instructions != rebuilt.Instructions || got.Version != 2 {
		t.Fatalf("legacy replay changed rebuilt skill: %v", err)
	}
}

func TestCreateSkillRefusesUnknownVersionTombstone(t *testing.T) {
	t.Parallel()
	ctx, database, now := context.Background(), businessStore(t), time.Now().UTC()
	if _, err := database.ApplySyncTombstone(ctx, TypeSkill, "skill-unknown", "delete:skill-unknown", "", now); err != nil {
		t.Fatal(err)
	}
	err := database.CreateSkill(ctx, domain.Skill{ID: "skill-unknown", Scope: "global", Name: "demo", Description: "demo", Instructions: "body", Version: 1, Status: "active", Enabled: true, CreatedAt: now, UpdatedAt: now})
	if err == nil {
		t.Fatal("rebuild over an unknown-version tombstone was accepted")
	}
	if !strings.Contains(err.Error(), "not numeric") {
		t.Fatalf("error=%v", err)
	}
	if _, err := database.SyncTombstone(ctx, TypeSkill, "skill-unknown"); err != nil {
		t.Fatalf("unknown-version tombstone was removed: %v", err)
	}
	if _, err := database.Skill(ctx, "skill-unknown"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("skill row was created despite the refused rebuild: %v", err)
	}
}
