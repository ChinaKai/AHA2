package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Queries use the read pool. Operations that may mutate the database use the
// sole writer, including statements that return rows via RETURNING.
type sqlitePools struct {
	reader       *sql.DB
	writer       *sql.DB
	ownsWriter   bool
	writeMonitor *sqliteWriteMonitor
}

func (p *sqlitePools) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return p.reader.QueryContext(ctx, query, args...)
}

func (p *sqlitePools) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return p.reader.QueryRowContext(ctx, query, args...)
}

func (p *sqlitePools) Query(query string, args ...any) (*sql.Rows, error) {
	return p.reader.Query(query, args...)
}

func (p *sqlitePools) QueryRow(query string, args ...any) *sql.Row {
	return p.reader.QueryRow(query, args...)
}

func (p *sqlitePools) BeginTx(ctx context.Context, options *sql.TxOptions) (*sql.Tx, error) {
	if options != nil && options.ReadOnly {
		return p.reader.BeginTx(ctx, options)
	}
	if p.writeMonitor == nil {
		return p.writer.BeginTx(ctx, options)
	}
	op := &sqliteWriteOp{kind: sqliteWriteOpTx, started: time.Now()}
	tx, err := p.writer.BeginTx(withSQLiteWriteOp(ctx, op), options)
	if err != nil && !op.reported {
		total := time.Since(op.started)
		if p.writeMonitor.isSlow(total) {
			p.writeMonitor.logSlow(sqliteWriteOpTx, "error", total, 0, total, "")
		}
	}
	return tx, err
}

func (p *sqlitePools) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if p.writeMonitor == nil {
		return p.writer.ExecContext(ctx, query, args...)
	}
	op := &sqliteWriteOp{kind: sqliteWriteOpExec, started: time.Now(), query: query}
	res, err := p.writer.ExecContext(withSQLiteWriteOp(ctx, op), query, args...)
	if !op.reported {
		total := time.Since(op.started)
		if p.writeMonitor.isSlow(total) {
			outcome := "commit"
			if err != nil {
				outcome = "error"
			}
			p.writeMonitor.logSlow(sqliteWriteOpExec, outcome, total, 0, total, query)
		}
	}
	return res, err
}

func (p *sqlitePools) Exec(query string, args ...any) (sql.Result, error) {
	return p.ExecContext(context.Background(), query, args...)
}

func (p *sqlitePools) QueryRowWriteContext(ctx context.Context, query string, args ...any) *sql.Row {
	if p.writeMonitor == nil {
		return p.writer.QueryRowContext(ctx, query, args...)
	}
	op := &sqliteWriteOp{kind: sqliteWriteOpQueryRowWrite, started: time.Now(), query: query}
	row := p.writer.QueryRowContext(withSQLiteWriteOp(ctx, op), query, args...)
	if row.Err() != nil && !op.reported {
		total := time.Since(op.started)
		if p.writeMonitor.isSlow(total) {
			p.writeMonitor.logSlow(sqliteWriteOpQueryRowWrite, "error", total, 0, total, query)
		}
	}
	return row
}

func (p *sqlitePools) QueryWriteContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if p.writeMonitor == nil {
		return p.writer.QueryContext(ctx, query, args...)
	}
	op := &sqliteWriteOp{kind: sqliteWriteOpQueryWrite, started: time.Now(), query: query}
	rows, err := p.writer.QueryContext(withSQLiteWriteOp(ctx, op), query, args...)
	if err != nil && !op.reported {
		total := time.Since(op.started)
		if p.writeMonitor.isSlow(total) {
			p.writeMonitor.logSlow(sqliteWriteOpQueryWrite, "error", total, 0, total, query)
		}
	}
	return rows, err
}

// Conn gives maintenance callers a physical writer connection for operations
// with connection-scoped state.
func (p *sqlitePools) Conn(ctx context.Context) (*sql.Conn, error) {
	return p.writer.Conn(ctx)
}

func (p *sqlitePools) Close() error {
	err := p.reader.Close()
	if p.ownsWriter {
		err = errors.Join(err, p.writer.Close())
	}
	return err
}
