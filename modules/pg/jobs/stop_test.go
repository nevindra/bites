package jobs_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/jobs"
	"github.com/nevindra/bites/modules/pg/notify"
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
	if _, err := w.pool.Exec(ctx, `UPDATE `+w.table+` SET state = 'running', attempt = 1, claim = gen_random_uuid(), lease_until = now() - interval '1 minute' WHERE id = ANY($1::uuid[])`, ids); err != nil {
		w.t.Fatal(err)
	}
	return ids
}

// Issue #206 (pgjobs-11): the jobs are failed in the table, so an OnFailed that a stop drops is
// never called again.
func TestStopWaitsForTheOnFailedOfTheJobsARescueFailed(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

// stoppingDB stops the Worker once Postgres has run a rescue and before its rows are read.
type stoppingDB struct {
	pg.DB
	rescue string
	armed  atomic.Bool
	stop   func()
}

func (d *stoppingDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := d.DB.Query(ctx, sql, args...)
	if strings.Contains(sql, d.rescue) && d.armed.CompareAndSwap(true, false) {
		d.stop()
		time.Sleep(100 * time.Millisecond)
	}
	return rows, err
}

func TestAStopDuringARescueStillCallsOnFailedForTheJobsItFailed(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	db := &stoppingDB{DB: w.pool, rescue: "the lease ran out during attempt"}
	var told atomic.Int32
	c := w.clientOn(db, jobs.Options{PollEvery: 20 * time.Millisecond, OnFailed: func(context.Context, jobs.Record, error) { told.Add(1) }})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	life, end := context.WithCancel(context.Background())
	defer end()
	db.stop = end
	ids := w.crashed(k, 5)
	db.armed.Store(true)
	ended := make(chan error, 1)
	go func() { ended <- c.Worker().Run(life) }()
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not return")
	}
	if db.armed.Load() || told.Load() != int32(len(ids)) {
		t.Fatalf("OnFailed was called for %d of the %d jobs the rescue failed as the Worker stopped (they are failed in the table)", told.Load(), len(ids))
	}
}

// Issue #206 (pgjobs-9): given to Manage after the Worker, the Broker stops first, and a job still
// running that enqueues in its transaction keeps its writes.
func TestAJobThatEnqueuesInItsTransactionAfterTheBrokerStoppedIsStoredAndCompletes(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := notify.New(notify.Options{URL: bites.NewSecret(pgURL(t)), Pool: w.pool, Channel: "ch" + w.table})
	c := w.client(jobs.Options{Notify: b, PollEvery: 20 * time.Millisecond})
	started, goOn := make(chan struct{}), make(chan struct{})
	var next *jobs.Kind[mail]
	var stored jobs.Enqueued
	k := c.Kind("first", func(ctx context.Context, _ jobs.Job[mail]) error {
		close(started)
		<-goOn
		return pg.WithTx(ctx, w.pool, pg.TxOptions{}, func(tx pg.Tx) (err error) {
			stored, err = next.Enqueue(ctx, tx, mail{})
			return err
		})
	}, jobs.KindOptions{MaxAttempts: 1})
	next = c.Kind("next", func(context.Context, jobs.Job[mail]) error { return nil })
	life, end := context.WithCancel(context.Background())
	brokerEnded := make(chan error, 1)
	go func() { brokerEnded <- b.Run(life) }()
	waitFor(t, "the broker to listen", b.Ready)
	stop := run(t, c)
	e := enqueue(t, k, w.pool, mail{})
	<-started
	end()
	<-brokerEnded
	close(goOn)
	waitFor(t, "the job to end", func() bool { return get(t, c, e.ID).State != jobs.StateRunning })
	stop()
	if r := get(t, c, e.ID); r.State != jobs.StateCompleted {
		t.Fatalf("the job is %s (%s), want completed: a closed Broker costs a wake-up, not the job", r.State, r.LastError)
	}
	get(t, c, stored.ID)
	if logs := w.logs.String(); !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "the wake-up was not sent") {
		t.Errorf("nothing says the wake-up was not sent:\n%s", logs)
	}
}

// refusingNotifier is a broker whose PublishTx fails after it used the transaction.
type refusingNotifier struct{ *pgNotifier }

func (refusingNotifier) PublishTx(ctx context.Context, tx notify.Execer, _ string, _ []byte) error {
	_, err := tx.Exec(ctx, "SELECT no_such_function()")
	return err
}

func TestAWakeUpThatFailsInTheTransactionIsAnErrorThatSaysToRollItBack(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{Notify: refusingNotifier{newNotifier(w)}})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := k.Enqueue(ctx, tx, mail{}); err == nil || !strings.Contains(err.Error(), "roll it back") {
		t.Fatalf("Enqueue in a transaction whose wake-up failed returned %v, want an error that says to roll it back", err)
	}
}

// aBroker is a Notifier that is a bites.Readier, as pg/notify's Broker is.
type aBroker struct {
	*pgNotifier
	ready bool
}

func (aBroker) ComponentName() string { return "a broker" }
func (b aBroker) Ready() bool         { return b.ready }

func TestAWorkerWhoseBrokerIsNotReadySomeSecondsAfterItsStartSaysSo(t *testing.T) {
	t.Parallel()
	for name, ready := range map[string]bool{"a broker nobody runs": false, "a broker that listens": true} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			clk := bitetest.NewClock()
			c := w.client(jobs.Options{Notify: aBroker{newNotifier(w), ready}, Clock: clk, Lease: time.Hour, PollEvery: time.Hour})
			c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
			run(t, c)
			waitFor(t, "the start", func() bool { return strings.Contains(w.logs.String(), "pg/jobs: working") })
			clk.Advance(4 * time.Second)
			if strings.Contains(w.logs.String(), "not ready") {
				t.Errorf("a broker is given 5 seconds to connect:\n%s", w.logs.String())
			}
			clk.Advance(time.Second)
			clk.Settle()
			if said := strings.Contains(w.logs.String(), "not ready"); said == ready {
				t.Errorf("with Ready() %v, the Worker's log 5 seconds after its start says it is not ready: %v\n%s", ready, said, w.logs.String())
			}
		})
	}
}

// Go cannot stop a handler, so a stop leaves one that ignores its ctx and says which job it was.
func TestAJobThatIgnoresItsContextAtAStopIsLoggedAtWarnWithItsID(t *testing.T) {
	t.Parallel()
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
