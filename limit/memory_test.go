package limit

import (
	"context"
	"hash/maphash"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
)

// The in-memory store's bound under a client that rotates keys (ADR 0055).

func TestAClientRotatingKeysNeverGrowsTheMemoryStorePastMaxKeys(t *testing.T) {
	b := newMemoryBuckets(512)
	now := time.Unix(1_700_000_000, 0)
	allowed := 0
	for i := range 100_000 {
		if b.take([]byte("k"+strconv.Itoa(i)), now, 5, time.Second, 1).Allowed {
			allowed++
		}
	}
	total := 0
	for i := range b.shards {
		n := len(b.shards[i].m)
		if n > b.cap {
			t.Fatalf("shard %d holds %d keys, over its %d", i, n, b.cap)
		}
		total += n
	}
	t.Logf("100,000 keys rotated through a store of 512: %d held, %d allowed", total, allowed)
	if total > 512 || allowed != 100_000 {
		t.Fatalf("held %d keys, allowed %d", total, allowed)
	}
}

func TestEvictionDropsTheKeysWhoseBucketIsFullBeforeAKeyThatIsStillLimited(t *testing.T) {
	b := newMemoryBuckets(8 * memShards) // 8 keys a shard
	shardOf := func(k string) uint64 { return maphash.Bytes(b.seed, []byte(k)) % memShards }
	hot := "hot"
	var same []string
	for i := 0; len(same) < 8; i++ {
		if k := "k" + strconv.Itoa(i); shardOf(k) == shardOf(hot) {
			same = append(same, k)
		}
	}
	t0 := time.Unix(1_700_000_000, 0)
	for range 10 {
		b.take([]byte(hot), t0, 10, time.Second, 1)
	}
	for _, k := range same[:7] {
		b.take([]byte(k), t0, 10, time.Second, 1)
	}
	if d := b.take([]byte(hot), t0, 10, time.Second, 1); d.Allowed {
		t.Fatal("the hot key was not limited")
	}
	now := t0.Add(2 * time.Second) // the seven have refilled; the hot key has not
	if !b.take([]byte(same[7]), now, 10, time.Second, 1).Allowed {
		t.Fatal("a new key was refused")
	}
	// Two seconds earned the hot key two requests back; a key evicted and made afresh would have nine left.
	if d := b.take([]byte(hot), now, 10, time.Second, 1); !d.Allowed || d.Remaining != 1 {
		t.Fatalf("the hot key lost its state to eviction: %+v", d)
	}
	if n := len(b.shards[shardOf(hot)].m); n != 2 {
		t.Fatalf("the shard holds %d keys, want the hot key and the new one", n)
	}
}

func TestAFloodOfFreshKeysDoesNotResetTheBucketOfAKeyThatIsBeingRefused(t *testing.T) {
	b := newMemoryBuckets(8 * memShards) // 8 keys a shard
	shardOf := func(k string) uint64 { return maphash.Bytes(b.seed, []byte(k)) % memShards }
	t0 := time.Unix(1_700_000_000, 0)
	for range 10 {
		b.take([]byte("victim"), t0, 10, time.Second, 1)
	}
	flooded := 0
	for i := 0; flooded < 10_000; i++ {
		k := "k" + strconv.Itoa(i)
		if shardOf(k) != shardOf("victim") {
			continue
		}
		flooded++
		b.take([]byte(k), t0, 10, time.Second, 1)
		if d := b.take([]byte("victim"), t0, 10, time.Second, 1); d.Allowed {
			t.Fatalf("after %d keys of the flood the refused key was let through again: %+v", flooded, d)
		}
	}
	if n := len(b.shards[shardOf("victim")].m); n > b.cap {
		t.Fatalf("the shard holds %d keys, over its %d", n, b.cap)
	}
}

func TestARequestWithNoAddressDoesNotShareTheBucketOfTheLoopbackPrefix(t *testing.T) {
	l := NewRate(RateOptions{Name: "api", Limit: 1, Period: time.Hour})
	ctx := context.Background()
	if d, err := l.takeAddr(ctx, bites.Request{}); err != nil || !d.Allowed {
		t.Fatalf("%+v %v", d, err)
	}
	// ::1 is keyed by ::/64: the tag 0xff and eight zero bytes.
	loopback := []byte{0xff, 0, 0, 0, 0, 0, 0, 0, 0}
	if d := l.mem.take(loopback, time.Now(), 1, time.Hour, 1); !d.Allowed {
		t.Fatalf("a request with no address spent the bucket of ::/64: %+v", d)
	}
}

// TestTheMemoryStoreHoldsAKeyInAboutFiftyBytes is the measurement behind MaxKeys's "about 5 MB" of
// client addresses: the heap after a collection, before and after 100,000 keys (49 B a key for
// IPv4 and 50 B for IPv6 when it was written; the ceiling leaves room for a runtime's map layout to
// change).
func TestTheMemoryStoreHoldsAKeyInAboutFiftyBytes(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes the heap")
	}
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	b := newMemoryBuckets(100_000)
	now := time.Unix(1_700_000_000, 0)
	for i := range 100_000 {
		b.take([]byte{0x20, 1, 0xd, 0xb8, 0, byte(i >> 16), byte(i >> 8), byte(i)}, now, 5, time.Second, 1)
	}
	runtime.GC()
	runtime.ReadMemStats(&m1)
	per := int64(m1.HeapAlloc-m0.HeapAlloc) / 100_000
	runtime.KeepAlive(b)
	t.Logf("the in-memory store holds an IPv6 key in %d B", per)
	if per > 64 {
		t.Fatalf("%d B a key, over the ceiling of 64", per)
	}
}

func TestAKeyOfAnySizeIsHeldInAboutAsMuchAsAShortOne(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes the heap")
	}
	heap := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	l := NewRate(RateOptions{Name: "api", Limit: 1, Period: time.Hour})
	ctx := context.Background()
	body := strings.Repeat("e", 900<<10)
	before := heap()
	for i := range 300 {
		if err := l.Allow(ctx, strconv.Itoa(i)+body); err != nil {
			t.Fatal(err)
		}
	}
	if grew := heap() - before; grew > 2<<20 {
		t.Fatalf("300 keys of 900 KiB hold %d B", grew)
	}
	before = heap()
	for i := range 100_000 {
		l.mem.take([]byte("a-key-of-more-than-thirty-two-bytes:"+strconv.Itoa(i)), time.Unix(1_700_000_000, 0), 1, time.Hour, 1)
	}
	per := (heap() - before) / 100_000
	runtime.KeepAlive(l)
	t.Logf("the in-memory store holds a long key in %d B", per)
	if per > 80 {
		t.Fatalf("%d B a long key, over the ceiling of 80", per)
	}
}

func TestLongKeysHaveBucketsOfTheirOwnAndResetAndNoAllocationWhenSeen(t *testing.T) {
	l := NewRate(RateOptions{Name: "api", Limit: 1, Period: time.Hour})
	ctx := context.Background()
	a, b := strings.Repeat("x", 100)+"a", strings.Repeat("x", 100)+"b"
	if l.Allow(ctx, a) != nil || l.Allow(ctx, b) != nil || l.Allow(ctx, a) == nil || l.Allow(ctx, b) == nil {
		t.Fatal("two long keys that differ in their last byte share a bucket, or one is not limited")
	}
	// The form a long key is kept in, given as a key, is not that key's bucket.
	var buf [17]byte
	if err := l.Allow(ctx, string(l.mem.held(&buf, []byte(a)))); err != nil {
		t.Fatalf("a key that is another key's kept form met its bucket: %v", err)
	}
	if err := l.Reset(ctx, a); err != nil || l.Allow(ctx, a) != nil {
		t.Fatal("Reset did not forget a long key")
	}
	now := time.Unix(1_700_000_000, 0)
	key := []byte(a)
	if n := testing.AllocsPerRun(100, func() { l.mem.take(key, now, 1000, time.Millisecond, 1) }); n != 0 {
		t.Fatalf("a long key that was seen costs %v allocations", n)
	}
}

func TestTheMemoryStoreNeverHoldsMoreThanMaxKeys(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	held := func(b *memoryBuckets) (n int) {
		for i := range b.shards {
			n += len(b.shards[i].m)
		}
		return n
	}
	for _, maxKeys := range []int{1, 2, 8, 15, 16, 63, 64, 65, 127, 511, 512, 513, 4096, 100_000} {
		b := newMemoryBuckets(maxKeys)
		for i := range 3*maxKeys + 200 {
			b.take([]byte("k"+strconv.Itoa(i)), now, 5, time.Second, 1)
			if i == maxKeys-1 && maxKeys < 16 && held(b) != maxKeys {
				t.Fatalf("MaxKeys %d: holds %d of %d keys", maxKeys, held(b), maxKeys)
			}
			if i <= maxKeys && held(b) > maxKeys {
				t.Fatalf("MaxKeys %d: holds %d after %d keys", maxKeys, held(b), i+1)
			}
		}
		if n := held(b); n > maxKeys {
			t.Fatalf("MaxKeys %d: holds %d keys", maxKeys, n)
		}
	}
}
