package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/kolyapvp/inbox_outbox_saga/internal/application/factories/infrastructure"
	"github.com/kolyapvp/inbox_outbox_saga/internal/config"
	domainEvent "github.com/kolyapvp/inbox_outbox_saga/internal/domain/event"
	"github.com/kolyapvp/inbox_outbox_saga/internal/domain/order"
	"github.com/kolyapvp/inbox_outbox_saga/internal/domain/outbox"
	"github.com/kolyapvp/inbox_outbox_saga/internal/domain/payment"
	"github.com/kolyapvp/inbox_outbox_saga/internal/infrastructure/kafka"
	"github.com/kolyapvp/inbox_outbox_saga/internal/infrastructure/postgres"
	pkginbox "github.com/kolyapvp/inbox_outbox_saga/pkg/inbox"
	pkgoutbox "github.com/kolyapvp/inbox_outbox_saga/pkg/outbox"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var paymentsProcessed = promauto.NewCounter(prometheus.CounterOpts{
	Name: "payment_service_events_processed_total",
	Help: "The total number of processed events by payment service",
})

type paymentAuthorizedPayload struct {
	OrderID    string  `json:"order_id"`
	PaymentID  string  `json:"payment_id"`
	Amount     float64 `json:"amount"`
	FromCity   string  `json:"from_city"`
	ToCity     string  `json:"to_city"`
	TravelDate string  `json:"travel_date"`
	TravelTime string  `json:"travel_time"`
	Airline    string  `json:"airline"`
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	cfg, err := config.New()
	if err != nil {
		logger.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	startMetricsServer(ctx, ":9094", logger)

	infraFactory := infrastructure.NewFactory(cfg)
	defer infraFactory.Close()

	pgPool, err := infraFactory.Postgres(ctx)
	if err != nil {
		logger.Error("failed to connect to postgres", "error", err)
		os.Exit(1)
	}

	txManager := postgres.NewTxManager(pgPool)
	inboxRepo := postgres.NewInboxRepository(pgPool)
	outboxRepo := postgres.NewOutboxRepository(pgPool)
	paymentRepo := postgres.NewPaymentRepository(pgPool)

	const consumerName = "payment-service"
	processor := pkginbox.NewProcessor(txManager, inboxRepo, consumerName)

	groupID := cfg.Kafka.GroupID
	if groupID == "" || groupID == "orders-consumer-group-1" {
		groupID = consumerName
	}
	kafkaConsumer := kafka.NewConsumer(cfg.Kafka.Brokers, cfg.Kafka.Topic, groupID)
	defer func() { _ = kafkaConsumer.Close() }()

	demoDelay := config.DemoStepDelay()
	logger.Info("payment service started",
		"consumer", consumerName,
		"group_id", groupID,
		"topic", cfg.Kafka.Topic,
		"brokers", cfg.Kafka.Brokers,
	)

	retryCfg := pkginbox.RetryConfig{MaxRetries: 5, BaseBackoff: 2 * time.Second, MaxBackoff: 32 * time.Second}

	for {
		msg, err := kafkaConsumer.FetchMessage(ctx)
		if err != nil {
			if ctx.Err() != nil {
				logger.Info("payment service stopping")
				break
			}
			logger.Error("failed to fetch message", "error", err)
			sleepCtx(ctx, time.Second)
			continue
		}

		err = pkginbox.Retry(ctx, retryCfg, func(ctx context.Context, attempt int) error {
			if attempt > 0 {
				logger.Info("retrying message", "attempt", attempt, "max", retryCfg.MaxRetries)
			}
			var ev domainEvent.Message
			if unmarshalErr := json.Unmarshal(msg.Value, &ev); unmarshalErr != nil {
				logger.Error("failed to unmarshal event envelope; skipping", "error", unmarshalErr)
				return nil
			}
			if ev.Type != "OrderCreated" {
				return nil
			}

			var o order.Order
			if payloadErr := json.Unmarshal(ev.Payload, &o); payloadErr != nil {
				return fmt.Errorf("unmarshal order payload: %w", payloadErr)
			}

			var paymentID string
			processed, procErr := processor.Process(ctx, pkginbox.Event{
				Consumer:      consumerName,
				EventID:       ev.ID,
				EventType:     ev.Type,
				CorrelationID: ev.CorrelationID,
			}, func(txCtx context.Context) error {
				if demoDelay > 0 {
					sleepCtx(txCtx, demoDelay)
				}

				now := time.Now().UTC()
				paymentID = uuid.New().String()
				p := &payment.Payment{
					ID:        paymentID,
					OrderID:   o.ID,
					Status:    "AUTHORIZED",
					Amount:    o.TotalAmount,
					CreatedAt: now,
					UpdatedAt: now,
				}
				if createErr := paymentRepo.Create(txCtx, p); createErr != nil {
					return fmt.Errorf("create payment: %w", createErr)
				}

				payload, marshalErr := json.Marshal(paymentAuthorizedPayload{
					OrderID:    o.ID,
					PaymentID:  paymentID,
					Amount:     o.TotalAmount,
					FromCity:   o.FromCity,
					ToCity:     o.ToCity,
					TravelDate: o.TravelDate,
					TravelTime: o.TravelTime,
					Airline:    o.Airline,
				})
				if marshalErr != nil {
					return fmt.Errorf("marshal PaymentAuthorized payload: %w", marshalErr)
				}

				outboxEvent := &outbox.Event{
					ID:            uuid.New().String(),
					EventType:     "PaymentAuthorized",
					Payload:       payload,
					Status:        pkgoutbox.StatusNew,
					CorrelationID: o.ID,
					CausationID:   ev.ID,
					Producer:      consumerName,
					CreatedAt:     now,
				}
				if outboxErr := outboxRepo.Create(txCtx, outboxEvent); outboxErr != nil {
					return fmt.Errorf("create outbox event: %w", outboxErr)
				}
				return nil
			})
			if procErr != nil {
				return procErr
			}

			if processed {
				paymentsProcessed.Inc()
				logger.Info("payment authorized",
					"order_id", o.ID,
					"event_id", ev.ID,
					"payment_id", paymentID,
				)
			}
			return nil
		})

		if err != nil {
			if ctx.Err() != nil {
				break
			}
			logger.Error("DLQ: dropping message after retries", "retries", retryCfg.MaxRetries, "error", err)
		}

		if commitErr := kafkaConsumer.CommitMessages(ctx, msg); commitErr != nil {
			logger.Error("failed to commit kafka message", "error", commitErr)
		}
	}
}

func startMetricsServer(ctx context.Context, addr string, logger *slog.Logger) {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		logger.Info("payment metrics listening", "addr", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("metrics server error", "addr", addr, "error", err)
		}
	}()
	context.AfterFunc(ctx, func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	})
}

func sleepCtx(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
