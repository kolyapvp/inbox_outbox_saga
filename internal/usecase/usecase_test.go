package usecase_test

import (
	"context"
	"errors"
	"testing"

	"github.com/kolyapvp/inbox_outbox_saga/internal/domain/order"
	"github.com/kolyapvp/inbox_outbox_saga/internal/domain/outbox"
	"github.com/kolyapvp/inbox_outbox_saga/internal/usecase"
)

type recordingTxManager struct {
	committed  int
	rolledBack int
}

func (m *recordingTxManager) WithinTransaction(ctx context.Context, fn func(context.Context) error) error {
	if err := fn(ctx); err != nil {
		m.rolledBack++
		return err
	}
	m.committed++
	return nil
}

type fakeOrderRepo struct {
	created []*order.Order
	updated map[string]string
	err     error
}

func (r *fakeOrderRepo) Create(_ context.Context, o *order.Order) error {
	if r.err != nil {
		return r.err
	}
	r.created = append(r.created, o)
	return nil
}

func (r *fakeOrderRepo) UpdateStatus(_ context.Context, id, status string) error {
	if r.err != nil {
		return r.err
	}
	if r.updated == nil {
		r.updated = make(map[string]string)
	}
	r.updated[id] = status
	return nil
}

type fakeOutboxRepo struct {
	events []*outbox.Event
	err    error
}

func (r *fakeOutboxRepo) Create(_ context.Context, e *outbox.Event) error {
	if r.err != nil {
		return r.err
	}
	r.events = append(r.events, e)
	return nil
}

func TestCreateOrder_AtomicityAndValidation(t *testing.T) {
	tx := &recordingTxManager{}
	orders := &fakeOrderRepo{}
	outboxRepo := &fakeOutboxRepo{}
	uc := usecase.NewCreateOrder(tx, orders, outboxRepo)

	// Validation failure does not start a transaction.
	if _, err := uc.Execute(t.Context(), usecase.CreateOrderParams{UserID: "", Amount: 10}); !errors.Is(err, usecase.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for empty user_id, got %v", err)
	}
	if tx.committed != 0 || tx.rolledBack != 0 {
		t.Fatalf("validation error should not open transaction")
	}

	// Outbox failure rolls back transaction.
	outboxRepo.err = errors.New("db write error")
	if _, err := uc.Execute(t.Context(), usecase.CreateOrderParams{UserID: "u1", Amount: 99}); err == nil {
		t.Fatalf("expected error when outbox write fails")
	}
	if tx.rolledBack != 1 || tx.committed != 0 {
		t.Fatalf("expected 1 rollback, 0 commits; got rollbacks=%d commits=%d", tx.rolledBack, tx.committed)
	}

	// Happy path writes both order and outbox event in one transaction.
	outboxRepo.err = nil
	id, err := uc.Execute(t.Context(), usecase.CreateOrderParams{UserID: "u1", Amount: 99})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id == "" || tx.committed != 1 || len(outboxRepo.events) != 1 {
		t.Fatalf("expected commit with 1 outbox event, got id=%q commits=%d events=%d", id, tx.committed, len(outboxRepo.events))
	}
	if outboxRepo.events[0].CorrelationID != id || outboxRepo.events[0].EventType != "OrderCreated" {
		t.Fatalf("unexpected outbox event: %+v", outboxRepo.events[0])
	}
}

func TestRefundOrder_EmitsRefundInitiatedEvent(t *testing.T) {
	tx := &recordingTxManager{}
	orders := &fakeOrderRepo{}
	outboxRepo := &fakeOutboxRepo{}
	uc := usecase.NewRefundOrder(tx, orders, outboxRepo)

	if err := uc.Execute(t.Context(), usecase.RefundOrderParams{OrderID: "ord-42", Reason: "customer request"}); err != nil {
		t.Fatalf("RefundOrder failed: %v", err)
	}
	if tx.committed != 1 || orders.updated["ord-42"] != "REFUND_PENDING" {
		t.Fatalf("unexpected order update: commits=%d updated=%v", tx.committed, orders.updated)
	}
	if len(outboxRepo.events) != 1 || outboxRepo.events[0].EventType != "RefundInitiated" {
		t.Fatalf("unexpected outbox events: %+v", outboxRepo.events)
	}
}
