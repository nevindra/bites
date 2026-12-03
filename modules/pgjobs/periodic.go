package pgjobs

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites"
)

// schedule is a periodic job: a kind, its arguments, and either an interval or a cron spec.
type schedule struct {
	name     string
	k        *kind
	args     []byte
	interval time.Duration // zero for a cron schedule, which bites.Cron drives

	last time.Time // the last period this instance looked at; read and written by one goroutine at a time under Queue.mu
}

// ScheduleOptions are the settings of one schedule, given to Kind.Every and Kind.Cron. The zero
// value is valid.
type ScheduleOptions struct {
	// Name names the schedule in the periodic table, in the unique key of the jobs it enqueues
	// ("<name>@<unix seconds>") and in the logs. Empty means the kind's name, which is what a kind
	// with one schedule should use: a schedule is named by its kind. Give a Name to a second
	// schedule of the same kind (the second schedule is refused without one), or to a name kept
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

// Every makes a job of the kind with args be enqueued once in every period of interval, across
// every instance of the application, with no leader: the periods are counted from the zero time in
// UTC (an interval of 24 hours is a UTC day, one of an hour starts on the hour), and the instance
// that first sees a period records it in the periodic table, in the transaction that enqueues the
// job, so no other instance enqueues it again. The job's ScheduledAt is the start of its period,
// its UniqueKey is the schedule's name (the kind's, unless ScheduleOptions.Name says another), "@"
// and the period's Unix seconds, and it has the kind's queue and attempts.
//
// A period is seen at the Worker's poll (PollEvery) and by Work, so the job is enqueued within a
// poll of the period's start; a period in which no instance ran (all of them stopped) is enqueued
// when the first one starts, once, and the periods before it are not. A new schedule's current
// period runs at once. For a time of day in a time zone, use Cron.
//
// Every panics, naming the line that called it, when the schedule's name is not a plain name or is
// the name of another schedule of the Queue (a second schedule of a kind needs its own
// ScheduleOptions.Name), interval is under PollEvery, args do not encode as JSON, more than one
// ScheduleOptions is given, or the Queue's Worker has started.
func (k *Kind[T]) Every(interval time.Duration, args T, opts ...ScheduleOptions) {
	where := callerWhere(2)
	name, bad := scheduleName(k.k, opts)
	if bad != "" {
		panic(fmt.Sprintf("pgjobs: Kind(%q).Every: %s\n\tregistered at %s", k.k.name, bad, where))
	}
	if interval < k.c.opt.PollEvery {
		panic(fmt.Sprintf("pgjobs: Kind(%q).Every(%q): the interval %v is under PollEvery (%v): give at least PollEvery, which is how often the periods are looked at\n\tregistered at %s", k.k.name, name, interval, k.c.opt.PollEvery, where))
	}
	k.c.addSchedule(where, "Every", k.k, name, opts, args, interval, nil)
}

// Cron makes a job of the kind with args be enqueued at each time of spec, across every instance
// of the application, with no leader: each instance runs a bites.Cron (the zone and the five
// fields of cron, the daylight-saving rule and the skipped late runs of ADR 0092) on the app's
// clock, and the instance that first records an occurrence in the periodic table, in the
// transaction that enqueues the job, is the one whose job is stored. spec starts with its time
// zone, as bites.Cron reads it: "CRON_TZ=Asia/Jakarta 0 2 * * *" (TZ= is read too), required,
// never Local; the zone is looked up with time.LoadLocation, so a binary on an image with no
// zoneinfo imports time/tzdata. The job's ScheduledAt is the occurrence, its UniqueKey is the
// schedule's name (the kind's, unless ScheduleOptions.Name says another), "@" and the occurrence's
// Unix seconds, and it has the kind's queue and attempts. The schedule starts and stops with the
// Queue's Worker, so a process that registers the kind and does not add the Worker (the web role
// of an application) runs no schedule.
//
// Cron panics, naming the line that called it, for what bites.Cron refuses (a spec with no time
// zone, an unknown zone or Local, a spec that is not a schedule), when the schedule's name is not a
// plain name or is the name of another schedule of the Queue (a second schedule of a kind needs
// its own ScheduleOptions.Name), args do not encode as JSON, more than one ScheduleOptions is
// given, or the Queue's Worker has started.
func (k *Kind[T]) Cron(spec string, args T, opts ...ScheduleOptions) {
	where := callerWhere(2)
	name, bad := scheduleName(k.k, opts)
	if bad != "" {
		panic(fmt.Sprintf("pgjobs: Kind(%q).Cron: %s\n\tregistered at %s", k.k.name, bad, where))
	}
	k.c.addSchedule(where, "Cron", k.k, name, opts, args, 0, func(s *schedule) bites.Service {
		var svc bites.Service
		func() {
			defer func() {
				if v := recover(); v != nil {
					msg, _, _ := strings.Cut(fmt.Sprint(v), "\n\tregistered at ")
					panic(fmt.Sprintf("pgjobs: Kind(%q).Cron(%q): %s\n\tregistered at %s", k.k.name, name, msg, where))
				}
			}()
			svc = taskService("pgjobs-"+name, bites.Cron("pgjobs-"+name, spec, func(ctx context.Context) error {
				_, err := k.c.claimPeriod(ctx, s, bites.ScheduledAt(ctx))
				return err
			}))
		}()
		return svc
	})
}

func (c *Queue) addSchedule(where, method string, k *kind, name string, opts []ScheduleOptions, args any, interval time.Duration, cron func(*schedule) bites.Service) {
	fail := func(format string, a ...any) {
		panic(fmt.Sprintf("pgjobs: Kind(%q).%s(%q): %s\n\tregistered at %s", k.name, method, name, fmt.Sprintf(format, a...), where))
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
	s := &schedule{name: name, k: k, args: b, interval: interval}
	var svc bites.Service
	if cron != nil {
		svc = cron(s)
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
		c.crons = append(c.crons, svc)
	}
}

// enqueuePeriodic enqueues the job of each interval schedule whose current period this instance has
// not looked at yet.
func (c *Queue) enqueuePeriodic(ctx context.Context) error {
	c.mu.Lock()
	var due []*schedule
	now := c.now().UTC()
	for _, s := range c.schedules {
		if s.interval > 0 && now.Truncate(s.interval).After(s.last) {
			due = append(due, s)
		}
	}
	c.mu.Unlock()
	var errs []error
	for _, s := range due {
		period := now.Truncate(s.interval)
		if _, err := c.claimPeriod(ctx, s, period); err != nil {
			errs = append(errs, err)
			continue
		}
		c.mu.Lock()
		if period.After(s.last) {
			s.last = period
		}
		c.mu.Unlock()
	}
	return errors.Join(errs...)
}

// claimPeriod records period as the last of s and enqueues its job, in one transaction, unless an
// instance recorded it (or a later one) first. It reports whether this instance enqueued it.
func (c *Queue) claimPeriod(ctx context.Context, s *schedule, period time.Time) (bool, error) {
	tx, err := c.opt.DB.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("pgjobs: schedule %s: %w", s.name, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var won bool
	err = tx.QueryRow(ctx, c.q.period, s.name, period).Scan(&won)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("pgjobs: schedule %s: %w", s.name, err)
	}
	key := s.name + "@" + strconv.FormatInt(period.Unix(), 10)
	if _, err := c.enqueue(ctx, tx, s.k, s.args, EnqueueOptions{RunAt: period, UniqueKey: key}); err != nil {
		return false, fmt.Errorf("pgjobs: schedule %s: %w", s.name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("pgjobs: schedule %s: %w", s.name, err)
	}
	c.log().Debug("pgjobs: periodic job enqueued", "schedule", s.name, "kind", s.k.name, "period", period)
	return true, nil
}

// taskService runs t as the bites.Service named name: Start runs it on its own goroutine with
// the app's life context, Stop cancels it and waits for its work in progress. It is how this
// module's Service is built from a bites.Task while modules still return a Service.
func taskService(name string, t bites.Task) bites.Service {
	var cancel context.CancelFunc
	var done chan error
	return bites.Service{
		Name: name,
		Start: func(life context.Context) error {
			ctx, c := context.WithCancel(life)
			cancel, done = c, make(chan error, 1)
			go func() { done <- t.Run(ctx) }()
			return nil
		},
		Stop: func(ctx context.Context) error {
			if cancel == nil {
				return nil
			}
			cancel()
			select {
			case err := <-done:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
}
