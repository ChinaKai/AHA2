package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestDeleteTaskRemovesOnlyTaskEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	task := createStoreTestTask(t, s)
	for _, kind := range []string{"task", "project"} {
		if _, err := s.AppendEvent(ctx, domain.Event{ID: domain.NewID("evt"), AggregateType: kind, AggregateID: task.ID, Type: "reply", Data: map[string]any{"text": "sample"}, OccurredAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteTaskWithSyncTombstone(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvent(ctx, domain.Event{ID: "late", AggregateType: "task", AggregateID: task.ID, Type: "reply"}); err == nil {
		t.Fatal("late task event accepted")
	}
	for kind, want := range map[string]int{"task": 0, "project": 1} {
		events, err := s.EventsAfter(ctx, kind, task.ID, 0, 10)
		if err != nil || len(events) != want {
			t.Errorf("after delete: %s events=%d, want %d, err=%v", kind, len(events), want, err)
		}
	}
}

func TestTaskEventMigrationOnlyAuditedMissingTasks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openDataRetentionTestStore(t)
	live := createStoreTestTask(t, s)
	conn := rawConn(t, s)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DROP TRIGGER task_event_parent; DROP TRIGGER task_delete_events; DELETE FROM schema_migrations WHERE version=213`)
	ids := []string{"deleted", "unknown", "wrong-type", "wrong-action", "remote_only", "ambiguous", live.ID}
	for _, id := range ids {
		if id != "unknown" {
			action, kind := "task.delete", "task"
			if id == "wrong-type" {
				kind = "project"
			}
			if id == "wrong-action" {
				action = "task.remote_mirror.retire"
			}
			if err := s.AppendAudit(ctx, "owner", action, kind, id, nil, timeString(time.Now())); err != nil {
				t.Fatal(err)
			}
		}
		exec(`INSERT INTO events(id,aggregate_type,aggregate_id,type,data_json,occurred_at) VALUES(?,'task',?,'agent_reply','{}','')`, id, id)
		exec(`INSERT INTO messages(id,task_id,role,sender,content,created_at) VALUES(?,?,'assistant','main','sample','')`, id, id)
		exec(`INSERT INTO conversation_items(id,task_id,category,kind,summary,created_at) VALUES(?,?,'chat','reply','sample','')`, id, id)
	}
	exec(`INSERT INTO events(id,aggregate_type,aggregate_id,type,data_json,occurred_at) VALUES('same','project','deleted','other','{}','')`)
	exec(`INSERT INTO turns(id,task_id,agent_id,sequence,input_message_id,status,runtime_config_snapshot_id,queued_at)
 VALUES('cross',?,'main',1,'ambiguous','succeeded',?,'')`, live.ID, live.RuntimeConfigSnapshotID)
	exec(`INSERT INTO turns(id,task_id,agent_id,sequence,input_message_id,status,runtime_config_snapshot_id,queued_at)
 VALUES('old','deleted','main',1,'deleted','succeeded',?,'')`, live.RuntimeConfigSnapshotID)
	exec(`CREATE TRIGGER reject_fix BEFORE DELETE ON messages BEGIN SELECT RAISE(ABORT,'injected'); END`)
	count := func(want int, query string, args ...any) {
		t.Helper()
		var got int
		if err := s.db.QueryRowContext(ctx, query, args...).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: got %d want %d err=%v", query, got, want, err)
		}
	}
	if err := s.migrateTaskEvents(ctx); err == nil {
		t.Fatal("expected failure")
	}
	count(0, "SELECT count(*) FROM schema_migrations WHERE version=213")
	count(0, "SELECT count(*) FROM sqlite_master WHERE name='task_event_parent'")
	count(len(ids)+1, "SELECT count(*) FROM events")
	count(len(ids), "SELECT count(*) FROM conversation_items")
	count(2, "SELECT count(*) FROM turns")
	exec("DROP TRIGGER reject_fix")
	for range 2 {
		if err := s.migrateTaskEvents(ctx); err != nil {
			t.Fatal(err)
		}
		count(1, "SELECT count(*) FROM schema_migrations WHERE version=213")
		count(len(ids)-1, "SELECT count(*) FROM audit_events WHERE owner_id='owner'")
		count(1, "SELECT count(*) FROM events WHERE id='same'")
		count(1, "SELECT count(*) FROM turns WHERE id='cross'")
		count(0, "SELECT count(*) FROM turns WHERE id='old'")
		for _, table := range []string{"events", "messages", "conversation_items"} {
			for _, id := range ids {
				want := 1
				if id == "deleted" {
					want = 0
				}
				count(want, "SELECT count(*) FROM "+table+" WHERE id=?", id)
			}
		}
	}
	// A later audit must not cause another historical sweep on startup.
	if err := s.AppendAudit(ctx, "owner", "task.delete", "task", "unknown", nil, timeString(time.Now())); err != nil {
		t.Fatal(err)
	}
	if err := s.migrateTaskEvents(ctx); err != nil {
		t.Fatal(err)
	}
	count(1, "SELECT count(*) FROM messages WHERE id='unknown'")
}

func TestTaskDeleteForJobCleanup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openDataRetentionTestStore(t)
	first := createStoreTestTask(t, s)
	other := createStoreTestTask(t, s)
	setStoreTestTaskStatus(t, s, first.ID, domain.TaskCompleted)
	second := first
	second.ID, second.Status = domain.NewID("task"), domain.TaskCompleted
	if err := s.CreateTask(ctx, second); err != nil {
		t.Fatal(err)
	}
	if err := s.ClaimLocalWorkspaces(ctx, "owner-device"); err != nil {
		t.Fatal(err)
	}
	scope := TaskDeleteScope{ProjectID: first.ProjectID}
	items, err := s.PreviewTaskDeletion(ctx, scope)
	if err != nil || len(items) != 2 {
		t.Fatalf("preview: %v %v", items, err)
	}
	targets := []TaskDeleteTarget{items[0].TaskDeleteTarget, items[1].TaskDeleteTarget}
	for _, task := range []domain.Task{first, second, other} {
		seedConversationItem(t, s, task.ID, "chat", "reply", time.Now())
		if err := s.AddMessage(ctx, domain.Message{ID: domain.NewID("message"), TaskID: task.ID, Content: "sample"}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AppendEvent(ctx, domain.Event{ID: domain.NewID("evt"), AggregateType: "task", AggregateID: task.ID, Type: "reply"}); err != nil {
			t.Fatal(err)
		}
	}
	attach := func(id, body string) domain.Attachment {
		t.Helper()
		item, err := s.CreateAttachment(ctx, id, "test.txt", "text/plain", []byte(body), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	private := attach(first.ID, "private")
	attach(second.ID, "shared")
	shared := attach(other.ID, "shared")
	startTaskDeleteTestJob(t, s, "job", first.ProjectID, len(targets))
	released := map[string]bool{}
	s.SetTaskResourceReleaser(func(_ context.Context, id string, _ []domain.BrowserTaskGrant) {
		if _, err := s.Task(ctx, id); !errors.Is(err, sql.ErrNoRows) {
			t.Error("released before commit")
		}
		released[id] = true
	})
	remove := func(index int) error {
		_, err := s.DeleteTaskForJob(ctx, "owner", "job", scope, targets[index])
		return err
	}
	check := func(gone ...string) {
		t.Helper()
		for _, id := range []string{first.ID, second.ID, other.ID} {
			deleted := slices.Contains(gone, id)
			if released[id] != deleted {
				t.Fatalf("release %s: %t", id, released[id])
			}
			for _, where := range []string{"tasks WHERE id=?", "messages WHERE task_id=?", "conversation_items WHERE task_id=?", "events WHERE aggregate_type='task' AND aggregate_id=?", "attachments WHERE task_id=?"} {
				var n int
				if err := s.db.QueryRow("SELECT count(*) FROM "+where, id).Scan(&n); err != nil || (n == 0) != deleted {
					t.Fatalf("%s id=%s n=%d err=%v", where, id, n, err)
				}
			}
			_, err := s.SyncTombstone(ctx, "task", "owner-device:"+id)
			if deleted && err != nil || !deleted && !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("tombstone %s: %v", id, err)
			}
		}
		audits, err := s.BrowserAuditEvents(ctx, "task.delete", 10)
		if err != nil || len(audits) != len(gone) {
			t.Fatalf("audit count=%d err=%v", len(audits), err)
		}
		job, err := s.LatestTaskDeleteJob(ctx, "owner")
		if err != nil || job.Deleted != len(gone) {
			t.Fatalf("job progress=%d err=%v", job.Deleted, err)
		}
	}
	if err := remove(0); err != nil {
		t.Fatal(err)
	}
	// A later failure must neither undo the first Task nor leave half of its own.
	if _, err := s.db.Exec(`CREATE TRIGGER fail_audit BEFORE INSERT ON audit_events
 WHEN NEW.action='task.delete' BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if err := remove(1); err == nil || !strings.Contains(err.Error(), "injected") {
		t.Fatalf("audit failure: %v", err)
	}
	check(targets[0].ID)
	if _, err := s.db.Exec("DROP TRIGGER fail_audit"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER skip_second BEFORE DELETE ON tasks BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if err := remove(1); !errors.Is(err, ErrTaskDeleteConflict) {
		t.Fatalf("silently skipped a row: %v", err)
	}
	check(targets[0].ID)
	if _, err := s.db.Exec("DROP TRIGGER skip_second"); err != nil {
		t.Fatal(err)
	}
	if err := remove(1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.KnowledgeRootForProject(ctx, first.ProjectID); err != nil {
		t.Fatalf("lost project knowledge root: %v", err)
	}
	if _, err := s.AttachmentContent(private); !os.IsNotExist(err) {
		t.Fatalf("private blob: %v", err)
	}
	if body, err := s.AttachmentContent(shared); err != nil || string(body) != "shared" {
		t.Fatalf("shared blob: %v", err)
	}
	check(first.ID, second.ID)
}

func TestTaskBatchDeleteRechecksScopeAndProtection(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openDataRetentionTestStore(t)
	task := createStoreTestTask(t, s)
	setStoreTestTaskStatus(t, s, task.ID, domain.TaskCompleted)
	running := task
	running.ID = domain.NewID("task")
	if err := s.CreateTask(ctx, running); err != nil {
		t.Fatal(err)
	}
	scope := TaskDeleteScope{ProjectID: task.ProjectID}
	items, err := s.PreviewTaskDeletion(ctx, scope)
	if err != nil || len(items) != 2 {
		t.Fatal(err)
	}
	active, done := items[0], items[1]
	if active.ID != running.ID {
		active, done = done, active
	}
	if active.Eligible || !done.Eligible {
		t.Fatal("unexpected eligibility")
	}
	startTaskDeleteTestJob(t, s, "job", task.ProjectID, 1)
	reject := func(scope TaskDeleteScope, want error, targets ...TaskDeleteTarget) {
		t.Helper()
		if _, err := s.CheckTaskDeleteSelection(ctx, "owner", scope, targets); !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
		if len(targets) == 1 && errors.Is(want, ErrTaskDeleteConflict) {
			if _, err := s.DeleteTaskForJob(ctx, "owner", "job", scope, targets[0]); !errors.Is(err, want) {
				t.Fatalf("per task: got %v, want %v", err, want)
			}
		}
		if _, err := s.Task(ctx, task.ID); err != nil {
			t.Fatal("partially deleted")
		}
	}
	target := done.TaskDeleteTarget
	reject(scope, ErrTaskDeleteSelection)
	reject(scope, ErrTaskDeleteSelection, TaskDeleteTarget{})
	reject(scope, ErrTaskDeleteSelection, target, target)
	reject(scope, ErrTaskDeleteSelection, make([]TaskDeleteTarget, MaxTaskDeleteBatch+1)...)
	reject(scope, ErrTaskDeleteConflict, target, active.TaskDeleteTarget)
	stale := target
	stale.UpdatedAt = "older"
	reject(scope, ErrTaskDeleteConflict, stale)
	for _, filter := range []TaskDeleteScope{
		{ProjectID: task.ProjectID, WorkspaceID: "another"},
		{ProjectID: task.ProjectID, Search: "no such title"},
		{ProjectID: task.ProjectID, Statuses: []string{"draft"}},
		{ProjectID: task.ProjectID, Devices: []string{"remote:other"}},
	} {
		reject(filter, ErrTaskDeleteConflict, target)
	}
	for _, mutation := range []struct{ update, undo string }{
		{"UPDATE workspaces SET read_only=1", "UPDATE workspaces SET read_only=0"},
		{"UPDATE projects SET project_type='system'", "UPDATE projects SET project_type='folder'"},
		{"UPDATE tasks SET status='preparing'", "UPDATE tasks SET status='completed'"},
	} {
		if _, err := s.db.Exec(mutation.update); err != nil {
			t.Fatal(err)
		}
		reject(scope, ErrTaskDeleteConflict, target)
		if _, err := s.db.Exec(mutation.undo); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateTaskPermissionRequest(ctx, domain.TaskPermissionRequest{
		ID: domain.NewID("permission"), TaskID: task.ID, Action: "shell", Status: "pending", CreatedAt: time.Now(), UpdatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	reject(scope, ErrTaskDeleteConflict, target)
	if _, err := s.db.Exec("DELETE FROM task_permission_requests WHERE task_id=?", task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO pet_approvals(id,task_id,kind,title,summary,payload_json,status,created_at)
		VALUES('approval',?,'delete_task','test','',json_object('task_id',?),'executing','')`, domain.PetTaskID, task.ID); err != nil {
		t.Fatal(err)
	}
	reject(scope, ErrTaskDeleteConflict, target)
	if _, err := s.db.Exec("DELETE FROM pet_approvals WHERE id='approval'"); err != nil {
		t.Fatal(err)
	}
	// A turn claimed after the preview must also block a stale completed row.
	msg := domain.Message{ID: domain.NewID("msg"), TaskID: task.ID}
	if err := s.AddMessage(ctx, msg); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTurn(ctx, domain.Turn{ID: domain.NewID("turn"), TaskID: task.ID, AgentID: "main", InputMessageID: msg.ID, RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, Status: domain.TurnRunning, Sequence: 1}); err != nil {
		t.Fatal(err)
	}
	reject(scope, ErrTaskDeleteConflict, target)
	if err := s.DeleteTaskWithSyncTombstone(ctx, task.ID); !errors.Is(err, ErrActiveTurn) {
		t.Fatalf("single delete with turn: %v", err)
	}
}

func TestTaskBatchDeleteProtectsChannelHost(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openDataRetentionTestStore(t)
	host := createStoreTestTask(t, s)
	other := createStoreTestTask(t, s)
	setStoreTestTaskStatus(t, s, host.ID, domain.TaskCompleted)
	scope := TaskDeleteScope{ProjectID: host.ProjectID}
	before, err := s.PreviewTaskDeletion(ctx, scope)
	if err != nil || len(before) != 1 || !before[0].Eligible {
		t.Fatalf("before: %v err=%v", before, err)
	}
	fixture := createChannelHistoryFixture(t, s, host.ID, other.ID)
	startTaskDeleteTestJob(t, s, "job", host.ProjectID, 1)
	if _, err := s.DeleteTaskForJob(ctx, "owner", "job", scope, before[0].TaskDeleteTarget); !errors.Is(err, ErrTaskDeleteConflict) {
		t.Fatalf("host task: %v", err)
	}
	if !s.IsManagedChannelTask(ctx, host.ID) {
		t.Fatal("lost host")
	}
	// Purging a separate, retired instance only deletes that instance's
	// host tasks. The live conversation, its host and events must survive.
	system := createStoreTestTask(t, s)
	instance := fixture.instance
	instance.ID, instance.Name = domain.NewID("channel"), "Retired"
	instance.HostProjectID, instance.HostWorkspaceID = system.ProjectID, system.WorkspaceID
	if err := s.CreateChannelInstance(ctx, instance, nil); err != nil {
		t.Fatal(err)
	}
	retired, _, err := s.RetireChannelInstance(ctx, instance.ID, instance.OwnerID, instance.Revision, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{host.ID, system.ID} {
		if _, err := s.AppendEvent(ctx, domain.Event{ID: domain.NewID("evt"), AggregateType: "task", AggregateID: id, Type: "reply"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.PurgeRetiredChannelInstance(ctx, retired.ID, retired.OwnerID, retired.Revision); err != nil {
		t.Fatal(err)
	}
	if !s.IsManagedChannelTask(ctx, host.ID) {
		t.Fatal("lost unrelated host after purge")
	}
	for id, want := range map[string]int{host.ID: 1, system.ID: 0} {
		if events, err := s.EventsAfter(ctx, "task", id, 0, 1); err != nil || len(events) != want {
			t.Fatalf("events after channel purge: %s %d err=%v", id, len(events), err)
		}
	}
}

func TestTaskBatchDeleteConcurrentWriters(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openDataRetentionTestStore(t)
	task := createStoreTestTask(t, s)
	setStoreTestTaskStatus(t, s, task.ID, domain.TaskCompleted)
	scope := TaskDeleteScope{ProjectID: task.ProjectID}
	items, err := s.PreviewTaskDeletion(ctx, scope)
	if err != nil || len(items) != 1 {
		t.Fatal(err)
	}
	// A second client can commit the very same preview only if the first
	// transaction rolled back. An event racing either write cannot survive.
	startTaskDeleteTestJob(t, s, "job", task.ProjectID, 1)
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := s.DeleteTaskForJob(ctx, "owner", "job", scope, items[0].TaskDeleteTarget)
			results <- err
		}()
	}
	close(start)
	_, _ = s.AppendEvent(ctx, domain.Event{ID: "racing", AggregateType: "task", AggregateID: task.ID, Type: "reply"})
	a, b := <-results, <-results
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, ErrTaskDeleteConflict) {
		t.Fatalf("concurrent delete outcomes %v, %v", a, b)
	}
	if events, err := s.EventsAfter(ctx, "task", task.ID, 0, 1); err != nil || len(events) > 0 {
		t.Fatalf("late event: %d err=%v", len(events), err)
	}
}

func startTaskDeleteTestJob(t *testing.T, s *Store, id, projectID string, total int) {
	t.Helper()
	now := time.Now().UTC()
	if err := s.CreateTaskDeleteJob(t.Context(), "owner", domain.TaskDeleteJob{ID: id, ProjectID: projectID, Total: total, StartedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
}
