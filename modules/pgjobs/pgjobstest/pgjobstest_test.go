package pgjobstest_test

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

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pgjobs"
	"github.com/nevindra/bites/modules/pgjobs/pgjobstest"
)

var tableSeq atomic.Int32

type world struct {
	c     *pgjobs.Client
	pool  *pgxpool.Pool
	table string
}

// newWorld is a Client on a table of this test's own, created from its Migrations and dropped at
// the test's end. The test is skipped, saying why, without BITES_PG_URL.
func newWorld(t *testing.T, clk *bitetest.Clock) world {
	t.Helper()
	url := os.Getenv("BITES_PG_URL")
	if url == "" {
		t.Skip("BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	table := fmt.Sprintf("t_jobstest_%d_%d", os.Getpid(), tableSeq.Add(1))
	c := pgjobs.New(pgjobs.Options{Pool: pool, Table: table, Clock: clk})
	for _, m := range c.Migrations().Migrations {
		if _, err := pool.Exec(context.Background(), m.SQL); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), `DROP TABLE IF EXISTS "`+table+`", "`+table+`_periodic", "`+table+`_queues"`)
		pool.Close()
	})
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
	k := pgjobs.Register(w.c, "welcome-mail", func(context.Context, pgjobs.Job[welcome]) error { return nil })
	other := pgjobs.Register(w.c, "other", func(context.Context, pgjobs.Job[welcome]) error { return nil })
	if got := pgjobstest.Enqueued(t, w.c, k); len(got) != 0 {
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
	got := pgjobstest.Enqueued(t, w.c, k)
	if len(got) != 2 || got[0].Args.Email != "ada@x" || got[1].Args.Email != "bob@x" || got[0].Record.Kind != "welcome-mail" {
		t.Fatalf("Enqueued = %+v; want ada then bob, only of the kind", got)
	}
	pgjobstest.RunDue(t, w.c)
	if got := pgjobstest.Enqueued(t, w.c, k); len(got) != 2 || got[0].Record.State != pgjobs.StateCompleted {
		t.Fatalf("after the run Enqueued = %+v; want both jobs still, completed", got)
	}
}

func TestRunDueRunsTheDueJobsAndReachesADelayWhenTheClockIsAdvanced(t *testing.T) {
	t.Parallel()
	clk := bitetest.NewClock()
	w := newWorld(t, clk)
	var sent []string
	k := pgjobs.Register(w.c, "welcome-mail", func(_ context.Context, job pgjobs.Job[welcome]) error {
		sent = append(sent, job.Args.Email)
		return nil
	})
	k.Enqueue(t.Context(), w.pool, welcome{Email: "now"})
	k.Enqueue(t.Context(), w.pool, welcome{Email: "later"}, pgjobs.EnqueueOptions{Delay: time.Hour})
	if n := pgjobstest.RunDue(t, w.c); n != 1 || len(sent) != 1 || sent[0] != "now" {
		t.Fatalf("RunDue = %d, sent %v; want the one due job", n, sent)
	}
	clk.Advance(time.Hour)
	if n := pgjobstest.RunDue(t, w.c); n != 1 || len(sent) != 2 || sent[1] != "later" {
		t.Fatalf("an hour later RunDue = %d, sent %v; want the delayed job", n, sent)
	}
	if n := pgjobstest.RunDue(t, w.c); n != 0 {
		t.Fatalf("with nothing due RunDue = %d", n)
	}
}

func TestRunDueFailsTheTestNamingAJobWhoseHandlerReturnedAnError(t *testing.T) {
	t.Parallel()
	w := newWorld(t, bitetest.NewClock())
	k := pgjobs.Register(w.c, "welcome-mail", func(context.Context, pgjobs.Job[welcome]) error { return errors.New("smtp refused") })
	k.Enqueue(t.Context(), w.pool, welcome{Email: "a@b"})
	mustContain(t, failure(t, func(tb testing.TB) { pgjobstest.RunDue(tb, w.c) }), "welcome-mail", "smtp refused", "attempt 1", "Client.Work")
	// The test that expects a failure uses Work, which does not fail it.
	if n, err := w.c.Work(t.Context()); err != nil || n != 0 {
		t.Fatalf("Work = %d, %v; the failed job is waiting for its back-off", n, err)
	}
}

func TestRunDueFailsTheTestNamingAJobThatFailedForGoodOrPanicked(t *testing.T) {
	t.Parallel()
	w := newWorld(t, bitetest.NewClock())
	fail := pgjobs.Register(w.c, "fails", func(context.Context, pgjobs.Job[welcome]) error { return pgjobs.Fail(errors.New("no retry")) })
	boom := pgjobs.Register(w.c, "boom", func(context.Context, pgjobs.Job[welcome]) error { panic("kaput") })
	fail.Enqueue(t.Context(), w.pool, welcome{})
	boom.Enqueue(t.Context(), w.pool, welcome{})
	mustContain(t, failure(t, func(tb testing.TB) { pgjobstest.RunDue(tb, w.c) }), "2 job(s)", "no retry", "kaput", "failed")
}

func TestRunDueDoesNotFailForAJobThatSucceedsAfterAnEarlierFailedAttempt(t *testing.T) {
	t.Parallel()
	clk := bitetest.NewClock()
	w := newWorld(t, clk)
	var calls int
	k := pgjobs.Register(w.c, "flaky", func(context.Context, pgjobs.Job[welcome]) error {
		calls++
		if calls == 1 {
			return errors.New("first time no")
		}
		return nil
	})
	k.Enqueue(t.Context(), w.pool, welcome{})
	w.c.Work(t.Context()) // the failing attempt, run by a test that expects it
	clk.Advance(time.Hour)
	if n := pgjobstest.RunDue(t, w.c); n != 1 {
		t.Fatalf("RunDue = %d, want the retry that succeeds", n)
	}
}

func TestEnqueuedFailsTheTestSayingWhatIsWrongWhenTheStoredArgsDoNotDecode(t *testing.T) {
	t.Parallel()
	w := newWorld(t, bitetest.NewClock())
	k := pgjobs.Register(w.c, "welcome-mail", func(context.Context, pgjobs.Job[welcome]) error { return nil })
	if _, err := k.Enqueue(t.Context(), w.pool, welcome{Email: "a@b"}); err != nil {
		t.Fatal(err)
	}
	// The kind's arguments changed since the job was stored: the email became a number.
	type changed struct {
		Email int `json:"email"`
	}
	c2 := pgjobs.New(pgjobs.Options{Pool: w.pool, Table: w.table})
	k2 := pgjobs.Register(c2, "welcome-mail", func(context.Context, pgjobs.Job[changed]) error { return nil })
	mustContain(t, failure(t, func(tb testing.TB) { pgjobstest.Enqueued(tb, c2, k2) }), "welcome-mail", "do not decode", "a@b")
}

// The way an application test uses the package: a request enqueues, the test reads the typed
// arguments, runs the job and looks at what it did.
func TestAHandlerTestAssertsWhatARequestEnqueuedThenRunsItAndSeesItsEffect(t *testing.T) {
	t.Parallel()
	w := newWorld(t, bitetest.NewClock())
	var sent []string
	k := pgjobs.Register(w.c, "welcome-mail", func(_ context.Context, job pgjobs.Job[welcome]) error {
		sent = append(sent, job.Args.Email)
		return nil
	})
	type signup struct{ Body welcome }
	app := bites.New()
	app.Public()
	app.Post("/signup", func(ctx context.Context, in signup) (bites.Created[welcome], error) {
		_, err := k.Enqueue(ctx, w.pool, in.Body)
		return bites.Created[welcome]{Body: in.Body}, err
	})
	srv := bitetest.Start(t, app)
	if resp := srv.Do(bitetest.Request{Method: "POST", Target: "/signup", JSON: welcome{Email: "ada@x"}}); resp.Status != 201 {
		t.Fatalf("POST /signup: %d %s", resp.Status, resp.Body)
	}
	if got := pgjobstest.Enqueued(t, w.c, k); len(got) != 1 || got[0].Args.Email != "ada@x" || len(sent) != 0 {
		t.Fatalf("Enqueued = %+v, sent %v; want the job waiting, not yet run", got, sent)
	}
	if n := pgjobstest.RunDue(t, w.c); n != 1 || len(sent) != 1 || sent[0] != "ada@x" {
		t.Fatalf("RunDue = %d, sent %v", n, sent)
	}
}

func TestATableThatWasNeverMigratedFailsTheTestSayingToRunTheMigrations(t *testing.T) {
	t.Parallel()
	w := newWorld(t, bitetest.NewClock())
	bare := pgjobs.New(pgjobs.Options{Pool: w.pool, Table: "t_jobstest_never_migrated"})
	k := pgjobs.Register(bare, "welcome-mail", func(context.Context, pgjobs.Job[welcome]) error { return nil })
	mustContain(t, failure(t, func(tb testing.TB) { pgjobstest.Enqueued(tb, bare, k) }), "Migrations")
	mustContain(t, failure(t, func(tb testing.TB) { pgjobstest.RunDue(tb, bare) }), "Migrations")
}
