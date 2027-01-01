# inbox_outbox_saga

[![CI](https://github.com/kolyapvp/inbox_outbox_saga/actions/workflows/ci.yml/badge.svg)](https://github.com/kolyapvp/inbox_outbox_saga/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/kolyapvp/inbox_outbox_saga.svg)](https://pkg.go.dev/github.com/kolyapvp/inbox_outbox_saga)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

Reusable Go packages (`pkg/outbox`, `pkg/inbox`) and a runnable microservices reference architecture implementing **Transactional Outbox**, **Idempotent Inbox**, and **Choreography Saga** over **PostgreSQL (`pgx/v5`)**, **Kafka**, and **Redis**.

---

## Why This Exists

Distributed event-driven systems fail in predictable ways:

1. **Dual-write inconsistency:** committing to PostgreSQL succeeds, but publishing to Kafka fails (or vice versa).
2. **Duplicate message delivery:** at-least-once broker delivery causes payments or tickets to be created twice.
3. **Crashed relay workers:** events claimed for publishing get stuck forever in `processing`.
4. **Retry storms & blind client retries:** retrying `POST /orders` after a network timeout duplicates orders.

`inbox_outbox_saga` addresses all four with small, composable Go packages you can import directly via `go get`, backed by a complete multi-service saga demo.

---

## Architecture

![Architecture Workflow](docs/assets/architecture_workflow_v2.png)

### Saga Flow (`OrderCreated` -> `PaymentAuthorized` -> `TicketIssued`)

1. **API (`cmd/api`)**: validates the request, enforces HTTP `Idempotency-Key` (Redis), and atomically writes the order + `OrderCreated` outbox row in a single PostgreSQL transaction.
2. **Outbox Relay (`cmd/worker` / `pkg/outbox`)**: polls `outbox` using `FOR UPDATE SKIP LOCKED`, reclaims rows stuck in `processing`, publishes JSON envelopes to Kafka, and transitions rows to `processed` (or back to `new` on failure).
3. **Payment Service (`cmd/payment` / `pkg/inbox`)**: consumes `OrderCreated` with per-consumer inbox deduplication (`ON CONFLICT (consumer, event_id) DO NOTHING`), records the payment, and writes `PaymentAuthorized` to `outbox` in the same transaction.
4. **Ticket Service (`cmd/ticket` / `pkg/inbox`)**: consumes `PaymentAuthorized` idempotently, issues the ticket, and writes `TicketIssued` to `outbox`.
5. **Order Consumer (`cmd/consumer` / `pkg/inbox`)**: consumes saga progress events idempotently and updates the order state (`PAYMENT_AUTHORIZED` -> `TICKET_ISSUED` / `CANCELLED`).

---

## Reusable Go Packages

Install the library packages in your own Go 1.26+ project:

```bash
go get github.com/kolyapvp/inbox_outbox_saga@v0.1.0
```

### `pkg/outbox` & `pkg/outbox/pgxstore`

- **Broker-agnostic relay (`outbox.Relay`)**: configurable polling interval, batch size, per-message publish timeout, observability hooks (`OnPublished`, `OnError`, `OnReclaimed`), and automatic stuck-event reclamation (`StuckReclaimer`).
- **PostgreSQL store (`pgxstore.Store` & `pgxstore.TxManager`)**: `FOR UPDATE SKIP LOCKED` batch claiming, collision-free context transaction propagation (`WithTx` / `TxFromContext`), and safe commit/rollback error propagation.

```go
txManager := outboxpgx.NewTxManager(pool)
store := outboxpgx.NewStore(pool)

err := txManager.WithinTransaction(ctx, func(txCtx context.Context) error {
    // 1. Mutate your domain table using outboxpgx.TxFromContext(txCtx)
    // 2. Append the outbox event in the same transaction:
    return store.Create(txCtx, &outbox.Event{
        ID:            uuid.NewString(),
        EventType:     "OrderCreated",
        Payload:       payload,
        Status:        outbox.StatusNew,
        CorrelationID: orderID,
        Producer:      "order-service",
    })
})

relay := outbox.NewRelay(store, publisher, outbox.RelayConfig{
    PollInterval:   2 * time.Second,
    BatchSize:      50,
    PublishTimeout: 5 * time.Second,
    StuckTimeout:   2 * time.Minute,
})
_ = relay.Run(ctx)
```

### `pkg/inbox` & `pkg/inbox/pgxstore`

- **Idempotent consumer processor (`inbox.Processor`)**: atomically inserts `(consumer, event_id)` and runs your handler inside one transaction; duplicate deliveries return `(false, nil)` without re-running side effects, and handler failures roll back both the domain write and the inbox record.
- **Context-aware retry (`inbox.Retry`)**: bounded exponential backoff that exits immediately on context cancellation.

```go
processor := inbox.NewProcessor(txManager, inboxpgx.NewStore(pool), "payment-service")

processed, err := processor.Process(ctx, inbox.Event{
    EventID:       msg.ID,
    EventType:     msg.Type,
    CorrelationID: msg.CorrelationID,
}, func(txCtx context.Context) error {
    // Side effects here run at most once for (consumer, event_id).
    return nil
})
```

---

## Running the Reference Stack

### Prerequisites

- **Go 1.26+** (for local builds and tests)
- **Docker & Docker Compose** (for the full PostgreSQL + Kafka + Redis + Prometheus + Grafana stack)

### Quickstart

```bash
cp config.example.yaml config.yaml
docker compose up --build -d
```

Optional: set `DEMO_STEP_DELAY=2s` on worker/consumer services if you want to watch saga transitions step by step in the UI.

### Example API Requests

```bash
# Health check
curl http://localhost:8080/health

# Create an order (idempotent via Idempotency-Key)
curl -X POST http://localhost:8080/orders \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: demo-order-001" \
  -d '{
    "user_id": "11111111-1111-1111-1111-111111111111",
    "amount": 150.00,
    "from": "MOW",
    "to": "LED",
    "date": "2026-06-01",
    "time": "10:00",
    "airline": "DemoAir"
  }'

# Inspect saga progress (order + outbox + inbox + payment + ticket)
curl http://localhost:8080/orders/<ORDER_ID>/workflow
```

---

## Development & Verification

```bash
make check             # go vet, go test -race, golangci-lint, go build
make test              # unit tests with race detector
make test-integration  # PostgreSQL pgxstore integration tests (requires DATABASE_URL)
make security          # govulncheck + gosec
```

Run the standalone outbox + inbox example against any migrated PostgreSQL database:

```bash
DATABASE_URL="postgres://user:password@localhost:5432/project_db?sslmode=disable" \
  go run ./examples/basic
```

## Project Layout

```text
pkg/
  outbox/           # Broker-agnostic transactional outbox relay & contracts
    pgxstore/       # PostgreSQL (pgx/v5) FOR UPDATE SKIP LOCKED store & TxManager
  inbox/            # Idempotent consumer processor & context-aware retry
    pgxstore/       # PostgreSQL (pgx/v5) ON CONFLICT DO NOTHING inbox store
examples/
  basic/            # Runnable outbox -> inbox PostgreSQL example (no Kafka required)
cmd/
  api/              # REST API + Redis idempotency middleware
  worker/           # Outbox relay worker (Kafka publisher + Prometheus metrics)
  payment/          # Payment saga participant
  ticket/           # Ticket saga participant
  consumer/         # Order state updater
internal/           # Domain models, use cases, HTTP/gRPC/Kafka/Postgres/Redis wiring
migrations/         # PostgreSQL schema (orders, outbox, inbox_events, payments, tickets)
k8s/                # Kubernetes deployment, HPA, Vault + External Secrets manifests
frontend/           # React + Vite interactive saga visualizer
```

## Contributing & Security

- Contributions are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md).
- To report a vulnerability, see [SECURITY.md](SECURITY.md).
- Released under the [MIT License](LICENSE).
