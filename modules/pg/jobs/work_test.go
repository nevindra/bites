package jobs_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/jobs"
)

// Issue #206 (twins-6): an OnFailed that calls Retry makes the job due again at once, and Work attempts
// a job at most once by one call.
func TestWorkAttemptsAJobOnceACallThoughItsOnFailedRetriesIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var c *jobs.Queue
	c = w.client(jobs.Options{OnFailed: func(ctx context.Context, job jobs.Record, _ error) {
		if err := c.Retry(ctx, w.pool, job.ID); err != nil {
			t.Error(err)
		}
	}})
	runs := 0
	k := c.Kind("fails", func(context.Context, jobs.Job[mail]) error { runs++; return errors.New("no") }, jobs.KindOptions{MaxAttempts: 1})
	e := enqueue(t, k, w.pool, mail{})
	behind := c.Kind("behind", func(context.Context, jobs.Job[mail]) error { return nil })
	enqueue(t, behind, w.pool, mail{})
	soon, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for call := 1; call <= 2; call++ {
		n, err := c.Work(soon)
		if err != nil {
			t.Fatalf("Work ended with %v after %d attempts", err, n)
		}
		if want := 3 - call; n != want || runs != call {
			t.Fatalf("call %d of Work ran %d attempts, want %d, and the job has run %d times", call, n, want, runs)
		}
		if r := get(t, c, e.ID); r.State != jobs.StateAvailable || r.Attempt != 0 {
			t.Fatalf("after Work the job OnFailed retried is %s with %d attempts counted, want available with none", r.State, r.Attempt)
		}
	}
}

func TestAJobWhoseBackoffPassesWhileWorkRunsAnotherIsNotAttemptedAgainInTheCall(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("fails", func(context.Context, jobs.Job[mail]) error { return errors.New("no") },
		jobs.KindOptions{Backoff: func(int) time.Duration { return 20 * time.Millisecond }})
	slow := c.Kind("slow", func(context.Context, jobs.Job[mail]) error { time.Sleep(200 * time.Millisecond); return nil })
	e := enqueue(t, k, w.pool, mail{})
	enqueue(t, slow, w.pool, mail{})
	if n := work(t, c); n != 2 {
		t.Fatalf("Work ran %d attempts of two jobs, want 2", n)
	}
	if r := get(t, c, e.ID); r.State != jobs.StateAvailable || r.Attempt != 1 || r.LastError != "no" {
		t.Fatalf("the job whose back-off passed is %s, attempt %d (%s), want available, its one attempt counted", r.State, r.Attempt, r.LastError)
	}
}

// longestDB records the longest list of ids a statement was given.
type longestDB struct {
	pg.DB
	most int
}

func (d *longestDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	for _, a := range args {
		if ids, ok := a.([][16]byte); ok {
			d.most = max(d.most, len(ids))
		}
	}
	return d.DB.Query(ctx, sql, args...)
}

// The time of a job in Work does not grow with the jobs the call has run: a claim is told of none that
// has ended, or that waits for its time.
func TestAClaimOfWorkIsNotGivenTheJobsItHasRun(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	db := &longestDB{DB: w.pool}
	c := w.clientOn(db, jobs.Options{})
	ok := c.Kind("ok", func(context.Context, jobs.Job[mail]) error { return nil })
	again := c.Kind("again", func(context.Context, jobs.Job[mail]) error { return errors.New("no") })
	for range 50 {
		enqueue(t, ok, w.pool, mail{})
		enqueue(t, again, w.pool, mail{})
	}
	if n := work(t, c); n != 100 {
		t.Fatalf("Work ran %d attempts, want 100", n)
	}
	if db.most != 0 {
		t.Fatalf("a claim was given %d ids to leave out, want none", db.most)
	}
}
