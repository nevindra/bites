package cache_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/cache"
	"github.com/nevindra/bites/cache/cachetest"
)

type user struct {
	ID    int      `json:"id"`
	Name  string   `json:"name"`
	Tags  []string `json:"tags,omitempty"`
	notes string   // not encoded: a hit and a miss must agree about it
}

func newCache(t *testing.T, o cache.Options) (*cache.Cache, context.Context, *bitetest.Clock) {
	t.Helper()
	ctx, clk := cachetest.Context(t)
	if o.Store == nil {
		o.Store = cache.NewMemory(cache.MemoryOptions{})
	}
	return cache.New(o), ctx, clk
}

func TestNewRefusesWhatCannotWork(t *testing.T) {
	mustPanic(t, "cache.New: Store is nil: give a store, such as cache.NewMemory(cache.MemoryOptions{}), or the one of modules/pg/cache or modules/redis/cache", func() { cache.New(cache.Options{}) })
	mem := cache.NewMemory(cache.MemoryOptions{})
	mustPanic(t, "MaxKeyBytes is -1: give a positive number of bytes, or zero for 250", func() { cache.New(cache.Options{Store: mem, MaxKeyBytes: -1}) })
	mustPanic(t, "MaxValueBytes is -1: give a positive number of bytes, or zero for 1048576", func() { cache.New(cache.Options{Store: mem, MaxValueBytes: -1}) })
	mustPanic(t, "ComputeTimeout is -1s: give a positive duration, or zero for 30s", func() { cache.New(cache.Options{Store: mem, ComputeTimeout: -time.Second}) })
	mustPanic(t, "is not usable: give at most 100 bytes without a NUL byte, or leave it empty for \"bites:cache\"", func() { cache.New(cache.Options{Store: mem, Prefix: "a\x00b"}) })
	mustPanic(t, "is not usable", func() { cache.New(cache.Options{Store: mem, Prefix: strings.Repeat("p", 101)}) })
}

func TestAKeyThatCannotBeUsedIsAnErrorSayingWhatToChange(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{MaxKeyBytes: 10})
	for key, want := range map[string]string{
		"":            "the key is empty",
		"12345678901": "the key is 11 bytes, over the limit of 10: use a shorter key, or a hash of the long part, or raise Options.MaxKeyBytes",
		"a\x00b":      "not valid text: use UTF-8 without a NUL byte",
		"\xff\xfe":    "not valid text",
	} {
		if _, _, err := c.Get[int](ctx, key); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Get(%q) = %v; want an error containing %q", key, err, want)
		}
		if err := c.Set(ctx, key, 1, time.Minute); err == nil {
			t.Errorf("Set(%q) returned no error", key)
		}
		if _, err := c.Increment(ctx, key, 1, time.Minute); err == nil {
			t.Errorf("Increment(%q) returned no error", key)
		}
		if _, err := c.TryLock(ctx, key, time.Minute); err == nil {
			t.Errorf("Lock(%q) returned no error", key)
		}
	}
}

func TestATTLThatIsNotPositiveIsAnErrorNotAForeverEntry(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	for _, ttl := range []time.Duration{0, -time.Second} {
		err := c.Set(ctx, "k", 1, ttl)
		if err == nil || !strings.Contains(err.Error(), "an entry lives a positive time, so give how long it may be served, such as 5*time.Minute") {
			t.Errorf("Set with ttl %v = %v; want an error that says what to give", ttl, err)
		}
		if _, err := c.Remember(ctx, "k", ttl, func(context.Context) (int, error) { return 1, nil }); err == nil {
			t.Errorf("Remember with ttl %v returned no error", ttl)
		}
		if _, err := c.Increment(ctx, "k", 1, ttl); err == nil {
			t.Errorf("Increment with ttl %v returned no error", ttl)
		}
		if _, err := c.TryLock(ctx, "k", ttl); err == nil {
			t.Errorf("Lock with ttl %v returned no error", ttl)
		}
	}
	if _, ok, _ := c.Get[int](ctx, "k"); ok {
		t.Error("a call with a ttl that is not positive stored something")
	}
}

func TestAValueSetIsReadBackAsItsType(t *testing.T) {
	c, ctx, clk := newCache(t, cache.Options{})
	want := user{ID: 42, Name: "Ana", Tags: []string{"a", "b"}}
	if err := c.Set(ctx, "user:42", want, time.Minute); err != nil {
		t.Fatal(err)
	}
	got, ok, err := c.Get[user](ctx, "user:42")
	if err != nil || !ok || got.ID != 42 || got.Name != "Ana" || len(got.Tags) != 2 {
		t.Fatalf("Get = (%+v, %v, %v); want the value set", got, ok, err)
	}
	clk.Advance(time.Minute)
	if _, ok, err := c.Get[user](ctx, "user:42"); ok || err != nil {
		t.Fatalf("Get after the ttl = (_, %v, %v); want a miss with no error", ok, err)
	}
	if _, ok, err := c.Get[user](ctx, "never"); ok || err != nil {
		t.Fatalf("Get of a key never set = (_, %v, %v); want a miss with no error", ok, err)
	}
}

func TestAnEntryThatDoesNotDecodeAsTheTypeAskedIsAnErrorNamingTheKeyAndTheType(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	c.Set(ctx, "k", "text", time.Minute)
	_, ok, err := c.Get[user](ctx, "k")
	if ok || err == nil || !strings.Contains(err.Error(), `the entry "k" does not decode as cache_test.user`) {
		t.Fatalf("Get as the wrong type = (_, %v, %v); want an error naming the key and the type", ok, err)
	}
}

func TestAValueTooLargeOrNotEncodableIsAnErrorAndStoresNothing(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{MaxValueBytes: 100})
	err := c.Set(ctx, "big", strings.Repeat("x", 200), time.Minute)
	if err == nil || !strings.Contains(err.Error(), `the value for "big" is 202 bytes encoded, over the limit of 100: cache a smaller value, or raise Options.MaxValueBytes`) {
		t.Fatalf("Set of a large value = %v", err)
	}
	if _, ok, _ := c.Get[string](ctx, "big"); ok {
		t.Error("a refused Set stored something")
	}
	if err := c.Set(ctx, "ch", make(chan int), time.Minute); err == nil || !strings.Contains(err.Error(), "cannot be encoded as JSON") {
		t.Errorf("Set of a channel = %v; want an error that says it cannot be encoded as JSON", err)
	}
	_, err = c.Remember(ctx, "big2", time.Minute, func(context.Context) (string, error) { return strings.Repeat("x", 200), nil })
	if err == nil || !strings.Contains(err.Error(), "over the limit of 100") {
		t.Errorf("Remember of a large value = %v; want the limit in the error", err)
	}
}

func TestTwoCachesWithDifferentPrefixesOnOneStoreDoNotMeet(t *testing.T) {
	ctx, _ := cachetest.Context(t)
	store := cache.NewMemory(cache.MemoryOptions{})
	a, b := cache.New(cache.Options{Store: store, Prefix: "a"}), cache.New(cache.Options{Store: store, Prefix: "b"})
	a.Set(ctx, "k", 1, time.Minute)
	if _, ok, _ := b.Get[int](ctx, "k"); ok {
		t.Fatal("a value set through prefix a was read through prefix b")
	}
}

func TestRememberComputesOnAMissAndServesTheHitWithoutCalling(t *testing.T) {
	c, ctx, clk := newCache(t, cache.Options{})
	var calls atomic.Int32
	fn := func(context.Context) (user, error) {
		calls.Add(1)
		return user{ID: 1, Name: "Ana", notes: "secret"}, nil
	}
	first, err := c.Remember(ctx, "u", time.Minute, fn)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.Remember(ctx, "u", time.Minute, fn)
	if err != nil || calls.Load() != 1 {
		t.Fatalf("after two calls: err %v, fn called %d times; want one", err, calls.Load())
	}
	if first.notes != "" || second.notes != "" || first.Name != second.Name {
		t.Fatalf("a miss returned %+v and a hit %+v; they must be the same: what the cache holds, decoded", first, second)
	}
	clk.Advance(time.Minute)
	c.Remember(ctx, "u", time.Minute, fn)
	if calls.Load() != 2 {
		t.Fatalf("fn called %d times after the ttl; want 2", calls.Load())
	}
}

func TestAnErrorFromTheFunctionIsReturnedAndNotCached(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	boom := errors.New("database is down")
	var calls atomic.Int32
	fn := func(context.Context) (int, error) {
		if calls.Add(1) == 1 {
			return 0, boom
		}
		return 7, nil
	}
	if _, err := c.Remember(ctx, "k", time.Minute, fn); !errors.Is(err, boom) {
		t.Fatalf("Remember = %v; want the function's error through errors.Is", err)
	}
	v, err := c.Remember(ctx, "k", time.Minute, fn)
	if err != nil || v != 7 || calls.Load() != 2 {
		t.Fatalf("second Remember = (%d, %v) after %d calls; want (7, nil) and 2: an error is not cached", v, err, calls.Load())
	}
}

func TestAValueThatMeansNothingIsCachedLikeAnyOther(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	var calls atomic.Int32
	fn := func(context.Context) (*user, error) { calls.Add(1); return nil, nil }
	for range 3 {
		u, err := c.Remember(ctx, "ghost", time.Minute, fn)
		if err != nil || u != nil {
			t.Fatalf("Remember = (%v, %v); want (nil, nil)", u, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("fn called %d times; want 1: a nil pointer is a value and is cached", calls.Load())
	}
}

func TestManyCallersThatMissAtOnceRunTheFunctionOnceAndEachGetsItsOwnCopy(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	var calls atomic.Int32
	release := make(chan struct{})
	fn := func(context.Context) (*user, error) {
		calls.Add(1)
		<-release
		return &user{ID: 1, Tags: []string{"x"}}, nil
	}
	const callers = 20
	results := make([]*user, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			u, err := c.Remember(ctx, "k", time.Minute, fn)
			if err != nil {
				t.Error(err)
			}
			results[i] = u
		}()
	}
	time.Sleep(50 * time.Millisecond) // let them queue behind the one run
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("fn ran %d times for %d callers that missed at once; want 1", calls.Load(), callers)
	}
	seen := map[*user]bool{}
	for _, u := range results {
		if u == nil || seen[u] {
			t.Fatalf("callers share a result (%p): each must get a value of its own", u)
		}
		seen[u] = true
	}
}

func TestACallerWaitsOnlyForItsOwnContextAndTheRunGoesOn(t *testing.T) {
	c, _, _ := newCache(t, cache.Options{})
	ctx0, _ := cachetest.Context(t)
	release := make(chan struct{})
	started := make(chan struct{})
	fn := func(context.Context) (int, error) { close(started); <-release; return 9, nil }
	short, cancel := context.WithTimeout(ctx0, 50*time.Millisecond)
	defer cancel()
	_, err := c.Remember(short, "k", time.Minute, fn)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), `waiting for the value of "k"`) {
		t.Fatalf("Remember with a ctx that ended = %v; want its deadline error naming the key", err)
	}
	<-started
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if v, ok, _ := c.Get[int](ctx0, "k"); ok && v == 9 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the run did not fill the cache after its caller gave up")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestACancelledCallerDoesNotFailTheOnesWaitingOnItsRun(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	fn := func(ctx context.Context) (int, error) {
		once.Do(func() { close(started) })
		select {
		case <-release:
			return 5, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	leader, cancel := context.WithCancel(ctx)
	go c.Remember(leader, "k", time.Minute, fn)
	<-started
	done := make(chan error, 1)
	go func() {
		v, err := c.Remember(ctx, "k", time.Minute, fn)
		if err == nil && v != 5 {
			err = errors.New("wrong value")
		}
		done <- err
	}()
	time.Sleep(30 * time.Millisecond)
	cancel() // the client that started the run disconnects
	time.Sleep(30 * time.Millisecond)
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("a caller waiting on a run whose first caller was cancelled got %v; want the value", err)
	}
}

func TestTheFunctionRunsOnAContextWithTheCallersClockAndABound(t *testing.T) {
	c, ctx, clk := newCache(t, cache.Options{ComputeTimeout: 100 * time.Millisecond})
	var sawClock bool
	var hasDeadline bool
	_, err := c.Remember(ctx, "k", time.Minute, func(ctx context.Context) (int, error) {
		sawClock = bites.Now(ctx).Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		_, hasDeadline = ctx.Deadline()
		return 1, nil
	})
	if err != nil || !sawClock || !hasDeadline {
		t.Fatalf("err %v, the function saw the app's clock = %v, a deadline = %v; want nil, true, true", err, sawClock, hasDeadline)
	}
	_ = clk
	_, err = c.Remember(ctx, "slow", time.Minute, func(ctx context.Context) (int, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a function that outlives ComputeTimeout returned %v; want the deadline error", err)
	}
}

func TestAPanicInTheFunctionIsAnErrorAndIsLoggedWithItsStack(t *testing.T) {
	var buf bytes.Buffer
	c, ctx, _ := newCache(t, cache.Options{Log: slog.New(slog.NewTextHandler(&buf, nil))})
	_, err := c.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) { panic("boom") })
	if err == nil || !strings.Contains(err.Error(), "the function given to Remember panicked: boom") {
		t.Fatalf("Remember = %v; want an error that says the function panicked", err)
	}
	if !strings.Contains(buf.String(), "stack") || !strings.Contains(buf.String(), "key=k") {
		t.Fatalf("log = %q; want the panic with its stack and the key", buf.String())
	}
	if v, err := c.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) { return 3, nil }); err != nil || v != 3 {
		t.Fatalf("after a panic Remember = (%d, %v); want it to work again", v, err)
	}
}

func TestAnEntryOfAnotherTypeIsLoggedRecomputedAndReplaced(t *testing.T) {
	var buf bytes.Buffer
	c, ctx, _ := newCache(t, cache.Options{Log: slog.New(slog.NewTextHandler(&buf, nil))})
	c.Set(ctx, "k", "text from an older deploy", time.Minute)
	v, err := c.Remember(ctx, "k", time.Minute, func(context.Context) (user, error) { return user{ID: 2}, nil })
	if err != nil || v.ID != 2 {
		t.Fatalf("Remember = (%+v, %v); want the value computed", v, err)
	}
	if !strings.Contains(buf.String(), "does not decode as the type Remember wants") || !strings.Contains(buf.String(), "key=k") {
		t.Fatalf("log = %q; want the replaced entry reported with its key", buf.String())
	}
	if got, ok, _ := c.Get[user](ctx, "k"); !ok || got.ID != 2 {
		t.Fatalf("Get = (%+v, %v); want the entry replaced", got, ok)
	}
}

func TestRememberWithStaleForServesTheStaleValueAtOnceAndRefreshesOnce(t *testing.T) {
	c, ctx, clk := newCache(t, cache.Options{})
	var calls atomic.Int32
	gate := make(chan struct{})
	fn := func(context.Context) (int, error) {
		n := int(calls.Add(1))
		if n > 1 {
			<-gate
		}
		return n, nil
	}
	remember := func() int {
		v, err := c.Remember(ctx, "k", time.Minute, fn, cache.StaleFor(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := remember(); v != 1 {
		t.Fatalf("first = %d; want 1", v)
	}
	clk.Advance(30 * time.Minute) // past the ttl, inside the stale window
	for range 5 {
		if v := remember(); v != 1 {
			t.Fatalf("a stale hit returned %d; want the stale 1 at once", v)
		}
	}
	close(gate)
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() < 2 || func() bool { v, _, _ := c.Get[int](ctx, "k"); return v != 2 }() {
		if time.Now().After(deadline) {
			t.Fatalf("the refresh did not land; fn called %d times", calls.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if calls.Load() != 2 {
		t.Fatalf("fn called %d times for five stale hits; want one refresh (2 in all)", calls.Load())
	}
	if v := remember(); v != 2 {
		t.Fatalf("after the refresh = %d; want 2", v)
	}
}

func TestAFailedRefreshIsLoggedAndTheStaleValueIsKeptUntilItsWindowEnds(t *testing.T) {
	var buf syncBuffer
	c, ctx, clk := newCache(t, cache.Options{Log: slog.New(slog.NewTextHandler(&buf, nil))})
	var fail atomic.Bool
	fn := func(context.Context) (int, error) {
		if fail.Load() {
			return 0, errors.New("upstream down")
		}
		return 1, nil
	}
	c.Remember(ctx, "k", time.Minute, fn, cache.StaleFor(time.Hour))
	fail.Store(true)
	clk.Advance(2 * time.Minute)
	v, err := c.Remember(ctx, "k", time.Minute, fn, cache.StaleFor(time.Hour))
	if err != nil || v != 1 {
		t.Fatalf("stale hit = (%d, %v); want (1, nil)", v, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(buf.String(), "refreshing a stale entry failed") {
		if time.Now().After(deadline) {
			t.Fatalf("no log of the failed refresh: %q", buf.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(buf.String(), "upstream down") {
		t.Fatalf("log = %q; want the refresh's error", buf.String())
	}
	clk.Advance(2 * time.Hour)
	if _, err := c.Remember(ctx, "k", time.Minute, fn, cache.StaleFor(time.Hour)); err == nil {
		t.Fatal("past the stale window the failure must reach the caller")
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestRememberRefusesANegativeStaleFor(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	_, err := c.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) { return 1, nil }, cache.StaleFor(-time.Second))
	if err == nil || !strings.Contains(err.Error(), "StaleFor is -1s: give a positive duration, or leave StaleFor out") {
		t.Fatalf("Remember = %v", err)
	}
	if _, err := c.Remember[int](ctx, "k", time.Minute, nil); err == nil || !strings.Contains(err.Error(), "nil function") {
		t.Fatalf("Remember with a nil function = %v; want an error that says so", err)
	}
}

func TestAStoreFailureIsReturnedWrappedAndNeverTakenForAMiss(t *testing.T) {
	boom := errors.New("connection refused")
	ctx, _ := cachetest.Context(t)
	c := cache.New(cache.Options{Store: failing{boom}})
	if _, _, err := c.Get[int](ctx, "k"); !errors.Is(err, boom) || !strings.Contains(err.Error(), `cache: get "k"`) {
		t.Errorf("Get = %v", err)
	}
	var calls int
	_, err := c.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) { calls++; return 1, nil })
	if !errors.Is(err, boom) || calls != 0 {
		t.Errorf("Remember = %v after %d calls; want the store's error and no computation on top of a store that is down", err, calls)
	}
	if err := c.Set(ctx, "k", 1, time.Minute); !errors.Is(err, boom) {
		t.Errorf("Set = %v", err)
	}
	if _, err := c.TryLock(ctx, "k", time.Minute); !errors.Is(err, boom) || errors.Is(err, cache.ErrLocked) {
		t.Errorf("Lock = %v; want the store's error, not ErrLocked: a store that is down is not a lock that is held", err)
	}
}

type failing struct{ err error }

func (f failing) Get(context.Context, string) (cache.Entry, bool, error) {
	return cache.Entry{}, false, f.err
}
func (f failing) Set(context.Context, string, []byte, time.Duration) error { return f.err }
func (f failing) Add(context.Context, string, []byte, time.Duration) (bool, error) {
	return false, f.err
}
func (f failing) Delete(context.Context, string) (bool, error)           { return false, f.err }
func (f failing) DeleteIf(context.Context, string, []byte) (bool, error) { return false, f.err }
func (f failing) ExtendIf(context.Context, string, []byte, time.Duration) (bool, error) {
	return false, f.err
}
func (f failing) Increment(context.Context, string, int64, time.Duration) (int64, error) {
	return 0, f.err
}

func TestIncrementCountsInAWindowAndForgetRemovesIt(t *testing.T) {
	c, ctx, clk := newCache(t, cache.Options{})
	for want := int64(1); want <= 3; want++ {
		if n, err := c.Increment(ctx, "hits", 1, time.Minute); err != nil || n != want {
			t.Fatalf("Increment = (%d, %v); want %d", n, err, want)
		}
	}
	if n, ok, err := c.Get[int64](ctx, "hits"); err != nil || !ok || n != 3 {
		t.Fatalf("Get[int64] = (%d, %v, %v); want the counter's 3", n, ok, err)
	}
	if n, _ := c.Increment(ctx, "hits", -2, time.Minute); n != 1 {
		t.Fatalf("Increment by -2 = %d; want 1", n)
	}
	if ok, err := c.Forget(ctx, "hits"); err != nil || !ok {
		t.Fatalf("Forget = (%v, %v); want (true, nil)", ok, err)
	}
	if ok, err := c.Forget(ctx, "hits"); err != nil || ok {
		t.Fatalf("Forget of nothing = (%v, %v); want (false, nil)", ok, err)
	}
	c.Increment(ctx, "w", 1, time.Minute)
	clk.Advance(time.Minute)
	if n, _ := c.Increment(ctx, "w", 1, time.Minute); n != 1 {
		t.Fatalf("Increment after the window = %d; want 1", n)
	}
	c.Set(ctx, "obj", user{ID: 1}, time.Minute)
	if _, err := c.Increment(ctx, "obj", 1, time.Minute); err == nil || !strings.Contains(err.Error(), "not an integer") {
		t.Fatalf("Increment of an object = %v; want an error that says it is not an integer", err)
	}
}

func BenchmarkMemoryStoreGet(b *testing.B) {
	ctx := context.Background()
	m := cache.NewMemory(cache.MemoryOptions{})
	m.Set(ctx, "k", []byte(`{"id":1,"name":"Ana"}`), time.Hour)
	b.ReportAllocs()
	for b.Loop() {
		m.Get(ctx, "k")
	}
}

func BenchmarkGetHit(b *testing.B) {
	ctx := context.Background()
	c := cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})})
	c.Set(ctx, "k", user{ID: 1, Name: "Ana"}, time.Hour)
	b.ReportAllocs()
	for b.Loop() {
		c.Get[user](ctx, "k")
	}
}

func BenchmarkRememberHit(b *testing.B) {
	ctx := context.Background()
	c := cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})})
	fn := func(context.Context) (user, error) { return user{ID: 1, Name: "Ana"}, nil }
	c.Remember(ctx, "k", time.Hour, fn)
	b.ReportAllocs()
	for b.Loop() {
		c.Remember(ctx, "k", time.Hour, fn)
	}
}

func TestAnExclusiveRememberWhoseCtxEndsGetsItsErrorAndNeverRunsTheFunctionBesideTheHolder(t *testing.T) {
	ctx, _ := cachetest.Context(t)
	store := cache.NewMemory(cache.MemoryOptions{})
	a, b := cache.New(cache.Options{Store: store}), cache.New(cache.Options{Store: store})
	release, entered := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := a.Remember(ctx, "report", time.Minute, func(context.Context) (int, error) {
			close(entered)
			<-release
			return 7, nil
		}, cache.Exclusive())
		done <- err
	}()
	<-entered
	var ranOnB atomic.Int32
	fnB := func(context.Context) (int, error) { ranOnB.Add(1); return 8, nil }
	start := time.Now()
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	_, err := b.Remember(short, "report", time.Minute, fnB, cache.Exclusive())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Remember on the second instance = %v; want its ctx's error: the wait is the context's", err)
	}
	if d := time.Since(start); d < 90*time.Millisecond || d > 2*time.Second {
		t.Fatalf("gave up after %v; want about the ctx's 100ms", d)
	}
	if ranOnB.Load() != 0 {
		t.Fatal("the second instance ran the function while the first held the lock")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("Remember on the holder = %v", err)
	}
	if v, err := b.Remember(ctx, "report", time.Minute, fnB, cache.Exclusive()); err != nil || v != 7 || ranOnB.Load() != 0 {
		t.Fatalf("Remember after the holder stored = (%d, %v), the function run %d times; want the holder's 7 and no run", v, err, ranOnB.Load())
	}
}

func TestAnExclusiveRememberWaitsForTheHoldersValue(t *testing.T) {
	ctx, _ := cachetest.Context(t)
	store := cache.NewMemory(cache.MemoryOptions{})
	a, b := cache.New(cache.Options{Store: store}), cache.New(cache.Options{Store: store})
	entered := make(chan struct{})
	go a.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) {
		close(entered)
		time.Sleep(80 * time.Millisecond)
		return 1, nil
	}, cache.Exclusive())
	<-entered
	v, err := b.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) { return 2, nil }, cache.Exclusive())
	if err != nil || v != 1 {
		t.Fatalf("Remember while another instance computes = (%d, %v); want its 1", v, err)
	}
}

func TestWhenTheExclusiveHolderFailsAWaiterTakesTheLockAndRunsTheFunction(t *testing.T) {
	ctx, _ := cachetest.Context(t)
	store := cache.NewMemory(cache.MemoryOptions{})
	a, b := cache.New(cache.Options{Store: store}), cache.New(cache.Options{Store: store})
	entered := make(chan struct{})
	failed := make(chan error, 1)
	go func() {
		_, err := a.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) {
			close(entered)
			time.Sleep(50 * time.Millisecond)
			return 0, errors.New("upstream down")
		}, cache.Exclusive())
		failed <- err
	}()
	<-entered
	v, err := b.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) { return 2, nil }, cache.Exclusive())
	if err != nil || v != 2 {
		t.Fatalf("Remember after the holder failed = (%d, %v); want its own 2, computed under the lock the holder gave back", v, err)
	}
	if err := <-failed; err == nil || !strings.Contains(err.Error(), "upstream down") {
		t.Fatalf("the holder's Remember = %v; want its function's error", err)
	}
}

func TestTheLockOfExclusiveIsNotACallersLockOfTheSameName(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	l, err := c.TryLock(ctx, "k", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release(ctx)
	if v, err := c.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) { return 3, nil }, cache.Exclusive()); err != nil || v != 3 {
		t.Fatalf("Remember with Exclusive beside a Lock of the same name = (%d, %v); want (3, nil)", v, err)
	}
}

func TestAStaleValueIsServedAtOnceWhileAnExclusiveRefreshRuns(t *testing.T) {
	c, ctx, clk := newCache(t, cache.Options{})
	var calls atomic.Int32
	fn := func(context.Context) (int32, error) { return calls.Add(1), nil }
	opts := []cache.RememberOption{cache.StaleFor(time.Hour), cache.Exclusive()}
	if v, err := c.Remember(ctx, "k", time.Minute, fn, opts...); err != nil || v != 1 {
		t.Fatalf("first Remember = (%d, %v)", v, err)
	}
	clk.Advance(2 * time.Minute)
	if v, err := c.Remember(ctx, "k", time.Minute, fn, opts...); err != nil || v != 1 {
		t.Fatalf("Remember in the stale window = (%d, %v); want the stale 1 at once", v, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if v, _, _ := c.Get[int32](ctx, "k"); v == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the refresh under Exclusive did not store a new value")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// setFails is a store that reads and deletes but cannot write a value.
type setFails struct{ cache.Store }

func (setFails) Set(context.Context, string, []byte, time.Duration) error {
	return errors.New("disk full")
}

func TestAValueComputedIsReturnedWhenOnlyTheCacheWriteFailsAndTheFailureIsLogged(t *testing.T) {
	var buf bytes.Buffer
	c, ctx, _ := newCache(t, cache.Options{Store: setFails{cache.NewMemory(cache.MemoryOptions{})}, Log: slog.New(slog.NewTextHandler(&buf, nil))})
	v, err := c.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) { return 7, nil })
	if err != nil || v != 7 {
		t.Fatalf("Remember = (%d, %v); want the computed value and no error", v, err)
	}
	if !strings.Contains(buf.String(), "could not be stored") || !strings.Contains(buf.String(), "disk full") {
		t.Fatalf("log = %q; want the failed write reported with its cause", buf.String())
	}
}

// counting is a Store that counts its calls, each one round trip to a shared store.
type counting struct {
	cache.Store
	gets, sets, others atomic.Int32
}

func (s *counting) Get(ctx context.Context, k string) (cache.Entry, bool, error) {
	s.gets.Add(1)
	return s.Store.Get(ctx, k)
}

func (s *counting) Set(ctx context.Context, k string, v []byte, ttl time.Duration) error {
	s.sets.Add(1)
	return s.Store.Set(ctx, k, v, ttl)
}

func (s *counting) Add(ctx context.Context, k string, v []byte, ttl time.Duration) (bool, error) {
	s.others.Add(1)
	return s.Store.Add(ctx, k, v, ttl)
}

func (s *counting) Delete(ctx context.Context, k string) (bool, error) {
	s.others.Add(1)
	return s.Store.Delete(ctx, k)
}

func (s *counting) DeleteIf(ctx context.Context, k string, v []byte) (bool, error) {
	s.others.Add(1)
	return s.Store.DeleteIf(ctx, k, v)
}

func (s *counting) trips() int { return int(s.gets.Load() + s.sets.Load() + s.others.Load()) }

func TestAMissThatStartsItsOwnRunCostsFourRoundTripsOnASharedStoreAndAHitOne(t *testing.T) {
	st := &counting{Store: cache.NewMemory(cache.MemoryOptions{})}
	c, ctx, _ := newCache(t, cache.Options{Store: st})
	fn := func(context.Context) (int, error) { return 7, nil }
	if v, err := c.Remember(ctx, "k", time.Minute, fn); err != nil || v != 7 {
		t.Fatalf("Remember = (%d, %v); want (7, nil)", v, err)
	}
	// The caller's read, the read of the note before the function, the Set of the value and the read
	// of the note after it; the run does not read the value again, since no run ended between the
	// caller's miss and its start.
	if st.gets.Load() != 3 || st.sets.Load() != 1 || st.trips() != 4 {
		t.Fatalf("a miss made %d Gets, %d Sets and %d round trips in all; want 3, 1 and 4", st.gets.Load(), st.sets.Load(), st.trips())
	}
	before := st.trips()
	if v, err := c.Remember(ctx, "k", time.Minute, fn); err != nil || v != 7 {
		t.Fatalf("Remember = (%d, %v); want the hit (7, nil)", v, err)
	}
	if n := st.trips() - before; n != 1 {
		t.Fatalf("a hit made %d round trips; want 1", n)
	}
}

// staleMiss holds the first Get until release is closed and then answers it as a miss, as a read
// made before another run filled the key; every Get after it goes to the Store, and from the
// fifth on fails with err when err is set.
type staleMiss struct {
	cache.Store
	n       atomic.Int32
	reading chan struct{}
	release chan struct{}
	err     error
}

func (s *staleMiss) Get(ctx context.Context, k string) (cache.Entry, bool, error) {
	n := s.n.Add(1)
	if n == 1 {
		close(s.reading)
		<-s.release
		return cache.Entry{}, false, nil
	}
	if s.err != nil && n >= 5 {
		return cache.Entry{}, false, s.err
	}
	return s.Store.Get(ctx, k)
}

// missBehindARun has caller A miss (Get 1), then caller B miss (Get 2), run between two reads of the
// note (Get 3 and Get 4), store and end, and only then lets A's miss return: A starts its run after
// a run of the Cache ended since its read, so its run reads again (Get 5).
func missBehindARun(t *testing.T, st *staleMiss) (aVal int, aErr error, runs int32) {
	t.Helper()
	c, ctx, _ := newCache(t, cache.Options{Store: st})
	var n atomic.Int32
	fn := func(context.Context) (int, error) { return int(n.Add(1)), nil }
	done := make(chan struct{})
	go func() {
		defer close(done)
		aVal, aErr = c.Remember(ctx, "k", time.Minute, fn)
	}()
	<-st.reading
	if v, err := c.Remember(ctx, "k", time.Minute, fn); err != nil || v != 1 {
		t.Fatalf("B's Remember = (%d, %v); want (1, nil)", v, err)
	}
	close(st.release)
	<-done
	return aVal, aErr, n.Load()
}

func TestACallerWhoseMissIsOlderThanARunThatEndedReadsTheStoreAgainAndDoesNotRunTheFunction(t *testing.T) {
	st := &staleMiss{Store: cache.NewMemory(cache.MemoryOptions{}), reading: make(chan struct{}), release: make(chan struct{})}
	v, err, runs := missBehindARun(t, st)
	if err != nil || v != 1 || runs != 1 {
		t.Fatalf("A's Remember = (%d, %v) after %d runs of the function; want B's value (1, nil) and one run", v, err, runs)
	}
}

func TestARunWhoseReReadFailsReturnsTheStoresErrorAndComputesNothing(t *testing.T) {
	boom := errors.New("connection reset")
	st := &staleMiss{Store: cache.NewMemory(cache.MemoryOptions{}), reading: make(chan struct{}), release: make(chan struct{}), err: boom}
	_, err, runs := missBehindARun(t, st)
	if !errors.Is(err, boom) || runs != 1 {
		t.Fatalf("A's Remember = %v after %d runs of the function; want the store's error and only B's run", err, runs)
	}
}

func TestAForgetDuringARunningRememberIsNotUndoneByTheValueItStores(t *testing.T) {
	c, ctx, clk := newCache(t, cache.Options{})
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan int, 1)
	go func() {
		v, _ := c.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) {
			close(started)
			<-release
			return 1, nil // the old row, read before the write
		})
		done <- v
	}()
	<-started
	clk.Advance(time.Millisecond)
	if _, err := c.Forget(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	close(release)
	if v := <-done; v != 1 {
		t.Fatalf("the caller got %d; it is owed the value its function returned", v)
	}
	if v, ok, _ := c.Get[int](ctx, "k"); ok {
		t.Fatalf("Get = (%d, true); a value computed before the Forget must not be cached after it", v)
	}
	v, err := c.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) { return 2, nil })
	if err != nil || v != 2 {
		t.Fatalf("Remember after the Forget = (%d, %v); want a fresh run", v, err)
	}
}

func TestAForgetBeforeARunStartsDoesNotKeepItsValueOutOfTheCache(t *testing.T) {
	c, ctx, clk := newCache(t, cache.Options{})
	c.Forget(ctx, "k")
	clk.Advance(time.Millisecond)
	c.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) { return 1, nil })
	if v, ok, _ := c.Get[int](ctx, "k"); !ok || v != 1 {
		t.Fatalf("Get = (%d, %v); a Forget that ended before the run began must not stop it caching", v, ok)
	}
}

type profile struct {
	Name string `json:"name"`
}

type profileV2 struct {
	Name  string `json:"name"`
	Admin bool   `json:"admin"`
}

func TestAnEntryWrittenByAnotherShapeOfTheTypeIsAMissAndIsRecomputed(t *testing.T) {
	var buf bytes.Buffer
	c, ctx, _ := newCache(t, cache.Options{Log: slog.New(slog.NewTextHandler(&buf, nil))})
	if err := c.Set(ctx, "p", profile{Name: "ana"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := c.Get[profile](ctx, "p"); err != nil || !ok || got.Name != "ana" {
		t.Fatalf("Get of the same shape = (%+v, %v, %v)", got, ok, err)
	}
	if _, ok, err := c.Get[profileV2](ctx, "p"); ok || err != nil {
		t.Fatalf("Get of a shape with a new field = (%v, %v); want a miss, not a zero Admin", ok, err)
	}
	if !strings.Contains(buf.String(), "another shape") {
		t.Fatalf("log = %q; want the miss explained", buf.String())
	}
	v, err := c.Remember(ctx, "p", time.Minute, func(context.Context) (profileV2, error) { return profileV2{Name: "ana", Admin: true}, nil })
	if err != nil || !v.Admin {
		t.Fatalf("Remember = (%+v, %v); want the entry recomputed", v, err)
	}
}

func TestACounterAndAScalarCarryNoShapeTag(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	if _, err := c.Increment(ctx, "n", 2, time.Minute); err != nil {
		t.Fatal(err)
	}
	if n, ok, err := c.Get[int64](ctx, "n"); err != nil || !ok || n != 2 {
		t.Fatalf("Get[int64] = (%d, %v, %v)", n, ok, err)
	}
	c.Set(ctx, "s", []string{"a"}, time.Minute)
	if got, ok, _ := c.Get[[]string](ctx, "s"); !ok || len(got) != 1 {
		t.Fatalf("Get of a slice of strings = (%v, %v)", got, ok)
	}
	c.Set(ctx, "u", user{ID: 1}, time.Minute)
	if got, ok, err := c.Get[map[string]any](ctx, "u"); err != nil || !ok || got["id"] != float64(1) {
		t.Fatalf("a reader that names no struct reads a struct entry as before: (%v, %v, %v)", got, ok, err)
	}
}

func TestForgetDetachesInFlightRememberSoLaterCallersStartFresh(t *testing.T) {
	c, ctx, clk := newCache(t, cache.Options{})
	f1Started := make(chan struct{})
	f1Release := make(chan struct{})
	f1Done := make(chan int, 1)

	go func() {
		v, err := c.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) {
			close(f1Started)
			<-f1Release
			return 1, nil
		})
		if err != nil {
			t.Errorf("F1 Remember = %v", err)
		}
		f1Done <- v
	}()

	<-f1Started
	clk.Advance(time.Millisecond)
	if _, err := c.Forget(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Millisecond)

	// Caller arriving after Forget must NOT join F1 (which is still blocked); it starts F2 and gets 2.
	v2, err := c.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) {
		return 2, nil
	})
	if err != nil || v2 != 2 {
		t.Fatalf("Remember after Forget = (%d, %v); want fresh (2, nil)", v2, err)
	}

	close(f1Release)
	if v1 := <-f1Done; v1 != 1 {
		t.Fatalf("F1 returned %d; want 1", v1)
	}
	// F1 must not leave V_old (1) in the cache.
	if v, ok, err := c.Get[int](ctx, "k"); err != nil || (ok && v == 1) {
		t.Fatalf("Get after F1 ended = (%d, %v, %v); must never serve stale 1", v, ok, err)
	}
}

func TestForgetSameInstantAndNearComputeTimeoutStillUndoesStaleWrite(t *testing.T) {
	// Same-instant tick (clock does not advance between Remember start and Forget).
	c, ctx, _ := newCache(t, cache.Options{})
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan int, 1)
	go func() {
		v, _ := c.Remember(ctx, "same", time.Minute, func(context.Context) (int, error) {
			close(started)
			<-release
			return 1, nil
		})
		done <- v
	}()
	<-started
	if _, err := c.Forget(ctx, "same"); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done
	if v, ok, _ := c.Get[int](ctx, "same"); ok {
		t.Fatalf("Get after same-instant Forget = (%d, true); want evicted", v)
	}

	// fn finishes right as ComputeTimeout expires; the value is not kept.
	c2, ctx2, clk2 := newCache(t, cache.Options{ComputeTimeout: 40 * time.Millisecond})
	started2 := make(chan struct{})
	done2 := make(chan int, 1)
	go func() {
		v, _ := c2.Remember(ctx2, "near", time.Minute, func(fnCtx context.Context) (int, error) {
			close(started2)
			<-fnCtx.Done() // fn ignores cancellation and returns a stale value right at ComputeTimeout
			return 99, nil
		})
		done2 <- v
	}()
	<-started2
	clk2.Advance(time.Millisecond)
	if _, err := c2.Forget(ctx2, "near"); err != nil {
		t.Fatal(err)
	}
	<-done2
	if v, ok, _ := c2.Get[int](ctx2, "near"); ok {
		t.Fatalf("Get after Forget near ComputeTimeout = (%d, true); want stale write undone", v)
	}
}

func TestStaleForExclusiveBackgroundRefreshDoesNotStormAcrossInstances(t *testing.T) {
	ctx, clk := cachetest.Context(t)
	st := &counting{Store: cache.NewMemory(cache.MemoryOptions{})}
	const instances = 5
	caches := make([]*cache.Cache, instances)
	for i := range instances {
		caches[i] = cache.New(cache.Options{Store: st, Log: slog.New(slog.DiscardHandler)})
	}
	opts := []cache.RememberOption{cache.StaleFor(time.Hour), cache.Exclusive()}
	if v, err := caches[0].Remember(ctx, "k", time.Minute, func(context.Context) (int, error) { return 1, nil }, opts...); err != nil || v != 1 {
		t.Fatalf("initial Remember = (%d, %v)", v, err)
	}

	clk.Advance(2 * time.Minute) // now in stale window

	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	failingFn := func(context.Context) (int, error) {
		calls.Add(1)
		once.Do(func() { close(entered) })
		<-release
		return 0, errors.New("upstream down")
	}

	// Instance 0 starts the exclusive background refresh and holds the lock.
	if v, err := caches[0].Remember(ctx, "k", time.Minute, failingFn, opts...); err != nil || v != 1 {
		t.Fatalf("stale hit on instance 0 = (%d, %v)", v, err)
	}
	<-entered
	tripsBefore := st.trips()

	// Instances 1..4 also get stale hits; they must NOT poll or retry when instance 0 holds the lock.
	for i := 1; i < instances; i++ {
		if v, err := caches[i].Remember(ctx, "k", time.Minute, failingFn, opts...); err != nil || v != 1 {
			t.Fatalf("stale hit on instance %d = (%d, %v)", i, v, err)
		}
	}
	time.Sleep(100 * time.Millisecond)
	close(release)
	time.Sleep(50 * time.Millisecond)

	if got := calls.Load(); got != 1 {
		t.Fatalf("failing refresh fn ran %d times across %d instances; want 1 (no retry storm)", got, instances)
	}
	// Each of instances 1..4 should have made at most 1 Get + 1 Add (2 trips) and NOT polled repeatedly.
	if delta := st.trips() - tripsBefore; delta > int(instances)*3 {
		t.Fatalf("store round trips during background refresh = %d; want no polling storm", delta)
	}
}

type mapKeyA string
type mapKeyB string

func TestUntaggedJSONObjectAndDifferentMapKeyTypesAreShapeMismatches(t *testing.T) {
	var buf bytes.Buffer
	c, ctx, _ := newCache(t, cache.Options{Log: slog.New(slog.NewTextHandler(&buf, nil))})

	// Untagged JSON object (e.g. written via map[string]any) must be a shape mismatch for a struct type.
	if err := c.Set(ctx, "p", map[string]any{"name": "ana"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := c.Get[profileV2](ctx, "p"); ok || err != nil {
		t.Fatalf("Get[profileV2] of untagged JSON object = (%v, %v); want shape miss (false, nil)", ok, err)
	}
	v, err := c.Remember(ctx, "p", time.Minute, func(context.Context) (profileV2, error) {
		return profileV2{Name: "ana", Admin: true}, nil
	})
	if err != nil || !v.Admin {
		t.Fatalf("Remember[profileV2] = (%+v, %v); want recomputed entry", v, err)
	}

	// Maps with different key types carrying a struct value must have distinct shape tags.
	if err := c.Set(ctx, "m", map[mapKeyA]profile{"a": {Name: "ana"}}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := c.Get[map[mapKeyB]profile](ctx, "m"); ok || err != nil {
		t.Fatalf("Get[map[mapKeyB]profile] of map[mapKeyA]profile = (%v, %v); want shape miss (false, nil)", ok, err)
	}
	if got, ok, err := c.Get[map[mapKeyA]profile](ctx, "m"); err != nil || !ok || got["a"].Name != "ana" {
		t.Fatalf("Get[map[mapKeyA]profile] = (%+v, %v, %v); want hit", got, ok, err)
	}
}

// shared hides that the store is a Memory, so a Cache on it takes the path of a store that other
// instances share.
type shared struct{ cache.Store }

// inFlight starts a Remember of "k" whose function returns old once release is closed, and returns
// when the function is running.
func inFlight(t *testing.T, c *cache.Cache, ctx context.Context, old int) (release func() int) {
	t.Helper()
	started, gate, done := make(chan struct{}), make(chan struct{}), make(chan int, 1)
	go func() {
		v, err := c.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) {
			close(started)
			<-gate
			return old, nil
		})
		if err != nil {
			t.Errorf("the Remember in flight = %v", err)
		}
		done <- v
	}()
	<-started
	return func() int { close(gate); return <-done }
}

func stores() map[string]cache.Store {
	return map[string]cache.Store{
		"memory": cache.NewMemory(cache.MemoryOptions{}),
		"shared": shared{cache.NewMemory(cache.MemoryOptions{})},
	}
}

func TestARememberAfterAForgetOnAStillClockCachesOnItsSecondCall(t *testing.T) {
	for name, st := range stores() {
		t.Run(name, func(t *testing.T) {
			c, ctx, _ := newCache(t, cache.Options{Store: st})
			if _, err := c.Forget(ctx, "k"); err != nil {
				t.Fatal(err)
			}
			var runs atomic.Int32
			fn := func(context.Context) (int, error) { return int(runs.Add(1)), nil }
			for range 3 {
				if v, err := c.Remember(ctx, "k", time.Minute, fn); err != nil || v != 1 {
					t.Fatalf("Remember = (%d, %v) after %d runs; want the cached 1", v, err, runs.Load())
				}
			}
		})
	}
}

func TestASetMadeWhileARememberIsRunningIsNotOverwrittenByIt(t *testing.T) {
	for name, st := range stores() {
		t.Run(name, func(t *testing.T) {
			c, ctx, _ := newCache(t, cache.Options{Store: st})
			release := inFlight(t, c, ctx, 1)
			if err := c.Set(ctx, "k", 2, time.Minute); err != nil {
				t.Fatal(err)
			}
			if v := release(); v != 1 {
				t.Fatalf("the caller got %d; it is owed the value its function returned", v)
			}
			if v, ok, err := c.Get[int](ctx, "k"); err != nil || !ok || v != 2 {
				t.Fatalf("Get = (%d, %v, %v); want the value Set after the run began", v, ok, err)
			}
		})
	}
}

func TestASetOfAnotherInstanceIsNotOverwrittenByARememberInFlight(t *testing.T) {
	for name, st := range stores() {
		t.Run(name, func(t *testing.T) {
			a, ctx, _ := newCache(t, cache.Options{Store: st})
			b := cache.New(cache.Options{Store: st})
			release := inFlight(t, a, ctx, 1)
			if err := b.Set(ctx, "k", 2, time.Minute); err != nil {
				t.Fatal(err)
			}
			release()
			if v, ok, _ := a.Get[int](ctx, "k"); ok && v != 2 {
				t.Fatalf("Get = %d; the value read before the other instance's Set must not be cached over it", v)
			}
		})
	}
}

func TestAForgetOnAnInstanceWhoseClockIsBehindStillKeepsAFillInFlightOut(t *testing.T) {
	for name, st := range stores() {
		t.Run(name, func(t *testing.T) {
			a, actx, aclk := newCache(t, cache.Options{Store: st})
			bctx, _ := cachetest.Context(t)
			b := cache.New(cache.Options{Store: st})
			aclk.Advance(20 * time.Millisecond) // the instance that fills is 20 ms ahead
			release := inFlight(t, a, actx, 1)
			if _, err := b.Forget(bctx, "k"); err != nil {
				t.Fatal(err)
			}
			release()
			if v, ok, _ := a.Get[int](actx, "k"); ok {
				t.Fatalf("Get = %d; a value computed before the Forget must not be cached after it", v)
			}
		})
	}
}

func TestAFailingRefreshRunsOncePerBackoffIntervalAndLogsOncePerInterval(t *testing.T) {
	var buf syncBuffer
	c, ctx, clk := newCache(t, cache.Options{Log: slog.New(slog.NewTextHandler(&buf, nil))})
	var fail atomic.Bool
	var runs atomic.Int32
	fn := func(context.Context) (int, error) {
		runs.Add(1)
		if fail.Load() {
			return 0, errors.New("upstream down")
		}
		return 1, nil
	}
	hit := func() {
		t.Helper()
		if v, err := c.Remember(ctx, "k", time.Minute, fn, cache.StaleFor(time.Hour)); err != nil || v != 1 {
			t.Fatalf("stale hit = (%d, %v); want (1, nil)", v, err)
		}
	}
	hits := func() {
		for range 50 {
			hit()
			time.Sleep(time.Millisecond) // lets a refresh that was started end
		}
	}
	logs := func() int { return strings.Count(buf.String(), "refreshing a stale entry failed") }
	hit()
	fail.Store(true)
	clk.Advance(2 * time.Minute)
	hits()
	if got := runs.Load(); got != 2 || logs() != 1 {
		t.Fatalf("50 stale hits with the upstream down ran the function %d times and logged %d times; want 1 refresh and 1 line", got-1, logs())
	}
	clk.Advance(time.Second) // the first wait is at most 1 s
	hits()
	if got := runs.Load(); got != 3 || logs() != 2 {
		t.Fatalf("after the first wait: %d refreshes and %d lines; want 2 and 2", got-1, logs())
	}
	clk.Advance(time.Second) // the second wait is over 1 s
	hits()
	if got := runs.Load(); got != 3 {
		t.Fatalf("a second after the second failure: %d refreshes; want still 2, since the wait grows", got-1)
	}
	clk.Advance(time.Second)
	fail.Store(false)
	hits()
	if got := runs.Load(); got != 4 {
		t.Fatalf("after the second wait: %d runs; want the refresh that succeeds", got)
	}
	// A success forgets the failures: the next one starts at a second again.
	fail.Store(true)
	clk.Advance(2 * time.Minute)
	hits()
	clk.Advance(time.Second)
	hits()
	if got := runs.Load(); got != 6 {
		t.Fatalf("after a success the wait starts over: %d runs; want 6", got)
	}
}

func TestALoaderThatEndsItsGoroutineDoesNotBlockTheNextCallForItsKey(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{Log: slog.New(slog.DiscardHandler)})
	_, err := c.Remember(ctx, "k", time.Minute, func(context.Context) (int, error) {
		runtime.Goexit()
		return 0, nil
	})
	if err == nil || !strings.Contains(err.Error(), "runtime.Goexit") {
		t.Fatalf("Remember of a loader that called Goexit = %v; want an error that says so", err)
	}
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if v, err := c.Remember(wait, "k", time.Minute, func(context.Context) (int, error) { return 7, nil }); err != nil || v != 7 {
		t.Fatalf("the next Remember = (%d, %v); want a fresh run", v, err)
	}
}

func TestATTLAndStaleForWhoseSumOverflowsAreRefused(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	fn := func(context.Context) (int, error) { return 1, nil }
	_, err := c.Remember(ctx, "k", math.MaxInt64, fn, cache.StaleFor(time.Second))
	if err == nil || !strings.Contains(err.Error(), "ttl") || !strings.Contains(err.Error(), "StaleFor") {
		t.Fatalf("Remember = %v; want an error naming ttl and StaleFor", err)
	}
	if _, err := c.Remember(ctx, "k", math.MaxInt64-time.Second, fn, cache.StaleFor(time.Second)); err != nil {
		t.Fatalf("a sum of exactly MaxInt64 = %v; want it cached", err)
	}
	if _, ok, _ := c.Get[int](ctx, "k"); !ok {
		t.Fatal("the value was not cached")
	}
}

type contact struct {
	Nick bites.Opt[string]
	Age  bites.Null[int]
}

func TestARememberOfAStructHoldingAnOptAndANullReturnsTheLoadersValuesOnTheMissAndOnTheHit(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	want := contact{Nick: bites.Some("ace"), Age: bites.NonNull(36)}
	var calls atomic.Int32
	load := func(context.Context) (contact, error) { calls.Add(1); return want, nil }
	for _, when := range []string{"miss", "hit"} {
		if got, err := c.Remember(ctx, "u", time.Minute, load); err != nil || got != want {
			t.Errorf("Remember on the %s = (%#v, %v), want %#v", when, got, err, want)
		}
	}
	if calls.Load() != 1 {
		t.Errorf("the loader ran %d times, want 1", calls.Load())
	}
}

type inner struct{ Name string }

type innerV2 struct {
	Name  string
	Admin bool
}

func TestAnEntryHoldingAnOptOrANullOfAnotherShapeIsAMiss(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{Log: slog.New(slog.DiscardHandler)})
	if err := c.Set(ctx, "o", bites.Some(inner{Name: "ana"}), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := c.Set(ctx, "n", struct{ V bites.Null[inner] }{bites.NonNull(inner{Name: "ana"})}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := c.Get[bites.Opt[innerV2]](ctx, "o"); ok || err != nil {
		t.Errorf("an Opt of a shape with a new field = (%#v, %v, %v), want a miss", got, ok, err)
	}
	if got, ok, err := c.Get[struct{ V bites.Null[innerV2] }](ctx, "n"); ok || err != nil {
		t.Errorf("a Null of a shape with a new field = (%#v, %v, %v), want a miss", got, ok, err)
	}
	if got, ok, err := c.Get[bites.Opt[inner]](ctx, "o"); err != nil || !ok || got != bites.Some(inner{Name: "ana"}) {
		t.Errorf("an Opt of the same shape = (%#v, %v, %v)", got, ok, err)
	}
}
