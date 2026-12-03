package cache_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/cache/cachetest"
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
	mustPanic(t, "cache.New: Store is nil: give a store, such as cache.NewMemory(cache.MemoryOptions{}), or the one of modules/pgcache or modules/rediscache", func() { cache.New(cache.Options{}) })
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
		if _, _, err := cache.Get[int](ctx, c, key); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Get(%q) = %v; want an error containing %q", key, err, want)
		}
		if err := cache.Set(ctx, c, key, 1, time.Minute); err == nil {
			t.Errorf("Set(%q) returned no error", key)
		}
		if _, err := c.Increment(ctx, key, 1, time.Minute); err == nil {
			t.Errorf("Increment(%q) returned no error", key)
		}
		if _, err := c.Lock(ctx, key, time.Minute, 0); err == nil {
			t.Errorf("Lock(%q) returned no error", key)
		}
	}
}

func TestATTLThatIsNotPositiveIsAnErrorNotAForeverEntry(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	for _, ttl := range []time.Duration{0, -time.Second} {
		err := cache.Set(ctx, c, "k", 1, ttl)
		if err == nil || !strings.Contains(err.Error(), "an entry lives a positive time, so give how long it may be served, such as 5*time.Minute") {
			t.Errorf("Set with ttl %v = %v; want an error that says what to give", ttl, err)
		}
		if _, err := cache.Remember(ctx, c, "k", ttl, func(context.Context) (int, error) { return 1, nil }); err == nil {
			t.Errorf("Remember with ttl %v returned no error", ttl)
		}
		if _, err := c.Increment(ctx, "k", 1, ttl); err == nil {
			t.Errorf("Increment with ttl %v returned no error", ttl)
		}
		if _, err := c.Lock(ctx, "k", ttl, 0); err == nil {
			t.Errorf("Lock with ttl %v returned no error", ttl)
		}
	}
	if _, ok, _ := cache.Get[int](ctx, c, "k"); ok {
		t.Error("a call with a ttl that is not positive stored something")
	}
}

func TestAValueSetIsReadBackAsItsType(t *testing.T) {
	c, ctx, clk := newCache(t, cache.Options{})
	want := user{ID: 42, Name: "Ana", Tags: []string{"a", "b"}}
	if err := cache.Set(ctx, c, "user:42", want, time.Minute); err != nil {
		t.Fatal(err)
	}
	got, ok, err := cache.Get[user](ctx, c, "user:42")
	if err != nil || !ok || got.ID != 42 || got.Name != "Ana" || len(got.Tags) != 2 {
		t.Fatalf("Get = (%+v, %v, %v); want the value set", got, ok, err)
	}
	clk.Advance(time.Minute)
	if _, ok, err := cache.Get[user](ctx, c, "user:42"); ok || err != nil {
		t.Fatalf("Get after the ttl = (_, %v, %v); want a miss with no error", ok, err)
	}
	if _, ok, err := cache.Get[user](ctx, c, "never"); ok || err != nil {
		t.Fatalf("Get of a key never set = (_, %v, %v); want a miss with no error", ok, err)
	}
}

func TestAnEntryThatDoesNotDecodeAsTheTypeAskedIsAnErrorNamingTheKeyAndTheType(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	cache.Set(ctx, c, "k", "text", time.Minute)
	_, ok, err := cache.Get[user](ctx, c, "k")
	if ok || err == nil || !strings.Contains(err.Error(), `the entry "k" does not decode as cache_test.user`) {
		t.Fatalf("Get as the wrong type = (_, %v, %v); want an error naming the key and the type", ok, err)
	}
}

func TestAValueTooLargeOrNotEncodableIsAnErrorAndStoresNothing(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{MaxValueBytes: 100})
	err := cache.Set(ctx, c, "big", strings.Repeat("x", 200), time.Minute)
	if err == nil || !strings.Contains(err.Error(), `the value for "big" is 202 bytes encoded, over the limit of 100: cache a smaller value, or raise Options.MaxValueBytes`) {
		t.Fatalf("Set of a large value = %v", err)
	}
	if _, ok, _ := cache.Get[string](ctx, c, "big"); ok {
		t.Error("a refused Set stored something")
	}
	if err := cache.Set(ctx, c, "ch", make(chan int), time.Minute); err == nil || !strings.Contains(err.Error(), "cannot be encoded as JSON") {
		t.Errorf("Set of a channel = %v; want an error that says it cannot be encoded as JSON", err)
	}
	_, err = cache.Remember(ctx, c, "big2", time.Minute, func(context.Context) (string, error) { return strings.Repeat("x", 200), nil })
	if err == nil || !strings.Contains(err.Error(), "over the limit of 100") {
		t.Errorf("Remember of a large value = %v; want the limit in the error", err)
	}
}

func TestTwoCachesWithDifferentPrefixesOnOneStoreDoNotMeet(t *testing.T) {
	ctx, _ := cachetest.Context(t)
	store := cache.NewMemory(cache.MemoryOptions{})
	a, b := cache.New(cache.Options{Store: store, Prefix: "a"}), cache.New(cache.Options{Store: store, Prefix: "b"})
	cache.Set(ctx, a, "k", 1, time.Minute)
	if _, ok, _ := cache.Get[int](ctx, b, "k"); ok {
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
	first, err := cache.Remember(ctx, c, "u", time.Minute, fn)
	if err != nil {
		t.Fatal(err)
	}
	second, err := cache.Remember(ctx, c, "u", time.Minute, fn)
	if err != nil || calls.Load() != 1 {
		t.Fatalf("after two calls: err %v, fn called %d times; want one", err, calls.Load())
	}
	if first.notes != "" || second.notes != "" || first.Name != second.Name {
		t.Fatalf("a miss returned %+v and a hit %+v; they must be the same: what the cache holds, decoded", first, second)
	}
	clk.Advance(time.Minute)
	cache.Remember(ctx, c, "u", time.Minute, fn)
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
	if _, err := cache.Remember(ctx, c, "k", time.Minute, fn); !errors.Is(err, boom) {
		t.Fatalf("Remember = %v; want the function's error through errors.Is", err)
	}
	v, err := cache.Remember(ctx, c, "k", time.Minute, fn)
	if err != nil || v != 7 || calls.Load() != 2 {
		t.Fatalf("second Remember = (%d, %v) after %d calls; want (7, nil) and 2: an error is not cached", v, err, calls.Load())
	}
}

func TestAValueThatMeansNothingIsCachedLikeAnyOther(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	var calls atomic.Int32
	fn := func(context.Context) (*user, error) { calls.Add(1); return nil, nil }
	for range 3 {
		u, err := cache.Remember(ctx, c, "ghost", time.Minute, fn)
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
			u, err := cache.Remember(ctx, c, "k", time.Minute, fn)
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
	_, err := cache.Remember(short, c, "k", time.Minute, fn)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), `waiting for the value of "k"`) {
		t.Fatalf("Remember with a ctx that ended = %v; want its deadline error naming the key", err)
	}
	<-started
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if v, ok, _ := cache.Get[int](ctx0, c, "k"); ok && v == 9 {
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
	go cache.Remember(leader, c, "k", time.Minute, fn)
	<-started
	done := make(chan error, 1)
	go func() {
		v, err := cache.Remember(ctx, c, "k", time.Minute, fn)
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
	_, err := cache.Remember(ctx, c, "k", time.Minute, func(ctx context.Context) (int, error) {
		sawClock = bites.Now(ctx).Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		_, hasDeadline = ctx.Deadline()
		return 1, nil
	})
	if err != nil || !sawClock || !hasDeadline {
		t.Fatalf("err %v, the function saw the app's clock = %v, a deadline = %v; want nil, true, true", err, sawClock, hasDeadline)
	}
	_ = clk
	_, err = cache.Remember(ctx, c, "slow", time.Minute, func(ctx context.Context) (int, error) {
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
	_, err := cache.Remember(ctx, c, "k", time.Minute, func(context.Context) (int, error) { panic("boom") })
	if err == nil || !strings.Contains(err.Error(), "the function given to Remember panicked: boom") {
		t.Fatalf("Remember = %v; want an error that says the function panicked", err)
	}
	if !strings.Contains(buf.String(), "stack") || !strings.Contains(buf.String(), "key=k") {
		t.Fatalf("log = %q; want the panic with its stack and the key", buf.String())
	}
	if v, err := cache.Remember(ctx, c, "k", time.Minute, func(context.Context) (int, error) { return 3, nil }); err != nil || v != 3 {
		t.Fatalf("after a panic Remember = (%d, %v); want it to work again", v, err)
	}
}

func TestAnEntryOfAnotherTypeIsLoggedRecomputedAndReplaced(t *testing.T) {
	var buf bytes.Buffer
	c, ctx, _ := newCache(t, cache.Options{Log: slog.New(slog.NewTextHandler(&buf, nil))})
	cache.Set(ctx, c, "k", "text from an older deploy", time.Minute)
	v, err := cache.Remember(ctx, c, "k", time.Minute, func(context.Context) (user, error) { return user{ID: 2}, nil })
	if err != nil || v.ID != 2 {
		t.Fatalf("Remember = (%+v, %v); want the value computed", v, err)
	}
	if !strings.Contains(buf.String(), "does not decode as the type Remember wants") || !strings.Contains(buf.String(), "key=k") {
		t.Fatalf("log = %q; want the replaced entry reported with its key", buf.String())
	}
	if got, ok, _ := cache.Get[user](ctx, c, "k"); !ok || got.ID != 2 {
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
		v, err := cache.Remember(ctx, c, "k", time.Minute, fn, cache.StaleFor(time.Hour))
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
	for calls.Load() < 2 || func() bool { v, _, _ := cache.Get[int](ctx, c, "k"); return v != 2 }() {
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
	cache.Remember(ctx, c, "k", time.Minute, fn, cache.StaleFor(time.Hour))
	fail.Store(true)
	clk.Advance(2 * time.Minute)
	v, err := cache.Remember(ctx, c, "k", time.Minute, fn, cache.StaleFor(time.Hour))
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
	if _, err := cache.Remember(ctx, c, "k", time.Minute, fn, cache.StaleFor(time.Hour)); err == nil {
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
	_, err := cache.Remember(ctx, c, "k", time.Minute, func(context.Context) (int, error) { return 1, nil }, cache.StaleFor(-time.Second))
	if err == nil || !strings.Contains(err.Error(), "StaleFor is -1s: give a positive duration, or leave StaleFor out") {
		t.Fatalf("Remember = %v", err)
	}
	if _, err := cache.Remember[int](ctx, c, "k", time.Minute, nil); err == nil || !strings.Contains(err.Error(), "nil function") {
		t.Fatalf("Remember with a nil function = %v; want an error that says so", err)
	}
}

func TestAStoreFailureIsReturnedWrappedAndNeverTakenForAMiss(t *testing.T) {
	boom := errors.New("connection refused")
	ctx, _ := cachetest.Context(t)
	c := cache.New(cache.Options{Store: failing{boom}})
	if _, _, err := cache.Get[int](ctx, c, "k"); !errors.Is(err, boom) || !strings.Contains(err.Error(), `cache: get "k"`) {
		t.Errorf("Get = %v", err)
	}
	var calls int
	_, err := cache.Remember(ctx, c, "k", time.Minute, func(context.Context) (int, error) { calls++; return 1, nil })
	if !errors.Is(err, boom) || calls != 0 {
		t.Errorf("Remember = %v after %d calls; want the store's error and no computation on top of a store that is down", err, calls)
	}
	if err := cache.Set(ctx, c, "k", 1, time.Minute); !errors.Is(err, boom) {
		t.Errorf("Set = %v", err)
	}
	if _, err := c.Lock(ctx, "k", time.Minute, 0); !errors.Is(err, boom) || errors.Is(err, cache.ErrLocked) {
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
	if n, ok, err := cache.Get[int64](ctx, c, "hits"); err != nil || !ok || n != 3 {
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
	cache.Set(ctx, c, "obj", user{ID: 1}, time.Minute)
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
	cache.Set(ctx, c, "k", user{ID: 1, Name: "Ana"}, time.Hour)
	b.ReportAllocs()
	for b.Loop() {
		cache.Get[user](ctx, c, "k")
	}
}

func BenchmarkRememberHit(b *testing.B) {
	ctx := context.Background()
	c := cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})})
	fn := func(context.Context) (user, error) { return user{ID: 1, Name: "Ana"}, nil }
	cache.Remember(ctx, c, "k", time.Hour, fn)
	b.ReportAllocs()
	for b.Loop() {
		cache.Remember(ctx, c, "k", time.Hour, fn)
	}
}
