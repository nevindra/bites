package jobs

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/internal/checkhook"
	"github.com/nevindra/bites/observe"
	"github.com/nevindra/bites/realtime"
)

// Job is one job of a kind as its handler gets it: its arguments decoded into T and where it stands.
type Job[T any] struct {
	// ID is the job's id, the same on every attempt.
	ID uuid.UUID
	// Kind is the name the kind was registered with.
	Kind string
	// Queue is the queue the job was claimed from.
	Queue string
	// Args are the arguments it was enqueued with, decoded from JSON.
	Args T
	// Attempt is which attempt this is: 1 on the first run. A snooze and a release at shutdown do
	// not count; a lease that ran out does.
	Attempt int
	// MaxAttempts is how many attempts the job has in all; when Attempt equals it and the handler
	// returns an error, the job fails for good.
	MaxAttempts int
	// Priority is the priority it was enqueued with.
	Priority int
	// UniqueKey is the unique key it was enqueued with, empty when none. A periodic job's is its
	// schedule's name, "@" and the Unix seconds of its period.
	UniqueKey string
	// LimitKey is the key it was enqueued with, empty when none.
	LimitKey string
	// ScheduledAt is when the job was first due: the time it was enqueued, its RunAt or its Delay,
	// or the start of its period for a periodic job. A retry or a snooze does not change it, so it
	// is the value to key an idempotent write on ("the report of this period").
	ScheduledAt time.Time
	// CreatedAt is when it was enqueued.
	CreatedAt time.Time

	own *owned // the attempt this Job was given to; nil for a Job a test made
}

// owned is what a Job knows of the attempt it was given to: the Queue and the claim token.
type owned struct {
	c     *Queue
	claim [16]byte
}

// Fence makes tx's writes count only while this attempt still holds the job: it checks, in tx, that
// the job is running under this attempt's claim, and keeps a lock on the job's row until tx ends, so
// no other worker can take the job back (its lease ran out) before tx commits or rolls back. It
// returns an error wrapping ErrLost when the job is no longer this attempt's (its lease ran out and
// it was taken back, or it was cancelled): roll tx back then, and return.
//
// Use it in a handler whose writes must never land from a run that lost its job, since a lease
// that runs out while a slow handler still works lets a second run start beside it: begin tx, call
// Fence, write, commit. The lock is light: the heartbeat goes on beside it and only the taking back
// waits, so a lease that runs out while tx is open takes the job back once tx has ended. Fence
// does not complete the job; Complete does both.
//
// tx is a pg.Tx, so a pool given by mistake does not compile: give the one pg.WithTx hands its
// function, or one you began with Pool.Begin.
func (j Job[T]) Fence(ctx context.Context, tx pg.Tx) error {
	if err := j.own.check("Fence", tx); err != nil {
		return err
	}
	var got bool
	err := tx.QueryRow(ctx, j.own.c.q.fence, [16]byte(j.ID), j.own.claim).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("pg/jobs: Job.Fence: job %s: %w", j.ID, ErrLost)
	}
	if err != nil {
		return fmt.Errorf("pg/jobs: Job.Fence: job %s: %w", j.ID, err)
	}
	return nil
}

// Complete marks the job completed in tx, the handler's own transaction, so the job's effect and
// its completion commit together or not at all: a crash after the commit does not run the job
// again, and a rollback leaves it running as if Complete had not been called. It is a Fence too:
// an error wrapping ErrLost means the job is no longer this attempt's, and tx must be rolled back.
//
// Call it last, just before the commit (the return of pg.WithTx's function): it holds the job's
// row until tx ends, and the heartbeat passes over a row another transaction holds, so while tx stays
// open after Complete this job's lease is not extended, and its ctx is cancelled with ErrLost, tx
// with it, if the lease runs out first. After a commit the handler returns nil; an error it returns then is logged and not recorded,
// since the job has completed, and a Snooze returned then does not run it again. A job completed this way is counted, observed and pruned as any
// completed job.
//
// tx is a pg.Tx, so a pool given by mistake does not compile:
//
//	return pg.WithTx(ctx, pool, pg.TxOptions{}, func(tx pg.Tx) error {
//		// the job's writes, on tx
//		return job.Complete(ctx, tx)
//	})
func (j Job[T]) Complete(ctx context.Context, tx pg.Tx) error {
	if err := j.own.check("Complete", tx); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, j.own.c.q.completeIn, [16]byte(j.ID), j.own.claim, j.own.c.at())
	if err != nil {
		return fmt.Errorf("pg/jobs: Job.Complete: job %s: %w", j.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("pg/jobs: Job.Complete: job %s: %w", j.ID, ErrLost)
	}
	return nil
}

// Fail marks the job failed for good in tx, the handler's own transaction, with cause as its last
// error, so the domain row's failure state and the job's terminal failure commit together or not
// at all: a concurrent Retry never sees a window where the domain row is failed while the job is
// still running, and a rollback leaves the job running as if Fail had not been called. It is a
// Fence too: an error wrapping ErrLost means the job is no longer this attempt's, and tx must be
// rolled back.
//
// Call it last, just before the commit (the return of pg.WithTx's function), for the same reason
// as Complete: it holds the job's row until tx ends. After a commit the handler returns nil (the
// return value of pg.WithTx) or jobs.Fail(cause); the job stays failed either way, and a Snooze
// returned then does not run it again. A nil cause is refused with an error naming Job.Complete.
//
// tx is a pg.Tx, so a pool given by mistake does not compile:
//
//	return pg.WithTx(ctx, pool, pg.TxOptions{}, func(tx pg.Tx) error {
//		// mark the domain row failed on tx
//		return job.Fail(ctx, tx, cause)
//	})
func (j Job[T]) Fail(ctx context.Context, tx pg.Tx, cause error) error {
	if err := j.own.check("Fail", tx); err != nil {
		return err
	}
	if cause == nil {
		return fmt.Errorf("pg/jobs: Job.Fail: job %s: err is nil: give the error that says why the job failed, or call Job.Complete when it succeeded", j.ID)
	}
	tag, err := tx.Exec(ctx, j.own.c.q.failIn, [16]byte(j.ID), j.own.claim, j.own.c.at(), clean(j.own.c.readable(Record{ID: j.ID, Kind: j.Kind, Attempt: j.Attempt}, cause).Error()))
	if err != nil {
		return fmt.Errorf("pg/jobs: Job.Fail: job %s: %w", j.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("pg/jobs: Job.Fail: job %s: %w", j.ID, ErrLost)
	}
	return nil
}

// check refuses a Job that was not given to a handler by pg/jobs, and a nil tx.
func (o *owned) check(method string, tx pg.Tx) error {
	if o == nil {
		return fmt.Errorf("pg/jobs: Job.%s: this Job was not given to a handler by pg/jobs, so it holds no claim to check; call it on the Job the handler received", method)
	}
	if tx == nil {
		return fmt.Errorf("pg/jobs: Job.%s: tx is nil: give the transaction of the handler's writes, begun on the same database as the jobs table", method)
	}
	return nil
}

// NamedQueue is one of the queues the Queue was declared with (Options.Queues), made by
// Queue.Named. KindOptions.Queue and EnqueueOptions.Queue take it and not a string, so a name that
// is not declared is refused where Named is called, at Registration, and cannot be written at an
// Enqueue at all: a string does not compile there. The zero value is "no queue given": the kind's
// own for an enqueue, DefaultQueue for a kind. It is comparable, and may be kept in a variable or
// a struct field for the life of the Queue.
type NamedQueue struct {
	q    *Queue
	name string
}

// String is the queue's name, such as "mail"; empty for the zero value.
func (n NamedQueue) String() string { return n.name }

// Named returns the queue called name, one of the keys of Options.Queues, to give to
// KindOptions.Queue and EnqueueOptions.Queue. Call it where the kinds are registered and keep the
// value; it panics, naming the line that called it, when name is not declared (the message lists
// the declared names and says to add it to Options.Queues).
func (c *Queue) Named(name string) NamedQueue {
	if _, ok := c.opt.Queues[name]; !ok {
		panic(fmt.Sprintf("pg/jobs.Queue.Named(%q): the queue is not one of Options.Queues (%s): add it there, as Queues: map[string]int{%q: <workers>}, or name one of them\n\tregistered at %s", name, strings.Join(c.queues, ", "), name, callerWhere(2)))
	}
	return NamedQueue{q: c, name: name}
}

// KindOptions are the settings of one kind, given to Queue.Kind. The zero value is valid.
type KindOptions struct {
	// Queue is the queue the kind's jobs are enqueued on unless an enqueue names another: give
	// q.Named("mail"), a queue of Options.Queues. The zero value means DefaultQueue, which must
	// then be one of Options.Queues (it is when Queues is empty).
	Queue NamedQueue
	// MaxAttempts is how many attempts a job of the kind has unless its enqueue says. Zero means
	// DefaultMaxAttempts (20); 1 means it is never tried again. At most math.MaxInt32, what its
	// column holds: Kind refuses more.
	MaxAttempts int
	// Timeout is how long one attempt may run: its ctx is cancelled then, with
	// context.DeadlineExceeded, and an attempt that returns an error after it is a failed attempt.
	// Zero means DefaultTimeout (one minute). A job that may take longer says so here; there is no
	// attempt whose ctx has no timeout. The next attempt comes after Backoff, as after any failed one;
	// a panic in Backoff is recovered and logged. Go cannot stop a handler that ignores its ctx: it
	// keeps its worker, and its job from every other instance, until it returns. One still running 5
	// seconds past its Timeout is logged at Error with its id, and again once a minute.
	Timeout time.Duration
	// Backoff is how long to wait before the next attempt after attempt n failed (n is 1 after the
	// first). Nil means DefaultBackoff. A function that returns a negative time is read as zero.
	// Kind calls it for each attempt that a wait follows (1 to MaxAttempts-1, at most 1000) and
	// refuses one that panics. An enqueue may give its job more attempts than the kind has: a
	// panic then is recovered and logged at Error, and the job waits the time of DefaultBackoff.
	Backoff func(attempt int) time.Duration
	// MaxRunningPerKey is how many jobs of the kind with one EnqueueOptions.LimitKey run at
	// once, across every instance: "one upload per user at a time" is 1. A job whose key has no
	// free place waits, available, and is claimed when one ends; it is not snoozed or counted.
	// Zero means no limit, and an Enqueue with a LimitKey is then refused. Every instance
	// that registers the kind must give the same number. A job enqueued with no LimitKey is not
	// limited, one a schedule enqueued included. The claims of a queue that has such a kind take a
	// lock on the queue, one instance at a time: give limited kinds a queue of their own when their
	// queue is busy. The jobs stored in a queue before the kind moved from it keep the limit there;
	// while one key has jobs in both queues, two instances that claim one from each at the same
	// moment may both start theirs. The limit counts running rows, not handlers: a handler still at
	// work after its job was cancelled, completed with Job.Complete or taken back after its lease
	// frees its place early, so one more than the limit may run for that while.
	MaxRunningPerKey int
}

// EnqueueOptions are the settings of one Enqueue. The zero value is valid: due now, on the kind's
// queue, at priority 0, with the kind's attempts and no unique key.
type EnqueueOptions struct {
	// RunAt is when the job becomes due. Zero means now. A time in the past is due at once.
	RunAt time.Time
	// Delay makes the job due this long from now, on the database's time (Options.Clock's when
	// given). Give RunAt or Delay, not both; a negative Delay is refused.
	Delay time.Duration
	// Queue is the queue the job goes on: give q.Named("mail"), made by the Queue the kind belongs
	// to. The zero value means the kind's. One made by another Queue is refused by Enqueue.
	Queue NamedQueue
	// Priority orders the due jobs of one queue: a higher one is claimed first, and jobs of one
	// priority by the time they became due, then by id. Between -100 and 100; zero by default.
	Priority int
	// MaxAttempts is how many attempts this job has in all. Zero means the kind's. At most
	// math.MaxInt32, what its column holds: Enqueue refuses more.
	MaxAttempts int
	// LimitKey, when not empty, limits how many jobs of the kind with this key run at once,
	// to the kind's MaxRunningPerKey, across every instance: the id of the user, the device, the
	// account whose work must not run side by side. Unlike UniqueKey it stores every job; it keeps
	// them from running together. At most 512 bytes of UTF-8 with no NUL; refused for a kind with
	// no MaxRunningPerKey, and with a Queue other than the kind's.
	LimitKey string
	// UniqueKey, when not empty, makes this Enqueue store nothing while a job of the same kind
	// with the same key is available (due or waiting for its time, a retry included) or running:
	// Enqueue then returns that job's id with Duplicate set. Once the job has completed, failed or
	// been cancelled, the key is free again. At most 512 bytes of UTF-8 with no NUL.
	UniqueKey string
}

// Enqueued is what Enqueue did.
type Enqueued struct {
	// ID is the id of the job stored, or, when Duplicate, of the job that already holds the key.
	ID uuid.UUID
	// Duplicate is true when a job of the kind with the same UniqueKey was available or running,
	// and nothing was stored.
	Duplicate bool
}

// Kind is a registered kind of job with arguments of type T: the handle Enqueue is called on, so a
// job can only be enqueued for a kind that exists, with arguments of its type. Make one with
// Queue.Kind.
type Kind[T any] struct {
	c *Queue
	k *kind
}

// kind is what the Queue keeps of a registered kind.
type kind struct {
	name        string
	queue       string
	maxAttempts int
	timeout     time.Duration
	backoff     func(int) time.Duration
	maxPerKey   int                                                   // 0: no limit
	run         func(ctx context.Context, r Record, own *owned) error // decodes the arguments and calls the handler
}

// Kind adds a kind named name to the Queue, whose jobs carry arguments of type T and are run by handle,
// and returns the Kind to enqueue them with. Register every kind before the Worker starts, in
// every process that enqueues or runs it (a web process registers kinds to enqueue them and does
// not add the Worker).
//
// handle returns nil when the job is done. Any other error is a failed attempt, tried again after
// the kind's Backoff until its MaxAttempts are spent, after which the job is kept as failed with
// that error; Fail(err) fails it at once, and Snooze(d) runs it again after d without counting an
// attempt. A panic is a failed attempt too, logged with its stack. Delivery is at least once (a
// job whose instance died mid-run is run again), so handle must be idempotent: key what it writes
// on job.ID or job.ScheduledAt.
//
// A write to this database keyed on job.ID (a unique column, ON CONFLICT DO NOTHING) happens once.
// An effect outside it (a mail, a call to another service) cannot be made to happen once by the queue: an
// instance that dies after the effect and before the job is marked done runs it again. Pass
// job.ID.String() to the other service as its idempotency key when it takes one (most mail and
// payment APIs do), which makes the second call a no-op there:
//
//	return mailer.Send(ctx, job.Args.Email, text, job.ID.String())
//
// Without such a key, a claim row written before the effect (INSERT ... ON CONFLICT DO NOTHING on
// job.ID) narrows the window to a death between the claim and the effect, and does not close it.
//
// The arguments are encoded with encoding/json/v2 when enqueued and decoded into T for each
// attempt; a job whose arguments do not decode fails at once with the decoding error.
//
// Kind panics, naming the line that called it, when name is not a plain name (letters,
// digits, ".", "_", ":", "-", at most 100 bytes), a kind of that name is registered, handle is
// nil, the zero T cannot be encoded as JSON, the queue is not one of Options.Queues, MaxAttempts
// or Timeout is negative, Backoff panics for one of the kind's attempts, more than one KindOptions
// is given, or the Queue's Worker has started.
func (c *Queue) Kind[T any](name string, handle func(ctx context.Context, job Job[T]) error, opts ...KindOptions) *Kind[T] {
	where := callerWhere(2)
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("pg/jobs.Queue.Kind(%q): %s\n\tregistered at %s", name, fmt.Sprintf(format, args...), where))
	}
	if !plainName.MatchString(name) {
		fail("the name is not a plain name: give letters, digits and \".\", \"_\", \":\", \"-\", starting with a letter or digit, at most 100 bytes, such as \"send-mail\"")
	}
	if handle == nil {
		fail("handle is nil: give the function that runs one job of the kind")
	}
	var o KindOptions
	switch len(opts) {
	case 0:
	case 1:
		o = opts[0]
	default:
		fail("%d options values were given; give one KindOptions", len(opts))
	}
	var zero T
	if _, err := json.Marshal(zero); err != nil {
		fail("the arguments type %T cannot be encoded as JSON: %v; give a type of JSON values, such as a struct of strings and numbers", zero, err)
	}
	queue := DefaultQueue
	switch {
	case o.Queue.q == nil && o.Queue.name == "":
		if _, ok := c.opt.Queues[DefaultQueue]; !ok {
			fail("KindOptions.Queue is not given and the queue %q is not one of Options.Queues (%s): give Queue: q.Named(...) with one of them, or add %q there", DefaultQueue, strings.Join(c.queues, ", "), DefaultQueue)
		}
	case o.Queue.q != c:
		fail("KindOptions.Queue %q was made by another Queue: call Named on the Queue the kind is registered on", o.Queue.name)
	default:
		queue = o.Queue.name
	}
	if o.MaxAttempts < 0 || o.Timeout < 0 {
		fail("MaxAttempts %d or Timeout %v is negative: give a positive value, or zero for the default", o.MaxAttempts, o.Timeout)
	}
	if o.MaxAttempts > math.MaxInt32 {
		fail("MaxAttempts is %d, more than the integer column of the jobs table holds: give at most %d", o.MaxAttempts, math.MaxInt32)
	}
	if o.MaxRunningPerKey < 0 {
		fail("MaxRunningPerKey is %d: give how many jobs of one key run at once (at least 1), or zero for no limit", o.MaxRunningPerKey)
	}
	if o.MaxAttempts == 0 {
		o.MaxAttempts = DefaultMaxAttempts
	}
	if o.Timeout == 0 {
		o.Timeout = DefaultTimeout
	}
	if o.Backoff == nil {
		o.Backoff = DefaultBackoff
	} else if attempt, v := backoffPanic(o.Backoff, o.MaxAttempts); v != nil {
		fail("KindOptions.Backoff panicked for attempt %d of %d: %v: it is asked for the wait after each attempt but the last; return one for every attempt, such as a table's last wait past its end", attempt, o.MaxAttempts, v)
	}
	k := &kind{name: name, queue: queue, maxAttempts: o.MaxAttempts, timeout: o.Timeout, backoff: o.Backoff, maxPerKey: o.MaxRunningPerKey}
	k.run = func(ctx context.Context, r Record, own *owned) error {
		var args T
		if err := json.Unmarshal(r.Args, &args); err != nil {
			return Fail(fmt.Errorf("the arguments do not decode into %T: %w", args, err))
		}
		return handle(ctx, Job[T]{
			ID: r.ID, Kind: r.Kind, Queue: r.Queue, Args: args, Attempt: r.Attempt, MaxAttempts: r.MaxAttempts,
			Priority: r.Priority, UniqueKey: r.UniqueKey, LimitKey: r.LimitKey, ScheduledAt: r.ScheduledAt, CreatedAt: r.CreatedAt, own: own,
		})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started {
		fail("the Queue's Worker has started: register every kind before the app serves")
	}
	if _, dup := c.kinds[name]; dup {
		fail("a kind of this name is registered: a name is one kind; give the second its own")
	}
	c.kinds[name] = k
	return &Kind[T]{c: c, k: k}
}

// Name is the name the kind was registered with.
func (k *Kind[T]) Name() string { return k.k.name }

// Enqueue stores a job of the kind with args, through q. Give the caller's pgx.Tx so the job is
// stored if and only if the transaction commits (a job enqueued in a transaction that rolls back
// never runs), or the pool for a job on its own. With Options.Notify, a job due now also sends the
// wake-up in q, so the workers of every instance hear of it when it commits.
//
// With a UniqueKey that a job of the kind holds (available or running), nothing is stored and the
// result names that job, with Duplicate set. Enqueue returns an error, and stores nothing, for a
// nil q, args that do not encode as JSON, are over MaxArgs or hold a NUL character in a string
// (Postgres stores none), both RunAt and Delay, a negative Delay or MaxAttempts, a priority outside
// -100 to 100, a queue that is not one of Options.Queues, a unique key over MaxUniqueKey or not UTF-8,
// more than one EnqueueOptions, and an error of the database (which, in a transaction, has aborted
// it), its wake-up's included; a wake-up that a closed Broker refused, or that failed through the
// pool, is logged at Warn and the job is kept. One naming a column or table the tables lack says to
// give the Queue to app.Manage beside the pool.
func (k *Kind[T]) Enqueue(ctx context.Context, q Querier, args T, opts ...EnqueueOptions) (Enqueued, error) {
	b, err := json.Marshal(args)
	if err != nil {
		return Enqueued{}, fmt.Errorf("pg/jobs: enqueue %s: the arguments do not encode as JSON: %w", k.k.name, err)
	}
	var o EnqueueOptions
	switch len(opts) {
	case 0:
	case 1:
		o = opts[0]
	default:
		return Enqueued{}, fmt.Errorf("pg/jobs: enqueue %s: %d options values were given; give one EnqueueOptions", k.k.name, len(opts))
	}
	return k.c.enqueue(ctx, q, k.k, b, o)
}

// enqueue stores a job of k with the encoded args through q.
func (c *Queue) enqueue(ctx context.Context, q Querier, k *kind, args []byte, o EnqueueOptions) (Enqueued, error) {
	bad := func(format string, a ...any) (Enqueued, error) {
		return Enqueued{}, fmt.Errorf("pg/jobs: enqueue %s: %s", k.name, fmt.Sprintf(format, a...))
	}
	switch {
	case q == nil || nilPointer(q):
		return bad("q is nil: give the transaction the job belongs to, or the pool")
	case len(args) > MaxArgs:
		return bad("the arguments are %d bytes of JSON, over MaxArgs (%d): store the data in a table of the application and give the job its id", len(args), MaxArgs)
	case holdsNUL(args):
		return bad("%s", nulArgs)
	case !o.RunAt.IsZero() && o.Delay != 0:
		return bad("both RunAt and Delay are given: give one")
	case o.Delay < 0:
		return bad("Delay is %v: give a positive delay, or RunAt for a time in the past", o.Delay)
	case o.MaxAttempts < 0:
		return bad("MaxAttempts is %d: give at least 1, or zero for the kind's %d", o.MaxAttempts, k.maxAttempts)
	case o.MaxAttempts > math.MaxInt32:
		return bad("MaxAttempts is %d, more than the integer column of the jobs table holds: give at most %d", o.MaxAttempts, math.MaxInt32)
	case o.Priority < -100 || o.Priority > 100:
		return bad("Priority is %d: give a priority between -100 and 100", o.Priority)
	case len(o.UniqueKey) > MaxUniqueKey:
		return bad("the unique key is %d bytes, over MaxUniqueKey (%d)", len(o.UniqueKey), MaxUniqueKey)
	case !utf8.ValidString(o.UniqueKey) || strings.IndexByte(o.UniqueKey, 0) >= 0:
		return bad("the unique key is not UTF-8 text with no NUL")
	case o.LimitKey != "" && k.maxPerKey == 0:
		return bad("a LimitKey is given and the kind has no MaxRunningPerKey: set KindOptions.MaxRunningPerKey at Queue.Kind to how many of one key may run at once")
	case len(o.LimitKey) > MaxUniqueKey:
		return bad("the limit key is %d bytes, over %d", len(o.LimitKey), MaxUniqueKey)
	case !utf8.ValidString(o.LimitKey) || strings.IndexByte(o.LimitKey, 0) >= 0:
		return bad("the limit key is not UTF-8 text with no NUL")
	}
	queue := k.queue
	if o.Queue.q != nil || o.Queue.name != "" {
		if o.Queue.q != c {
			return bad("Queue %q was made by another Queue: call Named on the Queue the kind is registered on", o.Queue.name)
		}
		queue = o.Queue.name
	}
	if o.LimitKey != "" && queue != k.queue {
		return bad("a job with a LimitKey goes on its kind's queue %q, where the claims count its key; leave Queue empty or give %q", k.queue, k.queue)
	}
	maxAttempts := o.MaxAttempts
	if maxAttempts == 0 {
		maxAttempts = k.maxAttempts
	}
	// The run time is the database's time plus Delay, or RunAt, which is absolute; the statement
	// says whether the job is due, on the database's time.
	var runAt *time.Time
	if !o.RunAt.IsZero() {
		runAt = &o.RunAt
	}
	var key, trace, ckey *string
	if o.UniqueKey != "" {
		key = &o.UniqueKey
	}
	if o.LimitKey != "" {
		ckey = &o.LimitKey
	}
	if t, ok := observe.TraceFrom(ctx); ok {
		s := t.Traceparent()
		trace = &s
	}
	id := newID(c.now())
	var notifyCh, notifyPayload string
	inlineNotify := false
	if c.opt.Notify != nil {
		if ch, payload, ok, nerr := checkhook.NotifyTarget(c.opt.Notify, c.topic, []byte(queue)); ok && nerr == nil {
			notifyCh, notifyPayload, inlineNotify = ch, payload, true
		}
	}
	for attempt := range 3 {
		var got [16]byte
		var due bool
		var err error
		if inlineNotify {
			err = q.QueryRow(ctx, c.q.insertNotify, [16]byte(id), k.name, queue, args, o.Priority, maxAttempts, key, runAt, c.at(), trace, ckey, micros(o.Delay), notifyCh, notifyPayload).Scan(&got, &due)
		} else {
			err = q.QueryRow(ctx, c.q.insert, [16]byte(id), k.name, queue, args, o.Priority, maxAttempts, key, runAt, c.at(), trace, ckey, micros(o.Delay)).Scan(&got, &due)
		}
		if err == nil {
			if due && !inlineNotify {
				if err := c.wake(ctx, q, queue); err != nil {
					return Enqueued{ID: id}, err
				}
			}
			return Enqueued{ID: id}, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Enqueued{}, fmt.Errorf("pg/jobs: enqueue %s: %w", k.name, schemaBehind(c, err))
		}
		// The key is held. Find the job that holds it; one that finished in between frees the key,
		// and the insert is tried again.
		err = q.QueryRow(ctx, c.q.existing, k.name, o.UniqueKey).Scan(&got)
		if err == nil {
			return Enqueued{ID: uuid.UUID(got), Duplicate: true}, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Enqueued{}, fmt.Errorf("pg/jobs: enqueue %s: %w", k.name, err)
		}
		// Under REPEATABLE READ or SERIALIZABLE, a concurrent transaction that committed the
		// conflicting unique key after this transaction's snapshot began conflicts in INSERT but
		// is invisible to SELECT. After one retry confirms the key is still held, report Duplicate
		// instead of looping into a misleading "taken and freed three times" error.
		if attempt >= 1 && inTransaction(c.db, q) {
			var iso string
			if err := q.QueryRow(ctx, `SELECT current_setting('transaction_isolation')`).Scan(&iso); err == nil && (iso == "repeatable read" || iso == "serializable") {
				return Enqueued{Duplicate: true}, nil
			}
		}
	}
	return bad("the unique key %q was taken and freed three times while this enqueue looked; try again", o.UniqueKey)
}

// wake sends the notification that a job of queue is due, through q, when the Queue has a Broker.
// Through the pool the job is already stored, and a Broker that is closed (it stopped before the
// Worker, or its Run ended) refuses before it uses q: either way the job is kept, the wake-up that
// was not sent is logged and the workers find the job by polling. Any other failure in a transaction
// is returned, since a statement that failed in it has aborted it.
func (c *Queue) wake(ctx context.Context, q Querier, queue string) error {
	if c.opt.Notify == nil {
		return nil
	}
	err := c.opt.Notify.PublishTx(ctx, q, c.topic, []byte(queue))
	if err == nil {
		return nil
	}
	if errors.Is(err, realtime.ErrBrokerClosed) || !inTransaction(c.db, q) {
		c.log().Warn("pg/jobs: the job is stored but the wake-up was not sent; the workers find it by polling", "queue", queue, "err", err)
		return nil
	}
	return fmt.Errorf("pg/jobs: the wake-up could not be sent in the transaction, so roll it back: %w", err)
}

// maxTriedBackoffs is how many attempts Registration tries a kind's Backoff for, so that a kind
// with attempts without end does not hold the start.
const maxTriedBackoffs = 1000

// backoffPanic is the first attempt whose wait backoff panics for and what it panicked with, nil
// when it does for none. The last attempt has no wait after it, so it is not tried.
func backoffPanic(backoff func(attempt int) time.Duration, maxAttempts int) (attempt int, v any) {
	defer func() { v = recover() }()
	for attempt = 1; attempt < maxAttempts && attempt <= maxTriedBackoffs; attempt++ {
		backoff(attempt)
	}
	return attempt, nil
}

// DefaultBackoff is the wait after failed attempt n when a kind has no Backoff: one second after
// the first, doubling with each attempt up to one hour, plus up to a fifth more at random so that
// jobs that failed together do not come back together. Attempts 1 to 5 wait about 1s, 2s, 4s, 8s
// and 16s; attempt 13 and later about an hour.
func DefaultBackoff(attempt int) time.Duration {
	d := time.Hour
	if attempt < 13 {
		d = time.Second << max(attempt-1, 0)
	}
	return d + rand.N(d/5+1)
}

// Snooze is what a handler returns to run its job again after d, without counting an attempt: the
// job is available again at d from now on the database's time (Options.Clock's when it is given),
// with the attempt it had. Use it for a job that waits for something (a file still being uploaded,
// a rate limit of another service). A negative d is a failed attempt naming the mistake.
//
// A run that completed its job with Job.Complete and committed does not return Snooze: the job
// stays completed and does not run again, and the attempt ends with an error saying so, logged at
// Warn and given to the Observers. Return nil after Job.Complete.
func Snooze(d time.Duration) error { return &snoozeError{d: d} }

// Fail is what a handler returns when its job can never succeed (the thing it works on was
// deleted, the input is invalid): the job fails at once with err as its last error, whatever
// attempts it has left. Fail(nil) fails it too, with an error saying so.
func Fail(err error) error { return &failError{err: err} }

type snoozeError struct{ d time.Duration }

func (s *snoozeError) Error() string { return fmt.Sprintf("pg/jobs: snoozed for %v", s.d) }

type failError struct{ err error }

func (f *failError) Error() string {
	if f.err == nil {
		return "pg/jobs.Fail(nil): the handler failed the job for good and gave no error"
	}
	return f.err.Error()
}

func (f *failError) Unwrap() error { return f.err }

// nulArgs is the refusal of arguments with a NUL character, which jsonb does not store (22P05).
const nulArgs = `the arguments hold a NUL character (\u0000), which Postgres does not store in JSON: remove it (strings.ReplaceAll(s, "\x00", "")), or refuse the request it came in with a 400; give bytes as a []byte, which is stored as base64`

// holdsNUL reports whether the encoded JSON b holds a NUL character, which JSON writes only as the
// escape \u0000. An escaped backslash before "u0000" is that text and no NUL.
func holdsNUL(b []byte) bool {
	for {
		i := bytes.IndexByte(b, '\\')
		if i < 0 {
			return false
		}
		b = b[i+1:]
		if bytes.HasPrefix(b, []byte("u0000")) {
			return true
		}
		if len(b) > 0 {
			b = b[1:]
		}
	}
}

// inTransaction reports whether a statement through q may belong to a transaction the caller
// holds, so that its failure aborts it: true for anything that is not the Queue's own DB, a pool
// or a plain connection. The doubt is resolved toward the error, which the caller sees.
func inTransaction(own pg.DB, q Querier) bool {
	switch q.(type) {
	case *pg.Pool, *pgx.Conn:
		return false
	}
	if r := reflect.TypeOf(q); r != nil && r.Comparable() && reflect.TypeOf(own) == r {
		return any(q) != any(own)
	}
	return true
}
