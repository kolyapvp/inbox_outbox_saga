package postgres

import (
	outboxpgx "github.com/kolyapvp/inbox_outbox_saga/pkg/outbox/pgxstore"

	"github.com/jackc/pgx/v5/pgxpool"
)

// OutboxRepository aliases the reusable PostgreSQL outbox store.
type OutboxRepository = outboxpgx.Store

// NewOutboxRepository creates an OutboxRepository backed by pool.
func NewOutboxRepository(pool *pgxpool.Pool) *OutboxRepository {
	return outboxpgx.NewStore(pool)
}
