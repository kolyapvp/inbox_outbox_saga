//go:build integration

package pgxstore_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/kolyapvp/inbox_outbox_saga/pkg/outbox"
	"github.com/kolyapvp/inbox_outbox_saga/pkg/outbox/pgxstore"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func openTestPool(t *testing.T) *pgxpool.Pool {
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
	if _, err := pool.Exec(t.Context(), "TRUNCATE TABLE outbox"); err != nil {
		t.Fatalf("truncate outbox: %v", err)
	}
	return pool
}

func TestStore_CreateWithinTransaction_CommitAndRollback(t *testing.T) {
	pool := openTestPool(t)
	txManager := pgxstore.NewTxManager(pool)
	store := pgxstore.NewStore(pool)
	ctx := t.Context()

	corrID := uuid.NewString()
	rollbackErr := errors.New("abort transaction")

	// 1. Rolled-back transaction must NOT persist the outbox row.
	err := txManager.WithinTransaction(ctx, func(txCtx context.Context) error {
		if createErr := store.Create(txCtx, &outbox.Event{
			ID:            uuid.NewString(),
			EventType:     "OrderCreated",
			Payload:       []byte(`{"step":"rollback"}`),
			Status:        outbox.StatusNew,
			CorrelationID: corrID,
			Producer:      "order-service",
		}); createErr != nil {
			return createErr
		}
		return rollbackErr
	})
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("expected rollbackErr, got %v", err)
	}

	events, err := store.ListByCorrelationID(ctx, corrID)
	if err != nil {
		t.Fatalf("ListByCorrelationID after rollback: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("expected 0 events after rollback, got %d", len(events))
	}

	// 2. Committed transaction persists the outbox row atomically.
	committedID := uuid.NewString()
	err = txManager.WithinTransaction(ctx, func(txCtx context.Context) error {
		return store.Create(txCtx, &outbox.Event{
			ID:            committedID,
			EventType:     "OrderCreated",
			Payload:       []byte(`{"step":"commit"}`),
			Status:        outbox.StatusNew,
			CorrelationID: corrID,
			Producer:      "order-service",
		})
	})
	if err != nil {
		t.Fatalf("commit transaction failed: %v", err)
	}

	events, err = store.ListByCorrelationID(ctx, corrID)
	if err != nil {
		t.Fatalf("ListByCorrelationID after commit: %v", err)
	}
	if len(events) != 1 || events[0].ID != committedID || events[0].Status != outbox.StatusNew {
		t.Fatalf("unexpected events after commit: %+v", events)
	}
}

func TestStore_FetchBatch_SkipLockedConcurrent(t *testing.T) {
	pool := openTestPool(t)
	store := pgxstore.NewStore(pool)
	ctx := t.Context()

	const totalEvents = 12
	expected := make(map[string]struct{}, totalEvents)
	for range totalEvents {
		id := uuid.NewString()
		expected[id] = struct{}{}
		if err := store.Create(ctx, &outbox.Event{
			ID:            id,
			EventType:     "OrderCreated",
			Payload:       []byte(`{"concurrent":true}`),
			Status:        outbox.StatusNew,
			CorrelationID: uuid.NewString(),
			Producer:      "order-service",
		}); err != nil {
			t.Fatalf("seed outbox event: %v", err)
		}
	}

	var (
		mu      sync.Mutex
		claimed = make(map[string]int, totalEvents)
		wg      sync.WaitGroup
	)

	// 4 concurrent workers claim batches of 3 simultaneously.
	for range 4 {
		wg.Go(func() {
			batch, fetchErr := store.FetchBatch(ctx, 3)
			if fetchErr != nil {
				t.Errorf("FetchBatch error: %v", fetchErr)
				return
			}
			mu.Lock()
			for _, ev := range batch {
				claimed[ev.ID]++
			}
			mu.Unlock()
		})
	}
	wg.Wait()

	if len(claimed) != totalEvents {
		t.Fatalf("claimed %d unique events, want %d", len(claimed), totalEvents)
	}
	for id, count := range claimed {
		if count != 1 {
			t.Errorf("event %s claimed %d times (FOR UPDATE SKIP LOCKED violation)", id, count)
		}
		if _, ok := expected[id]; !ok {
			t.Errorf("unexpected claimed event ID: %s", id)
		}
	}
}

func TestStore_MarkProcessed_MarkFailed_AndReclaimStuck(t *testing.T) {
	pool := openTestPool(t)
	store := pgxstore.NewStore(pool)
	ctx := t.Context()

	idProcessed := uuid.NewString()
	idFailed := uuid.NewString()
	idStuck := uuid.NewString()

	for _, id := range []string{idProcessed, idFailed, idStuck} {
		if err := store.Create(ctx, &outbox.Event{
			ID:            id,
			EventType:     "PaymentAuthorized",
			Payload:       []byte(`{}`),
			Status:        outbox.StatusNew,
			CorrelationID: uuid.NewString(),
			Producer:      "payment-service",
		}); err != nil {
			t.Fatalf("create event %s: %v", id, err)
		}
	}

	batch, err := store.FetchBatch(ctx, 10)
	if err != nil {
		t.Fatalf("FetchBatch: %v", err)
	}
	if len(batch) != 3 {
		t.Fatalf("FetchBatch returned %d events, want 3", len(batch))
	}

	if err = store.MarkProcessed(ctx, []string{idProcessed}); err != nil {
		t.Fatalf("MarkProcessed: %v", err)
	}
	if err = store.MarkFailed(ctx, []string{idFailed}); err != nil {
		t.Fatalf("MarkFailed: %v", err)
	}

	// Simulate a crashed relay by backdating updated_at on idStuck.
	if _, err = pool.Exec(ctx,
		"UPDATE outbox SET updated_at = NOW() - INTERVAL '10 minutes' WHERE id = $1",
		idStuck,
	); err != nil {
		t.Fatalf("backdate stuck event: %v", err)
	}

	reclaimed, err := store.ReclaimStuck(ctx, time.Minute)
	if err != nil {
		t.Fatalf("ReclaimStuck: %v", err)
	}
	if reclaimed != 1 {
		t.Fatalf("ReclaimStuck = %d, want 1", reclaimed)
	}

	// Both idFailed and idStuck should now be claimable again; idProcessed must not.
	nextBatch, err := store.FetchBatch(ctx, 10)
	if err != nil {
		t.Fatalf("second FetchBatch: %v", err)
	}
	if len(nextBatch) != 2 {
		t.Fatalf("second FetchBatch returned %d events, want 2", len(nextBatch))
	}
	for _, ev := range nextBatch {
		if ev.ID == idProcessed {
			t.Fatalf("processed event %s was fetched again", idProcessed)
		}
	}
}
