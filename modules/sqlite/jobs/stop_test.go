package jobs_test

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/sqlite/jobs"
)

// run runs c's Worker as the app would, and returns what stops it and says how long that took.
func run(t testing.TB, c *jobs.Queue) (stop func() time.Duration) {
	t.Helper()
	life, end := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- c.Worker().Run(life) }()
	stopped := false
	stop = func() time.Duration {
		t.Helper()
		if stopped {
			return 0
		}
		stopped = true
		began := time.Now()
		end()
		select {
		case err := <-ended:
			if err != nil {
				t.Errorf("Run returned %v", err)
			}
		case <-time.After(45 * time.Second):
			t.Fatal("Run did not return within 45 seconds of its ctx's end")
		}
		return time.Since(began)
	}
	t.Cleanup(func() { stop() })
	return stop
}

// crashed stores n jobs of k as an instance that was killed during their last attempt leaves them.
func (w *world) crashed(k *jobs.Kind[mail], n int) (ids []string) {
	w.t.Helper()
	for range n {
		ids = append(ids, enqueue(w.t, k, w.pool, mail{}, jobs.EnqueueOptions{MaxAttempts: 1, Delay: time.Hour}).ID.String())
	}
	for _, id := range ids {
		if _, err := w.pool.ExecContext(ctx, `UPDATE bites_jobs SET state = 'running', attempt = 1, claim = $1, lease_until = $2 WHERE id = $1`, id, time.Now().Add(-time.Minute)); err != nil {
			w.t.Fatal(err)
		}
	}
	return ids
}

// Issue #206 (sqlite-5): the jobs are failed in the table, so an OnFailed that a stop drops is
// never called again.
func TestStopWaitsForTheOnFailedOfTheJobsARescueFailed(t *testing.T) {
	w := newWorld(t)
	var began, ended atomic.Int32
	c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond, OnFailed: func(context.Context, jobs.Record, error) {
		began.Add(1)
		time.Sleep(100 * time.Millisecond)
		ended.Add(1)
	}})
	w.crashed(c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil }), 20)
	stop := run(t, c)
	waitFor(t, "the first OnFailed", func() bool { return began.Load() > 0 })
	stop()
	if ended.Load() != 20 {
		t.Fatalf("Run returned after %d of the 20 OnFailed calls had ended", ended.Load())
	}
}

func TestTheJobsWhoseOnFailedStopCouldNotWaitForAreLoggedWithTheirIDs(t *testing.T) {
	w := newWorld(t)
	release := make(chan struct{})
	defer close(release)
	var began atomic.Int32
	c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond, StopWait: 300 * time.Millisecond, OnFailed: func(context.Context, jobs.Record, error) {
		began.Add(1)
		<-release
	}})
	ids := w.crashed(c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil }), 10)
	stop := run(t, c)
	waitFor(t, "every worker of OnFailed to be taken", func() bool { return began.Load() == 8 })
	if took := stop(); took < 250*time.Millisecond || took > 5*time.Second {
		t.Errorf("Run returned after %v, want StopWait (300ms)", took)
	}
	log := ""
	for line := range strings.Lines(w.logs.String()) {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, "OnFailed") {
			log += line
		}
	}
	for _, id := range ids {
		if strings.Count(log, id) != 1 {
			t.Errorf("job %s, whose OnFailed did not end before Run returned, is in %d Warn lines, want 1:\n%s", id, strings.Count(log, id), log)
		}
	}
	if began.Load() != 8 {
		t.Errorf("%d OnFailed calls had begun, want no more than the 8 of before the stop", began.Load())
	}
}

// Issue #206 (sqlite-13).
func TestAStopDoesNotWaitForAClaimThatWaitsForAnotherWriter(t *testing.T) {
	w := newWorld(t)
	ran := make(chan struct{}, 1)
	c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond, StopWait: time.Second})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { ran <- struct{}{}; return nil })
	e := enqueue(t, k, w.pool, mail{}, jobs.EnqueueOptions{Delay: 200 * time.Millisecond})
	stop := run(t, c)
	time.Sleep(50 * time.Millisecond) // past the housekeeping of the start
	tx, err := w.open().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	time.Sleep(400 * time.Millisecond) // the job is due, and its claim waits
	if took := stop(); took > 3*time.Second {
		t.Errorf("Run returned after %v while another writer held the lock, want about the StopWait of 1s at most", took)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if r := get(t, c, e.ID); r.State != jobs.StateAvailable || r.Attempt != 0 || len(ran) != 0 {
		t.Fatalf("the job of the claim that was cut off is %s, attempt %d, want available with none", r.State, r.Attempt)
	}
}

// Go cannot stop a handler, so a stop leaves one that ignores its ctx and says which job it was.
func TestAJobThatIgnoresItsContextAtAStopIsLoggedAtWarnWithItsID(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{StopWait: 50 * time.Millisecond, Queues: map[string]int{jobs.DefaultQueue: 2}})
	started, finish := make(chan struct{}, 2), make(chan struct{})
	stuck := c.Kind("stuck", func(context.Context, jobs.Job[mail]) error { started <- struct{}{}; <-finish; return nil })
	good := c.Kind("good", func(ctx context.Context, _ jobs.Job[mail]) error {
		started <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	})
	s, g := enqueue(t, stuck, w.pool, mail{}), enqueue(t, good, w.pool, mail{})
	stop := run(t, c)
	<-started
	<-started
	if took := stop(); took > 10*time.Second {
		t.Errorf("the stop took %v, want StopWait (50ms), a second more and the statements", took)
	}
	var lines []string
	for line := range strings.Lines(w.logs.String()) {
		if strings.Contains(line, "a job did not return after its ctx was cancelled at shutdown") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "level=WARN") || !strings.Contains(lines[0], s.ID.String()) {
		t.Errorf("want one line at Warn with the id %s, got %q", s.ID, lines)
	}
	if a, b := get(t, c, s.ID).State, get(t, c, g.ID).State; a != jobs.StateRunning || b != jobs.StateAvailable {
		t.Errorf("the job that ignores its ctx is %s and the other %s, want running (left to its lease) and available", a, b)
	}
	close(finish)
}

// A stop that comes while a rescue is running still calls OnFailed for every job the rescue
// failed: they are failed in the table, so no one would call it again.
func TestAStopDuringARescueStillCallsOnFailedForTheJobsItFailed(t *testing.T) {
	w := newWorld(t)
	life, end := context.WithCancel(context.Background())
	defer end()
	// The stop comes on the rescue's first log line: its transaction has committed, and OnFailed
	// has not been called.
	at := &stoppingLog{Handler: slog.DiscardHandler, on: "a job's lease ran out", stop: end}
	var told atomic.Int32
	c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond, Log: slog.New(at), OnFailed: func(context.Context, jobs.Record, error) { told.Add(1) }})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	ids := w.crashed(k, 5)
	at.armed.Store(true)
	ended := make(chan error, 1)
	go func() { ended <- c.Worker().Run(life) }()
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not return")
	}
	if at.armed.Load() || told.Load() != int32(len(ids)) {
		t.Fatalf("OnFailed was called for %d of the %d jobs the rescue failed as the Worker stopped (they are failed in the table)", told.Load(), len(ids))
	}
}

// stoppingLog stops the Worker, once, on the first line holding on.
type stoppingLog struct {
	slog.Handler
	on    string
	stop  func()
	armed atomic.Bool
}

func (l *stoppingLog) Enabled(context.Context, slog.Level) bool { return true }

func (l *stoppingLog) Handle(_ context.Context, r slog.Record) error {
	if strings.Contains(r.Message, l.on) && l.armed.CompareAndSwap(true, false) {
		l.stop()
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}
