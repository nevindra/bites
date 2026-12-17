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
	"github.com/nevindra/bites/modules/pg/jobs"
)

type report struct {
	Name string `json:"name"`
}

func TestAPeriodicJobIsEnqueuedOncePerPeriodBetweenTwoInstances(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clk := bitetest.NewClock()
	var mu sync.Mutex
	var periods []time.Time
	var keys []string
	h := func(_ context.Context, job jobs.Job[report]) error {
		mu.Lock()
		defer mu.Unlock()
		periods = append(periods, job.ScheduledAt)
		keys = append(keys, job.UniqueKey)
		if job.Args.Name != "sessions" {
			t.Errorf("args %+v", job.Args)
		}
		return nil
	}
	a, b := w.client(jobs.Options{Clock: clk}), w.client(jobs.Options{Clock: clk})
	for _, c := range []*jobs.Queue{a, b} {
		c.Kind("sweep", h).Every(time.Minute, report{Name: "sessions"})
	}
	start := clk.Now()
	for round := range 20 {
		var wg sync.WaitGroup
		for _, c := range []*jobs.Queue{a, b} {
			wg.Go(func() { work(t, c) })
		}
		wg.Wait()
		mu.Lock()
		if len(periods) != round+1 {
			mu.Unlock()
			t.Fatalf("round %d: %d jobs ran in all, want one a period", round, len(periods))
		}
		mu.Unlock()
		clk.Advance(20 * time.Second) // three looks a period
		for _, c := range []*jobs.Queue{a, b} {
			work(t, c)
		}
		clk.Advance(40 * time.Second)
	}
	for i, p := range periods {
		want := start.Add(time.Duration(i) * time.Minute)
		if !p.Equal(want) || keys[i] != "sweep@"+strconv.FormatInt(want.Unix(), 10) {
			t.Fatalf("job %d has period %v and key %q, want %v", i, p, keys[i], want)
		}
	}
}

func TestAPeriodMissedByEveryInstanceRunsOnceWhenTheFirstComesBackAndTheOnesBeforeItDoNot(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clk := bitetest.NewClock()
	var runs atomic.Int32
	c := w.client(jobs.Options{Clock: clk})
	c.Kind("hourly", func(context.Context, jobs.Job[report]) error { runs.Add(1); return nil }).Every(time.Hour, report{})
	work(t, c)
	clk.Advance(5 * time.Hour) // every instance was down
	restarted := w.client(jobs.Options{Clock: clk})
	restarted.Kind("hourly", func(context.Context, jobs.Job[report]) error { runs.Add(1); return nil }).Every(time.Hour, report{})
	work(t, restarted)
	work(t, restarted)
	if runs.Load() != 2 {
		t.Fatalf("%d runs; want the first period and the current one, not the four in between", runs.Load())
	}
}

func TestACronScheduleIsEnqueuedOncePerOccurrenceBetweenTwoInstances(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clk := bitetest.NewClock()
	var runs atomic.Int32
	var at sync.Map
	for range 2 {
		// Advance runs the timers it passes on its own goroutine, so a job still running when the
		// test moves the clock five minutes would see its lease run out at once and run again. A
		// lease longer than the test keeps this test about the schedule.
		c := w.client(jobs.Options{Clock: clk, PollEvery: time.Second, Lease: time.Hour})
		c.Kind("digest", func(_ context.Context, job jobs.Job[report]) error {
			runs.Add(1)
			at.Store(job.ScheduledAt.Unix(), job.UniqueKey)
			return nil
		}).Cron("CRON_TZ=UTC */5 * * * *", report{Name: "digest"})
		serve(t, c, func(o *bites.Options) { o.Clock = clk })
	}
	count := func() int {
		var n int
		w.pool.QueryRow(ctx, `SELECT count(*) FROM "`+w.table+`"`).Scan(&n)
		return n
	}
	for i := 1; i <= 3; i++ {
		clk.Advance(5 * time.Minute)
		waitFor(t, fmt.Sprintf("occurrence %d to be enqueued", i), func() bool { return count() >= i })
		time.Sleep(100 * time.Millisecond)
		if n := count(); n != i {
			t.Fatalf("after occurrence %d there are %d jobs: two instances enqueued one occurrence", i, n)
		}
	}
	clk.Advance(time.Second) // the poll of the fake clock claims what is due
	waitFor(t, "the three jobs to run", func() bool { return runs.Load() == 3 })
	for i := int64(1); i <= 3; i++ {
		sec := clk.Now().Truncate(5*time.Minute).Unix() - (3-i)*300
		if k, ok := at.Load(sec); !ok || k != "digest@"+strconv.FormatInt(sec, 10) {
			t.Fatalf("no job for the occurrence at %d (%v)", sec, k)
		}
	}
}

func TestASecondScheduleOfAKindNeedsItsOwnNameAndKeysItsJobsOnIt(t *testing.T) {
	t.Parallel()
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

// An interval under a second has several periods in one second, each with a unique key of its own:
// a key of whole seconds would drop every period after the first while its job still waits.
func TestEveryPeriodOfAnIntervalUnderASecondEnqueuesItsJob(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk, PollEvery: 10 * time.Millisecond})
	c.Kind("tick", func(context.Context, jobs.Job[report]) error { return nil }).Every(100*time.Millisecond, report{})
	if _, err := c.Pause(context.Background(), w.pool, jobs.DefaultQueue, "the jobs stay, waiting"); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		work(t, c)
		clk.Advance(100 * time.Millisecond)
	}
	if n := len(must(c.List(context.Background(), jobs.ListOptions{}))); n != 4 {
		t.Fatalf("four periods of 100ms enqueued %d jobs, want 4", n)
	}
}

// A period whose unique key is held by a job that has not finished enqueues none: the log says so,
// and not that a job was enqueued.
func TestAPeriodWhoseUniqueKeyIsHeldSaysNoJobWasEnqueued(t *testing.T) {
	t.Parallel()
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

func TestKindCronRunsInWorkAndCatchesUpMissedOccurrenceAfterDeploy(t *testing.T) {
	t.Parallel()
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

	// At 00:00 (registration instant), no occurrence is due yet.
	if n := work(t, c); n != 0 {
		t.Fatalf("Work at registration time ran %d jobs, want 0", n)
	}
	// Advance to 00:05 and call Work (no Worker running): Kind.Cron must run in Work.
	clk.Advance(5 * time.Minute)
	if n := work(t, c); n != 1 {
		t.Fatalf("Work at 00:05 ran %d jobs, want 1", n)
	}
	// Simulate a 12-minute deploy downtime (missing 00:10 and 00:15; restarting at 00:17, >1m past 00:15).
	clk.Advance(12 * time.Minute)
	restarted := w.client(jobs.Options{Clock: clk})
	restarted.Kind("digest", h).Cron("CRON_TZ=UTC */5 * * * *", report{Name: "a"})
	if n := work(t, restarted); n != 1 {
		t.Fatalf("Work after >1m deploy downtime ran %d jobs, want 1 catch-up for 00:15", n)
	}
	// A second Work at 00:17 must not enqueue 00:15 again.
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

func TestKindEveryUsesDatabaseClockWhenNoClockIsGiven(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	// aheadDB (from service_test.go) shifts statement_timestamp() +1 hour ahead of local time.Now().
	c := w.clientOn(aheadDB{w.pool}, jobs.Options{})
	var gotScheduled time.Time
	c.Kind("hourly", func(_ context.Context, j jobs.Job[report]) error {
		gotScheduled = j.ScheduledAt
		return nil
	}).Every(time.Hour, report{})
	localPeriod := time.Now().UTC().Truncate(time.Hour)
	work(t, c)
	if d := gotScheduled.Sub(localPeriod); d < 50*time.Minute || d > 70*time.Minute {
		t.Fatalf("Kind.Every ScheduledAt = %v (local hour = %v, diff = %v); want +1h from Postgres statement_timestamp()", gotScheduled, localPeriod, d)
	}
}

func TestKindEveryShorterThanPollEveryRegistersRunsAndWarnsOnWorkerStart(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clk := bitetest.NewClock()
	var ran atomic.Int32
	c := w.client(jobs.Options{Clock: clk, PollEvery: time.Hour, Lease: 2 * time.Hour})
	c.Kind("fast", func(context.Context, jobs.Job[report]) error {
		ran.Add(1)
		return nil
	}).Every(time.Second, report{Name: "fast"})

	// Runs cleanly via Work across advancing 1s periods despite PollEvery=1h.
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

	// Starting the Worker warns once that interval < PollEvery.
	serve(t, c, func(o *bites.Options) { o.Clock = clk })
	waitFor(t, "startup warning", func() bool {
		return strings.Contains(w.logs.String(), "periodic Every schedule interval is shorter than Options.PollEvery")
	})
	log := w.logs.String()
	if !strings.Contains(log, "level=WARN") || !strings.Contains(log, "schedule=fast") || !strings.Contains(log, "interval=1s") || !strings.Contains(log, "poll=1h0m0s") {
		t.Fatalf("unexpected warning log:\n%s", log)
	}
}
