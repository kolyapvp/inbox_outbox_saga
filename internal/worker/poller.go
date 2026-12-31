package worker

import (
	"context"
	"log/slog"
	"time"

	pkgoutbox "github.com/kolyapvp/inbox_outbox_saga/pkg/outbox"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	eventsPublished = promauto.NewCounter(prometheus.CounterOpts{
		Name: "worker_outbox_events_published_total",
		Help: "The total number of events published to Kafka",
	})
	publishErrors = promauto.NewCounter(prometheus.CounterOpts{
		Name: "worker_outbox_publish_errors_total",
		Help: "The total number of failed publish attempts",
	})
	eventsReclaimed = promauto.NewCounter(prometheus.CounterOpts{
		Name: "worker_outbox_events_reclaimed_total",
		Help: "The total number of stuck outbox events reclaimed",
	})
)

// OutboxPoller wraps pkg/outbox.Relay with Prometheus instrumentation.
type OutboxPoller struct {
	relay *pkgoutbox.Relay
}

// NewOutboxPoller constructs an OutboxPoller backed by pkg/outbox.Relay.
func NewOutboxPoller(store pkgoutbox.Store, publisher pkgoutbox.Publisher, simulatedDelay time.Duration) *OutboxPoller {
	relay := pkgoutbox.NewRelay(store, publisher, pkgoutbox.RelayConfig{
		PollInterval:   2 * time.Second,
		BatchSize:      10,
		PublishTimeout: 5 * time.Second,
		StuckTimeout:   2 * time.Minute,
		SimulatedDelay: simulatedDelay,
		Logger:         slog.Default(),
		Hooks: pkgoutbox.Hooks{
			OnPublished: func(*pkgoutbox.Event) { eventsPublished.Inc() },
			OnError:     func(*pkgoutbox.Event, error) { publishErrors.Inc() },
			OnReclaimed: func(n int64) { eventsReclaimed.Add(float64(n)) },
		},
	})
	return &OutboxPoller{relay: relay}
}

func (p *OutboxPoller) Run(ctx context.Context) error {
	return p.relay.Run(ctx)
}
