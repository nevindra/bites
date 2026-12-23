// Package jobs is a job queue over Postgres for a bites application: work that must happen after
// a request has been answered (send a mail, extract a text, call a webhook) is stored as a row in
// the application's own database, in the caller's transaction, and run by a handler of its kind on
// whichever instance takes it first (ADR 0095).
//
// A kind is a Go type for the job's arguments and a handler, registered once with Queue.Kind; its
// Kind is the only way to enqueue it, so the arguments are checked by the compiler. Enqueue takes
// the caller's pgx.Tx, so a job is stored if and only if the caller's change commits, or the pool
// for a job on its own. The Queue is a Component that brings its tables (Migrations) and checks
// them at start; its Worker, another Component, claims due jobs with FOR UPDATE SKIP LOCKED under a
// lease that a running job extends by heartbeat: a job whose instance died is taken again once the
// lease has run out, and a slow job is not run twice. A failed attempt is tried again after an
// exponential back-off with jitter, and after its last attempt the job is kept as failed with its
// error. Delivery is at least once: a handler must be idempotent.
//
// Every call is a method. Kind is a generic method of the Queue, called as jobs.Kind(name, handle),
// never jobs.Kind(jobs, ...): jobs.Kind is the type it returns. Enqueue, Cron and the rest are
// methods of that *Kind[T], called as welcome.Cron(spec, args).
//
// The package depends on github.com/jackc/pgx/v5 and modules/pg. A Notifier, which
// modules/pg/notify's Broker is, wakes the workers of every instance as soon as a job is committed;
// without one they poll.
//
//	pool := pg.Open(url, pg.Options{})
//	queue := jobs.NewWith(pool, jobs.Options{Notify: broker})
//	welcome := queue.Kind("welcome-mail", func(ctx context.Context, job jobs.Job[Welcome]) error {
//		return mailer.Send(ctx, job.Args.Email)
//	})
//	app.Manage(pool, queue, broker, queue.Worker()) // a process that only enqueues leaves the Worker out
//
//	// in a handler, in the transaction that creates the user:
//	_, err = welcome.Enqueue(ctx, tx, Welcome{Email: u.Email})
package jobs

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/internal/checkhook"
	"github.com/nevindra/bites/modules/pg/internal/store"
	"github.com/nevindra/bites/realtime"
)

// DefaultTable is the table used when Options.Table is empty. The periodic jobs keep their last
// period in the table of the same name with "_periodic" added.
const DefaultTable = "bites_jobs"

// DefaultQueue is the queue of a kind whose KindOptions.Queue is empty, and the one queue of a
// Queue whose Options.Queues is empty.
const DefaultQueue = "default"

// DefaultWorkers is how many jobs of DefaultQueue an instance runs at once when Options.Queues is
// empty.
const DefaultWorkers = 10

// DefaultMaxAttempts is how many times a job is tried when neither its kind nor its enqueue says.
const DefaultMaxAttempts = 20

// DefaultTimeout is how long one attempt may run when KindOptions.Timeout is zero.
const DefaultTimeout = time.Minute

// DefaultLease is how long a claim holds a job without a heartbeat when Options.Lease is zero.
const DefaultLease = 30 * time.Second

// DefaultPollEvery is how often the Worker looks for due jobs when Options.PollEvery is zero.
const DefaultPollEvery = time.Second

// DefaultKeepCompleted is how long a completed job is kept when Options.KeepCompleted is zero.
const DefaultKeepCompleted = 24 * time.Hour

// DefaultStopWait is how long the Worker waits for running jobs when it stops, if Options.StopWait
// is zero.
const DefaultStopWait = 20 * time.Second

// DefaultKeepFailed is how long a failed or cancelled job is kept when Options.KeepFailed is zero.
const DefaultKeepFailed = 7 * 24 * time.Hour

// MaxArgs is the largest a job's arguments may be once encoded as JSON, in bytes. A job carries the
// ids of what it works on, not the data: a larger one is refused by Enqueue.
const MaxArgs = 1 << 20

// MaxUniqueKey is the longest a unique key may be, in bytes.
const MaxUniqueKey = 512

const (
	maxTable    = 40   // the longest index name, "<table>_periodic_pkey", stays inside Postgres's 63 bytes
	maxBatch    = 100  // the most jobs one claim takes
	pruneBatch  = 1000 // the most rows one DELETE of the housekeeping removes
	pruneEvery  = time.Minute
	maxError    = 4000 // the most bytes of an error kept in last_error
	stopReserve = 2 * time.Second
	cancelWait  = time.Second
	writeWait   = 30 * time.Second // the most a statement that records an attempt waits
	// limitedPrefix times a claim's batch is how many due jobs of keys with free places a limited
	// claim ranks (queries.claimLimited).
	limitedPrefix = 4
)

var (
	tableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,99}$`)
)

// ErrNotFound is returned by Get, Retry and Cancel for an id that names no job: it never existed,
// or it was pruned. It is a bites.HasStatus, a 404, so an admin handler that takes the id from the
// request returns it as it is.
var ErrNotFound error = statusError{"pg/jobs: no job has this id", 404, "no job has this id"}

// ErrRunning is returned by Retry for a job that is running: it is retried after it ends, by its
// own back-off, or cancelled with Cancel first. It is a 409.
var ErrRunning error = statusError{"pg/jobs: the job is running; wait for it to end, or Cancel it first", 409, "the job is running"}

// ErrFinished is returned by Cancel for a job that has already completed, failed or been cancelled.
// It is a 409.
var ErrFinished error = statusError{"pg/jobs: the job has already finished (completed, failed or cancelled)", 409, "the job has already finished"}

// statusError is a sentinel for a mistake of the caller that also states its answer (bites.HasStatus):
// text is for the log, detail is what the client reads.
type statusError struct {
	text   string
	status int
	detail string
}

func (e statusError) Error() string                 { return e.text }
func (e statusError) HTTPError() *bites.StatusError { return bites.NewError(e.status, "%s", e.detail) }

// ErrStopping is the cause of a running job's ctx when the Worker stops and the job has not
// returned in Options.StopWait: context.Cause(ctx) == ErrStopping. A handler that returns after it
// is released, not counted as an attempt, and runs again on another instance.
var ErrStopping = errors.New("pg/jobs: the Worker is stopping and could not wait for this job any longer")

// ErrLost is the cause of a running job's ctx when the job is no longer this worker's: it was
// cancelled with Cancel, or the heartbeat could not extend its lease before it ran out and another
// worker may have taken it. Whatever the handler returns afterwards is not recorded.
var ErrLost = errors.New("pg/jobs: the job is no longer this worker's: it was cancelled, or its lease ran out")

// Querier is what Enqueue writes through: the two methods of a pgx connection. A pgx.Tx, a
// *pg.Pool, a pg.DB and a *pgx.Conn all satisfy it. Give the pgx.Tx of the change
// the job belongs to, so the job is stored if and only if that change commits; give the pool for a
// job that belongs to nothing.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Notifier is what Options.Notify needs of a broker: send a notification in the caller's
// transaction, which Postgres delivers when it commits, and hear the notifications of a name. A
// *pg/notify.Broker satisfies it (modules/pg/notify checks that in its tests), and pg/jobs does not
// import it. Both methods are the ones the Broker documents: PublishTx's checks are Publish's, and
// Subscribe's Subscriber is realtime.Subscriber, whose Gap the Worker answers by looking for due
// jobs and whose Fail it logs (the Worker then polls). The tx parameter is written as the
// interface it is, with no name, so that a named interface of the broker's own is the same type.
//
// An error of PublishTx that wraps realtime.ErrBrokerClosed says the broker refused before it used
// tx: the job is kept, and a poll finds it. A Notifier that is a bites.Readier too, as the Broker is,
// is asked once, 5 seconds after the Worker's start, whether it is Ready, and the Worker logs a Warn
// when it is not.
type Notifier interface {
	PublishTx(ctx context.Context, tx interface {
		Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	}, name string, payload []byte) error
	Subscribe(name string, s realtime.Subscriber) (stop func())
}

// Options are the settings of NewWith.
type Options struct {
	// Table is the table the jobs are kept in: a plain identifier of letters, digits and
	// underscores that does not start with a digit, at most 40 bytes. Empty means "bites_jobs".
	// The periodic jobs use a second table, Table with "_periodic" added.
	Table string
	// Queues names the queues of the application and, for each, how many of its jobs one instance
	// runs at once (at least 1). A kind's queue and an enqueue's queue must be one of them. Every
	// instance of an application should give the same names; an instance that only enqueues does
	// not give Manage the Worker. Empty means one queue, DefaultQueue, running DefaultWorkers at once.
	Queues map[string]int
	// Notify, when set, wakes the workers of every instance as soon as a due job is committed:
	// Enqueue sends a notification in the caller's transaction (Notifier.PublishTx) and the
	// Worker subscribes to it. The application runs the Broker, as for its Topics: give it to
	// app.Manage before the Worker, app.Manage(pool, queue, broker, queue.Worker()), so that it stops
	// after it and the jobs still running at a stop can enqueue. One that nobody runs carries nothing,
	// and the Worker says so 5 seconds after its start. A broker that
	// cannot send in a transaction (modules/natsbroker has no PublishTx) is not a Notifier: the
	// compiler refuses it, and the workers poll. Nil means the workers find new jobs by polling
	// only, within PollEvery.
	//
	// It caps the commits a second. Postgres holds one lock for the whole server from just before
	// a commit that notifies until that commit is flushed, so transactions that enqueue with Notify
	// get no group commit: about 1,000 a second on a disk that flushes in a millisecond, with 32
	// clients as with one, where 32 clients without it made 15,000 (docs/research/pgjobs). A slower
	// disk or a synchronous replica lowers it. Leave Notify nil when the application commits more
	// enqueues than that. A wake-up whose transaction rolled back is never sent.
	Notify Notifier
	// Clock is the clock the Queue's times are read on and its timers run on: a job's run time, a
	// lease, a back-off, a period, a retention. Give the test's bitetest.Clock (the same one given
	// to bites.Options.Clock) to move the queue by advancing it. Nil means the database's time
	// (statement_timestamp()) for every time a statement stores in a job's row or compares with one
	// (a run time, a lease, the rescue, a retention, a pause; clock_timestamp() for the lease a claim
	// writes, which may have waited for its row), so instances whose clocks differ
	// agree on them, and the machine's clock for the timers, a period's start and a job's id. The
	// timeout of an attempt and the waits of Stop are in real time when it is nil.
	Clock bites.Clock
	// PollEvery is how often the Worker looks for due jobs without a notification, and how often
	// it takes back the jobs whose lease ran out and enqueues the periodic jobs whose period has
	// come. Zero means one second; at least 10ms.
	PollEvery time.Duration
	// Lease is how long a claim holds a job: the Worker extends it every third of a Lease while
	// the job runs, and a job whose instance stopped extending it is taken again once it has run
	// out. Zero means 30 seconds; at least one second.
	Lease time.Duration
	// KeepCompleted is how long a completed job is kept before the housekeeping deletes it. Zero
	// means 24 hours.
	KeepCompleted time.Duration
	// KeepFailed is how long a failed or cancelled job is kept before the housekeeping deletes it.
	// Zero means 7 days.
	KeepFailed time.Duration
	// Observers see each attempt start and end, in the order given (the first is the outermost):
	// for logs, metrics and traces.
	Observers []Observer
	// OnFailed, when set, is called after a job transitions to terminal StateFailed, whether from
	// an attempt spending its MaxAttempts, a handler returning jobs.Fail or calling Job.Fail, a
	// timeout or panic on the final attempt, or rescue taking back a job whose lease ran out on
	// its final attempt. It runs with a fresh bounded context (detached from the handler's timed-out
	// or cancelled context) carrying the job's trace when present, so an application can release
	// domain locks or mark a domain row failed. A panic in OnFailed is recovered and logged. It is
	// called at most once for a job's failure: when the Worker stops, it waits for the calls of the
	// jobs a rescue failed within StopWait, and logs at Warn the ids of the ones it could not wait
	// for. Nil does nothing.
	OnFailed func(ctx context.Context, job Record, err error)
	// StopWait is how long the Worker lets the running jobs finish once the app stops it, before it
	// cancels their contexts with the cause ErrStopping and puts back the jobs whose handler then
	// returns, so another instance takes them at once. The app waits ComponentTimeout (30 seconds by
	// default) for a Component to stop, so StopWait plus the one second the Worker allows after
	// cancelling must stay under it, or the app abandons the Worker with its jobs still held to their
	// lease. The OnFailed calls of the jobs a rescue failed are waited for in the same time. Zero means
	// 20 seconds; negative is refused.
	StopWait time.Duration
	// Log receives the Queue's own lines: a failed attempt (Warn), a job that failed for good, a
	// panic (Error), a lease that ran out (Warn), what the housekeeping deleted (Info). Nil means
	// the app's logger once the Worker has started (bites.Logger of its context), and
	// slog.Default() before.
	Log *slog.Logger
	// ExternalSchema tells the Queue that its tables are created and migrated outside bites (for
	// example by goose, atlas or sqlc). When true, Queue.Migrations returns the zero migrate.Set{}
	// so app.Manage does not run bites migrations or create bites_migrations, and Check verifies
	// via Postgres catalogs that the jobs, queues and periodic tables and every required column
	// exist instead of reading bites_migrations. Use the package-level Migrations function to
	// obtain the DDL for your migration tool. Zero (false) lets app.Manage apply Migrations and
	// checks bites_migrations at start.
	ExternalSchema bool
}

// Queue is the job queue of one application on one table: the kinds registered on it, Enqueue,
// its Worker that runs the jobs, Work for a test, and what an operator page reads and changes.
// Make one with New; the zero value is not usable. It is safe for concurrent use, and any number of
// instances may share a table.
type Queue struct {
	db     pg.DB
	opt    Options
	clk    bites.Clock // nil is the machine's clock
	table  string
	topic  string
	queues []string // sorted
	q      queries
	target bites.Migrator // the pool of a second database, nil for the default one

	mu        sync.Mutex
	kinds     map[string]*kind
	schedules map[string]*schedule
	crons     []*schedule
	started   bool    // the Worker has started: registration is closed
	run       *runner // the running Worker, or nil
	// worked is set by the Check of a Worker of this Queue, which the app calls for every Component
	// before the first Run: whether Manage was given one.
	worked atomic.Bool

	appLog     atomic.Pointer[slog.Logger]
	queuesMade atomic.Bool // the rows of Options.Queues exist in the table of queues
}

type queries struct {
	insert, insertNotify, existing, claim, complete, retry, fail, snooze, release, heartbeat         string
	fence, completeIn, failIn, clearClaim, ensureQueues, pauseOf, makeQueue, pause, resume, pauses   string
	claimLock, claimLimited                                                                          string
	rescue, prune, period, periodGet, dbNow, get, state, stateOwn, counts, retryJob, cancel, version string
	migrations                                                                                       []string // the SQL of version i+1
}

// New returns a Queue on db with the defaults of Options: the table "bites_jobs", one queue of ten
// workers, polling every second. It connects nothing and creates nothing: give the Queue to
// app.Manage beside the pool, which makes its tables and checks them at start, and its Worker to
// run the jobs. It panics, naming the line that called it, when db is nil.
func New(db pg.DB) *Queue {
	return newQueue(db, Options{}, callerWhere(2))
}

// NewWith is New with the knobs of Options. It panics, naming the line that called it, when db is
// nil, Table is not a plain identifier of at most 40 bytes, a queue name is not a plain name or
// runs fewer than one job at once, a duration is negative, PollEvery is under 10ms, Lease is under
// a second, or an Observer is nil.
func NewWith(db pg.DB, o Options) *Queue {
	return newQueue(db, o, callerWhere(2))
}

func newQueue(db pg.DB, o Options, where string) *Queue {
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("pg/jobs.New: %s\n\tregistered at %s", fmt.Sprintf(format, args...), where))
	}
	if db == nil || nilPointer(db) {
		fail("db is nil: give the application's pool, such as the *pg.Pool of pg.Open(url, pg.Options{}), or any pg.DB")
	}
	if o.Table == "" {
		o.Table = DefaultTable
	}
	if len(o.Table) > maxTable || !tableName.MatchString(o.Table) {
		fail("Table %q is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most %d bytes, or leave it empty for %q", o.Table, maxTable, DefaultTable)
	}
	if len(o.Queues) == 0 {
		o.Queues = map[string]int{DefaultQueue: DefaultWorkers}
	}
	queues := make([]string, 0, len(o.Queues))
	copied := make(map[string]int, len(o.Queues))
	for name, n := range o.Queues {
		if !plainName.MatchString(name) {
			fail("queue %q is not a plain name: give letters, digits and \".\", \"_\", \":\", \"-\", starting with a letter or digit, at most 100 bytes", name)
		}
		if n < 1 {
			fail("queue %q runs %d jobs at once: give at least 1; an instance that runs none of them does not give Manage the Worker", name, n)
		}
		queues = append(queues, name)
		copied[name] = n
	}
	o.Queues = copied
	slices.Sort(queues)
	for name, d := range map[string]time.Duration{"PollEvery": o.PollEvery, "Lease": o.Lease, "KeepCompleted": o.KeepCompleted, "KeepFailed": o.KeepFailed, "StopWait": o.StopWait} {
		if d < 0 {
			fail("%s is %v, which is not a time: give a positive duration, or zero for the default", name, d)
		}
	}
	if o.PollEvery == 0 {
		o.PollEvery = DefaultPollEvery
	}
	if o.PollEvery < 10*time.Millisecond {
		fail("PollEvery is %v: give at least 10ms, since each poll is a query on every instance", o.PollEvery)
	}
	if o.Lease == 0 {
		o.Lease = DefaultLease
	}
	if o.Lease < time.Second {
		fail("Lease is %v: give at least one second, so a heartbeat every third of it can reach the database in time", o.Lease)
	}
	if o.StopWait == 0 {
		o.StopWait = DefaultStopWait
	}
	if o.KeepCompleted == 0 {
		o.KeepCompleted = DefaultKeepCompleted
	}
	if o.KeepFailed == 0 {
		o.KeepFailed = DefaultKeepFailed
	}
	for i, ob := range o.Observers {
		if ob == nil {
			fail("Observers[%d] is nil: give an Observer, or leave it out", i)
		}
	}
	o.Observers = slices.Clone(o.Observers)
	c := &Queue{db: db, opt: o, clk: o.Clock, table: o.Table, queues: queues, kinds: map[string]*kind{}, schedules: map[string]*schedule{}}
	c.target = checkhook.Target(db)
	c.topic = "pgjobs:" + o.Table
	c.q = buildQueries(o.Table)
	return c
}

func buildQueries(table string) queries {
	t := `"` + table + `"`
	p := `"` + table + `_periodic"`
	const cols = `id, kind, queue, state, args, priority, attempt, max_attempts, unique_key, scheduled_at, run_at, created_at, attempted_at, finished_at, lease_until, last_error, trace, limit_key`
	qs := `"` + table + `_queues"`
	const unique = `(kind, unique_key) WHERE unique_key IS NOT NULL AND state IN ('available', 'running')`
	// at(n) is the time a statement stamps and compares job times with: its parameter n, which is
	// NULL unless Options.Clock is given (Queue.at), else the database's time, so instances whose
	// clocks differ agree on every lease and run time. statement_timestamp() rather than now():
	// in a transaction (an Enqueue in the caller's, a claim after its lock) now() is when the
	// transaction began, and a lease written from it would be short by the wait. us(n) is
	// parameter n, a count of microseconds (micros), as an interval.
	at := func(n int) string { return fmt.Sprintf("coalesce($%d::timestamptz, statement_timestamp())", n) }
	us := func(n int) string { return fmt.Sprintf("$%d::bigint * interval '1 microsecond'", n) }
	// written(n) is at(n) for the times a claim writes: the time the row is written and not the one
	// the statement began at, since the claim's select may wait, up to writeWait, for a transaction
	// that holds the queue's row (a Pause, a PauseOf, a Resume), and a lease counted from before that
	// wait is short by it, or has run out. left is how long after at(1) that lease ends, in
	// microseconds, which is how this instance counts it on its own clock (Queue.claim).
	written := func(n int) string { return fmt.Sprintf("coalesce($%d::timestamptz, clock_timestamp())", n) }
	left := `(extract(epoch FROM lease_until - ` + at(1) + `) * 1000000)::bigint`
	runAt := `coalesce($8::timestamptz, ` + at(9) + ` + ` + us(12) + `)`
	q := queries{
		insert: `INSERT INTO ` + t + ` (id, kind, queue, state, args, priority, attempt, max_attempts, unique_key, scheduled_at, run_at, created_at, trace, limit_key)
VALUES ($1, $2, $3, 'available', $4, $5, 0, $6, $7, ` + runAt + `, ` + runAt + `, ` + at(9) + `, $10, $11)
ON CONFLICT ` + unique + ` DO NOTHING RETURNING id, run_at <= created_at`,
		insertNotify: `WITH ins AS (
INSERT INTO ` + t + ` (id, kind, queue, state, args, priority, attempt, max_attempts, unique_key, scheduled_at, run_at, created_at, trace, limit_key)
VALUES ($1, $2, $3, 'available', $4, $5, 0, $6, $7, ` + runAt + `, ` + runAt + `, ` + at(9) + `, $10, $11)
ON CONFLICT ` + unique + ` DO NOTHING RETURNING id, run_at <= created_at AS due
)
SELECT id, due FROM ins WHERE CASE WHEN due THEN pg_notify($13, $14) IS NOT NULL ELSE true END`,
		existing: `SELECT id FROM ` + t + ` WHERE kind = $1 AND unique_key = $2 AND state IN ('available', 'running')`,
		// The claim's limited select is an ARRAY(...), which Postgres runs once and before the UPDATE
		// looks for its rows. As id IN (SELECT ... LIMIT n FOR UPDATE SKIP LOCKED) it is a join the
		// planner may turn round: with statistics that say few jobs are available, it runs the select
		// again for each row of an outer scan, each run passes over the jobs taken so far, and a claim
		// of one takes every due job (issue #202). The outer statement does not repeat the state: the
		// select has locked the rows and read their state under the lock. rescue and prune have the
		// same form. $8 is the kinds limited per key: a job of theirs with a key is chosen and not
		// taken, since only claimLimited, under the lock, may count its key (Queue.claim).
		claim: `UPDATE ` + t + ` SET state = 'running', attempt = attempt + 1, attempted_at = ` + written(1) + `, lease_until = ` + written(1) + ` + ` + us(2) + `, claim = $3
WHERE id = ANY(ARRAY(
	SELECT id FROM ` + t + `
	WHERE state = 'available' AND queue = $4 AND run_at <= ` + at(1) + ` AND kind = ANY($5) AND NOT (id = ANY($7))
	AND (SELECT paused_at FROM ` + qs + ` WHERE queue = $4 FOR SHARE) IS NULL
	ORDER BY priority DESC, run_at, id
	LIMIT $6
	FOR UPDATE SKIP LOCKED))
AND (limit_key IS NULL OR NOT (kind = ANY($8)))
RETURNING ` + cols + `, ` + left,
		// The writes that end an attempt are guarded by its claim. complete also ends an attempt whose
		// handler completed it in its own transaction (completeIn), and fail also ends one whose
		// handler failed it in its own transaction (failIn); both keep the claim for this, and
		// state guards prevent RecordDone from overwriting a committed Job.Fail.
		// retry, snooze and release return the run time they wrote, for Outcome.Next.
		complete: `UPDATE ` + t + ` SET state = 'completed', finished_at = coalesce(finished_at, ` + at(3) + `), lease_until = NULL, claim = NULL WHERE id = $1 AND claim = $2 AND state IN ('running', 'completed')`,
		retry:    `UPDATE ` + t + ` SET state = 'available', run_at = ` + at(3) + ` + ` + us(5) + `, last_error = $4, lease_until = NULL, claim = NULL WHERE id = $1 AND claim = $2 AND state = 'running' RETURNING run_at`,
		fail:     `UPDATE ` + t + ` SET state = 'failed', finished_at = coalesce(finished_at, ` + at(3) + `), last_error = CASE WHEN state = 'failed' THEN last_error ELSE $4 END, lease_until = NULL, claim = NULL WHERE id = $1 AND claim = $2 AND state IN ('running', 'failed') RETURNING finished_at`,
		snooze:   `UPDATE ` + t + ` SET state = 'available', run_at = ` + at(3) + ` + ` + us(4) + `, attempt = attempt - 1, lease_until = NULL, claim = NULL WHERE id = $1 AND claim = $2 AND state = 'running' RETURNING run_at`,
		release:  `UPDATE ` + t + ` SET state = 'available', run_at = ` + at(3) + `, attempt = attempt - 1, lease_until = NULL, claim = NULL WHERE id = $1 AND claim = $2 AND state = 'running' RETURNING run_at`,
		// FOR KEY SHARE is the weakest row lock, and the one the rescue's FOR UPDATE SKIP LOCKED
		// passes over: the job cannot be taken back while the handler's transaction is open, and the
		// heartbeat's UPDATE, which changes no key, does not wait for it.
		fence:      `SELECT true FROM ` + t + ` WHERE id = $1 AND claim = $2 AND state = 'running' FOR KEY SHARE`,
		completeIn: `UPDATE ` + t + ` SET state = 'completed', finished_at = ` + at(3) + `, lease_until = NULL WHERE id = $1 AND claim = $2 AND state = 'running'`,
		failIn:     `UPDATE ` + t + ` SET state = 'failed', finished_at = ` + at(3) + `, last_error = $4, lease_until = NULL WHERE id = $1 AND claim = $2 AND state = 'running'`,
		clearClaim: `UPDATE ` + t + ` SET claim = NULL WHERE id = $1 AND claim = $2 AND state IN ('completed', 'failed')`,
		// The claim of a queue with a kind whose jobs are limited per limit key. claimLock, in a
		// statement of its own, serialises these claims of the queue across instances; the claim
		// that follows in the same transaction takes its snapshot after the lock, so it counts the
		// jobs the claim before it took. The running jobs of each limited key are counted once
		// (running), a key at its limit is left out before anything is sorted, and the due jobs of
		// the other keys are ranked within the first limitedPrefix times the batch of them (due):
		// a job's rank in that prefix is its rank among all due jobs of its key, since both follow
		// the claim's order, so a batch takes no more of a key than its free places. A prefix full
		// of one key gives a smaller batch, never none, and that key is left out of the next claim
		// once it is full. FOR UPDATE cannot sit beside a window function, so the rows are locked by
		// a select of their own.
		claimLock: `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		claimLimited: `WITH running AS (
	SELECT kind, limit_key, count(*) AS n FROM ` + t + `
	WHERE state = 'running' AND limit_key IS NOT NULL AND kind = ANY($8)
	GROUP BY kind, limit_key
), due AS (
	SELECT j.id, j.kind, j.limit_key, j.priority, j.run_at, l.most, coalesce(r.n, 0) AS n
	FROM ` + t + ` j
	LEFT JOIN unnest($8::text[], $9::int[]) AS l(kind, most) ON l.kind = j.kind AND j.limit_key IS NOT NULL
	LEFT JOIN running r ON r.kind = j.kind AND r.limit_key = j.limit_key
	WHERE j.state = 'available' AND j.queue = $4 AND j.run_at <= ` + at(1) + ` AND j.kind = ANY($5) AND NOT (j.id = ANY($7))
	AND (SELECT paused_at FROM ` + qs + ` WHERE queue = $4 FOR SHARE) IS NULL
	AND (l.most IS NULL OR coalesce(r.n, 0) < l.most)
	ORDER BY j.priority DESC, j.run_at, j.id
	LIMIT $6 * ` + fmt.Sprint(limitedPrefix) + `
), ranked AS (
	SELECT id, priority, run_at, most, n,
		row_number() OVER (PARTITION BY kind, limit_key ORDER BY priority DESC, run_at, id) AS rank
	FROM due
)
UPDATE ` + t + ` SET state = 'running', attempt = attempt + 1, attempted_at = ` + written(1) + `, lease_until = ` + written(1) + ` + ` + us(2) + `, claim = $3
WHERE state = 'available' AND id IN (
	SELECT id FROM ` + t + ` WHERE state = 'available' AND id IN (
		SELECT id FROM ranked WHERE most IS NULL OR n + rank <= most
		ORDER BY priority DESC, run_at, id
		LIMIT $6)
	FOR UPDATE SKIP LOCKED)
RETURNING ` + cols + `, ` + left,
		// A queue's row is made by every claimer before it claims, so a Pause finds it and takes its
		// lock, which the claim's FOR SHARE waits for: a claim that began before a Pause committed
		// claims nothing once it has, and the Pause returns after the claims already under way.
		ensureQueues: `INSERT INTO ` + qs + ` (queue) SELECT unnest($1::text[]) ON CONFLICT (queue) DO NOTHING`,
		// pauseOf reads the queue's row FOR UPDATE, which waits for a Pause, a Resume or another
		// pauseOf that holds it and for the claims that read it FOR SHARE, and then holds it until the
		// transaction ends. When the queue has no row, makeQueue inserts it: the new row, not yet
		// committed, holds off another insert of it (an ensureQueues, a Pause) as the lock would.
		pauseOf:   `SELECT paused_at, reason FROM ` + qs + ` WHERE queue = $1 FOR UPDATE`,
		makeQueue: `INSERT INTO ` + qs + ` (queue) VALUES ($1) ON CONFLICT (queue) DO NOTHING`,
		// pause runs after pauseOf in the same transaction, which made the row and holds it: it
		// replaces the reason and keeps the time of a pause already there. It inserts the row too, so
		// that it pauses the queue whatever pauseOf found.
		pause: `INSERT INTO ` + qs + ` AS q (queue, paused_at, reason) VALUES ($1, ` + at(2) + `, $3)
ON CONFLICT (queue) DO UPDATE SET paused_at = coalesce(q.paused_at, EXCLUDED.paused_at), reason = EXCLUDED.reason`,
		resume: `UPDATE ` + qs + ` SET paused_at = NULL, reason = NULL WHERE queue = $1 AND paused_at IS NOT NULL RETURNING true`,
		// pauses is one row of three arrays, so that it runs through a Querier, which has no Query.
		pauses: `SELECT coalesce(array_agg(queue ORDER BY queue), '{}'), coalesce(array_agg(paused_at ORDER BY queue), '{}'), coalesce(array_agg(reason ORDER BY queue), '{}') FROM ` + qs + ` WHERE paused_at IS NOT NULL`,
		// The heartbeat is one statement for every job the instance runs, so it never waits for a row:
		// a transaction that holds one job's (a Cancel or a Job.Complete not yet committed, an
		// operator's psql) would hold back the lease of all of them. It locks the rows it extends FOR
		// NO KEY UPDATE, which a Job.Fence's FOR KEY SHARE does not conflict with, and passes over the
		// ones another transaction holds. It returns each job whose row, as last committed, still
		// carries its claim, and whether its lease was extended: false is a row passed over, and a job
		// it does not return is no longer this instance's.
		heartbeat: `WITH h AS (SELECT * FROM unnest($2::uuid[], $3::uuid[]) AS h(id, claim)
), free AS (
	SELECT t.id FROM ` + t + ` AS t JOIN h ON t.id = h.id AND t.claim = h.claim FOR NO KEY UPDATE OF t SKIP LOCKED
), extended AS (
	UPDATE ` + t + ` AS t SET lease_until = CASE WHEN t.state = 'running' THEN ` + at(1) + ` + ` + us(4) + ` ELSE t.lease_until END
	FROM free WHERE t.id = free.id RETURNING t.id
)
SELECT t.id, extended.id IS NOT NULL FROM ` + t + ` AS t JOIN h ON t.id = h.id AND t.claim = h.claim LEFT JOIN extended ON extended.id = t.id`,
		rescue: `UPDATE ` + t + ` SET
	state = CASE WHEN attempt >= max_attempts THEN 'failed' ELSE 'available' END,
	finished_at = CASE WHEN attempt >= max_attempts THEN ` + at(1) + ` END,
	run_at = ` + at(1) + ` + make_interval(secs => least(2 ^ least(attempt - 1, 12) - 1, 3600) * (1.0 + random() * 0.2)), lease_until = NULL, claim = NULL,
	last_error = 'the lease ran out during attempt ' || attempt || ': the instance that ran it stopped without finishing it (a crash, a lost connection to the database, or a stop that could not wait)'
WHERE id = ANY(ARRAY(
	SELECT id FROM ` + t + ` WHERE state = 'running' AND lease_until < ` + at(1) + `
	LIMIT ` + fmt.Sprint(pruneBatch) + ` FOR UPDATE SKIP LOCKED))
RETURNING ` + cols,
		prune: `DELETE FROM ` + t + ` WHERE id = ANY(ARRAY(
	SELECT id FROM ` + t + ` WHERE state = $1 AND finished_at IS NOT NULL AND finished_at < ` + at(2) + ` - ` + us(3) + `
	LIMIT ` + fmt.Sprint(pruneBatch) + ` FOR UPDATE SKIP LOCKED))`,
		period:    `INSERT INTO ` + p + ` (name, period) VALUES ($1, $2) ON CONFLICT (name) DO UPDATE SET period = EXCLUDED.period WHERE ` + p + `.period < EXCLUDED.period RETURNING true`,
		periodGet: `SELECT period FROM ` + p + ` WHERE name = $1`,
		dbNow:     `SELECT statement_timestamp()`,
		get:       `SELECT ` + cols + ` FROM ` + t + ` WHERE id = $1`,
		state:     `SELECT state FROM ` + t + ` WHERE id = $1`,
		stateOwn:  `SELECT state, claim IS NOT DISTINCT FROM $2, coalesce(last_error, ''), finished_at FROM ` + t + ` WHERE id = $1`,
		counts:    `SELECT queue, state, count(*), count(*) FILTER (WHERE state = 'available' AND run_at <= ` + at(1) + `), min(run_at) FILTER (WHERE state = 'available' AND run_at <= ` + at(1) + `) FROM ` + t + ` GROUP BY queue, state ORDER BY queue, state`,
		retryJob:  `UPDATE ` + t + ` SET state = 'available', attempt = 0, run_at = ` + at(2) + `, finished_at = NULL, lease_until = NULL, claim = NULL WHERE id = $1 AND state <> 'running' RETURNING queue`,
		cancel:    `UPDATE ` + t + ` SET state = 'cancelled', finished_at = ` + at(2) + `, lease_until = NULL, claim = NULL WHERE id IN (SELECT id FROM ` + t + ` WHERE id = $1 AND state IN ('available', 'running') FOR UPDATE) AND state IN ('available', 'running') RETURNING true`,
		version:   `SELECT coalesce(max(version), 0) FROM ` + migrate.Table + ` WHERE set_name = $1`,
	}
	q.migrations = migrationSQLs(table)
	return q
}

func migrationSQLs(table string) []string {
	t := `"` + table + `"`
	p := `"` + table + `_periodic"`
	qs := `"` + table + `_queues"`
	const unique = `(kind, unique_key) WHERE unique_key IS NOT NULL AND state IN ('available', 'running')`
	// Version 1 is the schema of before versions existed, with IF NOT EXISTS, so a table made by it
	// is taken up as version 1. The later versions are written to run again on tables they already
	// changed, since the tables of a commit before the runner (pg/jobs' own Migrate) were changed
	// without a record in migrate.Table.
	return []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %[1]s (
	id           uuid PRIMARY KEY,
	kind         text NOT NULL,
	queue        text NOT NULL,
	state        text NOT NULL CHECK (state IN ('available', 'running', 'completed', 'failed', 'cancelled')),
	args         jsonb NOT NULL,
	priority     smallint NOT NULL,
	attempt      integer NOT NULL,
	max_attempts integer NOT NULL,
	unique_key   text,
	scheduled_at timestamptz NOT NULL,
	run_at       timestamptz NOT NULL,
	created_at   timestamptz NOT NULL,
	attempted_at timestamptz,
	finished_at  timestamptz,
	lease_until  timestamptz,
	claim        uuid,
	last_error   text,
	trace        text
);
CREATE INDEX IF NOT EXISTS "%[2]s_claim_idx" ON %[1]s (queue, priority DESC, run_at, id) WHERE state = 'available';
CREATE INDEX IF NOT EXISTS "%[2]s_running_idx" ON %[1]s (queue) WHERE state = 'running';
CREATE UNIQUE INDEX IF NOT EXISTS "%[2]s_unique_idx" ON %[1]s %[4]s;
CREATE INDEX IF NOT EXISTS "%[2]s_finished_idx" ON %[1]s (state, finished_at) WHERE finished_at IS NOT NULL;
CREATE TABLE IF NOT EXISTS %[3]s (
	name   text PRIMARY KEY,
	period timestamptz NOT NULL
);
`, t, table, p, unique),
		// Version 2: the queues, and whether each is paused (Queue.Pause).
		`CREATE TABLE IF NOT EXISTS ` + qs + ` (
	queue     text PRIMARY KEY,
	paused_at timestamptz,
	reason    text,
	CHECK ((paused_at IS NULL) = (reason IS NULL))
);
`,
		// Version 3: the limit key of a job (EnqueueOptions.LimitKey), and the running
		// jobs of each key, which the claim counts.
		`ALTER TABLE ` + t + ` ADD COLUMN IF NOT EXISTS limit_key text;
CREATE INDEX IF NOT EXISTS "` + table + `_limit_idx" ON ` + t + ` (kind, limit_key) WHERE state = 'running' AND limit_key IS NOT NULL;
`,
		// Version 4: partial index on lease_until for running jobs so rescue seeks expired leases
		// instead of scanning every running job.
		`CREATE INDEX IF NOT EXISTS "` + table + `_lease_idx" ON ` + t + ` (lease_until) WHERE state = 'running';
`,
	}
}

// Migrations returns the schema of the Queue's tables as a migrate.Set named "pgjobs/<table>"
// without instantiating a Queue, for tools and startup paths that run pg/migrate.Run before
// constructing Components. Omit table (or pass "") for DefaultTable ("bites_jobs"), or pass one
// plain identifier matching Options.Table. It panics, naming the line that called it, if more than
// one table is given or the table name is not a plain identifier of at most 40 bytes.
func Migrations(table ...string) migrate.Set {
	where := callerWhere(2)
	if len(table) > 1 {
		panic(fmt.Sprintf("pg/jobs.Migrations: takes at most one table name, got %d: omit it for %q, or give one table name\n\tregistered at %s", len(table), DefaultTable, where))
	}
	name := DefaultTable
	if len(table) == 1 && table[0] != "" {
		name = table[0]
	}
	if len(name) > maxTable || !tableName.MatchString(name) {
		panic(fmt.Sprintf("pg/jobs.Migrations: Table %q is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most %d bytes, or leave it empty for %q\n\tregistered at %s", name, maxTable, DefaultTable, where))
	}
	sqls := migrationSQLs(name)
	s := migrate.Set{Name: "pgjobs/" + name, Migrations: make([]migrate.Migration, len(sqls))}
	for i, sql := range sqls {
		s.Migrations[i] = migrate.Migration{Version: i + 1, SQL: sql}
	}
	return s
}

// Migrations is the schema of the Queue's tables as a migrate.Set named "pgjobs/<table>": the
// first version creates the jobs table, its indexes and the table of the periodic jobs, the
// second the table of queues (Pause), the third the limit key, the fourth the partial lease index
// for rescue. The app runs it at start when the
// Queue is given to Manage beside the pool; Check refuses to go on with tables behind it. When
// Options.ExternalSchema is true, it returns the zero migrate.Set{} so app.Manage does not run
// bites migrations or create bites_migrations; use the package-level Migrations function to obtain
// the DDL. A release of pg/jobs that needs a new column adds a version and never changes one that
// was released.
func (c *Queue) Migrations() migrate.Set {
	if c.opt.ExternalSchema {
		return migrate.Set{}
	}
	s := migrate.Set{Name: "pgjobs/" + c.table}
	for i, sql := range c.q.migrations {
		s.Migrations = append(s.Migrations, migrate.Migration{Version: i + 1, SQL: sql})
	}
	return s
}

// MigrationTarget is the pool of the second database (pg.Options.Database) the Queue was made on, and
// nil for the default database's or a DB that is not a pg.Pool: what makes the Queue a
// bites.MigrationTarget, so app.Manage applies Migrations on that database. It needs the pool's
// Secondary() given to Manage.
func (c *Queue) MigrationTarget() bites.Migrator { return c.target }

// ComponentName is how the log and the errors of the app call the Queue: "pgjobs" for the default table,
// "pgjobs/<table>" for another.
func (c *Queue) ComponentName() string {
	if c.table == DefaultTable {
		return "pgjobs"
	}
	return "pgjobs/" + c.table
}

// Check is the Queue's start-up check, run by the app after it has run the migrations: it refuses
// tables behind Migrations, with the error of migrate.Set.Behind, which says to give the Queue to
// app.Manage beside the pool; it logs tables ahead of this pg/jobs, as during a rolling deploy; and
// it warns, once for each, of the queues that are paused, so an operator reading the start-up log
// sees why their jobs wait.
func (c *Queue) Check(ctx context.Context) error {
	if c.opt.Log == nil {
		c.appLog.Store(bites.Logger(ctx))
	}
	if err := c.checkVersion(ctx); err != nil {
		return err
	}
	ps, err := c.Pauses(ctx, c.db)
	if err != nil {
		return err
	}
	for _, p := range ps {
		c.log().Warn("pg/jobs: the queue is paused, so its jobs wait; Queue.Resume runs them", "table", c.table, "queue", p.Queue, "since", p.Since, "reason", p.Reason)
	}
	return nil
}

var (
	jobTableColumns = []string{
		"id", "kind", "queue", "state", "args", "priority", "attempt", "max_attempts",
		"unique_key", "scheduled_at", "run_at", "created_at", "attempted_at", "finished_at",
		"lease_until", "claim", "last_error", "trace", "limit_key",
	}
	queueTableColumns    = []string{"queue", "paused_at", "reason"}
	periodicTableColumns = []string{"name", "period"}
)

// Run says once, at Info, when app.Manage was given the Queue and not its Worker, that this process
// runs none of its jobs and schedules, with the kinds that wait for another process: a program that
// forgot queue.Worker() reads why its jobs do not run, and one that only enqueues (the web role of an
// application) is as it should be. It runs no job itself, which Worker does, and says nothing for a
// Queue with a Worker or with no kind. It returns nil once ctx has ended. The app calls it; an
// application does not.
func (c *Queue) Run(ctx context.Context) error {
	c.mu.Lock()
	kinds, schedules, working := c.kindNamesLocked(), len(c.schedules), c.run != nil
	c.mu.Unlock()
	if len(kinds) > 0 && !working && !c.worked.Load() {
		c.log().Info("pg/jobs: enqueueing only: app.Manage was given the Queue and not its Worker, so this process runs none of its jobs and schedules, which wait for a process that does: give the Worker as app.Manage(queue.Worker()) to run them here",
			"table", c.table, "kinds", strings.Join(kinds, ","), "schedules", schedules)
	}
	<-ctx.Done()
	return nil
}

// checkVersion refuses tables behind the code, naming what to run, and logs tables ahead of it.
// When Options.ExternalSchema is true, it verifies the three tables and every required column
// directly against Postgres catalogs instead of reading bites_migrations.
func (c *Queue) checkVersion(ctx context.Context) error {
	if c.opt.ExternalSchema {
		return store.CheckExternal(ctx, c.db, "pg/jobs",
			store.TableSpec{Name: c.table, Columns: jobTableColumns},
			store.TableSpec{Name: c.table + "_queues", Columns: queueTableColumns},
			store.TableSpec{Name: c.table + "_periodic", Columns: periodicTableColumns},
		)
	}
	set := c.Migrations()
	var exists bool
	if err := c.db.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, migrate.Table).Scan(&exists); err != nil {
		return fmt.Errorf("pg/jobs: read the schema version of %s: %w", c.table, err)
	}
	v := 0
	if exists {
		if err := c.db.QueryRow(ctx, c.q.version, set.Name).Scan(&v); err != nil {
			return fmt.Errorf("pg/jobs: read the schema version of %s: %w", c.table, err)
		}
	}
	if err := set.Behind(v); err != nil {
		return fmt.Errorf("pg/jobs: %w", err)
	}
	if v > set.Version() {
		c.log().Info("pg/jobs: the tables are at a newer schema version than this pg/jobs knows, as during a rolling deploy; the columns it does not know are left alone", "set", set.Name, "version", v, "known", set.Version())
	}
	return nil
}

// at is the time a statement stamps and compares job times with: nil, which the statement reads as
// the database's time, unless Options.Clock is given, whose time it is then.
func (c *Queue) at() *time.Time {
	if c.clk == nil {
		return nil
	}
	t := c.clk.Now()
	return &t
}

// micros is d in microseconds, which a statement reads as an interval.
func micros(d time.Duration) int64 { return d.Microseconds() }

// now is the time on the Queue's clock: its timers, and what is only this instance's (a claim
// token's id, the lease this instance counts on). A time stored or compared in a row is at's.
func (c *Queue) now() time.Time {
	if c.clk == nil {
		return time.Now()
	}
	return c.clk.Now()
}

// timer is what afterFunc returns: a pending call that Stop cancels.
type timer interface{ Stop() bool }

// afterFunc runs f once d has passed on the Queue's clock.
func (c *Queue) afterFunc(d time.Duration, f func()) timer {
	if c.clk == nil {
		return time.AfterFunc(d, f)
	}
	return c.clk.AfterFunc(d, f)
}

// log is Options.Log, else the app's logger once the Worker started, else slog.Default().
func (c *Queue) log() *slog.Logger {
	if c.opt.Log != nil {
		return c.opt.Log
	}
	if l := c.appLog.Load(); l != nil {
		return l
	}
	return slog.Default()
}

// callerWhere is "file.go:N" of the caller skip frames up.
func callerWhere(skip int) string {
	_, file, line, ok := runtime.Caller(skip)
	if !ok {
		return "unknown"
	}
	return fmt.Sprintf("%s:%d", filepath.Base(file), line)
}

// clean makes an error's text one a text column keeps: valid UTF-8, no NUL, at most maxError bytes.
func clean(s string) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "�")
	if len(s) > maxError {
		s = strings.ToValidUTF8(s[:maxError], "") + " ..."
	}
	return s
}

var (
	idMu   sync.Mutex
	lastID uuid.UUID
)

// newID is a UUIDv7 of t (a job's id, a uuid.UUID like every identifier the core hands out, ADR
// 0109): 48 bits of Unix milliseconds, the version, 12 bits of the fraction of the millisecond,
// the variant and 62 random bits, so ids sort by the time their jobs were enqueued on the
// Queue's clock, and those made by one process sort in the order it made them; one that would
// not sort after the last made by this process is the last plus one.
func newID(t time.Time) uuid.UUID {
	var id uuid.UUID
	_, _ = rand.Read(id[8:])
	ms := uint64(t.UnixMilli())
	frac := uint64(t.Nanosecond()%1e6) * 4096 / 1e6
	for i := range 6 {
		id[i] = byte(ms >> (40 - 8*i))
	}
	id[6] = 0x70 | byte(frac>>8)
	id[7] = byte(frac)
	id[8] = 0x80 | id[8]&0x3f
	idMu.Lock()
	defer idMu.Unlock()
	if bytes.Compare(id[:], lastID[:]) <= 0 {
		id = lastID
		for i := 15; i >= 8; i-- {
			id[i]++
			if id[i] != 0 && (i > 8 || id[8]&0xc0 == 0x80) {
				break
			}
		}
		id[8] = 0x80 | id[8]&0x3f
	}
	lastID = id
	return id
}

// nilPointer reports whether v is a nil pointer held in an interface, which is not == nil: a
// `var pool *pgxpool.Pool` given as DB would pass a nil check and fail at the first statement.
func nilPointer(v any) bool {
	r := reflect.ValueOf(v)
	return r.Kind() == reflect.Pointer && r.IsNil()
}

// poke wakes the running Worker of the Queue, if there is one, to claim at once.
func (c *Queue) poke() {
	c.mu.Lock()
	r := c.run
	c.mu.Unlock()
	if r != nil {
		r.poke()
	}
}

// pokeQueue wakes the running Worker of the Queue, if there is one, to claim from queue q.
func (c *Queue) pokeQueue(q string) {
	c.mu.Lock()
	r := c.run
	c.mu.Unlock()
	if r != nil {
		r.pokeQueue(q)
	}
}
