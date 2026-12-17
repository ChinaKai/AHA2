package store

import (
	"context"
	"path/filepath"
	"testing"
)

// A batch is classified by every row in it: one hosted message among plain or
// routed ones is enough, and a payload that cannot be read is an error.
func TestInboxBatchChannelInput(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	task, round, _ := liveInboxTestTurn(t, database)
	const (
		plain     = `{"source":"owner_web"}`
		routed    = `{"channel_context":{"conversation_id":"c","route":{"mode":"task_route"}}}`
		hosted    = `{"channel_context":{"conversation_id":"c","route":{"mode":"conversation_host"}}}`
		noMode    = `{"channel_context":{"conversation_id":"c"}}`
		malformed = `not-json`
	)
	for index, test := range []struct {
		name            string
		payloads        []string
		channel, hosted bool
		wantErr         bool
	}{
		{"plain", []string{plain}, false, false, false},
		{"routed", []string{routed}, true, false, false},
		{"plain then routed", []string{plain, routed}, true, false, false},
		{"hosted", []string{hosted}, true, true, false},
		{"plain then hosted", []string{plain, hosted}, true, true, false},
		{"hosted then routed", []string{hosted, routed}, true, true, false},
		{"context without a mode", []string{noMode}, true, true, false},
		{"malformed", []string{plain, malformed}, false, false, true},
		{"empty batch", nil, false, false, false},
	} {
		batchID := "batch-channel-input-" + string(rune('a'+index))
		for _, payload := range test.payloads {
			id := insertLiveInboxItem(t, database, task, round, "input")
			if _, err := database.db.ExecContext(ctx, `UPDATE agent_inbox SET batch_id=?,payload_json=? WHERE id=?`, batchID, payload, id); err != nil {
				t.Fatal(err)
			}
		}
		channel, isHosted, err := database.InboxBatchChannelInput(ctx, batchID)
		if channel != test.channel || isHosted != test.hosted || (err != nil) != test.wantErr {
			t.Fatalf("%s: channel=%v hosted=%v err=%v", test.name, channel, isHosted, err)
		}
	}
	if channel, isHosted, err := database.InboxBatchChannelInput(ctx, ""); channel || isHosted || err != nil {
		t.Fatalf("no batch: channel=%v hosted=%v err=%v", channel, isHosted, err)
	}
}

func TestTaskChannelHosted(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	task := createStoreTestTask(t, database)
	hosted := func(taskID, projectID string) bool {
		t.Helper()
		value, err := database.TaskChannelHosted(ctx, taskID, projectID)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	if hosted(task.ID, task.ProjectID) || hosted("", "") {
		t.Fatal("an ordinary Task was reported as channel-hosted")
	}
	if _, err := database.db.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ name, apply, undo string }{
		{"channel project type", `UPDATE projects SET project_type='channel' WHERE id='` + task.ProjectID + `'`,
			`UPDATE projects SET project_type='folder' WHERE id='` + task.ProjectID + `'`},
		{"instance host project", `INSERT INTO channel_instances(id,plugin_id,owner_id,runtime_device_id,name,status,revision,host_project_id,host_workspace_id,config_json,created_at,updated_at) VALUES('hosted-instance','plugin','owner','device','Fixture','ready',1,'` + task.ProjectID + `','','{}','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
			`DELETE FROM channel_instances WHERE id='hosted-instance'`},
		{"conversation host task", `INSERT INTO channel_conversations(id,instance_id,endpoint_id,scope_key_version,scope_key,host_task_id,status,created_at,updated_at) VALUES('hosted-conversation','instance','endpoint',1,'scope','` + task.ID + `','active','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
			`DELETE FROM channel_conversations WHERE id='hosted-conversation'`},
		{"conversation_host subscription", `INSERT INTO channel_subscriptions(id,instance_id,conversation_id,route_id,source_task_id,kind,filter_version,filter_json,source_cursor,state,created_at,updated_at) VALUES('hosted-subscription','instance','conversation',NULL,'` + task.ID + `','conversation_host',1,'{}',0,'closed','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
			`DELETE FROM channel_subscriptions WHERE id='hosted-subscription'`},
	} {
		if _, err := database.db.ExecContext(ctx, test.apply); err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if !hosted(task.ID, task.ProjectID) {
			t.Fatalf("%s was not reported as channel-hosted", test.name)
		}
		if _, err := database.db.ExecContext(ctx, test.undo); err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if hosted(task.ID, task.ProjectID) {
			t.Fatalf("%s fixture leaked into the next case", test.name)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := database.TaskChannelHosted(ctx, task.ID, task.ProjectID); err == nil {
		t.Fatal("a closed store did not return an error")
	}
}
