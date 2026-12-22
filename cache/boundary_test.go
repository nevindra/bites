package cache_test

import (
	"context"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites/cache"
	"github.com/nevindra/bites/cache/cachetest"
)

// The rows of the boundary table (issue #215) for MemoryOptions, and for the longest
// ComputeTimeout. The rows of cache.Options that reach a Store are in cachetest.TestStore.

// MemoryOptions.MaxEntries: "the most values held, past which the least recently used goes, and
// apart from them the most locks held, past which Add is an error. Zero means 10,000."
func TestMemoryOptionsMaxEntriesHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct{ set, stated int }{{1, 1}, {100, 100}, {0, 10_000}, {math.MaxInt, math.MaxInt}} {
		t.Run("MaxEntries "+strconv.Itoa(m.stated), func(t *testing.T) {
			s := cache.NewMemory(cache.MemoryOptions{MaxEntries: m.set, MaxBytes: math.MaxInt64})
			ctx := context.Background()
			n := min(m.stated, 20_000)
			for i := range n {
				if err := s.Set(ctx, "v"+strconv.Itoa(i), nil, time.Hour); err != nil {
					t.Fatalf("Set %d returned %v", i, err)
				}
				if ok, err := s.Add(ctx, "l"+strconv.Itoa(i), nil, time.Hour); err != nil || !ok {
					t.Fatalf("Add %d of MaxEntries %d returned %v, %v", i+1, m.stated, ok, err)
				}
			}
			if st := s.Stats(); st.Entries != n || st.Locks != n || st.Evictions != 0 {
				t.Fatalf("after %d values and %d locks with MaxEntries %d: %+v", n, n, m.stated, st)
			}
			if m.stated > n {
				return
			}
			if _, err := s.Add(ctx, "one more lock", nil, time.Hour); err == nil {
				t.Fatalf("one lock past MaxEntries %d was added", m.stated)
			}
			if err := s.Set(ctx, "one more", nil, time.Hour); err != nil {
				t.Fatalf("one value past MaxEntries %d returned %v", m.stated, err)
			}
			if _, ok, _ := s.Get(ctx, "v0"); ok || s.Stats().Entries != m.stated {
				t.Fatalf("one value past MaxEntries %d: the store holds %d and kept the oldest: %v", m.stated, s.Stats().Entries, ok)
			}
		})
	}
}

// MemoryOptions.MaxBytes: "the most bytes held, counting each entry's key, value and a fixed 128
// bytes of bookkeeping ... A single entry larger than MaxBytes is an error from Set. Zero means
// 64 MiB."
func TestMemoryOptionsMaxBytesHoldsAtItAndOnePastIt(t *testing.T) {
	const beside = 1 + 128 // a key of one byte and the bookkeeping
	for _, m := range []struct {
		name   string
		set    int64
		stated int64
	}{{"1 KiB", 1 << 10, 1 << 10}, {"the default", 0, 64 << 20}, {"MaxInt64", math.MaxInt64, math.MaxInt64}} {
		t.Run("MaxBytes "+m.name, func(t *testing.T) {
			s := cache.NewMemory(cache.MemoryOptions{MaxBytes: m.set})
			ctx := context.Background()
			if m.stated == math.MaxInt64 {
				for _, k := range []string{"a", "b"} {
					if err := s.Set(ctx, k, make([]byte, 1<<20), time.Hour); err != nil {
						t.Fatalf("Set returned %v", err)
					}
				}
				if st := s.Stats(); st.Entries != 2 {
					t.Fatalf("MaxBytes MaxInt64 holds %d entries of 2", st.Entries)
				}
				return
			}
			whole := int(m.stated) - beside
			if err := s.Set(ctx, "a", make([]byte, whole), time.Hour); err != nil {
				t.Fatalf("an entry that weighs MaxBytes %d returned %v", m.stated, err)
			}
			if st := s.Stats(); st.Bytes != m.stated || st.Entries != 1 {
				t.Fatalf("an entry that weighs MaxBytes %d: %+v", m.stated, st)
			}
			if err := s.Set(ctx, "b", make([]byte, whole+1), time.Hour); err == nil {
				t.Fatalf("an entry one byte past MaxBytes %d was stored", m.stated)
			}
			if err := s.Set(ctx, "c", nil, time.Hour); err != nil {
				t.Fatalf("Set returned %v", err)
			}
			if st := s.Stats(); st.Bytes > m.stated || st.Entries != 1 {
				t.Fatalf("one entry past MaxBytes %d: %+v", m.stated, st)
			}
		})
	}
}

// ttlStore is a Store that is not a Memory to the Cache, so a write leaves its note, and records
// how long each note was to live.
type ttlStore struct {
	cache.Store
	mu    sync.Mutex
	notes []time.Duration
}

func (s *ttlStore) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if strings.Contains(key, ":t:") {
		s.mu.Lock()
		s.notes = append(s.notes, ttl)
		s.mu.Unlock()
	}
	return s.Store.Set(ctx, key, value, ttl)
}

// Options.ComputeTimeout: "bounds the function of a Remember", and a write keeps its note "for
// twice ComputeTimeout plus a second". No most is stated, and twice the longest duration wraps.
func TestOptionsComputeTimeoutHoldsAtItsLongest(t *testing.T) {
	for _, m := range []struct {
		name        string
		set, noteOf time.Duration
	}{
		{"a minute", time.Minute, 2*time.Minute + time.Second},
		{"half of MaxInt64 and more", math.MaxInt64/2 + 1, math.MaxInt64},
		{"MaxInt64", math.MaxInt64, math.MaxInt64},
	} {
		t.Run("ComputeTimeout of "+m.name, func(t *testing.T) {
			ctx, _ := cachetest.Context(t)
			s := &ttlStore{Store: cache.NewMemory(cache.MemoryOptions{})}
			c := cache.New(cache.Options{Store: s, ComputeTimeout: m.set, Log: slog.New(slog.DiscardHandler)})
			for _, o := range [][]cache.RememberOption{nil, {cache.Exclusive()}} {
				key := "plain"
				if o != nil {
					key = "exclusive"
				}
				v, err := c.Remember(ctx, key, time.Hour, func(ctx context.Context) (string, error) {
					return "made", ctx.Err()
				}, o...)
				if err != nil || v != "made" {
					t.Fatalf("%s Remember returned %q, %v", key, v, err)
				}
			}
			if err := c.Set(ctx, "k", "v", time.Hour); err != nil {
				t.Fatalf("Set returned %v", err)
			}
			if len(s.notes) == 0 || s.notes[len(s.notes)-1] != m.noteOf {
				t.Fatalf("the note of a write lives %v, want %v", s.notes, m.noteOf)
			}
		})
	}
}
