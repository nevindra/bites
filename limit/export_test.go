package limit

import (
	"context"
	"fmt"
	"sync"

	"github.com/nevindra/bites"
)

// RaceEnabled lets the external tests skip an allocation count the race detector changes.
const RaceEnabled = raceEnabled

// MemoryStore is the in-memory buckets a Rate keeps by default behind the Store interface, so the
// conformance suite of bitetest holds them to the contract it states for every store. A Rate's
// buckets belong to that one Rate; this adapter keeps one set of buckets for each Take.Limiter,
// which is how it keeps the limiters apart, and checks the Cost a Rate never varies.
func MemoryStore() Store { return &memoryStore{} }

type memoryStore struct {
	mu sync.Mutex
	by map[string]*memoryBuckets
}

func (m *memoryStore) Take(ctx context.Context, t Take) (Decision, error) {
	cost := max(t.Cost, 1)
	if t.Cost < 0 || cost > t.Burst {
		return Decision{}, fmt.Errorf("memory store: a Cost of %d from a bucket of %d can never be allowed", t.Cost, t.Burst)
	}
	m.mu.Lock()
	b := m.by[t.Limiter]
	if b == nil {
		if m.by == nil {
			m.by = map[string]*memoryBuckets{}
		}
		b = newMemoryBuckets(defaultMaxKeys)
		m.by[t.Limiter] = b
	}
	m.mu.Unlock()
	return b.take([]byte(t.Key), bites.Now(ctx), t.Burst, t.Interval, cost), nil
}

func (m *memoryStore) Reset(_ context.Context, limiter, key string) error {
	m.mu.Lock()
	b := m.by[limiter]
	m.mu.Unlock()
	if b != nil {
		b.reset([]byte(key))
	}
	return nil
}
