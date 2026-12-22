package jobstest_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/jobs"
	"github.com/nevindra/bites/modules/pg/jobs/jobstest"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

var tableSeq atomic.Int32

type world struct {
	c     *jobs.Queue
	pool  *pg.Pool
	table string
}

// newWorld is a Queue on a pool and a schema of this test's own (pgtest.Open), its tables made from
// its Migrations. The test is skipped, saying why, without BITES_PG_URL.
func newWorld(t *testing.T, clk *bitetest.Clock) world {
	t.Helper()
	pool := pgtest.Open(t)
	table := fmt.Sprintf("t_jobstest_%d_%d", os.Getpid(), tableSeq.Add(1))
	c := jobs.NewWith(pool, jobs.Options{Table: table, Clock: clk})
	pgtest.Migrate(t, pool, c.Migrations())
	return world{c: c, pool: pool, table: table}
}

type welcome struct {
	Email string `json:"email"`
}

// recorder is a testing.TB whose Fatalf ends the goroutine it runs in, as a real one does, and
// keeps what it said, so a test can show a helper failing without failing itself.
type recorder struct {
	testing.TB
	mu  sync.Mutex
	msg string
}

func (r *recorder) Helper() {}

func (r *recorder) Fatalf(format string, args ...any) {
	r.mu.Lock()
	r.msg = fmt.Sprintf(format, args...)
	r.mu.Unlock()
	runtime.Goexit()
}

// failure runs f against a recorder and returns what it said, or "" when it did not fail.
func failure(t *testing.T, f func(tb testing.TB)) string {
	t.Helper()
	r := &recorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f(r)
	}()
	<-done
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.msg
}

func mustContain(t *testing.T, msg string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(msg, want) {
			t.Fatalf("the failure %q does not name %q", msg, want)
		}
	}
}

func TestEnqueuedListsTheJobsOfAKindOldestFirstWithTheirTypedArgsWhateverTheirState(t *testing.T) {
	t.Parallel()
	w := newWorld(t, bitetest.NewClock())
	k := w.c.Kind("welcome-mail", func(context.Context, jobs.Job[welcome]) error { return nil })
	other := w.c.Kind("other", func(context.Context, jobs.Job[welcome]) error { return nil })
	if got := jobstest.Enqueued(t, w.c, k); len(got) != 0 {
		t.Fatalf("an empty table listed %d jobs", len(got))
	}
	for _, e := range []string{"ada@x", "bob@x"} {
		if _, err := k.Enqueue(t.Context(), w.pool, welcome{Email: e}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := other.Enqueue(t.Context(), w.pool, welcome{Email: "not@this"}); err != nil {
		t.Fatal(err)
	}
	got := jobstest.Enqueued(t, w.c, k)
	if len(got) != 2 || got[0].Args.Email != "ada@x" || got[1].Args.Email != "bob@x" || got[0].Record.Kind != "welcome-mail" {
		t.Fatalf("Enqueued = %+v; want ada then bob, only of the kind", got)
	}
	jobstest.RunDue(t, w.c)
	if got := jobstest.Enqueued(t, w.c, k); len(got) != 2 || got[0].Record.State != jobs.StateCompleted {
		t.Fatalf("after the run Enqueued = %+v; want both jobs still, completed", got)
	}
}

func TestRunDueRunsTheDueJobsAndReachesADelayWhenTheClockIsAdvanced(t *testing.T) {
	t.Parallel()
	clk := bitetest.NewClock()
	w := newWorld(t, clk)
	var sent []string
	k := w.c.Kind("welcome-mail", func(_ context.Context, job jobs.Job[welcome]) error {
		sent = append(sent, job.Args.Email)
		return nil
	})
	k.Enqueue(t.Context(), w.pool, welcome{Email: "now"})
	k.Enqueue(t.Context(), w.pool, welcome{Email: "later"}, jobs.EnqueueOptions{Delay: time.Hour})
	if n := jobstest.RunDue(t, w.c); n != 1 || len(sent) != 1 || sent[0] != "now" {
		t.Fatalf("RunDue = %d, sent %v; want the one due job", n, sent)
	}
	clk.Advance(time.Hour)
	if n := jobstest.RunDue(t, w.c); n != 1 || len(sent) != 2 || sent[1] != "later" {
		t.Fatalf("an hour later RunDue = %d, sent %v; want the delayed job", n, sent)
	}
	if n := jobstest.RunDue(t, w.c); n != 0 {
		t.Fatalf("with nothing due RunDue = %d", n)
	}
}

func TestRunDueFailsTheTestNamingAJobWhoseHandlerReturnedAnError(t *testing.T) {
	t.Parallel()
	w := newWorld(t, bitetest.NewClock())
	k := w.c.Kind("welcome-mail", func(context.Context, jobs.Job[welcome]) error { return errors.New("smtp refused") })
	k.Enqueue(t.Context(), w.pool, welcome{Email: "a@b"})
	mustContain(t, failure(t, func(tb testing.TB) { jobstest.RunDue(tb, w.c) }), "welcome-mail", "smtp refused", "attempt 1", "Queue.Work")
	// The test that expects a failure uses Work, which does not fail it.
	if n, err := w.c.Work(t.Context()); err != nil || n != 0 {
		t.Fatalf("Work = %d, %v; the failed job is waiting for its back-off", n, err)
	}
}

func TestRunDueFailsTheTestNamingAJobThatFailedForGoodOrPanicked(t *testing.T) {
	t.Parallel()
	w := newWorld(t, bitetest.NewClock())
	fail := w.c.Kind("fails", func(context.Context, jobs.Job[welcome]) error { return jobs.Fail(errors.New("no retry")) })
	boom := w.c.Kind("boom", func(context.Context, jobs.Job[welcome]) error { panic("kaput") })
	fail.Enqueue(t.Context(), w.pool, welcome{})
	boom.Enqueue(t.Context(), w.pool, welcome{})
	mustContain(t, failure(t, func(tb testing.TB) { jobstest.RunDue(tb, w.c) }), "2 job(s)", "no retry", "kaput", "failed")
}

func TestRunDueDoesNotFailForAJobThatSucceedsAfterAnEarlierFailedAttempt(t *testing.T) {
	t.Parallel()
	clk := bitetest.NewClock()
	w := newWorld(t, clk)
	var calls int
	k := w.c.Kind("flaky", func(context.Context, jobs.Job[welcome]) error {
		calls++
		if calls == 1 {
			return errors.New("first time no")
		}
		return nil
	})
	k.Enqueue(t.Context(), w.pool, welcome{})
	w.c.Work(t.Context()) // the failing attempt, run by a test that expects it
	clk.Advance(time.Hour)
	if n := jobstest.RunDue(t, w.c); n != 1 {
		t.Fatalf("RunDue = %d, want the retry that succeeds", n)
	}
}

func TestEnqueuedDecodesTheArgumentsAsTheQueueDoes(t *testing.T) {
	t.Parallel()
	w := newWorld(t, bitetest.NewClock())
	// encoding/json/v2 writes a byte array as base64, which encoding/json does not read back.
	type file struct {
		Sum [4]byte `json:"sum"`
	}
	var ran file
	k := w.c.Kind("check-file", func(_ context.Context, j jobs.Job[file]) error { ran = j.Args; return nil })
	want := file{Sum: [4]byte{1, 2, 3, 4}}
	if _, err := k.Enqueue(t.Context(), w.pool, want); err != nil {
		t.Fatal(err)
	}
	got := jobstest.Enqueued(t, w.c, k)
	jobstest.RunDue(t, w.c)
	if len(got) != 1 || got[0].Args != want || ran != want {
		t.Fatalf("Enqueued read %+v and the handler %+v, want %+v", got, ran, want)
	}
}

func TestEnqueuedFailsTheTestSayingWhatIsWrongWhenTheStoredArgsDoNotDecode(t *testing.T) {
	t.Parallel()
	w := newWorld(t, bitetest.NewClock())
	k := w.c.Kind("welcome-mail", func(context.Context, jobs.Job[welcome]) error { return nil })
	if _, err := k.Enqueue(t.Context(), w.pool, welcome{Email: "a@b"}); err != nil {
		t.Fatal(err)
	}
	// The kind's arguments changed since the job was stored: the email became a number.
	type changed struct {
		Email int `json:"email"`
	}
	c2 := jobs.NewWith(w.pool, jobs.Options{Table: w.table})
	k2 := c2.Kind("welcome-mail", func(context.Context, jobs.Job[changed]) error { return nil })
	mustContain(t, failure(t, func(tb testing.TB) { jobstest.Enqueued(tb, c2, k2) }), "welcome-mail", "do not decode", "a@b")
}

// The way an application test uses the package: a request enqueues, the test reads the typed
// arguments, runs the job and looks at what it did.
func TestAHandlerTestAssertsWhatARequestEnqueuedThenRunsItAndSeesItsEffect(t *testing.T) {
	t.Parallel()
	w := newWorld(t, bitetest.NewClock())
	var sent []string
	k := w.c.Kind("welcome-mail", func(_ context.Context, job jobs.Job[welcome]) error {
		sent = append(sent, job.Args.Email)
		return nil
	})
	type signup struct{ Body welcome }
	app := bites.New()

	app.Public().Post("/signup", func(ctx context.Context, in signup) (bites.Created[welcome], error) {
		_, err := k.Enqueue(ctx, w.pool, in.Body)
		return bites.Created[welcome]{Body: in.Body, Location: "/signup/1"}, err
	})
	srv := bitetest.New(t, app)
	if resp := srv.Do(bitetest.Request{Method: "POST", Target: "/signup", JSON: welcome{Email: "ada@x"}}); resp.Status != 201 {
		t.Fatalf("POST /signup: %d %s", resp.Status, resp.Body)
	}
	if got := jobstest.Enqueued(t, w.c, k); len(got) != 1 || got[0].Args.Email != "ada@x" || len(sent) != 0 {
		t.Fatalf("Enqueued = %+v, sent %v; want the job waiting, not yet run", got, sent)
	}
	if n := jobstest.RunDue(t, w.c); n != 1 || len(sent) != 1 || sent[0] != "ada@x" {
		t.Fatalf("RunDue = %d, sent %v", n, sent)
	}
}

func TestATableThatWasNeverMigratedFailsTheTestSayingToRunTheMigrations(t *testing.T) {
	t.Parallel()
	w := newWorld(t, bitetest.NewClock())
	bare := jobs.NewWith(w.pool, jobs.Options{Table: "t_jobstest_never_migrated"})
	k := bare.Kind("welcome-mail", func(context.Context, jobs.Job[welcome]) error { return nil })
	mustContain(t, failure(t, func(tb testing.TB) { jobstest.Enqueued(tb, bare, k) }), "Migrations")
	mustContain(t, failure(t, func(tb testing.TB) { jobstest.RunDue(tb, bare) }), "Migrations")
}

func TestPauseAndRescueExerciseLostLeaseFencingEndToEndAgainstPostgres(t *testing.T) {
	t.Parallel()
	pool := pgtest.Open(t)
	clk := bitetest.NewClock()
	table := fmt.Sprintf("t_jobstest_%d_%d", os.Getpid(), tableSeq.Add(1))
	pause := jobstest.NewPause("send", 1)
	t.Cleanup(pause.Release)

	c := jobs.NewWith(pool, jobs.Options{
		Table:     table,
		Clock:     clk,
		Lease:     time.Second,
		Observers: []jobs.Observer{pause},
	})
	pgtest.Migrate(t, pool, c.Migrations())
	if _, err := pool.Exec(t.Context(), `CREATE TABLE domain_writes (job_id uuid NOT NULL, attempt int NOT NULL)`); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var errs []error
	// Unmodified production-style handler using Fence + Complete in a transaction.
	k := c.Kind("send", func(ctx context.Context, job jobs.Job[welcome]) error {
		err := pg.WithTx(ctx, pool, pg.TxOptions{}, func(tx pg.Tx) error {
			if err := job.Fence(ctx, tx); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO domain_writes (job_id, attempt) VALUES ($1, $2)`, job.ID.String(), job.Attempt); err != nil {
				return err
			}
			return job.Complete(ctx, tx)
		})
		mu.Lock()
		errs = append(errs, err)
		mu.Unlock()
		return err
	}, jobs.KindOptions{MaxAttempts: 2})

	e, err := k.Enqueue(t.Context(), pool, welcome{Email: "ada@x"})
	if err != nil {
		t.Fatal(err)
	}

	// Run A claims attempt 1 and pauses right before the handler runs.
	doneA := make(chan error, 1)
	go func() {
		_, err := c.Work(t.Context())
		doneA <- err
	}()
	rec := pause.Wait(t)
	if rec.ID != e.ID || rec.Attempt != 1 {
		t.Fatalf("paused record = %+v, want %s attempt 1", rec, e.ID)
	}

	// Lease expires -> Rescue returns it to available without running it yet.
	clk.Advance(2 * time.Second)
	if rescued := jobstest.Rescue(t, c); rescued != 1 {
		t.Fatalf("Rescue = %d, want 1", rescued)
	}
	got, err := c.Get(t.Context(), e.ID)
	if err != nil || got.State != jobs.StateAvailable {
		t.Fatalf("after Rescue: state=%s err=%v, want available", got.State, err)
	}

	// Run B claims attempt 2, fences, writes, and completes.
	if n := jobstest.RunDue(t, c); n != 1 {
		t.Fatalf("RunDue = %d, want 1", n)
	}

	// Resume Run A: its stale claim hits real ErrLost from Postgres.
	pause.Release()
	if err := <-doneA; err != nil {
		t.Fatalf("run A Work = %v", err)
	}

	mu.Lock()
	if len(errs) != 2 || errs[0] != nil || !errors.Is(errs[1], jobs.ErrLost) {
		t.Fatalf("handler errors = %v, want [nil, ErrLost]", errs)
	}
	mu.Unlock()

	var attempts []int
	rows, err := pool.Query(t.Context(), `SELECT attempt FROM domain_writes`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var a int
		if err := rows.Scan(&a); err != nil {
			t.Fatal(err)
		}
		attempts = append(attempts, a)
	}
	if len(attempts) != 1 || attempts[0] != 2 {
		t.Fatalf("domain_writes attempts = %v, want [2]", attempts)
	}
}

func TestNewPauseRefusesNegativeAttemptNamingTheLine(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		if r == nil || !strings.Contains(fmt.Sprint(r), "jobstest_test.go:") {
			t.Fatalf("recover = %v, want panic naming jobstest_test.go", r)
		}
	}()
	jobstest.NewPause("send", -1)
}
