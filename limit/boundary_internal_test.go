package limit

import (
	"context"
	"math"
	"strconv"
	"testing"
	"time"
)

// The row of the boundary table (issue #215) for RateOptions.MaxKeys: "the most keys the in-memory
// store holds: 100,000 when zero. A new key past it drops the key closest to a full bucket."
func TestRateOptionsMaxKeysHoldsAtItAndOnePastIt(t *testing.T) {
	// A store of fewer than 16 keys is one shard, so it holds exactly its number. A larger one
	// spreads its keys by hash, so what it promises is never more, and no eviction at half of it.
	for _, m := range []struct{ set, stated int }{{1, 1}, {8, 8}, {15, 15}, {0, 100_000}, {math.MaxInt, math.MaxInt}} {
		t.Run("MaxKeys "+strconv.Itoa(m.stated), func(t *testing.T) {
			l := NewRate(RateOptions{Name: "row", Limit: 5, Period: 24 * time.Hour, MaxKeys: m.set})
			keys := func() (n int) {
				for i := range l.mem.shards {
					n += len(l.mem.shards[i].m)
				}
				return n
			}
			add := func(key string) {
				t.Helper()
				if err := l.Allow(context.Background(), key); err != nil {
					t.Fatalf("Allow(%q) returned %v", key, err)
				}
			}
			exact := m.stated < 2*shardKeys
			within := min(m.stated, 1000)
			if !exact {
				within = min(m.stated/2, 100_000)
			}
			// k0 has spent one request of its bucket and every other key two, so k0 is the closest
			// to full.
			for i := range within {
				add("k" + strconv.Itoa(i))
				if i > 0 {
					add("k" + strconv.Itoa(i))
				}
			}
			if got := keys(); got != within {
				t.Fatalf("after %d keys with MaxKeys %d the store holds %d", within, m.stated, got)
			}
			if m.stated > 200_000 {
				return
			}
			for i := within; i <= m.stated+m.stated/4; i++ {
				add("k" + strconv.Itoa(i))
				add("k" + strconv.Itoa(i))
				if got := keys(); got > m.stated {
					t.Fatalf("after %d keys with MaxKeys %d the store holds %d", i+1, m.stated, got)
				}
				if exact && i == m.stated {
					var buf [17]byte
					k0 := l.mem.held(&buf, []byte("k0"))
					if _, kept := l.mem.shard(k0).m[string(k0)]; kept || keys() != m.stated {
						t.Fatalf("one key past MaxKeys %d: the store holds %d and k0, the closest to full, is kept: %v", m.stated, keys(), kept)
					}
				}
			}
		})
	}
}
