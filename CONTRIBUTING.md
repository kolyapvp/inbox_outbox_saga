# Contributing to inbox_outbox_saga

Thank you for your interest in contributing! This repository provides reusable Go packages (`pkg/outbox` and `pkg/inbox`) alongside a reference microservices implementation of the Transactional Outbox, Idempotent Inbox, and Choreography Saga patterns with PostgreSQL and Kafka.

## Getting Started

1. Fork the repository and create a feature branch from `main`.
2. Ensure you have **Go 1.26+** installed.
3. Run the local quality checks before opening a pull request:

```bash
make check
```

This runs formatting checks, `go vet`, unit tests with `-race`, and linting.

## Guidelines

- **Keep `pkg/outbox` and `pkg/inbox` clean and reusable:** avoid leaking domain-specific types from `internal/` into `pkg/`.
- **Write tests for behavioral changes:** include unit tests (and race-safe concurrency tests where relevant).
- **Preserve transactional atomicity:** any state change + outbox write or inbox deduplication + state mutation must occur within a single database transaction.
- **No secrets or local artifacts:** never commit `.env`, `config.yaml`, credentials, or local build outputs.
- **Conventional commit titles:** prefer clear, scoped PR and commit titles (e.g. `feat(outbox): add stuck-event reclamation`, `fix(inbox): handle canceled retry contexts`).

## Reporting Issues

Use the [GitHub issue templates](.github/ISSUE_TEMPLATE/) to report bugs or propose improvements. For security vulnerabilities, see [SECURITY.md](SECURITY.md).
