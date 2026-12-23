package jobs_test

// The behaviours modules/pg/jobs and modules/sqlite/jobs both promise, held by the same tests
// (issue #215). This file is byte for byte the same in both, but for the two import paths:
// TestTheTwinTestsOfPgAndSqliteJobsAreTheSame fails when one side is changed alone. What differs
// between the two, the rows only SQL can write, is in twin_adapter_test.go.

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlite/jobs"
)

// KindOptions.MaxAttempts and EnqueueOptions.MaxAttempts: "how many attempts a job of the kind has
// unless its enqueue says. Zero means DefaultMaxAttempts (20); 1 means it is never tried again."
func TestEveryNumberAKindStatesForAttemptsHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct {
		name                  string
		kind, enqueue, stated int
	}{
		{"a kind of 1 attempt", 1, 0, 1},
		{"a kind of 2 attempts", 2, 0, 2},
		{"the default of 20", 0, 0, jobs.DefaultMaxAttempts},
		{"an enqueue of 1 over a kind of 5", 5, 1, 1},
		{"an enqueue of 3 over a kind of 1", 1, 3, 3},
	} {
		t.Run(m.name, func(t *testing.T) {
			w := newWorld(t)
			clk := bitetest.NewClock()
			c := w.client(jobs.Options{Clock: clk, Log: slog.New(slog.DiscardHandler)})
			var ran atomic.Int32
			k := c.Kind("k", func(context.Context, jobs.Job[mail]) error { ran.Add(1); return errors.New("no") },
				jobs.KindOptions{MaxAttempts: m.kind, Backoff: func(int) time.Duration { return time.Second }})
			e := enqueue(t, k, w.pool, mail{}, jobs.EnqueueOptions{MaxAttempts: m.enqueue})
			for range m.stated + 1 {
				work(t, c)
				clk.Advance(2 * time.Second)
			}
			r := get(t, c, e.ID)
			if int(ran.Load()) != m.stated || r.State != jobs.StateFailed {
				t.Fatalf("a job of %d attempts ran %d times and is %s, want %d times and failed", m.stated, ran.Load(), r.State, m.stated)
			}
		})
	}
}

// KindOptions.MaxRunningPerKey: "how many jobs of the kind with one EnqueueOptions.LimitKey run at
// once ... The jobs stored in a queue before the kind moved from it keep the limit there."
func TestEveryNumberAKindStatesForRunningPerKeyHoldsInItsQueueAndTheOneItMovedFrom(t *testing.T) {
	for _, limit := range []int{1, 3} {
		for _, moved := range []bool{false, true} {
			name := "a limit of " + string(rune('0'+limit)) + " in the queue enqueued on"
			if moved {
				name = "a limit of " + string(rune('0'+limit)) + " for jobs left in the queue the kind moved from"
			}
			t.Run(name, func(t *testing.T) {
				w := newWorld(t)
				qs := map[string]int{jobs.DefaultQueue: 8, "uploads": 8}
				total := limit + 3
				var running, most, done atomic.Int32
				release := make(chan struct{})
				handle := func(context.Context, jobs.Job[mail]) error {
					n := running.Add(1)
					for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
					}
					<-release
					running.Add(-1)
					done.Add(1)
					return nil
				}
				options := jobs.Options{Queues: qs, PollEvery: 10 * time.Millisecond, Log: slog.New(slog.DiscardHandler)}
				c := w.client(options)
				o := jobs.KindOptions{MaxRunningPerKey: limit}
				if moved {
					// The jobs are stored by a process whose kind is still on the default queue.
					before := w.client(jobs.Options{Queues: qs}).Kind("upload", handle, o)
					for range total {
						enqueue(t, before, w.pool, mail{}, jobs.EnqueueOptions{LimitKey: "alice"})
					}
					o.Queue = c.Named("uploads")
				}
				k := c.Kind("upload", handle, o)
				if !moved {
					for range total {
						enqueue(t, k, w.pool, mail{}, jobs.EnqueueOptions{LimitKey: "alice"})
					}
				}
				serve(t, c)
				waitFor(t, "the limit to be reached", func() bool { return int(running.Load()) >= limit })
				time.Sleep(100 * time.Millisecond)
				close(release)
				waitFor(t, "every job to run", func() bool { return int(done.Load()) == total })
				if int(most.Load()) != limit {
					t.Fatalf("%d jobs of one key ran at once, want %d", most.Load(), limit)
				}
			})
		}
	}
}

// Options.Lease: "a job whose process stopped extending it ... is taken back once it has run out".
// The job still running is told through its context.
func TestTwinAJobWhoseLeaseWasTakenBackIsToldThroughItsContext(t *testing.T) {
	w := newWorld(t)
	clk, later := bitetest.NewClock(), bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk, Lease: 6 * time.Second, Log: slog.New(slog.DiscardHandler)})
	started := make(chan struct{})
	told := make(chan error, 1)
	k := c.Kind("long", func(ctx context.Context, _ jobs.Job[mail]) error {
		close(started)
		<-ctx.Done()
		told <- context.Cause(ctx)
		return nil
	})
	enqueue(t, k, w.pool, mail{})
	run(t, c)
	<-started
	// Another process, whose clock is an hour on, finds the lease run out and takes the job back.
	other := w.client(jobs.Options{Clock: later, Log: slog.New(slog.DiscardHandler)})
	later.Advance(time.Hour)
	if n, err := other.Rescue(ctx); err != nil || n != 1 {
		t.Fatalf("Rescue took back %d jobs (%v), want 1", n, err)
	}
	for deadline := time.After(10 * time.Second); ; {
		clk.Advance(2 * time.Second) // a third of the lease: a heartbeat
		select {
		case cause := <-told:
			if !errors.Is(cause, jobs.ErrLost) {
				t.Fatalf("the job's ctx ended with %v, want ErrLost", cause)
			}
			return
		case <-deadline:
			t.Fatal("the job whose lease was taken back was not told through its ctx")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Cancel, Retry and Resume through the pool wake the Worker of this process: it does not wait for
// its next poll, an hour away here.
func TestTwinCancelRetryAndResumeWakeAWorkerThatWaitsForItsNextPoll(t *testing.T) {
	w := newWorld(t)
	c := w.client(waking(w, jobs.Options{PollEvery: time.Hour, Log: slog.New(slog.DiscardHandler)}))
	ran := make(chan string, 4)
	told := make(chan error, 1)
	k := c.Kind("k", func(jctx context.Context, job jobs.Job[mail]) error {
		ran <- job.Args.To
		if job.Args.To == "cancelled" {
			<-jctx.Done()
			told <- context.Cause(jctx)
			return nil
		}
		return jobs.Fail(errors.New("no"))
	})
	want := func(what, name string) {
		t.Helper()
		select {
		case got := <-ran:
			if got != name {
				t.Fatalf("%s ran %q, want %q", what, got, name)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("five seconds after %s the Worker has not claimed: nothing woke it", what)
		}
	}
	first := enqueue(t, k, w.pool, mail{To: "retried"})
	serve(t, c)
	// idle returns once the Worker has looked for jobs, found none and waits.
	idle := func() { time.Sleep(300 * time.Millisecond) }
	want("the start", "retried")
	waitFor(t, "the first attempt to be recorded", func() bool { return get(t, c, first.ID).State == jobs.StateFailed })
	idle()
	if err := c.Retry(ctx, w.pool, first.ID); err != nil {
		t.Fatal(err)
	}
	want("Retry", "retried")
	if _, err := c.Pause(ctx, w.pool, jobs.DefaultQueue, "a test"); err != nil {
		t.Fatal(err)
	}
	enqueue(t, k, w.pool, mail{To: "paused"})
	idle()
	select {
	case got := <-ran:
		t.Fatalf("%q ran while its queue was paused", got)
	default:
	}
	if err := c.Resume(ctx, w.pool, jobs.DefaultQueue); err != nil {
		t.Fatal(err)
	}
	want("Resume", "paused")
	idle()
	running := enqueue(t, k, w.pool, mail{To: "cancelled"})
	want("an Enqueue through the pool", "cancelled")
	if err := c.Cancel(ctx, w.pool, running.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case cause := <-told:
		if !errors.Is(cause, jobs.ErrLost) {
			t.Fatalf("the cancelled job's ctx ended with %v, want ErrLost", cause)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("five seconds after Cancel through the pool the running job has not been told")
	}
}

// Rescue and Prune take every batch: more rows than one statement takes are all taken.
func TestTwinRescueAndPruneTakeEveryBatch(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{Log: slog.New(slog.DiscardHandler)})
	c.Kind("k", func(context.Context, jobs.Job[mail]) error { return nil })
	for _, n := range []int{1000, 1001, 2500} {
		insertStuck(t, w, n)
		if got, err := c.Rescue(ctx); err != nil || got != n {
			t.Fatalf("Rescue took back %d of %d jobs whose lease had run out (%v)", got, n, err)
		}
		insertDone(t, w, n)
		if got, err := c.Prune(ctx); err != nil || got != n {
			t.Fatalf("Prune deleted %d of %d jobs past their retention (%v)", got, n, err)
		}
	}
}

// Options.StopWait: what a job does that ignores its context is said.
func TestTwinAJobThatIgnoresItsContextAtShutdownIsLoggedWithItsID(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{StopWait: 50 * time.Millisecond})
	started, finish := make(chan uuid.UUID, 1), make(chan struct{})
	defer close(finish)
	k := c.Kind("stuck", func(_ context.Context, job jobs.Job[mail]) error { started <- job.ID; <-finish; return nil })
	e := enqueue(t, k, w.pool, mail{})
	stop := run(t, c)
	<-started
	stop()
	for line := range strings.Lines(w.logs.String()) {
		if strings.Contains(line, "a job did not return after its ctx was cancelled at shutdown") {
			if !strings.Contains(line, "level=WARN") || !strings.Contains(line, e.ID.String()) {
				t.Fatalf("want a line at Warn with the id %s, got %q", e.ID, line)
			}
			return
		}
	}
	t.Fatalf("no line says the job %s did not return: %s", e.ID, w.logs.String())
}

// The numbers of Options, EnqueueOptions and ListOptions that New, Enqueue and List refuse past:
// PollEvery is "at least 10ms", Lease "at least one second", StopWait never negative, Priority
// "between -100 and 100", and List takes at most 1000.
func TestEveryNumberAJobsOptionStatesAMostOrALeastForHoldsAtItAndOnePastIt(t *testing.T) {
	w := newWorld(t)
	for _, m := range []struct {
		name    string
		o       jobs.Options
		refused bool
	}{
		{"PollEvery of 10ms", jobs.Options{PollEvery: 10 * time.Millisecond}, false},
		{"PollEvery under 10ms", jobs.Options{PollEvery: 10*time.Millisecond - 1}, true},
		{"Lease of a second", jobs.Options{Lease: time.Second}, false},
		{"Lease under a second", jobs.Options{Lease: time.Second - 1}, true},
		{"StopWait of -1", jobs.Options{StopWait: -1}, true},
	} {
		t.Run(m.name, func(t *testing.T) {
			defer func() {
				if r := recover(); (r != nil) != m.refused {
					t.Fatalf("refused %v, want %v (%v)", r != nil, m.refused, r)
				}
			}()
			w.client(m.o)
		})
	}
	c := w.client(jobs.Options{Log: slog.New(slog.DiscardHandler)})
	k := c.Kind("k", func(context.Context, jobs.Job[mail]) error { return nil })
	for _, m := range []struct {
		priority int
		refused  bool
	}{{-101, true}, {-100, false}, {100, false}, {101, true}} {
		if _, err := k.Enqueue(ctx, w.pool, mail{}, jobs.EnqueueOptions{Priority: m.priority}); (err != nil) != m.refused {
			t.Errorf("Priority %d: Enqueue returned %v, want refused %v", m.priority, err, m.refused)
		}
	}
	for _, m := range []struct {
		limit   int
		refused bool
	}{{-1, true}, {1, false}, {1000, false}, {1001, true}} {
		got, err := c.List(ctx, jobs.ListOptions{Limit: m.limit})
		if (err != nil) != m.refused || (m.limit == 1 && len(got) != 1) {
			t.Errorf("Limit %d: List returned %d and %v, want refused %v", m.limit, len(got), err, m.refused)
		}
	}
}

// The times of Options, KindOptions and EnqueueOptions state no most: the longest duration keeps,
// leases, runs and delays a job as any other does.
func TestEveryTimeAJobsOptionStatesHoldsAtItsLongest(t *testing.T) {
	const longest = time.Duration(1<<63 - 1)
	for _, m := range []struct {
		name string
		o    jobs.Options
		kind jobs.KindOptions
	}{
		{"KeepCompleted and KeepFailed", jobs.Options{KeepCompleted: longest, KeepFailed: longest}, jobs.KindOptions{}},
		{"Lease", jobs.Options{Lease: longest}, jobs.KindOptions{}},
		{"PollEvery", jobs.Options{PollEvery: longest}, jobs.KindOptions{}},
		{"Timeout", jobs.Options{}, jobs.KindOptions{Timeout: longest}},
		{"MaxAttempts", jobs.Options{}, jobs.KindOptions{MaxAttempts: 1<<31 - 1}},
	} {
		t.Run(m.name, func(t *testing.T) {
			w := newWorld(t)
			m.o.Log = slog.New(slog.DiscardHandler)
			c := w.client(m.o)
			k := c.Kind("k", func(ctx context.Context, _ jobs.Job[mail]) error { return ctx.Err() }, m.kind)
			e := enqueue(t, k, w.pool, mail{})
			if n := work(t, c); n != 1 {
				t.Fatalf("Work ran %d jobs, want 1", n)
			}
			if _, err := c.Prune(ctx); err != nil {
				t.Fatalf("Prune returned %v", err)
			}
			if r := get(t, c, e.ID); r.State != jobs.StateCompleted {
				t.Fatalf("the job is %s, want completed and kept", r.State)
			}
		})
	}
	t.Run("Delay", func(t *testing.T) {
		w := newWorld(t)
		c := w.client(jobs.Options{Log: slog.New(slog.DiscardHandler)})
		k := c.Kind("k", func(context.Context, jobs.Job[mail]) error { return nil })
		e, err := k.Enqueue(ctx, w.pool, mail{}, jobs.EnqueueOptions{Delay: longest})
		if err != nil {
			return // refusing it says so
		}
		if n := work(t, c); n != 0 {
			t.Fatalf("a job delayed by the longest duration was due at once")
		}
		if r := get(t, c, e.ID); r.State != jobs.StateAvailable || !r.RunAt.After(time.Now().AddDate(100, 0, 0)) {
			t.Fatalf("the job is %s, due %v", r.State, r.RunAt)
		}
	})
}

// Queue.Run: "logs once, at Info, that this process runs none of its jobs when app.Manage was given
// the Queue and not its Worker." A process that only enqueues is a correct one, so nothing is
// refused, and the line is not a warning.
func TestAQueueManagedWithoutItsWorkerSaysOnceThatThisProcessRunsNoJob(t *testing.T) {
	const line = "enqueueing only"
	for _, m := range []struct {
		name   string
		kinds  bool
		manage func(c *jobs.Queue) []bites.Component
		want   int
	}{
		{"the Queue alone", true, func(c *jobs.Queue) []bites.Component { return []bites.Component{c} }, 1},
		{"the Queue and then its Worker", true, func(c *jobs.Queue) []bites.Component { return []bites.Component{c, c.Worker()} }, 0},
		{"the Worker and then its Queue", true, func(c *jobs.Queue) []bites.Component { return []bites.Component{c.Worker(), c} }, 0},
		{"a Queue with no kind", false, func(c *jobs.Queue) []bites.Component { return []bites.Component{c} }, 0},
	} {
		t.Run(m.name, func(t *testing.T) {
			w := newWorld(t)
			c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond})
			ran := make(chan struct{}, 1)
			if m.kinds {
				k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { ran <- struct{}{}; return nil })
				c.Kind("report", func(context.Context, jobs.Job[mail]) error { return nil }).Every(time.Hour, mail{})
				enqueue(t, k, w.pool, mail{})
			}
			app := bites.New(bites.Options{})
			app.Manage(append([]bites.Component{w.pool}, m.manage(c)...)...)
			srv := bitetest.New(t, app)
			if m.kinds && m.want == 0 {
				select {
				case <-ran:
				case <-time.After(10 * time.Second):
					t.Fatal("the Worker did not run the job")
				}
			}
			if m.want > 0 {
				waitFor(t, "the line", func() bool { return strings.Contains(w.logs.String(), line) })
			}
			time.Sleep(50 * time.Millisecond) // a Run that ended would have stopped the app by now
			srv.Get("/readyz").Expect(200)
			logs := w.logs.String()
			if n := strings.Count(logs, line); n != m.want {
				t.Fatalf("%d lines say it, want %d:\n%s", n, m.want, logs)
			}
			if m.want == 0 {
				return
			}
			for _, s := range []string{"level=INFO", "app.Manage(queue.Worker())", "kinds=report,send", "schedules=1"} {
				if !strings.Contains(logs, s) {
					t.Errorf("the line does not say %q:\n%s", s, logs)
				}
			}
			if len(ran) > 0 {
				t.Error("a job ran in a process with no Worker")
			}
		})
	}
}
