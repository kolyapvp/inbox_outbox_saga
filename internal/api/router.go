package api

import (
	"log/slog"
	"net/http"

	"github.com/kolyapvp/inbox_outbox_saga/internal/api/middleware"

	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
)

func NewRouter(h *Handlers, redisClient *redis.Client) http.Handler {
	var idemStore middleware.IdempotencyStore
	if redisClient != nil {
		idemStore = middleware.NewRedisIdempotencyStore(redisClient)
	}
	return NewRouterWithStore(h, idemStore)
}

func NewRouterWithStore(h *Handlers, idemStore middleware.IdempotencyStore) http.Handler {
	r := chi.NewRouter()

	r.Use(chimiddleware.Logger)
	r.Use(chimiddleware.Recoverer)
	r.Use(chimiddleware.RequestID)

	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})

	if idemStore != nil {
		r.With(middleware.IdempotencyWithStore(idemStore)).Post("/orders", h.CreateOrder)
	} else {
		r.Post("/orders", h.CreateOrder)
	}

	r.Get("/orders/{id}", h.GetOrder)
	r.Get("/orders/{id}/workflow", h.GetWorkflow)
	r.Post("/orders/{id}/refund", h.RefundOrder)

	r.Handle("/metrics", promhttp.Handler())

	slog.Info("registered API routes", "routes", []string{
		"GET /health",
		"POST /orders",
		"GET /orders/{id}",
		"GET /orders/{id}/workflow",
		"POST /orders/{id}/refund",
		"GET /metrics",
	})

	return r
}
