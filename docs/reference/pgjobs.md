# pg/jobs

**The module that keeps an application's background jobs in Postgres: typed kinds, enqueued in the caller's transaction, claimed under a lease a heartbeat extends, retried with back-off, unique while waiting or running, periodic once per period across instances, and run at least once.**

**Guide:** [Background jobs](../guide/background-jobs.md) · **Design:** [Background work](../design/background-work.md)

`github.com/nevindra/bites/modules/pg/jobs` is a package of the `modules/pg` module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on `github.com/jackc/pgx/v5` at v5.10.0 and on [`modules/pg`](./pg.md), whose `pg.DB` is what the Queue runs its statements on and whose `*pg.Pool` is the Component that migrates its tables; its `Notify` is an interface ([`pg/jobs.Notifier`](#pgjobsnotifier)) that `modules/pg/notify`'s Broker satisfies, and the module imports neither. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/pg/jobs && go test ./...`, and the tests that need a database run when `BITES_PG_URL` names one and are skipped, with a message naming it, otherwise. The decision is [ADR 0095](../adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md).

```go
pool := pg.Open(url, pg.Options{})
queue := jobs.NewWith(pool, jobs.Options{Notify: broker}) // jobs.New(pool) for the defaults
welcome := queue.Kind("welcome-mail", sendWelcome)
app.Manage(pool, queue, broker, queue.Worker()) // the pool migrates the Queue's tables at start; a process that only enqueues leaves the Worker out

// in a handler, in the transaction that creates the user:
_, err = welcome.Enqueue(ctx, tx, Welcome{UserID: id})
```

**Every call is a method.** `Kind` is a generic method of the Queue, called as `queue.Kind(name, handle)`, never `jobs.Kind(jobs, ...)`: `pg/jobs.Kind` is the type it returns. `Enqueue`, `Cron` and the rest are methods of that `*Kind[T]`, called as `welcome.Cron(spec, args)`.

**Delivery is at least once.** A job runs again when its instance dies mid-run, when the statement that records its success fails, and when a stop could not wait for it, so a handler must be idempotent: key what it writes on `Job.ID` or `Job.ScheduledAt`. A write to this database keyed on `Job.ID` (a unique column, `ON CONFLICT DO NOTHING`) happens once; an effect outside it (a mail, a call to another service) cannot be made to happen once by the queue, since an instance that dies after the effect and before the job is marked done runs it again. Pass `job.ID.String()` as the other service's idempotency key when it takes one (most mail and payment APIs do), so the second call is a no-op there; without such a key, a claim row written before the effect (`INSERT ... ON CONFLICT DO NOTHING` on the id) narrows the window to a death between the claim and the effect and does not close it.

**The Postgres floor** is the oldest version the community supports, as for pgx (15 when this was written). The SQL uses nothing newer than Postgres 9.5; the module is tested on 18.7. Ids are `uuid.UUID` (the standard library's) of version 7 made in Go on the Queue's clock, to a 244 ns fraction of a millisecond and 62 random bits, so they sort by enqueue time and, within one process, in the order made; not `uuidv7()`, which needs 18. A route takes one as a path parameter and `uuid.Parse` reads one.

The tables are made and moved by the versions of `Migrations`, which the app applies at start when the Queue and the `*pg.Pool` are given to `Manage` ([`pg.Pool.Migrate`](./pg.md)), recording them in `bites_migrations`; a tool outside an app runs the set with [`pg/migrate.Run`](./pgmigrate.md#pgmigraterun). Version 1, for the default name:

```sql
CREATE TABLE IF NOT EXISTS "bites_jobs" (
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
CREATE INDEX IF NOT EXISTS "bites_jobs_claim_idx" ON "bites_jobs" (queue, priority DESC, run_at, id) WHERE state = 'available';
CREATE INDEX IF NOT EXISTS "bites_jobs_running_idx" ON "bites_jobs" (queue) WHERE state = 'running';
CREATE UNIQUE INDEX IF NOT EXISTS "bites_jobs_unique_idx" ON "bites_jobs" (kind, unique_key) WHERE unique_key IS NOT NULL AND state IN ('available', 'running');
CREATE INDEX IF NOT EXISTS "bites_jobs_finished_idx" ON "bites_jobs" (state, finished_at) WHERE finished_at IS NOT NULL;
CREATE TABLE IF NOT EXISTS "bites_jobs_periodic" (
	name   text PRIMARY KEY,
	period timestamptz NOT NULL
);
```

Version 2 adds the queues and their pauses, version 3 the limit key:

```sql
CREATE TABLE IF NOT EXISTS "bites_jobs_queues" (
	queue     text PRIMARY KEY,
	paused_at timestamptz,
	reason    text,
	CHECK ((paused_at IS NULL) = (reason IS NULL))
);
ALTER TABLE "bites_jobs" ADD COLUMN IF NOT EXISTS limit_key text;
CREATE INDEX IF NOT EXISTS "bites_jobs_limit_idx" ON "bites_jobs" (kind, limit_key) WHERE state = 'running' AND limit_key IS NOT NULL;
```

Version 4 adds the index that finds an expired lease:

```sql
CREATE INDEX IF NOT EXISTS "bites_jobs_lease_idx" ON "bites_jobs" (lease_until) WHERE state = 'running';
```

The indexes are partial on the live states, so the claim stays an index scan however many completed jobs the table keeps: on 1,000,000 completed and 1,000 available jobs a claim of ten read 16 buffers in 0.18 to 0.24 ms ([ADR 0095](../adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md)). An application may read the table with its own SQL (a page that shows the jobs of a File, by `args->>'file_id'`) and add its own indexes; it changes the rows only through the Queue.

### `pg/jobs.New`

```go
func New(db pg.DB) *Queue
func NewWith(db pg.DB, o Options) *Queue
```

New returns a Queue on `db` with the defaults of [`pg/jobs.Options`](#pgjobsoptions); NewWith takes the knobs. Neither connects anything: the tables are made and checked at start, when the Queue is given to `app.Manage` beside the pool. `db` is the application's pool (a `*pg.Pool`), or anything with the four methods of [`pg.DB`](./pg.md); it is never closed by the Queue. The Queue claims jobs, records attempts and runs its housekeeping on it from several goroutines and begins its own transactions, so give a pool and not a single transaction. Both panic, `pg/jobs.New: <reason>` and `registered at file.go:N` on the next line, for each row of this table:

| Mistake | Message begins |
|---|---|
| `db` is nil, or a nil pointer such as `(*pg.Pool)(nil)` | `db is nil: give the application's pool` |
| `Table` is not letters, digits and underscore, starts with a digit, or is over 40 bytes | `Table "<name>" is not a plain identifier` |
| a queue name is not a plain name | `queue "<name>" is not a plain name` |
| a queue runs fewer than one job at once | `queue "<name>" runs 0 jobs at once: give at least 1` |
| a duration is negative | `<Field> is <d>, which is not a time` |
| `PollEvery` under 10 ms | `PollEvery is <d>: give at least 10ms` |
| `Lease` under one second | `Lease is <d>: give at least one second` |
| an Observer is nil | `Observers[<i>] is nil` |

### `pg/jobs.Options`

```go
type Options struct {
	Table          string
	Queues         map[string]int
	Notify         Notifier
	Clock          bites.Clock
	PollEvery      time.Duration
	Lease          time.Duration
	KeepCompleted  time.Duration
	KeepFailed     time.Duration
	Observers      []Observer
	OnFailed       func(ctx context.Context, job Record, err error)
	StopWait       time.Duration
	Log            *slog.Logger
	ExternalSchema bool
}
```

`Table` is the jobs table, `bites_jobs` when empty, and the periodic jobs use the same name with `_periodic`. `Queues` names each queue and how many of its jobs one instance runs at once; empty is `{"default": 10}`; a kind's queue and an enqueue's must be one of them. `Notify` is a [`pg/jobs.Notifier`](#pgjobsnotifier), which a `*notify.Broker` the application runs satisfies: Enqueue sends a wake-up in the caller's transaction and the Worker hears it, so a job starts as soon as it commits; nil leaves the workers to poll. **It caps the commits a second**: Postgres holds one lock for the whole server from just before a commit that notifies until its flush, so transactions that enqueue with `Notify` get no group commit and share about one flush each, near 1,000 a second on a disk that flushes in a millisecond whatever the number of clients, where 32 clients without it made 15,000 ([the runs](../research/pgjobs/README.md#the-commits-a-second-with-a-wake-up-2026-12-23)); a slower disk or a synchronous replica lowers it, and one client sees no difference. An application that commits more enqueues than that leaves `Notify` nil. Give the Broker to `app.Manage` before the Worker, `app.Manage(pool, queue, broker, queue.Worker())`, so it stops after it: a job still running when the Broker has closed enqueues without a wake-up, which is logged at Warn, and a poll finds what it stored. A Broker that is not `Ready` **5 seconds** after the Worker's start (nobody runs it, or it cannot connect) is logged at Warn once. If the Notifier ends the subscription for good (`Fail`), the Worker logs it at Error and goes on polling. `Clock` is the clock the Queue's times are read on (run times, leases, back-offs, periods, retentions) and its timers run on; give the test's `bitetest.Clock`. Nil uses Postgres's time (`statement_timestamp()`, and `clock_timestamp()` for the lease a claim writes, which counts from after any wait for a lock) for every time stored or compared in a job's row and for `Kind.Every` and `Kind.Cron` periodic scheduling, so instances whose clocks differ agree on leases, run times and periods, and the machine's clock for timers and a job's id. With the Worker running on a test clock, an `Advance` past `Lease` while a job runs takes the job back, as a dead instance's would be, so such a test gives a longer `Lease` or runs its jobs with `Work`. `PollEvery` (one second) is how often the Worker claims without a notification, takes back expired leases and enqueues due periods. `Lease` (30 s) is how long a claim holds a job without a heartbeat; the Worker extends it every third. `KeepCompleted` (24 hours) and `KeepFailed` (7 days, for failed and cancelled jobs) are the retentions `Prune` applies. `Observers` see each attempt. `OnFailed`, when set, runs after a job transitions to terminal `StateFailed`, whether from an attempt exhausting `MaxAttempts`, `jobs.Fail`, `Job.Fail`, a timeout or panic on the final attempt, or `rescue` taking back a job whose lease ran out on its final attempt; it receives a fresh bounded context detached from the handler's timed-out or cancelled context (with the job's trace when present) so domain state or locks can be reconciled safely, and any panic is recovered and logged. During Worker housekeeping, `OnFailed` callbacks from rescued jobs are dispatched asynchronously off `houseLoop` on a dedicated queue, so a slow hook never stalls lease rescues, periodic scheduling, or pruning; when the Worker stops it waits for them within `StopWait` and logs at Warn the ids of the jobs whose hook it could not wait for, since a failed job's hook is not called again. `StopWait` (20 seconds, [`pg/jobs.DefaultStopWait`](#pgjobsdefaultstopwait)) is how long the Worker lets running jobs finish once the app stops it before it cancels them with `ErrStopping`; it and the second the Worker allows after cancelling must stay under the app's `ComponentTimeout` (30 seconds) or the app abandons the Worker with its jobs held to their lease; negative is refused. `Log` receives the Queue's lines; nil is the app's logger once the Worker started, else `slog.Default()`. `ExternalSchema`, when true, tells the Queue that its tables are created and migrated outside bites (for example by goose, Atlas or sqlc): `Queue.Migrations` returns the zero `migrate.Set{}` so `app.Manage` does not run bites migrations or create `bites_migrations`, and `Check` verifies via Postgres catalogs that the jobs, queues and periodic tables and all required columns exist instead of reading `bites_migrations`. Zero (`false`) lets `app.Manage` apply `Migrations` and checks `bites_migrations` at start.

### `pg/jobs.Notifier`

```go
type Notifier interface {
	PublishTx(ctx context.Context, tx interface {
		Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	}, name string, payload []byte) error
	Subscribe(name string, s realtime.Subscriber) (stop func())
}
```

Notifier is what `Options.Notify` needs of a broker: send a notification in the caller's transaction, which Postgres delivers when it commits, and hear the notifications of a name. A `*notify.Broker` satisfies it (pg/notify's tests hold the method set), and pg/jobs does not import it, so a breaking change to pg/notify does not need a pg/jobs tag. `modules/natsbroker` is not a Notifier: NATS cannot send in a Postgres transaction, so the compiler refuses it and the workers poll. The `tx` parameter is the interface written out, because a named interface in a method signature is a different type from the one another package declares; `pg/notify.Execer` is an alias for the same reason. The Worker answers `Gap` by looking for due jobs and `Fail` by logging at Error. An error of `PublishTx` that wraps [`realtime.ErrBrokerClosed`](./realtime.md#realtimeerrbrokerclosed) says the broker refused before it used `tx`, so the job is kept and found by polling. A Notifier that is a [`bites.Readier`](./app.md#readier) too is asked once, 5 seconds after the Worker's start, whether it is `Ready`.

### `pg/jobs.Queue`

```go
type Queue struct { /* unexported */ }
```

Queue is the job queue of one application on one table: its kinds, Enqueue, its Worker, `Work`, and what an operator page reads and changes. It is a Component with `Migrations`, `Check`, `Run` and `ComponentName`: give it to `app.Manage` beside the pool. Make one with `New` or `NewWith`; the zero value is not usable. Safe for concurrent use; any number of instances may share a table.

### `pg/jobs.Migrations`

```go
func Migrations(table ...string) migrate.Set
```

Migrations returns the schema of the Queue's tables as the [`migrate.Set`](./migrate.md#migrateset) named `pgjobs/<table>`, without instantiating a `Queue`, for startup paths and tools that run `pg/migrate.Run` before constructing Components. Omit `table` (or pass `""`) for `DefaultTable` (`"bites_jobs"`), or pass one plain identifier matching `Options.Table`. It panics, naming the line, when more than one table is given or the name is not a plain identifier of at most 40 bytes.

### `pg/jobs.Queue.Migrations`

```go
func (c *Queue) Migrations() migrate.Set
```

Migrations is the schema of the Queue's tables as the [`migrate.Set`](./migrate.md#migrateset) named `pgjobs/<table>`: version 1 the jobs table, its indexes and the periodic table (with `IF NOT EXISTS`, so a table made before versions existed is taken up), version 2 the table of queues (`Pause`), version 3 the limit key, version 4 the index of the leases of running jobs. Versions 2 to 4 run again on tables they already changed. The app applies it at start when the Queue is given to `Manage` beside the pool; `Enqueue` and `Work` add that advice to an error of Postgres naming a column or table the tables lack. When `Options.ExternalSchema` is true, it returns the zero `migrate.Set{}` so `app.Manage` does not run bites migrations or create `bites_migrations`; use [`pg/jobs.Migrations`](#pgjobsmigrations) to obtain the DDL for an external tool. A release adds a version and never changes a released one ([ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)).

### `pg/jobs.Queue.MigrationTarget`

```go
func (c *Queue) MigrationTarget() bites.Migrator
```

MigrationTarget returns the pool of the second database (`pg.Options.Database`) the Queue was made on, and nil on the default database's. It makes the Queue a [`bites.MigrationTarget`](./app.md#migrationtarget): `app.Manage(db, analytics.Secondary(), queue)` applies `Migrations` on the second database. A `DB` of your own, or a transaction, is taken as the default database.

### `pg/jobs.Queue.Check`

```go
func (c *Queue) Check(ctx context.Context) error
```

Check is the Queue's start-up check, which the app runs after it has run the migrations: it refuses tables behind `Migrations` with `pg/jobs: the tables of set "pgjobs/bites_jobs" are at version 1 and this code needs version 4: give the set to app.Manage beside the database pool (the pg.Pool or the sqlite.Pool), which applies versions 2 to 4 when the app starts (on Postgres, a tool runs pg/migrate.Run with it)`, logs tables ahead of this pg/jobs at Info (a rolling deploy), and logs each paused queue at Warn with its reason, so the start-up log says why jobs wait. When `Options.ExternalSchema` is true, it skips `bites_migrations` and verifies via Postgres catalogs (`to_regclass` and `pg_attribute`) that `<table>`, `<table>_queues` and `<table>_periodic` and every required column exist on the current `search_path`, returning an error naming the table and any missing columns if not. It checks no index, so a schema made by hand needs the indexes of versions 1 to 4 too.

### `pg/jobs.Queue.Run`

```go
func (c *Queue) Run(ctx context.Context) error
```

Run runs no job: that is the [`pg/jobs.Worker`](#pgjobsworker). The app calls it for a Queue given to `Manage`. When `Manage` was not given the Queue's Worker too, in any order, and the Queue has a kind, it logs one line at Info, `pg/jobs: enqueueing only: app.Manage was given the Queue and not its Worker, so this process runs none of its jobs and schedules, which wait for a process that does: give the Worker as app.Manage(queue.Worker()) to run them here`, with `table`, `kinds` and `schedules` (how many). It is not a warning, because a process that only enqueues is a correct one. It returns nil once `ctx` has ended.

### `pg/jobs.Queue.ComponentName`

```go
func (c *Queue) ComponentName() string
```

ComponentName is how the app's log and errors call the Queue: `pgjobs` for the default table, `pgjobs/<table>` for another.

### `pg/jobs.Queue.Worker`

```go
func (c *Queue) Worker() *Worker
```

Worker returns the [`pg/jobs.Worker`](#pgjobsworker) of the Queue, the Component that claims and runs its jobs. Managing the Queue alone runs nothing, and [`Queue.Run`](#pgjobsqueuerun) says so in the log. The Queue serves one running Worker at a time.

### `pg/jobs.Worker`

```go
type Worker struct { /* unexported */ }
func (w *Worker) ComponentName() string
func (w *Worker) Check(ctx context.Context) error
func (w *Worker) Run(ctx context.Context) error
```

Worker is the Component that runs the jobs of a Queue and the schedules of its kinds ([`Kind.Every`](#pgjobskindevery) and [`Kind.Cron`](#pgjobskindcron)) on this instance: give it to `app.Manage` after the Queue. An instance that only enqueues does not give it, so it runs no job and no schedule. `ComponentName` is `pgjobs worker` (`pgjobs/<table> worker` for another table). `Check` refuses tables behind the Queue's `Migrations`, adding `give the Queue to app.Manage, before the Worker`. `Run` starts the claiming, the heartbeat, the housekeeping and the schedules and closes registration; from then on it claims due jobs at a notification and every `PollEvery`, extends the leases of its running jobs (passing over, with a Warn once less than half the lease is left, a job whose row another transaction holds), takes back expired ones, enqueues due periods, and prunes once a minute. Its start-up line is `pg/jobs: working`, with the table, the queues, the kinds, `notify`, `poll` and `lease`. A second `Run` while one goes on returns `the Worker is already running: give Manage one Worker per Queue`. When the app ends `Run`'s context, after its drain, `Run` stops claiming, waits for the running jobs up to `Options.StopWait`, cancels the rest with `ErrStopping`, waits up to one second more, and makes each job whose handler returned available again with its attempt given back, so another instance takes it at once; a handler that ignores its `ctx` keeps its job until the lease runs out, and its id is logged at Warn. The `OnFailed` calls of the jobs it took back are waited for in the same `StopWait`, and the ones it could not wait for are logged by id. Unlike a `bites.Service`'s `BeforeShutdown`, a `Runner` is not told when the drain starts, so the claiming goes on until it is over.

### `pg/jobs.Queue.Work`

```go
func (c *Queue) Work(ctx context.Context) (int, error)
```

Work runs every due job on the caller's goroutine, one at a time, until none is due, and returns how many attempts it ran. It first takes back expired leases and enqueues due `Kind.Every` and `Kind.Cron` periods. The jobs a run enqueues run too when due, and a job is attempted at most once by one call: one that is due again at once (a `Snooze(0)`, an `OnFailed` that calls `Retry`) waits for the next. It is for a test that expects a job to fail, for a tool that drains a queue, and under [`pg/jobs/jobstest.RunDue`](#pgjobsjobstestrundue), which a test that expects success calls instead (with `bitetest.Clock`, `Advance` reaches a delay or a back-off); its attempts have their timeout and no heartbeat. Cancelling `ctx` puts the running job back without counting the attempt.

### `pg/jobs.Queue.Rescue`

```go
func (c *Queue) Rescue(ctx context.Context) (int, error)
```

Rescue takes back every job whose lease has run out on the Queue's clock, without claiming or running due jobs: each becomes available again with exponential back-off plus up to 20% random jitter, or failed when that was its final attempt (calling `Options.OnFailed` when set), and returns how many jobs were rescued. The Worker and `Work` call it automatically; tests call it directly (or via [`pg/jobs/jobstest.Rescue`](#pgjobsjobstestrescue)) to control lost-lease interleavings.

### `pg/jobs.Queue.Prune`

```go
func (c *Queue) Prune(ctx context.Context) (int, error)
```

Prune deletes the completed jobs that finished more than `KeepCompleted` ago and the failed and cancelled ones past `KeepFailed`, on the database's time (the Clock's when one is given), 1,000 rows a statement, and returns how many. The Service runs it once a minute; several instances may prune at once.

### `pg/jobs.Queue.Counts`

```go
func (c *Queue) Counts(ctx context.Context) ([]Count, error)
```

Counts returns how many jobs each queue has in each state, sorted by queue and state, pairs with none left out, and of the available jobs how many are due now on the database's time (`Count.Due`) and the run time of the one that has waited longest (`Count.OldestDue`), in one statement. It reads the whole table: 41 to 45 ms for a million rows in [the measurement](../research/pgjobs/README.md).

### `pg/jobs.Queue.List`

```go
func (c *Queue) List(ctx context.Context, o ListOptions) ([]Record, error)
```

List returns jobs newest first, as `ListOptions` selects them. A limit outside 0 to 1000 is an error.

### `pg/jobs.Queue.Get`

```go
func (c *Queue) Get(ctx context.Context, id uuid.UUID) (Record, error)
```

Get returns one job, or `ErrNotFound`.

### `pg/jobs.Queue.Retry`

```go
func (c *Queue) Retry(ctx context.Context, q Querier, id uuid.UUID) error
```

Retry makes a job due now with a fresh set of attempts through `q` (the pool, or the caller's transaction so the retry commits or rolls back with domain writes, as `Enqueue`, `Pause` and `Resume` do): a failed or cancelled job runs again, a completed one runs once more, an available one stops waiting. Its last error stays until an attempt replaces it. With `Options.Notify` the wake-up runs through `q` (`PublishTx`), so Postgres delivers it when `q`'s transaction commits and never for a rollback; one a closed Broker refused is logged, and a poll finds the job. It returns `ErrNotFound`, `ErrRunning`, an error for a nil `q`, or `pg/jobs: retry <id>: another available or running job of its kind holds its unique key; ...`. After any of these a transaction can go on, since the retry runs in a savepoint of it.

### `pg/jobs.Queue.Cancel`

```go
func (c *Queue) Cancel(ctx context.Context, q Querier, id uuid.UUID) error
```

Cancel makes a job cancelled through `q` (the pool, or the caller's transaction so the cancellation commits or rolls back with domain writes) so it never runs again: an available one at once; a running one is told through its `ctx`, cause `ErrLost`, at once when `Cancel` runs on the pool for a job on this instance, and at its next `Fence`, `Complete`, `Fail` or heartbeat otherwise (through a transaction `Cancel` does not cancel the worker in memory before commit, so a rollback leaves a running job untouched). A handler's transaction that holds `Job.Fence`, `Job.Complete` or `Job.Fail` is waited for, so a fenced write never commits after Cancel has returned; when that transaction completed or failed the job, Cancel returns `ErrFinished`. It returns `ErrNotFound`, an error for a nil `q`, and `ErrFinished` for a job that has completed, failed or been cancelled.

### `pg/jobs.Queue.Pause`

```go
func (c *Queue) Pause(ctx context.Context, q Querier, queue, reason string) (wasPaused bool, err error)
```

Pause stops every instance from claiming the jobs of `queue` until `Resume`, and records `reason` and the time, through `q`: the pool, or the caller's transaction, so the pause commits or rolls back with the caller's own write. It returns `wasPaused` true for a queue already paused, and then replaces the reason and keeps the time (`Paused.Since`): the last Pause says why the queue waits, so an operator's Pause replaces an automatic one. A caller that must not replace a reason reads it first with [`PauseOf`](#pgjobsqueuepauseof) in the same transaction. Pause is `PauseOf`'s lock and an upsert in one transaction begun on `q` (a savepoint in the caller's). Once the pause has committed no claim of the queue takes a job: through the pool that is when Pause returns, the claims already under way having committed; through a transaction the queue's claims wait from Pause until it ends, so keep it short. Jobs already running go on; Enqueue still stores jobs, which wait. It returns an error for a queue not in `Options.Queues`, an empty reason and a nil `q`.

Through the Queue's own DB, a `*pg.Pool` or a `*pgx.Conn`, whose statements commit as they run, a pause it makes is logged at Warn with the reason, and a reason it replaces at Warn with the old one and `since`. Through any other `Querier` (a `pg.WithTx`, a wrapper), taken as the caller's transaction, it logs nothing, since the commit is not known when Pause returns: the caller logs or audits the pause after its commit.

### `pg/jobs.Queue.PauseOf`

```go
func (c *Queue) PauseOf(ctx context.Context, q Querier, queue string) (p Paused, paused bool, err error)
```

PauseOf reports whether `queue` is paused, and the reason and time when it is, through `q`, and locks the queue's row (`SELECT ... FOR UPDATE`) until `q`'s transaction ends. Read it in the caller's transaction before a Pause or a Resume that depends on it, as a probe that resumes only its own automatic pause does:

```go
tx, err := pool.Begin(ctx)
defer tx.Rollback(ctx)
p, paused, err := queue.PauseOf(ctx, tx, "mail")
if paused && p.Reason == probeReason {
	err = queue.Resume(ctx, tx, "mail")
}
err = tx.Commit(ctx)
```

The lock waits for a Pause, a Resume or a PauseOf that holds the row, and holds off every other one, and the queue's claims, until the commit or rollback. A queue with no row yet (no instance has claimed it, none paused it) gets one, not paused, which holds off another Pause the same way, so a read of "not paused" holds too. Keep the transaction short. Through the pool the lock ends with the statement, so the answer is only a read; use `Pauses` for an operator page. Not paused is the zero `Paused` and `paused` false. Under REPEATABLE READ a row changed since the snapshot is a serialization error to retry on. It returns an error for a queue not in `Options.Queues` and a nil `q`. The rule is held by [`specs/pgjobs-pause-of`](../../specs/pgjobs-pause-of/README.md).

### `pg/jobs.Queue.Resume`

```go
func (c *Queue) Resume(ctx context.Context, q Querier, queue string) error
```

Resume lets the instances claim the queue's jobs again, through `q`: the pool, or the caller's transaction. They claim at their next poll, or at once with `Options.Notify`, whose wake-up goes through `q` and is delivered when its transaction commits. No claim sees the queue resumed before that commit. Resuming a queue that is not paused changes nothing; a Resume that depends on why the queue is paused reads it first with `PauseOf` in the same transaction. It returns an error for a queue not in `Options.Queues`, a nil `q`, and in a transaction a wake-up that failed: roll it back then. A wake-up a closed Broker refused is logged, and the workers claim at their next poll. It logs at Info through the Queue's own DB, a `*pg.Pool` or a `*pgx.Conn`, and logs nothing through the caller's transaction, as Pause.

### `pg/jobs.Queue.Pauses`

```go
func (c *Queue) Pauses(ctx context.Context, q Querier) ([]Paused, error)
```

Pauses lists the paused queues by name, through `q`: the pool, for an operator page beside `Counts`, or the caller's transaction, which sees its own Pause and Resume before they commit. It takes no lock; a decision on one queue's pause reads it with `PauseOf`. It returns an error for a nil `q`.

### `pg/jobs.Paused`

```go
type Paused struct {
	Queue  string
	Reason string
	Since  time.Time
}
```

Paused is a paused queue, from `Pauses` and `PauseOf`: its name, the reason the last Pause was given, and when it was first paused, on the database's time. A Pause of a queue paused already replaces `Reason` and keeps `Since`.

### `pg/jobs.Queue.Kind`

```go
func (c *Queue) Kind[T any](name string, handle func(ctx context.Context, job Job[T]) error, opts ...KindOptions) *Kind[T]
```

Kind adds a kind whose jobs carry arguments of type `T` (inferred from `handle`), run by `handle`, and returns the `Kind` to enqueue them with: the only way to. `handle` returns nil when done; any other error is a failed attempt, tried again after the kind's back-off until its attempts are spent, and then the job is kept as failed with that error. `Fail(err)` fails it at once; `Snooze(d)` runs it again after `d` without counting an attempt; a panic is a failed attempt, logged with its stack, and so is a handler that ends its goroutine with `runtime.Goexit` (a `t.FailNow` in a test), logged at Error. An error that panics when it is read, such as a nil `*APIError` returned as an `error`, is a failed attempt too: its text is `*app.APIError (its Error method panicked)`, and the panic is logged at Error. Arguments are JSON (`encoding/json/v2`); a job whose arguments do not decode into `T` fails at once. Register every kind in every process that enqueues or runs it: a web process registers the kinds it enqueues and does not add the Worker. It panics, `pg/jobs.Queue.Kind("<name>"): <reason>` and the line, for a name that is not a plain name (letters, digits, `.`, `_`, `:`, `-`, at most 100 bytes), a kind of that name already registered, a nil `handle`, a `T` that [`job.CheckArgs`](./app.md#jobcheckargs) refuses, since the handler would get other arguments than the ones enqueued, a queue not in `Options.Queues` (or `DefaultQueue` when `KindOptions.Queue` is zero and it is not declared), a `NamedQueue` made by another `Queue`, a `MaxAttempts` that is negative or over `math.MaxInt32`, a negative `Timeout`, two options values, and a `Kind` after the Worker started.

### `pg/jobs.Queue.Named`

```go
func (c *Queue) Named(name string) NamedQueue
```

Named returns the queue called `name`, one of the keys of `Options.Queues`, to give to `KindOptions.Queue` and `EnqueueOptions.Queue`. Call it where the kinds are registered and keep the value. It panics, `pg/jobs.Queue.Named("<name>"): the queue is not one of Options.Queues (<declared>): add it there, as Queues: map[string]int{"<name>": <workers>}, or name one of them` and the line, for a name that is not declared: a misspelt queue is refused at start, not by the `Enqueue` of a request.

### `pg/jobs.NamedQueue`

```go
type NamedQueue struct { /* unexported */ }
```

NamedQueue is one of the queues the `Queue` was declared with. `KindOptions.Queue` and `EnqueueOptions.Queue` take it and not a string, so a name that is not declared cannot reach an `Enqueue`. The zero value means "none given": the kind's own queue for an enqueue, `DefaultQueue` for a kind. A `NamedQueue` of another `Queue` is refused by `Kind` and returned as an error by `Enqueue`.

### `pg/jobs.NamedQueue.String`

```go
func (n NamedQueue) String() string
```

String is the queue's name, such as `mail`; empty for the zero value.

### `pg/jobs.KindOptions`

```go
type KindOptions struct {
	Queue       NamedQueue
	MaxAttempts int
	Timeout     time.Duration
	Backoff     func(attempt int) time.Duration
	MaxRunningPerKey int
}
```

`MaxRunningPerKey` is how many jobs of the kind with one `EnqueueOptions.LimitKey` run at once across every instance (zero: no limit, and an Enqueue with a key is refused); a job enqueued with no `LimitKey`, one a schedule enqueued included, is not limited; a job whose key has no free place stays available and is claimed when one ends on this instance, and within `PollEvery` when it ends on another. A claim ranks only the first due jobs, so when one key fills them the Worker claims again at once for the other keys. The claims of a queue with such a kind take an advisory lock, one instance at a time, so a busy queue keeps limited kinds in a queue of its own. After a kind moves to another queue, the jobs stored in the old one keep the limit there, and the old queue's claims take the lock only while it holds some and no other due job; while one key has jobs in both queues, two instances that claim one from each at the same moment may both start theirs. Every instance gives the same number. The limit counts running rows, not handlers: a handler still at work after its job was cancelled, completed with `Job.Complete` or taken back after its lease frees its place early, so one more than the limit may run for that while.

`Queue` is where the kind's jobs go unless an enqueue says (`DefaultQueue` when empty). `MaxAttempts` is the attempts a job has unless its enqueue says (20 when zero; 1 is never retried; at most `math.MaxInt32`, what its column holds). `Timeout` bounds one attempt (one minute when zero): its `ctx` is cancelled then with `context.DeadlineExceeded` as the cause, and an error after it is a failed attempt whose error begins `the attempt ran past its timeout of <d>`. Go cannot stop a handler that ignores its `ctx`: it keeps its worker and its job until it returns, and one still running **5 seconds** past its `Timeout` is logged at Error with its id, its kind and how long it has run, then once a minute. `Backoff` is the wait after failed attempt n (`DefaultBackoff` when nil; a negative result is zero). `Kind` calls it for each attempt that a wait follows (1 to `MaxAttempts`-1, at most 1000) and refuses one that panics, `KindOptions.Backoff panicked for attempt 3 of 20: ...` with the line. An enqueue may give its job more attempts than the kind has: a panic in `Backoff` then is recovered and logged at Error, `pg/jobs: panic in KindOptions.Backoff`, and the job waits the time of `DefaultBackoff`.

### `pg/jobs.Kind`

```go
type Kind[T any] struct { /* unexported */ }
```

Kind is a registered kind with arguments of type `T`. Make one with `Queue.Kind`.

### `pg/jobs.Kind.Name`

```go
func (k *Kind[T]) Name() string
```

Name is the name the kind was registered with, for `ListOptions.Kind`.

### `pg/jobs.Kind.Enqueue`

```go
func (k *Kind[T]) Enqueue(ctx context.Context, q Querier, args T, opts ...EnqueueOptions) (Enqueued, error)
```

Enqueue stores a job of the kind through `q`: the caller's `pgx.Tx`, so it is stored if and only if the transaction commits, or the pool. With `Options.Notify` a job due now also sends its wake-up through `q`. With a `UniqueKey` that an available or running job of the kind holds, nothing is stored and the result names that job with `Duplicate` set. The trace of `ctx` (`observe.TraceFrom`) is stored with the job. It returns an error beginning `pg/jobs: enqueue <kind>: `, and stores nothing, for a nil `q`, arguments that do not encode, are over `MaxArgs` or hold a NUL character in a string (`\u0000`, which Postgres stores in no JSON; checked before the statement, so the transaction can go on), `RunAt` and `Delay` both set, a negative `Delay`, a `MaxAttempts` that is negative or over `math.MaxInt32`, a priority outside -100 to 100, a queue not in `Options.Queues`, a unique key over `MaxUniqueKey` or not UTF-8 with no NUL, two options values, and the database's error (which, in a transaction, has aborted it); an error naming a column or table the tables lack (42703, 42P01) adds that the tables may be behind the code and to give the Queue to `app.Manage` beside the pool, as `Work`'s does. A wake-up that fails through a pool or a `*pgx.Conn` is logged and the job is found by polling, as is one a closed Broker refused; any other in a transaction is returned, and the transaction is to be rolled back.

### `pg/jobs.Kind.Every`

```go
func (k *Kind[T]) Every(interval time.Duration, args T, opts ...ScheduleOptions)
```

Every enqueues a job of the kind with `args` once in every period of `interval`, across every instance, with no leader: periods count from the zero time in UTC (24 hours is a UTC day) using `Options.Clock` when set or Postgres's `statement_timestamp()` when `Options.Clock` is nil (so instances with clock skew do not skip periods), and the instance that first sees a period records it in the periodic table in the transaction that enqueues the job. The schedule is named by its kind: the job's `UniqueKey` is `<kind>@<Unix seconds>` unless `ScheduleOptions.Name` gives another name, which a second schedule of the same kind needs. A period that does not start on a whole second (an interval with a part of one) adds the fraction, `<kind>@1767225600.25`, so every period has its own key. A period whose key an unfinished job already holds enqueues nothing and is logged at Warn. The job's `ScheduledAt` is the period's start. A period is seen at the Worker's poll and by `Work`; when `interval` is shorter than `Options.PollEvery`, registration succeeds and the Worker logs a `Warn` at start explaining that the schedule runs at most once per `PollEvery` unless woken. A period every instance missed while stopped is enqueued once when the first starts, and the ones before it are not; a new schedule's current period runs at once. It panics, `pg/jobs: Kind("<kind>").Every("<name>"): <reason>` and the line, for a non-positive `interval`, a name that is not plain or is another schedule's (`a schedule is named by its kind, so a second schedule of the kind needs its own name: pass ScheduleOptions{Name: "..."}`), arguments that do not encode or hold a NUL character, two options values, and a call after the Worker started.

### `pg/jobs.Kind.Cron`

```go
func (k *Kind[T]) Cron(spec string, args T, opts ...ScheduleOptions)
```

Cron enqueues a job of the kind with `args` at each time of `spec`, across every instance, with no leader. `spec` starts with its time zone, `"CRON_TZ=Asia/Jakarta 0 2 * * *"` (`TZ=` is read too), required and never `Local`, as [`job.Cron`](./app.md#jobcron) reads it: a binary on an image with no zoneinfo imports `time/tzdata`. Schedules follow `Options.Clock` when set or Postgres's `statement_timestamp()` when `Options.Clock` is nil, and persist the last recorded occurrence in `bites_jobs_periodic` (or `<table>_periodic`) in the transaction that enqueues the job: an occurrence missed while all instances were stopped is caught up once (enqueuing the latest missed occurrence, however late, and skipping older ones) when an instance starts or polls. For a run that is worth nothing late, compare the time with `job.ScheduledAt` in the handler and return nil. A schedule never recorded has missed nothing: its first occurrence is the next one. Both the Queue's Worker (which also arms timers on `Options.Clock` and wakes its local claim loop on commit) and [`Queue.Work`](#pgjobsqueuework) evaluate due cron schedules, so `Work` and `jobstest.RunDue` exercise `Kind.Cron` without a running Worker. A process that registers the kind and does not run the Worker or `Work` runs no schedule. The schedule is named by its kind (`ScheduleOptions.Name` for a second one); the job's `ScheduledAt` is the occurrence and its `UniqueKey` is `<schedule>@<Unix seconds>`. It panics with `job.Cron`'s message for a spec, zone or missing zone it refuses, and as `Every` does for the rest, naming the line of the `Kind.Cron` call.

### `pg/jobs.ScheduleOptions`

```go
type ScheduleOptions struct {
	Name string
}
```

`Name` names the schedule in the periodic table, in the unique key of its jobs and in the logs. Empty means the kind's name, which a kind with one schedule uses. A second schedule of the kind is refused without a `Name`. Changing a `Name` makes a new schedule whose current period runs at once.

### `pg/jobs.Job`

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
	LimitKey string
	ScheduledAt time.Time
	CreatedAt   time.Time
}
```

`LimitKey` is the key it was enqueued with, empty when none.

Job is what a handler gets. `Attempt` is 1 on the first run; a snooze and a release at shutdown do not count, a lease that ran out does, and the job then waits `2^(attempt-1) - 1` seconds, at most an hour, plus up to 20% random jitter before it is claimed again (the first rescue is due at once), so a job that kills its process does not run its attempts one after another and rescued batches do not synchronize. When `Attempt` equals `MaxAttempts` and the handler returns an error, the job fails for good. `ScheduledAt` is when the job was first due (enqueued, its `RunAt` or `Delay`, or its period's start) and does not change on a retry or a snooze: the value to key an idempotent write on. The attempt's `ctx` carries the trace the job was enqueued under, with a span of its own (`observe.TraceFrom(ctx)`).

### `pg/jobs.Job.Fence`

```go
func (j Job[T]) Fence(ctx context.Context, tx pg.Tx) error
```

Fence makes `tx`'s writes count only while this attempt still holds the job: it checks in `tx` that the job runs under this attempt's claim and keeps a `FOR KEY SHARE` lock on its row until `tx` ends, which the rescue passes over and the heartbeat does not wait for. So a run whose lease ran out and whose job was taken back cannot commit a write after the second run started. It returns an error wrapping `ErrLost` when the job is no longer this attempt's: roll `tx` back and return. It refuses a `Job` a test made and a nil `tx`. Begin `tx`, call Fence, write, commit. `tx` is a [`pg.Tx`](./pg.md#pgtx), so a pool given by mistake does not compile: give the `tx` of [`pg.WithTx`](./pg.md#pgwithtx), or one you began with `Pool.Begin`.

### `pg/jobs.Job.Complete`

```go
func (j Job[T]) Complete(ctx context.Context, tx pg.Tx) error
```

Complete marks the job completed in `tx`, the handler's own transaction, so its effect and its completion commit together: a crash after the commit does not run it again. It is a `Fence` too, and returns an error wrapping `ErrLost` when the job is no longer this attempt's. Call it last, just before `tx.Commit`: its `UPDATE` holds the row, and the heartbeat passes over a row another transaction holds, so while `tx` stays open after Complete this job's lease is not extended, and its `ctx` is cancelled with `ErrLost` if the lease runs out first. The instance's other jobs keep their leases. The completed job's `LeaseUntil` is zero. After a commit the handler returns nil; an error it returns then is logged at Warn and not recorded, and a [`Snooze`](#pgjobssnooze) returned then does not run the job again. `tx` is a [`pg.Tx`](./pg.md#pgtx), so a pool given by mistake does not compile: give the `tx` of [`pg.WithTx`](./pg.md#pgwithtx), or one you began with `Pool.Begin`. Inside `WithTx`, call it last and return its error.

### `pg/jobs.Job.Fail`

```go
func (j Job[T]) Fail(ctx context.Context, tx pg.Tx, cause error) error
```

Fail marks the job failed for good in `tx`, the handler's own transaction, with `cause` as its last error, so a domain row's failure state and the job's terminal failure commit together. A concurrent `Retry` never sees a window where the domain row is failed while the job is still running, and a rollback leaves the job running as if `Fail` had not been called. It is a `Fence` too, returning an error wrapping `ErrLost` when the job is no longer this attempt's. Call it last, just before `tx.Commit`, for the same reason as `Complete`. After a commit the handler returns nil (as `pg.WithTx` does) or `jobs.Fail(cause)`; the job stays failed either way, and a `Snooze` returned then does not run it again. It refuses a `Job` not given by `pg/jobs`, a nil `tx`, and a nil `cause`. `tx` is a [`pg.Tx`](./pg.md#pgtx), so a pool given by mistake does not compile.

### `pg/jobs.EnqueueOptions`

```go
type EnqueueOptions struct {
	RunAt       time.Time
	Delay       time.Duration
	Queue       NamedQueue
	Priority    int
	MaxAttempts int
	LimitKey string
	UniqueKey   string
}
```

`LimitKey` limits how many jobs of the kind with this key run at once to the kind's `MaxRunningPerKey`, across every instance; it stores every job, where `UniqueKey` stores one. At most 512 bytes of UTF-8 with no NUL; refused for a kind with no limit and with a `Queue` other than the kind's.

The zero value is due now, on the kind's queue, priority 0, the kind's attempts and no unique key. `RunAt` is when it becomes due; `Delay` is that long from now on the database's time (the Clock's when one is given); give one. `Queue` overrides the kind's. `Priority` orders the due jobs of a queue, higher first, then by run time and id; -100 to 100. `MaxAttempts` overrides the kind's. `UniqueKey` makes the enqueue store nothing while a job of the same kind with that key is available (due, or waiting for its time or a back-off) or running; completed, failed and cancelled jobs do not hold it. At most 512 bytes.

### `pg/jobs.Enqueued`

```go
type Enqueued struct {
	ID        uuid.UUID
	Duplicate bool
}
```

Enqueued is what Enqueue did: `ID` is the job stored, or with `Duplicate` the job that holds the key.

### `pg/jobs.Querier`

```go
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}
```

Querier is what Enqueue writes through. A `pgx.Tx`, a `*pg.Pool`, a `pg.DB` and a `*pgx.Conn` satisfy it.

### `pg/jobs.Snooze`

```go
func Snooze(d time.Duration) error
```

Snooze is what a handler returns to run its job again after `d` without counting the attempt. A negative `d` is a failed attempt whose error says `jobs.Snooze(-1s): a snooze is a time to wait; give zero or more`.

A run that completed its job with [`Job.Complete`](#pgjobsjobcomplete) and committed does not return `Snooze`. The job stays completed and does not run again. The attempt is logged at Warn, and its [`Outcome.Err`](#pgjobsoutcome) says `pg/jobs: the handler completed the job with Job.Complete and then returned jobs.Snooze(1m0s): a completed job does not run again; return nil after Job.Complete, or call it only in the run that finishes the job`. `Snoozed` and `Lost` are false. A run whose transaction rolled back snoozes as any other.

### `pg/jobs.Fail`

```go
func Fail(err error) error
```

Fail is what a handler returns when its job can never succeed: the job fails at once with `err` as its last error. It may be wrapped (`fmt.Errorf("...: %w", jobs.Fail(err))`); `Fail(nil)` fails it with an error saying no error was given.

### `pg/jobs.DefaultBackoff`

```go
func DefaultBackoff(attempt int) time.Duration
```

DefaultBackoff is the wait after failed attempt n when a kind gives none: one second after the first, doubling up to one hour (from attempt 13), plus up to a fifth more at random.

### `pg/jobs.State`

```go
type State string
```

State is where a job stands: `StateAvailable`, `StateRunning`, `StateCompleted`, `StateFailed`, `StateCancelled`.

### `pg/jobs.StateAvailable`

```go
const StateAvailable State = "available"
```

A job waiting to run: due, or waiting for its time, a back-off or a snooze.

### `pg/jobs.StateRunning`

```go
const StateRunning State = "running"
```

A job a worker holds under a lease.

### `pg/jobs.StateCompleted`

```go
const StateCompleted State = "completed"
```

A job whose handler returned nil, kept for `KeepCompleted`.

### `pg/jobs.StateFailed`

```go
const StateFailed State = "failed"
```

A job that spent its attempts or was failed with `Fail`, kept with its last error for `KeepFailed`.

### `pg/jobs.StateCancelled`

```go
const StateCancelled State = "cancelled"
```

A job cancelled with `Cancel`, kept for `KeepFailed`.

### `pg/jobs.Record`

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
	LimitKey string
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

Record is a job of any kind as stored, its arguments as raw JSON: what `List` and `Get` return and what an Observer sees. `Attempt` counts the attempts so far, the running one included. `AttemptedAt`, `FinishedAt` and `LeaseUntil` are zero when they do not apply. `Trace` is the trace context of the request that enqueued it as `observe.ParseTraceparent` reads it (the enqueuing request's span as `Parent`); the zero Trace when none, and the tracestate is not kept.

### `pg/jobs.Observer`

```go
type Observer interface {
	Start(ctx context.Context, job Record) context.Context
	End(ctx context.Context, job Record, out Outcome)
}
```

Observer sees each attempt, as a `bites.Observer` sees a request: `Start` before the handler, returning the `ctx` the handler runs with, and `End` with that `ctx` after the attempt was recorded. The first of `Options.Observers` is the outermost. A panic in either is recovered and logged. A tracing Observer starts its span in `Start` from `observe.TraceFrom(ctx)`, whose `Parent` is the enqueuing request's span, as the otel module does for a request; [`otelpg.Jobs`](./otelpg.md#otelpgjobs) is that Observer for OpenTelemetry.

### `pg/jobs.Outcome`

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

Outcome is what an attempt came to. `State` is the state it left the job in (empty when `Lost` and unreadable, `StateRunning` when the record could not be written). `Snoozed` is a snooze that was recorded and `Released` a job put back at shutdown; `Lost` is a job that was no longer this worker's, so nothing was recorded. `Next` is when an available job is due again. When nothing was recorded (`Lost`, a failed write, or a job the handler had completed itself), `Snoozed` and `Released` are false and `Next` is the zero time. `Err` is the handler's error, except for a `Snooze` that did not happen: after a committed `Job.Complete` it says so (see [`Snooze`](#pgjobssnooze)), and when its write failed it says `pg/jobs: jobs.Snooze(1m0s) could not be recorded, so the job runs again once its lease has run out: <the write's error>` and wraps that error. `Took` is the handler's real time.

### `pg/jobs.Count`

```go
type Count struct {
	Queue     string
	State     State
	Jobs      int
	Due       int
	OldestDue time.Time
}
```

Count is the jobs of one queue in one state. `Due` is how many of them are due now on the database's time, for `StateAvailable`: the jobs a claim may take, where `Jobs - Due` wait for their `RunAt`, a back-off or a snooze. `OldestDue` is the `RunAt` of the due job that has waited longest, so now minus it is how far the queue is behind; it is the zero time when none is due. Both are zero for every other state.

### `pg/jobs.ListOptions`

```go
type ListOptions struct {
	State  State
	Queue  string
	Kind   string
	Before uuid.UUID
	Limit  int
}
```

`State`, `Queue` and `Kind` keep only matching jobs when not empty. `Before` keeps the jobs enqueued before that id: give the last id of a page for the next. `Limit` is 100 when zero, at most 1000.

### `pg/jobs.ErrNotFound`

```go
var ErrNotFound = errors.New("pgjobs: no job has this id")
```

Returned by `Get`, `Retry` and `Cancel` for an id with no job: never stored, or pruned.

### `pg/jobs.ErrRunning`

```go
var ErrRunning = errors.New("pgjobs: the job is running; wait for it to end, or Cancel it first")
```

Returned by `Retry` for a running job.

### `pg/jobs.ErrFinished`

```go
var ErrFinished = errors.New("pgjobs: the job has already finished (completed, failed or cancelled)")
```

Returned by `Cancel` for a job that has finished.

### `pg/jobs.ErrStopping`

```go
var ErrStopping = errors.New("pgjobs: the Worker is stopping and could not wait for this job any longer")
```

The cause of a running job's `ctx` (`context.Cause`) when the Worker stops and cannot wait for it. A handler that returns after it is put back without counting the attempt.

### `pg/jobs.ErrLost`

```go
var ErrLost = errors.New("pgjobs: the job is no longer this worker's: it was cancelled, or its lease ran out")
```

The cause of a running job's `ctx` when it was cancelled, or when its lease could not be extended before it ran out and another worker may take it. What the handler returns afterwards is not recorded.

### `pg/jobs.DefaultTable`

```go
const DefaultTable = "bites_jobs"
```

The table when `Options.Table` is empty.

### `pg/jobs.DefaultQueue`

```go
const DefaultQueue = "default"
```

A kind's queue when `KindOptions.Queue` is empty, and the one queue when `Options.Queues` is.

### `pg/jobs.DefaultWorkers`

```go
const DefaultWorkers = 10
```

The jobs of `DefaultQueue` an instance runs at once when `Options.Queues` is empty.

### `pg/jobs.DefaultMaxAttempts`

```go
const DefaultMaxAttempts = 20
```

The attempts of a job when neither its kind nor its enqueue says.

### `pg/jobs.DefaultTimeout`

```go
const DefaultTimeout = time.Minute
```

An attempt's timeout when `KindOptions.Timeout` is zero.

### `pg/jobs.DefaultLease`

```go
const DefaultLease = 30 * time.Second
```

The lease when `Options.Lease` is zero.

### `pg/jobs.DefaultPollEvery`

```go
const DefaultPollEvery = time.Second
```

The poll when `Options.PollEvery` is zero.

### `pg/jobs.DefaultKeepCompleted`

```go
const DefaultKeepCompleted = 24 * time.Hour
```

How long a completed job is kept when `Options.KeepCompleted` is zero.

### `pg/jobs.DefaultStopWait`

```go
const DefaultStopWait = 20 * time.Second
```

How long the Worker waits for running jobs when it stops, when `Options.StopWait` is zero.

### `pg/jobs.DefaultKeepFailed`

```go
const DefaultKeepFailed = 7 * 24 * time.Hour
```

How long a failed or cancelled job is kept when `Options.KeepFailed` is zero.

### `pg/jobs.MaxArgs`

```go
const MaxArgs = 1 << 20
```

The largest a job's arguments may be as JSON, in bytes. A job carries the ids of what it works on, not the data.

### `pg/jobs.MaxUniqueKey`

```go
const MaxUniqueKey = 512
```

The longest a unique key may be, in bytes.

### `pg/jobs/jobstest.Entry`

```go
type Entry[A any] struct {
	Record jobs.Record
	Args   A
}
```

Entry is one job of a kind as the table holds it: `Record` is the job as `List` returns it (state, attempt, run time, last error, the arguments as the stored JSON) and `Args` is those arguments decoded to the kind's argument type. It is in the package `github.com/nevindra/bites/modules/pg/jobs/jobstest`, which is part of the module `pg/jobs` and imports `testing`, so an application imports it from its test files only.

### `pg/jobs/jobstest.Enqueued`

```go
func Enqueued[A any](t testing.TB, c *jobs.Queue, k *jobs.Kind[A]) []Entry[A]
```

Enqueued returns every job of kind `k` that `c`'s table holds, oldest first, whatever its state, so a job that has already run is still one the handler enqueued. Nothing enqueued is an empty slice: a test that expects no job asserts `len(...) == 0`. It reads committed rows through `Queue.List`, so a job enqueued in a transaction that has not committed is not seen, and it lists the whole table's jobs of the kind, so the Queue needs a table of the test's own (`Options.Table`). It fails the test, saying what to change, when the table cannot be read (the usual cause is that `Queue.Migrations` was not run) or a stored argument does not decode to `A` (the kind's arguments changed since the job was stored).

### `pg/jobs/jobstest.RunDue`

```go
func RunDue(t testing.TB, c *jobs.Queue) int
```

RunDue runs every job of `c` that is due on its clock, on the test's goroutine, as [`Queue.Work`](#pgjobsqueuework) does, and returns how many attempts ran. Unlike `Work` it fails the test when an attempt it ran ended in an error (a handler's error, a panic, a timeout), naming the kind, the job id, the attempt and the error, since `Work` leaves the job to its back-off and the test would otherwise pass with the job's work undone. A job that failed in an earlier call and succeeds in this one does not fail it. A test that expects a failure calls `Work` and reads the job with [`Queue.Get`](#pgjobsqueueget). Give the Queue a `bitetest.Clock` and `Advance` it to reach a delay or a back-off.

### `pg/jobs/jobstest.Rescue`

```go
func Rescue(t testing.TB, c *jobs.Queue) int
```

Rescue takes back every job of `c` whose lease has run out on `c`'s clock, without claiming or running due jobs, and returns how many were rescued. Fails the test on a database error.

### `pg/jobs/jobstest.NewPause`

```go
func NewPause(kind string, attempt int) *Pause
```

NewPause returns a [`*Pause`](#pgjobsjobstestpause) (`jobs.Observer`) that holds the first attempt matching `kind` (empty matches any kind) and `attempt` (`0` matches any attempt, positive matches that attempt number) right after Postgres claims the job and before the handler runs. Panics, naming the line, when `attempt` is negative.

### `pg/jobs/jobstest.Pause`

```go
type Pause struct { /* unexported */ }
```

Pause is a `jobs.Observer` made by [`NewPause`](#pgjobsjobstestnewpause) that pauses one matching attempt right after Postgres claims the job and before the handler runs, so a test can advance `bitetest.Clock`, call `Rescue` and `RunDue`, and let a second attempt take over before calling `Release` so the unmodified handler resumes with its stale claim and hits `jobs.ErrLost`.

### `pg/jobs/jobstest.Pause.Start`

```go
func (p *Pause) Start(ctx context.Context, job jobs.Record) context.Context
```

Start implements `jobs.Observer`: if `job` matches `kind` and `attempt` and `Pause` has not fired yet, it delivers `job` to `Wait` and blocks until `Release` is called or `ctx` ends.

### `pg/jobs/jobstest.Pause.End`

```go
func (p *Pause) End(ctx context.Context, job jobs.Record, out jobs.Outcome)
```

End implements `jobs.Observer`.

### `pg/jobs/jobstest.Pause.Wait`

```go
func (p *Pause) Wait(t testing.TB) jobs.Record
```

Wait blocks until the matching attempt is claimed and paused, returning its claimed `jobs.Record`. Fails the test if `t.Context()` ends before the attempt arrives.

### `pg/jobs/jobstest.Pause.Release`

```go
func (p *Pause) Release()
```

Release resumes the paused attempt. Calling `Release` more than once (or before `Wait`) is harmless, so it is safe to register with `t.Cleanup(pause.Release)`.

### `pg/jobs.NewWith`

```go
func NewWith(db pg.DB, o Options) *Queue
```

NewWith is [`New`](#pgjobsnew) with the knobs of [`Options`](#pgjobsoptions). It panics, naming the line that called it, when `db` is nil, Table is not a plain identifier of at most 40 bytes, a queue name is not a plain name or runs fewer than one job at once, a duration is negative, `PollEvery` is under 10ms, `Lease` is under a second, or an `Observer` is nil.

### `pg/jobs.Worker.ComponentName`, `pg/jobs.Worker.Check`, `pg/jobs.Worker.Run`

```go
func (w *Worker) ComponentName() string
func (w *Worker) Check(ctx context.Context) error
func (w *Worker) Run(ctx context.Context) error
```

The methods that make a [`Worker`](#pgjobsworker) a Component. `ComponentName` is how the log and the errors of the app call it (`pgjobs worker`, and `pgjobs/<table> worker` for another table). `Check` refuses tables behind the Queue's `Migrations`: the Worker cannot claim from tables that were never made, and the error says to give the Queue to `app.Manage` beside the pool and before the Worker. `Run` starts the claiming, the heartbeat, the housekeeping and the schedules, and returns nil once `ctx` has ended and the running jobs have been waited for, put back or abandoned to their lease; it returns an error at once when the Queue already has a running Worker.
