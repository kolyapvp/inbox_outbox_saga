// Package inbox implements the Idempotent Consumer (Inbox) pattern and
// context-aware exponential backoff retries for at-least-once event processing.
package inbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"
)

// Event is a consumer-side deduplication record stored in the inbox table.
type Event struct {
	Consumer      string    `json:"consumer"`
	EventID       string    `json:"event_id"`
	EventType     string    `json:"event_type"`
	CorrelationID string    `json:"correlation_id,omitempty"`
	ProcessedAt   time.Time `json:"processed_at"`
}

// Store records processed event IDs per consumer inside the active transaction.
type Store interface {
	// RecordIfNew inserts (consumer, eventID) into the inbox store within the
	// transaction present in ctx. It returns true if the event is new, or false
	// if it has already been processed by this consumer.
	RecordIfNew(ctx context.Context, ev Event) (bool, error)
}

// Transactor executes a callback inside an atomic transaction.
type Transactor interface {
	WithinTransaction(ctx context.Context, fn func(ctx context.Context) error) error
}

// Processor guarantees exactly-once side effects per (consumer, event_id) when
// paired with a transactional Store and Transactor.
type Processor struct {
	txManager Transactor
	store     Store
	consumer  string
}

// NewProcessor creates an idempotent inbox Processor for a named consumer.
func NewProcessor(txManager Transactor, store Store, consumer string) *Processor {
	return &Processor{
		txManager: txManager,
		store:     store,
		consumer:  consumer,
	}
}

// Process executes handler at most once for ev.EventID inside a single
// transaction. It returns (true, nil) if the event was newly processed,
// (false, nil) if it was a duplicate, or (false, err) on failure (rolling back
// both the inbox record and any side effects performed by handler).
func (p *Processor) Process(ctx context.Context, ev Event, handler func(txCtx context.Context) error) (bool, error) {
	if ev.EventID == "" {
		return false, errors.New("inbox: event_id is required")
	}
	ev.Consumer = cmp.Or(ev.Consumer, p.consumer)
	if ev.Consumer == "" {
		return false, errors.New("inbox: consumer name is required")
	}

	processed := false
	err := p.txManager.WithinTransaction(ctx, func(txCtx context.Context) error {
		isNew, err := p.store.RecordIfNew(txCtx, ev)
		if err != nil {
			return fmt.Errorf("record inbox event: %w", err)
		}
		if !isNew {
			return nil
		}
		if err := handler(txCtx); err != nil {
			return err
		}
		processed = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return processed, nil
}

// RetryConfig configures exponential backoff for transient processing errors.
type RetryConfig struct {
	MaxRetries  int
	BaseBackoff time.Duration
	MaxBackoff  time.Duration
}

// Retry runs fn up to 1 + cfg.MaxRetries times with exponential backoff,
// stopping immediately if ctx is canceled.
func Retry(ctx context.Context, cfg RetryConfig, fn func(ctx context.Context, attempt int) error) error {
	base := cmp.Or(cfg.BaseBackoff, time.Second)
	maxBackoff := cmp.Or(cfg.MaxBackoff, 30*time.Second)
	maxRetries := max(cfg.MaxRetries, 0)

	var lastErr error
	for attempt := range maxRetries + 1 {
		if attempt > 0 {
			shift := min(attempt-1, 30)
			backoff := min(base*(1<<shift), maxBackoff)
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}

		err := fn(ctx, attempt)
		if err == nil {
			return nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return lastErr
}
