package middleware_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kolyapvp/inbox_outbox_saga/internal/api/middleware"
)

type memIdemStore struct {
	mu   sync.Mutex
	data map[string]string
}

func newMemIdemStore() *memIdemStore {
	return &memIdemStore{data: make(map[string]string)}
}

func (s *memIdemStore) Get(_ context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.data[key]
	if !ok {
		return "", middleware.ErrKeyNotFound
	}
	return v, nil
}

func (s *memIdemStore) SetNX(_ context.Context, key, value string, _ time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data[key]; ok {
		return false, nil
	}
	s.data[key] = value
	return true, nil
}

func (s *memIdemStore) Set(_ context.Context, key, value string, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key] = value
	return nil
}

func (s *memIdemStore) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, key)
	return nil
}

func TestIdempotency_DeduplicatesPostAndAllowsRetryAfter5xx(t *testing.T) {
	store := newMemIdemStore()
	var calls atomic.Int32
	failFirst := true

	handler := middleware.IdempotencyWithStore(store)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		if failFirst {
			failFirst = false
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"CREATED"}`))
	}))

	// 1. First call returns 500 -> lock must be released.
	req1 := httptest.NewRequest(http.MethodPost, "/orders", nil)
	req1.Header.Set("Idempotency-Key", "req-123")
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusInternalServerError {
		t.Fatalf("req1 status = %d, want 500", rec1.Code)
	}

	// 2. Retry with same key succeeds (201) because 5xx released the lock.
	req2 := httptest.NewRequest(http.MethodPost, "/orders", nil)
	req2.Header.Set("Idempotency-Key", "req-123")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusCreated {
		t.Fatalf("req2 status = %d, want 201", rec2.Code)
	}

	// 3. Duplicate call returns 409 Conflict with valid JSON and X-Idempotency-Hit header.
	req3 := httptest.NewRequest(http.MethodPost, "/orders", nil)
	req3.Header.Set("Idempotency-Key", "req-123")
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusConflict {
		t.Fatalf("req3 status = %d, want 409", rec3.Code)
	}
	if rec3.Header().Get("X-Idempotency-Hit") != "true" {
		t.Fatalf("expected X-Idempotency-Hit=true")
	}
	var body map[string]string
	if err := json.Unmarshal(rec3.Body.Bytes(), &body); err != nil {
		t.Fatalf("duplicate response is not valid JSON: %v (body=%s)", err, rec3.Body.String())
	}
	if calls.Load() != 2 {
		t.Fatalf("handler calls = %d, want 2", calls.Load())
	}
}

func TestIdempotency_RejectsOverlongKey(t *testing.T) {
	store := newMemIdemStore()
	handler := middleware.IdempotencyWithStore(store)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodPost, "/orders", nil)
	req.Header.Set("Idempotency-Key", strings.Repeat("a", 200))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}
