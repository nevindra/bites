package idempotency

import (
	"context"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The in-memory store's bound under a client that sends a new key every request (ADR 0090).

// frozen is a memory store whose clock stands at *now.
func frozen(maxKeys, maxBytes int, now *time.Time) *memory {
	s := newMemory(maxKeys, maxBytes)
	s.now = func(context.Context) time.Time { return *now }
	return s
}

func claimOf(key string, n byte) Claim {
	return Claim{Key: key, Fingerprint: "fp", Token: Token{0: n, 15: 1}, InFlight: time.Minute}
}

func TestAClientFloodingUniqueKeysNeverGrowsTheMemoryStorePastItsBounds(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	s := frozen(1000, 1<<20, &now)
	ans := Answer{Status: 201, ContentType: "application/json", Body: []byte(strings.Repeat("x", 4096))}
	for i := range 100_000 {
		key := "key-" + strconv.Itoa(i)
		if e, err := s.Claim(ctx, claimOf(key, 1)); err != nil || e.State != Claimed {
			t.Fatalf("claim %d: %v %v", i, e.State, err)
		}
		if err := s.Complete(ctx, Completion{Key: key, Fingerprint: "fp", Answer: ans, TTL: time.Hour}); err != nil {
			t.Fatal(err)
		}
		if s.len() > 1000 || s.totalBytes() > 1<<20 {
			t.Fatalf("after %d keys the store holds %d keys and %d bytes", i+1, s.len(), s.totalBytes())
		}
	}
	if s.len() < 200 {
		t.Fatalf("the store holds only %d keys: it drops more than it needs to", s.len())
	}
	if e, _ := s.Claim(ctx, claimOf("key-99999", 1)); e.State != Done {
		t.Fatal("the newest answer was dropped")
	}
	if e, _ := s.Claim(ctx, claimOf("key-0", 1)); e.State != Claimed {
		t.Fatal("the oldest answer was kept past the bound")
	}
	if k, b := s.takeEvicted(); k+b < 99_000 {
		t.Fatalf("%d answers counted as dropped before their expiry", k+b)
	}
}

func TestTheMemoryStoreNeverDropsAClaimToMakeRoomForAnother(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	s := frozen(3, 1<<20, &now)
	for _, k := range []string{"a", "b", "c"} {
		if e, err := s.Claim(ctx, claimOf(k, 1)); err != nil || e.State != Claimed {
			t.Fatal(k, e.State, err)
		}
	}
	if _, err := s.Claim(ctx, claimOf("d", 1)); err != ErrStoreFull {
		t.Fatalf("got %v, want ErrStoreFull", err)
	}
	// a claim past its time is no one's, and makes room
	now = now.Add(2 * time.Minute)
	if e, err := s.Claim(ctx, claimOf("d", 1)); err != nil || e.State != Claimed {
		t.Fatalf("%v %v", e.State, err)
	}
}

func TestACompleteThatFindsNoRoomLeavesTheCallersClaimAsItWas(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	s := frozen(10, 2*(overhead+3), &now) // room for the claims of "a" and "b" and no more
	for _, k := range []string{"a", "b"} {
		if e, err := s.Claim(ctx, claimOf(k, 1)); err != nil || e.State != Claimed {
			t.Fatal(k, e.State, err)
		}
	}
	held := s.totalBytes()
	ans := Answer{Status: 201, Body: []byte("x")}
	if err := s.Complete(ctx, Completion{Key: "a", Fingerprint: "fp", Answer: ans, TTL: time.Hour}); err != ErrStoreFull {
		t.Fatalf("got %v, want ErrStoreFull", err)
	}
	if e, _ := s.Claim(ctx, claimOf("a", 2)); e.State != Running {
		t.Fatalf("the claim was lost: %v", e.State)
	}
	if s.totalBytes() != held || s.len() != 2 {
		t.Fatalf("the store holds %d keys and %d bytes, want 2 and %d", s.len(), s.totalBytes(), held)
	}
}

func TestACompleteThatReplacesAnAnswerCountsItOnce(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	s := frozen(2, 1<<20, &now)
	ans := Answer{Status: 201, Body: []byte("x")}
	for range 3 {
		for _, k := range []string{"a", "b"} { // a full store: each replaces its own entry
			if err := s.Complete(ctx, Completion{Key: k, Fingerprint: "fp", Answer: ans, TTL: time.Hour}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if want := 2 * (overhead + 1 + 2 + 1); s.totalBytes() != want || s.len() != 2 || s.doneLen() != 2 || s.evicted() {
		t.Fatalf("%d keys, %d in the list, %d bytes, want 2, 2 and %d", s.len(), s.doneLen(), s.totalBytes(), want)
	}
}

func TestTheMemoryStoreHoldsAnAnswerOfAFewHundredBytesInUnderAKilobyte(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	const n = 10_000
	s := frozen(n, 64<<20, &now)
	ans := Answer{Status: 201, ContentType: "application/json", Body: []byte(strings.Repeat("x", 200)),
		Headers: []Header{{"Location", "/payments/1"}, {"X-Receipt", "r1"}}}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for i := range n {
		key := strconv.Itoa(i) + strings.Repeat("0", 32-len(strconv.Itoa(i)))
		s.Claim(ctx, Claim{Key: key, Fingerprint: strings.Repeat("f", 64), Token: newToken(), InFlight: time.Minute})
		a := ans
		a.Body = append([]byte(nil), ans.Body...) // the middleware hands the store a body of its own
		a.Headers = append([]Header(nil), ans.Headers...)
		s.Complete(ctx, Completion{Key: key, Fingerprint: strings.Repeat("f", 64), Answer: a, TTL: time.Hour})
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	per := (int64(after.HeapAlloc) - int64(before.HeapAlloc)) / n
	t.Logf("%d B a key for a 200 B body and two headers (the store counts %d B)", per, s.totalBytes()/n)
	if per > 1024 {
		t.Fatalf("%d B a key, want under 1 KiB", per)
	}
	runtime.KeepAlive(s)
}

func TestATokenIsSixteenBytesThatAreNeverZeroAndNeverRepeat(t *testing.T) {
	seen := map[Token]bool{}
	for range 100_000 {
		tk := newToken()
		if tk == (Token{}) || seen[tk] {
			t.Fatalf("the token %s is zero or was made before", tk)
		}
		seen[tk] = true
	}
	if n := testing.AllocsPerRun(1000, func() { _ = newToken() }); n != 0 {
		t.Fatalf("a token costs %v allocations, want none", n)
	}
}

// fill claims and completes the keys first to first+n-1, each the same size.
func fill(t *testing.T, s *memory, first, n int) {
	t.Helper()
	ctx := context.Background()
	for i := first; i < first+n; i++ {
		k := fixedKey(i)
		if e, err := s.Claim(ctx, claimOf(k, 1)); err != nil || e.State != Claimed {
			t.Fatalf("claim %d: %v %v", i, e.State, err)
		}
		if err := s.Complete(ctx, Completion{Key: k, Fingerprint: "fp", Answer: Answer{Status: 201}, TTL: time.Hour}); err != nil {
			t.Fatalf("complete %d: %v", i, err)
		}
	}
}

func fixedKey(i int) string { return strconv.Itoa(1_000_000 + i) }

// kept reports whether the store still has the answer of key i, without claiming it when not.
func kept(s *memory, i int) bool {
	sh := s.shard(fixedKey(i))
	e := sh.m[fixedKey(i)]
	return e != nil && !e.claim
}

func TestTheMemoryStoreHoldsMaxKeysAnswersAndOneMoreDropsTheOldest(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	for _, keys := range []int{1, 2, 127, 128, 511, 512, 4095, 4096, 10_000} {
		s := frozen(keys, 1<<30, &now)
		fill(t, s, 0, keys)
		if s.len() != keys || s.evicted() {
			t.Fatalf("MaxKeys %d: holds %d", keys, s.len())
		}
		fill(t, s, keys, 1)
		if n, _ := s.takeEvicted(); s.len() != keys || n != 1 || kept(s, 0) || !kept(s, keys) || (keys > 1 && !kept(s, 1)) {
			t.Fatalf("MaxKeys %d: one more key left %d keys and dropped %d", keys, s.len(), n)
		}
	}
}

func TestTheMemoryStoreHoldsMaxBytesAndOneEntryMoreDropsTheOldest(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	const entry = overhead + 7 + 2 // a fixedKey and the fingerprint "fp"
	for _, n := range []int{1, 3, 100, 1000, 30_000, 80_000} {
		s := frozen(1<<30, n*entry, &now)
		fill(t, s, 0, n)
		if s.len() != n || s.totalBytes() != n*entry || s.evicted() {
			t.Fatalf("MaxBytes for %d: holds %d keys, %d bytes", n, s.len(), s.totalBytes())
		}
		fill(t, s, n, 1)
		if s.len() != n || s.totalBytes() != n*entry || kept(s, 0) || !kept(s, n) || (n > 1 && !kept(s, 1)) {
			t.Fatalf("MaxBytes for %d: one more left %d keys, %d bytes", n, s.len(), s.totalBytes())
		}
	}
}

func TestTheMemoryStoreNeverPassesItsBoundsUnderManyCallers(t *testing.T) {
	ctx := context.Background()
	const maxKeys, maxBytes = 200, 60_000
	s := newMemory(maxKeys, maxBytes)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 3000 {
				k := "k" + strconv.Itoa((i*7+g*13)%500)
				tk := newToken()
				e, err := s.Claim(ctx, Claim{Key: k, Fingerprint: "fp", Token: tk, InFlight: time.Minute})
				if err == nil && e.State == Claimed {
					if i%5 == 0 {
						s.Release(ctx, k, tk)
					} else {
						s.Complete(ctx, Completion{Key: k, Fingerprint: "fp", Answer: Answer{Body: make([]byte, i%700)}, TTL: time.Hour})
					}
				}
				if n, b := s.keys.Load(), s.bytes.Load(); n > maxKeys || b > maxBytes {
					t.Errorf("the store counts %d keys and %d bytes", n, b)
					return
				}
			}
		})
	}
	wg.Wait()
	keys, bytes := 0, 0
	for i := range s.shards {
		sh := &s.shards[i]
		for _, e := range sh.m {
			keys++
			bytes += int(e.size)
		}
		if sh.done.Len()+sh.claims.Len() != len(sh.m) {
			t.Fatalf("shard %d: %d entries in the lists, %d in the map", i, sh.done.Len()+sh.claims.Len(), len(sh.m))
		}
	}
	if keys != s.len() || bytes != s.totalBytes() {
		t.Fatalf("the store holds %d keys and %d bytes and counts %d and %d", keys, bytes, s.len(), s.totalBytes())
	}
}

func BenchmarkNewToken(b *testing.B) {
	for b.Loop() {
		_ = newToken()
	}
}

func TestSweepClaimsHandlesUnorderedInFlightDurations(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	s := frozen(2, 1<<20, &now)
	if e, err := s.Claim(ctx, Claim{Key: "long", Fingerprint: "fp", Token: Token{1}, InFlight: 10 * time.Minute}); err != nil || e.State != Claimed {
		t.Fatalf("long claim: %v %v", e.State, err)
	}
	if e, err := s.Claim(ctx, Claim{Key: "short", Fingerprint: "fp", Token: Token{2}, InFlight: time.Second}); err != nil || e.State != Claimed {
		t.Fatalf("short claim: %v %v", e.State, err)
	}
	now = now.Add(2 * time.Second)
	if e, err := s.Claim(ctx, Claim{Key: "next", Fingerprint: "fp", Token: Token{3}, InFlight: time.Minute}); err != nil || e.State != Claimed {
		t.Fatalf("next claim after short expired: %v %v", e.State, err)
	}
}

func BenchmarkMemoryClaimSaturated(b *testing.B) {
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	const n = 5000
	// A store full of running requests: each new key walks the answers and claims of every shard.
	s := frozen(n, 64<<20, &now)
	probe := claimOf("overflow-key", 1)
	for i := range n {
		k := "active-" + strconv.Itoa(i)
		if _, err := s.Claim(ctx, claimOf(k, 1)); err != nil {
			b.Fatal(err)
		}
	}
	if _, err := s.Claim(ctx, probe); err != ErrStoreFull {
		b.Fatalf("expected ErrStoreFull, got %v", err)
	}
	b.ReportAllocs()
	for b.Loop() {
		_, _ = s.Claim(ctx, probe)
	}
}

func BenchmarkMemoryParallelClaimComplete(b *testing.B) {
	ctx := context.Background()
	s := newMemory(defaultKeys, defaultBytes)
	ans := Answer{Status: 201, ContentType: "application/json", Body: []byte(`{"ok":true}`)}
	keys := make([]string, 4096)
	for i := range keys {
		keys[i] = "req-key-" + strconv.Itoa(i)
	}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			k := keys[i&4095]
			i++
			_, _ = s.Claim(ctx, Claim{Key: k, Fingerprint: "fp", Token: newToken(), InFlight: time.Minute})
			_ = s.Complete(ctx, Completion{Key: k, Fingerprint: "fp", Answer: ans, TTL: time.Hour})
			s.takeEvicted()
		}
	})
}

// Every request with a new key, the usual case: the store is full after MaxKeys, so each Claim
// also drops an answer.
func BenchmarkMemoryParallelNewKeys(b *testing.B) {
	ctx := context.Background()
	s := newMemory(defaultKeys, defaultBytes)
	ans := Answer{Status: 201, ContentType: "application/json", Body: []byte(`{"ok":true}`)}
	var next atomic.Int64
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			k := "req-key-" + strconv.FormatInt(next.Add(1), 10)
			_, _ = s.Claim(ctx, Claim{Key: k, Fingerprint: "fp", Token: newToken(), InFlight: time.Minute})
			_ = s.Complete(ctx, Completion{Key: k, Fingerprint: "fp", Answer: ans, TTL: time.Hour})
			s.takeEvicted()
		}
	})
}
