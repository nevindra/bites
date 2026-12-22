package jobs

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nevindra/bites/job"
	"github.com/nevindra/bites/modules/sqlite"
)

// schedule is a periodic job: a kind, its arguments, and either an interval or a cron spec.
type schedule struct {
	name     string
	k        *kind
	args     []byte
	interval time.Duration // > 0 for Every, 0 for Cron

	cron     *cronSpec      // non-nil for Cron schedules
	loc      *time.Location // timezone for Cron schedules
	specText string

	// last is the last period/occurrence this process looked at or loaded from the periodic table;
	// since is the baseline for a brand-new Cron schedule with no row in the periodic table yet.
	// Read and written under Queue.mu.
	last       time.Time
	since      time.Time
	cronLoaded bool
}

// ScheduleOptions are the settings of one schedule, given to Kind.Every and Kind.Cron. The zero
// value is valid.
type ScheduleOptions struct {
	// Name names the schedule in the periodic table, in the unique key of the jobs it enqueues
	// ("<name>@<unix seconds>", with a fraction for a period that does not start on a whole second)
	// and in the logs. Empty means the kind's name, which is what a kind with one schedule should
	// use: a schedule is named by its kind. Give a Name to a second schedule of the same kind (the second schedule is refused without one), or to a name kept
	// from before the kind was renamed. A plain name: letters, digits and ".", "_", ":", "-",
	// starting with a letter or digit, at most 100 bytes. It is the key of the schedule's last
	// period, so changing it makes a new schedule whose current period runs at once.
	Name string
}

// scheduleName is the name of a schedule of k: the option's, else the kind's.
func scheduleName(k *kind, opts []ScheduleOptions) (string, string) {
	switch len(opts) {
	case 0:
		return k.name, ""
	case 1:
		if opts[0].Name != "" {
			return opts[0].Name, ""
		}
		return k.name, ""
	}
	return k.name, fmt.Sprintf("%d options values were given; give one ScheduleOptions", len(opts))
}

// Every makes a job of the kind with args be enqueued once in every period of interval: the
// periods are counted from the zero time in UTC (an interval of 24 hours is a UTC day, one of an
// hour starts on the hour), and the period is recorded in the periodic table (a row per schedule,
// its last period) in the transaction that enqueues the job, so a restart, or a second process on
// the same file, never enqueues a period twice. The job's ScheduledAt is the start of its period,
// its UniqueKey is the schedule's name (the kind's, unless ScheduleOptions.Name says another), "@"
// and the period's Unix seconds (with a fraction, "report@1767225600.25", when an interval with a
// part of a second makes the period start between two), and it has the kind's queue and attempts.
//
// A period is seen at the Worker's poll (PollEvery) and by Work, so the job is enqueued within a
// poll of the period's start; when interval is shorter than Options.PollEvery, the Worker logs a
// warning at start because the schedule runs at most once per PollEvery unless woken. A period in
// which the process was stopped is enqueued when it starts again, once, and the periods before it
// are not. A new schedule's current period runs at once. For a time of day in a time zone, use
// Cron.
//
// Every panics, naming the line that called it, when the schedule's name is not a plain name or is
// the name of another schedule of the Queue (a second schedule of a kind needs its own
// ScheduleOptions.Name), interval is not positive, args do not encode as JSON, more than one
// ScheduleOptions is given, or the Queue's Worker has started.
func (k *Kind[T]) Every(interval time.Duration, args T, opts ...ScheduleOptions) {
	where := callerWhere(2)
	name, bad := scheduleName(k.k, opts)
	if bad != "" {
		panic(fmt.Sprintf("sqlite/jobs: Kind(%q).Every: %s\n\tregistered at %s", k.k.name, bad, where))
	}
	if interval <= 0 {
		panic(fmt.Sprintf("sqlite/jobs: Kind(%q).Every(%q): the interval %v is not positive: give a positive duration\n\tregistered at %s", k.k.name, name, interval, where))
	}
	k.c.addSchedule(where, "Every", k.k, name, opts, args, interval, "", nil, nil)
}

// Cron makes a job of the kind with args be enqueued at each time of spec: the Worker (or Work)
// looks for the latest occurrence up to now, on Options.Clock or the machine's, and records it in
// the periodic table (a row per schedule, its last occurrence) in the transaction that enqueues the
// job, so an occurrence is enqueued once across a restart, and when the next release starts on the
// file while the last still runs.
//
// An occurrence that came while no Worker ran is not lost, unlike a job.Cron's: the latest one
// missed is enqueued once, however late, when a Worker starts, and the older ones are skipped. A
// nightly job whose process was down over 02:00 and is back at 09:00 runs at 09:00. When a late run
// is worth nothing, compare the time with the job's ScheduledAt in the handler and return nil:
// if time.Since(job.ScheduledAt) > time.Hour { return nil }. A schedule that has never been recorded
// has missed nothing: its first occurrence is the next one.
//
// spec starts with its time zone and has the five fields and the daylight-saving rule of job.Cron:
// "CRON_TZ=Asia/Jakarta 0 2 * * *" (TZ= is read too), required, never Local; the zone is looked up
// with time.LoadLocation, so a binary on an image with no zoneinfo imports time/tzdata (a blank
// import in main) or is built with -tags timetzdata. The job's ScheduledAt is the occurrence, its
// UniqueKey is the schedule's name (the kind's, unless ScheduleOptions.Name says another), "@" and
// the occurrence's Unix seconds, and it has the kind's queue and attempts. The schedule starts and
// stops with the Queue's Worker, so a process that registers the kind and does not add the Worker
// runs no schedule.
//
// Cron panics, naming the line that called it, for what job.Cron refuses (a spec with no time
// zone, an unknown zone or Local, a spec that is not a schedule), when the schedule's name is not a
// plain name or is the name of another schedule of the Queue (a second schedule of a kind needs
// its own ScheduleOptions.Name), args do not encode as JSON, more than one ScheduleOptions is
// given, or the Queue's Worker has started.
func (k *Kind[T]) Cron(spec string, args T, opts ...ScheduleOptions) {
	where := callerWhere(2)
	name, bad := scheduleName(k.k, opts)
	if bad != "" {
		panic(fmt.Sprintf("sqlite/jobs: Kind(%q).Cron: %s\n\tregistered at %s", k.k.name, bad, where))
	}
	// Validate spec with job.Cron so every refusal message matches job.Cron verbatim.
	func() {
		defer func() {
			if v := recover(); v != nil {
				msg, _, _ := strings.Cut(fmt.Sprint(v), "\n\tregistered at ")
				panic(fmt.Sprintf("sqlite/jobs: Kind(%q).Cron(%q): %s\n\tregistered at %s", k.k.name, name, msg, where))
			}
		}()
		_ = job.Cron("sqlitejobs-"+name, spec, func(context.Context) error { return nil })
	}()
	sched, loc, fields, err := parseCronZone(spec)
	if err != nil {
		panic(fmt.Sprintf("sqlite/jobs: Kind(%q).Cron(%q): spec %q is not a schedule: %v\n\tregistered at %s", k.k.name, name, spec, err, where))
	}
	k.c.addSchedule(where, "Cron", k.k, name, opts, args, 0, fields, sched, loc)
}

func (c *Queue) addSchedule(where, method string, k *kind, name string, opts []ScheduleOptions, args any, interval time.Duration, specText string, cron *cronSpec, loc *time.Location) {
	fail := func(format string, a ...any) {
		panic(fmt.Sprintf("sqlite/jobs: Kind(%q).%s(%q): %s\n\tregistered at %s", k.name, method, name, fmt.Sprintf(format, a...), where))
	}
	if !plainName.MatchString(name) {
		fail("the name is not a plain name: give letters, digits and \".\", \"_\", \":\", \"-\", starting with a letter or digit, at most 100 bytes, such as \"nightly-report\"")
	}
	b, err := json.Marshal(args)
	if err != nil {
		fail("the arguments do not encode as JSON: %v", err)
	}
	if len(b) > MaxArgs {
		fail("the arguments are %d bytes of JSON, over MaxArgs (%d)", len(b), MaxArgs)
	}
	s := &schedule{name: name, k: k, args: b, interval: interval, cron: cron, loc: loc, specText: specText}
	if cron != nil {
		s.since = c.now().UTC()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started {
		fail("the Queue's Worker has started: add every schedule before the app serves")
	}
	if _, dup := c.schedules[name]; dup {
		if len(opts) == 0 || opts[0].Name == "" {
			fail("a schedule named %q exists: a schedule is named by its kind, so a second schedule of the kind needs its own name: pass ScheduleOptions{Name: \"...\"}", name)
		}
		fail("a schedule named %q exists: a name is one schedule; give this one another ScheduleOptions.Name", name)
	}
	c.schedules[name] = s
	if cron != nil {
		c.crons = append(c.crons, s)
	}
}

// enqueuePeriodic enqueues the job of each interval or cron schedule whose current/missed period
// this process has not recorded yet.
func (c *Queue) enqueuePeriodic(ctx context.Context) error {
	type duePeriod struct {
		s      *schedule
		period time.Time
	}
	var due []duePeriod
	var needLoad []*schedule
	now := c.now().UTC()
	c.mu.Lock()
	for _, s := range c.schedules {
		if s.interval > 0 {
			if period := now.Truncate(s.interval); period.After(s.last) {
				due = append(due, duePeriod{s: s, period: period})
			}
			continue
		}
		if s.cron != nil {
			if !s.cronLoaded {
				needLoad = append(needLoad, s)
				continue
			}
			after := s.last
			if after.IsZero() {
				after = s.since
			}
			if occ, ok := s.cron.latestIn(after, now, s.loc); ok {
				due = append(due, duePeriod{s: s, period: occ})
			}
		}
	}
	c.mu.Unlock()

	var errs []error
	for _, s := range needLoad {
		dbPeriod, err := c.st.qPeriodGet.One(ctx, c.db, s.name)
		if err != nil && !errors.Is(err, sqlite.ErrNotFound) {
			errs = append(errs, fmt.Errorf("sqlite/jobs: schedule %s: %w", s.name, schemaBehind(err)))
			continue
		}
		c.mu.Lock()
		s.cronLoaded = true
		if err == nil && dbPeriod.After(s.last) {
			s.last = dbPeriod.UTC()
		}
		if s.since.IsZero() {
			s.since = now
		}
		after := s.last
		if after.IsZero() {
			after = s.since
		}
		c.mu.Unlock()
		if occ, ok := s.cron.latestIn(after, now, s.loc); ok {
			due = append(due, duePeriod{s: s, period: occ})
		}
	}

	for _, d := range due {
		if _, err := c.claimPeriod(ctx, d.s, d.period); err != nil {
			errs = append(errs, err)
			continue
		}
		c.mu.Lock()
		if d.period.After(d.s.last) {
			d.s.last = d.period
		}
		c.mu.Unlock()
	}
	return errors.Join(errs...)
}

// claimPeriod records period as the last of s and enqueues its job, in one sqlite.WithTx, unless a
// process recorded it (or a later one) first, and wakes the Worker once it has committed. It
// reports whether this call enqueued it.
func (c *Queue) claimPeriod(ctx context.Context, s *schedule, period time.Time) (bool, error) {
	won := false
	var e Enqueued
	var key string
	err := busy(ctx, func() error {
		won = false
		e = Enqueued{}
		return sqlite.WithTx(ctx, c.db, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
			_, err := c.st.qPeriod.One(ctx, tx, s.name, period)
			if errors.Is(err, sqlite.ErrNotFound) {
				return nil
			}
			if err != nil {
				return schemaBehind(err)
			}
			key = periodKey(s.name, period)
			if e, _, err = c.enqueue(ctx, tx, s.k, s.args, EnqueueOptions{RunAt: period, UniqueKey: key}); err != nil {
				return err
			}
			won = !e.Duplicate
			return nil
		})
	})
	if err != nil {
		return false, fmt.Errorf("sqlite/jobs: schedule %s: %w", s.name, err)
	}
	if e.Duplicate {
		c.log().Warn("sqlite/jobs: a periodic job was not enqueued: a job of the kind that has not finished holds its unique key, so this period is that job's", "schedule", s.name, "kind", s.k.name, "period", period, "key", key, "id", e.ID.String())
	}
	if won {
		c.log().Debug("sqlite/jobs: periodic job enqueued", "schedule", s.name, "kind", s.k.name, "period", period)
		c.poke(s.k.queue)
	}
	return won, nil
}

// periodKey is the UniqueKey of the job of a period: the schedule's name, "@" and the period's Unix
// seconds, with the fraction of a second when the period does not start on a whole one, so that the
// periods of an interval under a second have a key each.
func periodKey(name string, period time.Time) string {
	key := name + "@" + strconv.FormatInt(period.Unix(), 10)
	if ns := period.Nanosecond(); ns != 0 {
		key += strings.TrimRight(fmt.Sprintf(".%09d", ns), "0")
	}
	return key
}
