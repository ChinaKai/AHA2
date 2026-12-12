package store

import (
	"context"
	"database/sql"
	"errors"
)

// Queries use the read pool. Operations that may mutate the database use the
// sole writer, including statements that return rows via RETURNING.
type sqlitePools struct {
	reader     *sql.DB
	writer     *sql.DB
	ownsWriter bool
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
	return p.writer.BeginTx(ctx, options)
}

func (p *sqlitePools) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return p.writer.ExecContext(ctx, query, args...)
}

func (p *sqlitePools) Exec(query string, args ...any) (sql.Result, error) {
	return p.writer.Exec(query, args...)
}

func (p *sqlitePools) QueryRowWriteContext(ctx context.Context, query string, args ...any) *sql.Row {
	return p.writer.QueryRowContext(ctx, query, args...)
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
