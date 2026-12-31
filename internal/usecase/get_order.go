package usecase

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/kolyapvp/inbox_outbox_saga/internal/domain/order"

	"github.com/redis/go-redis/v9"
)

type OrderDTO struct {
	ID          string    `json:"id"`
	UserID      string    `json:"user_id"`
	TotalAmount float64   `json:"total_amount"`
	Status      string    `json:"status"`
	FromCity    string    `json:"from_city"`
	ToCity      string    `json:"to_city"`
	TravelDate  string    `json:"travel_date"`
	TravelTime  string    `json:"travel_time"`
	Airline     string    `json:"airline"`
	CreatedAt   time.Time `json:"created_at"`
}

// OrderGetter fetches an order by ID.
type OrderGetter interface {
	GetByID(ctx context.Context, id string) (*order.Order, error)
}

type GetOrder struct {
	redisClient *redis.Client
	orderRepo   OrderGetter
}

func NewGetOrder(redisClient *redis.Client, orderRepo OrderGetter) *GetOrder {
	return &GetOrder{
		redisClient: redisClient,
		orderRepo:   orderRepo,
	}
}

func (uc *GetOrder) Execute(ctx context.Context, orderID string) (*OrderDTO, error) {
	cacheKey := fmt.Sprintf("order:%s", orderID)

	if uc.redisClient != nil {
		val, err := uc.redisClient.Get(ctx, cacheKey).Result()
		if err == nil {
			var cached OrderDTO
			if err := json.Unmarshal([]byte(val), &cached); err == nil {
				return &cached, nil
			}
		}
	}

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

	if uc.redisClient != nil {
		if data, err := json.Marshal(dto); err == nil {
			// Short TTL (1s) so saga state transitions become visible quickly.
			_ = uc.redisClient.Set(ctx, cacheKey, data, time.Second).Err()
		}
	}

	return dto, nil
}
