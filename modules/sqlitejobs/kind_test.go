package sqlitejobs_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlitejobs"
)

func within(t *testing.T, what string, got, lo, hi time.Time) {
	t.Helper()
	if got.Before(lo) || got.After(hi) {
		t.Fatalf("%s is %v, want between %v and %v", what, got, lo, hi)
	}
}

func TestAFailingJobIsRetriedWithBackoffAndFailedAfterItsMaxAttempts(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(sqlitejobs.Options{Clock: clk})
	var attempts atomic.Int32
	k := c.Kind("flaky", func(_ context.Context, job sqlitejobs.Job[mail]) error {
		attempts.Add(1)
		return errors.New("the mail server said no")
	}, sqlitejobs.KindOptions{MaxAttempts: 3})
	e := enqueue(t, k, w.pool, mail{})

	start := clk.Now()
	if n := work(t, c); n != 1 {
		t.Fatalf("the first Work ran %d attempts", n)
	}
	r := get(t, c, e.ID)
	if r.State != sqlitejobs.StateAvailable || r.Attempt != 1 || r.LastError != "the mail server said no" {
		t.Fatalf("after attempt 1 the job is %s, attempt %d, %q", r.State, r.Attempt, r.LastError)
	}
	within(t, "the second attempt's time", r.RunAt, start.Add(time.Second), start.Add(1200*time.Millisecond))
	if n := work(t, c); n != 0 {
		t.Fatal("the job ran again before its back-off ended")
	}
	clk.Advance(1200 * time.Millisecond)
	if n := work(t, c); n != 1 {
		t.Fatalf("after the back-off Work ran %d attempts", n)
	}
	r = get(t, c, e.ID)
	within(t, "the third attempt's time", r.RunAt, clk.Now().Add(2*time.Second), clk.Now().Add(2400*time.Millisecond))
	clk.Advance(2400 * time.Millisecond)
	if n := work(t, c); n != 1 {
		t.Fatalf("after the second back-off Work ran %d attempts", n)
	}
	r = get(t, c, e.ID)
	if r.State != sqlitejobs.StateFailed || r.Attempt != 3 || r.FinishedAt.IsZero() || r.LastError != "the mail server said no" {
		t.Fatalf("after its last attempt the job is %s, attempt %d, finished %v, %q", r.State, r.Attempt, r.FinishedAt, r.LastError)
	}
	clk.Advance(time.Hour)
	if n := work(t, c); n != 0 || attempts.Load() != 3 {
		t.Fatalf("a failed job ran again (%d attempts in all)", attempts.Load())
	}
	if !strings.Contains(w.logs.String(), "sqlitejobs: job failed for good") {
		t.Fatalf("the failure was not logged:\n%s", w.logs)
	}
}

func TestFailFailsAJobAtOnceAndSnoozeRunsItLaterWithoutCountingTheAttempt(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(sqlitejobs.Options{Clock: clk})
	var runs atomic.Int32
	k := c.Kind("wait", func(_ context.Context, job sqlitejobs.Job[mail]) error {
		if runs.Add(1) == 1 {
			return sqlitejobs.Snooze(time.Minute)
		}
		return sqlitejobs.Fail(errors.New("the upload was deleted"))
	})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != sqlitejobs.StateAvailable || r.Attempt != 0 || !r.RunAt.Equal(clk.Now().Add(time.Minute)) {
		t.Fatalf("the snoozed job is %s, attempt %d, due %v", r.State, r.Attempt, r.RunAt)
	}
	clk.Advance(time.Minute)
	work(t, c)
	if r := get(t, c, e.ID); r.State != sqlitejobs.StateFailed || r.Attempt != 1 || r.LastError != "the upload was deleted" {
		t.Fatalf("the failed job is %s, attempt %d, %q", r.State, r.Attempt, r.LastError)
	}
}

func TestAUniqueKeyMakesASecondEnqueueANoOpOnlyWhileTheJobIsAvailableOrRunning(t *testing.T) {
	w := newWorld(t)
	c := w.client(sqlitejobs.Options{})
	k := c.Kind("sync", func(context.Context, sqlitejobs.Job[mail]) error { return nil })
	first := enqueue(t, k, w.pool, mail{To: "a"}, sqlitejobs.EnqueueOptions{UniqueKey: "user:7"})
	again := enqueue(t, k, w.pool, mail{To: "b"}, sqlitejobs.EnqueueOptions{UniqueKey: "user:7"})
	if first.Duplicate || !again.Duplicate || again.ID != first.ID {
		t.Fatalf("first %+v, again %+v: the second must name the first", first, again)
	}
	if n := work(t, c); n != 1 {
		t.Fatalf("Work ran %d jobs, want the one stored", n)
	}
	after := enqueue(t, k, w.pool, mail{To: "c"}, sqlitejobs.EnqueueOptions{UniqueKey: "user:7"})
	if after.Duplicate || after.ID == first.ID {
		t.Fatalf("after the job completed the key was still held: %+v", after)
	}
}

func TestPriorityAndRunTimeOrderTheJobsOfAQueue(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(sqlitejobs.Options{Clock: clk})
	var order []string
	k := c.Kind("send", func(_ context.Context, job sqlitejobs.Job[mail]) error {
		order = append(order, job.Args.To)
		return nil
	})
	enqueue(t, k, w.pool, mail{To: "later"}, sqlitejobs.EnqueueOptions{Delay: time.Minute})
	enqueue(t, k, w.pool, mail{To: "low"}, sqlitejobs.EnqueueOptions{Priority: -1})
	enqueue(t, k, w.pool, mail{To: "plain"})
	enqueue(t, k, w.pool, mail{To: "high"}, sqlitejobs.EnqueueOptions{Priority: 5})
	work(t, c)
	clk.Advance(time.Minute)
	work(t, c)
	if strings.Join(order, ",") != "high,plain,low,later" {
		t.Fatalf("order %v", order)
	}
}
