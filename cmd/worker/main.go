package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/kolyapvp/inbox_outbox_saga/internal/application/factories/infrastructure"
	"github.com/kolyapvp/inbox_outbox_saga/internal/config"
	"github.com/kolyapvp/inbox_outbox_saga/internal/infrastructure/kafka"
	"github.com/kolyapvp/inbox_outbox_saga/internal/infrastructure/postgres"
	"github.com/kolyapvp/inbox_outbox_saga/internal/worker"

	"github.com/prometheus/client_golang/prometheus/promhttp"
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

	metricsSrv := startMetricsServer(ctx, ":9093", logger)
	defer shutdownMetricsServer(metricsSrv, logger)

	infraFactory := infrastructure.NewFactory(cfg)
	defer infraFactory.Close()

	pgPool, err := infraFactory.Postgres(ctx)
	if err != nil {
		logger.Error("failed to connect to postgres", "error", err)
		os.Exit(1)
	}

	outboxRepo := postgres.NewOutboxRepository(pgPool)

	kafkaProd := kafka.NewProducer(kafka.Config{
		Brokers: cfg.Kafka.Brokers,
		Topic:   cfg.Kafka.Topic,
	})
	defer func() { _ = kafkaProd.Close() }()

	poller := worker.NewOutboxPoller(outboxRepo, kafkaProd, config.DemoStepDelay())
	if err := poller.Run(ctx); err != nil {
		logger.Error("outbox relay stopped with error", "error", err)
	}

	logger.Info("outbox worker exited cleanly")
}

func startMetricsServer(ctx context.Context, addr string, logger *slog.Logger) *http.Server {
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
		logger.Info("metrics server listening", "addr", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("metrics server error", "addr", addr, "error", err)
		}
	}()
	context.AfterFunc(ctx, func() {
		shutdownMetricsServer(srv, logger)
	})
	return srv
}

func shutdownMetricsServer(srv *http.Server, logger *slog.Logger) {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("metrics server shutdown error", "error", err)
	}
}
