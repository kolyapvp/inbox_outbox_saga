package postgres

import (
	inboxpgx "github.com/kolyapvp/inbox_outbox_saga/pkg/inbox/pgxstore"

	"github.com/jackc/pgx/v5/pgxpool"
)

// InboxRepository aliases the reusable PostgreSQL inbox store.
type InboxRepository = inboxpgx.Store

// NewInboxRepository creates an InboxRepository backed by pool.
func NewInboxRepository(pool *pgxpool.Pool) *InboxRepository {
	return inboxpgx.NewStore(pool)
}
