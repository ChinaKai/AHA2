package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type capturedLogRecord struct {
	Level   slog.Level
	Message string
	Attrs   map[string]slog.Value
}

type slowWriteTestHandler struct {
	mu      sync.Mutex
	records []capturedLogRecord
}

func (h *slowWriteTestHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *slowWriteTestHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]slog.Value, r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, capturedLogRecord{
		Level:   r.Level,
		Message: r.Message,
		Attrs:   attrs,
	})
	h.mu.Unlock()
	return nil
}

func (h *slowWriteTestHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *slowWriteTestHandler) WithGroup(string) slog.Handler      { return h }

func (h *slowWriteTestHandler) snapshot() []capturedLogRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]capturedLogRecord, len(h.records))
	copy(out, h.records)
	return out
}

func (h *slowWriteTestHandler) reset() {
	h.mu.Lock()
	h.records = nil
	h.mu.Unlock()
}

func openMonitoredTestStore(t *testing.T, threshold time.Duration) (*Store, *slowWriteTestHandler) {
	t.Helper()
	ctx := t.Context()
	db := openCurrentSchemaTestStore(t, ctx)
	handler := &slowWriteTestHandler{}
	db.configureWriteMonitorForTest(threshold, slog.New(handler))
	return db, handler
}

// waitForWriterQueueCount blocks until the sole writer pool records at least
// target WaitCount entries, avoiding timing races on loaded machines.
func waitForWriterQueueCount(t *testing.T, db *Store, target int64, onTimeout func()) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for db.db.writer.Stats().WaitCount < target {
		if time.Now().After(deadline) {
			if onTimeout != nil {
				onTimeout()
			}
			t.Fatalf("writer WaitCount = %d, never reached %d", db.db.writer.Stats().WaitCount, target)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSlowWriteMonitorLogsSlowTransaction(t *testing.T) {
	t.Parallel()
	const threshold = 25 * time.Millisecond
	const holdTarget = 60 * time.Millisecond
	db, handler := openMonitoredTestStore(t, threshold)
	ctx := t.Context()

	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_events(id,owner_id,action,resource_type,resource_id,data_json,occurred_at) VALUES('audit_1','owner','test','task','t1','{}','2026-01-01T00:00:00Z')`); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	time.Sleep(holdTarget)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	records := handler.snapshot()
	if len(records) != 1 {
		t.Fatalf("got %d slow write logs, want 1: %#v", len(records), records)
	}
	rec := records[0]
	if rec.Level != slog.LevelWarn || rec.Message != "slow sqlite write" {
		t.Fatalf("unexpected record level/msg: %v %q", rec.Level, rec.Message)
	}
	if got := rec.Attrs["op"].String(); got != "tx" {
		t.Fatalf("op = %q, want tx", got)
	}
	if got := rec.Attrs["outcome"].String(); got != "commit" {
		t.Fatalf("outcome = %q, want commit", got)
	}
	if hold := rec.Attrs["hold"].Duration(); hold < threshold {
		t.Fatalf("hold = %v, want >= %v", hold, threshold)
	}
	if total := rec.Attrs["total"].Duration(); total < rec.Attrs["hold"].Duration() {
		t.Fatalf("total = %v < hold = %v", total, rec.Attrs["hold"].Duration())
	}
	caller := rec.Attrs["caller"].String()
	if !strings.Contains(caller, "TestSlowWriteMonitorLogsSlowTransaction") ||
		strings.Contains(caller, "sqlite_pools.go") ||
		strings.Contains(caller, "sqlite_write_monitor.go") {
		t.Fatalf("caller = %q, want direct business caller", caller)
	}
	if tag := rec.Attrs["query_tag"].String(); tag != "INSERT audit_events" {
		t.Fatalf("query_tag = %q, want %q", tag, "INSERT audit_events")
	}

	// Verify rollback outcome as well.
	handler.reset()
	tx2, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx2.ExecContext(ctx, `UPDATE audit_events SET action='tmp' WHERE id='audit_1'`); err != nil {
		_ = tx2.Rollback()
		t.Fatal(err)
	}
	time.Sleep(holdTarget)
	if err := tx2.Rollback(); err != nil {
		t.Fatal(err)
	}
	records = handler.snapshot()
	if len(records) != 1 {
		t.Fatalf("rollback got %d slow write logs, want 1", len(records))
	}
	if got := records[0].Attrs["outcome"].String(); got != "rollback" {
		t.Fatalf("rollback outcome = %q, want rollback", got)
	}
	if tag := records[0].Attrs["query_tag"].String(); tag != "UPDATE audit_events" {
		t.Fatalf("rollback query_tag = %q, want %q", tag, "UPDATE audit_events")
	}
}

func TestSlowWriteMonitorTracksContentionWaitAcrossConcurrentWriters(t *testing.T) {
	t.Parallel()
	const threshold = 25 * time.Millisecond
	const holdDuration = 80 * time.Millisecond
	db, handler := openMonitoredTestStore(t, threshold)
	ctx := t.Context()

	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_events(id,owner_id,action,resource_type,resource_id,data_json,occurred_at) VALUES('audit_10','owner','test','task','t1','{}','2026-01-01T00:00:00Z')`); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}

	beforeWaitCount := db.db.writer.Stats().WaitCount
	execDone := make(chan error, 1)
	go func() {
		_, execErr := db.db.ExecContext(ctx, `INSERT INTO audit_events(id,owner_id,action,resource_type,resource_id,data_json,occurred_at) VALUES('audit_11','owner','test','task','t1','{}','2026-01-01T00:00:00Z')`)
		execDone <- execErr
	}()

	waitForWriterQueueCount(t, db, beforeWaitCount+1, func() { _ = tx.Rollback() })

	time.Sleep(holdDuration)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-execDone; err != nil {
		t.Fatalf("queued ExecContext failed: %v", err)
	}

	records := handler.snapshot()
	var sawTx, sawExec bool
	for _, rec := range records {
		if rec.Message != "slow sqlite write" {
			continue
		}
		switch rec.Attrs["op"].String() {
		case "tx":
			sawTx = true
			if rec.Attrs["hold"].Duration() < threshold {
				t.Errorf("tx hold = %v, want >= %v", rec.Attrs["hold"].Duration(), threshold)
			}
		case "exec":
			sawExec = true
			if wait := rec.Attrs["wait"].Duration(); wait < holdDuration/2 {
				t.Errorf("queued exec wait = %v, want >= %v", wait, holdDuration/2)
			}
			if total := rec.Attrs["total"].Duration(); total < rec.Attrs["wait"].Duration() {
				t.Errorf("queued exec total = %v < wait = %v", total, rec.Attrs["wait"].Duration())
			}
			if got := rec.Attrs["outcome"].String(); got != "commit" {
				t.Errorf("queued exec outcome = %q, want commit", got)
			}
			if tag := rec.Attrs["query_tag"].String(); tag != "INSERT audit_events" {
				t.Errorf("queued exec query_tag = %q, want INSERT audit_events", tag)
			}
			if caller := rec.Attrs["caller"].String(); !strings.Contains(caller, "TestSlowWriteMonitorTracksContentionWaitAcrossConcurrentWriters") {
				t.Errorf("queued exec caller = %q, want test caller", caller)
			}
		}
	}
	if !sawTx || !sawExec {
		t.Fatalf("expected both tx and exec slow write logs, sawTx=%v sawExec=%v records=%#v", sawTx, sawExec, records)
	}
}

func TestSlowWriteMonitorRedactsSQLParamsAndSensitiveText(t *testing.T) {
	t.Parallel()
	const threshold = 20 * time.Millisecond
	db, handler := openMonitoredTestStore(t, threshold)
	ctx := t.Context()

	const (
		secretArg     = "sk-live-super-secret-token-99999"
		secretLiteral = "Bearer eyJhbGciOiJIUzI1NiJ9.supersecret"
		secretComment = "password=top-secret-password-123"
		secretBody    = "owner-private-message-body-xyz"
		secretMarker  = "private_marker"
	)

	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Include both a bracketed identifier with an apostrophe and a literal
	// containing "FROM private_marker", plus bound secrets and SQL comments.
	if _, err := tx.ExecContext(ctx,
		`/* `+secretComment+` */ INSERT INTO audit_events(id,owner_id,action,resource_type,resource_id,data_json,occurred_at)
		 SELECT 'audit_100' AS [owner's note], 'owner', 'test', 'task', 't1', ? || ' FROM `+secretMarker+` `+secretLiteral+`', '2026-01-01T00:00:00Z'`,
		secretArg+" "+secretBody,
	); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	records := handler.snapshot()
	if len(records) != 1 {
		t.Fatalf("got %d logs, want 1", len(records))
	}
	var allValues strings.Builder
	for k, v := range records[0].Attrs {
		allValues.WriteString(k)
		allValues.WriteByte('=')
		allValues.WriteString(v.String())
		allValues.WriteByte('\n')
	}
	rendered := allValues.String()
	for _, secret := range []string{secretArg, secretLiteral, secretComment, secretBody, secretMarker, "owner's note", "Bearer", "password"} {
		if strings.Contains(rendered, secret) {
			t.Fatalf("slow write log leaked sensitive text %q:\n%s", secret, rendered)
		}
	}
	if got := records[0].Attrs["query_tag"].String(); got != "INSERT audit_events" {
		t.Fatalf("query_tag = %q, want %q", got, "INSERT audit_events")
	}
}

func TestSlowWriteMonitorFastWritesSilentAndReadOnlyNotBlockedBySlowWriter(t *testing.T) {
	t.Parallel()
	const threshold = 150 * time.Millisecond
	db, handler := openMonitoredTestStore(t, threshold)
	ctx := t.Context()

	// Fast writes must not emit slow sqlite write warnings.
	if _, err := db.db.ExecContext(ctx, `INSERT INTO audit_events(id,owner_id,action,resource_type,resource_id,data_json,occurred_at) VALUES('audit_fast','owner','fast','task','t1','{}','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE audit_events SET action='fast2' WHERE id='audit_fast'`); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := len(handler.snapshot()); got != 0 {
		t.Fatalf("fast writes emitted %d slow write logs, want 0: %#v", got, handler.snapshot())
	}

	// Hold the sole writer open across an explicit barrier while a ReadOnly
	// transaction completes on the reader pool before the writer is released.
	slowTx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := slowTx.ExecContext(ctx, `UPDATE audit_events SET action='uncommitted' WHERE id='audit_fast'`); err != nil {
		_ = slowTx.Rollback()
		t.Fatal(err)
	}
	readDone := make(chan struct{})
	released := make(chan struct{})
	go func() {
		defer close(released)
		<-readDone
		time.Sleep(threshold + 30*time.Millisecond)
		_ = slowTx.Rollback()
	}()

	readCtx, cancelRead := context.WithTimeout(ctx, 2*time.Second)
	defer cancelRead()
	readTx, err := db.db.BeginTx(readCtx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		close(readDone)
		<-released
		t.Fatal(err)
	}
	var action string
	if err := readTx.QueryRowContext(readCtx, `SELECT action FROM audit_events WHERE id='audit_fast'`).Scan(&action); err != nil {
		_ = readTx.Rollback()
		close(readDone)
		<-released
		t.Fatal(err)
	}
	if err := readTx.Commit(); err != nil {
		close(readDone)
		<-released
		t.Fatal(err)
	}
	close(readDone)
	<-released

	if action != "fast2" {
		t.Fatalf("read-only tx saw action=%q, want committed value %q", action, "fast2")
	}

	records := handler.snapshot()
	if len(records) != 1 {
		t.Fatalf("got %d logs, want only the 1 slow write tx log: %#v", len(records), records)
	}
	if got := records[0].Attrs["outcome"].String(); got != "rollback" {
		t.Fatalf("slow writer outcome = %q, want rollback", got)
	}
}

func TestSlowWriteMonitorQueryRowWriteAndCanceledWait(t *testing.T) {
	t.Parallel()
	const threshold = 25 * time.Millisecond
	const holdAfterQueue = 60 * time.Millisecond
	db, handler := openMonitoredTestStore(t, threshold)
	ctx := t.Context()

	// Verify OpenSecondary shares the primary monitor and QueryRowWriteContext is tracked.
	secondary, err := db.OpenSecondary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer secondary.Close()

	tx, err := secondary.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_events(id,owner_id,action,resource_type,resource_id,data_json,occurred_at) VALUES('audit_50','owner','secondary','task','t1','{}','2026-01-01T00:00:00Z')`); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}

	// Queue a QueryRowWriteContext behind the secondary writer tx and wait
	// deterministically for it to enter the writer pool queue.
	beforeRowWait := db.db.writer.Stats().WaitCount
	rowDone := make(chan error, 1)
	go func() {
		var returned string
		rowDone <- db.db.QueryRowWriteContext(ctx,
			`INSERT INTO audit_events(id,owner_id,action,resource_type,resource_id,data_json,occurred_at)
			 VALUES('audit_51','owner','returning','task','t1','{}','2026-01-01T00:00:00Z') RETURNING id`,
		).Scan(&returned)
	}()
	waitForWriterQueueCount(t, db, beforeRowWait+1, func() { _ = tx.Rollback() })

	// Queue a BeginTx and cancel it deterministically once it is waiting in the
	// writer pool for longer than threshold.
	beforeCancelWait := db.db.writer.Stats().WaitCount
	waitCtx, cancelWait := context.WithCancel(ctx)
	defer cancelWait()
	canceledErrCh := make(chan error, 1)
	go func() {
		_, beginErr := db.db.BeginTx(waitCtx, nil)
		canceledErrCh <- beginErr
	}()
	waitForWriterQueueCount(t, db, beforeCancelWait+1, func() {
		cancelWait()
		_ = tx.Rollback()
	})
	time.Sleep(holdAfterQueue)
	cancelWait()

	if waitErr := <-canceledErrCh; !errors.Is(waitErr, context.Canceled) {
		_ = tx.Rollback()
		t.Fatalf("expected context.Canceled while waiting for writer, got %v", waitErr)
	}

	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-rowDone; err != nil {
		t.Fatalf("queued QueryRowWriteContext failed: %v", err)
	}

	records := handler.snapshot()
	var sawTxCommit, sawTxError, sawQueryRow bool
	for _, rec := range records {
		op := rec.Attrs["op"].String()
		outcome := rec.Attrs["outcome"].String()
		switch {
		case op == "tx" && outcome == "commit":
			sawTxCommit = true
		case op == "tx" && outcome == "error":
			sawTxError = true
			if rec.Attrs["wait"].Duration() < threshold {
				t.Errorf("canceled tx wait = %v, want >= %v", rec.Attrs["wait"].Duration(), threshold)
			}
			if rec.Attrs["hold"].Duration() != 0 {
				t.Errorf("canceled tx hold = %v, want 0", rec.Attrs["hold"].Duration())
			}
		case op == "query_row_write" && outcome == "commit":
			sawQueryRow = true
			if rec.Attrs["wait"].Duration() < threshold {
				t.Errorf("query_row_write wait = %v, want >= %v", rec.Attrs["wait"].Duration(), threshold)
			}
			if tag := rec.Attrs["query_tag"].String(); tag != "INSERT audit_events" {
				t.Errorf("query_row_write query_tag = %q, want INSERT audit_events", tag)
			}
		}
	}
	if !sawTxCommit || !sawTxError || !sawQueryRow {
		t.Fatalf("missing expected logs: sawTxCommit=%v sawTxError=%v sawQueryRow=%v records=%#v", sawTxCommit, sawTxError, sawQueryRow, records)
	}
}

func TestFinalizeTurnReplyWriteMonitorContentionAndError(t *testing.T) {
	t.Parallel()
	const threshold = 25 * time.Millisecond
	const holdDuration = 70 * time.Millisecond
	db, handler := openMonitoredTestStore(t, threshold)
	ctx := t.Context()

	task := createStoreTestTask(t, db)
	now := time.Now().UTC()
	msg := domain.Message{ID: domain.NewID("msg"), TaskID: task.ID, Role: "user", Sender: "owner", Content: "hi", CreatedAt: now}
	round := domain.TaskRound{ID: domain.NewID("round"), TaskID: task.ID, InputMessageID: msg.ID, Status: domain.RoundRunning, CreatedAt: now, StartedAt: now}
	turn := domain.Turn{ID: domain.NewID("turn"), TaskID: task.ID, AgentID: "main", RoundID: round.ID, InputMessageID: msg.ID, RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, Status: domain.TurnRunning, QueuedAt: now, StartedAt: now}
	if _, _, err := db.CreateMessageRoundAndTurn(ctx, msg, round, turn); err != nil {
		t.Fatal(err)
	}
	handler.reset()

	// 1. Hold the sole writer so FinalizeTurnReply queues on writer acquisition
	// and reports wait > 0 with caller pointing at FinalizeTurnReply.
	holderTx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holderTx.ExecContext(ctx, `INSERT INTO audit_events(id,owner_id,action,resource_type,resource_id,data_json,occurred_at) VALUES('audit_hold_1','owner','hold','task',?,'{}',?)`, task.ID, timeString(now)); err != nil {
		_ = holderTx.Rollback()
		t.Fatal(err)
	}

	beforeWait := db.db.writer.Stats().WaitCount
	replyDone := make(chan error, 1)
	go func() {
		_, finalizeErr := db.FinalizeTurnReply(ctx,
			domain.Message{ID: domain.NewID("msg"), TaskID: task.ID, TurnID: turn.ID, Role: "assistant", Sender: "main", Content: "reply", CreatedAt: now},
			domain.ConversationItem{ID: domain.NewID("conv"), TaskID: task.ID, RoundID: round.ID, TurnID: turn.ID, AgentID: "main", Category: "chat", Kind: "agent_message", Summary: "reply", CreatedAt: now},
		)
		replyDone <- finalizeErr
	}()
	waitForWriterQueueCount(t, db, beforeWait+1, func() { _ = holderTx.Rollback() })
	time.Sleep(holdDuration)
	if err := holderTx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-replyDone; err != nil {
		t.Fatalf("FinalizeTurnReply failed after writer release: %v", err)
	}

	var sawFinalizeCommit bool
	for _, rec := range handler.snapshot() {
		caller := rec.Attrs["caller"].String()
		if rec.Message == "slow sqlite write" && strings.Contains(caller, "(*Store).FinalizeTurnReply") && rec.Attrs["outcome"].String() == "commit" {
			sawFinalizeCommit = true
			if got := rec.Attrs["op"].String(); got != "tx" {
				t.Errorf("FinalizeTurnReply op = %q, want tx", got)
			}
			if wait := rec.Attrs["wait"].Duration(); wait < holdDuration/2 {
				t.Errorf("FinalizeTurnReply wait = %v, want >= %v", wait, holdDuration/2)
			}
			if total := rec.Attrs["total"].Duration(); total < rec.Attrs["wait"].Duration() {
				t.Errorf("FinalizeTurnReply total = %v < wait = %v", total, rec.Attrs["wait"].Duration())
			}
		}
	}
	if !sawFinalizeCommit {
		t.Fatalf("expected slow sqlite write warning for FinalizeTurnReply commit, got records=%#v", handler.snapshot())
	}

	// 2. Context cancellation while FinalizeTurnReply is waiting for the writer
	// must report outcome=error with wait >= threshold and hold=0.
	handler.reset()
	holderTx2, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holderTx2.ExecContext(ctx, `INSERT INTO audit_events(id,owner_id,action,resource_type,resource_id,data_json,occurred_at) VALUES('audit_hold_2','owner','hold','task',?,'{}',?)`, task.ID, timeString(now)); err != nil {
		_ = holderTx2.Rollback()
		t.Fatal(err)
	}
	beforeWait2 := db.db.writer.Stats().WaitCount
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		_, finalizeErr := db.FinalizeTurnReply(cancelCtx,
			domain.Message{ID: domain.NewID("msg"), TaskID: task.ID, TurnID: turn.ID, Role: "assistant", Sender: "main", Content: "reply2", CreatedAt: now},
			domain.ConversationItem{ID: domain.NewID("conv"), TaskID: task.ID, RoundID: round.ID, TurnID: turn.ID, AgentID: "main", Category: "chat", Kind: "agent_message", Summary: "reply2", CreatedAt: now},
		)
		errCh <- finalizeErr
	}()
	waitForWriterQueueCount(t, db, beforeWait2+1, func() {
		cancel()
		_ = holderTx2.Rollback()
	})
	time.Sleep(holdDuration)
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		_ = holderTx2.Rollback()
		t.Fatalf("expected context.Canceled from FinalizeTurnReply, got %v", err)
	}
	if err := holderTx2.Rollback(); err != nil {
		t.Fatal(err)
	}

	var sawFinalizeError bool
	for _, rec := range handler.snapshot() {
		caller := rec.Attrs["caller"].String()
		if rec.Message == "slow sqlite write" && strings.Contains(caller, "(*Store).FinalizeTurnReply") && rec.Attrs["outcome"].String() == "error" {
			sawFinalizeError = true
			if wait := rec.Attrs["wait"].Duration(); wait < threshold {
				t.Errorf("FinalizeTurnReply error wait = %v, want >= %v", wait, threshold)
			}
			if hold := rec.Attrs["hold"].Duration(); hold != 0 {
				t.Errorf("FinalizeTurnReply error hold = %v, want 0", hold)
			}
		}
	}
	if !sawFinalizeError {
		t.Fatalf("expected slow sqlite write warning for FinalizeTurnReply error, got records=%#v", handler.snapshot())
	}
}

type stubRichDriverRows struct {
	nextErr    error
	hasNextSet bool
	nextSetErr error
}

func (s *stubRichDriverRows) Columns() []string                     { return []string{"id"} }
func (s *stubRichDriverRows) Close() error                          { return nil }
func (s *stubRichDriverRows) Next([]driver.Value) error             { return s.nextErr }
func (s *stubRichDriverRows) HasNextResultSet() bool                { return s.hasNextSet }
func (s *stubRichDriverRows) NextResultSet() error                  { return s.nextSetErr }
func (s *stubRichDriverRows) ColumnTypeScanType(int) reflect.Type   { return reflect.TypeFor[string]() }
func (s *stubRichDriverRows) ColumnTypeDatabaseTypeName(int) string { return "TEXT" }
func (s *stubRichDriverRows) ColumnTypeLength(int) (int64, bool)    { return 64, true }
func (s *stubRichDriverRows) ColumnTypeNullable(int) (bool, bool)   { return true, true }
func (s *stubRichDriverRows) ColumnTypePrecisionScale(int) (int64, int64, bool) {
	return 10, 2, true
}

func TestSlowWriteMonitorRowsTracksNextErrorAndForwardsOptionalInterfaces(t *testing.T) {
	t.Parallel()
	handler := &slowWriteTestHandler{}
	monitor := newSQLiteWriteMonitor()
	monitor.setConfig(time.Nanosecond, slog.New(handler))

	now := time.Now().Add(-10 * time.Millisecond)
	stub := &stubRichDriverRows{
		nextErr:    errors.New("disk I/O error"),
		hasNextSet: true,
		nextSetErr: io.EOF,
	}
	wrapped := &monitoredDriverRows{
		Rows:    stub,
		monitor: monitor,
		op: &sqliteWriteOp{
			kind:     sqliteWriteOpQueryWrite,
			started:  now,
			acquired: now,
			query:    `UPDATE agent_inbox SET status='pending' RETURNING status`,
		},
	}

	if got := wrapped.ColumnTypeDatabaseTypeName(0); got != "TEXT" {
		t.Fatalf("ColumnTypeDatabaseTypeName = %q, want TEXT", got)
	}
	if got := wrapped.ColumnTypeScanType(0); got != reflect.TypeFor[string]() {
		t.Fatalf("ColumnTypeScanType = %v, want string", got)
	}
	if length, ok := wrapped.ColumnTypeLength(0); !ok || length != 64 {
		t.Fatalf("ColumnTypeLength = (%d, %v), want (64, true)", length, ok)
	}
	if nullable, ok := wrapped.ColumnTypeNullable(0); !ok || !nullable {
		t.Fatalf("ColumnTypeNullable = (%v, %v), want (true, true)", nullable, ok)
	}
	if p, sc, ok := wrapped.ColumnTypePrecisionScale(0); !ok || p != 10 || sc != 2 {
		t.Fatalf("ColumnTypePrecisionScale = (%d, %d, %v), want (10, 2, true)", p, sc, ok)
	}
	if !wrapped.HasNextResultSet() {
		t.Fatal("HasNextResultSet = false, want true")
	}
	if err := wrapped.NextResultSet(); !errors.Is(err, io.EOF) {
		t.Fatalf("NextResultSet = %v, want io.EOF", err)
	}

	if err := wrapped.Next(make([]driver.Value, 1)); err == nil || !strings.Contains(err.Error(), "disk I/O error") {
		t.Fatalf("Next err = %v, want disk I/O error", err)
	}
	if err := wrapped.Close(); err != nil {
		t.Fatalf("Close err = %v", err)
	}

	records := handler.snapshot()
	if len(records) != 1 {
		t.Fatalf("got %d logs, want 1", len(records))
	}
	if got := records[0].Attrs["outcome"].String(); got != "error" {
		t.Fatalf("outcome after Next() error = %q, want error", got)
	}
	if got := records[0].Attrs["query_tag"].String(); got != "UPDATE agent_inbox" {
		t.Fatalf("query_tag = %q, want UPDATE agent_inbox", got)
	}
}

func TestSanitizeSQLiteQueryTag(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		sql  string
		want string
	}{
		{"insert_allowlisted", `INSERT INTO conversation_items(id) VALUES('secret-token')`, "INSERT conversation_items"},
		{"insert_or_ignore_allowlisted", `INSERT OR IGNORE INTO agent_inbox(id) VALUES(?)`, "INSERT agent_inbox"},
		{"insert_schema_qualified", `INSERT INTO main.tasks(id) VALUES('secret')`, "INSERT tasks"},
		{"insert_non_allowlisted", `INSERT INTO private_marker(id) VALUES('secret')`, "INSERT"},
		{"update_or_abort_allowlisted", `UPDATE OR ABORT tasks SET status='secret' WHERE id='x'`, "UPDATE tasks"},
		{"update_non_allowlisted", `UPDATE custom_secret_table SET body='secret'`, "UPDATE"},
		{"delete_allowlisted", `DELETE FROM messages WHERE content='Bearer abc'`, "DELETE messages"},
		{"delete_non_allowlisted", `DELETE FROM private_marker WHERE id=1`, "DELETE"},
		{"select_comment_and_literal_from", "-- secret comment\nSELECT 'FROM fake_secret_table', id FROM channel_delivery_outbox WHERE id='sk-123'", "SELECT channel_delivery_outbox"},
		{"select_bracket_alias_with_apostrophe", `SELECT 1 AS [owner's note], 'FROM private_marker'`, "SELECT"},
		{"select_bracket_allowlisted_table", `SELECT id FROM [conversation_items] WHERE id='secret'`, "SELECT conversation_items"},
		{"select_bracket_non_allowlisted_table", `SELECT id FROM [private_marker]`, "SELECT"},
		{"select_double_quoted_allowlisted", `SELECT id FROM "events" WHERE id='secret'`, "SELECT events"},
		{"select_unclosed_single_quote", `SELECT 'unclosed FROM conversation_items`, "SELECT"},
		{"select_unclosed_double_quote", `SELECT "unclosed FROM conversation_items`, "SELECT"},
		{"select_unclosed_backtick", "SELECT `unclosed FROM conversation_items", "SELECT"},
		{"select_unclosed_bracket", `SELECT [unclosed FROM conversation_items`, "SELECT"},
		{"select_unclosed_block_comment", `SELECT /* unclosed comment FROM conversation_items`, "SELECT"},
		{"unclosed_leading_block_comment", `/* unclosed INSERT INTO tasks`, ""},
		{"nested_block_comment_boundary_allowlisted", `SELECT /* outer /* inner */ id FROM events`, "SELECT events"},
		{"nested_block_comment_boundary_non_allowlisted", `SELECT /* outer /* inner */ id FROM private_marker */`, "SELECT"},
		{"with_cte", `WITH cte AS (SELECT 1) SELECT * FROM cte`, "WITH"},
		{"pragma", `PRAGMA journal_mode`, "PRAGMA"},
		{"blank", `   `, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeSQLiteQueryTag(tc.sql); got != tc.want {
				t.Errorf("sanitizeSQLiteQueryTag(%q) = %q, want %q", tc.sql, got, tc.want)
			}
		})
	}
}
