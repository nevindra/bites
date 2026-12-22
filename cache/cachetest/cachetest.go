// Package cachetest holds the suite a cache.Store is tested with, as bitetest holds the suites of
// the core's interfaces (ADR 0086). It lives beside the Store because the interface is the
// module's, not the core's, and bitetest imports the core only (ADR 0105).
package cachetest

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/cache"
	"github.com/nevindra/bites/job"
)

// TestStore checks a cache.Store against the contract of its doc comment, one subtest a promise:
// a miss is (false, nil), an entry lives for its whole ttl and no longer, judged on bites.Now(ctx),
// Add and Increment are atomic for a key under concurrent callers, DeleteIf removes and ExtendIf
// extends only a live entry of an equal value, a counter keeps its end, and a done context changes nothing. newStore is called once for
// each subtest and must return a store with no state of any earlier one (a new table, a new key
// prefix); it may call t.Cleanup. Each subtest hands the store a context that carries a
// bitetest.Clock and moves it with Advance, so the suite never sleeps and a store that reads its
// own clock fails at once. A nil newStore fails the test.
func TestStore(t *testing.T, newStore func(t *testing.T) cache.Store) {
	t.Helper()
	if newStore == nil {
		t.Fatal("cachetest.TestStore: newStore is nil: give a function that returns a new cache.Store for each subtest")
	}
	const ttl = time.Minute
	run := func(name string, f func(t *testing.T, ctx context.Context, clk *bitetest.Clock, s cache.Store)) {
		t.Run(name, func(t *testing.T) {
			ctx, clk := Context(t)
			f(t, ctx, clk, newStore(t))
		})
	}
	set := func(t *testing.T, ctx context.Context, s cache.Store, key, value string, ttl time.Duration) {
		t.Helper()
		if err := s.Set(ctx, key, []byte(value), ttl); err != nil {
			t.Fatalf("Set(%q) returned the error %v", key, err)
		}
	}
	get := func(t *testing.T, ctx context.Context, s cache.Store, key string) (string, bool) {
		t.Helper()
		e, ok, err := s.Get(ctx, key)
		if err != nil {
			t.Fatalf("Get(%q) returned the error %v", key, err)
		}
		return string(e.Value), ok
	}
	incr := func(t *testing.T, ctx context.Context, s cache.Store, key string, delta int64) int64 {
		t.Helper()
		n, err := s.Increment(ctx, key, delta, ttl)
		if err != nil {
			t.Fatalf("Increment(%q, %d) returned the error %v", key, delta, err)
		}
		return n
	}

	t.Run("a store option holds on every implementation of its store", func(t *testing.T) {
		boundaries(t, newStore)
	})

	run("a key never set is a miss with no error", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, s cache.Store) {
		e, ok, err := s.Get(ctx, "nobody")
		if ok || err != nil || e.Value != nil {
			t.Fatalf("Get of a key never set = (%+v, %v, %v); want (Entry{}, false, nil)", e, ok, err)
		}
	})
	run("a value set is returned whole and ends ttl after now on the app's clock", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, s cache.Store) {
		now := bites.Now(ctx)
		set(t, ctx, s, "k", "hello", ttl)
		e, ok, err := s.Get(ctx, "k")
		if err != nil || !ok || string(e.Value) != "hello" {
			t.Fatalf("Get = (%q, %v, %v); want (\"hello\", true, nil)", e.Value, ok, err)
		}
		if d := e.Expires.Sub(now.Add(ttl)); d < -time.Millisecond || d > time.Millisecond {
			t.Fatalf("Expires is %v, want %v (now plus ttl, on bites.Now(ctx)); a store that reads its own clock fails here", e.Expires, now.Add(ttl))
		}
	})
	run("any bytes are kept: empty, binary, a NUL byte and a megabyte", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, s cache.Store) {
		for i, v := range [][]byte{{}, {0, 1, 2, 0xff, 0xfe}, []byte("a\x00b"), bytes.Repeat([]byte("x"), 1<<20)} {
			k := fmt.Sprintf("bytes-%d", i)
			if err := s.Set(ctx, k, v, ttl); err != nil {
				t.Fatalf("Set of %d bytes returned the error %v", len(v), err)
			}
			e, ok, err := s.Get(ctx, k)
			if err != nil || !ok || !bytes.Equal(e.Value, v) {
				t.Fatalf("Get after Set of %d bytes = (%d bytes, %v, %v); want the same bytes", len(v), len(e.Value), ok, err)
			}
		}
	})
	run("the bytes Set was given are copied, so changing them later changes nothing", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, s cache.Store) {
		b := []byte("original")
		if err := s.Set(ctx, "k", b, ttl); err != nil {
			t.Fatal(err)
		}
		copy(b, "CHANGED!")
		if v, _ := get(t, ctx, s, "k"); v != "original" {
			t.Fatalf("Get = %q after the caller changed the slice it gave; want \"original\": a Store keeps its own copy", v)
		}
	})
	run("an entry lives until its ttl has passed and no longer", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, s cache.Store) {
		set(t, ctx, s, "k", "v", ttl)
		clk.Advance(ttl - time.Millisecond)
		if _, ok := get(t, ctx, s, "k"); !ok {
			t.Fatal("Get missed a millisecond before the ttl ended; an entry lives the whole ttl, judged on bites.Now(ctx)")
		}
		clk.Advance(time.Millisecond)
		if v, ok := get(t, ctx, s, "k"); ok {
			t.Fatalf("Get returned %q when the ttl had passed; an expired entry is a miss, judged on bites.Now(ctx)", v)
		}
	})
	run("each entry has the ttl it was set with", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, s cache.Store) {
		set(t, ctx, s, "short", "v", time.Second)
		set(t, ctx, s, "long", "v", time.Hour)
		clk.Advance(2 * time.Second)
		if _, ok := get(t, ctx, s, "short"); ok {
			t.Fatal("an entry set for a second was still there after two")
		}
		if _, ok := get(t, ctx, s, "long"); !ok {
			t.Fatal("an entry set for an hour was gone after two seconds")
		}
	})
	run("Set replaces the value and the ttl", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, s cache.Store) {
		set(t, ctx, s, "k", "one", time.Second)
		set(t, ctx, s, "k", "two", time.Hour)
		clk.Advance(time.Minute)
		if v, ok := get(t, ctx, s, "k"); !ok || v != "two" {
			t.Fatalf("Get = (%q, %v) after a second Set; want (\"two\", true): the new value and the new ttl replace the old", v, ok)
		}
	})
	run("keys are compared whole and any text is a key", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, s cache.Store) {
		keys := []string{"a", "A", "a ", "café", "日本語", "a:b/c%d'e\"f", "k\\n", strings.Repeat("k", 300), "%", "_", "a_b", "a%b"}
		for i, k := range keys {
			set(t, ctx, s, k, "value-"+strconv.Itoa(i), ttl)
		}
		for i, k := range keys {
			if v, ok := get(t, ctx, s, k); !ok || v != "value-"+strconv.Itoa(i) {
				t.Fatalf("Get(%q) = (%q, %v); want (%q, true): keys are compared byte for byte", k, v, ok, "value-"+strconv.Itoa(i))
			}
		}
	})
	run("Add sets a free key, and a held key is refused with false and no error", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, s cache.Store) {
		if ok, err := s.Add(ctx, "k", []byte("first"), ttl); err != nil || !ok {
			t.Fatalf("Add of a free key = (%v, %v); want (true, nil)", ok, err)
		}
		if ok, err := s.Add(ctx, "k", []byte("second"), ttl); err != nil || ok {
			t.Fatalf("Add of a held key = (%v, %v); want (false, nil): another holder is not an error", ok, err)
		}
		if v, _ := get(t, ctx, s, "k"); v != "first" {
			t.Fatalf("Get = %q after a refused Add; want \"first\": a refused Add changes nothing", v)
		}
	})
	run("Add holds a key for its ttl and frees it when the ttl has passed", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, s cache.Store) {
		s.Add(ctx, "k", []byte("first"), ttl)
		clk.Advance(ttl - time.Millisecond)
		if ok, _ := s.Add(ctx, "k", []byte("x"), ttl); ok {
			t.Fatal("Add answered true a millisecond before the ttl ended")
		}
		clk.Advance(time.Millisecond)
		if ok, err := s.Add(ctx, "k", []byte("second"), ttl); err != nil || !ok {
			t.Fatalf("Add after the ttl = (%v, %v); want (true, nil): an expired entry is free", ok, err)
		}
		if v, _ := get(t, ctx, s, "k"); v != "second" {
			t.Fatalf("Get = %q; want \"second\"", v)
		}
	})
	run("Add of a key Set made is refused and a Set over an Add replaces it", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, s cache.Store) {
		set(t, ctx, s, "k", "set", ttl)
		if ok, _ := s.Add(ctx, "k", []byte("add"), ttl); ok {
			t.Fatal("Add answered true for a key that Set made")
		}
		s.Add(ctx, "j", []byte("add"), ttl)
		set(t, ctx, s, "j", "set", ttl)
		if v, _ := get(t, ctx, s, "j"); v != "set" {
			t.Fatalf("Get = %q; want \"set\"", v)
		}
	})
	run("two callers never both Add one key", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, s cache.Store) {
		const rounds, callers = 60, 8
		for r := range rounds {
			key := fmt.Sprintf("race@%d", r)
			var (
				wg    sync.WaitGroup
				mu    sync.Mutex
				wins  int
				start = make(chan struct{})
			)
			for c := range callers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					ok, err := s.Add(ctx, key, []byte(strconv.Itoa(c)), ttl)
					if err != nil {
						t.Errorf("Add(%q) returned the error %v", key, err)
						return
					}
					if ok {
						mu.Lock()
						wins++
						mu.Unlock()
					}
				}()
			}
			close(start)
			wg.Wait()
			if wins != 1 {
				t.Fatalf("round %d: %d of %d callers added %q at once; want exactly 1", r, wins, callers, key)
			}
		}
	})
	run("Delete says whether a live entry was removed", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, s cache.Store) {
		set(t, ctx, s, "k", "v", ttl)
		if ok, err := s.Delete(ctx, "k"); err != nil || !ok {
			t.Fatalf("Delete of a live entry = (%v, %v); want (true, nil)", ok, err)
		}
		if _, ok := get(t, ctx, s, "k"); ok {
			t.Fatal("Get found the entry after Delete")
		}
		if ok, err := s.Delete(ctx, "k"); err != nil || ok {
			t.Fatalf("Delete of a missing key = (%v, %v); want (false, nil)", ok, err)
		}
		set(t, ctx, s, "e", "v", time.Second)
		clk.Advance(time.Minute)
		if ok, err := s.Delete(ctx, "e"); err != nil || ok {
			t.Fatalf("Delete of an expired entry = (%v, %v); want (false, nil): it was not live", ok, err)
		}
	})
	run("DeleteIf removes the entry only when its value is equal", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, s cache.Store) {
		set(t, ctx, s, "k", "mine", ttl)
		if ok, err := s.DeleteIf(ctx, "k", []byte("yours")); err != nil || ok {
			t.Fatalf("DeleteIf with another value = (%v, %v); want (false, nil)", ok, err)
		}
		if v, ok := get(t, ctx, s, "k"); !ok || v != "mine" {
			t.Fatalf("Get = (%q, %v) after a refused DeleteIf; want the entry untouched", v, ok)
		}
		if ok, err := s.DeleteIf(ctx, "k", []byte("min")); err != nil || ok {
			t.Fatalf("DeleteIf with a prefix of the value = (%v, %v); want (false, nil): the value is compared whole", ok, err)
		}
		if ok, err := s.DeleteIf(ctx, "k", []byte("mine")); err != nil || !ok {
			t.Fatalf("DeleteIf with the value = (%v, %v); want (true, nil)", ok, err)
		}
		if _, ok := get(t, ctx, s, "k"); ok {
			t.Fatal("Get found the entry after DeleteIf removed it")
		}
		if ok, err := s.DeleteIf(ctx, "k", []byte("mine")); err != nil || ok {
			t.Fatalf("DeleteIf of a missing key = (%v, %v); want (false, nil)", ok, err)
		}
	})
	run("DeleteIf leaves an expired entry and a newer holder's entry alone", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, s cache.Store) {
		s.Add(ctx, "lock", []byte("old"), time.Second)
		clk.Advance(2 * time.Second)
		if ok, _ := s.Add(ctx, "lock", []byte("new"), ttl); !ok {
			t.Fatal("Add after the ttl was refused")
		}
		if ok, err := s.DeleteIf(ctx, "lock", []byte("old")); err != nil || ok {
			t.Fatalf("DeleteIf by the holder whose ttl ended = (%v, %v); want (false, nil): it must never free the lock of the holder after it", ok, err)
		}
		if v, ok := get(t, ctx, s, "lock"); !ok || v != "new" {
			t.Fatalf("Get = (%q, %v); want the new holder's entry kept", v, ok)
		}
	})
	run("ExtendIf moves the end of a live entry holding the value to ttl from now and keeps the value", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, s cache.Store) {
		set(t, ctx, s, "k", "mine", ttl)
		clk.Advance(ttl / 2)
		now := bites.Now(ctx)
		if ok, err := s.ExtendIf(ctx, "k", []byte("mine"), ttl); err != nil || !ok {
			t.Fatalf("ExtendIf with the value = (%v, %v); want (true, nil)", ok, err)
		}
		e, ok, err := s.Get(ctx, "k")
		if err != nil || !ok || string(e.Value) != "mine" {
			t.Fatalf("Get after ExtendIf = (%q, %v, %v); want the value kept", e.Value, ok, err)
		}
		if d := e.Expires.Sub(now.Add(ttl)); d < -time.Millisecond || d > time.Millisecond {
			t.Fatalf("Expires is %v after ExtendIf, want %v: ttl from now on bites.Now(ctx), not from the first end", e.Expires, now.Add(ttl))
		}
		clk.Advance(ttl - time.Millisecond)
		if _, ok := get(t, ctx, s, "k"); !ok {
			t.Fatal("the entry ended at its first end although ExtendIf moved it")
		}
		if ok, err := s.ExtendIf(ctx, "k", []byte("mine"), time.Second); err != nil || !ok {
			t.Fatalf("ExtendIf to a shorter ttl = (%v, %v); want (true, nil)", ok, err)
		}
		clk.Advance(time.Second)
		if _, ok := get(t, ctx, s, "k"); ok {
			t.Fatal("the entry outlived the shorter ttl ExtendIf gave it: the ttl is from now, not added")
		}
	})
	run("ExtendIf changes nothing for another value, a prefix of it, or a missing key", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, s cache.Store) {
		set(t, ctx, s, "k", "mine", ttl)
		before, _, _ := s.Get(ctx, "k")
		for _, v := range []string{"yours", "min", "mine ", ""} {
			if ok, err := s.ExtendIf(ctx, "k", []byte(v), time.Hour); err != nil || ok {
				t.Fatalf("ExtendIf with %q = (%v, %v); want (false, nil): the value is compared whole", v, ok, err)
			}
		}
		if after, _, _ := s.Get(ctx, "k"); !after.Expires.Equal(before.Expires) || string(after.Value) != "mine" {
			t.Fatalf("Get = (%q, %v) after refused ExtendIfs; want (\"mine\", %v): a refused ExtendIf changes nothing", after.Value, after.Expires, before.Expires)
		}
		if ok, err := s.ExtendIf(ctx, "nobody", []byte("mine"), ttl); err != nil || ok {
			t.Fatalf("ExtendIf of a missing key = (%v, %v); want (false, nil)", ok, err)
		}
		if _, ok := get(t, ctx, s, "nobody"); ok {
			t.Fatal("ExtendIf of a missing key made an entry")
		}
	})
	run("ExtendIf never brings back an entry that ended, nor extends a newer holder's", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, s cache.Store) {
		s.Add(ctx, "lock", []byte("old"), time.Second)
		clk.Advance(time.Second)
		if ok, err := s.ExtendIf(ctx, "lock", []byte("old"), ttl); err != nil || ok {
			t.Fatalf("ExtendIf of an entry whose ttl ended = (%v, %v); want (false, nil): an entry that ended is never revived", ok, err)
		}
		if _, ok := get(t, ctx, s, "lock"); ok {
			t.Fatal("Get found the entry ExtendIf was refused for: it was brought back")
		}
		if ok, _ := s.Add(ctx, "lock", []byte("new"), time.Second); !ok {
			t.Fatal("Add of a key whose entry ended was refused after an ExtendIf: the ExtendIf revived it")
		}
		before, _, _ := s.Get(ctx, "lock")
		if ok, err := s.ExtendIf(ctx, "lock", []byte("old"), time.Hour); err != nil || ok {
			t.Fatalf("ExtendIf by the holder whose ttl ended = (%v, %v); want (false, nil): it must never extend the lock of the holder after it", ok, err)
		}
		if after, ok, _ := s.Get(ctx, "lock"); !ok || string(after.Value) != "new" || !after.Expires.Equal(before.Expires) {
			t.Fatalf("Get = (%q, %v, %v); want the new holder's entry with its own end %v", after.Value, after.Expires, ok, before.Expires)
		}
	})
	run("Increment starts at the delta, adds, and counts down", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, s cache.Store) {
		for i, step := range []struct{ delta, want int64 }{{1, 1}, {1, 2}, {5, 7}, {-3, 4}, {-10, -6}, {0, -6}} {
			if got := incr(t, ctx, s, "n", step.delta); got != step.want {
				t.Fatalf("step %d: Increment by %d = %d; want %d", i, step.delta, got, step.want)
			}
		}
		if v, _ := get(t, ctx, s, "n"); v != "-6" {
			t.Fatalf("Get = %q; want \"-6\": a counter is its decimal text", v)
		}
	})
	run("Increment keeps the end of its window and starts a new one after it", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, s cache.Store) {
		incr(t, ctx, s, "n", 1)
		first, _, _ := s.Get(ctx, "n")
		clk.Advance(ttl / 2)
		incr(t, ctx, s, "n", 1)
		second, _, _ := s.Get(ctx, "n")
		if !second.Expires.Equal(first.Expires) {
			t.Fatalf("Expires moved from %v to %v by a second Increment; a counter is a window that opens at its first increment", first.Expires, second.Expires)
		}
		clk.Advance(ttl/2 + time.Millisecond)
		if got := incr(t, ctx, s, "n", 1); got != 1 {
			t.Fatalf("Increment after the window = %d; want 1: an expired counter starts again", got)
		}
	})
	run("Increment reads the decimal text of an integer and refuses an entry that is not one", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, s cache.Store) {
		set(t, ctx, s, "k", `{"a":1}`, ttl)
		if n, err := s.Increment(ctx, "k", 1, ttl); err == nil {
			t.Fatalf("Increment of an entry that is not an integer = (%d, nil); want an error", n)
		}
		if v, _ := get(t, ctx, s, "k"); v != `{"a":1}` {
			t.Fatalf("Get = %q after a refused Increment; want the entry untouched", v)
		}
		set(t, ctx, s, "n", "41", ttl)
		if got := incr(t, ctx, s, "n", 1); got != 42 {
			t.Fatalf("Increment of an entry Set made as \"41\" = %d; want 42: an integer's decimal text is a counter", got)
		}
	})
	run("Increment that would overflow an int64 is an error that changes nothing", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, s cache.Store) {
		const max = int64(1<<63 - 1)
		incr(t, ctx, s, "n", max)
		if n, err := s.Increment(ctx, "n", 1, ttl); err == nil {
			t.Fatalf("Increment past the largest int64 = (%d, nil); want an error", n)
		}
		if v, _ := get(t, ctx, s, "n"); v != strconv.FormatInt(max, 10) {
			t.Fatalf("Get = %q after the refused Increment; want %d", v, max)
		}
	})
	run("concurrent Increments add up exactly", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, s cache.Store) {
		const callers, each = 8, 50
		var wg sync.WaitGroup
		for range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range each {
					if _, err := s.Increment(ctx, "n", 1, ttl); err != nil {
						t.Errorf("Increment returned the error %v", err)
						return
					}
				}
			}()
		}
		wg.Wait()
		if v, _ := get(t, ctx, s, "n"); v != strconv.Itoa(callers*each) {
			t.Fatalf("Get = %q after %d concurrent Increments; want \"%d\": Increment is atomic for a key", v, callers*each, callers*each)
		}
	})
	run("a ttl that is not positive is an error from Set, Add, ExtendIf and Increment and stores nothing", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, s cache.Store) {
		set(t, ctx, s, "x", "v", ttl)
		before, _, _ := s.Get(ctx, "x")
		for _, d := range []time.Duration{0, -time.Second} {
			if ok, err := s.ExtendIf(ctx, "x", []byte("v"), d); err == nil || ok {
				t.Errorf("ExtendIf with a ttl of %v = (%v, %v); want (false, error)", d, ok, err)
			}
			if err := s.Set(ctx, "k", []byte("v"), d); err == nil {
				t.Errorf("Set with a ttl of %v returned no error", d)
			}
			if ok, err := s.Add(ctx, "k", []byte("v"), d); err == nil || ok {
				t.Errorf("Add with a ttl of %v = (%v, %v); want (false, error)", d, ok, err)
			}
			if _, err := s.Increment(ctx, "k", 1, d); err == nil {
				t.Errorf("Increment with a ttl of %v returned no error", d)
			}
		}
		if _, ok := get(t, ctx, s, "k"); ok {
			t.Fatal("a call with a ttl that is not positive stored an entry")
		}
		if after, ok, _ := s.Get(ctx, "x"); !ok || !after.Expires.Equal(before.Expires) {
			t.Fatal("an ExtendIf with a ttl that is not positive changed the entry")
		}
	})
	for _, skew := range []time.Duration{2 * time.Second, -2 * time.Second} {
		t.Run(fmt.Sprintf("Expires is on the app's clock when the app's is %v off the store's", skew), func(t *testing.T) {
			ctx := contextOn(t, skewed(skew))
			s := newStore(t)
			now := bites.Now(ctx)
			set(t, ctx, s, "k", "v", 10*time.Second)
			e, ok, err := s.Get(ctx, "k")
			if err != nil || !ok {
				t.Fatalf("Get = (%v, %v)", ok, err)
			}
			if d := e.Expires.Sub(now.Add(10 * time.Second)); d < -time.Second || d > time.Second {
				t.Fatalf("Expires is %v off the app's now plus ttl: give bites.Now(ctx) plus the life the entry has left, never an instant read from another clock", d)
			}
			c := cache.New(cache.Options{Store: s, Log: slog.New(slog.DiscardHandler)})
			var runs atomic.Int32
			for range 20 {
				v, err := c.Remember(ctx, "stale", 1500*time.Millisecond, func(context.Context) (int, error) { return int(runs.Add(1)), nil }, cache.StaleFor(10*time.Second))
				if err != nil || v != 1 {
					t.Fatalf("Remember = (%d, %v); want the value of the first run", v, err)
				}
			}
			time.Sleep(50 * time.Millisecond) // a refresh that was started has run by now
			if n := runs.Load(); n != 1 {
				t.Fatalf("20 calls inside the ttl ran the function %d times; want 1", n)
			}
		})
	}
	run("a done context changes nothing and returns its error", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, s cache.Store) {
		set(t, ctx, s, "k", "v", ttl)
		done, cancel := context.WithCancel(ctx)
		cancel()
		if err := s.Set(done, "j", []byte("v"), ttl); err == nil {
			t.Error("Set with a done ctx returned no error")
		}
		if ok, err := s.Add(done, "a", []byte("v"), ttl); err == nil || ok {
			t.Errorf("Add with a done ctx = (%v, %v); want (false, error)", ok, err)
		}
		if _, ok, err := s.Get(done, "k"); err == nil || ok {
			t.Errorf("Get with a done ctx = (_, %v, %v); want (false, error)", ok, err)
		}
		if ok, err := s.Delete(done, "k"); err == nil || ok {
			t.Errorf("Delete with a done ctx = (%v, %v); want (false, error)", ok, err)
		}
		if ok, err := s.DeleteIf(done, "k", []byte("v")); err == nil || ok {
			t.Errorf("DeleteIf with a done ctx = (%v, %v); want (false, error)", ok, err)
		}
		if _, err := s.Increment(done, "n", 1, ttl); err == nil {
			t.Error("Increment with a done ctx returned no error")
		}
		before, _, _ := s.Get(ctx, "k")
		if ok, err := s.ExtendIf(done, "k", []byte("v"), time.Hour); err == nil || ok {
			t.Errorf("ExtendIf with a done ctx = (%v, %v); want (false, error)", ok, err)
		}
		if after, _, _ := s.Get(ctx, "k"); !after.Expires.Equal(before.Expires) {
			t.Error("an ExtendIf with a done ctx moved the entry's end")
		}
		if _, ok := get(t, ctx, s, "j"); ok {
			t.Error("a Set with a done ctx stored an entry")
		}
		if _, ok := get(t, ctx, s, "a"); ok {
			t.Error("an Add with a done ctx stored an entry")
		}
		if _, ok := get(t, ctx, s, "n"); ok {
			t.Error("an Increment with a done ctx stored a counter")
		}
		if v, ok := get(t, ctx, s, "k"); !ok || v != "v" {
			t.Errorf("Get = (%q, %v); a Delete with a done ctx removed the entry", v, ok)
		}
	})
}

// skewed is the clock of an instance whose time differs from its store's by a fixed step: it runs,
// so a store judges expiry on its own clock, and Now is off by the step.
type skewed time.Duration

func (s skewed) Now() time.Time                                  { return time.Now().Add(time.Duration(s)) }
func (s skewed) AfterFunc(d time.Duration, f func()) bites.Timer { return time.AfterFunc(d, f) }

// Context returns a context that carries an app on a new bitetest.Clock, which bites.Now reads, and
// the clock: a test of a Cache or a Store that moves time uses it as the suite does. The app is
// stopped when t ends.
func Context(t *testing.T) (context.Context, *bitetest.Clock) {
	t.Helper()
	clk := bitetest.NewClock()
	return contextOn(t, clk), clk
}

// contextOn is a context that carries an app on clock, stopped when t ends.
func contextOn(t *testing.T, clock bites.Clock) context.Context {
	t.Helper()
	got := make(chan context.Context, 1)
	app := bites.New(bites.Options{Clock: clock})
	app.Manage(job.Worker("cachetest-clock", func(ctx context.Context) error {
		got <- ctx
		<-ctx.Done()
		return nil
	}))
	bitetest.New(t, app)
	select {
	case ctx := <-got:
		return ctx
	case <-time.After(5 * time.Second):
		t.Fatal("cachetest: the app that carries the suite's clock did not start in 5s")
		return nil
	}
}
