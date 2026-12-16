package store

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func projectionSQL(t *testing.T, db *Store, sql string, args ...any) {
	t.Helper()
	if _, err := db.db.ExecContext(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func projectionCount(t *testing.T, db *Store, want int, query string, args ...any) {
	t.Helper()
	var got int
	if err := db.db.QueryRowContext(t.Context(), query, args...).Scan(&got); err != nil || got != want {
		t.Fatalf("%s: got %d want %d err=%v", query, got, want, err)
	}
}

func stageProjection(t *testing.T, db *Store, source domain.ChannelSourceEvent) {
	t.Helper()
	p := &ChannelProjection{Source: source, CoalesceKey: ChannelCoalesceKey(source.TaskID, source.RoundID, source.EventType)}
	if _, err := db.AppendEventWithChannel(t.Context(), domain.Event{ID: "event-" + source.ID, AggregateType: "task", AggregateID: source.TaskID, Type: source.EventType, OccurredAt: source.OccurredAt}, p); err != nil {
		t.Fatal(err)
	}
}

func TestChannelProjectionAudience(t *testing.T) {
	for _, mode := range []string{"offline", "new", "revoked", "replacement", "disabled-notification", "takeover", "other-address", "no-original"} {
		t.Run(mode, func(t *testing.T) {
			f := newMultiGroupFixture(t)
			ctx, db := f.ctx, f.database
			projectionSQL(t, db, `UPDATE channel_instances SET config_json='{"notify_task_status":1}'`)
			subscribe := func(c domain.ChannelConversation) {
				t.Helper()
				if err := db.EnsureOwnerGlobalSubscription(ctx, c.InstanceID, c.ID, f.now); err != nil {
					t.Fatal(err)
				}
			}
			if mode != "no-original" {
				subscribe(f.privateA)
			}
			taskID := f.taskOne.ID
			source := domain.ChannelSourceEvent{ID: "status", SourceKey: "status", TaskID: taskID, RoundID: "round", EventClass: "status", EventType: "waiting_user", OccurredAt: f.now,
				SemanticPayload: map[string]any{"task_id": taskID, "status": "waiting_user"}}
			stageProjection(t, db, source)
			projectionSQL(t, db, `UPDATE tasks SET title='later title' WHERE id=?`, taskID)
			want := 0
			switch mode {
			case "offline":
				projectionSQL(t, db, `UPDATE channel_instances SET status='error'`)
				want = 1
			case "new":
				subscribe(f.privateB)
				want = 1
			case "revoked":
				if err := db.ResetChannelExternalBinding(ctx, f.instanceA.ID, f.now); err != nil {
					t.Fatal(err)
				}
			case "replacement":
				projectionSQL(t, db, `UPDATE channel_subscriptions SET state='closed'`)
				subscribe(f.privateA)
			case "disabled-notification":
				projectionSQL(t, db, `UPDATE channel_instances SET config_json='{}'`)
			case "takeover":
				if _, err := f.bind(t, ChannelRouteBindInput{TaskID: taskID, ConversationID: f.privateA.ID}); err != nil {
					t.Fatal(err)
				}
			case "other-address":
				projectionSQL(t, db, `UPDATE channel_conversations SET external_chat_id='other'`)
			case "no-original":
				subscribe(f.privateA)
			}
			for range 2 {
				if err := db.ProjectPendingChannel(ctx, source.ID); err != nil {
					t.Fatal(err)
				}
			}
			projectionCount(t, db, 0, "SELECT count(*) FROM pending_channel_projections")
			projectionCount(t, db, 1, `SELECT count(*) FROM channel_source_events WHERE id='status' AND json_extract(semantic_payload_json,'$.task_title')=?`, f.taskOne.Title)
			projectionCount(t, db, want, `SELECT count(*) FROM channel_delivery_outbox d JOIN channel_source_events e ON e.sequence=d.source_event_sequence WHERE e.id='status'`)
			projectionSQL(t, db, `UPDATE channel_instances SET status='ready' WHERE status='error'`)
			for _, inst := range []domain.ChannelInstance{f.instanceA, f.instanceB} {
				got, err := db.ClaimChannelDeliveries(ctx, inst.ID, 10, f.now.Add(time.Hour), time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				for _, d := range got {
					if d.SemanticPayload["status"] == "waiting_user" {
						if d.ConversationID != f.privateA.ID || d.Target["receive_id"] != f.privateA.ExternalChatID {
							t.Fatal("wrong original target")
						}
						want--
					}
				}
			}
			if want != 0 {
				t.Fatalf("unmatched claims=%d", want)
			}
		})
	}
}

func TestChannelProjectionOrderAndRollback(t *testing.T) {
	f := newMultiGroupFixture(t)
	db, ctx := f.database, f.ctx
	taskID := f.taskOne.ID
	if err := db.EnsureConversationHostSubscription(ctx, f.instanceA.ID, f.privateA.ID, taskID, f.now); err != nil {
		t.Fatal(err)
	}
	update := func(id string) domain.ChannelSourceEvent {
		return domain.ChannelSourceEvent{ID: id, SourceKey: "conversation-stream:message", TaskID: taskID, RoundID: "round", EventClass: "update", EventType: "agent_message_update", OccurredAt: f.now,
			SemanticPayload: map[string]any{"text": id, "task_id": taskID}}
	}
	for _, id := range []string{"first", "second"} {
		stageProjection(t, db, update(id))
	}
	if err := db.ProjectPendingChannel(ctx, "second"); err == nil || !strings.Contains(err.Error(), "earlier channel projection") {
		t.Fatalf("out of order projection: %v", err)
	}
	projectionSQL(t, db, `CREATE TRIGGER deny_clear BEFORE DELETE ON pending_channel_projections BEGIN SELECT RAISE(ABORT,'blocked clear'); END`)
	if err := db.ProjectPendingChannel(ctx, "first"); err == nil || !strings.Contains(err.Error(), "blocked clear") {
		t.Fatalf("marker delete: %v", err)
	}
	projectionCount(t, db, 2, "SELECT count(*) FROM pending_channel_projections")
	projectionCount(t, db, 0, "SELECT count(*) FROM channel_source_events")
	projectionCount(t, db, 0, "SELECT count(*) FROM channel_delivery_outbox")
	projectionCount(t, db, 0, "SELECT max(source_cursor) FROM channel_subscriptions")
	projectionSQL(t, db, "DROP TRIGGER deny_clear")
	for _, id := range []string{"first", "second"} {
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				if err := db.ProjectPendingChannel(ctx, id); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
	}
	projectionCount(t, db, 2, `SELECT count(*) FROM channel_source_events WHERE (id='first' AND source_revision=1) OR (id='second' AND source_revision=2)`)
	projectionCount(t, db, 1, `SELECT count(*) FROM channel_delivery_outbox d JOIN channel_source_events e ON e.sequence=d.source_event_sequence
		JOIN channel_subscriptions s ON s.id=d.subscription_id WHERE s.source_cursor=e.sequence AND e.id='second' AND json_extract(d.semantic_payload_json,'$.text')='second'`)
	projectionCount(t, db, 1, "SELECT count(*) FROM channel_delivery_outbox")
	leased, err := db.ClaimChannelDeliveries(ctx, f.instanceA.ID, 10, f.now, time.Minute)
	if err != nil || len(leased) != 1 || leased[0].SemanticPayload["text"] != "second" {
		t.Fatalf("first claim=%v %v", leased, err)
	}
	stageProjection(t, db, update("third"))
	if err := db.ProjectPendingChannel(ctx, "third"); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := db.ClaimChannelDeliveries(ctx, f.instanceA.ID, 10, f.now.Add(time.Hour), time.Minute)
	if err != nil || len(reclaimed) != 1 || reclaimed[0].ID != leased[0].ID || reclaimed[0].Attempts != 2 || reclaimed[0].SemanticPayload["text"] != "second" {
		t.Fatalf("expired lease=%v %v", reclaimed, err)
	}
	projectionCount(t, db, 1, `SELECT count(*) FROM channel_delivery_outbox WHERE state='pending' AND stream_sequence=2 AND json_extract(semantic_payload_json,'$.text')='third'`)
}

func TestChannelProjectionMigration(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "upgrade.db")
	open := func() *Store {
		t.Helper()
		db, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := open()
	task := createStoreTestTask(t, db)
	projectionSQL(t, db, `DROP TABLE pending_channel_projections; DELETE FROM schema_migrations WHERE version=204;`)
	if _, err := db.AppendEvent(ctx, domain.Event{ID: "unmarked", AggregateType: "task", AggregateID: task.ID, Type: "agent_reply", OccurredAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for pass := range 2 {
		db = open()
		if migrationVersionCount(t, db, 204) != 1 {
			t.Fatal("missing projection migration")
		}
		projectionCount(t, db, 1, "SELECT count(*) FROM sqlite_schema WHERE type='index' AND name='idx_pending_channel_task'")
		projectionCount(t, db, pass, "SELECT count(*) FROM pending_channel_projections")
		projectionCount(t, db, 1, "SELECT count(*) FROM events WHERE id='unmarked'")
		projectionCount(t, db, 0, "SELECT count(*) FROM channel_source_events")
		if pass == 0 {
			stageProjection(t, db, domain.ChannelSourceEvent{ID: "saved", SourceKey: "saved", TaskID: task.ID, EventClass: "error", EventType: "agent_error", OccurredAt: time.Now(), SemanticPayload: map[string]any{"error": "fixture"}})
		} else {
			if err := db.ProjectPendingChannel(ctx, "saved"); err != nil {
				t.Fatal(err)
			}
			projectionCount(t, db, 1, "SELECT count(*) FROM channel_source_events WHERE id='saved'")
			projectionCount(t, db, 0, "SELECT count(*) FROM pending_channel_projections")
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestChannelProjectionTerminalRelease(t *testing.T) {
	for _, mode := range []string{"terminal", "unbound", "rebound"} {
		t.Run(mode, func(t *testing.T) {
			f := newMultiGroupFixture(t)
			ctx, db := f.ctx, f.database
			projectionSQL(t, db, `UPDATE channel_instances SET config_json='{"notify_task_status":1}'`)
			if err := db.EnsureOwnerGlobalSubscription(ctx, f.instanceA.ID, f.privateA.ID, f.now); err != nil {
				t.Fatal(err)
			}
			bound, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.privateA.ID})
			if err != nil {
				t.Fatal(err)
			}
			source := domain.ChannelSourceEvent{ID: "done", SourceKey: "done", TaskID: f.taskOne.ID, EventClass: "status", EventType: "terminal", OccurredAt: f.now,
				SemanticPayload: map[string]any{"task_id": f.taskOne.ID, "status": "task_completed"}}
			complete := func() error {
				return db.CompleteTaskWithChannel(ctx, source.TaskID, domain.TaskActive, timeString(f.now), nil, TaskStatusSourceDefault, &ChannelProjection{Source: source})
			}
			projectionSQL(t, db, `CREATE TRIGGER no_intent BEFORE INSERT ON pending_channel_projections BEGIN SELECT RAISE(ABORT,'intent refused'); END`)
			if err := complete(); err == nil || !strings.Contains(err.Error(), "intent refused") {
				t.Fatalf("unexpected result %v", err)
			}
			projectionCount(t, db, 1, `SELECT count(*) FROM tasks WHERE id=? AND status='active'`, f.taskOne.ID)
			projectionSQL(t, db, "DROP TRIGGER no_intent")
			if err := complete(); err != nil {
				t.Fatal(err)
			}
			if mode == "unbound" {
				err = db.ExitOwnerChannelTaskRoute(ctx, bound.Route.ID, source.TaskID, f.now)
			} else {
				err = db.ExitTerminalChannelTaskRoute(ctx, bound.Route.ID, source.TaskID, f.now)
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode == "rebound" {
				if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskTwo.ID, ConversationID: f.privateA.ID}); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.ProjectPendingChannel(ctx, source.ID); err != nil {
				t.Fatal(err)
			}
			want := 0
			if mode == "terminal" {
				want = 1
			}
			projectionCount(t, db, want, `SELECT count(*) FROM channel_delivery_outbox d JOIN channel_source_events e ON e.sequence=d.source_event_sequence WHERE e.id='done'`)
			projectionCount(t, db, want, `SELECT count(*) FROM channel_delivery_outbox d JOIN channel_source_events e ON e.sequence=d.source_event_sequence
				JOIN channel_subscriptions s ON d.subscription_id=s.id WHERE e.id='done' AND s.route_id=?`, bound.Route.ID)
		})
	}
}

func TestChannelProjectionGroupScope(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "group.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	inst, conv := createDeliveryTestInstance(t, db)
	now := time.Now().UTC()
	if err := db.EnsureConversationHostSubscription(ctx, inst.ID, conv.ID, conv.HostTaskID, now); err != nil {
		t.Fatal(err)
	}
	addReceipt := func(id string) {
		t.Helper()
		_, _, err := db.ReceiveChannelInbox(ctx, domain.ChannelInboxReceipt{
			ID: id, InstanceID: inst.ID, ExternalEventID: id, EventType: "message", PayloadDigest: id, ConversationID: conv.ID,
			State: "processed", Outcome: "delivered_to_task", OccurredAt: now, ReceivedAt: now, ProcessedAt: now,
			NormalizedPayload: map[string]any{"external_message_id": "message-" + id, "thread_id": id, "mentioned_bot": true},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.AddConversationItem(ctx, domain.ConversationItem{ID: "item-" + id, TaskID: conv.HostTaskID, RoundID: "group-round", AgentID: "owner", Category: "chat", Kind: "user_message", CreatedAt: now,
			Payload: map[string]any{"channel_receipt_id": id, "channel_context": map[string]any{"inbound_receipt_id": id, "endpoint": domain.ChannelEndpointGroupDigitalHuman, "conversation_id": conv.ID, "thread_id": id}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	stage := func(id string) {
		stageProjection(t, db, domain.ChannelSourceEvent{ID: id, SourceKey: id, TaskID: conv.HostTaskID, RoundID: "group-round", TurnID: "main-turn", EventType: "agent_reply", EventClass: "message", OccurredAt: now,
			SemanticPayload: map[string]any{"task_id": conv.HostTaskID, "text": id}})
	}
	stage("no-receipt")
	addReceipt("topic-one")
	stage("original")
	addReceipt("topic-two")
	stage("current")
	for _, id := range []string{"no-receipt", "original", "current"} {
		if err := db.ProjectPendingChannel(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	projectionCount(t, db, 1, "SELECT count(*) FROM channel_delivery_outbox")
	claimed, err := db.ClaimChannelDeliveries(ctx, inst.ID, 10, now, time.Minute)
	if err != nil || len(claimed) != 1 || claimed[0].SemanticPayload["text"] != "current" || claimed[0].Target["thread_id"] != "topic-two" || claimed[0].Target["reply_message_id"] != "message-topic-two" {
		t.Fatalf("wrong group reply=%v err=%v", claimed, err)
	}
}

func TestChannelProjectionRetryBounded(t *testing.T) {
	f := newMultiGroupFixture(t)
	ctx, db := f.ctx, f.database
	for _, binding := range []struct {
		dm   domain.ChannelConversation
		task string
	}{
		{f.privateA, f.taskOne.ID}, {f.privateB, f.taskTwo.ID},
	} {
		if err := db.EnsureConversationHostSubscription(ctx, binding.dm.InstanceID, binding.dm.ID, binding.task, f.now); err != nil {
			t.Fatal(err)
		}
	}
	stage := func(task, id string) {
		stageProjection(t, db, domain.ChannelSourceEvent{
			ID: id, SourceKey: id, TaskID: task, EventClass: "update", EventType: "agent_progress", OccurredAt: f.now,
			SemanticPayload: map[string]any{"task_id": task, "text": id},
		})
	}
	// An older unrelated row must not be consumed, even on a successful pass.
	stage(f.taskTwo.ID, "peer")
	for i := 1; i <= 10; i++ {
		stage(f.taskOne.ID, fmt.Sprintf("p%d", i))
	}
	projectionSQL(t, db, `CREATE TRIGGER deny_first BEFORE INSERT ON channel_source_events
		WHEN NEW.id='p1' BEGIN SELECT RAISE(ABORT,'p1 still blocked'); END`)
	if err := db.RetryPendingChannel(ctx, "p10"); err == nil || !strings.Contains(err.Error(), "p1 still blocked") {
		t.Fatalf("blocked retry: %v", err)
	}
	projectionCount(t, db, 11, "SELECT count(*) FROM pending_channel_projections")
	projectionCount(t, db, 0, "SELECT count(*) FROM channel_delivery_outbox")
	projectionSQL(t, db, "DROP TRIGGER deny_first")
	if err := db.RetryPendingChannel(ctx, "p10"); err == nil || !strings.Contains(err.Error(), "step limit") {
		t.Fatalf("unbounded pass: %v", err)
	}
	projectionCount(t, db, 8, "SELECT count(*) FROM channel_delivery_outbox")
	projectionCount(t, db, 3, "SELECT count(*) FROM pending_channel_projections WHERE id IN ('p9','p10','peer')")

	// Two retries and a startup-style single projection race the same head.
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if err := db.RetryPendingChannel(ctx, "p10"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Go(func() {
		if err := db.ProjectPendingChannel(ctx, "p9"); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	projectionCount(t, db, 1, "SELECT count(*) FROM pending_channel_projections")
	projectionCount(t, db, 1, "SELECT count(*) FROM pending_channel_projections WHERE id='peer'")
	projectionCount(t, db, 10, "SELECT count(*) FROM channel_source_events")
	projectionCount(t, db, 10, `SELECT count(*) FROM channel_delivery_outbox d
		JOIN channel_source_events e ON e.sequence=d.source_event_sequence
		WHERE d.conversation_id=? AND e.id='p'||d.stream_sequence AND d.state='pending'`, f.privateA.ID)
}
