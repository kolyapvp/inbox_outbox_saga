package outbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kolyapvp/inbox_outbox_saga/pkg/outbox"
)

type memoryStore struct {
	mu             sync.Mutex
	events         []*outbox.Event
	processedIDs   []string
	failedIDs      []string
	reclaimedCount int64
	reclaimCalls   int
	fetchErr       error
}

func (s *memoryStore) Create(_ context.Context, e *outbox.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
	return nil
}

func (s *memoryStore) FetchBatch(_ context.Context, limit int) ([]*outbox.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fetchErr != nil {
		return nil, s.fetchErr
	}
	var batch []*outbox.Event
	for _, e := range s.events {
		if e.Status == outbox.StatusNew && len(batch) < limit {
			e.Status = outbox.StatusProcessing
			cp := *e
			batch = append(batch, &cp)
		}
	}
	return batch, nil
}

func (s *memoryStore) MarkProcessed(_ context.Context, ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.processedIDs = append(s.processedIDs, ids...)
	for _, id := range ids {
		for _, e := range s.events {
			if e.ID == id {
				e.Status = outbox.StatusProcessed
			}
		}
	}
	return nil
}

func (s *memoryStore) MarkFailed(_ context.Context, ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failedIDs = append(s.failedIDs, ids...)
	for _, id := range ids {
		for _, e := range s.events {
			if e.ID == id {
				e.Status = outbox.StatusNew
			}
		}
	}
	return nil
}

func (s *memoryStore) ReclaimStuck(_ context.Context, _ time.Duration) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reclaimCalls++
	var count int64
	for _, e := range s.events {
		if e.Status == outbox.StatusProcessing {
			e.Status = outbox.StatusNew
			count++
		}
	}
	s.reclaimedCount += count
	return count, nil
}

type fakePublisher struct {
	mu      sync.Mutex
	sent    []publishedMsg
	failIDs map[string]error
}

type publishedMsg struct {
	key   string
	value []byte
}

func (p *fakePublisher) Publish(_ context.Context, key, value []byte) error {
	var env outbox.Envelope
	if err := json.Unmarshal(value, &env); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err, ok := p.failIDs[env.ID]; ok {
		return err
	}
	p.sent = append(p.sent, publishedMsg{key: string(key), value: value})
	return nil
}

func TestRelay_ProcessBatch_PartialFailure(t *testing.T) {
	store := &memoryStore{
		events: []*outbox.Event{
			{
				ID:            "ev-1",
				EventType:     "OrderCreated",
				Payload:       []byte(`{"order_id":"ord-1"}`),
				Status:        outbox.StatusNew,
				CorrelationID: "ord-1",
				Producer:      "order-service",
			},
			{
				ID:            "ev-2",
				EventType:     "OrderCreated",
				Payload:       []byte(`{"order_id":"ord-2"}`),
				Status:        outbox.StatusNew,
				CorrelationID: "ord-2",
				Producer:      "order-service",
			},
		},
	}

	pub := &fakePublisher{
		failIDs: map[string]error{"ev-2": errors.New("kafka unavailable")},
	}

	var publishedCount, errorCount atomic.Int64
	relay := outbox.NewRelay(store, pub, outbox.RelayConfig{
		BatchSize: 10,
		Hooks: outbox.Hooks{
			OnPublished: func(*outbox.Event) { publishedCount.Add(1) },
			OnError:     func(*outbox.Event, error) { errorCount.Add(1) },
		},
	})

	if err := relay.ProcessBatch(t.Context()); err != nil {
		t.Fatalf("ProcessBatch returned unexpected error: %v", err)
	}

	if publishedCount.Load() != 1 || errorCount.Load() != 1 {
		t.Fatalf("got hooks published=%d error=%d, want 1 and 1", publishedCount.Load(), errorCount.Load())
	}
	if len(store.processedIDs) != 1 || store.processedIDs[0] != "ev-1" {
		t.Fatalf("processedIDs = %v, want [ev-1]", store.processedIDs)
	}
	if len(store.failedIDs) != 1 || store.failedIDs[0] != "ev-2" {
		t.Fatalf("failedIDs = %v, want [ev-2]", store.failedIDs)
	}
	if len(pub.sent) != 1 || pub.sent[0].key != "ord-1" {
		t.Fatalf("sent messages = %+v, want key ord-1", pub.sent)
	}

	var env outbox.Envelope
	if err := json.Unmarshal(pub.sent[0].value, &env); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if env.ID != "ev-1" || env.Type != "OrderCreated" || env.CorrelationID != "ord-1" {
		t.Fatalf("unexpected envelope: %+v", env)
	}
}

func TestRelay_ReclaimsStuckEventsBeforeFetching(t *testing.T) {
	store := &memoryStore{
		events: []*outbox.Event{
			{
				ID:        "ev-stuck",
				EventType: "OrderCreated",
				Payload:   []byte(`{}`),
				Status:    outbox.StatusProcessing,
				Producer:  "order-service",
			},
		},
	}
	pub := &fakePublisher{}

	var reclaimed atomic.Int64
	relay := outbox.NewRelay(store, pub, outbox.RelayConfig{
		StuckTimeout: time.Minute,
		Hooks: outbox.Hooks{
			OnReclaimed: func(n int64) { reclaimed.Add(n) },
		},
	})

	if err := relay.ProcessBatch(t.Context()); err != nil {
		t.Fatalf("ProcessBatch error: %v", err)
	}
	if reclaimed.Load() != 1 {
		t.Fatalf("reclaimed = %d, want 1", reclaimed.Load())
	}
	if len(store.processedIDs) != 1 || store.processedIDs[0] != "ev-stuck" {
		t.Fatalf("expected reclaimed event to be published, got processedIDs=%v", store.processedIDs)
	}
}

func TestRelay_RunStopsCleanlyOnCancel(t *testing.T) {
	store := &memoryStore{
		events: []*outbox.Event{
			{ID: "ev-run", EventType: "OrderCreated", Payload: []byte(`{}`), Status: outbox.StatusNew},
		},
	}
	pub := &fakePublisher{}

	ctx, cancel := context.WithCancel(t.Context())
	relay := outbox.NewRelay(store, pub, outbox.RelayConfig{
		PollInterval: 10 * time.Millisecond,
		Hooks: outbox.Hooks{
			OnPublished: func(*outbox.Event) { cancel() },
		},
	})

	var wg sync.WaitGroup
	var runErr error
	wg.Go(func() {
		runErr = relay.Run(ctx)
	})
	wg.Wait()

	if runErr != nil {
		t.Fatalf("Run returned unexpected error: %v", runErr)
	}
	if len(store.processedIDs) != 1 {
		t.Fatalf("expected 1 processed event, got %v", store.processedIDs)
	}
}
