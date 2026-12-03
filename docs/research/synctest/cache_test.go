package synctest_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/cache"
)

func TestCacheTTLOnAPlainContextInABubble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		c := cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})})
		if err := c.Set(ctx, "k", "v", time.Minute); err != nil {
			t.Fatal(err)
		}
		time.Sleep(59 * time.Second)
		if _, ok, _ := c.Get[string](ctx, "k"); !ok {
			t.Fatal("expired early")
		}
		time.Sleep(2 * time.Second)
		if _, ok, _ := c.Get[string](ctx, "k"); ok {
			t.Fatal("did not expire at 60s of fake time")
		}
	})
}

// A lock's wait and the ttl of its entry: the wait is the machine's clock (time.Now, time.NewTimer)
// in the code, the entry's expiry is bites.Now(ctx). Both are the bubble's clock here.
func TestCacheLockWaitAndTTLInABubble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		c := cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})})
		l, err := c.Lock(ctx, "job", 10*time.Second, 0)
		if err != nil {
			t.Fatal(err)
		}
		_ = l
		start := time.Now()
		if _, err := c.Lock(ctx, "job", 10*time.Second, 3*time.Second); !errors.Is(err, cache.ErrLocked) {
			t.Fatalf("want ErrLocked after waiting 3s, got %v", err)
		}
		if el := time.Since(start); el < 3*time.Second || el > 4*time.Second {
			t.Fatalf("waited %v of fake time, want 3s", el)
		}
		// the second waiter outlives the first holder's 10 s ttl: it gets the lock when the entry expires
		l2, err := c.Lock(ctx, "job", 10*time.Second, 20*time.Second)
		if err != nil {
			t.Fatalf("a waiter of 20s did not get a lock whose ttl is 10s: %v", err)
		}
		if el := time.Since(start); el < 10*time.Second || el > 14*time.Second {
			t.Fatalf("got the lock after %v, want about 10s", el)
		}
		if err := l.Extend(ctx, time.Minute); !errors.Is(err, cache.ErrLockLost) {
			t.Fatalf("the first holder's Extend: want ErrLockLost, got %v", err)
		}
		_ = l2.Release(ctx)
	})
}

func TestCacheRememberStaleForInABubble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		c := cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})})
		n := 0
		fn := func(context.Context) (int, error) { n++; return n, nil }
		get := func() int {
			v, err := c.Remember(ctx, "r", time.Minute, fn, cache.StaleFor(30*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		if get() != 1 {
			t.Fatal("first")
		}
		time.Sleep(30 * time.Second)
		if get() != 1 || n != 1 {
			t.Fatalf("fresh hit recomputed, n=%d", n)
		}
		time.Sleep(45 * time.Second) // 75s: stale, inside the 30s grace window
		if v := get(); v != 1 {
			t.Fatalf("stale read gave %d, want the stale 1", v)
		}
		synctest.Wait() // the background refresh finishes inside the bubble
		if v := get(); v != 2 {
			t.Fatalf("after the refresh want 2, got %d (n=%d)", v, n)
		}
	})
}

// Inside a handler the ctx carries the app's clock: with no WithClock it is the real one, the bubble's.
func TestCacheTTLInAHandlerOfTheEngineInABubble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})})
		app := bites.New()
		app.Public()
		app.Get("/c", func(ctx context.Context, _ empty) (user, error) {
			v, err := c.Remember(ctx, "u", time.Minute, func(context.Context) (user, error) { return user{ID: time.Now().Unix()}, nil })
			return v, err
		})
		srv := bitetest.Start(t, app)
		a := bitetest.JSON[user](t, srv.Do(bitetest.Request{Method: "GET", Target: "/c"}))
		time.Sleep(30 * time.Second)
		b := bitetest.JSON[user](t, srv.Do(bitetest.Request{Method: "GET", Target: "/c"}))
		time.Sleep(31 * time.Second)
		d := bitetest.JSON[user](t, srv.Do(bitetest.Request{Method: "GET", Target: "/c"}))
		if a.ID != b.ID || d.ID == a.ID {
			t.Fatalf("ids %d %d %d: want the first two equal and the third new", a.ID, b.ID, d.ID)
		}
	})
}
