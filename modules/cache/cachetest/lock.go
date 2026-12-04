package cachetest

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/cache"
)

// TestLock holds a cache.Store to the rule of specs/cache-lock (ADR 0105, ADR 0096) through the
// Lock of a Cache: the runs the model checks, played against the store. Instances are Caches that
// share the store, as instances of an application share a Postgres or a Redis. One subtest a
// promise: at most one instance inside its lease (Extend moving its end), a Release never removes
// and an Extend never extends another holder's lock, an Extend never brings back a lock that ended, a
// lock that was lost is reported as cache.ErrLockLost, a waiting Lock takes the lock once it is
// free, and a Remember with cache.Exclusive runs its function on one instance at a time. newStore is called once for each subtest and must return a store with no state of any
// earlier one. A nil newStore fails the test.
func TestLock(t *testing.T, newStore func(t *testing.T) cache.Store) {
	t.Helper()
	if newStore == nil {
		t.Fatal("cachetest.TestLock: newStore is nil: give a function that returns a new cache.Store for each subtest")
	}
	const ttl = time.Second
	run := func(name string, f func(t *testing.T, ctx context.Context, clk *bitetest.Clock, instance func() *cache.Cache)) {
		t.Run(name, func(t *testing.T) {
			ctx, clk := Context(t)
			s := newStore(t)
			f(t, ctx, clk, func() *cache.Cache { return cache.New(cache.Options{Store: s}) })
		})
	}
	run("at most one instance is inside its lease at once, whatever order they come in and time passes", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, instance func() *cache.Cache) {
		const instances, rounds = 3, 40
		cs := make([]*cache.Cache, instances)
		for i := range cs {
			cs[i] = instance()
		}
		rng := rand.New(rand.NewPCG(1, 2))
		var (
			heldUntil time.Time   // the end of the live lease, zero for none
			cur       *cache.Lock // the last holder, until it releases or hears its lock was lost
		)
		for r := range rounds {
			if rng.IntN(2) == 0 {
				clk.Advance(ttl / 2)
			}
			now := clk.Now()
			if cur != nil && rng.IntN(3) == 0 {
				err := cur.Extend(ctx, ttl)
				switch live := heldUntil.After(now); {
				case live && err != nil:
					t.Fatalf("round %d: Extend of a live lock = %v; want nil", r, err)
				case live:
					heldUntil = now.Add(ttl)
				case !errors.Is(err, cache.ErrLockLost):
					t.Fatalf("round %d: Extend of a lock whose lease ended = %v; want ErrLockLost", r, err)
				default:
					cur = nil
				}
			}
			var (
				wg      sync.WaitGroup
				mu      sync.Mutex
				winners []*cache.Lock
				start   = make(chan struct{})
			)
			for _, c := range cs {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					l, err := c.TryLock(ctx, "k", ttl)
					switch {
					case err == nil:
						mu.Lock()
						winners = append(winners, l)
						mu.Unlock()
					case !errors.Is(err, cache.ErrLocked):
						t.Errorf("Lock returned the error %v; want a lock or ErrLocked", err)
					}
				}()
			}
			close(start)
			wg.Wait()
			live := heldUntil.After(now)
			switch {
			case live && len(winners) != 0:
				t.Fatalf("round %d: %d instances took a lock whose lease was still live: two instances inside their leases", r, len(winners))
			case !live && len(winners) != 1:
				t.Fatalf("round %d: %d instances took a free lock; want exactly 1", r, len(winners))
			}
			if len(winners) == 1 {
				heldUntil, cur = now.Add(ttl), winners[0]
				if rng.IntN(3) == 0 {
					if err := cur.Release(ctx); err != nil {
						t.Fatalf("round %d: Release of a live lock = %v", r, err)
					}
					heldUntil, cur = time.Time{}, nil
				}
			}
		}
	})
	run("a holder whose ttl ended cannot release the lock of the one that took it after", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, instance func() *cache.Cache) {
		a, b, c := instance(), instance(), instance()
		old, err := a.TryLock(ctx, "k", ttl)
		if err != nil {
			t.Fatal(err)
		}
		clk.Advance(ttl)
		cur, err := b.TryLock(ctx, "k", ttl)
		if err != nil {
			t.Fatalf("Lock after the ttl = %v; want it taken", err)
		}
		if err := old.Release(ctx); !errors.Is(err, cache.ErrLockLost) {
			t.Fatalf("Release by the holder whose ttl ended = %v; want ErrLockLost", err)
		}
		if _, err := c.TryLock(ctx, "k", ttl); !errors.Is(err, cache.ErrLocked) {
			t.Fatalf("Lock after the old holder's Release = %v; want ErrLocked: the old holder removed the new one's lock", err)
		}
		if err := cur.Release(ctx); err != nil {
			t.Fatalf("Release by the current holder = %v", err)
		}
	})
	run("a lock that ended is reported as lost, and a second Release is nil", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, instance func() *cache.Cache) {
		a := instance()
		l, _ := a.TryLock(ctx, "k", ttl)
		clk.Advance(2 * ttl)
		if err := l.Release(ctx); !errors.Is(err, cache.ErrLockLost) {
			t.Fatalf("Release of a lock whose ttl ended on a free key = %v; want ErrLockLost", err)
		}
		if err := l.Release(ctx); err != nil {
			t.Fatalf("a second Release = %v; want nil", err)
		}
		l2, _ := a.TryLock(ctx, "k", ttl)
		if err := l2.Release(ctx); err != nil {
			t.Fatalf("Release of a live lock = %v; want nil", err)
		}
	})
	run("a holder that extends its lock keeps it to the new end and no instance takes it before", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, instance func() *cache.Cache) {
		a, b := instance(), instance()
		l, err := a.TryLock(ctx, "k", ttl)
		if err != nil {
			t.Fatal(err)
		}
		clk.Advance(ttl - time.Millisecond)
		if err := l.Extend(ctx, ttl); err != nil {
			t.Fatalf("Extend of a live lock = %v; want nil", err)
		}
		clk.Advance(ttl - time.Millisecond)
		if _, err := b.TryLock(ctx, "k", ttl); !errors.Is(err, cache.ErrLocked) {
			t.Fatalf("Lock before the extended end = %v; want ErrLocked: two instances inside their leases", err)
		}
		clk.Advance(time.Millisecond)
		taken, err := b.TryLock(ctx, "k", ttl)
		if err != nil {
			t.Fatalf("Lock at the extended end = %v; want it taken", err)
		}
		if err := l.Release(ctx); !errors.Is(err, cache.ErrLockLost) {
			t.Fatalf("Release by the holder whose extended ttl ended = %v; want ErrLockLost", err)
		}
		taken.Release(ctx)
	})
	run("an Extend after the ttl ended is reported as lost and does not bring the lock back", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, instance func() *cache.Cache) {
		a, b := instance(), instance()
		l, err := a.TryLock(ctx, "k", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		clk.Advance(time.Minute)
		if err := l.Extend(ctx, time.Hour); !errors.Is(err, cache.ErrLockLost) {
			t.Fatalf("Extend of a lock whose ttl ended on a free key = %v; want ErrLockLost", err)
		}
		next, err := b.TryLock(ctx, "k", time.Minute)
		if err != nil {
			t.Fatalf("Lock after a refused Extend = %v; want it taken: the Extend brought back a lock that ended", err)
		}
		next.Release(ctx)
	})
	run("a holder whose ttl ended cannot extend the lock of the one that took it after", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, instance func() *cache.Cache) {
		a, b, c := instance(), instance(), instance()
		old, err := a.TryLock(ctx, "k", ttl)
		if err != nil {
			t.Fatal(err)
		}
		clk.Advance(ttl)
		cur, err := b.TryLock(ctx, "k", ttl)
		if err != nil {
			t.Fatalf("Lock after the ttl = %v; want it taken", err)
		}
		if err := old.Extend(ctx, time.Hour); !errors.Is(err, cache.ErrLockLost) {
			t.Fatalf("Extend by the holder whose ttl ended = %v; want ErrLockLost", err)
		}
		clk.Advance(ttl)
		l, err := c.TryLock(ctx, "k", ttl)
		if err != nil {
			t.Fatalf("Lock after the new holder's ttl = %v; want it taken: the old holder's Extend extended the new one's lock", err)
		}
		if err := cur.Extend(ctx, ttl); !errors.Is(err, cache.ErrLockLost) {
			t.Fatalf("Extend by the second holder after its ttl = %v; want ErrLockLost", err)
		}
		if err := l.Extend(ctx, ttl); err != nil {
			t.Fatalf("Extend by the current holder = %v; want nil", err)
		}
		if err := l.Release(ctx); err != nil {
			t.Fatalf("Release after Extend = %v; want nil", err)
		}
		if err := l.Extend(ctx, ttl); !errors.Is(err, cache.ErrLockLost) {
			t.Fatalf("Extend after Release = %v; want ErrLockLost", err)
		}
		if _, err := a.TryLock(ctx, "k", ttl); err != nil {
			t.Fatalf("Lock after Release and a refused Extend = %v; want it taken", err)
		}
	})
	run("a Remember with Exclusive runs its function on one instance at a time and the others get its value", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, instance func() *cache.Cache) {
		const instances = 3
		var (
			running, most, calls atomic.Int32
			wg                   sync.WaitGroup
			start                = make(chan struct{})
		)
		fn := func(context.Context) (int, error) {
			calls.Add(1)
			n := running.Add(1)
			defer running.Add(-1)
			for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
			}
			time.Sleep(50 * time.Millisecond)
			return 42, nil
		}
		for range instances {
			c := instance()
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				v, err := c.Remember(ctx, "k", time.Minute, fn, cache.Exclusive())
				if err != nil || v != 42 {
					t.Errorf("Remember with Exclusive = (%d, %v); want (42, nil)", v, err)
				}
			}()
		}
		close(start)
		wg.Wait()
		if most.Load() != 1 || calls.Load() != 1 {
			t.Fatalf("the function ran %d times, at most %d at once, across %d instances; want once: the others wait for the value it stores", calls.Load(), most.Load(), instances)
		}
	})
	run("a Lock takes the lock when its holder releases it and gives up with ErrLocked and its ctx's error when its ctx ends first", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, instance func() *cache.Cache) {
		a, b := instance(), instance()
		held, _ := a.TryLock(ctx, "k", time.Minute)
		go func() { time.Sleep(50 * time.Millisecond); held.Release(ctx) }()
		wait, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		l, err := b.Lock(wait, "k", time.Minute)
		if err != nil {
			t.Fatalf("Lock = %v; want it taken once the holder released", err)
		}
		short, cancelShort := context.WithTimeout(ctx, 60*time.Millisecond)
		defer cancelShort()
		if _, err := a.Lock(short, "k", time.Minute); !errors.Is(err, cache.ErrLocked) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Lock whose ctx ended = %v; want ErrLocked and context.DeadlineExceeded", err)
		}
		l.Release(ctx)
	})
}
