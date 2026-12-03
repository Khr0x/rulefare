package postgres

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Row is the subset of a query result that repositories need. It keeps pgx
// types inside this package.
type Row interface {
	Scan(dest ...any) error
}

// DB is the query adapter used by repositories in other platform packages.
// SQL stays in those packages; pgx does not leak into their imports.
type DB struct {
	pool *pgxpool.Pool
}

// NewDB wraps an existing pool. The caller owns the pool.
func NewDB(pool *pgxpool.Pool) *DB {
	return &DB{pool: pool}
}

// QueryRow runs a query expected to return at most one row.
func (db *DB) QueryRow(ctx context.Context, sql string, args ...any) Row {
	return db.pool.QueryRow(ctx, sql, args...)
}

// Exec runs a statement and returns the number of affected rows.
func (db *DB) Exec(ctx context.Context, sql string, args ...any) (int64, error) {
	tag, err := db.pool.Exec(ctx, sql, args...)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
