package store

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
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
	if _, err := db.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS monitor_probe(id INTEGER PRIMARY KEY, body TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	handler := &slowWriteTestHandler{}
	db.configureWriteMonitorForTest(threshold, slog.New(handler))
	return db, handler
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
	if _, err := tx.ExecContext(ctx, `INSERT INTO monitor_probe(id,body) VALUES(1,'hello')`); err != nil {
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
	if tag := rec.Attrs["query_tag"].String(); tag != "INSERT monitor_probe" {
		t.Fatalf("query_tag = %q, want %q", tag, "INSERT monitor_probe")
	}

	// Verify rollback outcome as well.
	handler.reset()
	tx2, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx2.ExecContext(ctx, `UPDATE monitor_probe SET body='tmp' WHERE id=1`); err != nil {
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
	if tag := records[0].Attrs["query_tag"].String(); tag != "UPDATE monitor_probe" {
		t.Fatalf("rollback query_tag = %q, want %q", tag, "UPDATE monitor_probe")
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
	if _, err := tx.ExecContext(ctx, `INSERT INTO monitor_probe(id,body) VALUES(10,'first')`); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}

	beforeWaitCount := db.db.writer.Stats().WaitCount
	execDone := make(chan error, 1)
	go func() {
		_, execErr := db.db.ExecContext(ctx, `INSERT INTO monitor_probe(id,body) VALUES(11,'second')`)
		execDone <- execErr
	}()

	// Wait until the second writer is actually queued on the sole writer pool.
	deadline := time.Now().Add(2 * time.Second)
	for db.db.writer.Stats().WaitCount == beforeWaitCount {
		if time.Now().After(deadline) {
			_ = tx.Rollback()
			t.Fatal("second writer never entered writer queue")
		}
		time.Sleep(time.Millisecond)
	}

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
			if tag := rec.Attrs["query_tag"].String(); tag != "INSERT monitor_probe" {
				t.Errorf("queued exec query_tag = %q, want INSERT monitor_probe", tag)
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
	)

	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `/* `+secretComment+` */ INSERT INTO monitor_probe(id,body) VALUES(100, ? || ' `+secretLiteral+`')`, secretArg+" "+secretBody); err != nil {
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
	for _, secret := range []string{secretArg, secretLiteral, secretComment, secretBody, "Bearer", "password"} {
		if strings.Contains(rendered, secret) {
			t.Fatalf("slow write log leaked sensitive text %q:\n%s", secret, rendered)
		}
	}
	if got := records[0].Attrs["query_tag"].String(); got != "INSERT monitor_probe" {
		t.Fatalf("query_tag = %q, want %q", got, "INSERT monitor_probe")
	}
}

func TestSlowWriteMonitorFastWritesSilentAndReadOnlyNotBlockedBySlowWriter(t *testing.T) {
	t.Parallel()
	const threshold = 150 * time.Millisecond
	db, handler := openMonitoredTestStore(t, threshold)
	ctx := t.Context()

	// Fast writes must not emit slow sqlite write warnings.
	if _, err := db.db.ExecContext(ctx, `INSERT INTO monitor_probe(id,body) VALUES(1,'fast')`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE monitor_probe SET body='fast2' WHERE id=1`); err != nil {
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
	if _, err := slowTx.ExecContext(ctx, `UPDATE monitor_probe SET body='uncommitted' WHERE id=1`); err != nil {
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
	var body string
	if err := readTx.QueryRowContext(readCtx, `SELECT body FROM monitor_probe WHERE id=1`).Scan(&body); err != nil {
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

	if body != "fast2" {
		t.Fatalf("read-only tx saw body=%q, want committed value %q", body, "fast2")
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
	if _, err := tx.ExecContext(ctx, `INSERT INTO monitor_probe(id,body) VALUES(50,'secondary')`); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}

	// Start a QueryRowWriteContext that queues behind the secondary writer tx.
	rowDone := make(chan error, 1)
	go func() {
		var returned int
		rowDone <- db.db.QueryRowWriteContext(ctx, `INSERT INTO monitor_probe(id,body) VALUES(51,'returning') RETURNING id`).Scan(&returned)
	}()

	// Also start a BeginTx whose context expires while waiting for the writer.
	waitCtx, cancel := context.WithTimeout(ctx, 45*time.Millisecond)
	defer cancel()
	_, waitErr := db.db.BeginTx(waitCtx, nil)
	if !errors.Is(waitErr, context.DeadlineExceeded) {
		_ = tx.Rollback()
		t.Fatalf("expected context.DeadlineExceeded while waiting for writer, got %v", waitErr)
	}

	time.Sleep(20 * time.Millisecond)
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
			if tag := rec.Attrs["query_tag"].String(); tag != "INSERT monitor_probe" {
				t.Errorf("query_row_write query_tag = %q, want INSERT monitor_probe", tag)
			}
		}
	}
	if !sawTxCommit || !sawTxError || !sawQueryRow {
		t.Fatalf("missing expected logs: sawTxCommit=%v sawTxError=%v sawQueryRow=%v records=%#v", sawTxCommit, sawTxError, sawQueryRow, records)
	}
}

func TestSanitizeSQLiteQueryTag(t *testing.T) {
	t.Parallel()
	cases := []struct {
		sql  string
		want string
	}{
		{`INSERT INTO conversation_items(id) VALUES('secret-token')`, "INSERT conversation_items"},
		{`INSERT OR IGNORE INTO agent_inbox(id) VALUES(?)`, "INSERT agent_inbox"},
		{`UPDATE OR ABORT tasks SET status='secret' WHERE id='x'`, "UPDATE tasks"},
		{`DELETE FROM messages WHERE content='Bearer abc'`, "DELETE messages"},
		{`-- secret comment
		SELECT 'FROM fake_secret_table', id FROM channel_delivery_outbox WHERE id='sk-123'`, "SELECT channel_delivery_outbox"},
		{`WITH cte AS (SELECT 1) SELECT * FROM cte`, "WITH"},
		{`PRAGMA journal_mode`, "PRAGMA"},
		{`   `, ""},
	}
	for _, tc := range cases {
		if got := sanitizeSQLiteQueryTag(tc.sql); got != tc.want {
			t.Errorf("sanitizeSQLiteQueryTag(%q) = %q, want %q", tc.sql, got, tc.want)
		}
	}
}
