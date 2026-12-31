package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/kolyapvp/inbox_outbox_saga/internal/domain/order"
	"github.com/kolyapvp/inbox_outbox_saga/internal/domain/outbox"
	"github.com/kolyapvp/inbox_outbox_saga/internal/infrastructure/postgres"
	pkgoutbox "github.com/kolyapvp/inbox_outbox_saga/pkg/outbox"

	"github.com/google/uuid"
)

// ErrInvalidInput indicates a client-side validation failure.
var ErrInvalidInput = errors.New("invalid input")

// OrderCreator persists a newly created order.
type OrderCreator interface {
	Create(ctx context.Context, o *order.Order) error
}

// OutboxWriter writes an outbox event inside the active transaction.
type OutboxWriter interface {
	Create(ctx context.Context, event *outbox.Event) error
}

type CreateOrder struct {
	txManager  postgres.Transactor
	orderRepo  OrderCreator
	outboxRepo OutboxWriter
}

func NewCreateOrder(
	txManager postgres.Transactor,
	orderRepo OrderCreator,
	outboxRepo OutboxWriter,
) *CreateOrder {
	return &CreateOrder{
		txManager:  txManager,
		orderRepo:  orderRepo,
		outboxRepo: outboxRepo,
	}
}

type CreateOrderParams struct {
	UserID  string  `json:"user_id"`
	Amount  float64 `json:"amount"`
	From    string  `json:"from"`
	To      string  `json:"to"`
	Date    string  `json:"date"`
	Time    string  `json:"time"`
	Airline string  `json:"airline"`
}

func (uc *CreateOrder) Execute(ctx context.Context, params CreateOrderParams) (string, error) {
	if strings.TrimSpace(params.UserID) == "" {
		return "", fmt.Errorf("%w: user_id is required", ErrInvalidInput)
	}
	if math.IsNaN(params.Amount) || math.IsInf(params.Amount, 0) || params.Amount <= 0 {
		return "", fmt.Errorf("%w: amount must be positive", ErrInvalidInput)
	}

	now := time.Now().UTC()
	newOrder := &order.Order{
		ID:          uuid.New().String(),
		UserID:      params.UserID,
		Status:      "CREATED",
		TotalAmount: params.Amount,
		FromCity:    params.From,
		ToCity:      params.To,
		TravelDate:  params.Date,
		TravelTime:  params.Time,
		Airline:     params.Airline,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	payload, err := json.Marshal(newOrder)
	if err != nil {
		return "", fmt.Errorf("marshal order: %w", err)
	}

	outboxEvent := &outbox.Event{
		ID:            uuid.New().String(),
		EventType:     "OrderCreated",
		Payload:       payload,
		Status:        pkgoutbox.StatusNew,
		CorrelationID: newOrder.ID,
		Producer:      "order-service",
		CreatedAt:     now,
	}

	err = uc.txManager.WithinTransaction(ctx, func(txCtx context.Context) error {
		if createErr := uc.orderRepo.Create(txCtx, newOrder); createErr != nil {
			return createErr
		}
		if outboxErr := uc.outboxRepo.Create(txCtx, outboxEvent); outboxErr != nil {
			return outboxErr
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("transaction failed: %w", err)
	}

	return newOrder.ID, nil
}
