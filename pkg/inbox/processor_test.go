package inbox_test

import (
	"context"
	"errors"
	"maps"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kolyapvp/inbox_outbox_saga/pkg/inbox"
)

type memTxKey struct{}

type memInboxStore struct {
	mu        sync.Mutex
	committed map[string]struct{}
}

func newMemInboxStore() *memInboxStore {
	return &memInboxStore{committed: make(map[string]struct{})}
}

func (s *memInboxStore) WithinTransaction(ctx context.Context, fn func(ctx context.Context) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	staged := maps.Clone(s.committed)
	if err := fn(context.WithValue(ctx, memTxKey{}, staged)); err != nil {
		return err
	}
	s.committed = staged
	return nil
}

func (s *memInboxStore) RecordIfNew(ctx context.Context, ev inbox.Event) (bool, error) {
	staged, ok := ctx.Value(memTxKey{}).(map[string]struct{})
	if !ok {
		return false, errors.New("missing transaction in context")
	}
	k := ev.Consumer + ":" + ev.EventID
	if _, exists := staged[k]; exists {
		return false, nil
	}
	staged[k] = struct{}{}
	return true, nil
}

func TestProcessor_DeduplicatesAndRollsBackOnError(t *testing.T) {
	store := newMemInboxStore()
	proc := inbox.NewProcessor(store, store, "payment-service")

	ev := inbox.Event{
		EventID:       "ev-1",
		EventType:     "OrderCreated",
		CorrelationID: "ord-1",
	}

	// 1. Failing handler must roll back inbox record so retries still execute.
	wantErr := errors.New("downstream error")
	processed, err := proc.Process(t.Context(), ev, func(context.Context) error {
		return wantErr
	})
	if !errors.Is(err, wantErr) || processed {
		t.Fatalf("got processed=%v err=%v, want false and %v", processed, err, wantErr)
	}

	// 2. Retry succeeds and executes handler once.
	var calls atomic.Int32
	processed, err = proc.Process(t.Context(), ev, func(context.Context) error {
		calls.Add(1)
		return nil
	})
	if err != nil || !processed {
		t.Fatalf("retry failed: processed=%v err=%v", processed, err)
	}

	// 3. Duplicate delivery is skipped without invoking handler.
	processed, err = proc.Process(t.Context(), ev, func(context.Context) error {
		calls.Add(1)
		return nil
	})
	if err != nil || processed {
		t.Fatalf("duplicate delivery got processed=%v err=%v, want false, nil", processed, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("handler called %d times, want 1", calls.Load())
	}
}

func TestProcessor_ConcurrentDuplicateDelivery(t *testing.T) {
	store := newMemInboxStore()
	proc := inbox.NewProcessor(store, store, "ticket-service")
	ev := inbox.Event{EventID: "ev-race", EventType: "PaymentAuthorized"}

	var calls atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, err := proc.Process(t.Context(), ev, func(context.Context) error {
				calls.Add(1)
				return nil
			})
			if err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("handler invoked %d times under concurrent duplicates, want 1", calls.Load())
	}
}

func TestRetry_RespectsSuccessAndContextCancel(t *testing.T) {
	var attempts int
	err := inbox.Retry(t.Context(), inbox.RetryConfig{
		MaxRetries:  3,
		BaseBackoff: time.Millisecond,
	}, func(_ context.Context, attempt int) error {
		attempts++
		if attempt < 2 {
			return errors.New("transient")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Retry failed: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = inbox.Retry(ctx, inbox.RetryConfig{
		MaxRetries:  5,
		BaseBackoff: time.Second,
	}, func(context.Context, int) error {
		return errors.New("should stop immediately")
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got err=%v, want context.Canceled", err)
	}
}
