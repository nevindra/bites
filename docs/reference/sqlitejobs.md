# sqlite/jobs

**The module that keeps the background jobs of an application on one instance in its SQLite file, in the names of [`pg/jobs`](./pgjobs.md): typed kinds, enqueued in the caller's transaction, claimed inside a transaction that holds the write lock, under a lease a heartbeat extends, retried with back-off, unique while waiting or running, periodic once per period across a restart, and run at least once.**

**Guide:** [Background jobs](../guide/background-jobs.md) · **Design:** [Background work](../design/background-work.md)

`github.com/nevindra/bites/modules/sqlite/jobs` is a package of the `modules/sqlite` module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on [`modules/sqlite`](./sqlite.md), whose `sqlite.DB` is what the Queue runs its statements on and whose `*sqlite.Pool` is the Component that migrates its tables, and through it on `modernc.org/sqlite` at v1.63.0. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/sqlite/jobs && go test ./...` and need no server and no variable. The decisions are [ADR 0122](../adr/0122-sqlite-is-a-module-of-its-own-with-pgs-shape-over-database-sql-and-modernc.md) (SQLite, one instance, stores in pg's shape) and [ADR 0095](../adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md) (the queue).

```go
pool := sqlite.Open("data/app.db", sqlite.Options{})
queue := jobs.New(pool) // jobs.NewWith(pool, jobs.Options{...}) for the knobs
welcome := queue.Kind("welcome-mail", sendWelcome)
app.Manage(pool, queue, queue.Worker()) // the pool migrates the Queue's tables at start; a process that only enqueues leaves the Worker out

// in a handler, in the transaction that creates the user:
err = sqlite.WithTx(ctx, pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
	// ... insert the user ...
	_, err := welcome.Enqueue(ctx, tx, Welcome{UserID: id})
	return err
})
```

**Every call is a method.** `Kind` is a generic method of the Queue, called as `queue.Kind(name, handle)`, never `jobs.Kind(jobs, ...)`: `sqlite/jobs.Kind` is the type it returns. `Enqueue`, `Cron` and the rest are methods of that `*Kind[T]`, called as `welcome.Cron(spec, args)`.

**What differs from pg/jobs.** Each difference is said on the name it touches:

| pg/jobs | sqlite/jobs | Why |
|---|---|---|
| `Options.Notify`, `Notifier` | none: an `Enqueue` through the pool wakes this process's Worker; one in a transaction is found at the next poll (`PollEvery`, **1 second**) | SQLite has no LISTEN/NOTIFY and there is no other instance; `database/sql` tells nobody when a transaction commits |
| `Options.Table`, `DefaultTable` | [`sqlite/jobs.Table`](#sqlitejobstable), fixed: `bites_jobs`, `bites_jobs_periodic`, `bites_jobs_queues` | every statement is a `sqlite` declaration that `Pool.Check` prepares, made once by the first `New` |
| `FOR UPDATE SKIP LOCKED`, an advisory lock for `MaxRunningPerKey` | an `UPDATE ... RETURNING` inside `sqlite.WithTx`, whose `BEGIN IMMEDIATE` holds the write lock | SQLite has no row lock; it has one writer |
| `Querier` (pgx) | [`sqlite.DB`](./sqlite.md) | the database/sql surface `sqlite` shares |
| `Job.Fence`, `Job.Complete`, `Job.Fail` take a `pg.Tx` | they take a `sqlite.Tx` | the transaction of a `*sqlite.Pool` |
| `Fence` keeps a `FOR KEY SHARE` lock on the row | `Fence` is a write, so its transaction holds the database's write lock | the only lock SQLite has |
| times to the microsecond | times to the millisecond, UTC text | what `sqlite` binds and reads |

**The statements are declared by the first `New` or `NewWith`.** A program that links `sqlite/jobs` and makes no Queue has nothing of it checked. Once a Queue is made, every `sqlite.Pool.Check` and `sqlitetest.Check` of the process prepares its statements, so the pool is given the Queue's `Migrations`: `app.Manage(pool, jobs, ...)`, or `sqlitetest.Migrate(t, pool, jobs.Migrations())` in a test. Without them the check reports `no such table: bites_jobs` at the lines of this package.

**Delivery is at least once.** A job runs again when its process dies mid-run, when the statement that records its success fails for good, and when a stop could not wait for it, so a handler must be idempotent: key what it writes on `Job.ID` or `Job.ScheduledAt`. A write to this database keyed on `Job.ID` happens once; an effect outside it cannot be made to happen once by the queue. Pass `job.ID.String()` as the other service's idempotency key when it takes one.

**One instance, one writer.** The Worker runs in the one process that serves the file. A second process on the same file (a tool that enqueues, the next release starting while the last stops) is safe: claims are serialized by the write lock and the lease keeps a job from running twice at once. Every write waits for the write lock: a claim, a heartbeat and the record of an attempt wait up to the pool's busy timeout and then try again, the record of an attempt for up to **30 seconds**, the heartbeat for a third of `Lease`. A transaction held longer leaves the job to its lease, and it runs again once the lease has run out, as after a crash. A poll reads first whether anything is due, which never waits for the writer, so an idle Worker takes no write lock.

Ids are `uuid.UUID` (the standard library's) of version 7 made in Go on the Queue's clock, stored as their text, which sorts as their bytes do.

The tables are made by version 1 of `Migrations`, which the app applies at start when the Queue and the `*sqlite.Pool` are given to `Manage` ([`sqlite.Pool.Migrate`](./sqlite.md)), recording it in `bites_migrations`:

```sql
CREATE TABLE bites_jobs (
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
```

The indexes are partial on the live states, so a claim reads the due jobs and not the completed ones the table keeps. An application may read the table with its own SQL and add its own indexes; it changes the rows only through the Queue.

### `sqlite/jobs.New`

```go
func New(db sqlite.DB) *Queue
func NewWith(db sqlite.DB, o Options) *Queue
```

New returns a Queue on `db` with the defaults of [`sqlite/jobs.Options`](#sqlitejobsoptions); NewWith takes the knobs. Neither connects anything: the tables are made and checked at start, when the Queue is given to `app.Manage` beside the pool. `db` is the application's `*sqlite.Pool`, or the pool wrapped by `sqlite.Observe`; it is never closed by the Queue. The Queue begins its own transactions on it from several goroutines, so give the pool and not a transaction. The first call of either in the process declares the Queue's statements, which every `Pool.Check` then prepares. Both panic, `sqlite/jobs.New: <reason>` and `registered at file.go:N` on the next line, for each row of this table:

| Mistake | Message begins |
|---|---|
| `db` is nil, or a nil pointer such as `(*sqlite.Pool)(nil)` | `db is nil: give the application's pool` |
| a queue name is not a plain name | `queue "<name>" is not a plain name` |
| a queue runs fewer than one job at once | `queue "<name>" runs 0 jobs at once: give at least 1` |
| a duration is negative | `<Field> is <d>, which is not a time` |
| `PollEvery` under 10 ms | `PollEvery is <d>: give at least 10ms` |
| `Lease` under one second | `Lease is <d>: give at least one second` |
| an Observer is nil | `Observers[<i>] is nil` |

### `sqlite/jobs.Options`

```go
type Options struct {
	Queues        map[string]int
	Clock         bites.Clock
	PollEvery     time.Duration
	Lease         time.Duration
	KeepCompleted time.Duration
	KeepFailed    time.Duration
	Observers     []Observer
	StopWait      time.Duration
	Log           *slog.Logger
	OnFailed      func(ctx context.Context, job Record, err error)
}
```

There is no `Table` (the names are fixed, see [`sqlite/jobs.Table`](#sqlitejobstable)) and no `Notify` (one process).

| Field | Default | What it is |
|---|---|---|
| `Queues` | `{"default": 10}` | each queue and how many of its jobs the Worker runs at once; a kind's queue and an enqueue's must be one of them |
| `Clock` | the real clock | the one clock every time of the Queue is read on and its timers run on; give the test's `bitetest.Clock` |
| `PollEvery` | **1 second**, at least 10 ms | how often the Worker claims without a wake-up, takes back expired leases and enqueues due periods |
| `Lease` | **30 seconds**, at least 1 second | how long a claim holds a job without a heartbeat; the Worker extends it every third |
| `KeepCompleted` | **24 hours** | how long `Prune` keeps a completed job |
| `KeepFailed` | **7 days** | how long `Prune` keeps a failed or cancelled job |
| `Observers` | none | see each attempt |
| `StopWait` | **20 seconds** | how long the Worker lets running jobs finish once the app stops it, before it cancels them with `ErrStopping`; it and the second after must stay under the app's `ComponentTimeout` (**30 seconds**) |
| `Log` | the app's logger once the Worker started, else `slog.Default()` | the Queue's own lines |
| `OnFailed` | none | called after a job transitions to `StateFailed` (final attempt failure, `Fail`, `Job.Fail`, or final-attempt `Rescue`), outside the transaction with the final `Record` and cause; during Worker housekeeping, rescue hooks run asynchronously off `houseLoop` on a dedicated queue, which a stop waits for within `StopWait`, logging at Warn the ids of the jobs whose hook it could not wait for; panics are recovered and logged |

With the Worker running on a test clock, an `Advance` past `Lease` while a job runs cancels its `ctx` with `ErrLost`, as a heartbeat that came too late does, so such a test gives a longer `Lease` or runs its jobs with `Work`. SQLite has one writer, so the jobs that run at once write one after another; more workers help jobs that wait on something else.

### `sqlite/jobs.Queue`

```go
type Queue struct { /* unexported */ }
```

Queue is the job queue of one application on its SQLite file: its kinds, Enqueue, its Worker, `Work`, and what an operator page reads and changes. It is a Component with `Migrations`, `Check`, `Run` and `ComponentName`: give it to `app.Manage` beside the pool. Make one with `New` or `NewWith`; the zero value is not usable. Safe for concurrent use.

### `sqlite/jobs.Migrations`

```go
func Migrations() migrate.Set
```

Migrations is the schema of the `sqlite/jobs` tables as the [`migrate.Set`](./migrate.md#migrateset) named `sqlitejobs`: version 1 creates `bites_jobs`, its indexes, `bites_jobs_periodic` and `bites_jobs_queues`, all `STRICT`. Pass it to `sqlitetest.Migrate` or a migration tool without constructing a `Queue`; [`Queue.Migrations`](#sqlitejobsqueuemigrations) returns the same set for `app.Manage`.

### `sqlite/jobs.Queue.Migrations`

```go
func (c *Queue) Migrations() migrate.Set
```

Migrations is the schema of the Queue's tables as the [`migrate.Set`](./migrate.md#migrateset) named `sqlitejobs`: version 1 makes the jobs table, its indexes, the periodic table and the table of queues, all `STRICT`. The app applies it at start when the Queue is given to `Manage` beside the `*sqlite.Pool`; `Enqueue` and `Work` add that advice to an error naming a table or column the database lacks. A release adds a version and never changes a released one ([ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)).

### `sqlite/jobs.Queue.MigrationTarget`

```go
func (c *Queue) MigrationTarget() bites.Migrator
```

MigrationTarget returns the pool of the second database (`sqlite.Options.Database`) the Queue was made on, and nil on the default database's. It makes the Queue a [`bites.MigrationTarget`](./app.md#migrationtarget): `app.Manage(db, analytics.Secondary(), queue)` applies `Migrations` on the second database.

### `sqlite/jobs.Queue.Check`

```go
func (c *Queue) Check(ctx context.Context) error
```

Check is the Queue's start-up check, which the app runs after the migrations: it refuses tables behind `Migrations` with `sqlite/jobs: the tables of set "sqlitejobs" are at version 0 and this code needs version 1: give the Queue to app.Manage beside the sqlite.Pool (the Secondary() of the pool of a second database), which applies versions 1 to 1 when the app starts (a test runs sqlitetest.Migrate(t, pool, jobs.Migrations()))`, logs tables ahead of this sqlite/jobs at Info (after a rollback to an older binary), and logs each paused queue at Warn with its reason.

### `sqlite/jobs.Queue.Run`

```go
func (c *Queue) Run(ctx context.Context) error
```

Run runs no job: that is the [`sqlite/jobs.Worker`](#sqlitejobsworker). The app calls it for a Queue given to `Manage`. When `Manage` was not given the Queue's Worker too, in any order, and the Queue has a kind, it logs one line at Info, `sqlite/jobs: enqueueing only: app.Manage was given the Queue and not its Worker, so this process runs none of its jobs and schedules, which wait for a process that does: give the Worker as app.Manage(queue.Worker()) to run them here`, with `kinds` and `schedules` (how many). It is not a warning, because a process that only enqueues is a correct one. It returns nil once `ctx` has ended.

### `sqlite/jobs.Queue.ComponentName`

```go
func (c *Queue) ComponentName() string
```

ComponentName is how the app's log and errors call the Queue: `sqlitejobs`.

### `sqlite/jobs.Queue.Worker`

```go
func (c *Queue) Worker() *Worker
```

Worker returns the [`sqlite/jobs.Worker`](#sqlitejobsworker) of the Queue, the Component that claims and runs its jobs. Managing the Queue alone runs nothing, and [`Queue.Run`](#sqlitejobsqueuerun) says so in the log. The Queue serves one running Worker at a time.

### `sqlite/jobs.Worker`

```go
type Worker struct { /* unexported */ }
func (w *Worker) ComponentName() string
func (w *Worker) Check(ctx context.Context) error
func (w *Worker) Run(ctx context.Context) error
```

Worker is the Component that runs the jobs of a Queue and the schedules of its kinds ([`Kind.Every`](#sqlitejobskindevery) and [`Kind.Cron`](#sqlitejobskindcron)) in this process: give it to `app.Manage` after the Queue. A process that only enqueues does not give it.

- `ComponentName` is `sqlitejobs worker`.
- `Check` refuses tables behind the Queue's `Migrations`, adding `give the Queue to app.Manage, before the Worker`.
- `Run` starts the claiming, the heartbeat, the housekeeping and the schedules, and closes registration. Its start-up line is `sqlite/jobs: working`, with the queues, the kinds, `poll` and `lease`.
- It claims due jobs at once after an `Enqueue` through the pool, in the queue the job went on, and in every queue each `PollEvery`, extends the leases of its running jobs, takes back expired ones (never a job it is running itself, so a machine clock set forward does not start a second run beside the first), enqueues due periods, and prunes once a minute.
- A poll reads whether anything is due first and takes the write lock only when there is work.
- A second `Run` while one goes on returns `the Worker is already running: give Manage one Worker per Queue`.
- When the app ends `Run`'s context, after its drain, `Run` stops claiming and waits for the running jobs up to `StopWait`. It cancels the rest with `ErrStopping`, waits up to one second more, and makes each job whose handler returned available again with its attempt given back, so the next start runs it at once.
- The `OnFailed` calls of the jobs it took back are waited for in the same `StopWait`, and the ones it could not wait for are logged by id.
- A claim that waits for another writer is cut off at the stop and takes nothing.
- A handler that ignores its `ctx` keeps its job until the lease runs out, and its id is logged at Warn.

### `sqlite/jobs.Queue.Work`

```go
func (c *Queue) Work(ctx context.Context) (int, error)
```

Work runs every due job on the caller's goroutine, one at a time, until none is due, and returns how many attempts it ran. It first takes back expired leases and enqueues due `Kind.Every` and `Kind.Cron` periods. The jobs a run enqueues run too when due, and a job is attempted at most once by one call: one that is due again at once (a `Snooze(0)`, an `OnFailed` that calls `Retry`) waits for the next. It is for a test that expects a job to fail, for a tool that drains a queue, and under [`sqlite/jobs/jobstest.RunDue`](#sqlitejobsjobstestrundue); its attempts have their timeout and no heartbeat. Cancelling `ctx` puts the running job back without counting the attempt.

### `sqlite/jobs.Queue.Rescue`

```go
func (c *Queue) Rescue(ctx context.Context) (int, error)
```

Rescue takes back every job whose lease has run out on the Queue's clock: each becomes available again with jittered exponential back-off, or failed when that was its final attempt (invoking `Options.OnFailed` if set), and returns how many jobs were rescued. A job this process's running Worker still runs is left out. The Worker and `Queue.Work` call it automatically; call it directly in tests (or through [`sqlite/jobs/jobstest.Rescue`](#sqlitejobsjobstestrescue)) to rescue expired leases without claiming due jobs yet.

### `sqlite/jobs.Queue.Prune`

```go
func (c *Queue) Prune(ctx context.Context) (int, error)
```

Prune deletes the completed jobs that finished more than `KeepCompleted` ago and the failed and cancelled ones past `KeepFailed`, on the Queue's clock, 1,000 rows a statement, and returns how many. The Worker runs it once a minute.

### `sqlite/jobs.Queue.Counts`

```go
func (c *Queue) Counts(ctx context.Context) ([]Count, error)
```

Counts returns how many jobs each queue has in each state, sorted by queue and state, pairs with none left out, and of the available jobs how many are due now on the Queue's clock (`Count.Due`) and the run time of the one that has waited longest (`Count.OldestDue`), in one statement. It reads the whole table.

### `sqlite/jobs.Queue.List`

```go
func (c *Queue) List(ctx context.Context, o ListOptions) ([]Record, error)
```

List returns jobs newest first, as `ListOptions` selects them. A limit outside 0 to 1000 is an error.

### `sqlite/jobs.Queue.Get`

```go
func (c *Queue) Get(ctx context.Context, id uuid.UUID) (Record, error)
```

Get returns one job, or `ErrNotFound`.

### `sqlite/jobs.Queue.Retry`

```go
func (c *Queue) Retry(ctx context.Context, db sqlite.DB, id uuid.UUID) error
```

Retry makes a job due now with a fresh set of attempts through `db` (the pool, or the caller's transaction so the retry commits with the caller's own domain writes, as `Enqueue`, `Pause` and `Resume` do): a failed or cancelled job runs again, a completed one runs once more, an available one stops waiting. Its last error stays until an attempt replaces it. Through the pool it wakes this process's Worker; through a transaction it does not, since the commit is not known yet. It returns `ErrNotFound`, `ErrRunning`, a nil `db` error, or `sqlite/jobs: retry <id>: another available or running job of its kind holds its unique key; ...`.

### `sqlite/jobs.Queue.Cancel`

```go
func (c *Queue) Cancel(ctx context.Context, db sqlite.DB, id uuid.UUID) error
```

Cancel makes a job cancelled through `db` (the pool, or the caller's transaction) so it never runs again: an available one at once; a running one is told through its `ctx`, cause `ErrLost`, at once when Cancel runs on the pool for a job in this process, and at its next `Fence`, `Complete`, `Fail` or heartbeat otherwise (through a transaction Cancel does not cancel the in-memory worker before commit, so a rollback leaves a running job untouched). What its handler returns afterwards is not recorded. Cancel is a write, so it waits for a handler's transaction that holds `Job.Fence`, `Job.Complete` or `Job.Fail`: a fenced write never commits after Cancel returned, and when that transaction completed or failed the job Cancel returns `ErrFinished`. Through the pool it retries on `sqlite.ErrContention` until `ctx` ends. It returns `ErrNotFound`, a nil `db` error, and `ErrFinished` for a job that has completed, failed or been cancelled.

### `sqlite/jobs.Queue.Pause`

```go
func (c *Queue) Pause(ctx context.Context, db sqlite.DB, queue, reason string) (wasPaused bool, err error)
```

Pause stops the Worker from claiming the jobs of `queue` until `Resume`, and records `reason` and the time, through `db`: the pool, or the caller's transaction (`pool.BeginTx`), so the pause commits or rolls back with the caller's own write. It returns `wasPaused` true for a queue already paused, and then replaces the reason and keeps the time (`Paused.Since`): the last Pause says why the queue waits, so an operator's Pause replaces an automatic one. A caller that must not replace a reason reads it first with [`PauseOf`](#sqlitejobsqueuepauseof) in the same transaction. Pause is a read and an upsert in one [`sqlite.WithTx`](./sqlite.md#sqlitetx) on `db` (a savepoint in the caller's transaction). Once the pause has committed no claim of the queue takes a job: through the pool that is when Pause returns; a transaction holds the write lock from Pause until it ends, and the claims wait for it. Jobs already running go on; Enqueue still stores jobs, which wait. The pause is in the database, so it holds across a restart. It returns an error for a queue not in `Options.Queues`, an empty reason, a nil `db` and a `db` `sqlite.WithTx` cannot begin on.

Through the pool, whose statements commit as they run, a pause it makes is logged at Warn with the reason, and a reason it replaces at Warn with the old one and `since`. Through anything else, taken as the caller's transaction, it logs nothing, since the commit is not known when Pause returns: the caller logs or audits the pause after its commit.

### `sqlite/jobs.Queue.PauseOf`

```go
func (c *Queue) PauseOf(ctx context.Context, db sqlite.DB, queue string) (p Paused, paused bool, err error)
```

PauseOf reports whether `queue` is paused, and the reason and time when it is, through `db`. Read it in the caller's transaction before a Pause or a Resume that depends on it, as a probe that resumes only its own automatic pause does:

```go
err := sqlite.WithTx(ctx, pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
	p, paused, err := queue.PauseOf(ctx, tx, "mail")
	if err != nil || !paused || p.Reason != probeReason {
		return err
	}
	return queue.Resume(ctx, tx, "mail")
})
```

SQLite has no row lock, and PauseOf takes none. A read-write transaction of `sqlite.WithTx` or `pool.BeginTx` begins IMMEDIATE and holds the database's one write lock from its BEGIN to its end. So what PauseOf read in it holds against every other Pause, Resume and claim, of every process on the file, a queue with no row yet included. Keep the transaction short: every writer waits for it. Through the pool the read is a statement of its own, so the answer is only a read; use `Pauses` for an operator page. Not paused is the zero `Paused` and `paused` false. It returns an error for a queue not in `Options.Queues` and a nil `db`.

### `sqlite/jobs.Queue.Resume`

```go
func (c *Queue) Resume(ctx context.Context, db sqlite.DB, queue string) error
```

Resume lets the Worker claim the queue's jobs again, through `db`: the pool, or the caller's transaction. Through the pool the Worker claims at once; through a transaction at its next poll, since it cannot tell when the transaction commits. No claim sees the queue resumed before that commit. Resuming a queue that is not paused changes nothing; a Resume that depends on why the queue is paused reads it first with `PauseOf` in the same transaction. It returns an error for a queue not in `Options.Queues` and a nil `db`. It logs at Info through the pool, and logs nothing through the caller's transaction, as Pause.

### `sqlite/jobs.Queue.Pauses`

```go
func (c *Queue) Pauses(ctx context.Context, db sqlite.DB) ([]Paused, error)
```

Pauses lists the paused queues by name, through `db`: the pool, for an operator page beside `Counts`, or the caller's transaction, which sees its own Pause and Resume before they commit. A decision on one queue's pause reads it with `PauseOf`. It returns an error for a nil `db`.

### `sqlite/jobs.Paused`

```go
type Paused struct {
	Queue  string
	Reason string
	Since  time.Time
}
```

Paused is a paused queue, from `Pauses` and `PauseOf`: its name, the reason the last Pause was given, and when it was first paused, on the Queue's clock to the millisecond. A Pause of a queue paused already replaces `Reason` and keeps `Since`.

### `sqlite/jobs.Queue.Kind`

```go
func (c *Queue) Kind[T any](name string, handle func(ctx context.Context, job Job[T]) error, opts ...KindOptions) *Kind[T]
```

Kind adds a kind whose jobs carry arguments of type `T` (inferred from `handle`), run by `handle`, and returns the `Kind` to enqueue them with: the only way to. `handle` returns nil when done; any other error is a failed attempt, tried again after the kind's back-off until its attempts are spent, and then the job is kept as failed with that error. `Fail(err)` fails it at once; `Snooze(d)` runs it again after `d` without counting an attempt; a panic is a failed attempt, logged with its stack, and so is a handler that ends its goroutine with `runtime.Goexit` (a `t.FailNow` in a test), logged at Error. An error that panics when it is read, such as a nil `*APIError` returned as an `error`, is a failed attempt too: its text is `*app.APIError (its Error method panicked)`, and the panic is logged at Error. Arguments are JSON (`encoding/json/v2`); a job whose arguments do not decode into `T` fails at once. Register every kind in every process that enqueues or runs it. It panics, `sqlite/jobs.Queue.Kind("<name>"): <reason>` and the line, for a name that is not a plain name (letters, digits, `.`, `_`, `:`, `-`, at most 100 bytes), a kind of that name already registered, a nil `handle`, a `T` that [`job.CheckArgs`](./app.md#jobcheckargs) refuses, since the handler would get other arguments than the ones enqueued, a queue not in `Options.Queues` (or `DefaultQueue` when `KindOptions.Queue` is zero and it is not declared), a `NamedQueue` made by another `Queue`, a negative `MaxAttempts`, `Timeout` or `MaxRunningPerKey`, two options values, and a `Kind` after the Worker started.

### `sqlite/jobs.Queue.Named`

```go
func (c *Queue) Named(name string) NamedQueue
```

Named returns the queue called `name`, one of the keys of `Options.Queues`, to give to `KindOptions.Queue` and `EnqueueOptions.Queue`. Call it where the kinds are registered and keep the value. It panics, `sqlite/jobs.Queue.Named("<name>"): the queue is not one of Options.Queues (<declared>): add it there, as Queues: map[string]int{"<name>": <workers>}, or name one of them` and the line, for a name that is not declared.

### `sqlite/jobs.NamedQueue`

```go
type NamedQueue struct { /* unexported */ }
```

NamedQueue is one of the queues the `Queue` was declared with. `KindOptions.Queue` and `EnqueueOptions.Queue` take it and not a string, so a name that is not declared cannot reach an `Enqueue`. The zero value means "none given": the kind's own queue for an enqueue, `DefaultQueue` for a kind. A `NamedQueue` of another `Queue` is refused by `Kind` and returned as an error by `Enqueue`.

### `sqlite/jobs.NamedQueue.String`

```go
func (n NamedQueue) String() string
```

String is the queue's name, such as `mail`; empty for the zero value.

### `sqlite/jobs.KindOptions`

```go
type KindOptions struct {
	Queue            NamedQueue
	MaxAttempts      int
	Timeout          time.Duration
	Backoff          func(attempt int) time.Duration
	MaxRunningPerKey int
}
```

| Field | Zero value | What it is |
|---|---|---|
| `Queue` | `DefaultQueue` | where the kind's jobs go unless an enqueue says |
| `MaxAttempts` | **20** | the attempts a job has unless its enqueue says; 1 is never retried |
| `Timeout` | **1 minute** | bounds one attempt: its `ctx` is cancelled with `context.DeadlineExceeded`, and an error after it begins `the attempt ran past its timeout of <d>`. Go cannot stop a handler that ignores its `ctx`: it keeps its worker and its job until it returns, and one still running **5 seconds** past its `Timeout` is logged at Error with its id, its kind and how long it has run, then once a minute. |
| `Backoff` | `DefaultBackoff` | the wait after failed attempt n; a negative result is zero. `Kind` calls it for attempts 1 to `MaxAttempts`-1 (at most 1000) and refuses one that panics; a panic at a later attempt, which an enqueue's `MaxAttempts` allows, is recovered and logged at Error, and the job waits the time of `DefaultBackoff` |
| `MaxRunningPerKey` | no limit | how many jobs of the kind with one `EnqueueOptions.LimitKey` run at once; an Enqueue with a key is refused without it, and a job with no key, one a schedule enqueued included, is not limited |

A job whose key has no free place stays available and is claimed when one ends in this process, and within `PollEvery` when it ends in another. A claim ranks only the first due jobs, so when one key fills them the Worker claims again at once for the other keys. The claim counts the running jobs of each key inside its `IMMEDIATE` transaction, so no lock beyond SQLite's own is taken. After a kind moves to another queue, the jobs stored in the old one keep the limit there. The limit counts running rows, not handlers: a handler still at work after its job was cancelled, completed with `Job.Complete` or taken back after its lease frees its place early.

### `sqlite/jobs.Kind`

```go
type Kind[T any] struct { /* unexported */ }
```

Kind is a registered kind with arguments of type `T`. Make one with `Queue.Kind`.

### `sqlite/jobs.Kind.Name`

```go
func (k *Kind[T]) Name() string
```

Name is the name the kind was registered with, for `ListOptions.Kind`.

### `sqlite/jobs.Kind.Enqueue`

```go
func (k *Kind[T]) Enqueue(ctx context.Context, db sqlite.DB, args T, opts ...EnqueueOptions) (Enqueued, error)
```

Enqueue stores a job of the kind through `db`: the caller's transaction (the `sqlite.Tx` that `sqlite.WithTx` hands its function, or a `*sql.Tx` of the pool), so it is stored if and only if the transaction commits, or the pool for a job on its own.

- **Through the pool** the job is committed when Enqueue returns, and a job due now wakes this process's running Worker at once.
- **In a transaction** the job is found at the Worker's next poll, never before the commit: `database/sql` tells nobody when a transaction commits, and SQLite has no LISTEN/NOTIFY.
- **A `UniqueKey`** that an available or running job of the kind holds stores nothing; the result names that job with `Duplicate` set.
- The trace of `ctx` (`observe.TraceFrom`) is stored with the job.

It returns an error beginning `sqlite/jobs: enqueue <kind>: `, and stores nothing, for a nil `db`, arguments that do not encode or are over `MaxArgs`, `RunAt` and `Delay` both set, a negative `Delay` or `MaxAttempts`, a priority outside -100 to 100, a queue not in `Options.Queues`, a unique key over `MaxUniqueKey` or not UTF-8 with no NUL, a `LimitKey` for a kind with no `MaxRunningPerKey`, two options values, and the database's error; an error naming a table or column the database lacks adds that the tables may be missing or behind and to give the Queue to `app.Manage` beside the `sqlite.Pool`.

### `sqlite/jobs.Kind.Every`

```go
func (k *Kind[T]) Every(interval time.Duration, args T, opts ...ScheduleOptions)
```

Every enqueues a job of the kind with `args` once in every period of `interval`. Periods count from the zero time in UTC (24 hours is a UTC day), and the period is recorded in the periodic table (a row per schedule) in the transaction that enqueues the job, so a restart, or a second process on the file, never enqueues a period twice. The job's `UniqueKey` is `<kind>@<Unix seconds>` unless `ScheduleOptions.Name` gives another name, which a second schedule of the same kind needs; a period that does not start on a whole second adds the fraction, `<kind>@1767225600.25`, so every period has its own key, and a period whose key an unfinished job already holds enqueues nothing and is logged at Warn. Its `ScheduledAt` is the period's start. A period is seen at the Worker's poll and by `Work`; when `interval` is shorter than `Options.PollEvery`, registration succeeds and the Worker logs a `Warn` at start explaining that the schedule runs at most once per `PollEvery` unless woken. A period missed while the process was stopped is enqueued once when it starts, and the ones before it are not; a new schedule's current period runs at once. It panics, `sqlite/jobs: Kind("<kind>").Every("<name>"): <reason>` and the line, for a non-positive `interval`, a name that is not plain or is another schedule's, arguments that do not encode, two options values, and a call after the Worker started.

### `sqlite/jobs.Kind.Cron`

```go
func (k *Kind[T]) Cron(spec string, args T, opts ...ScheduleOptions)
```

Cron enqueues a job of the kind with `args` at each time of `spec`. `spec` starts with its time zone, `"CRON_TZ=Asia/Jakarta 0 2 * * *"` (`TZ=` is read too), required and never `Local`, as [`job.Cron`](./app.md#jobcron) reads it: a binary on an image with no zoneinfo imports `time/tzdata` or is built with `-tags timetzdata`. Schedules follow `Options.Clock` (or the real clock when nil) and persist the last recorded occurrence in `bites_jobs_periodic` in the transaction that enqueues the job, so an occurrence is enqueued once across a restart and an occurrence missed while no Worker ran is caught up once (enqueuing the latest missed occurrence, however late, and skipping older ones) when a Worker starts or polls. For a run that is worth nothing late, compare the time with `job.ScheduledAt` in the handler and return nil. A schedule never recorded has missed nothing: its first occurrence is the next one. Both the Worker and [`Queue.Work`](#sqlitejobsqueuework) evaluate due cron schedules, so `Work` and `jobstest.RunDue` exercise `Kind.Cron` without a running Worker. A process that registers the kind and does not run the Worker or `Work` runs no schedule. The job's `ScheduledAt` is the occurrence and its `UniqueKey` is `<schedule>@<Unix seconds>`. It panics with `job.Cron`'s message for a spec, zone or missing zone it refuses, and as `Every` does for the rest, naming the line of the `Kind.Cron` call.

### `sqlite/jobs.ScheduleOptions`

```go
type ScheduleOptions struct {
	Name string
}
```

`Name` names the schedule in the periodic table, in the unique key of its jobs and in the logs. Empty means the kind's name, which a kind with one schedule uses. A second schedule of the kind is refused without a `Name`. Changing a `Name` makes a new schedule whose current period runs at once.

### `sqlite/jobs.Job`

```go
type Job[T any] struct {
	ID          uuid.UUID
	Kind        string
	Queue       string
	Args        T
	Attempt     int
	MaxAttempts int
	Priority    int
	UniqueKey   string
	LimitKey    string
	ScheduledAt time.Time
	CreatedAt   time.Time
}
```

Job is what a handler gets. `Attempt` is 1 on the first run; a snooze and a release at shutdown do not count, a lease that ran out does, and the job then waits `2^(attempt-1) - 1` seconds, at most an hour, plus up to 20% random jitter before it is claimed again (the first rescue is due at once), so a job that kills its process does not run its attempts one after another. When `Attempt` equals `MaxAttempts` and the handler returns an error, the job fails for good. `ScheduledAt` is when the job was first due (enqueued, its `RunAt` or `Delay`, or its period's start), to the millisecond, and does not change on a retry or a snooze: the value to key an idempotent write on. The attempt's `ctx` carries the trace the job was enqueued under, with a span of its own.

### `sqlite/jobs.Job.Fence`

```go
func (j Job[T]) Fence(ctx context.Context, tx sqlite.Tx) error
```

Fence makes `tx`'s writes count only while this attempt still holds the job: it checks in `tx` that the job runs under this attempt's claim, with a statement that writes, so `tx` holds the database's write lock until it ends and the job cannot be taken back meanwhile. It returns an error wrapping `ErrLost` when the job is no longer this attempt's: roll `tx` back and return. While `tx` is open every other write waits, the heartbeat and the taking back included, so keep it short. It refuses a `Job` a test made and a nil `tx`; SQLite refuses it in a read-only transaction.

`tx` is a [`sqlite.Tx`](./sqlite.md#sqlitetx), so a pool given by mistake does not compile. Give the `tx` of [`sqlite.WithTx`](./sqlite.md#sqlitewithtx), or one you began with the pool's `BeginTx`, which begins it `IMMEDIATE`:

```go
tx, err := pool.BeginTx(ctx, nil) // pool is the *sqlite.Pool
if err != nil {
	return err
}
defer tx.Rollback()
```

### `sqlite/jobs.Job.Complete`

```go
func (j Job[T]) Complete(ctx context.Context, tx sqlite.Tx) error
```

Complete marks the job completed in `tx`, the handler's own transaction, so its effect and its completion commit together: a crash after the commit does not run it again, and a rollback leaves it running. It is a `Fence` too, and returns an error wrapping `ErrLost` when the job is no longer this attempt's. Call it last, just before `tx.Commit()`. The completed job's `LeaseUntil` is zero. After a commit the handler returns nil; an error it returns then is logged at Warn and not recorded, and a [`Snooze`](#sqlitejobssnooze) returned then does not run the job again. Begin `tx` as for [`Job.Fence`](#sqlitejobsjobfence).

### `sqlite/jobs.Job.Fail`

```go
func (j Job[T]) Fail(ctx context.Context, tx sqlite.Tx, cause error) error
```

Fail marks the job permanently failed in `tx`, the handler's own transaction, so its domain writes and its terminal failure commit or roll back together under lease fencing. It keeps the claim until the handler returns so the Worker clears `claim`, never overwrites `StateFailed` with `StateCompleted` if the handler returns nil (for example from `sqlite.WithTx`), and invokes `Options.OnFailed` with the recorded cause. It returns an error wrapping `ErrLost` when the job is no longer this attempt's, and refuses a `Job` a test made, a nil `tx` and a nil `cause`. Begin `tx` as for [`Job.Fence`](#sqlitejobsjobfence).

### `sqlite/jobs.EnqueueOptions`

```go
type EnqueueOptions struct {
	RunAt       time.Time
	Delay       time.Duration
	Queue       NamedQueue
	Priority    int
	MaxAttempts int
	LimitKey    string
	UniqueKey   string
}
```

The zero value is due now, on the kind's queue, priority 0, the kind's attempts and no unique key.

| Field | What it is |
|---|---|
| `RunAt` | when it becomes due, kept to the millisecond |
| `Delay` | due that long from now on the Queue's clock; give `RunAt` or `Delay` |
| `Queue` | overrides the kind's |
| `Priority` | orders the due jobs of a queue, higher first, then by run time and id; -100 to 100 |
| `MaxAttempts` | overrides the kind's |
| `LimitKey` | limits how many jobs of the kind with this key run at once to `MaxRunningPerKey`; at most 512 bytes; refused for a kind with no limit and with another queue |
| `UniqueKey` | stores nothing while a job of the kind with this key is available or running; at most 512 bytes |

### `sqlite/jobs.Enqueued`

```go
type Enqueued struct {
	ID        uuid.UUID
	Duplicate bool
}
```

Enqueued is what Enqueue did: `ID` is the job stored, or with `Duplicate` the job that holds the key.

### `sqlite/jobs.Snooze`

```go
func Snooze(d time.Duration) error
```

Snooze is what a handler returns to run its job again after `d` without counting the attempt. A negative `d` is a failed attempt whose error says `jobs.Snooze(-1s): a snooze is a time to wait; give zero or more`.

A run that completed its job with [`Job.Complete`](#sqlitejobsjobcomplete) and committed does not return `Snooze`. The job stays completed and does not run again. The attempt is logged at Warn, and its [`Outcome.Err`](#sqlitejobsoutcome) says `sqlite/jobs: the handler completed the job with Job.Complete and then returned jobs.Snooze(1m0s): a completed job does not run again; return nil after Job.Complete, or call it only in the run that finishes the job`. `Snoozed` and `Lost` are false. A run whose transaction rolled back snoozes as any other.

### `sqlite/jobs.Fail`

```go
func Fail(err error) error
```

Fail is what a handler returns when its job can never succeed: the job fails at once with `err` as its last error. It may be wrapped; `Fail(nil)` fails it with an error saying no error was given.

### `sqlite/jobs.DefaultBackoff`

```go
func DefaultBackoff(attempt int) time.Duration
```

DefaultBackoff is the wait after failed attempt n when a kind gives none: one second after the first, doubling up to one hour (from attempt 13), plus up to a fifth more at random.

### `sqlite/jobs.State`

```go
type State string
```

State is where a job stands: `StateAvailable`, `StateRunning`, `StateCompleted`, `StateFailed`, `StateCancelled`.

### `sqlite/jobs.StateAvailable`

```go
const StateAvailable State = "available"
```

A job waiting to run: due, or waiting for its time, a back-off or a snooze.

### `sqlite/jobs.StateRunning`

```go
const StateRunning State = "running"
```

A job a worker holds under a lease.

### `sqlite/jobs.StateCompleted`

```go
const StateCompleted State = "completed"
```

A job whose handler returned nil, kept for `KeepCompleted`.

### `sqlite/jobs.StateFailed`

```go
const StateFailed State = "failed"
```

A job that spent its attempts or was failed with `Fail`, kept with its last error for `KeepFailed`.

### `sqlite/jobs.StateCancelled`

```go
const StateCancelled State = "cancelled"
```

A job cancelled with `Cancel`, kept for `KeepFailed`.

### `sqlite/jobs.Record`

```go
type Record struct {
	ID          uuid.UUID
	Kind        string
	Queue       string
	State       State
	Args        []byte
	Priority    int
	Attempt     int
	MaxAttempts int
	UniqueKey   string
	LimitKey    string
	ScheduledAt time.Time
	RunAt       time.Time
	CreatedAt   time.Time
	AttemptedAt time.Time
	FinishedAt  time.Time
	LeaseUntil  time.Time
	LastError   string
	Trace       observe.Trace
}
```

Record is a job of any kind as stored, its arguments as raw JSON: what `List` and `Get` return and what an Observer sees. Its times are UTC to the millisecond. `Attempt` counts the attempts so far, the running one included. `AttemptedAt`, `FinishedAt` and `LeaseUntil` are zero when they do not apply. `Trace` is the trace context of the request that enqueued it; the zero Trace when none.

### `sqlite/jobs.Observer`

```go
type Observer interface {
	Start(ctx context.Context, job Record) context.Context
	End(ctx context.Context, job Record, out Outcome)
}
```

Observer sees each attempt: `Start` before the handler, returning the `ctx` the handler runs with, and `End` with that `ctx` after the attempt was recorded. The first of `Options.Observers` is the outermost. A panic in either is recovered and logged.

### `sqlite/jobs.Outcome`

```go
type Outcome struct {
	State    State
	Err      error
	Panicked bool
	Snoozed  bool
	Released bool
	Lost     bool
	Next     time.Time
	Took     time.Duration
}
```

Outcome is what an attempt came to. `State` is the state it left the job in (empty when `Lost` and unreadable, `StateRunning` when the record could not be written). `Snoozed` is a snooze that was recorded and `Released` a job put back at shutdown; `Lost` is a job that was no longer this worker's, so nothing was recorded. `Next` is when an available job is due again. When nothing was recorded (`Lost`, a failed write, or a job the handler had completed itself), `Snoozed` and `Released` are false and `Next` is the zero time. `Err` is the handler's error, except for a `Snooze` that did not happen: after a committed `Job.Complete` it says so (see [`Snooze`](#sqlitejobssnooze)), and when its write failed it says `sqlite/jobs: jobs.Snooze(1m0s) could not be recorded, so the job runs again once its lease has run out: <the write's error>` and wraps that error. `Took` is the handler's real time.

### `sqlite/jobs.Count`

```go
type Count struct {
	Queue     string
	State     State
	Jobs      int
	Due       int
	OldestDue time.Time
}
```

Count is the jobs of one queue in one state. `Due` is how many of them are due now on the Queue's clock, for `StateAvailable`: the jobs a claim may take, where `Jobs - Due` wait for their `RunAt`, a back-off or a snooze. `OldestDue` is the `RunAt` of the due job that has waited longest, so now minus it is how far the queue is behind; it is the zero time when none is due. Both are zero for every other state.

### `sqlite/jobs.ListOptions`

```go
type ListOptions struct {
	State  State
	Queue  string
	Kind   string
	Before uuid.UUID
	Limit  int
}
```

`State`, `Queue` and `Kind` keep only matching jobs when not empty. `Before` keeps the jobs enqueued before that id: give the last id of a page for the next. `Limit` is **100** when zero, at most 1000.

### `sqlite/jobs.ErrNotFound`

```go
var ErrNotFound error
```

Returned by `Get`, `Retry` and `Cancel` for an id with no job: never stored, or pruned. A 404.

### `sqlite/jobs.ErrRunning`

```go
var ErrRunning error
```

Returned by `Retry` for a running job. A 409.

### `sqlite/jobs.ErrFinished`

```go
var ErrFinished error
```

Returned by `Cancel` for a job that has finished. A 409.

### `sqlite/jobs.ErrStopping`

```go
var ErrStopping = errors.New("sqlite/jobs: the Worker is stopping and could not wait for this job any longer")
```

The cause of a running job's `ctx` (`context.Cause`) when the Worker stops and cannot wait for it. A handler that returns after it is put back without counting the attempt.

### `sqlite/jobs.ErrLost`

```go
var ErrLost = errors.New("sqlite/jobs: the job is no longer this worker's: it was cancelled, or its lease ran out")
```

The cause of a running job's `ctx` when it was cancelled, or when its lease could not be extended before it ran out. What the handler returns afterwards is not recorded.

### `sqlite/jobs.Table`

```go
const Table = "bites_jobs"
```

The jobs table. The periodic jobs use `bites_jobs_periodic` and the pauses `bites_jobs_queues`. Fixed, where pg/jobs has `Options.Table` and `DefaultTable`, because every statement is a declaration, made once for the process, that `sqlite.Pool.Check` prepares.

### `sqlite/jobs.DefaultQueue`

```go
const DefaultQueue = "default"
```

A kind's queue when `KindOptions.Queue` is empty, and the one queue when `Options.Queues` is.

### `sqlite/jobs.DefaultWorkers`

```go
const DefaultWorkers = 10
```

The jobs of `DefaultQueue` the Worker runs at once when `Options.Queues` is empty.

### `sqlite/jobs.DefaultMaxAttempts`

```go
const DefaultMaxAttempts = 20
```

The attempts of a job when neither its kind nor its enqueue says.

### `sqlite/jobs.DefaultTimeout`

```go
const DefaultTimeout = time.Minute
```

An attempt's timeout when `KindOptions.Timeout` is zero.

### `sqlite/jobs.DefaultLease`

```go
const DefaultLease = 30 * time.Second
```

The lease when `Options.Lease` is zero.

### `sqlite/jobs.DefaultPollEvery`

```go
const DefaultPollEvery = time.Second
```

The poll when `Options.PollEvery` is zero.

### `sqlite/jobs.DefaultKeepCompleted`

```go
const DefaultKeepCompleted = 24 * time.Hour
```

How long a completed job is kept when `Options.KeepCompleted` is zero.

### `sqlite/jobs.DefaultStopWait`

```go
const DefaultStopWait = 20 * time.Second
```

How long the Worker waits for running jobs when it stops, when `Options.StopWait` is zero.

### `sqlite/jobs.DefaultKeepFailed`

```go
const DefaultKeepFailed = 7 * 24 * time.Hour
```

How long a failed or cancelled job is kept when `Options.KeepFailed` is zero.

### `sqlite/jobs.MaxArgs`

```go
const MaxArgs = 1 << 20
```

The largest a job's arguments may be as JSON, in bytes. A job carries the ids of what it works on, not the data.

### `sqlite/jobs.MaxUniqueKey`

```go
const MaxUniqueKey = 512
```

The longest a unique key may be, in bytes.

### `sqlite/jobs/jobstest.Entry`

```go
type Entry[A any] struct {
	Record jobs.Record
	Args   A
}
```

Entry is one job of a kind as the table holds it: `Record` is the job as `List` returns it and `Args` is its arguments decoded to the kind's argument type. It is in the package `github.com/nevindra/bites/modules/sqlite/jobs/jobstest`, which is part of the module `sqlite/jobs` and imports `testing`, so an application imports it from its test files only.

### `sqlite/jobs/jobstest.Enqueued`

```go
func Enqueued[A any](t testing.TB, c *jobs.Queue, k *jobs.Kind[A]) []Entry[A]
```

Enqueued returns every job of kind `k` that `c`'s table holds, oldest first, whatever its state. Nothing enqueued is an empty slice: a test that expects no job asserts `len(...) == 0`. It reads committed rows through `Queue.List`, so a job enqueued in a transaction that has not committed is not seen, and it lists the whole file's jobs of the kind, so the Queue needs a database of the test's own (`sqlitetest.Open`). It fails the test, saying what to change, when the table cannot be read (the usual cause is that `Queue.Migrations` was not run) or a stored argument does not decode to `A`.

### `sqlite/jobs/jobstest.RunDue`

```go
func RunDue(t testing.TB, c *jobs.Queue) int
```

RunDue runs every job of `c` that is due on its clock, on the test's goroutine, as [`Queue.Work`](#sqlitejobsqueuework) does, and returns how many attempts ran. Unlike `Work` it fails the test when an attempt it ran ended in an error (a handler's error, a panic, a timeout), naming the kind, the job id, the attempt and the error. A job that failed in an earlier call and succeeds in this one does not fail it. A test that expects a failure calls `Work` and reads the job with [`Queue.Get`](#sqlitejobsqueueget). Give the Queue a `bitetest.Clock` and `Advance` it to reach a delay or a back-off.

### `sqlite/jobs/jobstest.Rescue`

```go
func Rescue(t testing.TB, c *jobs.Queue) int
```

Rescue takes back every job of `c` whose lease has run out on `c`'s clock, without claiming or running any due jobs, and returns how many were rescued. Use it with `bitetest.Clock` and [`Pause`](#sqlitejobsjobstestpause) to test lost-lease fencing and terminal rescue transitions directly against SQLite. It fails the test if the database query fails.

### `sqlite/jobs/jobstest.Pause`

```go
type Pause struct { /* unexported */ }
```

Pause is a [`jobs.Observer`](#sqlitejobsobserver) that holds one matching attempt right after SQLite claims the job and before the handler runs, so a test can advance the clock, rescue the lease and run a second attempt without modifying the production handler. Make one with [`NewPause`](#sqlitejobsjobstestnewpause) and pass it in `jobs.Options.Observers`. It fires at most once.

### `sqlite/jobs/jobstest.NewPause`

```go
func NewPause(kind string, attempt int) *Pause
```

NewPause returns a [`Pause`](#sqlitejobsjobstestpause) observer that holds the first attempt matching `kind` (empty matches any kind) and `attempt` (0 matches any attempt, positive matches that exact attempt number). It panics, naming the call line, when `attempt` is negative.

### `sqlite/jobs/jobstest.Pause.Start`

```go
func (p *Pause) Start(ctx context.Context, job jobs.Record) context.Context
```

Start implements [`jobs.Observer`](#sqlitejobsobserver): if `job` matches `kind` and `attempt` and `Pause` has not fired yet, it delivers `job` to [`Wait`](#sqlitejobsjobstestpausewait) and blocks until [`Release`](#sqlitejobsjobstestpauserelease) is called or `ctx` is cancelled.

### `sqlite/jobs/jobstest.Pause.End`

```go
func (p *Pause) End(context.Context, jobs.Record, jobs.Outcome)
```

End implements [`jobs.Observer`](#sqlitejobsobserver) and does nothing.

### `sqlite/jobs/jobstest.Pause.Wait`

```go
func (p *Pause) Wait(t testing.TB) jobs.Record
```

Wait blocks until the matching attempt is claimed and paused, returning its claimed `jobs.Record`. It fails the test if `t.Context()` ends before the attempt arrives.

### `sqlite/jobs/jobstest.Pause.Release`

```go
func (p *Pause) Release()
```

Release resumes the paused attempt. Calling Release more than once or before Wait is harmless, so it is safe to register with `t.Cleanup(pause.Release)`.

### `sqlite/jobs.NewWith`

```go
func NewWith(db sqlite.DB, o Options) *Queue
```

NewWith is [`New`](#sqlitejobsnew) with the knobs of [`Options`](#sqlitejobsoptions). It panics, naming the line that called it, when `db` is nil, a queue name is not a plain name or runs fewer than one job at once, a duration is negative, `PollEvery` is under 10ms, `Lease` is under a second, or an `Observer` is nil.

### `sqlite/jobs.Worker.ComponentName`, `sqlite/jobs.Worker.Check`, `sqlite/jobs.Worker.Run`

```go
func (w *Worker) ComponentName() string
func (w *Worker) Check(ctx context.Context) error
func (w *Worker) Run(ctx context.Context) error
```

The methods that make a [`Worker`](#sqlitejobsworker) a Component. `ComponentName` is how the log and the errors of the app call it (`sqlitejobs worker`). `Check` refuses tables behind the Queue's `Migrations`: the Worker cannot claim from tables that were never made, and the error says to give the Queue to `app.Manage` beside the pool and before the Worker. `Run` starts the claiming, the heartbeat, the housekeeping and the schedules, and returns nil once `ctx` has ended and the running jobs have been waited for, put back or abandoned to their lease; it returns an error at once when the Queue already has a running Worker.
