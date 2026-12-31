// Package outbox implements the Transactional Outbox pattern with a broker-agnostic
// relay loop, batch claiming, failure requeuing, and stuck-event reclamation.
package outbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// Event lifecycle statuses stored in the outbox table.
const (
	StatusNew        = "new"
	StatusProcessing = "processing"
	StatusProcessed  = "processed"
	StatusFailed     = "failed"
)

// Event represents a single row in the transactional outbox table.
type Event struct {
	ID            string    `json:"id"`
	EventType     string    `json:"event_type"`
	Payload       []byte    `json:"payload"`
	Status        string    `json:"status"`
	CorrelationID string    `json:"correlation_id,omitempty"`
	CausationID   string    `json:"causation_id,omitempty"`
	Producer      string    `json:"producer"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Envelope is the wire format published to the message broker.
type Envelope struct {
	ID            string          `json:"id"`
	Type          string          `json:"type"`
	CorrelationID string          `json:"correlation_id,omitempty"`
	CausationID   string          `json:"causation_id,omitempty"`
	Producer      string          `json:"producer"`
	OccurredAt    time.Time       `json:"occurred_at"`
	Payload       json.RawMessage `json:"payload"`
}

// Store persists and claims outbox events.
type Store interface {
	Create(ctx context.Context, event *Event) error
	FetchBatch(ctx context.Context, limit int) ([]*Event, error)
	MarkProcessed(ctx context.Context, ids []string) error
	MarkFailed(ctx context.Context, ids []string) error
}

// StuckReclaimer is an optional Store capability that resets events stuck in
// StatusProcessing (for example, after a relay crash) back to StatusNew.
type StuckReclaimer interface {
	ReclaimStuck(ctx context.Context, olderThan time.Duration) (int64, error)
}

// Publisher delivers serialized envelopes to a message broker (such as Kafka).
type Publisher interface {
	Publish(ctx context.Context, key, value []byte) error
}

// Hooks exposes optional callbacks for metrics and observability.
type Hooks struct {
	OnPublished func(event *Event)
	OnError     func(event *Event, err error)
	OnReclaimed func(count int64)
}

// RelayConfig controls polling, batching, timeouts, and stuck-event recovery.
type RelayConfig struct {
	PollInterval   time.Duration
	BatchSize      int
	PublishTimeout time.Duration
	// StuckTimeout, if > 0 and Store implements StuckReclaimer, reclaims events
	// that remained in StatusProcessing longer than this duration.
	StuckTimeout time.Duration
	// SimulatedDelay adds an optional pause before publishing each non-empty batch
	// (useful for demos and chaos testing; leave 0 in production).
	SimulatedDelay time.Duration
	Logger         *slog.Logger
	Hooks          Hooks
}

// Relay polls a Store for unclaimed events and publishes them via Publisher.
type Relay struct {
	store     Store
	publisher Publisher
	cfg       RelayConfig
	logger    *slog.Logger
	now       func() time.Time
}

// NewRelay constructs a Relay with sensible defaults for zero-valued fields.
func NewRelay(store Store, publisher Publisher, cfg RelayConfig) *Relay {
	cfg.PollInterval = cmp.Or(cfg.PollInterval, 2*time.Second)
	cfg.BatchSize = cmp.Or(cfg.BatchSize, 50)
	cfg.PublishTimeout = cmp.Or(cfg.PublishTimeout, 5*time.Second)
	logger := cmp.Or(cfg.Logger, slog.Default())

	return &Relay{
		store:     store,
		publisher: publisher,
		cfg:       cfg,
		logger:    logger,
		now:       func() time.Time { return time.Now().UTC() },
	}
}

// Run polls and relays batches until ctx is canceled.
func (r *Relay) Run(ctx context.Context) error {
	ticker := time.NewTicker(r.cfg.PollInterval)
	defer ticker.Stop()

	r.logger.Info("outbox relay started",
		"poll_interval", r.cfg.PollInterval.String(),
		"batch_size", r.cfg.BatchSize,
	)

	for {
		select {
		case <-ctx.Done():
			r.logger.Info("outbox relay stopping")
			return nil
		case <-ticker.C:
			if err := r.ProcessBatch(ctx); err != nil && !errors.Is(err, context.Canceled) {
				r.logger.Error("outbox relay batch failed", "error", err)
			}
		}
	}
}

// ProcessBatch reclaims stale events (if configured), claims up to BatchSize
// events, publishes them to the broker, and updates their statuses.
func (r *Relay) ProcessBatch(ctx context.Context) error {
	if r.cfg.StuckTimeout > 0 {
		if reclaimer, ok := r.store.(StuckReclaimer); ok {
			reclaimed, err := reclaimer.ReclaimStuck(ctx, r.cfg.StuckTimeout)
			if err != nil {
				r.logger.Error("failed to reclaim stuck outbox events", "error", err)
			} else if reclaimed > 0 {
				r.logger.Warn("reclaimed stuck outbox events", "count", reclaimed)
				if r.cfg.Hooks.OnReclaimed != nil {
					r.cfg.Hooks.OnReclaimed(reclaimed)
				}
			}
		}
	}

	events, err := r.store.FetchBatch(ctx, r.cfg.BatchSize)
	if err != nil {
		return fmt.Errorf("fetch outbox batch: %w", err)
	}
	if len(events) == 0 {
		return nil
	}

	if r.cfg.SimulatedDelay > 0 {
		timer := time.NewTimer(r.cfg.SimulatedDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			// Release claimed events back to new before returning.
			releaseIDs := make([]string, len(events))
			for i, e := range events {
				releaseIDs[i] = e.ID
			}
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			_ = r.store.MarkFailed(releaseCtx, releaseIDs)
			return ctx.Err()
		case <-timer.C:
		}
	}

	processedIDs := make([]string, 0, len(events))
	failedIDs := make([]string, 0)

	for _, e := range events {
		if err := r.publishOne(ctx, e); err != nil {
			r.logger.Error("failed to publish outbox event",
				"event_id", e.ID,
				"event_type", e.EventType,
				"error", err,
			)
			if r.cfg.Hooks.OnError != nil {
				r.cfg.Hooks.OnError(e, err)
			}
			failedIDs = append(failedIDs, e.ID)
			continue
		}

		if r.cfg.Hooks.OnPublished != nil {
			r.cfg.Hooks.OnPublished(e)
		}
		processedIDs = append(processedIDs, e.ID)
	}

	var updateErrs []error
	// Use WithoutCancel with a short timeout so status updates complete even if
	// shutdown was requested right after publishing to the broker.
	statusCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	if len(processedIDs) > 0 {
		if err := r.store.MarkProcessed(statusCtx, processedIDs); err != nil {
			updateErrs = append(updateErrs, fmt.Errorf("mark processed: %w", err))
		}
	}

	if len(failedIDs) > 0 {
		if err := r.store.MarkFailed(statusCtx, failedIDs); err != nil {
			updateErrs = append(updateErrs, fmt.Errorf("mark failed: %w", err))
		}
	}

	return errors.Join(updateErrs...)
}

func (r *Relay) publishOne(ctx context.Context, e *Event) error {
	key := []byte(cmp.Or(e.CorrelationID, e.ID))

	env := Envelope{
		ID:            e.ID,
		Type:          e.EventType,
		CorrelationID: e.CorrelationID,
		CausationID:   e.CausationID,
		Producer:      e.Producer,
		OccurredAt:    r.now(),
		Payload:       e.Payload,
	}

	value, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("marshal envelope: %w", err)
	}

	pubCtx, cancel := context.WithTimeout(ctx, r.cfg.PublishTimeout)
	defer cancel()

	if err := r.publisher.Publish(pubCtx, key, value); err != nil {
		return fmt.Errorf("broker publish: %w", err)
	}

	return nil
}
