package usecase

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/kolyapvp/inbox_outbox_saga/internal/domain/outbox"
	"github.com/kolyapvp/inbox_outbox_saga/internal/infrastructure/postgres"
	pkgoutbox "github.com/kolyapvp/inbox_outbox_saga/pkg/outbox"

	"github.com/google/uuid"
)

// OrderStatusUpdater updates an order's status inside the active transaction.
type OrderStatusUpdater interface {
	UpdateStatus(ctx context.Context, id string, status string) error
}

type RefundOrder struct {
	txManager  postgres.Transactor
	orderRepo  OrderStatusUpdater
	outboxRepo OutboxWriter
}

func NewRefundOrder(
	txManager postgres.Transactor,
	orderRepo OrderStatusUpdater,
	outboxRepo OutboxWriter,
) *RefundOrder {
	return &RefundOrder{
		txManager:  txManager,
		orderRepo:  orderRepo,
		outboxRepo: outboxRepo,
	}
}

type RefundOrderParams struct {
	OrderID string `json:"order_id"`
	Reason  string `json:"reason"`
}

type RefundEvent struct {
	OrderID   string    `json:"order_id"`
	Reason    string    `json:"reason"`
	Timestamp time.Time `json:"timestamp"`
}

func (uc *RefundOrder) Execute(ctx context.Context, params RefundOrderParams) error {
	if strings.TrimSpace(params.OrderID) == "" {
		return fmt.Errorf("%w: order_id is required", ErrInvalidInput)
	}

	now := time.Now().UTC()
	eventPayload := RefundEvent{
		OrderID:   params.OrderID,
		Reason:    params.Reason,
		Timestamp: now,
	}

	payload, err := json.Marshal(eventPayload)
	if err != nil {
		return fmt.Errorf("marshal refund event: %w", err)
	}

	outboxEvent := &outbox.Event{
		ID:            uuid.New().String(),
		EventType:     "RefundInitiated",
		Payload:       payload,
		Status:        pkgoutbox.StatusNew,
		CorrelationID: params.OrderID,
		Producer:      "order-service",
		CreatedAt:     now,
	}

	err = uc.txManager.WithinTransaction(ctx, func(txCtx context.Context) error {
		if updateErr := uc.orderRepo.UpdateStatus(txCtx, params.OrderID, "REFUND_PENDING"); updateErr != nil {
			return updateErr
		}
		if outboxErr := uc.outboxRepo.Create(txCtx, outboxEvent); outboxErr != nil {
			return outboxErr
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("transaction failed: %w", err)
	}

	return nil
}
