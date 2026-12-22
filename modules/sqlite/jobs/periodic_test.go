package jobs_test

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlite/jobs"
)

type report struct {
	Name string `json:"name"`
}

func TestACronScheduleRunsOncePerOccurrenceAndAcrossARestart(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	var runs atomic.Int32
	var at sync.Map
	digest := func(_ context.Context, job jobs.Job[report]) error {
		runs.Add(1)
		at.Store(job.ScheduledAt.Unix(), job.UniqueKey)
		return nil
	}
	// The old process and the new one run side by side for a while, as during a restart that
	// starts the next release before the last has stopped; then the old one stops. Advance runs
	// the timers it passes on its own goroutine, so a lease longer than the test keeps a job still
	// running when the clock moves from being taken back.
	var clients []*bitetest.Client
	for range 2 {
		c := w.clientOn(w.open(), jobs.Options{Clock: clk, Lease: time.Hour})
		c.Kind("digest", digest).Cron("CRON_TZ=UTC */5 * * * *", report{Name: "digest"})
		clients = append(clients, serve(t, c, func(o *bites.Options) { o.Clock = clk }))
	}
	// Each Worker arms its schedule on a goroutine of its own: wait for both, beside the poll, the
	// housekeeping and the heartbeat timers of each, so the first Advance cannot pass them by.
	waitFor(t, "both schedules to be armed", func() bool { return clk.Pending() >= 8 })
	for i := 1; i <= 4; i++ {
		if i == 3 {
			clients[0].Close() // the old process stops; the new one goes on
		}
		clk.Advance(5 * time.Minute)
		waitFor(t, fmt.Sprintf("occurrence %d to be enqueued", i), func() bool { return w.count() >= i })
		time.Sleep(100 * time.Millisecond)
		if n := w.count(); n != i {
			t.Fatalf("after occurrence %d there are %d jobs: an occurrence was enqueued twice", i, n)
		}
	}
	waitFor(t, "the four jobs to run", func() bool { return runs.Load() == 4 })
	for i := int64(1); i <= 4; i++ {
		sec := clk.Now().Truncate(5*time.Minute).Unix() - (4-i)*300
		if k, ok := at.Load(sec); !ok || k != "digest@"+strconv.FormatInt(sec, 10) {
			t.Fatalf("no job for the occurrence at %d (%v)", sec, k)
		}
	}
}

func TestAPeriodMissedWhileStoppedRunsOnceAtTheRestartAndTheOnesBeforeItDoNot(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	var runs atomic.Int32
	h := func(context.Context, jobs.Job[report]) error { runs.Add(1); return nil }
	c := w.client(jobs.Options{Clock: clk})
	c.Kind("hourly", h).Every(time.Hour, report{})
	work(t, c)
	work(t, c)
	clk.Advance(5 * time.Hour) // the process was stopped
	restarted := w.clientOn(w.open(), jobs.Options{Clock: clk})
	restarted.Kind("hourly", h).Every(time.Hour, report{})
	work(t, restarted)
	work(t, restarted)
	if runs.Load() != 2 {
		t.Fatalf("%d runs; want the first period and the current one, not the four in between", runs.Load())
	}
}

func TestAPeriodRecordedBeforeARestartIsNotEnqueuedAgainAfterIt(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	var runs atomic.Int32
	h := func(context.Context, jobs.Job[report]) error { runs.Add(1); return nil }
	c := w.client(jobs.Options{Clock: clk})
	c.Kind("hourly", h).Every(time.Hour, report{})
	work(t, c)
	// A new process within the same hour knows nothing of the period in its memory: the row of the
	// schedule is what keeps it from enqueueing the period again.
	restarted := w.clientOn(w.open(), jobs.Options{Clock: clk})
	restarted.Kind("hourly", h).Every(time.Hour, report{})
	clk.Advance(time.Minute)
	work(t, restarted)
	if runs.Load() != 1 || w.count() != 1 {
		t.Fatalf("%d runs and %d jobs in one period across a restart, want one", runs.Load(), w.count())
	}
}

// An interval under a second has several periods in one second, each with a unique key of its own:
// a key of whole seconds would drop every period after the first while its job still waits.
func TestEveryPeriodOfAnIntervalUnderASecondEnqueuesItsJob(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk, PollEvery: 10 * time.Millisecond})
	c.Kind("tick", func(context.Context, jobs.Job[report]) error { return nil }).Every(100*time.Millisecond, report{})
	if _, err := c.Pause(ctx, w.pool, jobs.DefaultQueue, "the jobs stay, waiting"); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		work(t, c)
		clk.Advance(100 * time.Millisecond)
	}
	if n := w.count(); n != 4 {
		t.Fatalf("four periods of 100ms enqueued %d jobs, want 4", n)
	}
}

// A period whose unique key is held by a job that has not finished enqueues none: the log says so,
// and not that a job was enqueued.
func TestAPeriodWhoseUniqueKeyIsHeldSaysNoJobWasEnqueued(t *testing.T) {

	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk})
	k := c.Kind("hourly", func(context.Context, jobs.Job[report]) error { return nil })
	k.Every(time.Hour, report{})
	held := enqueue(t, k, w.pool, report{}, jobs.EnqueueOptions{UniqueKey: "hourly@" + strconv.FormatInt(clk.Now().Truncate(time.Hour).Unix(), 10)})
	work(t, c)
	if log := w.logs.String(); !strings.Contains(log, "a periodic job was not enqueued") || !strings.Contains(log, held.ID.String()) || strings.Contains(log, "periodic job enqueued") {
		t.Fatalf("the log does not say that no job was enqueued for the period, and why:\n%s", log)
	}
}

func TestKindCronRunsInWorkAndCatchesUpMissedOccurrenceAfterRestart(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock() // 2026-01-01 00:00:00 UTC
	var mu sync.Mutex
	var ran []time.Time
	h := func(_ context.Context, j jobs.Job[report]) error {
		mu.Lock()
		ran = append(ran, j.ScheduledAt.UTC())
		mu.Unlock()
		return nil
	}
	c := w.client(jobs.Options{Clock: clk})
	c.Kind("digest", h).Cron("CRON_TZ=UTC */5 * * * *", report{Name: "a"})

	if n := work(t, c); n != 0 {
		t.Fatalf("Work at registration time ran %d jobs, want 0", n)
	}
	clk.Advance(5 * time.Minute)
	if n := work(t, c); n != 1 {
		t.Fatalf("Work at 00:05 ran %d jobs, want 1", n)
	}
	// Simulate >1m downtime (00:05 -> 00:17): restarted process must catch up 00:15 once.
	clk.Advance(12 * time.Minute)
	restarted := w.clientOn(w.open(), jobs.Options{Clock: clk})
	restarted.Kind("digest", h).Cron("CRON_TZ=UTC */5 * * * *", report{Name: "a"})
	if n := work(t, restarted); n != 1 {
		t.Fatalf("Work after >1m downtime ran %d jobs, want 1 catch-up for 00:15", n)
	}
	if n := work(t, restarted); n != 0 {
		t.Fatalf("second Work at 00:17 ran %d jobs, want 0", n)
	}
	mu.Lock()
	defer mu.Unlock()
	want0 := time.Date(2026, 1, 1, 0, 5, 0, 0, time.UTC)
	want1 := time.Date(2026, 1, 1, 0, 15, 0, 0, time.UTC)
	if len(ran) != 2 || !ran[0].Equal(want0) || !ran[1].Equal(want1) {
		t.Fatalf("ran = %v; want [%v, %v]", ran, want0, want1)
	}
}

func TestKindEveryShorterThanPollEveryRegistersRunsAndWarnsOnWorkerStart(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	var ran atomic.Int32
	c := w.client(jobs.Options{Clock: clk, PollEvery: time.Hour, Lease: 2 * time.Hour})
	c.Kind("fast", func(context.Context, jobs.Job[report]) error {
		ran.Add(1)
		return nil
	}).Every(time.Second, report{Name: "fast"})

	if n := work(t, c); n != 1 {
		t.Fatalf("first Work ran %d jobs, want 1", n)
	}
	clk.Advance(time.Second)
	if n := work(t, c); n != 1 {
		t.Fatalf("second Work after 1s ran %d jobs, want 1", n)
	}
	if ran.Load() != 2 {
		t.Fatalf("ran = %d, want 2", ran.Load())
	}

	srv := serve(t, c, func(o *bites.Options) { o.Clock = clk })
	waitFor(t, "startup warning", func() bool {
		return strings.Contains(w.logs.String(), "periodic Every schedule interval is shorter than Options.PollEvery")
	})
	srv.Close()
	log := w.logs.String()
	if !strings.Contains(log, "level=WARN") || !strings.Contains(log, "schedule=fast") || !strings.Contains(log, "interval=1s") || !strings.Contains(log, "poll=1h0m0s") {
		t.Fatalf("unexpected warning log:\n%s", log)
	}
}

func TestASecondScheduleOfAKindNeedsItsOwnNameAndKeysItsJobsOnIt(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	var mu sync.Mutex
	keys := map[string]bool{}
	c := w.client(jobs.Options{Clock: clk})
	k := c.Kind("sweep", func(_ context.Context, job jobs.Job[report]) error {
		mu.Lock()
		defer mu.Unlock()
		keys[strings.SplitN(job.UniqueKey, "@", 2)[0]] = true
		return nil
	})
	k.Every(time.Hour, report{Name: "a"})
	k.Every(time.Hour, report{Name: "b"}, jobs.ScheduleOptions{Name: "sweep-b"})
	work(t, c)
	work(t, c)
	mu.Lock()
	defer mu.Unlock()
	if len(keys) != 2 || !keys["sweep"] || !keys["sweep-b"] {
		t.Fatalf("the unique keys of the jobs name the schedules %v, want the kind's name and sweep-b", keys)
	}
}
