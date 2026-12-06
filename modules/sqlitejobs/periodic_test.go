package sqlitejobs_test

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlitejobs"
)

type report struct {
	Name string `json:"name"`
}

func TestACronScheduleRunsOncePerOccurrenceAndAcrossARestart(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	var runs atomic.Int32
	var at sync.Map
	digest := func(_ context.Context, job sqlitejobs.Job[report]) error {
		runs.Add(1)
		at.Store(job.ScheduledAt.Unix(), job.UniqueKey)
		return nil
	}
	// The old process and the new one run side by side for a while, as during a restart that
	// starts the next release before the last has stopped; then the old one stops. Advance runs
	// the timers it passes on its own goroutine, so a lease longer than the test keeps a job still
	// running when the clock moves from being taken back.
	var clients []*bitetest.Client
	for range 2 {
		c := w.clientOn(w.open(), sqlitejobs.Options{Clock: clk, Lease: time.Hour})
		c.Kind("digest", digest).Cron("CRON_TZ=UTC */5 * * * *", report{Name: "digest"})
		clients = append(clients, serve(t, c, func(o *bites.Options) { o.Clock = clk }))
	}
	// Each Worker arms its schedule on a goroutine of its own: wait for both, beside the poll, the
	// housekeeping and the heartbeat timers of each, so the first Advance cannot pass them by.
	waitFor(t, "both schedules to be armed", func() bool { return clk.Pending() >= 8 })
	for i := 1; i <= 4; i++ {
		if i == 3 {
			clients[0].Close() // the old process stops; the new one goes on
		}
		clk.Advance(5 * time.Minute)
		waitFor(t, fmt.Sprintf("occurrence %d to be enqueued", i), func() bool { return w.count() >= i })
		time.Sleep(100 * time.Millisecond)
		if n := w.count(); n != i {
			t.Fatalf("after occurrence %d there are %d jobs: an occurrence was enqueued twice", i, n)
		}
	}
	waitFor(t, "the four jobs to run", func() bool { return runs.Load() == 4 })
	for i := int64(1); i <= 4; i++ {
		sec := clk.Now().Truncate(5*time.Minute).Unix() - (4-i)*300
		if k, ok := at.Load(sec); !ok || k != "digest@"+strconv.FormatInt(sec, 10) {
			t.Fatalf("no job for the occurrence at %d (%v)", sec, k)
		}
	}
}

func TestAPeriodMissedWhileStoppedRunsOnceAtTheRestartAndTheOnesBeforeItDoNot(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	var runs atomic.Int32
	h := func(context.Context, sqlitejobs.Job[report]) error { runs.Add(1); return nil }
	c := w.client(sqlitejobs.Options{Clock: clk})
	c.Kind("hourly", h).Every(time.Hour, report{})
	work(t, c)
	work(t, c)
	clk.Advance(5 * time.Hour) // the process was stopped
	restarted := w.clientOn(w.open(), sqlitejobs.Options{Clock: clk})
	restarted.Kind("hourly", h).Every(time.Hour, report{})
	work(t, restarted)
	work(t, restarted)
	if runs.Load() != 2 {
		t.Fatalf("%d runs; want the first period and the current one, not the four in between", runs.Load())
	}
}

func TestAPeriodRecordedBeforeARestartIsNotEnqueuedAgainAfterIt(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	var runs atomic.Int32
	h := func(context.Context, sqlitejobs.Job[report]) error { runs.Add(1); return nil }
	c := w.client(sqlitejobs.Options{Clock: clk})
	c.Kind("hourly", h).Every(time.Hour, report{})
	work(t, c)
	// A new process within the same hour knows nothing of the period in its memory: the row of the
	// schedule is what keeps it from enqueueing the period again.
	restarted := w.clientOn(w.open(), sqlitejobs.Options{Clock: clk})
	restarted.Kind("hourly", h).Every(time.Hour, report{})
	clk.Advance(time.Minute)
	work(t, restarted)
	if runs.Load() != 1 || w.count() != 1 {
		t.Fatalf("%d runs and %d jobs in one period across a restart, want one", runs.Load(), w.count())
	}
}
