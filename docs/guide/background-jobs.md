# Background jobs

**Run the work a request starts but should not wait for as jobs in Postgres with the `pg/jobs` module: enqueued in the request's transaction, run by every instance, retried on failure, tested without a sleep.**

**Reference:** [`pg/jobs`](../reference/pgjobs.md) · **Design:** [Background work](../design/background-work.md)

`job.Every` and `job.Cron` run a function on a schedule, see [Deploying](./deploying.md#periodic-work-and-a-background-worker). They keep nothing, so a run that fails or an instance that dies loses the work.

A job is the other case. It is a piece of work with its own arguments that must happen once the request that asked for it has committed, even when the instance that took it dies. `github.com/nevindra/bites/modules/pg/jobs` keeps jobs in a table of the database the application already has. It is a module of its own, so an application that does not use it neither downloads nor links it.

```sh
go get github.com/nevindra/bites/modules/pg/jobs
```

## A kind, an enqueue and the Worker

Register each kind of job with the type of its arguments and the function that runs one. Enqueue it through the transaction of the write it belongs to. Give the pool, the Queue and the Queue's Worker to the app, in that order. The arguments are JSON, so a job carries the ids of what it works on, not the data.

`Kind` refuses a type that does not come back as it was written, such as one with an unexported field.

<!-- compiles-with: type Mailer interface { SendWelcome(context.Context, int64, string) error }; type User struct { ID int64; Email string; MailboxFull bool }; func insertUser(context.Context, pg.Tx, string) (User, error) { return User{}, nil } -->
<!-- compiles: decls -->
```go
type Welcome struct {
	UserID int64 `json:"user_id"`
}

type SignUp struct {
	Body struct{ Email string }
}

func newApp(pool *pg.Pool, broker *notify.Broker, mail Mailer) *bites.App {
	queue := jobs.NewWith(pool, jobs.Options{Notify: broker}) // jobs.New(pool) for the defaults
	welcome := queue.Kind("welcome-mail", func(ctx context.Context, job jobs.Job[Welcome]) error {
		return mail.SendWelcome(ctx, job.Args.UserID, job.ID.String()) // the id makes a second send a no-op
	}, jobs.KindOptions{MaxAttempts: 10, Timeout: 30 * time.Second})

	app := bites.New(bites.Options{})
	app.Manage(pool, queue, broker, queue.Worker()) // the pool makes the Queue's tables at start; the Worker runs the queue
	app.Public().Post("/signup", func(ctx context.Context, in SignUp) (bites.Created[User], error) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return bites.Created[User]{}, err
		}
		defer tx.Rollback(ctx)
		user, err := insertUser(ctx, tx, in.Body.Email)
		if err != nil {
			return bites.Created[User]{}, err
		}
		if _, err := welcome.Enqueue(ctx, tx, Welcome{UserID: user.ID}); err != nil {
			return bites.Created[User]{}, err
		}
		return bites.Created[User]{Body: user}, tx.Commit(ctx)
	}) // anyone may sign up: the route is on app.Public()
	return app
}
```

- **The job exists if and only if the user does.** A rollback, a failed insert or a crash before the commit leaves no job. A commit leaves both. Enqueued through the pool instead of `tx`, the job is stored at once, on its own.
- **The job starts as soon as the transaction commits.** This needs `Options.Notify`, a [`pg/jobs.Notifier`](../reference/pgjobs.md#pgjobsnotifier). The [`pg/notify`](../reference/pgnotify.md) Broker the application runs for its Topics is one. `natsbroker` is not, since NATS cannot send in a Postgres transaction. Give the Broker to `Manage` too, before the Worker: one that is not connected **5 seconds** after the Worker's start is logged at Warn, and the workers poll.
- With a Notifier, the enqueue sends a wake-up in the same transaction, and every instance hears it at the commit. Without one, workers find the job at their next poll, **1 second** by default. If the Notifier's subscription ends for good, the Worker logs it at Error and goes on polling.
- A Notifier caps the commits a second. Postgres flushes the transactions that notify one at a time, so they reach about **1,000 a second** on a fast disk, however many clients enqueue. Leave `Notify` nil above that rate, and the workers poll.
- `pg/jobs.New`'s `db` is the pool, or a [`pg.DB`](../reference/pg.md#pgdb) that wraps it.
- **Every instance that adds the Worker runs jobs.** Each claims due jobs with `FOR UPDATE SKIP LOCKED`, so two never take the same one, and holds each under a lease its heartbeat extends.
- An instance that only enqueues (the web role, a migration tool, a CLI) registers the kinds, which it needs to enqueue them, and does not add the Worker. A schedule on a kind runs only where the Worker does. Such an instance logs `enqueueing only` at start, with its kinds. Look for that line when jobs wait and never run.
- **Register every kind before the app starts.** A `Kind` after the Worker started, a kind registered twice, or a queue not in `Options.Queues` is a panic naming the line.
- **External migration tools:** set `Options.ExternalSchema: true` when goose, Atlas or sqlc owns the tables. `app.Manage` skips `bites_migrations`, and `Check` verifies all three tables and their required columns via Postgres catalogs. See [Migrating the database](./migrations.md#external-migration-tools).

## When a job fails

A handler that returns an error is tried again after a back-off. The back-off starts at **1 second**, doubles up to **1 hour** and adds a fifth of jitter. After its attempts are spent (**20** by default) the job is kept as failed with its last error, for `Queue.Retry` or a person to look at.

<!-- compiles-with: var users struct{ Get func(context.Context, int64) (User, error) }; var mailer struct{ Send func(context.Context, string, string, string) error }; var ErrNoUser error; const welcomeText = "Welcome" -->
<!-- compiles: decls -->
```go
func sendWelcome(ctx context.Context, job jobs.Job[Welcome]) error {
	user, err := users.Get(ctx, job.Args.UserID)
	if errors.Is(err, ErrNoUser) {
		return jobs.Fail(err) // it can never succeed: fail it now
	}
	if err != nil {
		return err // tried again after the back-off
	}
	if user.MailboxFull {
		return jobs.Snooze(time.Hour) // not a failure: run again in an hour, the attempt not counted
	}
	return mailer.Send(ctx, user.Email, welcomeText, job.ID.String())
}
```

- **A job runs at least once, not exactly once.** An instance that dies after the mail left and before the completion was written leaves the job to run again once its lease runs out.
- Key what the handler writes on `job.ID` (or `job.ScheduledAt` for a periodic job) so a second run changes nothing.
- A row in this database keyed on the id is written once. A mail or a call to another service is made once only when that service takes the id as its idempotency key, as the mailer above does. A claim row written before the effect narrows the window without closing it.
- **A panic is a failed attempt**, logged with its stack.
- Return `nil` itself, not a nil `*MyError`, which Go does not read as a nil error: that attempt fails, with the type's name as its error.
- An attempt that runs past its kind's `Timeout` has its `ctx` cancelled and is a failed attempt too.
- Go cannot stop a handler that ignores its `ctx`. It keeps its worker and its job until it returns, and is logged at Error with its id **5 seconds** past its `Timeout`, then once a minute.
- A kind may give its own back-off: `KindOptions{Backoff: func(attempt int) time.Duration { return time.Minute }}`. One that panics for one of the kind's attempts is refused at start.

## Later, once, and on a schedule

`EnqueueOptions` sets when a job runs and whether it may be enqueued twice.

<!-- compiles-with: type Reminder struct{ InvoiceID int64 }; var reminder *jobs.Kind[Reminder]; var tx pg.Tx; var id int64 -->
<!-- compiles: body -->
```go
// in an hour, unless a reminder for this invoice is already waiting or running
_, err = reminder.Enqueue(ctx, tx, Reminder{InvoiceID: id}, jobs.EnqueueOptions{
	Delay:     time.Hour,
	UniqueKey: "invoice:" + strconv.FormatInt(id, 10),
})
```

A job of the same kind holds a unique key while it is available (due, or waiting for its time or a back-off) or running. The second enqueue then stores nothing and returns the first job's id with `Duplicate` set. Once the job has completed, failed or been cancelled, the key is free again.

`Priority` (higher first, -100 to 100), `Queue` and `MaxAttempts` override the kind's.

### Periodic jobs

A periodic job is a kind with a schedule, run once per period by one of the instances, with no leader.

<!-- compiles-with: type Sweep struct{}; type Digest struct{}; var queue *jobs.Queue; func sweepSessions(context.Context, jobs.Job[Sweep]) error { return nil } -->
<!-- compiles: body -->
```go
sweep := queue.Kind("sweep-sessions", sweepSessions)
sweep.Every(15*time.Minute, Sweep{})
digest := queue.Kind("daily-digest", sendDigest)
digest.Cron("CRON_TZ=Asia/Jakarta 0 9 * * mon-fri", Digest{})
```

- A schedule is named by its kind, so there is no name to repeat or mistype. The name is the kind's in the table, the unique key and the log.
- The time zone is the first word of a `Cron` spec and is required: `CRON_TZ=Asia/Jakarta` or `CRON_TZ=UTC`. `Local` and a spec with no zone are refused at start.
- The zone is read from the machine's zoneinfo. A binary that runs on a slim image imports `time/tzdata` in its main package, and the refusal for a zone that does not load says so.
- A second schedule of one kind takes a name, and is refused without it: `digest.Every(time.Hour, Digest{}, jobs.ScheduleOptions{Name: "digest-hourly"})`.
- A schedule runs only in a process that adds the Worker (or when a test or drainer calls `Queue.Work`).
- `Kind.Every` reads Postgres's database clock (or `Options.Clock` in tests).
- `Kind.Cron` persists its last period in `bites_jobs_periodic`. It honors `Options.Clock`, and runs in `Queue.Work` as well as in the Worker.
- A time missed while every instance was down is not lost. The latest one runs once at the next start, however late, and the older ones are skipped.

A late run can be worth nothing. Compare the time with `job.ScheduledAt`:

<!-- compiles-with: func mailDigest(context.Context) error { return nil } -->
<!-- compiles: decls -->
```go
func sendDigest(ctx context.Context, job jobs.Job[Digest]) error {
	if time.Since(job.ScheduledAt) > 3*time.Hour {
		return nil // the instances were down at nine: skip today's
	}
	return mailDigest(ctx)
}
```

The instance that first records a period in `bites_jobs_periodic` enqueues its job, in one transaction, so a period is one job however many instances look. The job then runs, retries and fails as any other.

## A change that has several reactions

When one change must be followed by several things (a mail, an audit row, a search index, a message to the clients who are watching), write one function for the change. Enqueue one job of each kind in its transaction. Call that function from every place that makes the change.

There is no event to declare and no listener to register. The Laravel listener, the Rails `after_commit` callback and the Django `on_commit` hook exist to run work after a commit that a callback deep inside a transaction cannot see. Here the transaction is a value in the signature.

<!-- compiles-with: type Audit struct{}; type IndexUser struct{ UserID int64 }; type UserJoined struct{ ID int64 }; func writeAuditRow(context.Context, pg.Tx, string, int64) error { return nil } -->
<!-- compiles: decls -->
```go
// Users is every way the application makes a user. Its Kinds are given when it is built, so a
// reaction that is missing is a field the compiler finds.
type Users struct {
	welcome *jobs.Kind[Welcome]
	audit   *jobs.Kind[Audit]
	index   *jobs.Kind[IndexUser]
	live    *realtime.Topics[UserJoined] // the clients watching the user list, on every instance
}

// SignUp writes the user and enqueues what must follow, all in tx. The caller commits.
func (u *Users) SignUp(ctx context.Context, tx pg.Tx, email string) (User, error) {
	user, err := insertUser(ctx, tx, email) // the change
	if err != nil {
		return User{}, err
	}
	if err := writeAuditRow(ctx, tx, "user.signed-up", user.ID); err != nil { // part of the change: commits or rolls back with it
		return User{}, err
	}
	if _, err := u.welcome.Enqueue(ctx, tx, Welcome{UserID: user.ID}); err != nil { // runs once the change has committed, and survives a crash
		return User{}, err
	}
	if _, err := u.index.Enqueue(ctx, tx, IndexUser{UserID: user.ID}); err != nil {
		return User{}, err
	}
	return user, nil
}
```

Say which of four things each reaction is, and use the tool of that kind:

| Reaction | Tool | Guarantee |
|---|---|---|
| Part of the change: an audit row, a counter, a row in a table of the same database | A statement or a function with the same `tx` | Commits or rolls back with the change. A failure returns to the caller. |
| Work that must happen once the change has committed, even if the instance dies | A `Kind`, enqueued in `tx` as above | Stored if and only if the change commits and no worker claims it before. Runs at least once, so its handler is idempotent. If one enqueue fails the function returns the error, the caller rolls back, and none of the others was stored. |
| A message to clients connected now | `Publish` on the family of topics after `tx.Commit` returns nil | No client hears of a change that rolled back. With a Broker it reaches every instance. A message is not kept, and a crash between the commit and the publish loses it, as a client that was not connected misses it. What a client needs later is read from the database. |
| A reaction in this process that may be lost, such as dropping a cache entry | The line after `tx.Commit` returns nil | May be lost. If losing it would matter, it is the second kind. |

<!-- compiles-with: type SignUpInput struct{ Body struct{ Email string } } -->
<!-- compiles: decls -->
```go
func signUp(users *Users, pool *pg.Pool) func(context.Context, SignUpInput) (bites.Created[User], error) {
	return func(ctx context.Context, in SignUpInput) (bites.Created[User], error) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return bites.Created[User]{}, err
		}
		defer tx.Rollback(ctx)
		user, err := users.SignUp(ctx, tx, in.Body.Email)
		if err != nil {
			return bites.Created[User]{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return bites.Created[User]{}, err
		}
		if err := users.live.Publish("users", UserJoined{ID: user.ID}); err != nil { // after the commit: nobody hears of a user who was rolled back
			slog.WarnContext(ctx, "the sign-up is stored and the message to the watchers was not sent", "user", user.ID, "err", err)
		}
		return bites.Created[User]{Body: user}, nil
	}
}
```

The admin route, the import job and the test that make a user call `users.SignUp` too, so a reaction added to the function is a reaction of all of them. A second place that inserts a user without calling it is a mistake no registry would catch either. A code search for `insertUser` shows it.

A test reads the jobs with `pg/jobs/jobstest.Enqueued` for each kind and runs them with `RunDue` (see [Testing](#testing)). `TestSeveralKindsEnqueuedInOneTransactionAreAllStoredOrNoneIsAndRunOnlyAfterTheCommit` in the module holds the all-or-none of the enqueues.

## Queues and how many run at once

`Options.Queues` names the queues and how many jobs of each one instance runs at once. It is `{"default": 10}` when empty. Give a slow kind its own queue so it cannot take every worker.

A queue is given to a kind, or to one enqueue, as the value `queue.Named("extract")` returns, never as a string. `Named` panics at start for a name `Options.Queues` does not hold, so a misspelt queue cannot reach an `Enqueue` in a request.

<!-- compiles-with: type Extract struct{}; var pool *pg.Pool; var broker *notify.Broker; func extractText(context.Context, jobs.Job[Extract]) error { return nil } -->
<!-- compiles: body -->
```go
queue := jobs.NewWith(pool, jobs.Options{Notify: broker, Queues: map[string]int{"default": 10, "extract": 2}})
extract := queue.Kind("extract-text", extractText, jobs.KindOptions{Queue: queue.Named("extract"), Timeout: 5 * time.Minute})
```

## Writes that must not land twice

A handler that writes to the jobs' database completes its job in the same transaction with `Job.Complete`, so the write and the completion commit together. A crash after the commit does not run the job again, which makes its effect exactly once.

`Complete` returns an error wrapping `ErrLost` when the job is no longer this run's: its lease ran out and another run took it. The handler rolls back.

<!-- compiles-with: type Enroll struct{ ID int64 } -->
<!-- compiles: body -->
```go
enroll := queue.Kind("enroll", func(ctx context.Context, job jobs.Job[Enroll]) error {
	return pg.WithTx(ctx, pool, pg.TxOptions{}, func(tx pg.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE enrollments SET state = 'enrolled' WHERE id = $1`, job.Args.ID); err != nil {
			return err
		}
		return job.Complete(ctx, tx) // last: the commit follows when fn returns
	})
})
```

Return nil after a committed `Complete`. A `Snooze` then does not run the job again: it is logged at Warn as an error.

To settle a domain row as failed atomically with the job, call `Job.Fail(ctx, tx, cause)` last in the same transaction instead of returning `jobs.Fail(cause)` after the commit. The handler can return `nil` from `pg.WithTx` and the job stays failed.

Set `Options.OnFailed` to react after any terminal transition to `StateFailed` (exhausting `MaxAttempts`, `jobs.Fail`, `Job.Fail`, a timeout or panic on the final attempt, or rescue on a lost lease). It receives a fresh bounded context detached from the handler's and runs asynchronously off the housekeeping loop, so a slow callback never stalls rescues or pruning. Because it runs outside the transaction, also reconcile critical domain rows with `Queue.List` if a crash between the two matters.

A handler whose job must go on after its write (a snooze, a call made after) fences the write with `Job.Fence` instead. The transaction's writes commit only while this run holds the job, because the fence keeps the job from being taken back until the transaction ends. Without one, a run whose lease ran out while it was slow can write after the run that replaced it.

## Jobs of one key, one at a time

`KindOptions.MaxRunningPerKey` and `EnqueueOptions.LimitKey` keep jobs of one key from running side by side, across every instance: one upload per user, one call per device. A job whose key has no free place waits, available, and is claimed when one ends. It is not snoozed and spends no attempt.

<!-- compiles-with: type Photo struct{ ID int64 }; var identity string; func sendPhoto(context.Context, jobs.Job[Photo]) error { return nil } -->
<!-- compiles: body -->
```go
enrollPhoto := queue.Kind("enroll-photo", sendPhoto, jobs.KindOptions{Queue: queue.Named("enroll"), MaxRunningPerKey: 1})
_, err = enrollPhoto.Enqueue(ctx, tx, Photo{ID: id}, jobs.EnqueueOptions{LimitKey: identity})
```

The claims of a queue with such a kind take a lock, one instance at a time. Each reads past the due jobs of keys at their limit, about **76 ms** on 200,000 of them. Give the kind a queue of its own when other work is busy.

- A job enqueued with no `LimitKey` is not limited, one a schedule enqueued included.
- After you move the kind to another queue, the jobs stored in the old one keep the limit. Keep the old queue in `Options.Queues` until it is empty.

The limit counts running rows, not handlers. A handler that goes on after its job was cancelled, completed with `Job.Complete`, or taken back after its lease ran out frees its place early. A handler that must never overlap another of its key keeps its own lock (an advisory lock on the key, in its transaction) beside the limit.

## Pausing a queue

`Pause` stops every instance from claiming a queue's jobs until `Resume`. Use it for a licence that ran out, a quota spent or a service that is down.

<!-- compiles: body returns (error) -->
```go
tx, err := pool.Begin(ctx)
if err != nil {
	return err
}
defer tx.Rollback(ctx)
wasPaused, err := queue.Pause(ctx, tx, "mail", "the provider's quota is spent")
if err != nil {
	return err
}
// ... write the audit row in tx ...
return tx.Commit(ctx)
```

- Give the pool, or a transaction to commit the pause with your own write.
- Once the pause commits, no claim of the queue takes a job. Through the pool, that is when `Pause` returns.
- While the transaction is open, the queue's claims wait for it. Keep it short.
- `wasPaused` is true when the queue was paused already. The new reason replaces the old one; the pause keeps its first time.
- `Resume(ctx, q, queue)` takes the same `q`. No claim sees the queue resumed before it commits, and the [`Notifier`](../reference/pgjobs.md#pgjobsnotifier) wake-up goes out at the commit.
- Jobs already running go on. New jobs are stored and wait.
- `Pauses(ctx, q)` lists the paused queues with their reasons, for an operator page.
- The Queue's `Check` logs each paused queue when an instance starts.
- Through the pool, `Pause` logs at Warn and `Resume` at Info. Through your transaction they log nothing, since its commit is not known yet. Log or audit after your commit.

### Acting on the pause

A probe that pauses on its own must not undo an operator's pause. Read the pause with [`PauseOf`](../reference/pgjobs.md#pgjobsqueuepauseof) in the same transaction, then decide.

<!-- compiles-with: const probeReason = "probe: the provider is down"; var providerDown bool -->
<!-- compiles: body returns (error) -->
```go
tx, err := pool.Begin(ctx)
if err != nil {
	return err
}
defer tx.Rollback(ctx)
p, paused, err := queue.PauseOf(ctx, tx, "mail")
if err != nil {
	return err
}
switch {
case paused && p.Reason == probeReason:
	err = queue.Resume(ctx, tx, "mail")
case !paused && providerDown:
	_, err = queue.Pause(ctx, tx, "mail", probeReason)
}
if err != nil {
	return err
}
return tx.Commit(ctx)
```

- `PauseOf` locks the queue's row until the transaction ends. Another `Pause` or `Resume` waits, so what it read still holds when you write.
- A queue with no row yet gets one, so a read of "not paused" holds too.
- The queue's claims wait too. Keep the transaction short.
- Through the pool the lock ends with the statement: the answer is only a read.
- An operator's `Pause` replaces the probe's reason. The probe then reads the operator's reason and leaves the queue paused.

## Shutting down

When the app stops, after it has drained, the Worker stops claiming. It waits for the running jobs for `Options.StopWait` (**20 seconds**), then cancels the rest and puts them back, with their attempt given back, so another instance takes them at once.

- Keep `StopWait` plus one second under the app's `ComponentTimeout` (**30 seconds**), or the app abandons the Worker with its jobs held to their lease.
- A handler that ignores its `ctx` keeps its job until the lease runs out (**30 seconds** by default) and is logged by id.
- Give `Manage` the Worker after the pool, so the pool is still open when the jobs end. The app stops its Components in reverse.
- Give it the Broker before the Worker too, so jobs that enqueue as they end still send their wake-ups. With the Broker closed the job is stored all the same, the missing wake-up is logged at Warn, and a poll finds it.
- The `OnFailed` calls of jobs whose lease ran out are waited for in the same `StopWait`. A job whose call could not be waited for is logged by id: it is not called again.

## In a generated application

`bites new` writes the queue into the application:

- a `pg/jobs.Queue` whose migrations run with the others;
- `registerJobs` in `jobs.go`, where each kind is registered;
- `Deps.Jobs`, to hand them to handlers;
- the roles `serve`, `work` and `web`. `serve` and `work` add the Queue's Worker, and `web` only enqueues.

With `-auth`, the password reset and the email verification links are jobs. [A new application](./new-application.md#background-jobs) has the files, and the skill `add-a-job` in the application has the steps.

## Looking at the queue

`Counts`, `List` and `Get` read the jobs for an operator page. `Retry(ctx, q, id)` runs a failed job again and `Cancel(ctx, q, id)` stops one; pass the pool, or your transaction so the change commits atomically with your domain writes.

`Counts` gives each queue's jobs per state. For available jobs, `Due` counts those a claim may take now; the rest wait for their run time, a back-off or a snooze. `OldestDue` is the run time of the due job that has waited longest: now minus it is how far the queue is behind.

**Time:** every run time and lease is read on the database's clock, so instances whose clocks differ agree. A test that gives `Options.Clock` moves the queue with it instead.

An [`Observer`](../reference/pgjobs.md#pgjobsobserver) sees each attempt, with the trace of the request that enqueued it in its `ctx`, the way the `otel` module sees a request.

## On SQLite

An application on one SQLite file uses [`sqlite/jobs`](../reference/sqlitejobs.md), with the same API: `jobs.New(db)`, `jobs.Kind`, `Enqueue`, `Cron`, `Options.OnFailed`, `Job.Fail`, transactional `Cancel` and `Retry`, `Queue.Rescue`, `Migrations()`, and the Worker. A job enqueued in a transaction runs at the next poll, within **1 second**, since SQLite has no notification. `PauseOf` takes no lock there: your transaction holds the database's write lock from its BEGIN, so what it read holds until the commit. See [SQLite](./sqlite.md#sessions-and-jobs).

## Testing

Give the Queue a `bitetest.Clock` and a schema of its own (`pgtest.Open`). Send the request, read what it enqueued with `pg/jobs/jobstest.Enqueued`, and run it with `pg/jobs/jobstest.RunDue`.

`RunDue` runs every due job on the test's goroutine, with no Worker and no sleep, and fails the test if a job's attempt ended in an error. `Advance` reaches a delay, a back-off and the next period. Give the test's app the pool and the Queue but not `queue.Worker()`, so that only the test runs the jobs.

<!-- compiles-with: type fakeMailer struct{ sent []string }; func newAppWith(*jobs.Queue, *fakeMailer, bites.Options) *bites.App { return nil } -->
<!-- compiles: decls -->
```go
func TestSignUpSendsTheWelcomeThenTheReminderADayLater(t *testing.T) {
	clk := bitetest.NewClock()
	pool := pgtest.Open(t) // a schema of its own, dropped when the test ends
	queue := jobs.NewWith(pool, jobs.Options{Clock: clk})
	pgtest.Migrate(t, pool, queue.Migrations())
	welcome := queue.Kind("welcome-mail", sendWelcome)
	mail := &fakeMailer{}
	app := newAppWith(queue, mail, bites.Options{Clock: clk})
	srv := bitetest.New(t, app)

	srv.Post("/signup", map[string]string{"email": "ada@example.com"}).Expect(201)
	if got := jobstest.Enqueued(t, queue, welcome); len(got) != 1 || got[0].Args.UserID == 0 {
		t.Fatalf("enqueued %+v, want one welcome mail for the new user", got)
	}
	if n := jobstest.RunDue(t, queue); n != 1 || len(mail.sent) != 1 {
		t.Fatalf("RunDue ran %d; sent %v", n, mail.sent)
	}
	clk.Advance(24 * time.Hour)
	if n := jobstest.RunDue(t, queue); n != 1 {
		t.Fatalf("a day later RunDue ran %d, want the reminder", n)
	}
}
```

`Enqueued` returns the jobs of one kind oldest first, whatever their state, each with the arguments decoded to the kind's type. A test that expects no job asserts an empty slice.

`RunDue` is `Work` that fails the test, naming the job and its error. `Work` alone leaves a failing job to its back-off. A test that expects a job to fail calls `Queue.Work` and reads the job with `Get`.

To test a lost-lease interleaving with `Job.Fence`, `Job.Complete` or `Job.Fail`, run `go queue.Work(ctx)` with a channel pausing attempt 1, call `clk.Advance` past `Lease` (`Work` sends no heartbeat), then call `queue.Work(ctx)` on the test goroutine to rescue and run attempt 2 before releasing attempt 1 to observe `ErrLost`.

There is no in-memory queue, for tests or for development. A test runs the real claim, lease, unique key and limits, so run the application's Postgres in development as it does for its own tables.

- The rows are committed, so the test's table is its own (`Options.Table`), created from `queue.Migrations()` before the test and dropped after it.
- A job enqueued in a transaction the test has not committed is not seen by `Enqueued` or `RunDue`.
- A handler test that must run with no Postgres keeps the enqueue behind an interface of the application and fakes that.
- The module's own tests need a database and read it from `BITES_PG_URL`. A test of the application does the same with its own variable, and gives each test its own table (`Options.Table`) to run in parallel.

### In your own TLA+ model

To put the queue into your own TLA+ model, drive it the way `specs/pgjobs-lease` does:

- Call `Work` on a goroutine for each run you want.
- Hold the handler on a channel, so each step happens when the test says.
- `Advance` the `bitetest.Clock` past `Lease` to make a lease run out.
- Use a second `Queue` on the same table with no kinds registered as the rescue alone. Its `Work` takes back expired leases and claims nothing.
- After each step read the job's row (`Get`) and record it as the model's state.

pg/jobs is then an actor of your model, checked, rather than an assumption.
