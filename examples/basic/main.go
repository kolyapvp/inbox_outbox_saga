// Command basic demonstrates wiring pkg/outbox and pkg/inbox with PostgreSQL
// (pgx/v5) and an in-process publisher so you can test the full outbox -> inbox
// round-trip with only a PostgreSQL instance.
//
// Usage:
//
//	DATABASE_URL="postgres://user:password@localhost:5432/project_db?sslmode=disable" \
//	  go run ./examples/basic
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/kolyapvp/inbox_outbox_saga/pkg/inbox"
	inboxpgx "github.com/kolyapvp/inbox_outbox_saga/pkg/inbox/pgxstore"
	"github.com/kolyapvp/inbox_outbox_saga/pkg/outbox"
	outboxpgx "github.com/kolyapvp/inbox_outbox_saga/pkg/outbox/pgxstore"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type localBroker struct {
	onMessage func(ctx context.Context, value []byte) error
}

func (b *localBroker) Publish(ctx context.Context, _, value []byte) error {
	return b.onMessage(ctx, value)
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		logger.Error("DATABASE_URL environment variable is required")
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		logger.Error("failed to connect to postgres", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	txManager := outboxpgx.NewTxManager(pool)
	outboxStore := outboxpgx.NewStore(pool)
	inboxStore := inboxpgx.NewStore(pool)
	processor := inbox.NewProcessor(txManager, inboxStore, "billing-service")

	// 1. Atomically record an outbox event (typically alongside a domain write).
	orderID := uuid.NewString()
	eventID := uuid.NewString()
	payload, err := json.Marshal(map[string]any{
		"order_id": orderID,
		"amount":   99.50,
	})
	if err != nil {
		logger.Error("marshal payload", "error", err)
		os.Exit(1)
	}

	err = txManager.WithinTransaction(ctx, func(txCtx context.Context) error {
		return outboxStore.Create(txCtx, &outbox.Event{
			ID:            eventID,
			EventType:     "OrderCreated",
			Payload:       payload,
			Status:        outbox.StatusNew,
			CorrelationID: orderID,
			Producer:      "example-api",
		})
	})
	if err != nil {
		logger.Error("create outbox event", "error", err)
		os.Exit(1)
	}
	logger.Info("recorded outbox event", "event_id", eventID, "correlation_id", orderID)

	// 2. Relay the outbox event and deliver it twice to prove inbox deduplication.
	broker := &localBroker{
		onMessage: func(ctx context.Context, raw []byte) error {
			var env outbox.Envelope
			if unmarshalErr := json.Unmarshal(raw, &env); unmarshalErr != nil {
				return fmt.Errorf("unmarshal envelope: %w", unmarshalErr)
			}

			for attempt := range 2 {
				processed, procErr := processor.Process(ctx, inbox.Event{
					EventID:       env.ID,
					EventType:     env.Type,
					CorrelationID: env.CorrelationID,
				}, func(context.Context) error {
					logger.Info("side effect executed once", "event_id", env.ID, "type", env.Type)
					return nil
				})
				if procErr != nil {
					return procErr
				}
				logger.Info("delivery result", "delivery", attempt+1, "processed", processed)
			}
			return nil
		},
	}

	relay := outbox.NewRelay(outboxStore, broker, outbox.RelayConfig{
		BatchSize:      10,
		PublishTimeout: 5 * time.Second,
		StuckTimeout:   2 * time.Minute,
		Logger:         logger,
	})

	if err := relay.ProcessBatch(ctx); err != nil {
		logger.Error("relay batch failed", "error", err)
		os.Exit(1)
	}
}
