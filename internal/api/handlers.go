package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/kolyapvp/inbox_outbox_saga/internal/infrastructure/postgres"
	"github.com/kolyapvp/inbox_outbox_saga/internal/usecase"

	"github.com/go-chi/chi/v5"
)

const maxRequestBodyBytes = 1 << 20 // 1 MiB

type Handlers struct {
	createOrderUC *usecase.CreateOrder
	getOrderUC    *usecase.GetOrder
	getWorkflowUC *usecase.GetWorkflow
	refundOrderUC *usecase.RefundOrder
}

func NewHandlers(
	createOrderUC *usecase.CreateOrder,
	getOrderUC *usecase.GetOrder,
	getWorkflowUC *usecase.GetWorkflow,
	refundOrderUC *usecase.RefundOrder,
) *Handlers {
	return &Handlers{
		createOrderUC: createOrderUC,
		getOrderUC:    getOrderUC,
		getWorkflowUC: getWorkflowUC,
		refundOrderUC: refundOrderUC,
	}
}

func (h *Handlers) CreateOrder(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)

	var req struct {
		UserID  string  `json:"user_id"`
		Amount  float64 `json:"amount"`
		From    string  `json:"from"`
		To      string  `json:"to"`
		Date    string  `json:"date"`
		Time    string  `json:"time"`
		Airline string  `json:"airline"`
	}

	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	params := usecase.CreateOrderParams{
		UserID:  req.UserID,
		Amount:  req.Amount,
		From:    req.From,
		To:      req.To,
		Date:    req.Date,
		Time:    req.Time,
		Airline: req.Airline,
	}

	id, err := h.createOrderUC.Execute(r.Context(), params)
	if err != nil {
		handleUsecaseError(w, "create order", err)
		return
	}

	writeJSON(w, http.StatusCreated, map[string]string{
		"status":   "CREATED",
		"order_id": id,
	})
}

func (h *Handlers) GetOrder(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing order id")
		return
	}

	order, err := h.getOrderUC.Execute(r.Context(), id)
	if err != nil {
		handleUsecaseError(w, "get order", err)
		return
	}

	setNoCacheHeaders(w)
	writeJSON(w, http.StatusOK, order)
}

func (h *Handlers) GetWorkflow(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing order id")
		return
	}

	workflow, err := h.getWorkflowUC.Execute(r.Context(), id)
	if err != nil {
		handleUsecaseError(w, "get workflow", err)
		return
	}

	setNoCacheHeaders(w)
	writeJSON(w, http.StatusOK, workflow)
}

func (h *Handlers) RefundOrder(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing order id")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req struct {
		Reason string `json:"reason"`
	}
	if err := decodeStrictJSON(r.Body, &req); err != nil && !errors.Is(err, io.EOF) {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	params := usecase.RefundOrderParams{
		OrderID: id,
		Reason:  req.Reason,
	}

	if err := h.refundOrderUC.Execute(r.Context(), params); err != nil {
		handleUsecaseError(w, "refund order", err)
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]string{"status": "refund_initiated"})
}

func decodeStrictJSON(body io.Reader, dst any) error {
	dec := json.NewDecoder(body)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON content")
	}
	return nil
}

func handleUsecaseError(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, usecase.ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, postgres.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "order not found")
	default:
		slog.Error("request failed", "operation", op, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
	}
}

func setNoCacheHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		slog.Error("failed to encode JSON response", "error", err)
	}
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
