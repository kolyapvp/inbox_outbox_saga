//go:build integration

package pgxstore_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/kolyapvp/inbox_outbox_saga/pkg/inbox"
	inboxpgx "github.com/kolyapvp/inbox_outbox_saga/pkg/inbox/pgxstore"
	outboxpgx "github.com/kolyapvp/inbox_outbox_saga/pkg/outbox/pgxstore"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func openInboxTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL is not set; skipping PostgreSQL integration test")
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := pool.Ping(t.Context()); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}
	if _, err := pool.Exec(t.Context(), "TRUNCATE TABLE inbox_events"); err != nil {
		t.Fatalf("truncate inbox_events: %v", err)
	}
	return pool
}

func TestStore_ProcessorDeduplicationAndPerConsumerIsolation(t *testing.T) {
	pool := openInboxTestPool(t)
	txManager := outboxpgx.NewTxManager(pool)
	store := inboxpgx.NewStore(pool)
	ctx := t.Context()

	eventID := uuid.NewString()
	corrID := uuid.NewString()
	ev := inbox.Event{
		EventID:       eventID,
		EventType:     "OrderCreated",
		CorrelationID: corrID,
	}

	paymentProc := inbox.NewProcessor(txManager, store, "payment-service")
	ticketProc := inbox.NewProcessor(txManager, store, "ticket-service")

	// 1. Handler failure rolls back inbox insert so a subsequent retry still executes.
	boom := errors.New("temporary downstream failure")
	processed, err := paymentProc.Process(ctx, ev, func(context.Context) error {
		return boom
	})
	if !errors.Is(err, boom) || processed {
		t.Fatalf("expected rollback on handler error: processed=%v err=%v", processed, err)
	}

	// 2. Retry succeeds and commits inbox record.
	var paymentCalls atomic.Int32
	processed, err = paymentProc.Process(ctx, ev, func(context.Context) error {
		paymentCalls.Add(1)
		return nil
	})
	if err != nil || !processed {
		t.Fatalf("first valid attempt failed: processed=%v err=%v", processed, err)
	}

	// 3. Duplicate delivery for payment-service is skipped.
	processed, err = paymentProc.Process(ctx, ev, func(context.Context) error {
		paymentCalls.Add(1)
		return nil
	})
	if err != nil || processed {
		t.Fatalf("duplicate delivery should be skipped: processed=%v err=%v", processed, err)
	}
	if paymentCalls.Load() != 1 {
		t.Fatalf("payment handler called %d times, want 1", paymentCalls.Load())
	}

	// 4. Different consumer (ticket-service) processes the same event_id independently.
	processed, err = ticketProc.Process(ctx, ev, func(context.Context) error {
		return nil
	})
	if err != nil || !processed {
		t.Fatalf("independent consumer failed: processed=%v err=%v", processed, err)
	}

	records, err := store.ListByCorrelationID(ctx, corrID)
	if err != nil {
		t.Fatalf("ListByCorrelationID: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 inbox records for correlation %s, got %d", corrID, len(records))
	}
}

func TestStore_ConcurrentDuplicateDelivery(t *testing.T) {
	pool := openInboxTestPool(t)
	txManager := outboxpgx.NewTxManager(pool)
	store := inboxpgx.NewStore(pool)
	ctx := t.Context()

	proc := inbox.NewProcessor(txManager, store, "order-service")
	ev := inbox.Event{
		EventID:       uuid.NewString(),
		EventType:     "TicketIssued",
		CorrelationID: uuid.NewString(),
	}

	var calls atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, procErr := proc.Process(ctx, ev, func(context.Context) error {
				calls.Add(1)
				return nil
			})
			if procErr != nil {
				t.Errorf("concurrent Process returned error: %v", procErr)
			}
		})
	}
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("handler executed %d times under 8 concurrent duplicates, want 1", calls.Load())
	}
}
