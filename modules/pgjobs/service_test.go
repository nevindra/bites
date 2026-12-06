package pgjobs_test

import (
	"bufio"
	"context"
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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/servehook"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/modules/pgjobs"
	"github.com/nevindra/bites/realtime"
)

// TestTheChildOfTheCrashTestClaimsAJobAndHangsUntilItIsKilled is the process
// TestAWorkerThatDiesMidJobLeavesItToBeRunAgainOnceItsLeaseHasRunOut starts and kills; run alone
// it is skipped.
func TestTheChildOfTheCrashTestClaimsAJobAndHangsUntilItIsKilled(t *testing.T) {
	table, url := os.Getenv("PGJOBS_CRASH_TABLE"), os.Getenv("PGJOBS_CRASH_URL")
	if table == "" {
		t.Skip("run as the child of TestAWorkerThatDiesMidJobLeavesItToBeRunAgainOnceItsLeaseHasRunOut")
	}
	pool := pg.Open(bites.NewSecret(url), pg.Options{})
	t.Cleanup(func() { pool.Close() })
	c := pgjobs.NewWith(pool, pgjobs.Options{Table: table, Lease: time.Second, PollEvery: 20 * time.Millisecond})
	c.Kind("slow", func(_ context.Context, job pgjobs.Job[mail]) error {
		fmt.Printf("CLAIMED %s\n", job.ID)
		select {}
	})
	serve(t, c)
	select {}
}

func TestAWorkerThatDiesMidJobLeavesItToBeRunAgainOnceItsLeaseHasRunOut(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{Lease: time.Second})
	var runs atomic.Int32
	k := c.Kind("slow", func(_ context.Context, job pgjobs.Job[mail]) error {
		runs.Add(1)
		if job.Attempt != 2 {
			t.Errorf("the rerun is attempt %d, want 2: the crashed attempt counts", job.Attempt)
		}
		return nil
	})
	e := enqueue(t, k, w.pool, mail{To: "a@b"})

	cmd := exec.Command(os.Args[0], "-test.run=^TestTheChildOfTheCrashTestClaimsAJobAndHangsUntilItIsKilled$", "-test.v")
	cmd.Env = append(os.Environ(), "PGJOBS_CRASH_TABLE="+w.table, "PGJOBS_CRASH_URL="+w.schemaURL())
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
	if err := cmd.Process.Kill(); err != nil { // SIGKILL: no Stop, no release, no heartbeat
		t.Fatal(err)
	}
	cmd.Wait()
	killed := time.Now()

	r := get(t, c, e.ID)
	if r.State != pgjobs.StateRunning || r.Attempt != 1 {
		t.Fatalf("the dead worker's job is %s, attempt %d", r.State, r.Attempt)
	}
	if n := work(t, c); n != 0 || runs.Load() != 0 {
		t.Fatal("the job ran again while its lease still held")
	}
	waitFor(t, "the job to run again after its lease", func() bool { return work(t, c) == 1 })
	if time.Since(killed) > 5*time.Second {
		t.Fatalf("the rerun came %v after the kill, with a lease of one second", time.Since(killed))
	}
	r = get(t, c, e.ID)
	if r.State != pgjobs.StateCompleted || r.Attempt != 2 || runs.Load() != 1 || !strings.Contains(r.LastError, "the lease ran out during attempt 1") {
		t.Fatalf("after the rerun the job is %s, attempt %d, %d runs, last error %q", r.State, r.Attempt, runs.Load(), r.LastError)
	}
	if !strings.Contains(w.logs.String(), "pgjobs: a job's lease ran out") {
		t.Fatalf("the rescue was not logged:\n%s", w.logs)
	}
}

func TestTheHeartbeatKeepsAJobLongerThanItsLeaseFromASecondRun(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	o := pgjobs.Options{Lease: time.Second, PollEvery: 20 * time.Millisecond}
	a, b := w.client(o), w.client(o)
	var runs atomic.Int32
	started := make(chan struct{}, 2)
	h := func(ctx context.Context, job pgjobs.Job[mail]) error {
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
	serve(t, b) // b polls every 20ms for the whole run
	first := get(t, a, e.ID).LeaseUntil
	time.Sleep(2 * time.Second)
	if later := get(t, a, e.ID).LeaseUntil; !later.After(first.Add(500 * time.Millisecond)) {
		t.Fatalf("the lease was not extended: %v then %v", first, later)
	}
	waitFor(t, "the long job to complete", func() bool { return get(t, a, e.ID).State == pgjobs.StateCompleted })
	if r := get(t, a, e.ID); runs.Load() != 1 || r.Attempt != 1 {
		t.Fatalf("the job ran %d times, attempt %d", runs.Load(), r.Attempt)
	}
}

func TestStopWaitsForARunningJobToFinish(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{PollEvery: 20 * time.Millisecond})
	started := make(chan struct{})
	k := c.Kind("short", func(context.Context, pgjobs.Job[mail]) error {
		close(started)
		time.Sleep(300 * time.Millisecond)
		return nil
	})
	e := enqueue(t, k, w.pool, mail{})
	app := serve(t, c)
	<-started
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := servehook.Shutdown(app, sctx); err != nil {
		t.Fatal(err)
	}
	if r := get(t, c, e.ID); r.State != pgjobs.StateCompleted {
		t.Fatalf("after Shutdown the job is %s, want completed: Stop must wait for it", r.State)
	}
}

func TestStopPutsBackAJobThatDidNotFinishSoAnotherInstanceTakesItAtOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{PollEvery: 20 * time.Millisecond, Lease: time.Minute, StopWait: 300 * time.Millisecond})
	started := make(chan struct{}, 1)
	var cause atomic.Value
	k := c.Kind("hang", func(ctx context.Context, job pgjobs.Job[mail]) error {
		started <- struct{}{}
		<-ctx.Done()
		cause.Store(context.Cause(ctx))
		return ctx.Err()
	})
	e := enqueue(t, k, w.pool, mail{})
	app := serve(t, c)
	<-started
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	began := time.Now()
	servehook.Shutdown(app, sctx)
	if took := time.Since(began); took < 250*time.Millisecond || took > 5*time.Second {
		t.Fatalf("Shutdown took %v; want it to wait StopWait (300ms) for the job, cancel it and return within a second more", took)
	}
	if got, _ := cause.Load().(error); !errors.Is(got, pgjobs.ErrStopping) {
		t.Fatalf("the job's ctx was cancelled with %v, want ErrStopping", got)
	}
	r := get(t, c, e.ID)
	if r.State != pgjobs.StateAvailable || r.Attempt != 0 || r.RunAt.After(time.Now()) {
		t.Fatalf("the job left at shutdown is %s, attempt %d, due %v: it must be due now with the attempt not counted", r.State, r.Attempt, r.RunAt)
	}
	other := w.client(pgjobs.Options{})
	var attempt int
	other.Kind("hang", func(_ context.Context, job pgjobs.Job[mail]) error { attempt = job.Attempt; return nil })
	if n := work(t, other); n != 1 || attempt != 1 {
		t.Fatalf("another instance ran %d jobs at once, attempt %d; it must not wait for the minute's lease", n, attempt)
	}
}

func TestANotificationWakesTheWorkersOfAnotherInstanceAtOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	broker := func() pgjobs.Notifier { return newNotifier(w) }
	sender := w.client(pgjobs.Options{Notify: broker()})
	worker := w.client(pgjobs.Options{Notify: broker(), PollEvery: time.Hour})
	done := make(chan string, 4)
	h := func(_ context.Context, job pgjobs.Job[mail]) error { done <- job.Args.To; return nil }
	k := sender.Kind("send", h)
	worker.Kind("send", h)
	serve(t, worker)
	time.Sleep(100 * time.Millisecond) // past the worker's first claim at start

	tx, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	enqueue(t, k, tx, mail{To: "in-tx"})
	select {
	case got := <-done:
		t.Fatalf("%s ran before its transaction committed", got)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	enqueue(t, k, w.pool, mail{To: "pool"})
	for range 2 {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("a job was not run within five seconds; with a poll of an hour only the notification could have woken the worker")
		}
	}
}

func TestAnAttemptPastItsTimeoutIsCancelledAndCountedAsAFailedAttempt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{})
	k := c.Kind("slow", func(ctx context.Context, job pgjobs.Job[mail]) error {
		<-ctx.Done()
		return ctx.Err()
	}, pgjobs.KindOptions{Timeout: 50 * time.Millisecond})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != pgjobs.StateAvailable || r.Attempt != 1 || !strings.Contains(r.LastError, "the attempt ran past its timeout of 50ms: context deadline exceeded") {
		t.Fatalf("the job is %s, attempt %d, %q", r.State, r.Attempt, r.LastError)
	}
}

func TestAnAttemptsTimeoutRunsOnTheTestClock(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(pgjobs.Options{Clock: clk})
	k := c.Kind("slow", func(ctx context.Context, job pgjobs.Job[mail]) error {
		go clk.Advance(time.Minute)
		<-ctx.Done()
		return context.Cause(ctx)
	}, pgjobs.KindOptions{Timeout: time.Minute})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); !strings.Contains(r.LastError, "the attempt ran past its timeout of 1m0s") {
		t.Fatalf("last error %q", r.LastError)
	}
}

func TestAPanicInAHandlerIsAFailedAttemptLoggedWithItsStack(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{})
	k := c.Kind("bad", func(context.Context, pgjobs.Job[mail]) error { panic("nil map") })
	e := enqueue(t, k, w.pool, mail{})
	if n := work(t, c); n != 1 {
		t.Fatalf("Work ran %d", n)
	}
	if r := get(t, c, e.ID); r.State != pgjobs.StateAvailable || r.Attempt != 1 || r.LastError != "panic: nil map" {
		t.Fatalf("the job is %s, attempt %d, %q", r.State, r.Attempt, r.LastError)
	}
	if logs := w.logs.String(); !strings.Contains(logs, "pgjobs: panic in a job's handler") || !strings.Contains(logs, "service_test.go") {
		t.Fatalf("the panic was not logged with its stack:\n%s", logs)
	}
}

func TestArgumentsThatDoNotDecodeFailTheJobAtOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{})
	k := c.Kind("n", func(context.Context, pgjobs.Job[int]) error { return nil })
	e := enqueue(t, k, w.pool, 1)
	w.pool.Exec(ctx, `UPDATE "`+w.table+`" SET args = '"text"'`)
	work(t, c)
	if r := get(t, c, e.ID); r.State != pgjobs.StateFailed || !strings.Contains(r.LastError, "the arguments do not decode into int") {
		t.Fatalf("the job is %s, %q", r.State, r.LastError)
	}
}

func TestAJobOfAKindThisInstanceDoesNotKnowIsLeftForOneThatDoes(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	old, upgraded := w.client(pgjobs.Options{}), w.client(pgjobs.Options{})
	old.Kind("send", func(context.Context, pgjobs.Job[mail]) error { return nil })
	k := upgraded.Kind("export", func(context.Context, pgjobs.Job[mail]) error { return nil })
	e := enqueue(t, k, w.pool, mail{})
	if n := work(t, old); n != 0 {
		t.Fatalf("an instance ran %d jobs of a kind it does not know", n)
	}
	if r := get(t, old, e.ID); r.State != pgjobs.StateAvailable || r.Attempt != 0 {
		t.Fatalf("the job is %s, attempt %d", r.State, r.Attempt)
	}
	if n := work(t, upgraded); n != 1 {
		t.Fatalf("the instance that knows the kind ran %d", n)
	}
}

type recorder struct {
	mu     sync.Mutex
	name   string
	events *[]string
	trace  bites.Trace
}

func (r *recorder) Start(ctx context.Context, job pgjobs.Record) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	*r.events = append(*r.events, r.name+" start "+job.Kind+fmt.Sprintf(" #%d", job.Attempt))
	r.trace, _ = bites.TraceFrom(ctx)
	return context.WithValue(ctx, r, r.name)
}

func (r *recorder) End(ctx context.Context, job pgjobs.Record, out pgjobs.Outcome) {
	r.mu.Lock()
	defer r.mu.Unlock()
	*r.events = append(*r.events, fmt.Sprintf("%s end %s %v ctx=%v", r.name, out.State, out.Err, ctx.Value(r)))
}

func TestObserversSeeEachAttemptOutermostFirstWithTheTraceOfTheRequestThatEnqueuedIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var events []string
	outer, inner := &recorder{name: "outer", events: &events}, &recorder{name: "inner", events: &events}
	c := w.client(pgjobs.Options{Observers: []pgjobs.Observer{outer, inner}})
	var inHandler bites.Trace
	k := c.Kind("send", func(ctx context.Context, job pgjobs.Job[mail]) error {
		inHandler, _ = bites.TraceFrom(ctx)
		if job.Attempt == 1 {
			return errors.New("first try fails")
		}
		return nil
	}, pgjobs.KindOptions{Backoff: func(int) time.Duration { return 0 }})

	type signup struct{ Body mail }
	app := bites.New(bites.Options{TraceContext: bites.TraceContext{On: true}})

	var reqTrace bites.Trace
	app.Public().Post("/signup", func(ctx context.Context, in signup) (bites.Created[mail], error) {
		reqTrace, _ = bites.TraceFrom(ctx)
		_, err := k.Enqueue(ctx, w.pool, in.Body)
		return bites.Created[mail]{Body: in.Body, Location: "/signup/1"}, err
	})
	srv := bitetest.New(t, app)
	resp := srv.Do(bitetest.Request{Method: "POST", Target: "/signup", JSON: mail{To: "a@b"}, Header: map[string][]string{
		"Traceparent": {"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"},
	}})
	if resp.Status != 201 {
		t.Fatalf("POST /signup: %d %s", resp.Status, resp.Body)
	}
	work(t, c)
	work(t, c)
	want := "outer start send #1|inner start send #1|inner end available first try fails ctx=inner|outer end available first try fails ctx=outer|" +
		"outer start send #2|inner start send #2|inner end completed <nil> ctx=inner|outer end completed <nil> ctx=outer"
	if got := strings.Join(events, "|"); got != want {
		t.Fatalf("the Observers saw\n%s\nwant\n%s", got, want)
	}
	if reqTrace.ID.String() != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("the request's trace is %v", reqTrace)
	}
	for name, tr := range map[string]bites.Trace{"the handler": inHandler, "an Observer": outer.trace} {
		if tr.ID != reqTrace.ID || tr.Parent != reqTrace.Span || tr.Span == reqTrace.Span {
			t.Errorf("%s sees trace %+v, want a child of the request's span %+v", name, tr, reqTrace)
		}
	}
	if r := must(c.List(ctx, pgjobs.ListOptions{})); r[0].Trace.ID != reqTrace.ID || r[0].Trace.Parent != reqTrace.Span {
		t.Fatalf("the stored trace is %+v", r[0].Trace)
	}
}

// The way an application test uses the module: a request enqueues in its transaction, Work runs the
// job at once, and the test reads what it did, with no Service and no sleep.
func TestAnApplicationTestRunsTheJobsARequestEnqueuedWithWorkAndNoSleep(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clk := bitetest.NewClock()
	jobs := w.client(pgjobs.Options{Clock: clk})
	var sent []string
	welcome := jobs.Kind("welcome", func(_ context.Context, job pgjobs.Job[mail]) error {
		sent = append(sent, job.Args.To)
		return nil
	})
	reminder := jobs.Kind("reminder", func(_ context.Context, job pgjobs.Job[mail]) error {
		sent = append(sent, "reminder:"+job.Args.To)
		return nil
	})
	type signup struct{ Body mail }
	app := bites.New(bites.Options{Clock: clk})

	app.Public().Post("/signup", func(ctx context.Context, in signup) (bites.Created[mail], error) {
		tx, err := w.pool.Begin(ctx)
		if err != nil {
			return bites.Created[mail]{}, err
		}
		defer tx.Rollback(ctx)
		if _, err := welcome.Enqueue(ctx, tx, in.Body); err != nil {
			return bites.Created[mail]{}, err
		}
		if _, err := reminder.Enqueue(ctx, tx, in.Body, pgjobs.EnqueueOptions{Delay: 24 * time.Hour}); err != nil {
			return bites.Created[mail]{}, err
		}
		return bites.Created[mail]{Body: in.Body, Location: "/signup/1"}, tx.Commit(ctx)
	})
	srv := bitetest.New(t, app)
	srv.Do(bitetest.Request{Method: "POST", Target: "/signup", JSON: mail{To: "ada@example.com"}})
	if n := work(t, jobs); n != 1 || strings.Join(sent, ",") != "ada@example.com" {
		t.Fatalf("Work ran %d, sent %v", n, sent)
	}
	clk.Advance(24 * time.Hour)
	if n := work(t, jobs); n != 1 || sent[1] != "reminder:ada@example.com" {
		t.Fatalf("a day later Work ran %d, sent %v", n, sent)
	}
}

func TestCancelStopsAnAvailableJobAndTellsARunningOne(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{PollEvery: 20 * time.Millisecond})
	running := make(chan uuid.UUID, 1)
	var cause atomic.Value
	k := c.Kind("long", func(ctx context.Context, job pgjobs.Job[mail]) error {
		running <- job.ID
		<-ctx.Done()
		cause.Store(context.Cause(ctx))
		return nil // what it returns after the cancel is not recorded
	})
	waiting := enqueue(t, k, w.pool, mail{}, pgjobs.EnqueueOptions{Delay: time.Hour})
	if err := c.Cancel(ctx, waiting.ID); err != nil {
		t.Fatal(err)
	}
	if r := get(t, c, waiting.ID); r.State != pgjobs.StateCancelled || r.FinishedAt.IsZero() {
		t.Fatalf("a cancelled job is %s", r.State)
	}
	serve(t, c)
	e := enqueue(t, k, w.pool, mail{})
	<-running
	if err := c.Cancel(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the handler to see the cancel", func() bool { return cause.Load() != nil })
	if got := cause.Load().(error); !errors.Is(got, pgjobs.ErrLost) {
		t.Fatalf("the running job's ctx was cancelled with %v, want ErrLost", got)
	}
	waitFor(t, "the attempt to end", func() bool { return strings.Contains(w.logs.String(), "was no longer this worker's") })
	if r := get(t, c, e.ID); r.State != pgjobs.StateCancelled {
		t.Fatalf("the cancelled running job ended %s: its handler's nil was recorded", r.State)
	}
	if err := c.Cancel(ctx, e.ID); !errors.Is(err, pgjobs.ErrFinished) {
		t.Fatalf("a second Cancel: %v, want ErrFinished", err)
	}
	if err := c.Cancel(ctx, uuid.UUID{1}); !errors.Is(err, pgjobs.ErrNotFound) {
		t.Fatalf("Cancel of no job: %v, want ErrNotFound", err)
	}
}

func TestASecondWorkerIsRefusedWhileOneRunsAndRegistrationClosesWhenItStarts(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{})
	k := c.Kind("send", func(context.Context, pgjobs.Job[mail]) error { return nil })
	serve(t, c)
	waitFor(t, "the first Worker to run", func() bool { return strings.Contains(w.logs.String(), "pgjobs: working") })
	if err := c.Worker().Run(ctx); err == nil || !strings.Contains(err.Error(), "the Worker is already running: give Manage one Worker per Queue") {
		t.Fatalf("a second Run: %v", err)
	}
	mustPanic(t, "after start", "the Queue's Worker has started", func() {
		c.Kind("late", func(context.Context, pgjobs.Job[mail]) error { return nil })
	})
	mustPanic(t, "schedule after start", "the Queue's Worker has started", func() { k.Every(time.Hour, mail{}) })
}

func TestALeaseThatRunsOutOnTheLastAttemptFailsTheJobNamingWhy(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{})
	var runs atomic.Int32
	k := c.Kind("once", func(context.Context, pgjobs.Job[mail]) error { runs.Add(1); return nil }, pgjobs.KindOptions{MaxAttempts: 1})
	e := enqueue(t, k, w.pool, mail{})
	// What a worker that died during its claim leaves: running, its one attempt counted, the lease past.
	if _, err := w.pool.Exec(ctx, `UPDATE "`+w.table+`" SET state = 'running', attempt = 1, claim = gen_random_uuid(), lease_until = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if n := work(t, c); n != 0 || runs.Load() != 0 {
		t.Fatal("a job whose last attempt was spent ran again")
	}
	if r := get(t, c, e.ID); r.State != pgjobs.StateFailed || r.FinishedAt.IsZero() || !strings.Contains(r.LastError, "the lease ran out during attempt 1") {
		t.Fatalf("the job is %s, %q", r.State, r.LastError)
	}
}

func TestIDsMadeAtOneInstantStillSortInTheOrderTheyWereMade(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{Clock: bitetest.NewClock()})
	k := c.Kind("send", func(context.Context, pgjobs.Job[mail]) error { return nil })
	var last string
	for range 200 {
		id := enqueue(t, k, w.pool, mail{}).ID.String()
		if id <= last {
			t.Fatalf("%s after %s", id, last)
		}
		last = id
	}
}

// countingDB is a DB that is not a pool: a wrapper that counts the statements it forwards, as an
// observed pool or a pg.DB would.
type countingDB struct {
	pg.DB
	execs atomic.Int64
}

func (c *countingDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.execs.Add(1)
	return c.DB.Exec(ctx, sql, args...)
}

func TestAQueueRunsItsStatementsThroughAnyPgDBAndNotOnlyAPool(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	db := &countingDB{DB: w.pool}
	c := w.clientOn(db, pgjobs.Options{})
	ran := 0
	k := c.Kind("send", func(context.Context, pgjobs.Job[mail]) error { ran++; return nil })
	e := enqueue(t, k, w.pool, mail{To: "someone"})
	if n := work(t, c); n != 1 || ran != 1 {
		t.Fatalf("Work ran %d jobs and the handler %d times", n, ran)
	}
	if r := get(t, c, e.ID); r.State != pgjobs.StateCompleted {
		t.Fatalf("the job is %s, want completed", r.State)
	}
	if db.execs.Load() == 0 {
		t.Fatal("the Queue never used the DB it was given for a statement it executes")
	}
}

// aheadDB is the pool as seen from an instance whose clock is an hour behind the database's: every
// statement reads the database's time an hour later than the machine's.
type aheadDB struct{ pg.DB }

func (a aheadDB) skew(sql string) string {
	return strings.ReplaceAll(sql, "statement_timestamp()", "(statement_timestamp() + interval '1 hour')")
}

func (a aheadDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return a.DB.Exec(ctx, a.skew(sql), args...)
}

func (a aheadDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return a.DB.Query(ctx, a.skew(sql), args...)
}

func (a aheadDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return a.DB.QueryRow(ctx, a.skew(sql), args...)
}

// ADR 0095, "Every time of a job is the database's": with no Options.Clock, what is due, when a
// lease has run out and what Counts calls due are read on the database's time, not the instance's,
// so instances whose clocks differ agree on them. Here the instance's clock is an hour behind: a
// job whose RunAt is half an hour ahead of it is due, and a lease that ends half an hour ahead of it
// has run out.
func TestTimesAreReadOnTheDatabasesClockAndNotTheInstancesWhenNoClockIsGiven(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	db := aheadDB{DB: w.pool}
	c := w.clientOn(db, pgjobs.Options{})
	ran := 0
	k := c.Kind("send", func(context.Context, pgjobs.Job[mail]) error { ran++; return nil })
	enqueue(t, k, db, mail{}, pgjobs.EnqueueOptions{RunAt: time.Now().Add(30 * time.Minute)})
	enqueue(t, k, db, mail{}, pgjobs.EnqueueOptions{RunAt: time.Now().Add(90 * time.Minute)})
	if cs := must(c.Counts(ctx)); len(cs) != 1 || cs[0].Jobs != 2 || cs[0].Due != 1 {
		t.Fatalf("Counts = %+v; want 2 available of which 1 due on the database's time", cs)
	}
	if n := work(t, c); n != 1 || ran != 1 {
		t.Fatalf("Work ran %d jobs; want the one due on the database's time", n)
	}
	held := enqueue(t, k, db, mail{}, pgjobs.EnqueueOptions{RunAt: time.Now().Add(90 * time.Minute)})
	if _, err := w.pool.Exec(ctx, `UPDATE "`+w.table+`" SET state = 'running', attempt = 1, claim = gen_random_uuid(), lease_until = $2 WHERE id = $1`, [16]byte(held.ID), time.Now().Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n := work(t, c); n != 1 || get(t, c, held.ID).State != pgjobs.StateCompleted {
		t.Fatalf("Work ran %d jobs and the job whose lease ran out on the database's time is %s; want it taken back and run", n, get(t, c, held.ID).State)
	}
}

// failingNotifier ends every subscription at once, as a broker does that was closed or lost its
// credential.
type failingNotifier struct{ *pgNotifier }

func (f failingNotifier) Subscribe(_ string, s realtime.Subscriber) func() {
	s.Fail(errors.New("the broker was closed"))
	return func() {}
}

func TestANotifierThatEndsItsSubscriptionIsLoggedAtErrorAndTheWorkersGoOnPolling(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{Notify: failingNotifier{newNotifier(w)}, PollEvery: 20 * time.Millisecond})
	done := make(chan struct{}, 1)
	k := c.Kind("send", func(context.Context, pgjobs.Job[mail]) error { done <- struct{}{}; return nil })
	serve(t, c)
	waitFor(t, "the failure to be logged", func() bool {
		return strings.Contains(w.logs.String(), "level=ERROR") && strings.Contains(w.logs.String(), "the notification subscription ended for good")
	})
	enqueue(t, k, w.pool, mail{To: "later"})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a job was not run by polling after the notification subscription ended")
	}
}

func TestAnAppGivenThePoolTheQueueAndItsWorkerMakesTheTablesAtStartAndRunsTheJobs(t *testing.T) {
	t.Parallel()
	pool := pgtest.Open(t)
	c := pgjobs.NewWith(pool, pgjobs.Options{PollEvery: 20 * time.Millisecond, Log: slog.New(slog.DiscardHandler)})
	ran := make(chan string, 1)
	k := c.Kind("send", func(_ context.Context, job pgjobs.Job[mail]) error { ran <- job.Args.To; return nil })
	app := bites.New(bites.Options{})
	app.Manage(pool, c, c.Worker())
	bitetest.New(t, app) // migrates the tables, checks them, then runs the Worker
	if _, err := k.Enqueue(ctx, pool, mail{To: "a@b"}); err != nil {
		t.Fatal(err)
	}
	select {
	case to := <-ran:
		if to != "a@b" {
			t.Fatalf("the handler got %q", to)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the Worker given to Manage did not run the job")
	}
}

func TestTheQueueAndItsWorkerAreNamedByTheirTable(t *testing.T) {
	pool := lazyPool(t)
	q := pgjobs.New(pool)
	if q.Name() != "pgjobs" || q.Worker().Name() != "pgjobs worker" {
		t.Fatalf("the default table's Queue and Worker are %q and %q", q.Name(), q.Worker().Name())
	}
	o := pgjobs.NewWith(pool, pgjobs.Options{Table: "mail_jobs"})
	if o.Name() != "pgjobs/mail_jobs" || o.Worker().Name() != "pgjobs/mail_jobs worker" {
		t.Fatalf("a named table's Queue and Worker are %q and %q", o.Name(), o.Worker().Name())
	}
}
