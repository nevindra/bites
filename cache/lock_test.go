package cache_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites/cache"
)

func TestALockIsHeldByOneCallerAtATimeAndFreeAfterRelease(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	l, err := c.TryLock(ctx, "report", time.Minute)
	if err != nil || l == nil || len(l.Token()) != 32 {
		t.Fatalf("Lock = (%v, %v); want a lock with a 32 character token", l, err)
	}
	_, err = c.TryLock(ctx, "report", time.Minute)
	if !errors.Is(err, cache.ErrLocked) || !strings.Contains(err.Error(), `lock "report" is held by another holder; TryLock tried once and does not wait`) {
		t.Fatalf("second Lock = %v; want ErrLocked saying it tried once", err)
	}
	if err := l.Release(ctx); err != nil {
		t.Fatalf("Release = %v", err)
	}
	l2, err := c.TryLock(ctx, "report", time.Minute)
	if err != nil || l2.Token() == l.Token() {
		t.Fatalf("Lock after Release = (%v, %v); want a new holder with its own token", l2, err)
	}
	if err := l.Release(ctx); err != nil {
		t.Fatalf("a second Release of the first lock = %v; want nil and nothing removed", err)
	}
	if _, err := c.TryLock(ctx, "report", time.Minute); !errors.Is(err, cache.ErrLocked) {
		t.Fatal("a second Release of a released lock freed the lock of the holder after it")
	}
}

func TestAHolderWhoseTTLEndedCannotReleaseTheLockOfTheOneAfterIt(t *testing.T) {
	c, ctx, clk := newCache(t, cache.Options{})
	old, _ := c.TryLock(ctx, "job", time.Second)
	clk.Advance(2 * time.Second)
	cur, err := c.TryLock(ctx, "job", time.Minute)
	if err != nil {
		t.Fatalf("Lock after the ttl = %v; want it acquired", err)
	}
	err = old.Release(ctx)
	if !errors.Is(err, cache.ErrLockLost) || !strings.Contains(err.Error(), "ended before Release") {
		t.Fatalf("Release by the old holder = %v; want ErrLockLost", err)
	}
	if _, err := c.TryLock(ctx, "job", time.Minute); !errors.Is(err, cache.ErrLocked) {
		t.Fatal("the old holder's Release freed the new holder's lock")
	}
	if err := cur.Release(ctx); err != nil {
		t.Fatalf("Release by the current holder = %v", err)
	}
}

func TestALockThatWasNeverReleasedEndsWithItsTTL(t *testing.T) {
	c, ctx, clk := newCache(t, cache.Options{})
	c.TryLock(ctx, "job", time.Minute)
	clk.Advance(time.Minute - time.Millisecond)
	if _, err := c.TryLock(ctx, "job", time.Minute); !errors.Is(err, cache.ErrLocked) {
		t.Fatalf("Lock before the ttl = %v; want ErrLocked", err)
	}
	clk.Advance(time.Millisecond)
	if _, err := c.TryLock(ctx, "job", time.Minute); err != nil {
		t.Fatalf("Lock after the ttl = %v; want it free", err)
	}
}

func TestLockWaitsForTheHolderToReleaseAndTakesTheLock(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	held, _ := c.TryLock(ctx, "k", time.Minute)
	go func() { time.Sleep(60 * time.Millisecond); held.Release(ctx) }()
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	start := time.Now()
	l, err := c.Lock(wait, "k", time.Minute)
	if err != nil || l == nil {
		t.Fatalf("Lock = %v; want it acquired once released", err)
	}
	if d := time.Since(start); d < 50*time.Millisecond || d > time.Second {
		t.Fatalf("waited %v; want about 60ms", d)
	}
}

func TestLockStopsWaitingWhenItsContextEndsAndTheErrorIsBothTheContextsAndErrLocked(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	c.TryLock(ctx, "k", time.Minute)
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Lock(short, "k", time.Minute)
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, cache.ErrLocked) {
		t.Fatalf("Lock = %v; want an error that is both the ctx's and ErrLocked", err)
	}
	if d := time.Since(start); d < 40*time.Millisecond || d > time.Second {
		t.Fatalf("gave up after %v; want about 50ms", d)
	}
}

func TestTryLockReturnsErrLockedAtOnceWhenTheLockIsHeld(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	if _, err := c.TryLock(ctx, "k", time.Minute); err != nil {
		t.Fatalf("TryLock of a free lock = %v", err)
	}
	start := time.Now()
	_, err := c.TryLock(ctx, "k", time.Minute)
	if !errors.Is(err, cache.ErrLocked) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("TryLock of a held lock = %v; want ErrLocked", err)
	}
	if time.Since(start) > 5*time.Millisecond {
		t.Fatal("TryLock waited")
	}
}

func TestALockWaitedForIsJudgedOnTheAppsClockNotTheMachines(t *testing.T) {
	c, ctx, clk := newCache(t, cache.Options{})
	if _, err := c.TryLock(ctx, "k", time.Minute); err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		_, err := c.Lock(ctx, "k", time.Minute)
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("Lock returned %v before the holder's minute had passed on the app's clock", err)
	case <-time.After(60 * time.Millisecond):
	}
	clk.Advance(2 * time.Minute)
	select {
	case err := <-got:
		if err != nil {
			t.Fatalf("Lock = %v; want it taken once the holder's ttl ended on the app's clock", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Lock did not take the lock after the app's clock passed the holder's ttl")
	}
}

func TestALockAndAValueOfTheSameNameDoNotMeet(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	c.Set(ctx, "user:42", "cached", time.Minute)
	l, err := c.TryLock(ctx, "user:42", time.Minute)
	if err != nil {
		t.Fatalf("Lock of a name a value has = %v", err)
	}
	if v, _, _ := c.Get[string](ctx, "user:42"); v != "cached" {
		t.Fatalf("Get = %q after Lock; want the value", v)
	}
	l.Release(ctx)
	if ok, _ := c.Forget(ctx, "user:42"); !ok {
		t.Fatal("Forget did not find the value after the lock was released")
	}
}

func TestManyCallersNeverHoldOneLockAtOnce(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	wait, cancelWait := context.WithTimeout(ctx, 5*time.Second)
	defer cancelWait()
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		inside  int
		maxSeen int
		got     int
	)
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				l, err := c.Lock(wait, "crit", time.Minute)
				if err != nil {
					t.Errorf("Lock = %v", err)
					return
				}
				mu.Lock()
				inside++
				got++
				maxSeen = max(maxSeen, inside)
				mu.Unlock()
				time.Sleep(time.Millisecond)
				mu.Lock()
				inside--
				mu.Unlock()
				if err := l.Release(ctx); err != nil {
					t.Errorf("Release = %v", err)
				}
			}
		}()
	}
	wg.Wait()
	if maxSeen != 1 || got != 80 {
		t.Fatalf("%d holders at once at most, %d acquisitions; want 1 and 80", maxSeen, got)
	}
}

func TestAHolderExtendsItsLockAndTheLockEndsTtlAfterTheExtend(t *testing.T) {
	c, ctx, clk := newCache(t, cache.Options{})
	l, _ := c.TryLock(ctx, "job", time.Minute)
	clk.Advance(50 * time.Second)
	if err := l.Extend(ctx, time.Minute); err != nil {
		t.Fatalf("Extend of a live lock = %v; want nil", err)
	}
	clk.Advance(59 * time.Second)
	if _, err := c.TryLock(ctx, "job", time.Minute); !errors.Is(err, cache.ErrLocked) {
		t.Fatalf("Lock before the extended end = %v; want ErrLocked", err)
	}
	clk.Advance(time.Second)
	if _, err := c.TryLock(ctx, "job", time.Minute); err != nil {
		t.Fatalf("Lock at the extended end = %v; want it free", err)
	}
	for _, d := range []time.Duration{0, -time.Second} {
		if err := l.Extend(ctx, d); err == nil || !strings.Contains(err.Error(), "the lock's ttl is") {
			t.Fatalf("Extend with a ttl of %v = %v; want an error saying what to give", d, err)
		}
	}
}

func TestAHolderWhoseTTLEndedCannotExtendTheLockOfTheOneAfterIt(t *testing.T) {
	c, ctx, clk := newCache(t, cache.Options{})
	old, _ := c.TryLock(ctx, "job", time.Second)
	clk.Advance(2 * time.Second)
	cur, err := c.TryLock(ctx, "job", time.Second)
	if err != nil {
		t.Fatalf("Lock after the ttl = %v; want it acquired", err)
	}
	err = old.Extend(ctx, time.Hour)
	if !errors.Is(err, cache.ErrLockLost) || !strings.Contains(err.Error(), `extend lock "job": it ended before Extend`) {
		t.Fatalf("Extend by the old holder = %v; want ErrLockLost", err)
	}
	clk.Advance(time.Second)
	if _, err := c.TryLock(ctx, "job", time.Minute); err != nil {
		t.Fatalf("Lock after the new holder's ttl = %v; want it free: the old holder's Extend extended the new holder's lock", err)
	}
	if err := cur.Release(ctx); !errors.Is(err, cache.ErrLockLost) {
		t.Fatalf("Release by the second holder after its ttl = %v; want ErrLockLost", err)
	}
}

func TestAnExtendAfterReleaseIsLostAndTakesNothing(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	l, _ := c.TryLock(ctx, "job", time.Minute)
	l.Release(ctx)
	if err := l.Extend(ctx, time.Minute); !errors.Is(err, cache.ErrLockLost) || !strings.Contains(err.Error(), "it was released") {
		t.Fatalf("Extend after Release = %v; want ErrLockLost saying it was released", err)
	}
	if _, err := c.TryLock(ctx, "job", time.Minute); err != nil {
		t.Fatalf("Lock after Release and Extend = %v; want it free", err)
	}
}

func TestConcurrentReleaseNeverProducesFalseErrLockLost(t *testing.T) {
	c, ctx, _ := newCache(t, cache.Options{})
	for range 50 {
		l, err := c.TryLock(ctx, "job", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		const callers = 8
		start := make(chan struct{})
		errs := make(chan error, callers)
		var wg sync.WaitGroup
		for range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs <- l.Release(ctx)
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("concurrent Release = %v; want nil for every caller", err)
			}
		}
	}
}
