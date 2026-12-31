// Package pgxstore provides a PostgreSQL (pgx/v5) implementation of the
// transactional outbox store and transaction context propagation helpers.
package pgxstore

import (
	"context"
	"fmt"
	"time"

	"github.com/kolyapvp/inbox_outbox_saga/pkg/outbox"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type txContextKey struct{}

// WithTx returns a child context carrying tx so repositories can transparently
// participate in an active database transaction.
func WithTx(ctx context.Context, tx pgx.Tx) context.Context {
	return context.WithValue(ctx, txContextKey{}, tx)
}

// TxFromContext extracts a pgx.Tx stored via WithTx, or nil if none is present.
func TxFromContext(ctx context.Context) pgx.Tx {
	if tx, ok := ctx.Value(txContextKey{}).(pgx.Tx); ok {
		return tx
	}
	return nil
}

// Transactor executes a callback inside a single database transaction.
type Transactor interface {
	WithinTransaction(ctx context.Context, fn func(ctx context.Context) error) error
}

// TxManager manages pgxpool transactions with safe rollback and commit error propagation.
type TxManager struct {
	pool *pgxpool.Pool
}

// NewTxManager creates a TxManager backed by pool.
func NewTxManager(pool *pgxpool.Pool) *TxManager {
	return &TxManager{pool: pool}
}

// WithinTransaction runs fn inside a PostgreSQL transaction, injecting the tx
// into the context passed to fn. On panic or error, the transaction is rolled
// back; otherwise Commit is called and its error (if any) is returned.
func (tm *TxManager) WithinTransaction(ctx context.Context, fn func(ctx context.Context) error) (err error) {
	tx, err := tm.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}

	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback(ctx)
			panic(p)
		}
		if err != nil {
			_ = tx.Rollback(ctx)
			return
		}
		if commitErr := tx.Commit(ctx); commitErr != nil {
			err = fmt.Errorf("commit transaction: %w", commitErr)
		}
	}()

	err = fn(WithTx(ctx, tx))
	return err
}

// Store implements outbox.Store and outbox.StuckReclaimer using PostgreSQL
// FOR UPDATE SKIP LOCKED semantics.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore creates a PostgreSQL outbox store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

type execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

func (s *Store) execer(ctx context.Context) execer {
	if tx := TxFromContext(ctx); tx != nil {
		return tx
	}
	return s.pool
}

// Create inserts an outbox event, participating in any transaction present in ctx.
func (s *Store) Create(ctx context.Context, e *outbox.Event) error {
	const query = `
		INSERT INTO outbox (id, event_type, payload, status, correlation_id, causation_id, producer, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW())
	`

	status := e.Status
	if status == "" {
		status = outbox.StatusNew
	}
	createdAt := e.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}

	_, err := s.execer(ctx).Exec(ctx, query,
		e.ID,
		e.EventType,
		e.Payload,
		status,
		nullIfEmpty(e.CorrelationID),
		nullIfEmpty(e.CausationID),
		nullIfEmptyDefault(e.Producer, "unknown"),
		createdAt,
	)
	if err != nil {
		return fmt.Errorf("insert outbox event: %w", err)
	}
	return nil
}

// FetchBatch atomically claims up to limit events with status 'new' using
// FOR UPDATE SKIP LOCKED and transitions them to 'processing'.
func (s *Store) FetchBatch(ctx context.Context, limit int) ([]*outbox.Event, error) {
	if limit <= 0 {
		return nil, nil
	}

	const query = `
		WITH claimed_events AS (
			SELECT id
			FROM outbox
			WHERE status = 'new'
			ORDER BY created_at ASC
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE outbox
		SET status = 'processing', updated_at = NOW()
		WHERE id IN (SELECT id FROM claimed_events)
		RETURNING
			id,
			event_type,
			payload,
			status,
			COALESCE(correlation_id::text, ''),
			COALESCE(causation_id::text, ''),
			COALESCE(producer, 'unknown'),
			created_at,
			updated_at
	`

	rows, err := s.pool.Query(ctx, query, limit)
	if err != nil {
		return nil, fmt.Errorf("query outbox: %w", err)
	}
	defer rows.Close()

	var events []*outbox.Event
	for rows.Next() {
		e := &outbox.Event{}
		if err := rows.Scan(
			&e.ID, &e.EventType, &e.Payload, &e.Status,
			&e.CorrelationID, &e.CausationID, &e.Producer,
			&e.CreatedAt, &e.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan outbox event: %w", err)
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate outbox rows: %w", err)
	}

	return events, nil
}

// MarkProcessed transitions the given event IDs to 'processed'.
func (s *Store) MarkProcessed(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	const query = `
		UPDATE outbox
		SET status = 'processed', updated_at = NOW()
		WHERE id = ANY($1)
	`
	if _, err := s.pool.Exec(ctx, query, ids); err != nil {
		return fmt.Errorf("mark outbox processed: %w", err)
	}
	return nil
}

// MarkFailed returns failed event IDs back to 'new' for retry on the next poll.
func (s *Store) MarkFailed(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	const query = `
		UPDATE outbox
		SET status = 'new', updated_at = NOW()
		WHERE id = ANY($1)
	`
	if _, err := s.pool.Exec(ctx, query, ids); err != nil {
		return fmt.Errorf("mark outbox failed: %w", err)
	}
	return nil
}

// ReclaimStuck resets events stuck in 'processing' longer than olderThan back to 'new'.
func (s *Store) ReclaimStuck(ctx context.Context, olderThan time.Duration) (int64, error) {
	const query = `
		UPDATE outbox
		SET status = 'new', updated_at = NOW()
		WHERE status = 'processing'
		  AND updated_at < NOW() - ($1::bigint * INTERVAL '1 millisecond')
	`
	tag, err := s.pool.Exec(ctx, query, olderThan.Milliseconds())
	if err != nil {
		return 0, fmt.Errorf("reclaim stuck outbox events: %w", err)
	}
	return tag.RowsAffected(), nil
}

// ListByCorrelationID returns all outbox events associated with a saga correlation ID.
func (s *Store) ListByCorrelationID(ctx context.Context, correlationID string) ([]*outbox.Event, error) {
	const query = `
		SELECT
			id,
			event_type,
			payload,
			status,
			COALESCE(correlation_id::text, ''),
			COALESCE(causation_id::text, ''),
			COALESCE(producer, 'unknown'),
			created_at,
			updated_at
		FROM outbox
		WHERE correlation_id = $1
		ORDER BY created_at ASC
	`

	rows, err := s.pool.Query(ctx, query, nullIfEmpty(correlationID))
	if err != nil {
		return nil, fmt.Errorf("query outbox by correlation_id: %w", err)
	}
	defer rows.Close()

	var events []*outbox.Event
	for rows.Next() {
		e := &outbox.Event{}
		if err := rows.Scan(
			&e.ID, &e.EventType, &e.Payload, &e.Status,
			&e.CorrelationID, &e.CausationID, &e.Producer,
			&e.CreatedAt, &e.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan outbox event: %w", err)
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate outbox correlation rows: %w", err)
	}

	return events, nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullIfEmptyDefault(s, def string) any {
	if s == "" {
		return def
	}
	return s
}
