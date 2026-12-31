// Package pgxstore provides a PostgreSQL (pgx/v5) implementation of inbox.Store.
package pgxstore

import (
	"context"
	"fmt"

	"github.com/kolyapvp/inbox_outbox_saga/pkg/inbox"
	outboxpgx "github.com/kolyapvp/inbox_outbox_saga/pkg/outbox/pgxstore"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store implements inbox.Store using PostgreSQL ON CONFLICT DO NOTHING deduplication.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore creates a PostgreSQL inbox store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

type execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

func (s *Store) execer(ctx context.Context) execer {
	if tx := outboxpgx.TxFromContext(ctx); tx != nil {
		return tx
	}
	return s.pool
}

// RecordIfNew inserts an inbox deduplication record using the active transaction
// from ctx (if any) and returns true only if the record did not already exist.
func (s *Store) RecordIfNew(ctx context.Context, ev inbox.Event) (bool, error) {
	const query = `
		INSERT INTO inbox_events (consumer, event_id, event_type, correlation_id, processed_at)
		VALUES ($1, $2, $3, $4, NOW())
		ON CONFLICT (consumer, event_id) DO NOTHING
	`

	tag, err := s.execer(ctx).Exec(ctx, query,
		ev.Consumer,
		ev.EventID,
		ev.EventType,
		nullIfEmpty(ev.CorrelationID),
	)
	if err != nil {
		return false, fmt.Errorf("insert inbox event: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// ListByCorrelationID returns all inbox records for a saga correlation ID.
func (s *Store) ListByCorrelationID(ctx context.Context, correlationID string) ([]*inbox.Event, error) {
	const query = `
		SELECT consumer, event_id, event_type, COALESCE(correlation_id::text, ''), processed_at
		FROM inbox_events
		WHERE correlation_id = $1
		ORDER BY processed_at ASC
	`

	rows, err := s.pool.Query(ctx, query, nullIfEmpty(correlationID))
	if err != nil {
		return nil, fmt.Errorf("query inbox events: %w", err)
	}
	defer rows.Close()

	var events []*inbox.Event
	for rows.Next() {
		e := &inbox.Event{}
		if err := rows.Scan(&e.Consumer, &e.EventID, &e.EventType, &e.CorrelationID, &e.ProcessedAt); err != nil {
			return nil, fmt.Errorf("scan inbox event: %w", err)
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate inbox rows: %w", err)
	}

	return events, nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
