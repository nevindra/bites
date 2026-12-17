package job_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/servehook"
	"github.com/nevindra/bites/job"
)

// cronClock is a bitetest.Clock reading start, with a skew that moves what Now reports and not
// when its timers fire: the clock of a laptop that was suspended (skew forward) or of a host
// whose time was set back (skew backward), which the fake clock cannot do by Advance alone.
type cronClock struct {
	*clock.Fake
	skew atomic.Int64
}

func (c *cronClock) Now() time.Time { return c.Fake.Now().Add(time.Duration(c.skew.Load())) }

func (c *cronClock) setSkew(d time.Duration) { c.skew.Store(int64(d)) }

func cronDebugLog() (*svcLogBuf, *slog.Logger) {
	lb := &svcLogBuf{}
	return lb, slog.New(slog.NewTextHandler(lb, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func cronZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("time.LoadLocation(%q): %v", name, err)
	}
	return loc
}

// startCron serves one Cron job on a fake clock that reads start, with its log in lb.
func startCron(t *testing.T, start time.Time, spec string, loc *time.Location, fn func(context.Context) error) (*cronClock, *svcLogBuf, *bites.App) {
	t.Helper()
	clk := &cronClock{Fake: clock.NewFake(start)}
	lb, log := cronDebugLog()
	app := bites.New(bites.Options{Clock: clk, Logger: log})

	app.Manage(job.Cron("job", "CRON_TZ="+loc.String()+" "+spec, fn))
	bitetest.New(t, app)
	return clk, lb, app
}

// cronAdvanceTo moves the fake clock to when, once the job has armed its timer.
func cronAdvanceTo(t *testing.T, clk *cronClock, when time.Time) {
	t.Helper()
	svcEventually(t, "the job to arm its timer", func() bool { _, ok := clk.Next(); return ok })
	clk.Advance(when.Sub(clk.Fake.Now()))
}

func cronAt(s string, loc *time.Location) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
	if err != nil {
		panic(err)
	}
	return t
}

func TestCronCallsFnAtEachTimeOfItsSpecOnTheAppsClockAndNotAtStart(t *testing.T) {
	var runs atomic.Int32
	start := cronAt("2026-01-01 00:00", time.UTC)
	clk, _, _ := startCron(t, start, "*/5 * * * *", time.UTC, func(context.Context) error { runs.Add(1); return nil })
	time.Sleep(20 * time.Millisecond)
	if n := runs.Load(); n != 0 {
		t.Fatalf("fn ran %d times at start; want 0, the first run is the first time after the start", n)
	}
	for i := int32(1); i <= 3; i++ {
		cronAdvanceTo(t, clk, start.Add(time.Duration(i)*5*time.Minute))
		svcEventually(t, "the run", func() bool { return runs.Load() == i })
	}
	clk.Advance(4 * time.Minute)
	time.Sleep(20 * time.Millisecond)
	if n := runs.Load(); n != 3 {
		t.Fatalf("fn ran %d times 4 minutes after the third; want 3", n)
	}
}

func TestACronJobSeesTheAppsClockAndLoggerAndTheTimeItWasDueAt(t *testing.T) {
	jkt := cronZone(t, "Asia/Jakarta")
	var seen atomic.Value
	var now atomic.Value
	start := cronAt("2026-05-01 08:59", jkt)
	clk, lb, _ := startCron(t, start, "0 9 * * *", jkt, func(ctx context.Context) error {
		now.Store(bites.Now(ctx))
		bites.Logger(ctx).Info("from the job")
		seen.Store(job.ScheduledAt(ctx)) // last: the test waits for it, and then reads the other two
		return nil
	})
	cronAdvanceTo(t, clk, cronAt("2026-05-01 09:00", jkt))
	svcEventually(t, "the run", func() bool { return seen.Load() != nil })
	got := seen.Load().(time.Time)
	if !got.Equal(cronAt("2026-05-01 09:00", jkt)) || got.Location() != time.UTC {
		t.Fatalf("ScheduledAt(ctx) = %v; want 09:00 in Jakarta given in UTC (02:00Z)", got)
	}
	if n := now.Load().(time.Time); !n.Equal(clk.Now()) {
		t.Fatalf("bites.Now(ctx) = %v; want the app's clock %v", n, clk.Now())
	}
	if !strings.Contains(lb.String(), "from the job") {
		t.Fatalf("bites.Logger(ctx) is not the app's logger; log:\n%s", lb.String())
	}
	if !job.ScheduledAt(context.Background()).IsZero() {
		t.Fatal("ScheduledAt of a context that is not a job's is not the zero time")
	}
}

func TestACronJobLogsItsScheduleWhenItStarts(t *testing.T) {
	clk, lb, _ := startCron(t, cronAt("2026-01-01 00:00", time.UTC), "30 2 * * *", time.UTC, svcNoop)
	_ = clk
	for _, want := range []string{"bites: job scheduled", "job=job", `spec="30 2 * * *"`, "zone=UTC", "next=2026-01-01T02:30:00.000Z"} {
		if !strings.Contains(lb.String(), want) {
			t.Fatalf("the start-up line lacks %q; log:\n%s", want, lb.String())
		}
	}
}

func TestACronJobAtATimeSkippedByDaylightSavingRunsOnceAtTheInstantAfterTheGap(t *testing.T) {
	ny := cronZone(t, "America/New_York")
	var runs atomic.Int32
	var last atomic.Value
	start := cronAt("2026-03-07 12:00", ny)
	clk, _, _ := startCron(t, start, "30 2 * * *", ny, func(ctx context.Context) error {
		runs.Add(1)
		last.Store(job.ScheduledAt(ctx))
		return nil
	})
	cronAdvanceTo(t, clk, time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)) // 03:00 EDT
	svcEventually(t, "the run", func() bool { return runs.Load() == 1 })
	if got := last.Load().(time.Time); !got.Equal(time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)) {
		t.Fatalf("the run of the skipped 02:30 was due at %v; want 07:00Z", got)
	}
	clk.Advance(23*time.Hour + 29*time.Minute) // 02:29 EDT the next day
	time.Sleep(20 * time.Millisecond)
	clk.Advance(time.Minute)
	svcEventually(t, "the next day's run", func() bool { return runs.Load() == 2 })
	if got := last.Load().(time.Time); !got.Equal(cronAt("2026-03-09 02:30", ny)) {
		t.Fatalf("the next run was due at %v; want 02:30 EDT the next day", got.In(ny))
	}
}

func TestACronJobAtARepeatedTimeRunsOnceAndAnHourlyOneRunsTwice(t *testing.T) {
	var daily, hourly atomic.Int32
	start := time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC) // 00:00 EDT
	clk := &cronClock{Fake: clock.NewFake(start)}
	app := bites.New(bites.Options{Clock: clk})

	app.Manage(job.Cron("daily", "CRON_TZ=America/New_York 30 1 * * *", func(context.Context) error { daily.Add(1); return nil }))
	app.Manage(job.Cron("hourly", "CRON_TZ=America/New_York 30 * * * *", func(context.Context) error { hourly.Add(1); return nil }))
	bitetest.New(t, app)
	for u := start.Add(30 * time.Minute); !u.After(time.Date(2026, 11, 1, 8, 30, 0, 0, time.UTC)); u = u.Add(time.Hour) {
		cronAdvanceTo(t, clk, u)
		time.Sleep(10 * time.Millisecond) // let the runs end before the clock moves on
	}
	svcEventually(t, "the runs", func() bool { return hourly.Load() == 5 })
	if d := daily.Load(); d != 1 {
		t.Fatalf("the 01:30 job ran %d times on the day 01:30 happens twice; want 1", d)
	}
	// 00:30 EDT, 01:30 EDT, 01:30 EST, 02:30 EST, 03:30 EST: the hour that repeats has two.
	if h := hourly.Load(); h != 5 {
		t.Fatalf("the :30 job ran %d times between 00:00 EDT and 03:59 EST; want 5", h)
	}
}

func TestACronRunThatIsStillGoingWhenTheNextIsDueIsSkippedAndLoggedNeverOverlapped(t *testing.T) {
	var running, maxRunning, runs atomic.Int32
	entered, release := make(chan struct{}, 8), make(chan struct{})
	start := cronAt("2026-01-01 00:00", time.UTC)
	clk, lb, _ := startCron(t, start, "* * * * *", time.UTC, func(context.Context) error {
		n := running.Add(1)
		if n > maxRunning.Load() {
			maxRunning.Store(n)
		}
		runs.Add(1)
		entered <- struct{}{}
		<-release
		running.Add(-1)
		return nil
	})
	cronAdvanceTo(t, clk, start.Add(time.Minute))
	svcWithin(t, "the first run to start", func() { <-entered })
	clk.Advance(time.Minute) // 00:02 is due while the 00:01 run is going
	svcEventually(t, "the skip to be logged", func() bool { return strings.Contains(lb.String(), "bites: job skipped: its last run is still going") })
	clk.Advance(time.Minute) // and 00:03
	svcEventually(t, "the second skip", func() bool { return strings.Count(lb.String(), "its last run is still going") == 2 })
	if runs.Load() != 1 {
		t.Fatalf("fn started %d times while the first was going; want 1", runs.Load())
	}
	close(release)
	svcEventually(t, "the run to end", func() bool { return running.Load() == 0 })
	clk.Advance(time.Minute) // 00:04: the schedule goes on, nothing was queued
	svcWithin(t, "the run at 00:04", func() { <-entered })
	time.Sleep(20 * time.Millisecond)
	if runs.Load() != 2 || maxRunning.Load() != 1 {
		t.Fatalf("runs=%d maxRunning=%d; want 2 runs, never two at once, and none made up for the skipped times", runs.Load(), maxRunning.Load())
	}
	for _, want := range []string{"due=2026-01-01T00:02:00.000Z", "due=2026-01-01T00:03:00.000Z", "dropped=1"} {
		if !strings.Contains(lb.String(), want) {
			t.Fatalf("the skip lines lack %q; log:\n%s", want, lb.String())
		}
	}
}

func TestACronTimerThatFiresMinutesAfterItsTimeBecauseTheProcessWasPausedSkipsTheRunAndNeverBursts(t *testing.T) {
	var runs atomic.Int32
	start := cronAt("2026-01-01 00:00", time.UTC)
	clk, lb, _ := startCron(t, start, "*/5 * * * *", time.UTC, func(context.Context) error { runs.Add(1); return nil })
	svcEventually(t, "the timer", func() bool { _, ok := clk.Next(); return ok })
	clk.setSkew(41*time.Minute + 30*time.Second) // the clock reads 00:46:30 when the 00:05 timer fires; 00:45 is 1m30s past (> 1m grace)
	clk.Advance(5 * time.Minute)
	svcEventually(t, "the skip to be logged", func() bool {
		return strings.Contains(lb.String(), "its time passed while the clock jumped or the process was paused")
	})
	time.Sleep(20 * time.Millisecond)
	if n := runs.Load(); n != 0 {
		t.Fatalf("fn ran %d times for a time 41 minutes past; want 0", n)
	}
	for _, want := range []string{"due=2026-01-01T00:05:00.000Z", "late=41m30s", "dropped=9"} {
		if !strings.Contains(lb.String(), want) {
			t.Fatalf("the skip line lacks %q; log:\n%s", want, lb.String())
		}
	}
	// The next time is 00:50 on the clock as it now reads (3m30s away): the schedule goes on from there, once.
	clk.Advance(4 * time.Minute)
	svcEventually(t, "the run after the pause", func() bool { return runs.Load() == 1 })
	time.Sleep(20 * time.Millisecond)
	if n := runs.Load(); n != 1 {
		t.Fatalf("fn ran %d times after the pause; want 1, one run and no burst", n)
	}
}

func TestALateWakeUpStillRunsAnIntermediateTickWithinGrace(t *testing.T) {
	var runs atomic.Int32
	var gotScheduled atomic.Value
	start := cronAt("2026-01-01 00:00", time.UTC)
	clk, lb, _ := startCron(t, start, "*/5 * * * *", time.UTC, func(ctx context.Context) error {
		runs.Add(1)
		gotScheduled.Store(job.ScheduledAt(ctx))
		return nil
	})
	svcEventually(t, "the timer", func() bool { _, ok := clk.Next(); return ok })
	// When the 00:05 timer fires, the clock reads 00:45:30: 00:05..00:40 are past grace and dropped,
	// while 00:45:00 is only 30s late (inside 1m cronGrace) and must run once.
	clk.setSkew(40*time.Minute + 30*time.Second)
	clk.Advance(5 * time.Minute)
	svcEventually(t, "the within-grace tick to run", func() bool { return runs.Load() == 1 })
	if got := gotScheduled.Load().(time.Time); !got.Equal(cronAt("2026-01-01 00:45", time.UTC)) {
		t.Fatalf("ScheduledAt = %v; want 00:45:00Z", got)
	}
	if !strings.Contains(lb.String(), "dropped=8") {
		t.Fatalf("log lacks dropped=8 for 00:05..00:40:\n%s", lb.String())
	}
}

func TestACronRunThatIsAFewSecondsLateStillRuns(t *testing.T) {
	var runs atomic.Int32
	start := cronAt("2026-01-01 00:00", time.UTC)
	clk, _, _ := startCron(t, start, "* * * * *", time.UTC, func(context.Context) error { runs.Add(1); return nil })
	svcEventually(t, "the timer", func() bool { _, ok := clk.Next(); return ok })
	clk.setSkew(30 * time.Second)
	clk.Advance(time.Minute)
	svcEventually(t, "the run", func() bool { return runs.Load() == 1 })
}

func TestACronJobNeverRepeatsATimeWhenTheClockIsSetBack(t *testing.T) {
	var runs atomic.Int32
	start := cronAt("2026-01-01 12:00", time.UTC)
	clk, lb, _ := startCron(t, start, "* * * * *", time.UTC, func(context.Context) error { runs.Add(1); return nil })
	cronAdvanceTo(t, clk, start.Add(time.Minute))
	svcEventually(t, "the run at 12:01", func() bool { return runs.Load() == 1 })
	svcEventually(t, "the next timer", func() bool { _, ok := clk.Next(); return ok })
	clk.setSkew(-30 * time.Minute) // the host's clock is set back to 11:31 as the 12:02 timer fires
	clk.Advance(time.Minute)
	svcEventually(t, "the log of the clock going back", func() bool { return strings.Contains(lb.String(), "the clock went back before a job's time") })
	time.Sleep(20 * time.Millisecond)
	if n := runs.Load(); n != 1 {
		t.Fatalf("fn ran %d times when the clock was set back; want 1, nothing is run twice", n)
	}
	// The timer is re-armed for 12:02 on the clock as it reads (11:32), 30 minutes away; the times
	// in between (11:33 to 12:01 on that clock) are not run again.
	if next, ok := clk.Next(); !ok || next.Sub(clk.Fake.Now()) != 30*time.Minute {
		t.Fatalf("the re-armed timer is %v away (armed: %v); want 30m", next.Sub(clk.Fake.Now()), ok)
	}
}

func TestAPanicAndAnErrorInACronJobAreLoggedAndTheScheduleGoesOn(t *testing.T) {
	var runs, ended atomic.Int32
	start := cronAt("2026-01-01 00:00", time.UTC)
	clk, lb, _ := startCron(t, start, "* * * * *", time.UTC, func(context.Context) error {
		defer ended.Add(1)
		switch runs.Add(1) {
		case 1:
			panic("boom")
		case 2:
			return errors.New("the database is down")
		}
		return nil
	})
	for i := 1; i <= 3; i++ {
		cronAdvanceTo(t, clk, start.Add(time.Duration(i)*time.Minute))
		svcEventually(t, "the run", func() bool { return runs.Load() == int32(i) })
		svcEventually(t, "the run to end", func() bool { return ended.Load() == int32(i) })
		time.Sleep(10 * time.Millisecond) // the job is idle again once fn returned
	}
	for _, want := range []string{"bites: panic in a job", "panic=boom", "bites: job failed, trying again at its next time", "the database is down"} {
		if !strings.Contains(lb.String(), want) {
			t.Fatalf("log lacks %q:\n%s", want, lb.String())
		}
	}
}

func TestAShutdownWhileACronRunIsGoingCancelsItsContextAndWaitsForItToReturn(t *testing.T) {
	entered, returned := make(chan struct{}), make(chan struct{})
	var cause atomic.Value
	start := cronAt("2026-01-01 00:00", time.UTC)
	clk := &cronClock{Fake: clock.NewFake(start)}
	app := bites.New(bites.Options{Clock: clk})

	app.Manage(job.Cron("job", "CRON_TZ=UTC "+"* * * * *", func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		cause.Store(context.Cause(ctx))
		time.Sleep(30 * time.Millisecond) // work that finishes after the cancel
		close(returned)
		return ctx.Err()
	}))
	srv := bitetest.New(t, app)
	_ = srv
	cronAdvanceTo(t, clk, start.Add(time.Minute))
	svcWithin(t, "the run to start", func() { <-entered })
	if err := servehook.Shutdown(app, shutdownCtx(t)); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	select {
	case <-returned:
	default:
		t.Fatal("Shutdown returned before the run in progress did")
	}
	if c, _ := cause.Load().(error); !errors.Is(c, bites.ErrServerClosed) {
		t.Fatalf("the run's ctx was cancelled with %v; want ErrServerClosed", c)
	}
	clk.Advance(5 * time.Minute)
	time.Sleep(20 * time.Millisecond)
}

// cronCaptureClock is a fake clock that keeps the function of every timer the job sets, so a test
// can call one the way a clock whose Stop does not recall a callback that has already started
// would: late, after the job armed another timer or after the Service stopped (a clock whose Stop does not
// recall a callback that has started, which the clocks of the application never are).
type cronCaptureClock struct {
	*clock.Fake
	mu  sync.Mutex
	fns []func()
}

func (c *cronCaptureClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	c.mu.Lock()
	c.fns = append(c.fns, f)
	c.mu.Unlock()
	return c.Fake.AfterFunc(d, f)
}

func (c *cronCaptureClock) timers() []func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]func(){}, c.fns...)
}

func TestACronTimerOfAnEarlierArmingThatArrivesLateIsIgnoredAndArmsAndLogsNothing(t *testing.T) {
	var runs atomic.Int32
	start := cronAt("2026-01-01 00:00", time.UTC)
	clk := &cronCaptureClock{Fake: clock.NewFake(start)}
	lb, log := cronDebugLog()
	app := bites.New(bites.Options{Clock: clk, Logger: log})

	app.Manage(job.Cron("job", "CRON_TZ=UTC "+"* * * * *", func(context.Context) error { runs.Add(1); return nil }))
	bitetest.New(t, app)
	svcEventually(t, "the timer", func() bool { return len(clk.timers()) == 1 })
	clk.Advance(time.Minute) // 00:01 runs, and the job arms the timer for 00:02
	svcEventually(t, "the run at 00:01", func() bool { return runs.Load() == 1 })
	timers := clk.timers()
	if len(timers) != 2 {
		t.Fatalf("the job has set %d timers after its first run; want 2, the first and the one for 00:02", len(timers))
	}
	timers[0]() // the first timer's callback arrives again, after the second was armed
	time.Sleep(20 * time.Millisecond)
	if n := len(clk.timers()); n != 2 {
		t.Fatalf("a callback of the first timer made the job arm a timer (%d set, want 2): a timer that was replaced must change nothing", n)
	}
	if strings.Contains(lb.String(), "the clock went back") {
		t.Fatalf("a callback of the first timer made the job say the clock went back; log:\n%s", lb.String())
	}
	if runs.Load() != 1 {
		t.Fatalf("fn ran %d times; want 1", runs.Load())
	}
}

func TestACronTimerCallbackThatWasAlreadyStartedWhenTheServiceStoppedStartsNoRunAndArmsNoTimer(t *testing.T) {
	var runs atomic.Int32
	start := cronAt("2026-01-01 00:00", time.UTC)
	clk := &cronCaptureClock{Fake: clock.NewFake(start)}
	app := bites.New(bites.Options{Clock: clk})

	app.Manage(job.Cron("job", "CRON_TZ=UTC "+"* * * * *", func(context.Context) error { runs.Add(1); return nil }))
	bitetest.New(t, app)
	svcEventually(t, "the timer", func() bool { return len(clk.timers()) == 1 })
	if err := servehook.Shutdown(app, shutdownCtx(t)); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	clk.Advance(time.Minute) // 00:01: the stopped timer does not fire, the clock is where the callback was due
	clk.timers()[0]()        // the callback that was already on its way when Stop ran
	time.Sleep(20 * time.Millisecond)
	if runs.Load() != 0 {
		t.Fatalf("fn ran %d times after the Service stopped; want 0, no run starts after Stop", runs.Load())
	}
	if n := len(clk.timers()); n != 1 {
		t.Fatalf("the job armed a timer after the Service stopped (%d set, want 1)", n)
	}
}

func TestTasksCanBeStoppedAndRestartedCleanly(t *testing.T) {
	// 1. job.Worker restart
	var workerRuns atomic.Int32
	w := job.Worker("re-worker", func(ctx context.Context) error {
		workerRuns.Add(1)
		<-ctx.Done()
		return ctx.Err()
	})
	for i := int32(1); i <= 2; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- w.Run(ctx) }()
		svcEventually(t, "worker run", func() bool { return workerRuns.Load() == i })
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Worker Run #%d = %v", i, err)
		}
	}

	// 2. job.Every restart
	var everyRuns atomic.Int32
	e := job.Every("re-every", 5*time.Millisecond, func(context.Context) error {
		everyRuns.Add(1)
		return nil
	}, job.EveryOptions{AtStart: true})
	for i := int32(1); i <= 2; i++ {
		before := everyRuns.Load()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- e.Run(ctx) }()
		svcEventually(t, "every tick", func() bool { return everyRuns.Load() > before })
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Every Run #%d = %v", i, err)
		}
	}

	// 3. job.Cron restart (must reset stopped = false so ticks fire after restart)
	var cronRuns atomic.Int32
	c := job.Cron("re-cron", "CRON_TZ=UTC * * * * *", func(context.Context) error {
		cronRuns.Add(1)
		return nil
	})
	for i := int32(1); i <= 2; i++ {
		clk := &cronClock{Fake: clock.NewFake(cronAt("2026-01-01 00:00", time.UTC))}
		app := bites.New(bites.Options{Clock: clk})
		app.Manage(c)
		bitetest.New(t, app)
		cronAdvanceTo(t, clk, cronAt("2026-01-01 00:01", time.UTC))
		svcEventually(t, "cron run after start", func() bool { return cronRuns.Load() == i })
		if err := servehook.Shutdown(app, shutdownCtx(t)); err != nil {
			t.Fatalf("Shutdown #%d: %v", i, err)
		}
	}
}
