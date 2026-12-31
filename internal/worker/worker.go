package worker

import (
	"context"
	"log/slog"
	"time"

	"github.com/kolyapvp/inbox_outbox_saga/internal/config"
)

type Worker struct {
	cfg *config.Config
}

func New(cfg *config.Config) *Worker {
	return &Worker{
		cfg: cfg,
	}
}

func (w *Worker) Run(ctx context.Context) error {
	slog.Info("worker started")

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			slog.Info("worker heartbeat")
		}
	}
}
