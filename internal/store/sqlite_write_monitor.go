package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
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

// knownSQLiteSchemaTables is the allowlist of schema table names permitted in
// slow-write query_tag logs. It is populated from databaseCatalog (whose
// completeness is enforced by TestDatabaseCatalogCoversSchemaOnce) plus SQLite
// system catalog tables, so arbitrary literals or aliases can never leak into
// structured logs.
var knownSQLiteSchemaTables = buildKnownSQLiteSchemaTables()

func buildKnownSQLiteSchemaTables() map[string]string {
	allowed := make(map[string]string, 128)
	for _, cat := range databaseCatalog {
		for _, table := range cat.tables {
			name := strings.ToLower(strings.TrimSpace(table))
			if name != "" {
				allowed[name] = name
			}
		}
	}
	for _, sys := range []string{
		"sqlite_master", "sqlite_schema", "sqlite_temp_master", "sqlite_temp_schema",
		"sqlite_stat1", "sqlite_stat4",
	} {
		allowed[sys] = sys
	}
	return allowed
}

func allowedSQLiteTableName(ident string) string {
	if ident == "" {
		return ""
	}
	return knownSQLiteSchemaTables[strings.ToLower(ident)]
}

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
	iterErr atomic.Bool
}

func (r *monitoredDriverRows) Next(dest []driver.Value) error {
	err := r.Rows.Next(dest)
	if err != nil && !errors.Is(err, io.EOF) {
		r.iterErr.Store(true)
	}
	return err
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
	if err != nil || r.iterErr.Load() {
		outcome = "error"
	}
	r.monitor.logSlow(r.op.kind, outcome, wait, hold, total, r.op.query)
	return err
}

func (r *monitoredDriverRows) HasNextResultSet() bool {
	if next, ok := r.Rows.(driver.RowsNextResultSet); ok {
		return next.HasNextResultSet()
	}
	return false
}

func (r *monitoredDriverRows) NextResultSet() error {
	if next, ok := r.Rows.(driver.RowsNextResultSet); ok {
		err := next.NextResultSet()
		if err != nil && !errors.Is(err, io.EOF) {
			r.iterErr.Store(true)
		}
		return err
	}
	return io.EOF
}

func (r *monitoredDriverRows) ColumnTypeScanType(index int) reflect.Type {
	if typed, ok := r.Rows.(driver.RowsColumnTypeScanType); ok {
		return typed.ColumnTypeScanType(index)
	}
	return reflect.TypeFor[any]()
}

func (r *monitoredDriverRows) ColumnTypeDatabaseTypeName(index int) string {
	if typed, ok := r.Rows.(driver.RowsColumnTypeDatabaseTypeName); ok {
		return typed.ColumnTypeDatabaseTypeName(index)
	}
	return ""
}

func (r *monitoredDriverRows) ColumnTypeLength(index int) (int64, bool) {
	if typed, ok := r.Rows.(driver.RowsColumnTypeLength); ok {
		return typed.ColumnTypeLength(index)
	}
	return 0, false
}

func (r *monitoredDriverRows) ColumnTypeNullable(index int) (bool, bool) {
	if typed, ok := r.Rows.(driver.RowsColumnTypeNullable); ok {
		return typed.ColumnTypeNullable(index)
	}
	return false, false
}

func (r *monitoredDriverRows) ColumnTypePrecisionScale(index int) (int64, int64, bool) {
	if typed, ok := r.Rows.(driver.RowsColumnTypePrecisionScale); ok {
		return typed.ColumnTypePrecisionScale(index)
	}
	return 0, 0, false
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

// sanitizeSQLiteQueryTag returns only an allowlisted SQL verb and, when
// unambiguously parsed and present in knownSQLiteSchemaTables, the canonical
// schema table name. Literals, comments, bracketed/quoted aliases, malformed
// syntax, and non-schema identifiers are never copied into logs.
func sanitizeSQLiteQueryTag(query string) string {
	scanner := sqlTagScanner{src: query}
	verb := strings.ToUpper(scanner.nextBareIdent())
	if verb == "" || scanner.malformed {
		return ""
	}
	switch verb {
	case "INSERT", "REPLACE":
		tok := strings.ToUpper(scanner.nextBareIdent())
		if tok == "OR" {
			_ = scanner.nextBareIdent() // ABORT/FAIL/IGNORE/REPLACE/ROLLBACK
			tok = strings.ToUpper(scanner.nextBareIdent())
		}
		if !scanner.malformed && tok == "INTO" {
			if target := scanner.nextAllowedTable(); target != "" {
				return verb + " " + target
			}
		}
		return verb
	case "UPDATE":
		posBefore := scanner.pos
		tok := scanner.nextBareIdent()
		if !scanner.malformed && strings.EqualFold(tok, "OR") {
			_ = scanner.nextBareIdent()
		} else {
			scanner.pos = posBefore
		}
		if !scanner.malformed {
			if target := scanner.nextAllowedTable(); target != "" {
				return "UPDATE " + target
			}
		}
		return "UPDATE"
	case "DELETE":
		tok := strings.ToUpper(scanner.nextBareIdent())
		if !scanner.malformed && tok == "FROM" {
			if target := scanner.nextAllowedTable(); target != "" {
				return "DELETE " + target
			}
		}
		return "DELETE"
	case "SELECT":
		if target := scanner.findAllowedTableAfterKeyword("FROM"); target != "" {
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
	src       string
	pos       int
	malformed bool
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
			closed := false
			for s.pos+1 < len(s.src) {
				if s.src[s.pos] == '*' && s.src[s.pos+1] == '/' {
					s.pos += 2
					closed = true
					break
				}
				s.pos++
			}
			if !closed {
				s.pos = len(s.src)
				s.malformed = true
				return
			}
			continue
		}
		break
	}
}

func (s *sqlTagScanner) skipQuoted(quote byte) {
	s.pos++ // skip opening delimiter
	if quote == '[' {
		for s.pos < len(s.src) {
			if s.src[s.pos] == ']' {
				s.pos++
				return
			}
			s.pos++
		}
		s.malformed = true
		return
	}
	for s.pos < len(s.src) {
		if s.src[s.pos] == quote {
			s.pos++
			if s.pos < len(s.src) && s.src[s.pos] == quote {
				s.pos++
				continue
			}
			return
		}
		s.pos++
	}
	s.malformed = true
}

func (s *sqlTagScanner) nextBareIdent() string {
	s.skipSpaceAndComments()
	if s.malformed || s.pos >= len(s.src) {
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

// nextIdentifier reads either a bare identifier or a single quoted/bracketed
// SQLite identifier ("tbl", `tbl`, [tbl]). Unclosed delimiters mark malformed.
func (s *sqlTagScanner) nextIdentifier() string {
	s.skipSpaceAndComments()
	if s.malformed || s.pos >= len(s.src) {
		return ""
	}
	ch := s.src[s.pos]
	switch ch {
	case '"', '`':
		s.pos++
		var b strings.Builder
		for s.pos < len(s.src) {
			if s.src[s.pos] == ch {
				s.pos++
				if s.pos < len(s.src) && s.src[s.pos] == ch {
					b.WriteByte(ch)
					s.pos++
					continue
				}
				return b.String()
			}
			if b.Len() < 64 {
				b.WriteByte(s.src[s.pos])
			}
			s.pos++
		}
		s.malformed = true
		return ""
	case '[':
		s.pos++
		start := s.pos
		for s.pos < len(s.src) {
			if s.src[s.pos] == ']' {
				ident := s.src[start:s.pos]
				s.pos++
				return ident
			}
			s.pos++
		}
		s.malformed = true
		return ""
	default:
		return s.nextBareIdent()
	}
}

// nextAllowedTable reads a table name (handling optional schema prefix like
// main.tasks) and returns its canonical name only if it is in the schema
// allowlist and no malformed syntax was encountered.
func (s *sqlTagScanner) nextAllowedTable() string {
	first := s.nextIdentifier()
	if s.malformed || first == "" {
		return ""
	}
	s.skipSpaceAndComments()
	if s.malformed {
		return ""
	}
	if s.pos < len(s.src) && s.src[s.pos] == '.' {
		s.pos++
		second := s.nextIdentifier()
		if s.malformed || second == "" {
			return ""
		}
		return allowedSQLiteTableName(second)
	}
	return allowedSQLiteTableName(first)
}

// findAllowedTableAfterKeyword scans forward while skipping SQLite string
// literals, quoted/bracketed identifiers, and comments until it encounters
// keyword (e.g. FROM) at top-level depth. Any unclosed delimiter aborts and
// returns "".
func (s *sqlTagScanner) findAllowedTableAfterKeyword(keyword string) string {
	depth := 0
	for s.pos < len(s.src) {
		s.skipSpaceAndComments()
		if s.malformed || s.pos >= len(s.src) {
			return ""
		}
		ch := s.src[s.pos]
		switch ch {
		case '\'', '"', '`', '[':
			s.skipQuoted(ch)
			if s.malformed {
				return ""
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
				ident := s.nextBareIdent()
				if depth == 0 && strings.EqualFold(ident, keyword) {
					return s.nextAllowedTable()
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
