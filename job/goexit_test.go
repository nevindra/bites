package job_test

import (
	"context"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/job"
)

// Issue #206 (pgjobs-13): a t.FailNow in the function of a job ends the goroutine that runs it.
func TestAnEveryWhoseFunctionEndsItsGoroutineSaysSoAndGoesOn(t *testing.T) {
	var runs atomic.Int32
	clk := bitetest.NewClock()
	lb, log := cronDebugLog()
	app := bites.New(bites.Options{Clock: clk, Logger: log})
	app.Manage(job.Every("sweep", time.Minute, func(context.Context) error { runs.Add(1); runtime.Goexit(); return nil }))
	bitetest.New(t, app)
	for i := int32(1); i <= 3; i++ {
		clk.Advance(time.Minute)
		svcEventually(t, "the next call", func() bool { return runs.Load() == i })
		clk.Settle()
	}
	if n := strings.Count(lb.String(), "level=ERROR msg=\"bites: a job ended its goroutine with runtime.Goexit"); n != 3 {
		t.Fatalf("the log says %d times that the job ended its goroutine, want 3:\n%s", n, lb.String())
	}
}

func TestACronJobAndAWorkerWhoseFunctionEndsItsGoroutineSaySo(t *testing.T) {
	var runs atomic.Int32
	start := cronAt("2026-01-01 00:00", time.UTC)
	clk, lb, _ := startCron(t, start, "* * * * *", time.UTC, func(context.Context) error { runs.Add(1); runtime.Goexit(); return nil })
	for i := 1; i <= 2; i++ {
		cronAdvanceTo(t, clk, start.Add(time.Duration(i)*time.Minute))
		svcEventually(t, "the run", func() bool { return runs.Load() == int32(i) })
		svcEventually(t, "the log line", func() bool {
			return strings.Count(lb.String(), "bites: a job ended its goroutine with runtime.Goexit") == i
		})
	}
	wlb, log := cronDebugLog()
	app := bites.New(bites.Options{Logger: log})
	app.Manage(job.Worker("mailer", func(context.Context) error { runtime.Goexit(); return nil }))
	bitetest.New(t, app)
	svcEventually(t, "the worker's log line", func() bool {
		return strings.Contains(wlb.String(), "level=ERROR msg=\"bites: a worker ended its goroutine with runtime.Goexit") && strings.Contains(wlb.String(), "worker=mailer")
	})
}
