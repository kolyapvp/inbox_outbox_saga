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

	"github.com/kolyapvp/inbox_outbox_saga/internal/api"
	"github.com/kolyapvp/inbox_outbox_saga/internal/application/factories/infrastructure"
	"github.com/kolyapvp/inbox_outbox_saga/internal/config"
	"github.com/kolyapvp/inbox_outbox_saga/internal/grpc"
	"github.com/kolyapvp/inbox_outbox_saga/internal/infrastructure/postgres"
	redisInfra "github.com/kolyapvp/inbox_outbox_saga/internal/infrastructure/redis"
	"github.com/kolyapvp/inbox_outbox_saga/internal/usecase"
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

	infraFactory := infrastructure.NewFactory(cfg)
	defer infraFactory.Close()

	pgPool, err := infraFactory.Postgres(ctx)
	if err != nil {
		logger.Error("failed to connect to postgres", "error", err)
		os.Exit(1)
	}

	redisClient, err := redisInfra.NewClient(ctx, redisInfra.Config{
		Addr: cfg.Redis.Addr,
	})
	if err != nil {
		logger.Error("failed to connect to redis", "error", err)
		os.Exit(1)
	}
	defer func() { _ = redisClient.Close() }()

	orderRepo := postgres.NewOrderRepository(pgPool)
	outboxRepo := postgres.NewOutboxRepository(pgPool)
	inboxRepo := postgres.NewInboxRepository(pgPool)
	paymentRepo := postgres.NewPaymentRepository(pgPool)
	ticketRepo := postgres.NewTicketRepository(pgPool)
	txManager := postgres.NewTxManager(pgPool)

	createOrderUC := usecase.NewCreateOrder(txManager, orderRepo, outboxRepo)
	getOrderUC := usecase.NewGetOrder(redisClient, orderRepo)
	getWorkflowUC := usecase.NewGetWorkflow(orderRepo, outboxRepo, inboxRepo, paymentRepo, ticketRepo)
	refundOrderUC := usecase.NewRefundOrder(txManager, orderRepo, outboxRepo)

	grpcService := grpc.NewServiceServer(createOrderUC)
	_ = grpcService

	handlers := api.NewHandlers(createOrderUC, getOrderUC, getWorkflowUC, refundOrderUC)
	apiHandler := api.NewRouter(handlers, redisClient)

	srv := &http.Server{
		Addr:              ":" + cfg.HTTP.Port,
		Handler:           apiHandler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("API server starting", "port", cfg.HTTP.Port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutting down API server")
	case err := <-errCh:
		logger.Error("API server listen failed", "error", err)
		os.Exit(1)
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("API server forced to shutdown", "error", err)
		os.Exit(1)
	}

	logger.Info("API server exited cleanly")
}
