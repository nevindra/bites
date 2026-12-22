package jobs_test

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/jobs"
	"github.com/nevindra/bites/observe"
)

// TestTheChildOfTheCrashTestClaimsAJobAndHangsUntilItIsKilled is the process
// TestAJobWhoseProcessDiedMidRunIsTakenBackOnceItsLeaseHasRunOut starts and kills; run alone it is
// skipped.
func TestTheChildOfTheCrashTestClaimsAJobAndHangsUntilItIsKilled(t *testing.T) {
	path := os.Getenv("SQLITEJOBS_CRASH_DB")
	if path == "" {
		t.Skip("run as the child of TestAJobWhoseProcessDiedMidRunIsTakenBackOnceItsLeaseHasRunOut")
	}
	pool := sqlite.Open(path, sqlite.Options{})
	t.Cleanup(func() { pool.Close() })
	c := jobs.NewWith(pool, jobs.Options{Lease: time.Second, PollEvery: 20 * time.Millisecond})
	c.Kind("slow", func(_ context.Context, job jobs.Job[mail]) error {
		fmt.Printf("CLAIMED %s\n", job.ID)
		select {}
	})
	serve(t, c)
	select {}
}

func TestAJobWhoseProcessDiedMidRunIsTakenBackOnceItsLeaseHasRunOut(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{Lease: time.Second})
	var runs atomic.Int32
	k := c.Kind("slow", func(_ context.Context, job jobs.Job[mail]) error {
		runs.Add(1)
		if job.Attempt != 2 {
			t.Errorf("the rerun is attempt %d, want 2: the crashed attempt counts", job.Attempt)
		}
		return nil
	})
	e := enqueue(t, k, w.pool, mail{To: "a@b"})

	cmd := exec.Command(os.Args[0], "-test.run=^TestTheChildOfTheCrashTestClaimsAJobAndHangsUntilItIsKilled$", "-test.v")
	cmd.Env = append(os.Environ(), "SQLITEJOBS_CRASH_DB="+w.path)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	claimed := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if id, ok := strings.CutPrefix(sc.Text(), "CLAIMED "); ok {
				claimed <- id
			}
		}
	}()
	select {
	case id := <-claimed:
		if id != e.ID.String() {
			t.Fatalf("the child claimed %s, want %s", id, e.ID)
		}
	case <-time.After(15 * time.Second):
		cmd.Process.Kill()
		t.Fatal("the child never claimed the job")
	}
	if err := cmd.Process.Kill(); err != nil { // SIGKILL: no stop, no release, no heartbeat
		t.Fatal(err)
	}
	cmd.Wait()
	killed := time.Now()

	r := get(t, c, e.ID)
	if r.State != jobs.StateRunning || r.Attempt != 1 {
		t.Fatalf("the dead process's job is %s, attempt %d", r.State, r.Attempt)
	}
	if n := work(t, c); n != 0 || runs.Load() != 0 {
		t.Fatal("the job ran again while its lease still held")
	}
	waitFor(t, "the job to run again after its lease", func() bool { return work(t, c) == 1 })
	if time.Since(killed) > 5*time.Second {
		t.Fatalf("the rerun came %v after the kill, with a lease of one second", time.Since(killed))
	}
	r = get(t, c, e.ID)
	if r.State != jobs.StateCompleted || r.Attempt != 2 || runs.Load() != 1 || !strings.Contains(r.LastError, "the lease ran out during attempt 1") {
		t.Fatalf("after the rerun the job is %s, attempt %d, %d runs, last error %q", r.State, r.Attempt, runs.Load(), r.LastError)
	}
	if !strings.Contains(w.logs.String(), "sqlite/jobs: a job's lease ran out") {
		t.Fatalf("the rescue was not logged:\n%s", w.logs)
	}
}

func TestTheHeartbeatKeepsAJobLongerThanItsLeaseFromASecondRun(t *testing.T) {
	w := newWorld(t)
	o := jobs.Options{Lease: time.Second, PollEvery: 20 * time.Millisecond}
	a, b := w.client(o), w.clientOn(w.open(), o)
	var runs atomic.Int32
	started := make(chan struct{}, 2)
	h := func(ctx context.Context, job jobs.Job[mail]) error {
		runs.Add(1)
		started <- struct{}{}
		select {
		case <-time.After(3500 * time.Millisecond): // three and a half leases
			return nil
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	ka := a.Kind("long", h)
	b.Kind("long", h)
	e := enqueue(t, ka, w.pool, mail{})
	serve(t, a)
	<-started
	serve(t, b) // b polls and rescues every 20ms for the whole run
	first := get(t, a, e.ID).LeaseUntil
	time.Sleep(2 * time.Second)
	if later := get(t, a, e.ID).LeaseUntil; !later.After(first.Add(500 * time.Millisecond)) {
		t.Fatalf("the lease was not extended: %v then %v", first, later)
	}
	waitFor(t, "the long job to complete", func() bool { return get(t, a, e.ID).State == jobs.StateCompleted })
	if r := get(t, a, e.ID); runs.Load() != 1 || r.Attempt != 1 {
		t.Fatalf("the job ran %d times, attempt %d", runs.Load(), r.Attempt)
	}
}

func TestTheWorkerStopsCleanlyOnCloseAndPutsBackTheJobStillRunning(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond, Lease: time.Minute, StopWait: 300 * time.Millisecond})
	started := make(chan struct{}, 1)
	var cause atomic.Value
	k := c.Kind("hang", func(ctx context.Context, job jobs.Job[mail]) error {
		started <- struct{}{}
		<-ctx.Done()
		cause.Store(context.Cause(ctx))
		return ctx.Err()
	})
	e := enqueue(t, k, w.pool, mail{})
	client := serve(t, c)
	<-started
	began := time.Now()
	client.Shutdown()
	if took := time.Since(began); took < 250*time.Millisecond || took > 5*time.Second {
		t.Fatalf("Shutdown took %v; want the Worker to wait StopWait (300ms) for the job, cancel it and return within a second more", took)
	}
	if got, _ := cause.Load().(error); !errors.Is(got, jobs.ErrStopping) {
		t.Fatalf("the job's ctx was cancelled with %v, want ErrStopping", got)
	}
	r := get(t, c, e.ID)
	if r.State != jobs.StateAvailable || r.Attempt != 0 || !r.LeaseUntil.IsZero() || r.RunAt.After(time.Now()) {
		t.Fatalf("the job left at shutdown is %s, attempt %d, lease %v, due %v: it must be due now with the attempt not counted", r.State, r.Attempt, r.LeaseUntil, r.RunAt)
	}
	if !strings.Contains(w.logs.String(), "sqlite/jobs: the job was put back at shutdown") {
		t.Fatalf("the release was not logged:\n%s", w.logs)
	}
	// The next start runs it at once, without waiting for the minute's lease.
	restarted := w.client(jobs.Options{})
	var attempt int
	restarted.Kind("hang", func(_ context.Context, job jobs.Job[mail]) error { attempt = job.Attempt; return nil })
	if n := work(t, restarted); n != 1 || attempt != 1 {
		t.Fatalf("the next start ran %d jobs, attempt %d", n, attempt)
	}
}

func TestTheWorkerWaitsForARunningJobToFinishWhenItStops(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond})
	started := make(chan struct{})
	k := c.Kind("short", func(context.Context, jobs.Job[mail]) error {
		close(started)
		time.Sleep(300 * time.Millisecond)
		return nil
	})
	e := enqueue(t, k, w.pool, mail{})
	client := serve(t, c)
	<-started
	client.Shutdown()
	if r := get(t, c, e.ID); r.State != jobs.StateCompleted {
		t.Fatalf("after Shutdown the job is %s, want completed: the Worker waits for it", r.State)
	}
}

func TestASecondWorkerIsRefusedWhileOneRunsAndRegistrationClosesWhenItStarts(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	c.Kind("x", func(context.Context, jobs.Job[mail]) error { return nil })
	serve(t, c)
	waitFor(t, "the Worker to start", func() bool { return strings.Contains(w.logs.String(), "sqlite/jobs: working") })
	if err := c.Worker().Run(ctx); err == nil || !strings.Contains(err.Error(), "the Worker is already running") {
		t.Fatalf("a second Run: %v", err)
	}
	mustPanic(t, "late kind", "the Queue's Worker has started", func() {
		c.Kind("y", func(context.Context, jobs.Job[mail]) error { return nil })
	})
}

func TestAnAttemptPastItsTimeoutIsCancelledAndCountedAsAFailedAttempt(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("slow", func(ctx context.Context, job jobs.Job[mail]) error {
		<-ctx.Done()
		return ctx.Err()
	}, jobs.KindOptions{Timeout: 50 * time.Millisecond})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateAvailable || r.Attempt != 1 || !strings.Contains(r.LastError, "the attempt ran past its timeout of 50ms") {
		t.Fatalf("the job is %s, attempt %d, %q", r.State, r.Attempt, r.LastError)
	}
}

func TestAPanicInAHandlerIsAFailedAttemptLoggedWithItsStack(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("boom", func(context.Context, jobs.Job[mail]) error { panic("the handler broke") })
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateAvailable || r.LastError != "panic: the handler broke" {
		t.Fatalf("the job is %s, %q", r.State, r.LastError)
	}
	if !strings.Contains(w.logs.String(), "sqlite/jobs: panic in a job's handler") || !strings.Contains(w.logs.String(), "stack=") {
		t.Fatalf("the panic was not logged with its stack:\n%s", w.logs)
	}
}

// recorder is an Observer that writes what it saw.
type recorder struct {
	name string
	seen *[]string
}

type traceKey struct{}

func (r recorder) Start(ctx context.Context, job jobs.Record) context.Context {
	*r.seen = append(*r.seen, r.name+" start "+string(job.State))
	return context.WithValue(ctx, traceKey{}, r.name)
}

func (r recorder) End(ctx context.Context, job jobs.Record, out jobs.Outcome) {
	*r.seen = append(*r.seen, r.name+" end "+string(out.State)+" "+fmt.Sprint(ctx.Value(traceKey{})))
}

func TestObserversSeeEachAttemptOutermostFirstWithTheTraceOfTheRequestThatEnqueuedIt(t *testing.T) {
	w := newWorld(t)
	var seen []string
	c := w.client(jobs.Options{Observers: []jobs.Observer{recorder{"outer", &seen}, recorder{"inner", &seen}}})
	var traced observe.Trace
	k := c.Kind("send", func(ctx context.Context, job jobs.Job[mail]) error {
		traced, _ = observe.TraceFrom(ctx)
		return nil
	})
	parent, _ := observe.ParseTraceparent("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	e := enqueue(t, k, w.pool, mail{}, jobs.EnqueueOptions{})
	_ = e
	tctx := observe.ContextWithTrace(ctx, parent)
	e2, err := k.Enqueue(tctx, w.pool, mail{})
	if err != nil {
		t.Fatal(err)
	}
	work(t, c)
	if r := get(t, c, e2.ID); r.Trace.ID != parent.ID || r.Trace.Parent != parent.Span {
		t.Fatalf("the stored trace is %+v, want the request's %+v", r.Trace, parent)
	}
	if traced.ID != parent.ID || traced.Parent != parent.Span || traced.Span == parent.Span {
		t.Fatalf("the handler's trace is %+v: want a span of its own under the request's", traced)
	}
	want := "outer start running,inner start running,inner end completed inner,outer end completed outer"
	if got := strings.Join(seen[:4], ","); got != want {
		t.Fatalf("the Observers saw %s\nwant %s", got, want)
	}
}

func TestAnAttemptsOutcomeWaitsPastTheBusyTimeoutForAWriterThatHoldsTheLock(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	other := w.open() // another process's connection; the Queue's pool waits one second for a lock
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error {
		locked := make(chan struct{})
		go func() {
			tx, err := other.BeginTx(ctx, nil)
			close(locked)
			if err != nil {
				t.Error(err)
				return
			}
			time.Sleep(1500 * time.Millisecond) // past the busy timeout
			tx.Rollback()
		}()
		<-locked // the handler returns while the other writer holds the lock
		return nil
	})
	e := enqueue(t, k, w.pool, mail{})
	began := time.Now()
	if n := work(t, c); n != 1 {
		t.Fatalf("Work ran %d", n)
	}
	if took := time.Since(began); took < 1400*time.Millisecond {
		t.Fatalf("Work took %v: the outcome did not wait for the other writer", took)
	}
	if r := get(t, c, e.ID); r.State != jobs.StateCompleted || r.Attempt != 1 {
		t.Fatalf("the job is %s, attempt %d: the outcome must wait for the lock, not leave the job to its lease", r.State, r.Attempt)
	}
	if strings.Contains(w.logs.String(), "could not be recorded") {
		t.Fatalf("the outcome was given up:\n%s", w.logs)
	}
}

// A claim of a limited kind ranks only the first jobs in the claim's order, so one key with many
// jobs can give a short batch while other keys wait behind it. The Worker claims again, and does not
// leave its idle workers until the next poll.
func TestAKeyWithManyDueJobsDoesNotHoldBackAnotherKeyUntilThePoll(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{PollEvery: time.Hour, Queues: map[string]int{jobs.DefaultQueue: 4}})
	release := make(chan struct{})
	other := make(chan struct{})
	k := c.Kind("upload", func(ctx context.Context, job jobs.Job[mail]) error {
		if job.Args.To == "b" {
			close(other)
			return nil
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	}, jobs.KindOptions{MaxRunningPerKey: 1})
	for range 20 {
		enqueue(t, k, w.pool, mail{To: "a"}, jobs.EnqueueOptions{LimitKey: "a", Priority: 1})
	}
	enqueue(t, k, w.pool, mail{To: "b"}, jobs.EnqueueOptions{LimitKey: "b"})
	serve(t, c)
	defer close(release)
	select {
	case <-other:
	case <-time.After(5 * time.Second):
		t.Fatal("the job of key b did not run while 3 workers were idle: it waits for the next poll, an hour away")
	}
}

// A job whose key has no free place is claimed when one ends, not at the next poll.
func TestTheNextJobOfALimitKeyRunsWhenTheOneBeforeItEnds(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{PollEvery: time.Hour, Queues: map[string]int{jobs.DefaultQueue: 4}})
	ran := make(chan struct{}, 3)
	k := c.Kind("upload", func(context.Context, jobs.Job[mail]) error {
		ran <- struct{}{}
		return nil
	}, jobs.KindOptions{MaxRunningPerKey: 1})
	for range 3 {
		enqueue(t, k, w.pool, mail{}, jobs.EnqueueOptions{LimitKey: "a"})
	}
	serve(t, c)
	for i := range 3 {
		select {
		case <-ran:
		case <-time.After(5 * time.Second):
			t.Fatalf("job %d of the key did not run after the one before it ended: it waits for the next poll, an hour away", i+1)
		}
	}
}

// outcomes is an Observer that keeps the last Outcome it was given.
type outcomes struct{ last jobs.Outcome }

func (o *outcomes) Start(ctx context.Context, _ jobs.Record) context.Context { return ctx }
func (o *outcomes) End(_ context.Context, _ jobs.Record, out jobs.Outcome)   { o.last = out }

// An Outcome says what was recorded. When nothing was (the job was lost, or the write failed) or the
// handler had completed the job itself, it is not Snoozed or Released and has no Next, and its State
// is what the row holds, empty when that cannot be read.
func TestAnOutcomeDoesNotSayAJobWasSnoozedOrPutBackWhenThatWasNotRecorded(t *testing.T) {
	rows := []struct {
		name string
		// run is what the handler does; stop cancels the ctx given to Work.
		run   func(w *world, c *jobs.Queue, job jobs.Job[mail], stop context.CancelFunc) error
		state jobs.State
		lost  bool
	}{
		{"a job cancelled while it ran and then snoozed", func(w *world, c *jobs.Queue, job jobs.Job[mail], _ context.CancelFunc) error {
			if err := c.Cancel(context.Background(), w.pool, job.ID); err != nil {
				return err
			}
			return jobs.Snooze(time.Minute)
		}, jobs.StateCancelled, true},
		{"a job cancelled while it ran at shutdown", func(w *world, c *jobs.Queue, job jobs.Job[mail], stop context.CancelFunc) error {
			if err := c.Cancel(context.Background(), w.pool, job.ID); err != nil {
				return err
			}
			stop()
			return context.Canceled
		}, jobs.StateCancelled, true},
		{"a job deleted while it ran, so its state cannot be read", func(w *world, _ *jobs.Queue, job jobs.Job[mail], _ context.CancelFunc) error {
			if _, err := w.pool.ExecContext(context.Background(), `DELETE FROM bites_jobs WHERE id = $1`, job.ID.String()); err != nil {
				return err
			}
			return jobs.Snooze(time.Minute)
		}, "", true},
		{"a job the handler completed in its transaction and then snoozed", func(w *world, _ *jobs.Queue, job jobs.Job[mail], _ context.CancelFunc) error {
			tx, err := w.pool.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			if err := job.Complete(context.Background(), tx); err != nil {
				return err
			}
			if err := tx.Commit(); err != nil {
				return err
			}
			return jobs.Snooze(time.Minute)
		}, jobs.StateCompleted, false},
		{"a snooze that cannot be written", func(w *world, _ *jobs.Queue, _ jobs.Job[mail], _ context.CancelFunc) error {
			if _, err := w.pool.ExecContext(context.Background(), `ALTER TABLE bites_jobs RENAME TO bites_jobs_gone`); err != nil {
				return err
			}
			return jobs.Snooze(time.Minute)
		}, jobs.StateRunning, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			w := newWorld(t)
			var seen outcomes
			c := w.client(jobs.Options{Observers: []jobs.Observer{&seen}})
			workCtx, stop := context.WithCancel(ctx)
			defer stop()
			k := c.Kind("send", func(_ context.Context, job jobs.Job[mail]) error { return row.run(w, c, job, stop) })
			enqueue(t, k, w.pool, mail{})
			c.Work(workCtx) // its error is that of the stop, or of the table that was taken away
			out := seen.last
			if out.State != row.state || out.Lost != row.lost || out.Snoozed || out.Released || !out.Next.IsZero() {
				t.Fatalf("outcome State %q, Lost %v, Snoozed %v, Released %v, Next %v; want State %q, Lost %v and nothing snoozed, released or due", out.State, out.Lost, out.Snoozed, out.Released, out.Next, row.state, row.lost)
			}
		})
	}
}

// ADR 0095: Job.Complete and then a Snooze is a mistake, not a quiet no-op: the job stays
// completed, and the Outcome's error and a Warn say what to write instead.
func TestASnoozeReturnedAfterJobCompleteLeavesTheJobCompletedAndIsAnErrorSayingWhatToWrite(t *testing.T) {
	for name, atShutdown := range map[string]bool{"while the queue runs": false, "as the queue stops": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			w := newWorld(t)
			var seen outcomes
			c := w.client(jobs.Options{Observers: []jobs.Observer{&seen}})
			workCtx, stop := context.WithCancel(ctx)
			defer stop()
			k := c.Kind("send", func(_ context.Context, job jobs.Job[mail]) error {
				tx, err := w.pool.BeginTx(ctx, nil)
				if err != nil {
					return err
				}
				if err := job.Complete(ctx, tx); err != nil {
					return err
				}
				if err := tx.Commit(); err != nil {
					return err
				}
				if atShutdown {
					stop()
				}
				return jobs.Snooze(time.Minute)
			})
			e := enqueue(t, k, w.pool, mail{})
			c.Work(workCtx) // its error is that of the stop
			out := seen.last
			want := "sqlite/jobs: the handler completed the job with Job.Complete and then returned jobs.Snooze(1m0s): a completed job does not run again; return nil after Job.Complete, or call it only in the run that finishes the job"
			if out.Err == nil || out.Err.Error() != want {
				t.Fatalf("the Outcome's error is %v, want %q", out.Err, want)
			}
			if out.State != jobs.StateCompleted || out.Lost || out.Snoozed || out.Released || !out.Next.IsZero() {
				t.Fatalf("outcome %+v, want completed and nothing lost, snoozed, released or due", out)
			}
			if r := get(t, c, e.ID); r.State != jobs.StateCompleted || r.Attempt != 1 || r.LastError != "" {
				t.Fatalf("the job is %s, attempt %d, last error %q; want completed, attempt 1", r.State, r.Attempt, r.LastError)
			}
			if logs := w.logs.String(); !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "then returned a snooze, which is not recorded") {
				t.Fatalf("no Warn of the snooze:\n%s", logs)
			}
		})
	}
}

func TestASnoozeThatCannotBeWrittenIsAnErrorSayingTheJobRunsAgainAfterItsLease(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	var seen outcomes
	c := w.client(jobs.Options{Observers: []jobs.Observer{&seen}})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error {
		if _, err := w.pool.ExecContext(context.Background(), `ALTER TABLE bites_jobs RENAME TO bites_jobs_gone`); err != nil {
			return err
		}
		return jobs.Snooze(time.Minute)
	})
	enqueue(t, k, w.pool, mail{})
	c.Work(ctx) // its error is that of the table that was taken away
	want := "sqlite/jobs: jobs.Snooze(1m0s) could not be recorded, so the job runs again once its lease has run out: "
	if out := seen.last; out.Err == nil || !strings.HasPrefix(out.Err.Error(), want) || errors.Unwrap(out.Err) == nil || out.Snoozed || out.State != jobs.StateRunning {
		t.Fatalf("outcome %+v, want a running job and an error that starts %q and wraps the write's", out, want)
	}
}

// Issue #204: the Backoff ran outside the recover that protects the handler, so one that indexes a
// table past its end ended the process.
func TestABackoffThatPanicsIsLoggedAndTheJobWaitsTheDefaultBackoff(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{PollEvery: 10 * time.Millisecond})
	waits := []time.Duration{time.Millisecond}
	k := c.Kind("flaky", func(context.Context, jobs.Job[mail]) error { return errors.New("no") },
		jobs.KindOptions{MaxAttempts: 2, Backoff: func(attempt int) time.Duration { return waits[attempt-1] }})
	fine := c.Kind("fine", func(context.Context, jobs.Job[mail]) error { return nil })
	serve(t, c)
	// Five attempts, more than the kind's two, so Registration did not ask for the wait after the second.
	e := enqueue(t, k, w.pool, mail{}, jobs.EnqueueOptions{MaxAttempts: 5})
	waitFor(t, "the second attempt to be recorded", func() bool {
		r := get(t, c, e.ID)
		return r.Attempt == 2 && r.State == jobs.StateAvailable
	})
	r := get(t, c, e.ID)
	if wait := r.RunAt.Sub(r.AttemptedAt); wait < 2*time.Second || wait > 4*time.Second || r.LastError != "no" {
		t.Errorf("after the Backoff panicked the job waits %v with %q, want DefaultBackoff's 2s to 2.4s and the handler's error", wait, r.LastError)
	}
	if logs := w.logs.String(); !strings.Contains(logs, `level=ERROR msg="sqlite/jobs: panic in KindOptions.Backoff`) || !strings.Contains(logs, "index out of range [1] with length 1") || !strings.Contains(logs, "kind=flaky attempt=2") {
		t.Errorf("the panic was not logged at Error with the kind and the attempt:\n%s", logs)
	}
	after := enqueue(t, fine, w.pool, mail{})
	waitFor(t, "a job after the panic to complete", func() bool { return get(t, c, after.ID).State == jobs.StateCompleted })
}

// apiError is an error type whose Error reads its fields, so a nil *apiError returned as an error,
// which is not a nil error, panics when its text is read.
type apiError struct{ msg string }

func (e *apiError) Error() string { return e.msg }

// causeError is one whose text is fine and whose Unwrap panics on a nil *causeError.
type causeError struct{ cause error }

func (e *causeError) Error() string { return "no cause" }
func (e *causeError) Unwrap() error { return e.cause }

// ends is an Observer that keeps the text of each attempt's error by its job's kind.
type ends struct {
	mu   sync.Mutex
	text map[string]string
}

func (e *ends) Start(ctx context.Context, _ jobs.Record) context.Context { return ctx }
func (e *ends) End(_ context.Context, job jobs.Record, out jobs.Outcome) {
	text := fmt.Sprint(errors.As(out.Err, new(*apiError)), " ", out.Err.Error())
	e.mu.Lock()
	defer e.mu.Unlock()
	e.text[job.Kind] = text
}

// Issue #204: the text of the handler's error was read outside the recover that protects the
// handler, so a handler that returned a nil *apiError ended the process.
func TestAnErrorThatPanicsWhenItIsReadIsAFailedAttemptNamingItsType(t *testing.T) {
	w := newWorld(t)
	seen := &ends{text: map[string]string{}}
	var mu sync.Mutex
	failed := map[string]string{}
	c := w.client(jobs.Options{PollEvery: 10 * time.Millisecond, Observers: []jobs.Observer{seen}, OnFailed: func(_ context.Context, job jobs.Record, err error) {
		mu.Lock()
		defer mu.Unlock()
		failed[job.Kind] = err.Error()
	}})
	const unreadable = "*jobs_test.apiError (its Error method panicked)"
	var none *apiError
	var noCause *causeError
	cases := []struct {
		kind   string
		handle func(context.Context, jobs.Job[mail]) error
		o      jobs.KindOptions
		state  jobs.State
		text   string
	}{
		{"retried", func(context.Context, jobs.Job[mail]) error { return none }, jobs.KindOptions{}, jobs.StateAvailable, unreadable},
		{"last", func(context.Context, jobs.Job[mail]) error { return none }, jobs.KindOptions{MaxAttempts: 1}, jobs.StateFailed, unreadable},
		{"fail", func(context.Context, jobs.Job[mail]) error { return jobs.Fail(none) }, jobs.KindOptions{}, jobs.StateFailed, unreadable},
		{"wrapped", func(context.Context, jobs.Job[mail]) error { return fmt.Errorf("send: %w", none) }, jobs.KindOptions{}, jobs.StateAvailable, "send: <nil>"},
		{"unwrap", func(context.Context, jobs.Job[mail]) error { return noCause }, jobs.KindOptions{}, jobs.StateAvailable, "no cause"},
		{"joined", func(context.Context, jobs.Job[mail]) error {
			return errors.Join(jobs.Fail(errors.New("gone")), noCause)
		}, jobs.KindOptions{}, jobs.StateFailed, "gone\nno cause"},
		{"tx", func(ctx context.Context, job jobs.Job[mail]) error {
			return sqlite.WithTx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error { return job.Fail(ctx, tx, none) })
		}, jobs.KindOptions{}, jobs.StateFailed, unreadable},
	}
	ids := map[string]uuid.UUID{}
	var kinds []*jobs.Kind[mail]
	for _, tc := range cases {
		kinds = append(kinds, c.Kind(tc.kind, tc.handle, tc.o))
	}
	serve(t, c)
	for i, tc := range cases {
		ids[tc.kind] = enqueue(t, kinds[i], w.pool, mail{}).ID
	}
	for _, tc := range cases {
		waitFor(t, "the attempt of "+tc.kind, func() bool {
			seen.mu.Lock()
			defer seen.mu.Unlock()
			return seen.text[tc.kind] != ""
		})
		if r := get(t, c, ids[tc.kind]); r.State != tc.state || r.LastError != tc.text {
			t.Errorf("%s: the job is %s with %q, want %s with %q", tc.kind, r.State, r.LastError, tc.state, tc.text)
		}
		seen.mu.Lock()
		if got := seen.text[tc.kind]; !strings.HasSuffix(got, " "+tc.text) {
			t.Errorf("%s: the Observer read %q, want %q", tc.kind, got, tc.text)
		}
		seen.mu.Unlock()
		mu.Lock()
		if tc.state == jobs.StateFailed && failed[tc.kind] != tc.text {
			t.Errorf("%s: OnFailed was given %q, want %q", tc.kind, failed[tc.kind], tc.text)
		}
		mu.Unlock()
	}
	if logs := w.logs.String(); !strings.Contains(logs, `level=ERROR msg="sqlite/jobs: a handler's error panicked when it was read`) || !strings.Contains(logs, "type=*jobs_test.apiError") {
		t.Errorf("the panic was not logged at Error with the type:\n%s", logs)
	}
}

func TestAnApplicationTestRunsTheJobsARequestEnqueuedWithWorkAndNoSleep(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	q := w.client(jobs.Options{Clock: clk})
	var sent []string
	welcome := q.Kind("welcome", func(_ context.Context, job jobs.Job[mail]) error {
		sent = append(sent, job.Args.To)
		return nil
	})
	reminder := q.Kind("reminder", func(_ context.Context, job jobs.Job[mail]) error {
		sent = append(sent, "reminder:"+job.Args.To)
		return nil
	})
	type signup struct{ Body mail }
	app := bites.New(bites.Options{Clock: clk})

	app.Public().Post("/signup", func(ctx context.Context, in signup) (bites.Created[mail], error) {
		err := sqlite.WithTx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
			if _, err := welcome.Enqueue(ctx, tx, in.Body); err != nil {
				return err
			}
			_, err := reminder.Enqueue(ctx, tx, in.Body, jobs.EnqueueOptions{Delay: 24 * time.Hour})
			return err
		})
		return bites.Created[mail]{Body: in.Body, Location: "/signup/1"}, err
	})
	srv := bitetest.New(t, app)
	srv.Do(bitetest.Request{Method: "POST", Target: "/signup", JSON: mail{To: "ada@example.com"}})
	if n := work(t, q); n != 1 || strings.Join(sent, ",") != "ada@example.com" {
		t.Fatalf("Work ran %d, sent %v", n, sent)
	}
	clk.Advance(24 * time.Hour)
	if n := work(t, q); n != 1 || sent[1] != "reminder:ada@example.com" {
		t.Fatalf("a day later Work ran %d, sent %v", n, sent)
	}
}

func TestAnAttemptsTimeoutRunsOnTheTestClock(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk})
	k := c.Kind("slow", func(ctx context.Context, job jobs.Job[mail]) error {
		go clk.Advance(time.Minute)
		<-ctx.Done()
		return context.Cause(ctx)
	}, jobs.KindOptions{Timeout: time.Minute})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); !strings.Contains(r.LastError, "the attempt ran past its timeout of 1m0s") {
		t.Fatalf("last error %q", r.LastError)
	}
}

func TestArgumentsThatDoNotDecodeFailTheJobAtOnce(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("n", func(context.Context, jobs.Job[int]) error { return nil })
	e := enqueue(t, k, w.pool, 1)
	if _, err := w.pool.ExecContext(ctx, `UPDATE bites_jobs SET args = '"text"'`); err != nil {
		t.Fatal(err)
	}
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateFailed || !strings.Contains(r.LastError, "the arguments do not decode into int") {
		t.Fatalf("the job is %s, %q", r.State, r.LastError)
	}
}

// A Queue begins its own transactions, so its DB is the Pool or the Pool wrapped by
// sqlite.Observe (the doc comment of New).
func TestAQueueRunsItsStatementsThroughAnObservedPoolAndNotOnlyAPool(t *testing.T) {
	w := newWorld(t)
	var statements atomic.Int64
	db := sqlite.Observe(w.pool, func(context.Context, sqlite.Event) { statements.Add(1) })
	c := w.clientOn(db, jobs.Options{})
	ran := 0
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { ran++; return nil })
	e := enqueue(t, k, w.pool, mail{To: "someone"})
	if n := work(t, c); n != 1 || ran != 1 {
		t.Fatalf("Work ran %d jobs and the handler %d times", n, ran)
	}
	if r := get(t, c, e.ID); r.State != jobs.StateCompleted {
		t.Fatalf("the job is %s, want completed", r.State)
	}
	if statements.Load() == 0 {
		t.Fatal("the Queue never used the DB it was given")
	}
}

// A queue of two workers runs a burst two at a time.
func TestAWorkerRunsNoMoreJobsAtOnceThanItsQueueHasWorkers(t *testing.T) {
	for _, burst := range []int{2, 3, 300} {
		t.Run(fmt.Sprintf("burst=%d", burst), func(t *testing.T) {
			w := newWorld(t)
			c := w.client(jobs.Options{Queues: map[string]int{"default": 2}, PollEvery: 20 * time.Millisecond, Log: slog.New(slog.DiscardHandler)})
			var now, peak, ran atomic.Int64
			k := c.Kind("send", func(context.Context, jobs.Job[mail]) error {
				n := now.Add(1)
				for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
				}
				time.Sleep(2 * time.Millisecond)
				now.Add(-1)
				ran.Add(1)
				return nil
			})
			serve(t, c)
			if err := sqlite.WithTx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
				for range burst {
					if _, err := k.Enqueue(ctx, tx, mail{To: "a@b"}); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the burst to run", func() bool { return ran.Load() == int64(burst) })
			if p := peak.Load(); p > 2 || burst == 300 && p < 2 {
				t.Errorf("%d jobs ran at once at most, want 2: the queue has two workers", p)
			}
		})
	}
}

func TestClaimOnceDrainsMoreThanMaxBatchWorkersWithoutPollingStall(t *testing.T) {
	w := newWorld(t)
	// 120 workers (> maxBatch=100) with a long PollEvery so stalling for PollEvery would fail the test.
	c := w.client(jobs.Options{
		Queues:    map[string]int{jobs.DefaultQueue: 120},
		PollEvery: 30 * time.Second,
	})
	var ran atomic.Int32
	k := c.Kind("bulk", func(context.Context, jobs.Job[mail]) error {
		ran.Add(1)
		return nil
	})
	for range 115 {
		enqueue(t, k, w.pool, mail{To: "x@b"})
	}
	serve(t, c)
	deadline := time.Now().Add(10 * time.Second)
	for ran.Load() < 115 {
		if time.Now().After(deadline) {
			t.Fatalf("only %d/115 jobs ran within 10s (stalled waiting for PollEvery=30s after first 100)", ran.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestJobCompleteWithErrorReturnClearsClaimAndRescueHasJitter(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk, Lease: time.Second})
	k := c.Kind("complete-then-err", func(hctx context.Context, j jobs.Job[mail]) error {
		if err := sqlite.WithTx(hctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
			return j.Complete(hctx, tx)
		}); err != nil {
			return err
		}
		return errors.New("after commit")
	})
	e := enqueue(t, k, w.pool, mail{To: "a@b"})
	work(t, c)
	var claim sql.NullString
	if err := w.pool.QueryRowContext(ctx, `SELECT claim FROM bites_jobs WHERE id = $1`, e.ID.String()).Scan(&claim); err != nil {
		t.Fatal(err)
	}
	if claim.Valid {
		t.Fatalf("claim = %q after Job.Complete + non-nil error; want NULL", claim.String)
	}

	// Verify rescue backoff for attempt >= 2 applies [0%, +20%] jitter.
	k2 := c.Kind("jitter", func(context.Context, jobs.Job[mail]) error { return nil }, jobs.KindOptions{MaxAttempts: 5})
	var ids []uuid.UUID
	for range 10 {
		ids = append(ids, enqueue(t, k2, w.pool, mail{To: "j@b"}).ID)
	}
	// Mark all 10 as running on attempt 4 with expired lease (base backoff = 2^3 - 1 = 7s; jitter in [7s, 8.4s]).
	now := clk.Now()
	if _, err := w.pool.ExecContext(ctx, `UPDATE bites_jobs SET state = 'running', attempt = 4, claim = id, lease_until = $1 WHERE kind = 'jitter'`, now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	n, err := c.Rescue(ctx)
	if err != nil || n != 10 {
		t.Fatalf("Rescue = (%d, %v); want (10, nil)", n, err)
	}
	seen := map[time.Duration]bool{}
	for _, id := range ids {
		r := get(t, c, id)
		d := r.RunAt.Sub(now)
		if d < 7*time.Second || d > 8500*time.Millisecond {
			t.Fatalf("rescued RunAt offset = %v; want in [7s, 8.4s]", d)
		}
		seen[d] = true
	}
	if len(seen) < 2 {
		t.Fatalf("all 10 rescued jobs got identical RunAt offset %v; want jitter", seen)
	}
}

func TestSlowOnFailedDoesNotStarveHouseLoop(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	releaseOnFailed := make(chan struct{})
	onFailedStarted := make(chan struct{}, 1)
	var periodicRan atomic.Int32
	c := w.client(jobs.Options{
		Clock:     clk,
		PollEvery: 50 * time.Millisecond,
		Lease:     time.Second,
		OnFailed: func(context.Context, jobs.Record, error) {
			select {
			case onFailedStarted <- struct{}{}:
			default:
			}
			<-releaseOnFailed
		},
	})
	kFail := c.Kind("fail", func(context.Context, jobs.Job[mail]) error { return nil }, jobs.KindOptions{MaxAttempts: 1})
	c.Kind("tick", func(context.Context, jobs.Job[mail]) error {
		periodicRan.Add(1)
		return nil
	}).Every(time.Minute, mail{To: "p@b"})

	// Insert an already-expired running job on its last attempt so houseLoop's rescue triggers OnFailed.
	e := enqueue(t, kFail, w.pool, mail{To: "f@b"})
	if _, err := w.pool.ExecContext(ctx, `UPDATE bites_jobs SET state = 'running', attempt = 1, claim = id, lease_until = $1 WHERE id = $2`, clk.Now().Add(-time.Second), e.ID.String()); err != nil {
		t.Fatal(err)
	}
	serve(t, c, func(o *bites.Options) { o.Clock = clk })
	// Released before the app's cleanup stops the Worker, which waits for it.
	defer close(releaseOnFailed)
	// Wait for OnFailed to block, and verify houseLoop STILL enqueues and runs the periodic job!
	select {
	case <-onFailedStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("OnFailed did not start")
	}
	waitFor(t, "periodic job to run while OnFailed is blocked", func() bool { return periodicRan.Load() >= 1 })
}
