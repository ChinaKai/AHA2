package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
)

const defaultSlowSQLiteWriteThreshold = 200 * time.Millisecond

const (
	sqliteWriteOpTx            = "tx"
	sqliteWriteOpExec          = "exec"
	sqliteWriteOpQueryRowWrite = "query_row_write"
	sqliteWriteOpQueryWrite    = "query_write"
)

type sqliteWriteOpKey struct{}

// sqliteWriteOp carries timing and statement metadata across database/sql's
// pool queue into the single writer driver connection without altering the
// *sql.Tx / *sql.Row signatures used across internal/store.
type sqliteWriteOp struct {
	kind         string
	started      time.Time
	acquired     time.Time
	query        string
	firstQuery   string
	slowestQuery string
	slowestDur   time.Duration
	reported     bool
}

type sqliteWriteMonitor struct {
	thresholdNanos atomic.Int64
	logger         atomic.Pointer[slog.Logger]
}

func newSQLiteWriteMonitor() *sqliteWriteMonitor {
	return &sqliteWriteMonitor{}
}

func (m *sqliteWriteMonitor) enableDefault() {
	if m == nil {
		return
	}
	m.thresholdNanos.Store(int64(defaultSlowSQLiteWriteThreshold))
}

func (m *sqliteWriteMonitor) threshold() time.Duration {
	if m == nil {
		return 0
	}
	return time.Duration(m.thresholdNanos.Load())
}

func (m *sqliteWriteMonitor) isSlow(total time.Duration) bool {
	threshold := m.threshold()
	return threshold > 0 && total >= threshold
}

func (m *sqliteWriteMonitor) setConfig(threshold time.Duration, logger *slog.Logger) {
	if m == nil {
		return
	}
	m.thresholdNanos.Store(int64(threshold))
	m.logger.Store(logger)
}

func (m *sqliteWriteMonitor) logSlow(op, outcome string, wait, hold, total time.Duration, rawQuery string) {
	if m == nil {
		return
	}
	logger := m.logger.Load()
	if logger == nil {
		logger = slog.Default()
	}
	caller := slowSQLiteWriteCaller()
	queryTag := sanitizeSQLiteQueryTag(rawQuery)
	if queryTag != "" {
		logger.Warn(
			"slow sqlite write",
			"op", op,
			"outcome", outcome,
			"wait", wait,
			"hold", hold,
			"total", total,
			"caller", caller,
			"query_tag", queryTag,
		)
		return
	}
	logger.Warn(
		"slow sqlite write",
		"op", op,
		"outcome", outcome,
		"wait", wait,
		"hold", hold,
		"total", total,
		"caller", caller,
	)
}

func (s *Store) configureWriteMonitorForTest(threshold time.Duration, logger *slog.Logger) {
	if s == nil || s.db == nil || s.db.writeMonitor == nil {
		return
	}
	s.db.writeMonitor.setConfig(threshold, logger)
}

func withSQLiteWriteOp(ctx context.Context, op *sqliteWriteOp) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, sqliteWriteOpKey{}, op)
}

func sqliteWriteOpFromContext(ctx context.Context) *sqliteWriteOp {
	if ctx == nil {
		return nil
	}
	op, _ := ctx.Value(sqliteWriteOpKey{}).(*sqliteWriteOp)
	return op
}

type monitoredWriterConnector struct {
	driver.Connector
	monitor *sqliteWriteMonitor
}

func (c monitoredWriterConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &monitoredWriterConn{Conn: conn, monitor: c.monitor}, nil
}

type monitoredWriterConn struct {
	driver.Conn
	monitor  *sqliteWriteMonitor
	activeTx *sqliteWriteOp
}

func (c *monitoredWriterConn) Close() error {
	c.activeTx = nil
	return c.Conn.Close()
}

func (c *monitoredWriterConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	beginner, ok := c.Conn.(driver.ConnBeginTx)
	if !ok {
		return c.Conn.Begin()
	}
	innerTx, err := beginner.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	if options.ReadOnly || c.monitor == nil {
		return innerTx, nil
	}
	op := sqliteWriteOpFromContext(ctx)
	acquired := time.Now()
	if op == nil {
		// Direct conn.BeginTx(ctx, nil) via s.db.Conn / s.db.writer.Conn.
		op = &sqliteWriteOp{
			kind:     sqliteWriteOpTx,
			started:  acquired,
			acquired: acquired,
		}
	} else {
		op.acquired = acquired
	}
	op.reported = true
	c.activeTx = op
	return &monitoredDriverTx{
		conn:    c,
		tx:      innerTx,
		monitor: c.monitor,
		op:      op,
	}, nil
}

func (c *monitoredWriterConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if c.activeTx != nil && c.activeTx.firstQuery == "" {
		c.activeTx.firstQuery = query
	}
	if preparer, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return preparer.PrepareContext(ctx, query)
	}
	return c.Conn.Prepare(query)
}

func (c *monitoredWriterConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	execer, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	if c.activeTx != nil {
		started := time.Now()
		res, err := execer.ExecContext(ctx, query, args)
		c.activeTx.recordTxQuery(query, time.Since(started))
		return res, err
	}
	op := sqliteWriteOpFromContext(ctx)
	if op == nil || c.monitor == nil || op.kind != sqliteWriteOpExec {
		return execer.ExecContext(ctx, query, args)
	}
	acquired := time.Now()
	res, err := execer.ExecContext(ctx, query, args)
	if errors.Is(err, driver.ErrBadConn) {
		return nil, err
	}
	finished := time.Now()
	op.acquired = acquired
	op.reported = true
	wait := acquired.Sub(op.started)
	hold := finished.Sub(acquired)
	total := wait + hold
	if c.monitor.isSlow(total) {
		outcome := "commit"
		if err != nil {
			outcome = "error"
		}
		c.monitor.logSlow(op.kind, outcome, wait, hold, total, query)
	}
	return res, err
}

func (c *monitoredWriterConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	queryer, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	if c.activeTx != nil {
		started := time.Now()
		rows, err := queryer.QueryContext(ctx, query, args)
		c.activeTx.recordTxQuery(query, time.Since(started))
		return rows, err
	}
	op := sqliteWriteOpFromContext(ctx)
	if op == nil || c.monitor == nil || (op.kind != sqliteWriteOpQueryRowWrite && op.kind != sqliteWriteOpQueryWrite) {
		return queryer.QueryContext(ctx, query, args)
	}
	acquired := time.Now()
	rows, err := queryer.QueryContext(ctx, query, args)
	if errors.Is(err, driver.ErrBadConn) {
		return nil, err
	}
	if err != nil {
		finished := time.Now()
		op.acquired = acquired
		op.reported = true
		wait := acquired.Sub(op.started)
		hold := finished.Sub(acquired)
		total := wait + hold
		if c.monitor.isSlow(total) {
			c.monitor.logSlow(op.kind, "error", wait, hold, total, query)
		}
		return nil, err
	}
	op.acquired = acquired
	op.query = query
	op.reported = true
	return &monitoredDriverRows{
		Rows:    rows,
		monitor: c.monitor,
		op:      op,
	}, nil
}

func (c *monitoredWriterConn) Ping(ctx context.Context) error {
	if pinger, ok := c.Conn.(driver.Pinger); ok {
		return pinger.Ping(ctx)
	}
	return nil
}

func (c *monitoredWriterConn) ResetSession(ctx context.Context) error {
	if resetter, ok := c.Conn.(driver.SessionResetter); ok {
		return resetter.ResetSession(ctx)
	}
	return nil
}

func (c *monitoredWriterConn) IsValid() bool {
	if validator, ok := c.Conn.(driver.Validator); ok {
		return validator.IsValid()
	}
	return true
}

func (c *monitoredWriterConn) CheckNamedValue(value *driver.NamedValue) error {
	if checker, ok := c.Conn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

func (op *sqliteWriteOp) recordTxQuery(query string, dur time.Duration) {
	if op.firstQuery == "" {
		op.firstQuery = query
	}
	if dur >= op.slowestDur {
		op.slowestDur = dur
		op.slowestQuery = query
	}
}

func (op *sqliteWriteOp) summaryQuery() string {
	if op.slowestQuery != "" {
		return op.slowestQuery
	}
	if op.firstQuery != "" {
		return op.firstQuery
	}
	return op.query
}

type monitoredDriverTx struct {
	conn    *monitoredWriterConn
	tx      driver.Tx
	monitor *sqliteWriteMonitor
	op      *sqliteWriteOp
	done    atomic.Bool
}

func (t *monitoredDriverTx) Commit() error {
	if t.conn != nil && t.conn.activeTx == t.op {
		t.conn.activeTx = nil
	}
	err := t.tx.Commit()
	t.finish("commit", err)
	return err
}

func (t *monitoredDriverTx) Rollback() error {
	if t.conn != nil && t.conn.activeTx == t.op {
		t.conn.activeTx = nil
	}
	err := t.tx.Rollback()
	t.finish("rollback", err)
	return err
}

func (t *monitoredDriverTx) finish(outcome string, err error) {
	if !t.done.CompareAndSwap(false, true) || t.monitor == nil || t.op == nil {
		return
	}
	finished := time.Now()
	wait := t.op.acquired.Sub(t.op.started)
	hold := finished.Sub(t.op.acquired)
	total := wait + hold
	if !t.monitor.isSlow(total) {
		return
	}
	if err != nil {
		outcome = "error"
	}
	t.monitor.logSlow(t.op.kind, outcome, wait, hold, total, t.op.summaryQuery())
}

type monitoredDriverRows struct {
	driver.Rows
	monitor *sqliteWriteMonitor
	op      *sqliteWriteOp
	closed  atomic.Bool
}

func (r *monitoredDriverRows) Close() error {
	err := r.Rows.Close()
	if !r.closed.CompareAndSwap(false, true) || r.monitor == nil || r.op == nil {
		return err
	}
	finished := time.Now()
	wait := r.op.acquired.Sub(r.op.started)
	hold := finished.Sub(r.op.acquired)
	total := wait + hold
	if !r.monitor.isSlow(total) {
		return err
	}
	outcome := "commit"
	if err != nil {
		outcome = "error"
	}
	r.monitor.logSlow(r.op.kind, outcome, wait, hold, total, r.op.query)
	return err
}

// slowSQLiteWriteCaller resolves the direct business caller outside
// sqlite_pools.go, sqlite_write_monitor.go, database/sql and runtime.
// It is invoked only after a write exceeds the slow threshold.
func slowSQLiteWriteCaller() string {
	for skip := 2; skip < 32; skip++ {
		pc, file, line, ok := runtime.Caller(skip)
		if !ok {
			break
		}
		base := filepath.Base(file)
		if base == "sqlite_pools.go" || base == "sqlite_write_monitor.go" || base == "sql_observer.go" {
			continue
		}
		fn := runtime.FuncForPC(pc)
		name := ""
		if fn != nil {
			name = fn.Name()
			if strings.HasPrefix(name, "database/sql.") || strings.HasPrefix(name, "runtime.") {
				continue
			}
			name = strings.TrimPrefix(name, "github.com/ChinaKai/AHA2/")
		}
		if name != "" {
			return fmt.Sprintf("%s (%s:%d)", name, base, line)
		}
		return fmt.Sprintf("%s:%d", base, line)
	}
	return "unknown"
}

// sanitizeSQLiteQueryTag returns only an allowlisted SQL verb and, where
// unambiguous, the target identifier (table/index name). Literals, comments,
// predicates and bound arguments are never copied into logs.
func sanitizeSQLiteQueryTag(query string) string {
	scanner := sqlTagScanner{src: query}
	verb := strings.ToUpper(scanner.nextIdent())
	if verb == "" {
		return ""
	}
	switch verb {
	case "INSERT", "REPLACE":
		tok := strings.ToUpper(scanner.nextIdent())
		if tok == "OR" {
			_ = scanner.nextIdent() // ABORT/FAIL/IGNORE/REPLACE/ROLLBACK
			tok = strings.ToUpper(scanner.nextIdent())
		}
		if tok == "INTO" {
			if target := scanner.nextIdent(); target != "" {
				return verb + " " + target
			}
		}
		return verb
	case "UPDATE":
		tok := scanner.nextIdent()
		if strings.EqualFold(tok, "OR") {
			_ = scanner.nextIdent()
			tok = scanner.nextIdent()
		}
		if tok != "" {
			return "UPDATE " + tok
		}
		return "UPDATE"
	case "DELETE":
		tok := strings.ToUpper(scanner.nextIdent())
		if tok == "FROM" {
			if target := scanner.nextIdent(); target != "" {
				return "DELETE " + target
			}
		}
		return "DELETE"
	case "SELECT":
		if target := scanner.findTableAfterKeyword("FROM"); target != "" {
			return "SELECT " + target
		}
		return "SELECT"
	case "WITH":
		return "WITH"
	case "CREATE", "ALTER", "DROP":
		return verb
	case "PRAGMA", "VACUUM", "ANALYZE", "REINDEX", "BEGIN", "COMMIT", "ROLLBACK", "SAVEPOINT", "RELEASE":
		return verb
	default:
		return "OTHER"
	}
}

type sqlTagScanner struct {
	src string
	pos int
}

func (s *sqlTagScanner) skipSpaceAndComments() {
	for s.pos < len(s.src) {
		ch := s.src[s.pos]
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			s.pos++
			continue
		}
		if ch == '-' && s.pos+1 < len(s.src) && s.src[s.pos+1] == '-' {
			s.pos += 2
			for s.pos < len(s.src) && s.src[s.pos] != '\n' {
				s.pos++
			}
			continue
		}
		if ch == '/' && s.pos+1 < len(s.src) && s.src[s.pos+1] == '*' {
			s.pos += 2
			for s.pos+1 < len(s.src) && (s.src[s.pos] != '*' || s.src[s.pos+1] != '/') {
				s.pos++
			}
			if s.pos+1 < len(s.src) {
				s.pos += 2
			}
			continue
		}
		break
	}
}

func (s *sqlTagScanner) nextIdent() string {
	s.skipSpaceAndComments()
	if s.pos >= len(s.src) {
		return ""
	}
	start := s.pos
	if !isSQLIdentStart(s.src[s.pos]) {
		return ""
	}
	s.pos++
	for s.pos < len(s.src) && isSQLIdentContinue(s.src[s.pos]) {
		s.pos++
	}
	ident := s.src[start:s.pos]
	if len(ident) > 64 {
		return ident[:64]
	}
	return ident
}

// findTableAfterKeyword scans forward while safely skipping string literals and
// comments until it encounters keyword (e.g. FROM) at top-level depth.
func (s *sqlTagScanner) findTableAfterKeyword(keyword string) string {
	depth := 0
	for s.pos < len(s.src) {
		s.skipSpaceAndComments()
		if s.pos >= len(s.src) {
			return ""
		}
		ch := s.src[s.pos]
		switch ch {
		case '\'', '"', '`':
			quote := ch
			s.pos++
			for s.pos < len(s.src) {
				if s.src[s.pos] == quote {
					s.pos++
					if s.pos < len(s.src) && s.src[s.pos] == quote {
						s.pos++
						continue
					}
					break
				}
				s.pos++
			}
		case '(':
			depth++
			s.pos++
		case ')':
			if depth > 0 {
				depth--
			}
			s.pos++
		default:
			if isSQLIdentStart(ch) {
				ident := s.nextIdent()
				if depth == 0 && strings.EqualFold(ident, keyword) {
					return s.nextIdent()
				}
			} else {
				s.pos++
			}
		}
	}
	return ""
}

func isSQLIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isSQLIdentContinue(b byte) bool {
	return isSQLIdentStart(b) || (b >= '0' && b <= '9')
}
