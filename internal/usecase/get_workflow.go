package usecase

import (
	"context"
	"fmt"

	"github.com/kolyapvp/inbox_outbox_saga/internal/domain/inbox"
	"github.com/kolyapvp/inbox_outbox_saga/internal/domain/outbox"
	"github.com/kolyapvp/inbox_outbox_saga/internal/domain/payment"
	"github.com/kolyapvp/inbox_outbox_saga/internal/domain/ticket"
)

type WorkflowDTO struct {
	Order   *OrderDTO        `json:"order"`
	Outbox  []*outbox.Event  `json:"outbox"`
	Inbox   []*inbox.Event   `json:"inbox"`
	Payment *payment.Payment `json:"payment,omitempty"`
	Ticket  *ticket.Ticket   `json:"ticket,omitempty"`
}

type OutboxCorrelationLister interface {
	ListByCorrelationID(ctx context.Context, correlationID string) ([]*outbox.Event, error)
}

type InboxCorrelationLister interface {
	ListByCorrelationID(ctx context.Context, correlationID string) ([]*inbox.Event, error)
}

type PaymentGetter interface {
	GetByOrderID(ctx context.Context, orderID string) (*payment.Payment, error)
}

type TicketGetter interface {
	GetByOrderID(ctx context.Context, orderID string) (*ticket.Ticket, error)
}

type GetWorkflow struct {
	orderRepo   OrderGetter
	outboxRepo  OutboxCorrelationLister
	inboxRepo   InboxCorrelationLister
	paymentRepo PaymentGetter
	ticketRepo  TicketGetter
}

func NewGetWorkflow(
	orderRepo OrderGetter,
	outboxRepo OutboxCorrelationLister,
	inboxRepo InboxCorrelationLister,
	paymentRepo PaymentGetter,
	ticketRepo TicketGetter,
) *GetWorkflow {
	return &GetWorkflow{
		orderRepo:   orderRepo,
		outboxRepo:  outboxRepo,
		inboxRepo:   inboxRepo,
		paymentRepo: paymentRepo,
		ticketRepo:  ticketRepo,
	}
}

func (uc *GetWorkflow) Execute(ctx context.Context, orderID string) (*WorkflowDTO, error) {
	dbOrder, err := uc.orderRepo.GetByID(ctx, orderID)
	if err != nil {
		return nil, fmt.Errorf("get order: %w", err)
	}

	dto := &OrderDTO{
		ID:          dbOrder.ID,
		UserID:      dbOrder.UserID,
		TotalAmount: dbOrder.TotalAmount,
		Status:      dbOrder.Status,
		FromCity:    dbOrder.FromCity,
		ToCity:      dbOrder.ToCity,
		TravelDate:  dbOrder.TravelDate,
		TravelTime:  dbOrder.TravelTime,
		Airline:     dbOrder.Airline,
		CreatedAt:   dbOrder.CreatedAt,
	}

	outboxEvents, err := uc.outboxRepo.ListByCorrelationID(ctx, orderID)
	if err != nil {
		return nil, fmt.Errorf("get outbox events: %w", err)
	}

	inboxEvents, err := uc.inboxRepo.ListByCorrelationID(ctx, orderID)
	if err != nil {
		return nil, fmt.Errorf("get inbox events: %w", err)
	}

	p, err := uc.paymentRepo.GetByOrderID(ctx, orderID)
	if err != nil {
		return nil, fmt.Errorf("get payment: %w", err)
	}

	t, err := uc.ticketRepo.GetByOrderID(ctx, orderID)
	if err != nil {
		return nil, fmt.Errorf("get ticket: %w", err)
	}

	return &WorkflowDTO{
		Order:   dto,
		Outbox:  outboxEvents,
		Inbox:   inboxEvents,
		Payment: p,
		Ticket:  t,
	}, nil
}
