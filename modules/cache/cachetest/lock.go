package cachetest

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/cache"
)

// TestLock holds a cache.Store to the rule of specs/cache-lock (ADR 0105, ADR 0096) through the
// Lock of a Cache: the runs the model checks, played against the store. Instances are Caches that
// share the store, as instances of an application share a Postgres or a Redis. One subtest a
// promise: at most one instance inside its lease, a Release never removes another holder's lock, a
// lock that was lost is reported as cache.ErrLockLost, and a waiting Lock takes the lock once it is
// free. newStore is called once for each subtest and must return a store with no state of any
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
		var heldUntil time.Time // the end of the live lease, zero for none
		for r := range rounds {
			if rng.IntN(2) == 0 {
				clk.Advance(ttl)
			}
			now := clk.Now()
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
					l, err := c.Lock(ctx, "k", ttl, 0)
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
				heldUntil = now.Add(ttl)
				if rng.IntN(2) == 0 {
					if err := winners[0].Release(ctx); err != nil {
						t.Fatalf("round %d: Release of a live lock = %v", r, err)
					}
					heldUntil = time.Time{}
				}
			}
		}
	})
	run("a holder whose ttl ended cannot release the lock of the one that took it after", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, instance func() *cache.Cache) {
		a, b, c := instance(), instance(), instance()
		old, err := a.Lock(ctx, "k", ttl, 0)
		if err != nil {
			t.Fatal(err)
		}
		clk.Advance(ttl)
		cur, err := b.Lock(ctx, "k", ttl, 0)
		if err != nil {
			t.Fatalf("Lock after the ttl = %v; want it taken", err)
		}
		if err := old.Release(ctx); !errors.Is(err, cache.ErrLockLost) {
			t.Fatalf("Release by the holder whose ttl ended = %v; want ErrLockLost", err)
		}
		if _, err := c.Lock(ctx, "k", ttl, 0); !errors.Is(err, cache.ErrLocked) {
			t.Fatalf("Lock after the old holder's Release = %v; want ErrLocked: the old holder removed the new one's lock", err)
		}
		if err := cur.Release(ctx); err != nil {
			t.Fatalf("Release by the current holder = %v", err)
		}
	})
	run("a lock that ended is reported as lost, and a second Release is nil", func(t *testing.T, ctx context.Context, clk *bitetest.Clock, instance func() *cache.Cache) {
		a := instance()
		l, _ := a.Lock(ctx, "k", ttl, 0)
		clk.Advance(2 * ttl)
		if err := l.Release(ctx); !errors.Is(err, cache.ErrLockLost) {
			t.Fatalf("Release of a lock whose ttl ended on a free key = %v; want ErrLockLost", err)
		}
		if err := l.Release(ctx); err != nil {
			t.Fatalf("a second Release = %v; want nil", err)
		}
		l2, _ := a.Lock(ctx, "k", ttl, 0)
		if err := l2.Release(ctx); err != nil {
			t.Fatalf("Release of a live lock = %v; want nil", err)
		}
	})
	run("a Lock that waits takes the lock when its holder releases it and gives up with ErrLocked when it does not", func(t *testing.T, ctx context.Context, _ *bitetest.Clock, instance func() *cache.Cache) {
		a, b := instance(), instance()
		held, _ := a.Lock(ctx, "k", time.Minute, 0)
		go func() { time.Sleep(50 * time.Millisecond); held.Release(ctx) }()
		l, err := b.Lock(ctx, "k", time.Minute, 5*time.Second)
		if err != nil {
			t.Fatalf("Lock with a wait = %v; want it taken once the holder released", err)
		}
		if _, err := a.Lock(ctx, "k", time.Minute, 60*time.Millisecond); !errors.Is(err, cache.ErrLocked) {
			t.Fatalf("Lock whose wait ended = %v; want ErrLocked", err)
		}
		l.Release(ctx)
	})
}
