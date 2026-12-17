package job

import (
	"context"
	"sync"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/coreapi"
)

const (
	// cronGrace is how late after its due time a run may still start. Later than this the clock
	// jumped forward or the process was paused (a suspended laptop, a stopped container), and the
	// run is skipped and logged: a report due at 9:00 that starts at 9:40 is not the report.
	cronGrace = time.Minute
	// cronCountSkipped bounds the occurrences counted for the log of a pause: "at least" this many.
	cronCountSkipped = 10_000
)

// scheduledKey is the context key of the occurrence a Cron run is for.
type scheduledKey struct{}

// ScheduledAt is the time a Cron run was due, the occurrence the run belongs to, or the zero
// time when ctx is not the ctx of a Cron job. It is the schedule's time and not the clock's: a
// run that starts a few milliseconds late, or a minute late within the grace, has the same
// ScheduledAt, so it is the value to key an idempotent write on ("the report for 2026-03-08
// 02:30") and so make a job safe to run twice (ADR 0092). It is in UTC; call In for the job's
// zone.
func ScheduledAt(ctx context.Context) time.Time {
	t, _ := ctx.Value(scheduledKey{}).(time.Time)
	return t
}

// Cron returns a Task that calls fn at the times a cron expression names, in the time zone
// the spec names, for the life of the app, on the app's clock (Options.Clock, bitetest.Clock), so a
// test moves time instead of waiting (ADR 0092). Give the result to bites.App.Manage.
//
// spec starts with its time zone, as in the cron of Go's robfig library and of Kubernetes:
// "CRON_TZ=Asia/Jakarta 30 2 * * *" (TZ= is read too), an IANA name or UTC. The zone is required,
// because a schedule read in the machine's zone is a different schedule on another machine: a spec
// with no zone, an unknown one and Local are refused, never assumed. The name is read with
// time.LoadLocation, which needs the machine's zoneinfo: a binary that runs on a slim image
// imports time/tzdata (blank import in main) or is built with -tags timetzdata, and the refusal for
// a zone that does not load says so.
//
// After the zone come the five fields of cron, minute hour day-of-month month day-of-week, or one of the
// shortcuts @yearly, @annually, @monthly, @weekly, @daily, @midnight and @hourly. A field is *, a
// number, a range a-b, a list a,b,c of those, or a range or * with a step, */15 and 10-40/10;
// months and days of the week may be three-letter names (jan, mon), and 0 and 7 are both Sunday.
// A step is at most the size of its field (*/90 in the minute field is refused). When both the
// day of month and the day of week name days, a day matches either; when one of them starts with *
// (*/2 too), a day must match both, as in Vixie cron. There are no seconds, no ?, L, W or #, and
// no @every (an interval is Every).
//
// Daylight saving: a spec that names hours is a time of day, run once. A time skipped when the
// clocks go forward runs once, at the first instant after the gap (02:30 on the day 02:00 becomes
// 03:00 runs at 03:00); a time repeated when they go back runs once, at its first occurrence. A
// spec that runs every hour (@hourly, */15 * * * *) follows the clock instead: a time that does
// not exist is not run, and one that occurs twice runs twice.
//
// There is no first run at start: the first occurrence is the first one after the app started
// serving, and the job is logged at Info with it when the service starts. Runs are serial: fn
// never runs twice at once, and an occurrence that comes due while the last run is still going is
// skipped and logged at Warn, never queued. An occurrence missed because the clock jumped forward
// or the process was paused for more than a minute is skipped and logged too, and the runs after
// a pause are never made up in a burst. A clock that goes back never repeats an occurrence that
// was run: the next is the first one after the last that ran.
//
// The job runs on every instance of the application that registers it: a schedule that must run
// once across instances is a pg/jobs Kind.Cron, which enqueues one job for each time (ADR 0092).
// An error from fn is logged at Warn, a panic is recovered and logged at Error with its stack, and the schedule goes on.
// fn's ctx is the Task's life, with ScheduledAt; the app's stop cancels it and waits for a run in
// progress, bounded by the grace.
//
// Cron panics at the call (a RegistrationError naming the line) for a name that is empty or has a
// space, a quote or a control character, for a nil fn, for a spec with no time zone, a zone that
// is empty, Local or cannot be loaded, for a spec that is not a schedule (the message names the
// field and what to write) or never matches a date.
func Cron(name, spec string, fn func(ctx context.Context) error) Task {
	where := coreapi.Where()
	if badName(name) {
		refuse("job.Cron", "", where, "the name is empty or has a space, a quote or a control character: give the word the log and the errors call this job by, such as \"nightly-report\"")
	}
	if fn == nil {
		refuse("job.Cron", name, where, "fn is nil: give the function called at each time of the schedule")
	}
	sched, loc, fields, err := parseCronZone(spec)
	if err != nil {
		refuse("job.Cron", name, where, "spec %q is not a schedule: %v", spec, err)
	}
	c := &cronJob{name: name, spec: fields, sched: sched, loc: loc, fn: fn}
	return newTask(coreapi.JobSpec{
		Name: name,
		Start: func(ctx context.Context) error {
			c.begin(ctx)
			return nil
		},
		Stop: func(context.Context) error {
			c.end()
			return nil
		},
	})
}

// cronJob is the state of one Cron: when it is next due, the timer for it, and whether a run is
// going. Its timer function runs on the clock's goroutine and never blocks: a run is a goroutine.
type cronJob struct {
	name  string
	spec  string
	sched *cronSpec
	loc   *time.Location
	fn    func(context.Context) error

	ctx context.Context // the Service's life
	clk clock.Clock

	mu      sync.Mutex
	due     time.Time // the occurrence the armed timer is for; zero when none is armed
	gen     int64     // the generation of the armed timer, so a stopped timer's late call is ignored
	timer   clock.Timer
	running bool
	stopped bool
	wg      sync.WaitGroup // the runs in progress
}

// begin arms the first timer before Start returns, so a test that advances the clock right
// after bitetest.New cannot miss it.
func (c *cronJob) begin(ctx context.Context) {
	clk := clockOf(ctx)
	now := clk.Now()
	first, ok := c.sched.next(now, c.loc)
	if !ok {
		bites.Logger(ctx).Error("bites: job has no time to run at and is not scheduled", "job", c.name, "spec", c.spec, "zone", c.loc.String())
		return
	}
	bites.Logger(ctx).Info("bites: job scheduled", "job", c.name, "spec", c.spec, "zone", c.loc.String(), "next", first.In(c.loc))
	c.mu.Lock()
	c.ctx = ctx
	c.clk = clk
	c.stopped = false
	c.running = false
	c.armLocked(first, now)
	c.mu.Unlock()
}

// armLocked sets the timer for due, d from now. The caller holds mu.
func (c *cronJob) armLocked(due, now time.Time) {
	c.gen++
	g := c.gen
	c.due = due
	if c.timer != nil {
		c.timer.Stop()
	}
	c.timer = c.clk.AfterFunc(due.Sub(now), func() { c.fire(g) })
}

// fire is the timer: it decides what the occurrence that is due becomes (a run, or a skip that
// says why) and arms the next one before any run starts, so the schedule never waits for a job.
func (c *cronJob) fire(g int64) {
	c.mu.Lock()
	if c.stopped || g != c.gen || c.ctx.Err() != nil {
		c.mu.Unlock()
		return
	}
	ctx := c.ctx
	clk := c.clk
	log := bites.Logger(ctx)
	now := clk.Now()
	if now.Before(c.due) { // the clock was set back since the timer was armed
		due := c.due
		c.armLocked(due, now)
		c.mu.Unlock()
		log.Warn("bites: the clock went back before a job's time, it waits for the clock to reach it", "job", c.name, "due", due.In(c.loc), "now", now.In(c.loc))
		return
	}
	due := c.due
	late := now.Sub(due)
	busy := c.running
	run := !busy && late <= cronGrace
	// The next occurrence is the first after now that follows due. When due itself exceeded
	// cronGrace (a pause or clock jump), look from now-cronGrace so an intermediate occurrence
	// that IS within cronGrace is not skipped.
	from := now.Add(-time.Nanosecond)
	if !busy && late > cronGrace {
		from = now.Add(-cronGrace)
	}
	if from.Before(due) {
		from = due
	}
	next, ok := c.sched.next(from, c.loc)
	skipped := 0
	if ok {
		for x, more := c.sched.next(due, c.loc); more && x.Before(next) && skipped < cronCountSkipped; x, more = c.sched.next(x, c.loc) {
			skipped++
		}
		c.armLocked(next, now)
	} else {
		c.due = time.Time{}
	}
	if run {
		c.running = true
		c.wg.Add(1)
	}
	c.mu.Unlock()

	if !ok {
		log.Error("bites: job has no further time to run at and stops", "job", c.name, "spec", c.spec)
	}
	switch {
	case busy:
		log.Warn("bites: job skipped: its last run is still going", "job", c.name, "due", due.In(c.loc), "dropped", skipped+1)
	case !run:
		log.Warn("bites: job skipped: its time passed while the clock jumped or the process was paused", "job", c.name, "due", due.In(c.loc), "late", late.Round(time.Second), "grace", cronGrace, "dropped", skipped+1)
	default:
		go c.run(ctx, due, coreapi.RunClock(clk))
	}
}

// run calls fn and logs how it ended; release ends a test clock's hold on it (bitetest.Clock.Settle).
func (c *cronJob) run(parent context.Context, due time.Time, release func()) {
	defer release()
	defer c.wg.Done()
	defer func() {
		c.mu.Lock()
		c.running = false
		c.mu.Unlock()
	}()
	ctx := context.WithValue(parent, scheduledKey{}, due.UTC())
	if err := guard(ctx, c.name, "job", c.fn); err != nil && parent.Err() == nil {
		bites.Logger(parent).Warn("bites: job failed, trying again at its next time", "job", c.name, "due", due.In(c.loc), "err", err)
	}
}

// end stops the timer and waits for a run in progress; the app has cancelled its ctx.
func (c *cronJob) end() {
	c.mu.Lock()
	c.stopped = true
	if c.timer != nil {
		c.timer.Stop()
	}
	c.mu.Unlock()
	c.wg.Wait()
}
