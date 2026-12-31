package grpc

import (
	"context"

	"github.com/kolyapvp/inbox_outbox_saga/internal/usecase"

	"google.golang.org/grpc"
)

// CreateOrderRequest mirrors the order.proto request message.
type CreateOrderRequest struct {
	UserID string
	Amount float64
}

// CreateOrderResponse mirrors the order.proto response message.
type CreateOrderResponse struct {
	OrderID string
	Status  string
}

// ServiceServer adapts the CreateOrder use case to a gRPC handler skeleton.
type ServiceServer struct {
	useCase *usecase.CreateOrder
}

func NewServiceServer(uc *usecase.CreateOrder) *ServiceServer {
	return &ServiceServer{useCase: uc}
}

func (s *ServiceServer) CreateOrder(ctx context.Context, req *CreateOrderRequest) (*CreateOrderResponse, error) {
	id, err := s.useCase.Execute(ctx, usecase.CreateOrderParams{
		UserID: req.UserID,
		Amount: req.Amount,
	})
	if err != nil {
		return nil, err
	}

	return &CreateOrderResponse{
		OrderID: id,
		Status:  "created",
	}, nil
}

// Register is a placeholder for protoc-generated service registration.
func Register(_ *grpc.Server, _ *ServiceServer) {}
