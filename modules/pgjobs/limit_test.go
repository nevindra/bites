package pgjobs_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/pgjobs"
)

type upload struct {
	User string
}

// ADR 0095, "Jobs of one key run at most so many at once": two instances with four workers each
// never run two jobs of one key at once, run the jobs of two keys side by side, and run them all.
func TestJobsOfOneKeyRunAtMostTheKindsLimitAtOnceAcrossInstances(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var mu sync.Mutex
	running, most := map[string]int{}, map[string]int{}
	together, done := 0, 0
	handle := func(ctx context.Context, job pgjobs.Job[upload]) error {
		mu.Lock()
		running[job.ConcurrencyKey]++
		most[job.ConcurrencyKey] = max(most[job.ConcurrencyKey], running[job.ConcurrencyKey])
		together = max(together, running["alice"]+running["bob"])
		mu.Unlock()
		time.Sleep(15 * time.Millisecond)
		mu.Lock()
		running[job.ConcurrencyKey]--
		done++
		mu.Unlock()
		return nil
	}
	var k *pgjobs.Kind[upload]
	for i := range 2 {
		c := w.client(pgjobs.Options{Queues: map[string]int{pgjobs.DefaultQueue: 4}, PollEvery: 10 * time.Millisecond})
		kk := pgjobs.Register(c, "upload", handle, pgjobs.KindOptions{MaxRunningPerKey: 1})
		if i == 0 {
			k = kk
		}
		serve(t, c)
	}
	for i := range 16 {
		user := []string{"alice", "bob"}[i%2]
		enqueue(t, k, w.pool, upload{User: user}, pgjobs.EnqueueOptions{ConcurrencyKey: user})
	}
	waitFor(t, "every job to run", func() bool { mu.Lock(); defer mu.Unlock(); return done == 16 })
	if most["alice"] != 1 || most["bob"] != 1 {
		t.Fatalf("at most %v jobs of one key ran at once, want 1 each", most)
	}
	if together < 2 {
		t.Fatalf("the jobs of two keys never ran side by side (%d at most); a limit per key must not hold the others back", together)
	}
}

// ADR 0095: a claim of a batch takes no more of a key than its free places.
func TestABatchClaimTakesNoMoreOfAKeyThanItsFreePlaces(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{Queues: map[string]int{pgjobs.DefaultQueue: 10}, PollEvery: 10 * time.Millisecond})
	release := make(chan struct{})
	started := make(chan string, 10)
	k := pgjobs.Register(c, "upload", func(ctx context.Context, job pgjobs.Job[upload]) error {
		started <- job.ConcurrencyKey
		<-release
		return nil
	}, pgjobs.KindOptions{MaxRunningPerKey: 2})
	for range 5 {
		enqueue(t, k, w.pool, upload{}, pgjobs.EnqueueOptions{ConcurrencyKey: "alice"})
	}
	enqueue(t, k, w.pool, upload{}, pgjobs.EnqueueOptions{})
	serve(t, c)
	defer close(release)
	got := map[string]int{}
	for range 3 {
		select {
		case key := <-started:
			got[key]++
		case <-time.After(10 * time.Second):
			t.Fatalf("only %v started", got)
		}
	}
	select {
	case key := <-started:
		t.Fatalf("a fourth job (key %q) started beside %v; the limit of two for alice must hold", key, got)
	case <-time.After(200 * time.Millisecond):
	}
	if got["alice"] != 2 || got[""] != 1 {
		t.Fatalf("the jobs that started are %v, want two of alice and the one without a key", got)
	}
}

// ADR 0095: a key on a kind with no limit, a key on another queue, and a negative limit are refused,
// each naming what to change.
func TestAConcurrencyKeyIsRefusedWhereNoLimitCountsIt(t *testing.T) {
	w := newWorld(t)
	c := w.client(pgjobs.Options{Queues: map[string]int{pgjobs.DefaultQueue: 1, "other": 1}})
	free := pgjobs.Register(c, "free", func(context.Context, pgjobs.Job[upload]) error { return nil })
	limited := pgjobs.Register(c, "limited", func(context.Context, pgjobs.Job[upload]) error { return nil }, pgjobs.KindOptions{MaxRunningPerKey: 1})
	for _, tc := range []struct {
		k    *pgjobs.Kind[upload]
		o    pgjobs.EnqueueOptions
		want string
	}{
		{free, pgjobs.EnqueueOptions{ConcurrencyKey: "a"}, "the kind has no MaxRunningPerKey"},
		{limited, pgjobs.EnqueueOptions{ConcurrencyKey: "a", Queue: "other"}, "goes on its kind's queue"},
		{limited, pgjobs.EnqueueOptions{ConcurrencyKey: strings.Repeat("x", 513)}, "the concurrency key is 513 bytes"},
	} {
		if _, err := tc.k.Enqueue(ctx, w.pool, upload{}, tc.o); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Enqueue(%+v) = %v, want %q", tc.o, err, tc.want)
		}
	}
	defer func() {
		if v := fmt.Sprint(recover()); !strings.Contains(v, "MaxRunningPerKey is -1") {
			t.Fatalf("a negative MaxRunningPerKey panicked with %q", v)
		}
	}()
	pgjobs.Register(c, "bad", func(context.Context, pgjobs.Job[upload]) error { return nil }, pgjobs.KindOptions{MaxRunningPerKey: -1})
}
