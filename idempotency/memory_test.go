package idempotency

import (
	"context"
	"runtime"
	"strconv"
	"strings"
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
		if len(s.m) > 1000 || s.bytes > 1<<20 {
			t.Fatalf("after %d keys the store holds %d keys and %d bytes", i+1, len(s.m), s.bytes)
		}
	}
	if len(s.m) < 200 {
		t.Fatalf("the store holds only %d keys: it drops more than it needs to", len(s.m))
	}
	if e, _ := s.Claim(ctx, claimOf("key-99999", 1)); e.State != Done {
		t.Fatal("the newest answer was dropped")
	}
	if e, _ := s.Claim(ctx, claimOf("key-0", 1)); e.State != Claimed {
		t.Fatal("the oldest answer was kept past the bound")
	}
	if n := s.takeEvicted(); n < 99_000 {
		t.Fatalf("%d answers counted as dropped before their expiry", n)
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
	held := s.bytes
	ans := Answer{Status: 201, Body: []byte("x")}
	if err := s.Complete(ctx, Completion{Key: "a", Fingerprint: "fp", Answer: ans, TTL: time.Hour}); err != ErrStoreFull {
		t.Fatalf("got %v, want ErrStoreFull", err)
	}
	if e, _ := s.Claim(ctx, claimOf("a", 2)); e.State != Running {
		t.Fatalf("the claim was lost: %v", e.State)
	}
	if s.bytes != held || len(s.m) != 2 {
		t.Fatalf("the store holds %d keys and %d bytes, want 2 and %d", len(s.m), s.bytes, held)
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
	if want := 2 * (overhead + 1 + 2 + 1); s.bytes != want || len(s.m) != 2 || s.done.Len() != 2 || s.takeEvicted() != 0 {
		t.Fatalf("%d keys, %d in the list, %d bytes, want 2, 2 and %d", len(s.m), s.done.Len(), s.bytes, want)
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
	t.Logf("%d B a key for a 200 B body and two headers (the store counts %d B)", per, s.bytes/n)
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

func BenchmarkNewToken(b *testing.B) {
	for b.Loop() {
		_ = newToken()
	}
}
