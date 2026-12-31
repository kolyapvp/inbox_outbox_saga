package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kolyapvp/inbox_outbox_saga/internal/api"
	"github.com/kolyapvp/inbox_outbox_saga/internal/domain/order"
	"github.com/kolyapvp/inbox_outbox_saga/internal/domain/outbox"
	"github.com/kolyapvp/inbox_outbox_saga/internal/infrastructure/postgres"
	"github.com/kolyapvp/inbox_outbox_saga/internal/usecase"
)

type stubTx struct{}

func (stubTx) WithinTransaction(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}

type stubOrderRepo struct {
	orders map[string]*order.Order
}

func (r *stubOrderRepo) Create(_ context.Context, o *order.Order) error {
	r.orders[o.ID] = o
	return nil
}

func (r *stubOrderRepo) GetByID(_ context.Context, id string) (*order.Order, error) {
	o, ok := r.orders[id]
	if !ok {
		return nil, postgres.ErrNotFound
	}
	return o, nil
}

func (r *stubOrderRepo) UpdateStatus(_ context.Context, id, status string) error {
	o, ok := r.orders[id]
	if !ok {
		return postgres.ErrNotFound
	}
	o.Status = status
	return nil
}

type stubOutboxRepo struct {
	events []*outbox.Event
}

func (r *stubOutboxRepo) Create(_ context.Context, e *outbox.Event) error {
	r.events = append(r.events, e)
	return nil
}

func newTestRouter() (http.Handler, *stubOrderRepo, *stubOutboxRepo) {
	orderRepo := &stubOrderRepo{orders: make(map[string]*order.Order)}
	outboxRepo := &stubOutboxRepo{}

	createUC := usecase.NewCreateOrder(stubTx{}, orderRepo, outboxRepo)
	getUC := usecase.NewGetOrder(nil, orderRepo)
	refundUC := usecase.NewRefundOrder(stubTx{}, orderRepo, outboxRepo)

	handlers := api.NewHandlers(createUC, getUC, nil, refundUC)
	return api.NewRouterWithStore(handlers, nil), orderRepo, outboxRepo
}

func TestAPI_OrderLifecycleAndValidation(t *testing.T) {
	router, _, outboxRepo := newTestRouter()

	// Health check
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health = %d, want 200", rec.Code)
	}

	// Invalid amount -> 400
	badReq := httptest.NewRequest(http.MethodPost, "/orders", strings.NewReader(`{"user_id":"u1","amount":-10}`))
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, badReq)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /orders invalid amount = %d, want 400", rec.Code)
	}

	// Trailing garbage JSON -> 400
	trailingReq := httptest.NewRequest(http.MethodPost, "/orders", strings.NewReader(`{"user_id":"u1","amount":100}{"extra":1}`))
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, trailingReq)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /orders trailing json = %d, want 400", rec.Code)
	}

	// Valid order creation -> 201 + outbox event recorded
	payload := `{"user_id":"u1","amount":150.5,"from":"MOW","to":"LED"}`
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/orders", bytes.NewBufferString(payload)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /orders = %d (body=%s), want 201", rec.Code, rec.Body.String())
	}
	var created map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	orderID := created["order_id"]
	if orderID == "" || len(outboxRepo.events) != 1 {
		t.Fatalf("expected order_id and 1 outbox event, got id=%q events=%d", orderID, len(outboxRepo.events))
	}

	// GET existing order -> 200
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/orders/"+orderID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /orders/%s = %d, want 200", orderID, rec.Code)
	}

	// GET missing order -> 404
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/orders/does-not-exist", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET missing order = %d, want 404", rec.Code)
	}

	// POST refund with empty body -> 202
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/orders/"+orderID+"/refund", nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST refund = %d, want 202", rec.Code)
	}
	if len(outboxRepo.events) != 2 || outboxRepo.events[1].EventType != "RefundInitiated" {
		t.Fatalf("expected RefundInitiated outbox event, got %+v", outboxRepo.events)
	}
}
