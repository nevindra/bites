package jobs_test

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
	"github.com/nevindra/bites/modules/pg/jobs"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/observe"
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
	c := jobs.NewWith(pool, jobs.Options{Table: table, Lease: time.Second, PollEvery: 20 * time.Millisecond})
	c.Kind("slow", func(_ context.Context, job jobs.Job[mail]) error {
		fmt.Printf("CLAIMED %s\n", job.ID)
		select {}
	})
	serve(t, c)
	select {}
}

func TestAWorkerThatDiesMidJobLeavesItToBeRunAgainOnceItsLeaseHasRunOut(t *testing.T) {
	t.Parallel()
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
	if r.State != jobs.StateRunning || r.Attempt != 1 {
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
	if r.State != jobs.StateCompleted || r.Attempt != 2 || runs.Load() != 1 || !strings.Contains(r.LastError, "the lease ran out during attempt 1") {
		t.Fatalf("after the rerun the job is %s, attempt %d, %d runs, last error %q", r.State, r.Attempt, runs.Load(), r.LastError)
	}
	if !strings.Contains(w.logs.String(), "pg/jobs: a job's lease ran out") {
		t.Fatalf("the rescue was not logged:\n%s", w.logs)
	}
}

func TestTheHeartbeatKeepsAJobLongerThanItsLeaseFromASecondRun(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	o := jobs.Options{Lease: time.Second, PollEvery: 20 * time.Millisecond}
	a, b := w.client(o), w.client(o)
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
	serve(t, b) // b polls every 20ms for the whole run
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

func TestStopWaitsForARunningJobToFinish(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond})
	started := make(chan struct{})
	k := c.Kind("short", func(context.Context, jobs.Job[mail]) error {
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
	if r := get(t, c, e.ID); r.State != jobs.StateCompleted {
		t.Fatalf("after Shutdown the job is %s, want completed: Stop must wait for it", r.State)
	}
}

func TestStopPutsBackAJobThatDidNotFinishSoAnotherInstanceTakesItAtOnce(t *testing.T) {
	t.Parallel()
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
	app := serve(t, c)
	<-started
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	began := time.Now()
	servehook.Shutdown(app, sctx)
	if took := time.Since(began); took < 250*time.Millisecond || took > 5*time.Second {
		t.Fatalf("Shutdown took %v; want it to wait StopWait (300ms) for the job, cancel it and return within a second more", took)
	}
	if got, _ := cause.Load().(error); !errors.Is(got, jobs.ErrStopping) {
		t.Fatalf("the job's ctx was cancelled with %v, want ErrStopping", got)
	}
	r := get(t, c, e.ID)
	if r.State != jobs.StateAvailable || r.Attempt != 0 || r.RunAt.After(time.Now()) {
		t.Fatalf("the job left at shutdown is %s, attempt %d, due %v: it must be due now with the attempt not counted", r.State, r.Attempt, r.RunAt)
	}
	other := w.client(jobs.Options{})
	var attempt int
	other.Kind("hang", func(_ context.Context, job jobs.Job[mail]) error { attempt = job.Attempt; return nil })
	if n := work(t, other); n != 1 || attempt != 1 {
		t.Fatalf("another instance ran %d jobs at once, attempt %d; it must not wait for the minute's lease", n, attempt)
	}
}

func TestANotificationWakesTheWorkersOfAnotherInstanceAtOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	broker := func() jobs.Notifier { return newNotifier(w) }
	sender := w.client(jobs.Options{Notify: broker()})
	worker := w.client(jobs.Options{Notify: broker(), PollEvery: time.Hour})
	done := make(chan string, 4)
	h := func(_ context.Context, job jobs.Job[mail]) error { done <- job.Args.To; return nil }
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
	c := w.client(jobs.Options{})
	k := c.Kind("slow", func(ctx context.Context, job jobs.Job[mail]) error {
		<-ctx.Done()
		return ctx.Err()
	}, jobs.KindOptions{Timeout: 50 * time.Millisecond})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateAvailable || r.Attempt != 1 || !strings.Contains(r.LastError, "the attempt ran past its timeout of 50ms: context deadline exceeded") {
		t.Fatalf("the job is %s, attempt %d, %q", r.State, r.Attempt, r.LastError)
	}
}

func TestAnAttemptsTimeoutRunsOnTheTestClock(t *testing.T) {
	t.Parallel()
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

func TestAPanicInAHandlerIsAFailedAttemptLoggedWithItsStack(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("bad", func(context.Context, jobs.Job[mail]) error { panic("nil map") })
	e := enqueue(t, k, w.pool, mail{})
	if n := work(t, c); n != 1 {
		t.Fatalf("Work ran %d", n)
	}
	if r := get(t, c, e.ID); r.State != jobs.StateAvailable || r.Attempt != 1 || r.LastError != "panic: nil map" {
		t.Fatalf("the job is %s, attempt %d, %q", r.State, r.Attempt, r.LastError)
	}
	if logs := w.logs.String(); !strings.Contains(logs, "pg/jobs: panic in a job's handler") || !strings.Contains(logs, "service_test.go") {
		t.Fatalf("the panic was not logged with its stack:\n%s", logs)
	}
}

func TestArgumentsThatDoNotDecodeFailTheJobAtOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("n", func(context.Context, jobs.Job[int]) error { return nil })
	e := enqueue(t, k, w.pool, 1)
	w.pool.Exec(ctx, `UPDATE "`+w.table+`" SET args = '"text"'`)
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateFailed || !strings.Contains(r.LastError, "the arguments do not decode into int") {
		t.Fatalf("the job is %s, %q", r.State, r.LastError)
	}
}

func TestAJobOfAKindThisInstanceDoesNotKnowIsLeftForOneThatDoes(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	old, upgraded := w.client(jobs.Options{}), w.client(jobs.Options{})
	old.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	k := upgraded.Kind("export", func(context.Context, jobs.Job[mail]) error { return nil })
	e := enqueue(t, k, w.pool, mail{})
	if n := work(t, old); n != 0 {
		t.Fatalf("an instance ran %d jobs of a kind it does not know", n)
	}
	if r := get(t, old, e.ID); r.State != jobs.StateAvailable || r.Attempt != 0 {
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
	trace  observe.Trace
}

func (r *recorder) Start(ctx context.Context, job jobs.Record) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	*r.events = append(*r.events, r.name+" start "+job.Kind+fmt.Sprintf(" #%d", job.Attempt))
	r.trace, _ = observe.TraceFrom(ctx)
	return context.WithValue(ctx, r, r.name)
}

func (r *recorder) End(ctx context.Context, job jobs.Record, out jobs.Outcome) {
	r.mu.Lock()
	defer r.mu.Unlock()
	*r.events = append(*r.events, fmt.Sprintf("%s end %s %v ctx=%v", r.name, out.State, out.Err, ctx.Value(r)))
}

func TestObserversSeeEachAttemptOutermostFirstWithTheTraceOfTheRequestThatEnqueuedIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var events []string
	outer, inner := &recorder{name: "outer", events: &events}, &recorder{name: "inner", events: &events}
	c := w.client(jobs.Options{Observers: []jobs.Observer{outer, inner}})
	var inHandler observe.Trace
	k := c.Kind("send", func(ctx context.Context, job jobs.Job[mail]) error {
		inHandler, _ = observe.TraceFrom(ctx)
		if job.Attempt == 1 {
			return errors.New("first try fails")
		}
		return nil
	}, jobs.KindOptions{Backoff: func(int) time.Duration { return 0 }})

	type signup struct{ Body mail }
	app := bites.New(bites.Options{TraceContext: bites.TraceContext{On: true}})

	var reqTrace observe.Trace
	app.Public().Post("/signup", func(ctx context.Context, in signup) (bites.Created[mail], error) {
		reqTrace, _ = observe.TraceFrom(ctx)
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
	for name, tr := range map[string]observe.Trace{"the handler": inHandler, "an Observer": outer.trace} {
		if tr.ID != reqTrace.ID || tr.Parent != reqTrace.Span || tr.Span == reqTrace.Span {
			t.Errorf("%s sees trace %+v, want a child of the request's span %+v", name, tr, reqTrace)
		}
	}
	if r := must(c.List(ctx, jobs.ListOptions{})); r[0].Trace.ID != reqTrace.ID || r[0].Trace.Parent != reqTrace.Span {
		t.Fatalf("the stored trace is %+v", r[0].Trace)
	}
}

// The way an application test uses the module: a request enqueues in its transaction, Work runs the
// job at once, and the test reads what it did, with no Service and no sleep.
func TestAnApplicationTestRunsTheJobsARequestEnqueuedWithWorkAndNoSleep(t *testing.T) {
	t.Parallel()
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
		tx, err := w.pool.Begin(ctx)
		if err != nil {
			return bites.Created[mail]{}, err
		}
		defer tx.Rollback(ctx)
		if _, err := welcome.Enqueue(ctx, tx, in.Body); err != nil {
			return bites.Created[mail]{}, err
		}
		if _, err := reminder.Enqueue(ctx, tx, in.Body, jobs.EnqueueOptions{Delay: 24 * time.Hour}); err != nil {
			return bites.Created[mail]{}, err
		}
		return bites.Created[mail]{Body: in.Body, Location: "/signup/1"}, tx.Commit(ctx)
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

func TestCancelStopsAnAvailableJobAndTellsARunningOne(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond})
	running := make(chan uuid.UUID, 1)
	var cause atomic.Value
	k := c.Kind("long", func(ctx context.Context, job jobs.Job[mail]) error {
		running <- job.ID
		<-ctx.Done()
		cause.Store(context.Cause(ctx))
		return nil // what it returns after the cancel is not recorded
	})
	waiting := enqueue(t, k, w.pool, mail{}, jobs.EnqueueOptions{Delay: time.Hour})
	if err := c.Cancel(ctx, w.pool, waiting.ID); err != nil {
		t.Fatal(err)
	}
	if r := get(t, c, waiting.ID); r.State != jobs.StateCancelled || r.FinishedAt.IsZero() {
		t.Fatalf("a cancelled job is %s", r.State)
	}
	serve(t, c)
	e := enqueue(t, k, w.pool, mail{})
	<-running
	// A transactional Cancel that rolls back must not cancel the live worker's context in memory.
	rbTx, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Cancel(ctx, rbTx, e.ID); err != nil {
		t.Fatalf("Cancel in tx: %v", err)
	}
	if err := rbTx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if cause.Load() != nil {
		t.Fatalf("rolled-back transactional Cancel cancelled the running handler: %v", cause.Load())
	}
	if err := c.Cancel(ctx, w.pool, e.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the handler to see the cancel", func() bool { return cause.Load() != nil })
	if got := cause.Load().(error); !errors.Is(got, jobs.ErrLost) {
		t.Fatalf("the running job's ctx was cancelled with %v, want ErrLost", got)
	}
	waitFor(t, "the attempt to end", func() bool { return strings.Contains(w.logs.String(), "was no longer this worker's") })
	if r := get(t, c, e.ID); r.State != jobs.StateCancelled {
		t.Fatalf("the cancelled running job ended %s: its handler's nil was recorded", r.State)
	}
	if err := c.Cancel(ctx, w.pool, e.ID); !errors.Is(err, jobs.ErrFinished) {
		t.Fatalf("a second Cancel: %v, want ErrFinished", err)
	}
	if err := c.Cancel(ctx, w.pool, uuid.UUID{1}); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("Cancel of no job: %v, want ErrNotFound", err)
	}
}

func TestASecondWorkerIsRefusedWhileOneRunsAndRegistrationClosesWhenItStarts(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	serve(t, c)
	waitFor(t, "the first Worker to run", func() bool { return strings.Contains(w.logs.String(), "pg/jobs: working") })
	if err := c.Worker().Run(ctx); err == nil || !strings.Contains(err.Error(), "the Worker is already running: give Manage one Worker per Queue") {
		t.Fatalf("a second Run: %v", err)
	}
	mustPanic(t, "after start", "the Queue's Worker has started", func() {
		c.Kind("late", func(context.Context, jobs.Job[mail]) error { return nil })
	})
	mustPanic(t, "schedule after start", "the Queue's Worker has started", func() { k.Every(time.Hour, mail{}) })
}

func TestALeaseThatRunsOutOnTheLastAttemptFailsTheJobNamingWhy(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{})
	var runs atomic.Int32
	k := c.Kind("once", func(context.Context, jobs.Job[mail]) error { runs.Add(1); return nil }, jobs.KindOptions{MaxAttempts: 1})
	e := enqueue(t, k, w.pool, mail{})
	// What a worker that died during its claim leaves: running, its one attempt counted, the lease past.
	if _, err := w.pool.Exec(ctx, `UPDATE "`+w.table+`" SET state = 'running', attempt = 1, claim = gen_random_uuid(), lease_until = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if n := work(t, c); n != 0 || runs.Load() != 0 {
		t.Fatal("a job whose last attempt was spent ran again")
	}
	if r := get(t, c, e.ID); r.State != jobs.StateFailed || r.FinishedAt.IsZero() || !strings.Contains(r.LastError, "the lease ran out during attempt 1") {
		t.Fatalf("the job is %s, %q", r.State, r.LastError)
	}
}

func TestIDsMadeAtOneInstantStillSortInTheOrderTheyWereMade(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{Clock: bitetest.NewClock()})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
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
	c := w.clientOn(db, jobs.Options{})
	ran := 0
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { ran++; return nil })
	enqueue(t, k, db, mail{}, jobs.EnqueueOptions{RunAt: time.Now().Add(30 * time.Minute)})
	enqueue(t, k, db, mail{}, jobs.EnqueueOptions{RunAt: time.Now().Add(90 * time.Minute)})
	if cs := must(c.Counts(ctx)); len(cs) != 1 || cs[0].Jobs != 2 || cs[0].Due != 1 {
		t.Fatalf("Counts = %+v; want 2 available of which 1 due on the database's time", cs)
	}
	if n := work(t, c); n != 1 || ran != 1 {
		t.Fatalf("Work ran %d jobs; want the one due on the database's time", n)
	}
	held := enqueue(t, k, db, mail{}, jobs.EnqueueOptions{RunAt: time.Now().Add(90 * time.Minute)})
	if _, err := w.pool.Exec(ctx, `UPDATE "`+w.table+`" SET state = 'running', attempt = 1, claim = gen_random_uuid(), lease_until = $2 WHERE id = $1`, [16]byte(held.ID), time.Now().Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n := work(t, c); n != 1 || get(t, c, held.ID).State != jobs.StateCompleted {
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
	c := w.client(jobs.Options{Notify: failingNotifier{newNotifier(w)}, PollEvery: 20 * time.Millisecond})
	done := make(chan struct{}, 1)
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { done <- struct{}{}; return nil })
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
	c := jobs.NewWith(pool, jobs.Options{PollEvery: 20 * time.Millisecond, Log: slog.New(slog.DiscardHandler)})
	ran := make(chan string, 1)
	k := c.Kind("send", func(_ context.Context, job jobs.Job[mail]) error { ran <- job.Args.To; return nil })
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
	q := jobs.New(pool)
	if q.ComponentName() != "pgjobs" || q.Worker().ComponentName() != "pgjobs worker" {
		t.Fatalf("the default table's Queue and Worker are %q and %q", q.ComponentName(), q.Worker().ComponentName())
	}
	o := jobs.NewWith(pool, jobs.Options{Table: "mail_jobs"})
	if o.ComponentName() != "pgjobs/mail_jobs" || o.Worker().ComponentName() != "pgjobs/mail_jobs worker" {
		t.Fatalf("a named table's Queue and Worker are %q and %q", o.ComponentName(), o.Worker().ComponentName())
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
	ctx := context.Background()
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
			if _, err := w.pool.Exec(context.Background(), `DELETE FROM "`+w.table+`" WHERE id = $1`, [16]byte(job.ID)); err != nil {
				return err
			}
			return jobs.Snooze(time.Minute)
		}, "", true},
		{"a job the handler completed in its transaction and then snoozed", func(w *world, _ *jobs.Queue, job jobs.Job[mail], _ context.CancelFunc) error {
			tx, err := w.pool.Begin(ctx)
			if err != nil {
				return err
			}
			if err := job.Complete(context.Background(), tx); err != nil {
				return err
			}
			if err := tx.Commit(ctx); err != nil {
				return err
			}
			return jobs.Snooze(time.Minute)
		}, jobs.StateCompleted, false},
		{"a snooze that cannot be written", func(w *world, _ *jobs.Queue, _ jobs.Job[mail], _ context.CancelFunc) error {
			if _, err := w.pool.Exec(context.Background(), `ALTER TABLE "`+w.table+`" RENAME TO "`+w.table+`_gone"`); err != nil {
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
	t.Parallel()
	for name, atShutdown := range map[string]bool{"while the queue runs": false, "as the queue stops": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			w := newWorld(t)
			var seen outcomes
			c := w.client(jobs.Options{Observers: []jobs.Observer{&seen}})
			workCtx, stop := context.WithCancel(ctx)
			defer stop()
			k := c.Kind("send", func(_ context.Context, job jobs.Job[mail]) error {
				tx, err := w.pool.Begin(ctx)
				if err != nil {
					return err
				}
				if err := job.Complete(ctx, tx); err != nil {
					return err
				}
				if err := tx.Commit(ctx); err != nil {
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
			want := "pg/jobs: the handler completed the job with Job.Complete and then returned jobs.Snooze(1m0s): a completed job does not run again; return nil after Job.Complete, or call it only in the run that finishes the job"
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
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t)
	var seen outcomes
	c := w.client(jobs.Options{Observers: []jobs.Observer{&seen}})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error {
		if _, err := w.pool.Exec(context.Background(), `ALTER TABLE "`+w.table+`" RENAME TO "`+w.table+`_gone"`); err != nil {
			return err
		}
		return jobs.Snooze(time.Minute)
	})
	enqueue(t, k, w.pool, mail{})
	c.Work(ctx) // its error is that of the table that was taken away
	want := "pg/jobs: jobs.Snooze(1m0s) could not be recorded, so the job runs again once its lease has run out: "
	if out := seen.last; out.Err == nil || !strings.HasPrefix(out.Err.Error(), want) || errors.Unwrap(out.Err) == nil || out.Snoozed || out.State != jobs.StateRunning {
		t.Fatalf("outcome %+v, want a running job and an error that starts %q and wraps the write's", out, want)
	}
}

func TestOnFailedRunsWithAFreshBoundedContextOnTerminalRecordAndRescueFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t)

	type call struct {
		rec      jobs.Record
		err      error
		ctxErr   error
		deadline bool
	}
	var mu sync.Mutex
	var calls []call
	var shouldPanic atomic.Bool

	c := w.client(jobs.Options{
		OnFailed: func(fctx context.Context, rec jobs.Record, err error) {
			if shouldPanic.Load() {
				panic("onfailed boom")
			}
			_, hasDeadline := fctx.Deadline()
			mu.Lock()
			calls = append(calls, call{rec: rec, err: err, ctxErr: fctx.Err(), deadline: hasDeadline})
			mu.Unlock()
		},
	})

	// 1. Retries do not fire OnFailed; final attempt timeout fires OnFailed with a live bounded context.
	var tries atomic.Int32
	slow := c.Kind("slow", func(hctx context.Context, j jobs.Job[mail]) error {
		if tries.Add(1) == 1 {
			return errors.New("transient")
		}
		<-hctx.Done()
		return hctx.Err()
	}, jobs.KindOptions{
		MaxAttempts: 2,
		Timeout:     30 * time.Millisecond,
		Backoff:     func(int) time.Duration { return 0 },
	})

	e1 := enqueue(t, slow, w.pool, mail{To: "a@example.com"})
	if _, err := c.Work(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(calls) != 0 {
		t.Fatalf("OnFailed ran after non-terminal retry: %+v", calls)
	}
	mu.Unlock()

	// Second (final) attempt times out; handler ctx is DeadlineExceeded, OnFailed ctx must be live & bounded.
	if _, err := c.Work(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(calls) != 1 {
		t.Fatalf("got %d OnFailed calls, want 1", len(calls))
	}
	got := calls[0]
	mu.Unlock()
	if got.rec.ID != e1.ID || got.rec.State != jobs.StateFailed || got.rec.Kind != "slow" {
		t.Fatalf("OnFailed record = %+v", got.rec)
	}
	if got.ctxErr != nil || !got.deadline {
		t.Fatalf("OnFailed ctxErr=%v deadline=%v, want live bounded context", got.ctxErr, got.deadline)
	}
	if got.err == nil || !strings.Contains(got.err.Error(), "ran past its timeout") {
		t.Fatalf("OnFailed err = %v, want timeout error", got.err)
	}

	// 2. Rescue on final attempt fires OnFailed; rescue on non-final attempt does not.
	dummy := c.Kind("dummy", func(context.Context, jobs.Job[mail]) error { return nil }, jobs.KindOptions{MaxAttempts: 2})
	e2 := enqueue(t, dummy, w.pool, mail{To: "b@example.com"})
	e3 := enqueue(t, dummy, w.pool, mail{To: "c@example.com"}, jobs.EnqueueOptions{MaxAttempts: 1})
	// Simulate both jobs running with expired leases: e2 on attempt 1/2 (will retry), e3 on attempt 1/1 (will fail).
	if _, err := w.pool.Exec(ctx, `UPDATE "`+w.table+`" SET state = 'running', attempt = 1, lease_until = now() - interval '1 minute' WHERE id IN ($1, $2)`, [16]byte(e2.ID), [16]byte(e3.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Work(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(calls) != 2 {
		t.Fatalf("got %d OnFailed calls after rescue, want 2 (only e3)", len(calls))
	}
	gotRescue := calls[1]
	mu.Unlock()
	if gotRescue.rec.ID != e3.ID || gotRescue.rec.State != jobs.StateFailed || !strings.Contains(gotRescue.rec.LastError, "the lease ran out during attempt 1") {
		t.Fatalf("rescue OnFailed record = %+v", gotRescue.rec)
	}
	if gotRescue.err == nil || !strings.Contains(gotRescue.err.Error(), "the lease ran out during attempt 1") || gotRescue.ctxErr != nil || !gotRescue.deadline {
		t.Fatalf("rescue OnFailed err=%v ctxErr=%v deadline=%v", gotRescue.err, gotRescue.ctxErr, gotRescue.deadline)
	}

	// 3. Job.Fail inside a handler transaction also fires OnFailed once.
	inTx := c.Kind("intx", func(hctx context.Context, j jobs.Job[mail]) error {
		return pg.WithTx(hctx, w.pool, pg.TxOptions{}, func(tx pg.Tx) error {
			return j.Fail(hctx, tx, errors.New("tx terminal"))
		})
	}, jobs.KindOptions{MaxAttempts: 3})
	e4 := enqueue(t, inTx, w.pool, mail{To: "tx@example.com"})
	if _, err := c.Work(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(calls) != 3 {
		t.Fatalf("got %d OnFailed calls after Job.Fail, want 3", len(calls))
	}
	gotTx := calls[2]
	mu.Unlock()
	if gotTx.rec.ID != e4.ID || gotTx.rec.State != jobs.StateFailed || gotTx.rec.LastError != "tx terminal" {
		t.Fatalf("Job.Fail OnFailed record = %+v", gotTx.rec)
	}

	// 4. Panic in OnFailed is recovered and logged without crashing Work.
	shouldPanic.Store(true)
	boom := c.Kind("boom", func(context.Context, jobs.Job[mail]) error { return jobs.Fail(errors.New("permanent")) })
	enqueue(t, boom, w.pool, mail{To: "d@example.com"})
	if _, err := c.Work(ctx); err != nil {
		t.Fatalf("Work failed after panicking OnFailed: %v", err)
	}
	if logs := w.logs.String(); !strings.Contains(logs, "pg/jobs: panic in Options.OnFailed") {
		t.Fatalf("expected panic log for OnFailed, got:\n%s", logs)
	}
}

func TestJobCompleteWithErrorReturnClearsClaimAndRescueHasJitter(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk, Lease: time.Second})
	k := c.Kind("complete-then-err", func(hctx context.Context, j jobs.Job[mail]) error {
		if err := pg.WithTx(hctx, w.pool, pg.TxOptions{}, func(tx pg.Tx) error {
			return j.Complete(hctx, tx)
		}); err != nil {
			return err
		}
		return errors.New("after commit")
	})
	e := enqueue(t, k, w.pool, mail{To: "a@b"})
	work(t, c)
	var claim *string
	if err := w.pool.QueryRow(ctx, `SELECT claim::text FROM "`+w.table+`" WHERE id = $1`, [16]byte(e.ID)).Scan(&claim); err != nil {
		t.Fatal(err)
	}
	if claim != nil {
		t.Fatalf("claim = %q after Job.Complete + non-nil error; want NULL", *claim)
	}

	// Verify rescue backoff for attempt >= 2 applies [0%, +20%] jitter.
	k2 := c.Kind("jitter", func(context.Context, jobs.Job[mail]) error { return nil }, jobs.KindOptions{MaxAttempts: 5})
	var ids []uuid.UUID
	for range 10 {
		ej := enqueue(t, k2, w.pool, mail{To: "j@b"})
		ids = append(ids, ej.ID)
	}
	// Mark all 10 as running on attempt 4 with expired lease (base backoff = 2^3 - 1 = 7s; jitter in [7s, 8.4s]).
	now := clk.Now()
	if _, err := w.pool.Exec(ctx, `UPDATE "`+w.table+`" SET state = 'running', attempt = 4, lease_until = $1 WHERE kind = 'jitter'`, now.Add(-time.Second)); err != nil {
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

func TestClaimOnceDrainsMoreThanMaxBatchWorkersWithoutPollingStall(t *testing.T) {
	t.Parallel()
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
	deadline := time.Now().Add(5 * time.Second)
	for ran.Load() < 115 {
		if time.Now().After(deadline) {
			t.Fatalf("only %d/115 jobs ran within 5s (stalled waiting for PollEvery=30s after first 100)", ran.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSlowOnFailedDoesNotStarveHouseLoop(t *testing.T) {
	t.Parallel()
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
	if _, err := w.pool.Exec(ctx, `UPDATE "`+w.table+`" SET state = 'running', attempt = 1, lease_until = $1 WHERE id = $2`, clk.Now().Add(-time.Second), [16]byte(e.ID)); err != nil {
		t.Fatal(err)
	}
	app := serve(t, c, func(o *bites.Options) { o.Clock = clk })
	defer func() {
		close(releaseOnFailed)
		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = servehook.Shutdown(app, sctx)
	}()
	// Wait for OnFailed to block, and verify houseLoop STILL enqueues and runs the periodic job!
	select {
	case <-onFailedStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("OnFailed did not start")
	}
	waitFor(t, "periodic job to run while OnFailed is blocked", func() bool { return periodicRan.Load() >= 1 })
}

// Issue #202: the claim took every due job on a table whose statistics were taken while the queue
// was idle, so a queue of two workers ran a whole burst at once.
func TestAWorkerRunsNoMoreJobsAtOnceThanItsQueueHasWorkers(t *testing.T) {
	t.Parallel()
	for _, analyzed := range []bool{false, true} {
		for _, burst := range []int{2, 3, 300} {
			t.Run(fmt.Sprintf("analyzed=%v/burst=%d", analyzed, burst), func(t *testing.T) {
				t.Parallel()
				w := newWorld(t)
				c := w.client(jobs.Options{Queues: map[string]int{"default": 2}, PollEvery: 20 * time.Millisecond, Log: slog.New(slog.DiscardHandler)})
				var now, peak, ran atomic.Int64
				k := c.Kind("send", func(context.Context, jobs.Job[mail]) error {
					n := now.Add(1)
					for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
					}
					time.Sleep(5 * time.Millisecond)
					now.Add(-1)
					ran.Add(1)
					return nil
				})
				if analyzed {
					if _, err := w.pool.Exec(ctx, `ANALYZE "`+w.table+`"`); err != nil {
						t.Fatal(err)
					}
				}
				serve(t, c)
				tx, err := w.pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				for range burst {
					enqueue(t, k, tx, mail{To: "a@b"})
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "the burst to run", func() bool { return ran.Load() == int64(burst) })
				if p := peak.Load(); p > 2 || burst == 300 && p < 2 {
					t.Errorf("%d jobs ran at once at most, want 2: the queue has two workers", p)
				}
			})
		}
	}
}

// Issue #204: the Backoff ran outside the recover that protects the handler, so one that indexes a
// table past its end ended the process.
func TestABackoffThatPanicsIsLoggedAndTheJobWaitsTheDefaultBackoff(t *testing.T) {
	t.Parallel()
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
	if logs := w.logs.String(); !strings.Contains(logs, `level=ERROR msg="pg/jobs: panic in KindOptions.Backoff`) || !strings.Contains(logs, "index out of range [1] with length 1") || !strings.Contains(logs, "kind=flaky attempt=2") {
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
	t.Parallel()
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
			tx, err := w.pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if err := job.Fail(ctx, tx, none); err != nil {
				return err
			}
			return tx.Commit(ctx)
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
	if logs := w.logs.String(); !strings.Contains(logs, `level=ERROR msg="pg/jobs: a handler's error panicked when it was read`) || !strings.Contains(logs, "type=*jobs_test.apiError") {
		t.Errorf("the panic was not logged at Error with the type:\n%s", logs)
	}
}
