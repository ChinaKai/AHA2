package store

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// task-1098: schema v192 removes backend_stream placeholders mirrored before
// the upgrade once, keeps durable mirror rows, and a rerun is a no-op.
func TestRemoteStreamPlaceholderMigrationV192(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	database, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO sync_remote_task_objects(owner_device_id,object_type,object_id,task_id,project_id,payload_json,created_at,updated_at) VALUES
			('old-device','conversation','old-device:durable','task','project','{"id":"durable","kind":"agent_message_update","category":"update"}','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
			('old-device','conversation','old-device:ghost','task','project','{"id":"ghost","kind":"agent_message_update","category":"update","route_kind":"backend_stream"}','2026-01-01T00:00:01Z','2026-01-01T00:00:01Z'),
			('old-device','task','old-device:task','task','project','{"route_kind":"backend_stream"}','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z');
		DELETE FROM schema_migrations WHERE version=192;`); err != nil {
		t.Fatal(err)
	}
	database.Close()
	ids := func(database *Store) []string {
		t.Helper()
		rows, err := database.db.QueryContext(ctx, `SELECT object_id FROM sync_remote_task_objects WHERE owner_device_id='old-device' ORDER BY object_id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			out = append(out, id)
		}
		return out
	}
	for round := 1; round <= 2; round++ {
		database, err = Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		got := ids(database)
		if fmt.Sprint(got) != "[old-device:durable old-device:task]" {
			t.Fatalf("round %d mirror rows=%q", round, got)
		}
		var count int
		if err := database.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version=192`).Scan(&count); err != nil || count != 1 {
			t.Fatalf("round %d v192 rows=%d err=%v", round, count, err)
		}
		database.Close()
	}
}

// task-1098 R3: applying a mirrored conversation row must not scan the Task's
// whole mirror history. 100 writes onto a Task with 20,000 mirrored rows stay
// in the same range as 100 writes onto an empty Task.
func TestRemoteConversationWritesDoNotScanMirrorHistory(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.db.ExecContext(ctx, `
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<20000)
		INSERT INTO sync_remote_task_objects(owner_device_id,object_type,object_id,task_id,project_id,payload_json,created_at,updated_at)
		SELECT 'perf-device','conversation','perf-device:history-'||i,'big-task','project',
			json_object('id','history-'||i,'kind','agent_message','category','chat','summary','durable reply '||i),
			'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM n`); err != nil {
		t.Fatal(err)
	}
	write := func(taskID string) time.Duration {
		t.Helper()
		started := time.Now()
		for i := 0; i < 100; i++ {
			payload, _ := json.Marshal(map[string]any{"id": fmt.Sprintf("%s-new-%d", taskID, i), "kind": "agent_message", "category": "chat", "summary": "new"})
			if err := database.UpsertRemoteTaskObject(ctx, RemoteTaskObject{
				OwnerDeviceID: "perf-device", ObjectType: "conversation", ObjectID: fmt.Sprintf("perf-device:%s-new-%d", taskID, i),
				TaskID: taskID, ProjectID: "project", Payload: payload,
			}); err != nil {
				t.Fatal(err)
			}
		}
		return time.Since(started)
	}
	write("warm-task")
	empty := write("empty-task")
	big := write("big-task")
	t.Logf("100 writes: empty Task %v, Task with 20000 mirrored rows %v", empty, big)
	if big > 10*empty+250*time.Millisecond {
		t.Fatalf("100 writes took %v on a 20000-row mirror vs %v on an empty one; writes scan the history", big, empty)
	}
}
