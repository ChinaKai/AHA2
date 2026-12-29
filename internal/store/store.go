package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/hardwareio"
	sqlite "modernc.org/sqlite"
)

// sqliteConnectionOptions are applied to every connection created by
// database/sql, not just the first one:
//
//   - busy_timeout makes writes wait for SQLite's single writer instead of
//     failing immediately when another connection (for example the dedicated
//     sync worker connection) is committing.
//   - foreign_keys must be set per connection; the PRAGMA in the initial schema
//     only covers the connection that ran the migration.
//   - _txlock=immediate starts write transactions with BEGIN IMMEDIATE. A
//     read-modify-write transaction must take the write lock before reading:
//     with the default deferred BEGIN, a read snapshot upgraded after another
//     connection committed fails with SQLITE_BUSY_SNAPSHOT without consulting
//     busy_timeout. database/sql read-only transactions still use deferred
//     BEGIN (the driver skips _txlock for ReadOnly).
//   - cache_size gives each connection a 16 MiB page cache instead of
//     SQLite's 2 MiB default (see sqliteCacheSizeKiB).
//
// All pools that open the same database file use the same options so the file
// is never reopened with inconsistent connection pragmas. journal_mode=WAL is
// persisted in the database file by the initial schema; it is not a per
// connection setting.
const sqliteConnectionOptions = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=cache_size(-" + sqliteCacheSizeKiB + ")&_txlock=immediate"

// sqliteCacheSizeKiB is the page cache limit of one connection (a negative
// cache_size counts KiB). The default 2 MiB holds about 500 pages of 4 KiB, so
// an index walk over a few thousand pages is read from the file again on
// every request; 16 MiB keeps it. The cache fills on demand up to this limit.
//
// One served database has six connections: the writer (1), the web read pool
// (webPoolConnections, 4) and the sync read pool (syncPoolConnections, 1). The
// page caches together stay under 6 x 16 MiB = 96 MiB, small next to a 14 GiB
// host. Two limits remain: a commit by another connection empties a WAL
// reader's cache, and overflow pages (long text such as prompt snapshots) are
// read directly from the file without passing through this cache.
const sqliteCacheSizeKiB = "16384"

// Web reads use WAL snapshots on a pool reserved for readers. In-process
// writes queue separately on one connection before entering SQLite.
const webPoolConnections = 4

// Scheduled sync has its own read connection for long export snapshots.
const syncPoolConnections = 1

type Store struct {
	db      *sqlitePools
	dataDir string
	path    string

	statusMu             sync.RWMutex
	statusListener       TaskStatusListener
	releaseTaskResources TaskResourceReleaser

	// legacyRootsMu guards the optional eager legacy knowledge-root gate. The
	// app wires it from the live vault switch; a nil guard keeps the historical
	// always-create behavior for tests and non-vault callers.
	legacyRootsMu   sync.RWMutex
	legacyRootsGate func(projectID string) bool

	databaseStats     databaseStatsCache
	usage             taskUsageCache
	conversationReads conversationReadQueue

	// hardwareIO holds terminal IO in append-only files under
	// <data-dir>/hardware-io. The primary Store owns it; OpenSecondary shares
	// the same instance so there is only ever one sequence allocator.
	hardwareIO     *hardwareio.Store
	ownsHardwareIO bool
	hardwareIOTemp string

	// purgeProgress is the in-memory snapshot served while a manual B/C
	// cleanup is still running. It is never persisted; a restart clears it.
	purgeProgress purgeProgressTracker

	// petWorkSeq orders the pet's work observations. OpenSecondary shares
	// it, so there is one allocator per database.
	petWorkSeq *petWorkSeqAllocator
}

// SetLegacyKnowledgeRootsGuard installs the predicate that decides whether
// eager legacy knowledge-root creation should run for a project. It is called
// on every project creation, so the predicate must consult the live vault
// switch rather than a value captured at startup.
func (s *Store) SetLegacyKnowledgeRootsGuard(guard func(projectID string) bool) {
	if s == nil {
		return
	}
	s.legacyRootsMu.Lock()
	s.legacyRootsGate = guard
	s.legacyRootsMu.Unlock()
}

func (s *Store) legacyKnowledgeRootsEnabled(projectID string) bool {
	s.legacyRootsMu.RLock()
	guard := s.legacyRootsGate
	s.legacyRootsMu.RUnlock()
	return guard == nil || guard(projectID)
}

func (s *Store) DataDir() string {
	if s == nil {
		return ""
	}
	return s.dataDir
}

func Open(ctx context.Context, path string) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("database path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}
	monitor := newSQLiteWriteMonitor()
	writer, err := openSQLiteWriterPool(path, monitor)
	if err != nil {
		return nil, err
	}
	result := &Store{db: &sqlitePools{reader: writer, writer: writer, writeMonitor: monitor}, dataDir: filepath.Dir(path), path: path, petWorkSeq: &petWorkSeqAllocator{}}
	if err := result.migrate(ctx); err != nil {
		writer.Close()
		return nil, err
	}
	monitor.enableDefault()
	if !isMemoryDatabase(path) {
		writer.SetMaxOpenConns(1)
		writer.SetMaxIdleConns(1)
		reader, err := openSQLitePool(sqliteQueryOnly(path), webPoolConnections)
		if err != nil {
			writer.Close()
			return nil, err
		}
		result.db.reader, result.db.ownsWriter = reader, true
	}
	if err := result.openHardwareIO(); err != nil {
		result.db.Close()
		return nil, err
	}
	return result, nil
}

// OpenReadOnly opens an existing database for inspection without migrations or
// initialization of other stores.
func OpenReadOnly(ctx context.Context, path string) (*Store, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(absolute), RawQuery: "mode=ro"}
	if !strings.HasPrefix(dsn.Path, "/") {
		dsn.Path = "/" + dsn.Path
	}
	db, err := openSQLitePool(dsn.String(), 1)
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: &sqlitePools{reader: db, writer: db}, dataDir: filepath.Dir(absolute), path: absolute, petWorkSeq: &petWorkSeqAllocator{}}, nil
}

func openSQLiteWriterPool(path string, monitor *sqliteWriteMonitor) (*sql.DB, error) {
	dsn := sqliteDSN(path)
	connector, err := sqlite.NewConnector(dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite connector: %w", err)
	}
	var wrapped driver.Connector = connector
	if observer := sqlQueryObserver.Load(); observer != nil {
		wrapped = observedConnector{Connector: wrapped, observe: *observer}
	}
	if monitor != nil {
		wrapped = monitoredWriterConnector{Connector: wrapped, monitor: monitor}
	}
	db := sql.OpenDB(wrapped)
	maxConnections := webPoolConnections
	if isMemoryDatabase(path) || maxConnections < 1 {
		maxConnections = 1
	}
	db.SetMaxOpenConns(maxConnections)
	db.SetMaxIdleConns(maxConnections)
	return db, nil
}

func openSQLiteDB(path string) (*sql.DB, error) {
	return openSQLitePool(path, webPoolConnections)
}

func openSQLitePool(path string, maxConnections int) (*sql.DB, error) {
	dsn := sqliteDSN(path)
	var db *sql.DB
	if observer := sqlQueryObserver.Load(); observer != nil {
		connector, err := sqlite.NewConnector(dsn)
		if err != nil {
			return nil, fmt.Errorf("open sqlite connector: %w", err)
		}
		db = sql.OpenDB(observedConnector{Connector: connector, observe: *observer})
	} else {
		var err error
		db, err = sql.Open("sqlite", dsn)
		if err != nil {
			return nil, fmt.Errorf("open sqlite: %w", err)
		}
	}
	if isMemoryDatabase(path) || maxConnections < 1 {
		maxConnections = 1
	}
	db.SetMaxOpenConns(maxConnections)
	db.SetMaxIdleConns(maxConnections)
	return db, nil
}

func sqliteDSN(path string) string {
	return appendSQLiteOptions(path, sqliteConnectionOptions)
}

func sqliteQueryOnly(path string) string {
	return appendSQLiteOptions(path, "_pragma=query_only(1)")
}

func appendSQLiteOptions(path, options string) string {
	if strings.ContainsRune(path, '?') {
		return path + "&" + options
	}
	return path + "?" + options
}

// OpenSecondary reserves a read pool for sync over the same WAL file. It
// shares the primary writer so sync mutations queue with other local writes.
// Close the secondary before closing its primary Store.
func (s *Store) OpenSecondary(ctx context.Context) (*Store, error) {
	if s == nil || s.path == "" {
		return nil, errors.New("secondary store requires an open file-backed database")
	}
	if isMemoryDatabase(s.path) {
		return nil, errors.New("secondary store requires a file-backed database")
	}
	db, err := openSQLitePool(sqliteQueryOnly(s.path), syncPoolConnections)
	if err != nil {
		return nil, err
	}
	secondary := &Store{db: &sqlitePools{reader: db, writer: s.db.writer, writeMonitor: s.db.writeMonitor}, dataDir: s.dataDir, path: s.path, hardwareIO: s.hardwareIO, petWorkSeq: s.petWorkSeq}
	var journal string
	var foreignKeys, busyTimeout int
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journal); err != nil {
		db.Close()
		return nil, fmt.Errorf("read secondary journal_mode: %w", err)
	}
	if !strings.EqualFold(journal, "wal") {
		db.Close()
		return nil, fmt.Errorf("secondary connection requires WAL, database is in %q mode", journal)
	}
	if err := db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
		db.Close()
		return nil, fmt.Errorf("read secondary foreign_keys: %w", err)
	}
	if foreignKeys != 1 {
		db.Close()
		return nil, errors.New("secondary connection did not enable foreign_keys")
	}
	if err := db.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil {
		db.Close()
		return nil, fmt.Errorf("read secondary busy_timeout: %w", err)
	}
	if busyTimeout < 5000 {
		db.Close()
		return nil, fmt.Errorf("secondary connection busy_timeout is %dms, want at least 5000ms", busyTimeout)
	}
	return secondary, nil
}

func isMemoryDatabase(path string) bool {
	return path == ":memory:" ||
		strings.HasPrefix(path, "file::memory:") ||
		strings.Contains(path, "mode=memory")
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	s.conversationReads.close()
	hardwareErr := s.closeHardwareIO()
	return errors.Join(s.db.Close(), hardwareErr)
}

// PoolStats reports cumulative read-pool counters for this Store. These
// counters include concurrent requests and exclude time inside SQLite.
func (s *Store) PoolStats() sql.DBStats {
	if s == nil || s.db == nil {
		return sql.DBStats{}
	}
	return s.db.reader.Stats()
}

// ErrDatabaseUnavailable identifies a failed database operation whose cause
// must not be interpreted as absent data or rejected credentials.
var ErrDatabaseUnavailable = errors.New("database unavailable")

func IsDatabaseUnavailable(err error) bool {
	if errors.Is(err, ErrDatabaseUnavailable) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, sql.ErrConnDone) || errors.Is(err, driver.ErrBadConn) {
		return true
	}
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		switch sqliteErr.Code() & 0xff {
		case 5, 6, 10, 13, 14, 15: // BUSY, LOCKED, IOERR, FULL, CANTOPEN, PROTOCOL
			return true
		}
	}
	return false
}

// IsSQLiteBusy reports whether err is a SQLite busy/locked result, including
// the extended result codes (for example SQLITE_BUSY_SNAPSHOT).
func IsSQLiteBusy(err error) bool {
	if err == nil {
		return false
	}
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		switch sqliteErr.Code() & 0xff {
		case 5: // SQLITE_BUSY
			return true
		case 6: // SQLITE_LOCKED
			return true
		}
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "sqlite_busy") ||
		strings.Contains(message, "database is locked") ||
		strings.Contains(message, "database table is locked")
}

// RetryBusy retries fn while it fails with a SQLite busy/locked error. It is
// intended for background work (the sync worker) whose writes may briefly
// contend with the Web pool's writer. Context cancellation stops the wait and
// returns the last error.
func RetryBusy(ctx context.Context, attempts int, base time.Duration, onRetry func(attempt int, err error), fn func(context.Context) error) error {
	if attempts < 1 {
		attempts = 1
	}
	if base <= 0 {
		base = 100 * time.Millisecond
	}
	var err error
	for attempt := 1; attempt <= attempts; attempt++ {
		err = fn(ctx)
		if err == nil || !IsSQLiteBusy(err) {
			return err
		}
		if attempt == attempts {
			break
		}
		if onRetry != nil {
			onRetry(attempt, err)
		}
		delay := base * time.Duration(1<<(attempt-1))
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
	}
	return err
}

func encodeJSON(value any) string {
	if value == nil {
		return "{}"
	}
	data, err := json.Marshal(value)
	if err != nil {
		return "{}"
	}
	return string(data)
}

func decodeJSON[T any](value string, fallback T) T {
	if value == "" {
		return fallback
	}
	var result T
	if err := json.Unmarshal([]byte(value), &result); err != nil {
		return fallback
	}
	return result
}

func timeString(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func parseTime(value string) time.Time {
	if value == "" {
		return time.Time{}
	}
	result, _ := time.Parse(time.RFC3339Nano, value)
	return result
}

func unixMilli(value time.Time) int64 {
	if value.IsZero() {
		return 0
	}
	return value.UnixMilli()
}
