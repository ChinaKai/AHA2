package store

import (
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestPendingTurnReplyTransactions(t *testing.T) {
	db, task, turn, snapshot := sessionUsageTestFixture(t)
	ctx := t.Context()
	exec := func(query string) {
		t.Helper()
		if _, err := db.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	session := domain.BackendSession{ID: "session", TaskID: task.ID, AgentID: turn.AgentID,
		WorkspaceID: task.WorkspaceID, Backend: "stub", ModelID: snapshot.ModelID, Status: "active"}
	original := turn
	turn.BackendSessionID, turn.Status = session.ID, domain.TurnSucceeded
	turn.Result, turn.FinishedAt = "synthetic reply", time.Now().UTC()
	finish := func() error {
		return db.FinishTurnWithReply(ctx, turn, domain.TurnRunning, session, false, &TurnReplyIntent{})
	}
	exec(`CREATE TRIGGER deny_marker BEFORE INSERT ON pending_turn_replies
		BEGIN SELECT RAISE(ABORT,'marker blocked'); END`)
	if err := finish(); err == nil || !strings.Contains(err.Error(), "marker blocked") {
		t.Fatalf("missing intent error: %v", err)
	}
	if current, err := db.Turn(ctx, turn.ID); err != nil || !reflect.DeepEqual(original, current) {
		t.Fatalf("failed intent committed the terminal transition: %v", err)
	}
	var sessions int
	if err := db.db.QueryRow("SELECT count(*) FROM backend_sessions WHERE id=?", session.ID).Scan(&sessions); err != nil || sessions != 0 {
		t.Fatalf("session committed without intent: %d %v", sessions, err)
	}
	exec("DROP TRIGGER deny_marker")
	inboxID := insertLiveInboxItemWithSource(t, db, task, turn.RoundID, "owner", "owner_message", "pending", "next")
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	if err := finish(); err == nil {
		t.Fatal("losing transition was accepted")
	}
	if _, err := db.db.ExecContext(ctx, "DELETE FROM agent_inbox WHERE id=?", inboxID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertBackendStreamItem(ctx, domain.ConversationItem{
		ID: "stream", TaskID: task.ID, TurnID: turn.ID, AgentID: "main",
		Category: "update", Kind: "agent_message_update", Summary: "draft", CreatedAt: turn.FinishedAt,
	}); err != nil {
		t.Fatal(err)
	}
	check := func(wantPending int) {
		t.Helper()
		var pending, messages, results, streams int
		err := db.db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM pending_turn_replies WHERE turn_id=?1 AND category='update'),
			(SELECT count(*) FROM messages WHERE turn_id=?1 AND role='assistant'),
			(SELECT count(*) FROM conversation_items WHERE turn_id=?1 AND route_kind='turn_result'),
			(SELECT count(*) FROM conversation_items WHERE turn_id=?1 AND route_kind='backend_stream')`,
			turn.ID).Scan(&pending, &messages, &results, &streams)
		if err != nil || pending != wantPending || streams != wantPending || messages != 1-wantPending || results != messages {
			t.Fatalf("pending=%d messages=%d results=%d streams=%d err=%v", pending, messages, results, streams, err)
		}
	}
	for _, trigger := range []string{
		"BEFORE INSERT ON conversation_items WHEN NEW.route_kind='turn_result'",
		"BEFORE DELETE ON pending_turn_replies",
	} {
		exec("CREATE TRIGGER deny_write " + trigger + " BEGIN SELECT RAISE(ABORT,'reply blocked'); END")
		if item, err := db.FinalizePendingTurnReply(ctx, turn.ID); err == nil || !strings.Contains(err.Error(), "reply blocked") || item.ID != "" {
			t.Fatalf("failed transaction returned %q, %v", item.ID, err)
		}
		check(1)
		exec("DROP TRIGGER deny_write")
	}
	// Two readers may have observed the same pending ID. Only one may
	// receive a committed item, and the now-empty inbox cannot promote it.
	items := make(chan domain.ConversationItem, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			item, err := db.FinalizePendingTurnReply(ctx, turn.ID)
			if err != nil {
				t.Error(err)
			} else if item.ID != "" {
				items <- item
			}
		})
	}
	wg.Wait()
	check(0)
	if len(items) != 1 {
		t.Fatalf("committed items=%d", len(items))
	}
	if item := <-items; item.Category != "update" || item.Kind != "agent_result" || item.Summary != turn.Result {
		t.Fatalf("changed intermediate result: %+v", item)
	}
}

func TestPendingTurnReplyMigration(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	_, _, turn := liveInboxTestTurn(t, db)
	turn.Status, turn.Result = domain.TurnSucceeded, "old answer without chat"
	if err := db.UpdateTurn(ctx, turn, domain.TurnRunning); err != nil {
		t.Fatal(err)
	}
	if migrationVersionCount(t, db, 202) != 1 {
		t.Fatal("missing fresh schema marker")
	}
	if _, err := db.db.ExecContext(ctx, "DROP TABLE pending_turn_replies; DELETE FROM schema_migrations WHERE version=202"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		upgraded, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		if ids, err := upgraded.PendingTurnReplyIDs(ctx); err != nil || len(ids) != 0 || migrationVersionCount(t, upgraded, 202) != 1 {
			t.Fatalf("legacy replies scheduled: %v %v", ids, err)
		}
		if item, err := upgraded.FinalizePendingTurnReply(ctx, turn.ID); err != nil || item.ID != "" {
			t.Fatalf("replayed legacy Turn: %s %v", item.ID, err)
		}
		var records int
		err = upgraded.db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM messages WHERE turn_id=?1 AND role='assistant')+
			(SELECT count(*) FROM conversation_items WHERE turn_id=?1 AND route_kind='turn_result')`, turn.ID).Scan(&records)
		if err != nil || records != 0 {
			t.Fatalf("legacy rows changed: %d %v", records, err)
		}
		if err := upgraded.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
