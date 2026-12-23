// Package jobs is a job queue over SQLite for a bites application on one instance: work that
// must happen after a request has been answered (send a mail, extract a text, call a webhook) is
// stored as a row in the application's own SQLite file, in the caller's transaction, and run by a
// handler of its kind (ADR 0122). It is modules/pg/jobs on modules/sqlite, with pg/jobs' names, so
// what an agent learned on one is right on the other; what SQLite and one instance change is said
// on the name it touches.
//
// A kind is a Go type for the job's arguments and a handler, registered once with Queue.Kind; its
// Kind is the only way to enqueue it, so the arguments are checked by the compiler. Enqueue takes
// the caller's transaction (a *sql.Tx of the sqlite.Pool, or the sqlite.Tx sqlite.WithTx hands its
// function), so a job is stored if and only if the caller's change commits, or the pool for a job
// on its own. The Queue is a Component that brings its tables (Migrations) and checks them at
// start; its Worker, another Component, claims due jobs with an UPDATE ... RETURNING inside
// sqlite.WithTx, whose BEGIN IMMEDIATE holds the database's one write lock, so two claims never take
// one job. A claim holds its job under a lease that a running job extends by heartbeat, so a job
// whose process died (a crash, a kill, a power cut) is taken back once the lease has run out by
// the process that starts next. A failed attempt is tried again after an exponential back-off
// with jitter, and after its last attempt the job is kept as failed with its error. Delivery is at
// least once: a handler must be idempotent.
//
// Every call is a method. Kind is a generic method of the Queue, called as jobs.Kind(name, handle),
// never jobs.Kind(jobs, ...): jobs.Kind is the type it returns. Enqueue, Cron and the
// rest are methods of that *Kind[T], called as welcome.Cron(spec, args).
//
// What differs from modules/pg/jobs, each said on the name it touches:
//
//   - One instance. SQLite is a file on one machine, so there is no Notifier: an Enqueue through
//     the pool wakes this process's Worker at once, and a job enqueued in a transaction is found
//     at the Worker's next poll (Options.PollEvery, one second), since database/sql tells nobody
//     when a transaction commits.
//   - The tables have fixed names (Table, "bites_jobs", and its "_periodic" and "_queues"),
//     since every statement is a sqlite declaration that sqlite.Pool.Check prepares at start:
//     there is no Options.Table. The statements are declared by the first New or NewWith, so a
//     program that links the package and makes no Queue has nothing of it checked. Once a Queue
//     is made, every sqlite.Pool.Check and sqlitetest.Check of its database prepares them, so
//     the pool is given the Queue's Migrations (app.Manage(pool, jobs, ...), sqlitetest.Migrate
//     in a test); without them the check reports "no such table: bites_jobs" at this package's
//     lines.
//   - A Queue may be on the pool of a second database (sqlite.Options.Database): its statements
//     are declared on that database, and app.Manage makes its tables there when the pool's
//     Secondary() is given too: app.Manage(db, pool.Secondary(), queue, queue.Worker()).
//   - Enqueue takes a sqlite.DB, not a Querier; Job.Complete and Job.Fence take a sqlite.Tx, not a
//     pgx.Tx.
//   - Times are stored as sqlite binds them, UTC text to the millisecond, so a job's times are
//     read back to the millisecond.
//
// The package depends on modules/sqlite and, through it, modernc.org/sqlite.
//
//	pool := sqlite.Open("data/app.db", sqlite.Options{})
//	queue := jobs.New(pool)
//	welcome := queue.Kind("welcome-mail", func(ctx context.Context, job jobs.Job[Welcome]) error {
//		return mailer.Send(ctx, job.Args.Email)
//	})
//	app.Manage(pool, queue, queue.Worker()) // a process that only enqueues leaves the Worker out
//
//	// in a handler, in the transaction that creates the user:
//	err = sqlite.WithTx(ctx, pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
//		// ... insert the user ...
//		_, err := welcome.Enqueue(ctx, tx, Welcome{Email: u.Email})
//		return err
//	})
package jobs

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	mrand "math/rand/v2"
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

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/internal/hook"
)

// Table is the table the jobs are kept in. The periodic jobs keep their last period in the table of
// the same name with "_periodic" added, and the pauses of the queues in the one with "_queues". It
// is fixed, unlike pg/jobs' Options.Table, because every statement of the Queue is a sqlite
// declaration, made once for the process, which sqlite.Pool.Check prepares at start against one
// schema.
const Table = "bites_jobs"

// setName is the name of the migrate.Set Migrations returns, the key of its versions in
// bites_migrations.
const setName = "sqlitejobs"

// DefaultQueue is the queue of a kind whose KindOptions.Queue is empty, and the one queue of a
// Queue whose Options.Queues is empty.
const DefaultQueue = "default"

// DefaultWorkers is how many jobs of DefaultQueue the Worker runs at once when Options.Queues is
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
	maxBatch    = 100  // the most jobs one claim takes
	pruneBatch  = 1000 // the most rows one DELETE of the housekeeping removes; written into the SQL
	pruneEvery  = time.Minute
	maxError    = 4000 // the most bytes of an error kept in last_error
	cancelWait  = time.Second
	writeWait   = 30 * time.Second // the most a statement that records an attempt waits, lock waits included
	busyBackoff = 50 * time.Millisecond
)

var plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,99}$`)

// ErrNotFound is returned by Get, Retry and Cancel for an id that names no job: it never existed,
// or it was pruned. It is a bites.HasStatus, a 404, so an admin handler that takes the id from the
// request returns it as it is.
var ErrNotFound error = statusError{"sqlite/jobs: no job has this id", 404, "no job has this id"}

// ErrRunning is returned by Retry for a job that is running: it is retried after it ends, by its
// own back-off, or cancelled with Cancel first. It is a 409.
var ErrRunning error = statusError{"sqlite/jobs: the job is running; wait for it to end, or Cancel it first", 409, "the job is running"}

// ErrFinished is returned by Cancel for a job that has already completed, failed or been
// cancelled. It is a 409.
var ErrFinished error = statusError{"sqlite/jobs: the job has already finished (completed, failed or cancelled)", 409, "the job has already finished"}

// statusError is a sentinel for a mistake of the caller that also states its answer
// (bites.HasStatus): text is for the log, detail is what the client reads.
type statusError struct {
	text   string
	status int
	detail string
}

func (e statusError) Error() string                 { return e.text }
func (e statusError) HTTPError() *bites.StatusError { return bites.NewError(e.status, "%s", e.detail) }

// ErrStopping is the cause of a running job's ctx when the Worker stops and the job has not
// returned in Options.StopWait: context.Cause(ctx) == ErrStopping. A handler that returns after it
// is released, not counted as an attempt, and runs again when the Worker next starts.
var ErrStopping = errors.New("sqlite/jobs: the Worker is stopping and could not wait for this job any longer")

// ErrLost is the cause of a running job's ctx when the job is no longer this attempt's: it was
// cancelled with Cancel, or the heartbeat could not extend its lease before it ran out and the job
// may have been taken back. Whatever the handler returns afterwards is not recorded.
var ErrLost = errors.New("sqlite/jobs: the job is no longer this worker's: it was cancelled, or its lease ran out")

// Options are the settings of NewWith. Unlike pg/jobs' there is no Table (the tables have fixed
// names, see Table) and no Notify (one process: an Enqueue through the pool wakes the Worker
// itself).
type Options struct {
	// Queues names the queues of the application and, for each, how many of its jobs the Worker
	// runs at once (at least 1). A kind's queue and an enqueue's queue must be one of them. Empty
	// means one queue, DefaultQueue, running DefaultWorkers at once. SQLite has one writer, so the
	// jobs that run at once write one after another; more workers help jobs that wait on something
	// else (a mail server, an HTTP call).
	Queues map[string]int
	// Clock is the clock every time of the Queue is read on and its timers run on: a job's run
	// time, a lease, a back-off, a period, a retention. Give the test's bitetest.Clock (the same one
	// given to bites.Options.Clock) to move the queue by advancing it. Nil means the real clock. The
	// timeout of an attempt and the waits of Stop are in real time when it is nil.
	Clock bites.Clock
	// PollEvery is how often the Worker looks for due jobs (a job enqueued in a transaction, a
	// retry whose back-off ended, a job due at its RunAt), and how often it takes back the jobs
	// whose lease ran out and enqueues the periodic jobs whose period has come. Zero means one
	// second; at least 10ms.
	PollEvery time.Duration
	// Lease is how long a claim holds a job: the Worker extends it every third of a Lease while
	// the job runs, and a job whose process stopped extending it (it died) is taken back once it
	// has run out, by the next process that runs a Worker on the file. Zero means 30 seconds; at
	// least one second.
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
	// StopWait is how long the Worker lets the running jobs finish once the app stops it, before it
	// cancels their contexts with the cause ErrStopping and puts back the jobs whose handler then
	// returns, so the next start runs them at once. The app waits ComponentTimeout (30 seconds by
	// default) for a Component to stop, so StopWait plus the one second the Worker allows after
	// cancelling must stay under it, or the app abandons the Worker with its jobs still held to
	// their lease. The OnFailed calls of the jobs a rescue failed are waited for in the same time.
	// Zero means 20 seconds; negative is refused.
	StopWait time.Duration
	// Log receives the Queue's own lines: a failed attempt (Warn), a job that failed for good, a
	// panic (Error), a lease that ran out (Warn), what the housekeeping deleted (Info). Nil means
	// the app's logger once the Worker has started (bites.Logger of its context), and
	// slog.Default() before.
	Log *slog.Logger
	// OnFailed is called after a job transitions to StateFailed: its last attempt failed, its
	// handler returned Fail or called Job.Fail, or its final attempt's lease ran out and was
	// rescued. Nil means nothing extra is called beyond logging. It runs outside the database
	// transaction with the job's final Record and the cause error; panics are recovered and logged.
	OnFailed func(ctx context.Context, job Record, err error)
}

// Queue is the job queue of one application on its SQLite file: the kinds registered on it,
// Enqueue, its Worker that runs the jobs, Work for a test, and what an operator page reads and
// changes. Make one with New; the zero value is not usable. It is safe for concurrent use. One
// Worker runs the jobs of a file; a second process on the same file (a tool, the next release
// starting while the last stops) may enqueue and may run a Worker beside it, which the lease keeps
// from running a job twice at once.
type Queue struct {
	db     sqlite.DB
	st     *statements    // the statements on the database db reaches
	target bites.Migrator // the pool of a second database, nil for the default database's
	opt    Options
	clk    bites.Clock // nil is the machine's clock
	queues []string    // sorted

	mu        sync.Mutex
	kinds     map[string]*kind
	schedules map[string]*schedule
	crons     []*schedule
	started   bool    // the Worker has started: registration is closed
	run       *runner // the running Worker, or nil
	// worked is set by the Check of a Worker of this Queue, which the app calls for every Component
	// before the first Run: whether Manage was given one.
	worked atomic.Bool

	appLog atomic.Pointer[slog.Logger]
}

// New returns a Queue on db with the defaults of Options: one queue of ten workers, polling every
// second. It connects nothing and creates nothing: give the Queue to app.Manage beside the pool,
// which makes its tables and checks them at start, and its Worker to run the jobs. db is the
// application's *sqlite.Pool (or the pool wrapped by sqlite.Observe): the Queue begins its own
// transactions on it from several goroutines, so a transaction is not one.
//
// The first New or NewWith of the process declares the Queue's statements, once, so from then on
// every sqlite.Pool.Check and sqlitetest.Check prepares them: the pool they run on needs the
// Queue's Migrations, which app.Manage(pool, jobs, ...) applies at start, and a test applies with
// sqlitetest.Migrate(t, pool, jobs.Migrations()). A program that links the package and calls
// neither has nothing of it checked. It panics, naming the line that called it, when db is nil.
func New(db sqlite.DB) *Queue {
	return newQueue(db, Options{}, callerWhere(2))
}

// NewWith is New with the knobs of Options, and declares the statements as New does. It panics, naming the line that called it, when db is
// nil, a queue name is not a plain name or runs fewer than one job at once, a duration is
// negative, PollEvery is under 10ms, Lease is under a second, or an Observer is nil.
func NewWith(db sqlite.DB, o Options) *Queue {
	return newQueue(db, o, callerWhere(2))
}

func newQueue(db sqlite.DB, o Options, where string) *Queue {
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("sqlite/jobs.New: %s\n\tregistered at %s", fmt.Sprintf(format, args...), where))
	}
	if db == nil || nilPointer(db) {
		fail("db is nil: give the application's pool, the *sqlite.Pool of sqlite.Open(path, sqlite.Options{})")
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
			fail("queue %q runs %d jobs at once: give at least 1; a process that runs none of them does not give Manage the Worker", name, n)
		}
		queues = append(queues, name)
		copied[name] = n
	}
	o.Queues = copied
	slices.Sort(queues)
	for _, d := range []struct {
		name string
		d    time.Duration
	}{{"PollEvery", o.PollEvery}, {"Lease", o.Lease}, {"KeepCompleted", o.KeepCompleted}, {"KeepFailed", o.KeepFailed}, {"StopWait", o.StopWait}} {
		if d.d < 0 {
			fail("%s is %v, which is not a time: give a positive duration, or zero for the default", d.name, d.d)
		}
	}
	if o.PollEvery == 0 {
		o.PollEvery = DefaultPollEvery
	}
	if o.PollEvery < 10*time.Millisecond {
		fail("PollEvery is %v: give at least 10ms, since each poll is a statement on the database", o.PollEvery)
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
	at, _ := hook.DatabaseOf(db).(*sqlite.Database)
	return &Queue{db: db, st: declare(at), target: hook.Target(db), opt: o, clk: o.Clock, queues: queues, kinds: map[string]*kind{}, schedules: map[string]*schedule{}}
}

// The columns of a job, in the order jobRow reads them.
const cols = `id, kind, queue, state, args, priority, attempt, max_attempts, unique_key, scheduled_at, run_at, created_at, attempted_at, finished_at, lease_until, last_error, trace, limit_key`

// jobRow is a row of the jobs table as the statements read it.
type jobRow struct {
	ID          uuid.UUID
	Kind        string
	Queue       string
	State       string
	Args        string
	Priority    int
	Attempt     int
	MaxAttempts int
	UniqueKey   bites.Opt[string]
	ScheduledAt time.Time
	RunAt       time.Time
	CreatedAt   time.Time
	AttemptedAt bites.Opt[time.Time]
	FinishedAt  bites.Opt[time.Time]
	LeaseUntil  bites.Opt[time.Time]
	LastError   bites.Opt[string]
	Trace       bites.Opt[string]
	LimitKey    bites.Opt[string]
}

// stateOwn is a job's state, whether it still carries a given claim, and any terminal error/time
// already recorded by Job.Fail or Job.Complete.
type stateOwn struct {
	State      string
	Ours       bool
	LastError  string
	FinishedAt bites.Opt[time.Time]
}

// statements are the statements of the Queues on one database, declared once by the first New or
// NewWith of a Queue on it (declare), so sqlite.Pool.Check prepares each one at start against that
// database's tables, the ones Migrations made, and a program that links the package and makes no
// Queue has nothing of it checked. A list of values ($5 the kinds of a claim, $7 the jobs a Work
// has run) is a JSON array read with json_each, since SQLite has no array.
type statements struct {
	qInsert        *sqlite.Query[uuid.UUID]
	qExisting      *sqlite.Query[uuid.UUID]
	qClaim         *sqlite.Query[jobRow]
	qDue           *sqlite.Query[int64]
	qExpired       *sqlite.Query[int64]
	qComplete      *sqlite.Statement
	qRetry         *sqlite.Statement
	qFail          *sqlite.Statement
	qRelease       *sqlite.Statement
	qFence         *sqlite.Query[int64]
	qCompleteIn    *sqlite.Statement
	qFailIn        *sqlite.Statement
	qClearClaim    *sqlite.Statement
	qPauseOf       *sqlite.Query[Paused]
	qPause         *sqlite.Statement
	qResume        *sqlite.Statement
	qPauses        *sqlite.Query[Paused]
	qHeartbeat     *sqlite.Query[uuid.UUID]
	qRescue        *sqlite.Query[jobRow]
	qPrune         *sqlite.Statement
	qPeriod        *sqlite.Query[int64]
	qPeriodGet     *sqlite.Query[time.Time]
	qGet           *sqlite.Query[jobRow]
	qState         *sqlite.Query[string]
	qStateOwn      *sqlite.Query[stateOwn]
	qCounts        *sqlite.Query[countRow]
	qList          [16]*sqlite.Query[jobRow]
	qRetryJob      *sqlite.Query[string]
	qCancel        *sqlite.Query[int64]
	qHasMigrations *sqlite.Query[int64]
	qVersion       *sqlite.Query[int64]
}

// declared are the statements on each database a Queue was made on; nil is the default database.
var declared struct {
	mu sync.Mutex
	by map[*sqlite.Database]*statements
}

// declare is the statements on the database at, declaring them the first time.
func declare(at *sqlite.Database) *statements {
	declared.mu.Lock()
	defer declared.mu.Unlock()
	if s := declared.by[at]; s != nil {
		return s
	}
	var on []sqlite.DeclOption
	if at != nil {
		on = []sqlite.DeclOption{sqlite.On(at)}
	}
	var (
		qInsert = sqlite.NewQuery[uuid.UUID](`INSERT INTO bites_jobs (id, kind, queue, state, args, priority, attempt, max_attempts, unique_key, scheduled_at, run_at, created_at, trace, limit_key)
VALUES ($1, $2, $3, 'available', $4, $5, 0, $6, $7, $8, $8, $9, $10, $11)
ON CONFLICT (kind, unique_key) WHERE unique_key IS NOT NULL AND state IN ('available', 'running') DO NOTHING
RETURNING id`, on...)
		qExisting = sqlite.NewQuery[uuid.UUID](`SELECT id FROM bites_jobs WHERE kind = $1 AND unique_key = $2 AND state IN ('available', 'running')`, on...)

		// qClaim takes up to $6 due jobs of queue $4 whose kind is in $5 and whose id is not in $7, for
		// a lease until $2 under the claim $3. $8 is the kinds limited per key, whichever queue is theirs, as
		// [[kind, most], ...]: the running jobs of each limited key are counted, a key at its limit is
		// left out, and the due jobs of the other keys are ranked within the first four times the batch
		// of them, so a batch takes no more of a key than its free places. It runs inside sqlite.WithTx,
		// whose BEGIN IMMEDIATE holds the database's write lock, so no other claim reads between its
		// count and its update: what FOR UPDATE SKIP LOCKED and an advisory lock do in pg/jobs.
		qClaim = sqlite.NewQuery[jobRow](`WITH lim AS (
	SELECT json_extract(value, '$[0]') AS kind, json_extract(value, '$[1]') AS most FROM json_each($8)
), running AS (
	SELECT kind, limit_key, count(*) AS n FROM bites_jobs
	WHERE state = 'running' AND limit_key IS NOT NULL AND kind IN (SELECT kind FROM lim)
	GROUP BY kind, limit_key
), due AS (
	SELECT j.id, j.kind, j.limit_key, j.priority, j.run_at, l.most, coalesce(r.n, 0) AS n
	FROM bites_jobs j
	LEFT JOIN lim l ON l.kind = j.kind AND j.limit_key IS NOT NULL
	LEFT JOIN running r ON r.kind = j.kind AND r.limit_key = j.limit_key
	WHERE j.state = 'available' AND j.queue = $4 AND j.run_at <= $1
	AND j.kind IN (SELECT value FROM json_each($5)) AND j.id NOT IN (SELECT value FROM json_each($7))
	AND (SELECT paused_at FROM bites_jobs_queues WHERE queue = $4) IS NULL
	AND (l.most IS NULL OR coalesce(r.n, 0) < l.most)
	ORDER BY j.priority DESC, j.run_at, j.id
	LIMIT $6 * 4
), ranked AS (
	SELECT id, priority, run_at, most, n,
		row_number() OVER (PARTITION BY kind, limit_key ORDER BY priority DESC, run_at, id) AS place
	FROM due
)
UPDATE bites_jobs SET state = 'running', attempt = attempt + 1, attempted_at = $1, lease_until = $2, claim = $3
WHERE state = 'available' AND id IN (
	SELECT id FROM ranked WHERE most IS NULL OR n + place <= most
	ORDER BY priority DESC, run_at, id
	LIMIT $6)
RETURNING `+cols, on...)

		// qDue and qExpired are the reads a claim and a rescue begin with: a read never waits for the
		// writer and never holds the write lock, so a poll that finds nothing to do (the most common
		// poll) keeps the one write lock free for the application's own writes.
		qDue = sqlite.NewQuery[int64](`SELECT count(*) FROM (SELECT 1 FROM bites_jobs
	WHERE state = 'available' AND queue = $1 AND run_at <= $2
	AND kind IN (SELECT value FROM json_each($3)) AND id NOT IN (SELECT value FROM json_each($4))
	AND (SELECT paused_at FROM bites_jobs_queues WHERE queue = $1) IS NULL
	LIMIT 1)`, on...)
		qExpired = sqlite.NewQuery[int64](`SELECT count(*) FROM (SELECT 1 FROM bites_jobs WHERE state = 'running' AND lease_until < $1
	AND id NOT IN (SELECT value FROM json_each($2)) LIMIT 1)`, on...)

		// The writes that end an attempt are guarded by its claim and state. qComplete also ends an
		// attempt whose handler completed it in its own transaction (qCompleteIn), and qFail also
		// ends an attempt whose handler failed it in its own transaction (qFailIn), both of which
		// keep the claim until the handler returns.
		qComplete = sqlite.NewStatement(`UPDATE bites_jobs SET state = 'completed', finished_at = coalesce(finished_at, $3), lease_until = NULL, claim = NULL WHERE id = $1 AND claim = $2 AND state IN ('running', 'completed')`, on...)
		qRetry    = sqlite.NewStatement(`UPDATE bites_jobs SET state = 'available', run_at = $3, last_error = $4, lease_until = NULL, claim = NULL WHERE id = $1 AND claim = $2 AND state = 'running'`, on...)
		qFail     = sqlite.NewStatement(`UPDATE bites_jobs SET state = 'failed', finished_at = coalesce(finished_at, $3), last_error = CASE WHEN state = 'failed' THEN last_error ELSE $4 END, lease_until = NULL, claim = NULL WHERE id = $1 AND claim = $2 AND state IN ('running', 'failed')`, on...)
		// qRelease puts a job back without counting its attempt: a snooze, and a release at shutdown.
		qRelease = sqlite.NewStatement(`UPDATE bites_jobs SET state = 'available', run_at = $3, attempt = attempt - 1, lease_until = NULL, claim = NULL WHERE id = $1 AND claim = $2 AND state = 'running'`, on...)
		// qFence is a write that changes nothing, so it takes the write lock in a transaction that was
		// not begun IMMEDIATE and is refused in a read-only one: from then until the transaction ends no
		// other connection writes, the rescue included.
		qFence      = sqlite.NewQuery[int64](`UPDATE bites_jobs SET lease_until = lease_until WHERE id = $1 AND claim = $2 AND state = 'running' RETURNING 1`, on...)
		qCompleteIn = sqlite.NewStatement(`UPDATE bites_jobs SET state = 'completed', finished_at = $3, lease_until = NULL WHERE id = $1 AND claim = $2 AND state = 'running'`, on...)
		qFailIn     = sqlite.NewStatement(`UPDATE bites_jobs SET state = 'failed', finished_at = $3, last_error = $4, lease_until = NULL WHERE id = $1 AND claim = $2 AND state = 'running'`, on...)
		qClearClaim = sqlite.NewStatement(`UPDATE bites_jobs SET claim = NULL WHERE id = $1 AND claim = $2 AND state IN ('completed', 'failed')`, on...)

		// qPauseOf reads the queue's pause; no row is a queue that is not paused. SQLite has no row
		// lock: in the caller's transaction, begun IMMEDIATE, the write lock it holds from its BEGIN
		// keeps what qPauseOf read until it ends. qPause runs after it in one transaction: it
		// replaces the reason and keeps the time of a pause already there.
		qPauseOf = sqlite.NewQuery[Paused](`SELECT queue, reason, paused_at AS since FROM bites_jobs_queues WHERE queue = $1 AND paused_at IS NOT NULL`, on...)
		qPause   = sqlite.NewStatement(`INSERT INTO bites_jobs_queues (queue, paused_at, reason) VALUES ($1, $2, $3)
ON CONFLICT (queue) DO UPDATE SET paused_at = coalesce(bites_jobs_queues.paused_at, excluded.paused_at), reason = excluded.reason`, on...)
		qResume = sqlite.NewStatement(`UPDATE bites_jobs_queues SET paused_at = NULL, reason = NULL WHERE queue = $1 AND paused_at IS NOT NULL`, on...)
		qPauses = sqlite.NewQuery[Paused](`SELECT queue, reason, paused_at AS since FROM bites_jobs_queues WHERE paused_at IS NOT NULL ORDER BY queue`, on...)

		// qHeartbeat extends the lease of each running job of $2, a JSON array of [id, claim] pairs, and
		// returns the id of every pair the row still carries, a job completed by Job.Complete included.
		qHeartbeat = sqlite.NewQuery[uuid.UUID](`UPDATE bites_jobs SET lease_until = CASE WHEN state = 'running' THEN $1 ELSE lease_until END
WHERE (id, claim) IN (SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]') FROM json_each($2))
RETURNING id`, on...)
		// qRescue takes back the running jobs whose lease ran out, but those of $2, the ones this
		// process holds (Queue.rescue).
		qRescue = sqlite.NewQuery[jobRow](`UPDATE bites_jobs SET
	state = CASE WHEN attempt >= max_attempts THEN 'failed' ELSE 'available' END,
	finished_at = CASE WHEN attempt >= max_attempts THEN $1 END,
	run_at = strftime('%Y-%m-%dT%H:%M:%fZ', $1, '+' || (min((1 << min(attempt - 1, 12)) - 1, 3600) * (1.0 + abs(random() % 1000) / 5000.0)) || ' seconds'), lease_until = NULL, claim = NULL,
	last_error = 'the lease ran out during attempt ' || attempt || ': the process that ran it stopped without finishing it (a crash, a kill, or a stop that could not wait)'
WHERE id IN (SELECT id FROM bites_jobs WHERE state = 'running' AND lease_until < $1
	AND id NOT IN (SELECT value FROM json_each($2)) LIMIT 1000)
RETURNING `+cols, on...)
		qPrune = sqlite.NewStatement(`DELETE FROM bites_jobs WHERE id IN (
	SELECT id FROM bites_jobs WHERE state = $1 AND finished_at IS NOT NULL AND finished_at < $2 LIMIT 1000)`, on...)
		qPeriod = sqlite.NewQuery[int64](`INSERT INTO bites_jobs_periodic (name, period) VALUES ($1, $2)
ON CONFLICT (name) DO UPDATE SET period = excluded.period WHERE bites_jobs_periodic.period < excluded.period
RETURNING 1`, on...)
		qPeriodGet = sqlite.NewQuery[time.Time](`SELECT period FROM bites_jobs_periodic WHERE name = $1`, on...)
		qGet       = sqlite.NewQuery[jobRow](`SELECT `+cols+` FROM bites_jobs WHERE id = $1`, on...)
		qState     = sqlite.NewQuery[string](`SELECT state FROM bites_jobs WHERE id = $1`, on...)
		qStateOwn  = sqlite.NewQuery[stateOwn](`SELECT state, claim IS $2 AS ours, coalesce(last_error, '') AS last_error, finished_at FROM bites_jobs WHERE id = $1`, on...)
		qCounts    = sqlite.NewQuery[countRow](`SELECT queue, state, count(*) AS jobs, sum(state = 'available' AND run_at <= $1) AS due, min(CASE WHEN state = 'available' AND run_at <= $1 THEN run_at END) AS oldest_due FROM bites_jobs GROUP BY queue, state ORDER BY queue, state`, on...)
		// qList declares the 16 predicate combinations of (state, queue, kind, before) with only active
		// WHERE clauses so SQLite uses the PRIMARY KEY index seek for keyset pagination (id < $k) and
		// partial state indexes instead of scanning under ($x = '' OR col = $x).
		qList = func() [16]*sqlite.Query[jobRow] {
			var qs [16]*sqlite.Query[jobRow]
			for mask := range 16 {
				var where []string
				arg := 0
				add := func(cond string) {
					arg++
					where = append(where, fmt.Sprintf(cond, arg))
				}
				if mask&8 != 0 {
					add("state = $%d")
				}
				if mask&4 != 0 {
					add("queue = $%d")
				}
				if mask&2 != 0 {
					add("kind = $%d")
				}
				if mask&1 != 0 {
					add("id < $%d")
				}
				sql := `SELECT ` + cols + ` FROM bites_jobs`
				if len(where) > 0 {
					sql += ` WHERE ` + strings.Join(where, ` AND `)
				}
				arg++
				sql += fmt.Sprintf(` ORDER BY id DESC LIMIT $%d`, arg)
				qs[mask] = sqlite.NewQuery[jobRow](sql, on...)
			}
			return qs
		}()
		qRetryJob = sqlite.NewQuery[string](`UPDATE bites_jobs SET state = 'available', attempt = 0, run_at = $2, finished_at = NULL, lease_until = NULL, claim = NULL WHERE id = $1 AND state <> 'running' RETURNING queue`, on...)
		qCancel   = sqlite.NewQuery[int64](`UPDATE bites_jobs SET state = 'cancelled', finished_at = $2, lease_until = NULL, claim = NULL WHERE id = $1 AND state IN ('available', 'running') RETURNING 1`, on...)

		qHasMigrations = sqlite.NewQuery[int64](`SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = 'bites_migrations'`, on...)
		qVersion       = sqlite.NewQuery[int64](`SELECT coalesce(max(version), 0) FROM bites_migrations WHERE set_name = $1`, on...)
	)
	s := &statements{
		qInsert:        qInsert,
		qExisting:      qExisting,
		qClaim:         qClaim,
		qDue:           qDue,
		qExpired:       qExpired,
		qComplete:      qComplete,
		qRetry:         qRetry,
		qFail:          qFail,
		qRelease:       qRelease,
		qFence:         qFence,
		qCompleteIn:    qCompleteIn,
		qFailIn:        qFailIn,
		qClearClaim:    qClearClaim,
		qPauseOf:       qPauseOf,
		qPause:         qPause,
		qResume:        qResume,
		qPauses:        qPauses,
		qHeartbeat:     qHeartbeat,
		qRescue:        qRescue,
		qPrune:         qPrune,
		qPeriod:        qPeriod,
		qPeriodGet:     qPeriodGet,
		qGet:           qGet,
		qState:         qState,
		qStateOwn:      qStateOwn,
		qCounts:        qCounts,
		qList:          qList,
		qRetryJob:      qRetryJob,
		qCancel:        qCancel,
		qHasMigrations: qHasMigrations,
		qVersion:       qVersion,
	}
	if declared.by == nil {
		declared.by = map[*sqlite.Database]*statements{}
	}
	declared.by[at] = s
	return s
}

// migrations is the SQL of version i+1 of the set. Every table is STRICT, as sqlite.Pool.Check
// requires; a time is TEXT, UTC to the millisecond, as sqlite binds it; an id is the text of a
// uuid.UUID.
var migrations = []string{
	`CREATE TABLE bites_jobs (
	id           TEXT PRIMARY KEY,
	kind         TEXT NOT NULL,
	queue        TEXT NOT NULL,
	state        TEXT NOT NULL CHECK (state IN ('available', 'running', 'completed', 'failed', 'cancelled')),
	args         TEXT NOT NULL CHECK (json_valid(args)),
	priority     INTEGER NOT NULL,
	attempt      INTEGER NOT NULL,
	max_attempts INTEGER NOT NULL,
	unique_key   TEXT,
	limit_key    TEXT,
	scheduled_at TEXT NOT NULL,
	run_at       TEXT NOT NULL,
	created_at   TEXT NOT NULL,
	attempted_at TEXT,
	finished_at  TEXT,
	lease_until  TEXT,
	claim        TEXT,
	last_error   TEXT,
	trace        TEXT
) STRICT;
CREATE INDEX bites_jobs_claim_idx ON bites_jobs (queue, priority DESC, run_at, id) WHERE state = 'available';
CREATE INDEX bites_jobs_running_idx ON bites_jobs (lease_until) WHERE state = 'running';
CREATE UNIQUE INDEX bites_jobs_unique_idx ON bites_jobs (kind, unique_key) WHERE unique_key IS NOT NULL AND state IN ('available', 'running');
CREATE INDEX bites_jobs_finished_idx ON bites_jobs (state, finished_at) WHERE finished_at IS NOT NULL;
CREATE INDEX bites_jobs_limit_idx ON bites_jobs (kind, limit_key) WHERE state = 'running' AND limit_key IS NOT NULL;
CREATE TABLE bites_jobs_periodic (
	name   TEXT PRIMARY KEY,
	period TEXT NOT NULL
) STRICT;
CREATE TABLE bites_jobs_queues (
	queue     TEXT PRIMARY KEY,
	paused_at TEXT,
	reason    TEXT,
	CHECK ((paused_at IS NULL) = (reason IS NULL))
) STRICT;
`,
}

// Migrations is the schema of the sqlite/jobs tables as the migrate.Set named "sqlitejobs":
// version 1 creates the jobs table (Table), its indexes, the table of the periodic jobs and the
// table of queues (Pause), all STRICT. Pass it to sqlitetest.Migrate or a migration tool without
// constructing a Queue; Queue.Migrations returns the same set for app.Manage. A release of
// sqlite/jobs that needs a new column adds a version and never changes one that was released.
func Migrations() migrate.Set {
	s := migrate.Set{Name: setName}
	for i, sql := range migrations {
		s.Migrations = append(s.Migrations, migrate.Migration{Version: i + 1, SQL: sql})
	}
	return s
}

// Migrations is the schema of the Queue's tables as the migrate.Set named "sqlitejobs", the same
// set package-level Migrations returns. The app runs it at start when the Queue is given to Manage
// beside the sqlite.Pool, which is the app's Migrator; Check refuses to go on with tables behind
// it.
func (c *Queue) Migrations() migrate.Set {
	return Migrations()
}

// MigrationTarget is the pool of the second database (sqlite.Options.Database) the Queue was made
// on, and nil for the default database's: what makes the Queue a bites.MigrationTarget, so
// app.Manage applies Migrations on that database. It needs the pool's Secondary() given to Manage.
func (c *Queue) MigrationTarget() bites.Migrator { return c.target }

// ComponentName is how the log and the errors of the app call the Queue: "sqlitejobs".
func (c *Queue) ComponentName() string { return "sqlitejobs" }

// Check is the Queue's start-up check, run by the app after it has run the migrations: it refuses
// tables behind Migrations, saying to give the Queue to app.Manage beside the sqlite.Pool; it logs
// tables ahead of this sqlite/jobs, as after a rollback to an older binary; and it warns, once for
// each, of the queues that are paused, so an operator reading the start-up log sees why their jobs
// wait.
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
		c.log().Warn("sqlite/jobs: the queue is paused, so its jobs wait; Queue.Resume runs them", "queue", p.Queue, "since", p.Since, "reason", p.Reason)
	}
	return nil
}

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
		c.log().Info("sqlite/jobs: enqueueing only: app.Manage was given the Queue and not its Worker, so this process runs none of its jobs and schedules, which wait for a process that does: give the Worker as app.Manage(queue.Worker()) to run them here",
			"kinds", strings.Join(kinds, ","), "schedules", schedules)
	}
	<-ctx.Done()
	return nil
}

// checkVersion refuses tables behind the code, naming what to do, and logs tables ahead of it.
func (c *Queue) checkVersion(ctx context.Context) error {
	set := c.Migrations()
	n, err := c.st.qHasMigrations.One(ctx, c.db)
	if err != nil {
		return fmt.Errorf("sqlite/jobs: read the schema version: %w", err)
	}
	v := int64(0)
	if n > 0 {
		if v, err = c.st.qVersion.One(ctx, c.db, set.Name); err != nil {
			return fmt.Errorf("sqlite/jobs: read the schema version: %w", err)
		}
	}
	if int(v) < set.Version() {
		return fmt.Errorf("sqlite/jobs: the tables of set %q are at version %d and this code needs version %d: give the Queue to app.Manage beside the sqlite.Pool (the Secondary() of the pool of a second database), which applies versions %d to %d when the app starts (a test runs sqlitetest.Migrate(t, pool, jobs.Migrations()))", set.Name, v, set.Version(), v+1, set.Version())
	}
	if int(v) > set.Version() {
		c.log().Info("sqlite/jobs: the tables are at a newer schema version than this sqlite/jobs knows, as after a rollback to an older binary; the columns it does not know are left alone", "set", set.Name, "version", v, "known", set.Version())
	}
	return nil
}

// schemaBehind adds to an error that names a table or column the database lacks what to do about
// it: the tables are behind the code, since Check runs only when the app starts and Enqueue and
// Work do not check.
func schemaBehind(err error) error {
	if err != nil && (strings.Contains(err.Error(), "no such table") || strings.Contains(err.Error(), "no such column")) {
		return fmt.Errorf("%w; the tables of sqlite/jobs may be missing or at an older schema version than this sqlitejobs needs (%d): give the Queue to app.Manage beside the sqlite.Pool, which migrates its tables when the app starts", err, len(migrations))
	}
	return err
}

// now is the time on the Queue's clock.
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

// poke wakes the running Worker of the Queue, if there is one, to claim from queue q at once.
func (c *Queue) poke(q string) {
	c.mu.Lock()
	r := c.run
	c.mu.Unlock()
	if r != nil {
		r.poke(q)
	}
}

// committed reports whether a statement through db is committed when it returns: db is the pool,
// or the Queue's own DB when that is not a transaction. Anything else (a sqlite.WithTx, a *sql.Conn
// that may have begun one) may hold a transaction that has not committed.
func (c *Queue) committed(db sqlite.DB) bool {
	if _, ok := db.(*sqlite.Pool); ok {
		return true
	}
	if _, tx := c.db.(sqlite.Tx); tx {
		return false
	}
	if r := reflect.TypeOf(db); r != nil && r.Comparable() && reflect.TypeOf(c.db) == r {
		return any(db) == any(c.db)
	}
	return false
}

// busy runs f again while it fails with sqlite.ErrContention (another connection held the write
// lock past the busy timeout), until ctx ends, with jittered backoff so contending callers do not
// synchronize.
func busy(ctx context.Context, f func() error) error {
	return busyWhen(ctx, true, f)
}

// busyWhen runs f once when retry is false (for example inside a caller's own transaction, where
// re-running on ErrContention is the caller's responsibility), and retries on sqlite.ErrContention
// with jittered backoff when retry is true.
func busyWhen(ctx context.Context, retry bool, f func() error) error {
	for {
		err := f()
		if !retry || !errors.Is(err, sqlite.ErrContention) {
			return err
		}
		wait := busyBackoff/2 + mrand.N(busyBackoff)
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return err
		case <-t.C:
		}
	}
}

// jsonArray is v as a JSON array, for a statement that reads it with json_each.
func jsonArray(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("sqlite/jobs: encoding %T as JSON: %v", v, err)) // strings and numbers always encode
	}
	if string(b) == "null" {
		return "[]"
	}
	return string(b)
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
// not sort after the last made by this process is the last plus one. Stored as its text, which
// sorts as its bytes do.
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
// `var pool *sqlite.Pool` given as DB would pass a nil check and fail at the first statement.
func nilPointer(v any) bool {
	r := reflect.ValueOf(v)
	return r.Kind() == reflect.Pointer && r.IsNil()
}
