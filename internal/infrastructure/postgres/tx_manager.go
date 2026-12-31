package postgres

import (
	"context"
	"errors"

	outboxpgx "github.com/kolyapvp/inbox_outbox_saga/pkg/outbox/pgxstore"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound is returned when a requested entity does not exist in PostgreSQL.
var ErrNotFound = errors.New("not found")

// Transactor executes a callback inside a single database transaction.
type Transactor = outboxpgx.Transactor

// TxManager manages PostgreSQL transactions with safe commit/rollback handling.
type TxManager = outboxpgx.TxManager

// NewTxManager creates a TxManager backed by pool.
func NewTxManager(pool *pgxpool.Pool) *TxManager {
	return outboxpgx.NewTxManager(pool)
}

// WithTx attaches tx to ctx using a collision-free context key.
func WithTx(ctx context.Context, tx pgx.Tx) context.Context {
	return outboxpgx.WithTx(ctx, tx)
}

// GetTx retrieves a transaction from ctx, or nil if none is active.
func GetTx(ctx context.Context) pgx.Tx {
	return outboxpgx.TxFromContext(ctx)
}
