package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	maxIdempotencyKeyLen = 128
	lockTTL              = 10 * time.Second
	completedTTL         = 24 * time.Hour
)

// ErrKeyNotFound is returned by IdempotencyStore.Get when the key does not exist.
var ErrKeyNotFound = errors.New("idempotency key not found")

// IdempotencyStore abstracts the backing store used by the idempotency middleware.
type IdempotencyStore interface {
	Get(ctx context.Context, key string) (string, error)
	SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
}

// RedisIdempotencyStore adapts *redis.Client to IdempotencyStore.
type RedisIdempotencyStore struct {
	client *redis.Client
}

func NewRedisIdempotencyStore(client *redis.Client) *RedisIdempotencyStore {
	return &RedisIdempotencyStore{client: client}
}

func (s *RedisIdempotencyStore) Get(ctx context.Context, key string) (string, error) {
	val, err := s.client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", ErrKeyNotFound
	}
	return val, err
}

func (s *RedisIdempotencyStore) SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	return s.client.SetNX(ctx, key, value, ttl).Result()
}

func (s *RedisIdempotencyStore) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	return s.client.Set(ctx, key, value, ttl).Err()
}

func (s *RedisIdempotencyStore) Delete(ctx context.Context, key string) error {
	return s.client.Del(ctx, key).Err()
}

// Idempotency returns HTTP middleware backed by Redis.
func Idempotency(redisClient *redis.Client) func(http.Handler) http.Handler {
	return IdempotencyWithStore(NewRedisIdempotencyStore(redisClient))
}

// IdempotencyWithStore returns HTTP middleware that deduplicates state-changing
// requests carrying an Idempotency-Key header.
func IdempotencyWithStore(store IdempotencyStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost && r.Method != http.MethodPut && r.Method != http.MethodPatch {
				next.ServeHTTP(w, r)
				return
			}

			key := r.Header.Get("Idempotency-Key")
			if key == "" {
				next.ServeHTTP(w, r)
				return
			}
			if len(key) > maxIdempotencyKeyLen {
				writeJSON(w, http.StatusBadRequest, map[string]string{
					"error": "idempotency key too long",
				})
				return
			}

			idemKey := fmt.Sprintf("idempotency:%s", key)
			ctx := r.Context()

			val, err := store.Get(ctx, idemKey)
			if err == nil {
				w.Header().Set("X-Idempotency-Hit", "true")
				writeJSON(w, http.StatusConflict, map[string]string{
					"error":             "request already processed",
					"original_response": val,
				})
				return
			}
			if !errors.Is(err, ErrKeyNotFound) {
				// Fail open on transient store error to avoid blocking healthy writes.
				next.ServeHTTP(w, r)
				return
			}

			acquired, err := store.SetNX(ctx, idemKey, "PROCESSING", lockTTL)
			if err != nil || !acquired {
				writeJSON(w, http.StatusConflict, map[string]string{
					"error": "concurrent request",
				})
				return
			}

			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(rec, r)

			if rec.status >= http.StatusInternalServerError {
				// Release lock so transient 5xx failures can be safely retried.
				_ = store.Delete(ctx, idemKey)
				return
			}

			_ = store.Set(ctx, idemKey, "COMPLETED", completedTTL)
		})
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
