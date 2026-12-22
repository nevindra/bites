package jobs_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlite/jobs"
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
	c := w.client(jobs.Options{Clock: clk})
	var attempts atomic.Int32
	k := c.Kind("flaky", func(_ context.Context, job jobs.Job[mail]) error {
		attempts.Add(1)
		return errors.New("the mail server said no")
	}, jobs.KindOptions{MaxAttempts: 3})
	e := enqueue(t, k, w.pool, mail{})

	start := clk.Now()
	if n := work(t, c); n != 1 {
		t.Fatalf("the first Work ran %d attempts", n)
	}
	r := get(t, c, e.ID)
	if r.State != jobs.StateAvailable || r.Attempt != 1 || r.LastError != "the mail server said no" {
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
	if r.State != jobs.StateFailed || r.Attempt != 3 || r.FinishedAt.IsZero() || r.LastError != "the mail server said no" {
		t.Fatalf("after its last attempt the job is %s, attempt %d, finished %v, %q", r.State, r.Attempt, r.FinishedAt, r.LastError)
	}
	clk.Advance(time.Hour)
	if n := work(t, c); n != 0 || attempts.Load() != 3 {
		t.Fatalf("a failed job ran again (%d attempts in all)", attempts.Load())
	}
	if !strings.Contains(w.logs.String(), "sqlite/jobs: job failed for good") {
		t.Fatalf("the failure was not logged:\n%s", w.logs)
	}
}

func TestFailFailsAJobAtOnceAndSnoozeRunsItLaterWithoutCountingTheAttempt(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk})
	var runs atomic.Int32
	k := c.Kind("wait", func(_ context.Context, job jobs.Job[mail]) error {
		if runs.Add(1) == 1 {
			return jobs.Snooze(time.Minute)
		}
		return jobs.Fail(errors.New("the upload was deleted"))
	})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateAvailable || r.Attempt != 0 || !r.RunAt.Equal(clk.Now().Add(time.Minute)) {
		t.Fatalf("the snoozed job is %s, attempt %d, due %v", r.State, r.Attempt, r.RunAt)
	}
	clk.Advance(time.Minute)
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateFailed || r.Attempt != 1 || r.LastError != "the upload was deleted" {
		t.Fatalf("the failed job is %s, attempt %d, %q", r.State, r.Attempt, r.LastError)
	}
}

func TestAUniqueKeyMakesASecondEnqueueANoOpOnlyWhileTheJobIsAvailableOrRunning(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("sync", func(context.Context, jobs.Job[mail]) error { return nil })
	first := enqueue(t, k, w.pool, mail{To: "a"}, jobs.EnqueueOptions{UniqueKey: "user:7"})
	again := enqueue(t, k, w.pool, mail{To: "b"}, jobs.EnqueueOptions{UniqueKey: "user:7"})
	if first.Duplicate || !again.Duplicate || again.ID != first.ID {
		t.Fatalf("first %+v, again %+v: the second must name the first", first, again)
	}
	if n := work(t, c); n != 1 {
		t.Fatalf("Work ran %d jobs, want the one stored", n)
	}
	after := enqueue(t, k, w.pool, mail{To: "c"}, jobs.EnqueueOptions{UniqueKey: "user:7"})
	if after.Duplicate || after.ID == first.ID {
		t.Fatalf("after the job completed the key was still held: %+v", after)
	}
}

func TestPriorityAndRunTimeOrderTheJobsOfAQueue(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk})
	var order []string
	k := c.Kind("send", func(_ context.Context, job jobs.Job[mail]) error {
		order = append(order, job.Args.To)
		return nil
	})
	enqueue(t, k, w.pool, mail{To: "later"}, jobs.EnqueueOptions{Delay: time.Minute})
	enqueue(t, k, w.pool, mail{To: "low"}, jobs.EnqueueOptions{Priority: -1})
	enqueue(t, k, w.pool, mail{To: "plain"})
	enqueue(t, k, w.pool, mail{To: "high"}, jobs.EnqueueOptions{Priority: 5})
	work(t, c)
	clk.Advance(time.Minute)
	work(t, c)
	if strings.Join(order, ",") != "high,plain,low,later" {
		t.Fatalf("order %v", order)
	}
}

func TestDefaultBackoffDoublesFromOneSecondToAnHourWithAFifthOfJitter(t *testing.T) {
	for attempt, base := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 5: 16 * time.Second, 12: 2048 * time.Second, 13: time.Hour, 40: time.Hour} {
		for range 50 {
			if d := jobs.DefaultBackoff(attempt); d < base || d > base+base/5 {
				t.Fatalf("DefaultBackoff(%d) = %v, want %v to %v", attempt, d, base, base+base/5)
			}
		}
	}
}

func TestAKindsOwnBackoffReplacesTheDefault(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk})
	k := c.Kind("flaky", func(context.Context, jobs.Job[mail]) error { return errors.New("no") },
		jobs.KindOptions{Backoff: func(attempt int) time.Duration { return time.Duration(attempt) * 10 * time.Minute }})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); !r.RunAt.Equal(clk.Now().Add(10 * time.Minute)) {
		t.Fatalf("run at %v, want ten minutes after %v", r.RunAt, clk.Now())
	}
}

func TestANegativeSnoozeIsAFailedAttemptNamingTheMistake(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("s", func(context.Context, jobs.Job[mail]) error { return jobs.Snooze(-time.Second) })
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.Attempt != 1 || !strings.Contains(r.LastError, "sqlite/jobs.Snooze(-1s): a snooze is a time to wait") {
		t.Fatalf("attempt %d, error %q", r.Attempt, r.LastError)
	}
}
