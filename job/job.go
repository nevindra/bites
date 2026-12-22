// Package job is the in-process work of an app: a Task made by Every, Cron or Worker, which
// App.Manage starts with the app and stops after the drain (ADR 0079, ADR 0092, ADR 0124). Work
// that must survive a restart or run once across instances is a job of pg/jobs or sqlite/jobs.
//
//	app.Manage(job.Every("purge-deleted", time.Hour, purge))
package job

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/coreapi"
)

// Task is a Component made by Every, Cron and Worker: in-process work that lives as long as the
// app, run by Manage. The zero Task is refused by Manage.
type Task struct{ base }

// base is what App.Manage knows a Task by.
type base = coreapi.JobBase

// ComponentName is the name the constructor was given, which makes a Task a Component
// (bites.Component); empty for the zero Task.
func (t Task) ComponentName() string { return coreapi.JobSpecOf(t.base).Name }

// Run runs the task until ctx ends and returns once its work in progress has returned: a module
// that runs a Task inside its own Component calls it. A Task given to Manage is run by the app.
func (t Task) Run(ctx context.Context) error {
	svc := coreapi.JobSpecOf(t.base)
	if svc.Start == nil {
		return errors.New("job: Run on the zero Task: make one with job.Every, job.Cron or job.Worker")
	}
	if err := svc.Start(ctx); err != nil {
		return err
	}
	<-ctx.Done()
	return svc.Stop(context.WithoutCancel(ctx))
}

// Worker returns a Task that runs run on its own goroutine for the life of the app (ADR 0079),
// for Manage. run starts with the app and does not delay its start. The app cancels ctx (cause
// ErrServerClosed) once the drain is over, so run must watch ctx.Done and return; one that does
// not within the grace (or Options.ComponentTimeout under a close) is abandoned and logged.
// bites.Logger(ctx) is the app's logger and Now(ctx) its clock.
//
// A run that returns before Stop, with an error or nil, or that panics, is logged at Error with
// the name of the worker and the error, and is not restarted: a worker that must survive its own
// failure loops inside run. An error from run after ctx was cancelled is logged at Warn, except
// context.Canceled, which is the expected way to stop. Worker panics at the call (a
// RegistrationError naming the line) for a name that is empty or has a space, a quote or a control
// character, and for a nil run.
func Worker(name string, run func(ctx context.Context) error) Task {
	where := coreapi.Where()
	if badName(name) {
		refuse("job.Worker", "", where, "the name is empty or has a space, a quote or a control character: give the word the log and the errors call this worker by, such as \"mail-sender\"")
	}
	if run == nil {
		refuse("job.Worker", name, where, "run is nil: give the function the worker runs until its ctx is cancelled")
	}
	var (
		mu   sync.Mutex
		done chan struct{}
	)
	return newTask(coreapi.JobSpec{
		Name: name,
		Start: func(ctx context.Context) error {
			ch := make(chan struct{})
			mu.Lock()
			done = ch
			mu.Unlock()
			go func() {
				defer close(ch)
				err := guard(ctx, name, "worker", run)
				switch {
				case ctx.Err() == nil && err != nil:
					bites.Logger(ctx).Error("bites: worker returned before Stop and is not restarted", "worker", name, "err", err)
				case ctx.Err() == nil:
					bites.Logger(ctx).Error("bites: worker returned before Stop and is not restarted: it returned nil", "worker", name)
				case err != nil && !errors.Is(err, context.Canceled):
					bites.Logger(ctx).Warn("bites: worker returned an error while stopping", "worker", name, "err", err)
				}
			}()
			return nil
		},
		Stop: func(context.Context) error {
			mu.Lock()
			ch := done
			mu.Unlock()
			if ch != nil {
				<-ch
			}
			return nil
		},
	})
}

// EveryOptions are the settings of an Every. The zero value is valid: the first call is one
// interval after the app started.
type EveryOptions struct {
	// AtStart, when true, makes the first call of fn right after the Service started, on the
	// Service's own goroutine, before the first interval has passed: warm a cache, or reconcile
	// what a crash left behind. The call does not delay the start: Start returns first and the
	// app accepts connections while fn runs. It is the same call as every other one: the app's
	// clock, logger and ctx, serial with the interval calls, an error logged at Warn and a panic
	// recovered, and Stop cancels its ctx and waits for it. The intervals count from the start,
	// so when the start call takes longer than interval the ticks it missed are dropped and
	// logged as for any call. False (the zero value) is no call at start.
	AtStart bool
}

// Every returns a Task that calls fn once every interval for the life of the app, on the app's
// clock (Options.Clock, bitetest.Clock), so a test moves time instead of waiting (ADR 0079). By
// default the first call is one interval after the app started serving, not at start: a start
// never waits for the work, and a deploy does not run every sweep at once. For a first call right
// after the start, give EveryOptions{AtStart: true}.
//
// Calls are serial: fn is never running twice. A call that takes longer than interval delays the
// next one until it returns and the ticks it missed are dropped, not run in a burst: the next call
// is at the next multiple of interval after the first call's due time that is still ahead, and
// the log says at Warn how many were skipped. fn's ctx is the Service's life, cancelled before
// Stop, which waits for a call in progress to return (bounded as every Service function is).
//
// An error from fn is logged at Warn with the name, and the loop goes on. A panic in fn is
// recovered, logged at Error with its stack, and the loop goes on, as it does when fn ends its
// goroutine (runtime.Goexit, a t.FailNow in a test). Every panics at the call (a
// RegistrationError naming the line) for a name that is empty or has a space, a quote or a
// control character, for a nil fn, for an interval that is zero or negative, and when more than
// one EveryOptions is given. A schedule at a clock time is Cron (ADR 0092), not an option
// of Every; jitter is not offered. Give the result to App.Manage.
func Every(name string, interval time.Duration, fn func(ctx context.Context) error, opts ...EveryOptions) Task {
	where := coreapi.Where()
	if badName(name) {
		refuse("job.Every", "", where, "the name is empty or has a space, a quote or a control character: give the word the log and the errors call this job by, such as \"purge-deleted\"")
	}
	if fn == nil {
		refuse("job.Every", name, where, "fn is nil: give the function called once every interval")
	}
	if interval <= 0 {
		shown := "0"
		if interval != 0 {
			shown = interval.String()
		}
		refuse("job.Every", name, where, "the interval %s is not a time between calls: give a positive duration, such as time.Minute", shown)
	}
	var o EveryOptions
	switch len(opts) {
	case 0:
	case 1:
		o = opts[0]
	default:
		refuse("job.Every", name, where, "%d options values were given; give one EveryOptions", len(opts))
	}
	var (
		mu   sync.Mutex
		done chan struct{}
	)
	return newTask(coreapi.JobSpec{
		Name: name,
		Start: func(ctx context.Context) error {
			ch := make(chan struct{})
			mu.Lock()
			done = ch
			mu.Unlock()
			clk := clockOf(ctx)
			// The first timer is armed before Start returns, so the interval counts from the start
			// and a test that advances the clock right after Start cannot miss it. Each timer
			// carries its generation, so a tick of a timer that was replaced is ignored.
			// A tick carries the hold of a test clock (clockhook), so bitetest.Clock.Settle waits for
			// the run it starts; a tick dropped or stale releases it at once.
			tick := make(chan everyTick, 1)
			var gen atomic.Int64
			arm := func(d time.Duration) clock.Timer {
				g := gen.Add(1)
				return clk.AfterFunc(d, func() {
					t := everyTick{gen: g, release: coreapi.RunClock(clk)}
					select {
					case tick <- t:
					default:
						t.release()
					}
				})
			}
			due := clk.Now().Add(interval)
			first := arm(interval)
			go func() {
				defer close(ch)
				runEvery(ctx, clk, name, interval, fn, o.AtStart, tick, &gen, arm, due, first)
			}()
			return nil
		},
		Stop: func(context.Context) error {
			mu.Lock()
			ch := done
			mu.Unlock()
			if ch != nil {
				<-ch
			}
			return nil
		},
	})
}

// everyTick is one call of an Every's timer: its generation, and the release of the test clock's
// hold on the run it starts.
type everyTick struct {
	gen     int64
	release func()
}

func runEvery(ctx context.Context, clk clock.Clock, name string, interval time.Duration, fn func(context.Context) error, atStart bool, tick chan everyTick, gen *atomic.Int64, arm func(time.Duration) clock.Timer, due time.Time, t clock.Timer) {
	release := func() {}
	defer func() {
		t.Stop()
		release()
		select {
		case x := <-tick:
			x.release()
		default:
		}
	}()
	for startRun := atStart; ; {
		release()
		release = func() {}
		if !startRun {
			select {
			case <-ctx.Done():
				return
			case x := <-tick:
				release = x.release
				if x.gen != gen.Load() {
					continue
				}
			}
		} else if ctx.Err() != nil {
			return
		}
		if err := onItsOwn(ctx, name, fn); err != nil && ctx.Err() == nil {
			bites.Logger(ctx).Warn("bites: job failed, trying again at the next tick", "job", name, "err", err)
		}
		if ctx.Err() != nil {
			return
		}
		now := clk.Now()
		if startRun {
			startRun = false
			if now.Before(due) {
				continue // the timer armed in Start is still the next call
			}
			// The call at start overran the first interval: it stands in for the call due at the
			// start, and the timer armed in Start is replaced below.
			due = due.Add(-interval)
		}
		due = due.Add(interval)
		skipped := 0
		for !due.After(now) {
			due = due.Add(interval)
			skipped++
		}
		if skipped > 0 {
			bites.Logger(ctx).Warn("bites: job took longer than its interval, the missed ticks are dropped", "job", name, "interval", interval, "skipped", skipped)
		}
		t.Stop()
		t = arm(due.Sub(now))
	}
}

func newTask(s coreapi.JobSpec) Task { return Task{coreapi.NewJob(s)} }

// clockOf is the clock of the app ctx belongs to, else the machine's.
func clockOf(ctx context.Context) clock.Clock {
	if c := coreapi.CtxClock(ctx); c != nil {
		return c
	}
	return clock.Real()
}

// guard calls fn(ctx), recovering a panic into an error and logging it at Error with its stack. An fn
// that ends the goroutine (runtime.Goexit) ends guard's caller with it, so it is logged here.
func guard(ctx context.Context, name, kind string, fn func(context.Context) error) (err error) {
	returned := false
	defer func() {
		if v := recover(); v != nil {
			bites.Logger(ctx).Error("bites: panic in a "+kind, kind, name, "panic", v, "stack", string(debug.Stack()))
			err = fmt.Errorf("panic: %v", v)
		} else if !returned {
			bites.Logger(ctx).Error("bites: a "+kind+" ended its goroutine with runtime.Goexit (a t.FailNow or t.Skip in a test does): return instead", kind, name)
		}
	}()
	err = fn(ctx)
	returned = true
	return err
}

// onItsOwn is guard on a goroutine of its own, so that an fn that ends its goroutine does not end the
// loop that calls it.
func onItsOwn(ctx context.Context, name string, fn func(context.Context) error) error {
	ended := make(chan error, 1)
	go func() {
		err := errors.New("the job ended its goroutine with runtime.Goexit")
		defer func() { ended <- err }()
		err = guard(ctx, name, "job", fn)
	}()
	return <-ended
}

// badName is true for a name the log could not show whole: empty, or with a space, a quote or a
// control character.
func badName(name string) bool {
	return name == "" || strings.ContainsFunc(name, func(r rune) bool { return r == ' ' || r == '"' || r == '\'' || r == '`' || r < 0x20 || r == 0x7f })
}

// refuse panics at the constructor of a Task with the line that called it.
func refuse(ctor, name, where, format string, args ...any) {
	label := ctor
	if name != "" {
		label += fmt.Sprintf("(%q)", name)
	}
	coreapi.Fail(label + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + where)
}
