package main

import (
	"cmp"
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
	"github.com/kolyapvp/inbox_outbox_saga/internal/infrastructure/kafka"
	"github.com/kolyapvp/inbox_outbox_saga/internal/infrastructure/postgres"
	pkginbox "github.com/kolyapvp/inbox_outbox_saga/pkg/inbox"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	ordersProcessed = promauto.NewCounter(prometheus.CounterOpts{
		Name: "consumer_orders_processed_total",
		Help: "The total number of processed orders",
	})
	processingDuration = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "consumer_processing_duration_seconds",
		Help:    "Time taken to process order",
		Buckets: []float64{0.1, 0.5, 1, 2, 5},
	})
)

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

	startMetricsServer(ctx, ":9091", logger)

	infraFactory := infrastructure.NewFactory(cfg)
	defer infraFactory.Close()

	pgPool, err := infraFactory.Postgres(ctx)
	if err != nil {
		logger.Error("failed to connect to postgres", "error", err)
		os.Exit(1)
	}

	txManager := postgres.NewTxManager(pgPool)
	inboxRepo := postgres.NewInboxRepository(pgPool)
	orderRepo := postgres.NewOrderRepository(pgPool)

	const consumerName = "order-service"
	processor := pkginbox.NewProcessor(txManager, inboxRepo, consumerName)

	groupID := cmp.Or(cfg.Kafka.GroupID, consumerName)
	kafkaConsumer := kafka.NewConsumer(cfg.Kafka.Brokers, cfg.Kafka.Topic, groupID)
	defer func() { _ = kafkaConsumer.Close() }()

	demoDelay := config.DemoStepDelay()
	logger.Info("order consumer started",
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
				logger.Info("order consumer stopping")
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
			started := time.Now()
			var ev domainEvent.Message
			if unmarshalErr := json.Unmarshal(msg.Value, &ev); unmarshalErr != nil {
				logger.Error("failed to unmarshal event envelope; skipping", "error", unmarshalErr)
				return nil
			}

			var targetStatus string
			switch ev.Type {
			case "PaymentAuthorized":
				targetStatus = "PAYMENT_AUTHORIZED"
			case "TicketIssued":
				targetStatus = "TICKET_ISSUED"
			case "PaymentFailed":
				targetStatus = "CANCELLED"
			default:
				return nil
			}

			processed, procErr := processor.Process(ctx, pkginbox.Event{
				Consumer:      consumerName,
				EventID:       ev.ID,
				EventType:     ev.Type,
				CorrelationID: ev.CorrelationID,
			}, func(txCtx context.Context) error {
				if demoDelay > 0 {
					sleepCtx(txCtx, demoDelay)
				}
				if updateErr := orderRepo.UpdateStatus(txCtx, ev.CorrelationID, targetStatus); updateErr != nil {
					return fmt.Errorf("update order status: %w", updateErr)
				}
				return nil
			})
			if procErr != nil {
				return procErr
			}

			if processed {
				processingDuration.Observe(time.Since(started).Seconds())
				ordersProcessed.Inc()
				logger.Info("order state updated",
					"type", ev.Type,
					"status", targetStatus,
					"correlation_id", ev.CorrelationID,
					"event_id", ev.ID,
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
		logger.Info("consumer metrics listening", "addr", addr)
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
