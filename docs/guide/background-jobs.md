# Background jobs

**Keep the work a request starts but should not wait for (a mail to send, a file to read, a report to build) as jobs in Postgres with the `pgjobs` module: enqueued in the request's transaction, run by every instance, retried when they fail, and tested without a sleep.**

**Reference:** [`pgjobs`](../reference/pgjobs.md) · **Design:** [The engine](../design/engine.md)

`bites.Every` and `bites.Cron` run a function on a schedule ([Deploying](./deploying.md#periodic-work-and-a-background-worker)); they keep nothing, so a run that fails or an instance that dies loses the work. A job is the other case: a piece of work with its own arguments that must happen once the request that asked for it has committed, even when the instance that took it dies. `github.com/nevindra/bites/modules/pgjobs` keeps them in a table of the database the application already has ([ADR 0095](../adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md)). It is a module of its own, so an application that does not use it neither downloads nor links it:

```sh
go get github.com/nevindra/bites/modules/pgjobs
```

## A kind, an enqueue and the Worker

**Register each kind of job with the type of its arguments and the function that runs one, enqueue it through the transaction of the write it belongs to, and give the pool, the Queue and the Queue's Worker to the app, in that order.** The arguments are JSON, so a job carries the ids of what it works on, not the data.

```go
type Welcome struct {
	UserID int64 `json:"user_id"`
}

type SignUp struct {
	Body struct{ Email string }
}

func newApp(pool *pg.Pool, broker *pgnotify.Broker, mail Mailer) *bites.App {
	jobs := pgjobs.NewWith(pool, pgjobs.Options{Notify: broker}) // pgjobs.New(pool) for the defaults
	welcome := jobs.Kind("welcome-mail", func(ctx context.Context, job pgjobs.Job[Welcome]) error {
		return mail.SendWelcome(ctx, job.Args.UserID, job.ID.String()) // the id makes a second send a no-op
	}, pgjobs.KindOptions{MaxAttempts: 10, Timeout: 30 * time.Second})

	app := bites.New(bites.Options{})
	app.Manage(pool, jobs, jobs.Worker()) // the pool makes the Queue's tables at start; the Worker runs the jobs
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

- **The job exists if and only if the user does.** A rollback, a failed insert or a crash before the commit leaves no job; a commit leaves both. Through the pool instead of `tx`, the job is stored at once on its own.
- **The job starts as soon as the transaction commits.** With `Options.Notify` (a [`pgjobs.Notifier`](../reference/pgjobs.md#pgjobsnotifier), which the [`pgnotify`](../reference/pgnotify.md) Broker the application runs for its Topics is; `natsbroker` is not, since NATS cannot send in a Postgres transaction) the enqueue sends a wake-up in the same transaction, which every instance hears at the commit; without one, the workers find it at their next poll, one second by default, and if the Notifier's subscription ends for good the Worker logs it at Error and goes on polling. `pgjobs.New`'s `db` is the pool, or a `pg.DB` that wraps it ([`pg.DB`](../reference/pg.md#pgdb)).
- **Every instance that adds the Worker runs jobs.** Each claims due jobs with `FOR UPDATE SKIP LOCKED`, so two never take the same one, and holds each under a lease its heartbeat extends. An instance that only enqueues (the web role, a migration tool, a CLI) registers the kinds, which it needs to enqueue them, and does not add the Worker; so a schedule on a kind runs only where the Worker does.
- **Register every kind before the app starts.** A `Kind` after the Worker started, a kind registered twice, or a queue not in `Options.Queues` is a panic naming the line, as a route's mistakes are.

## When a job fails

**A handler that returns an error is tried again after a back-off: one second after the first failure, doubling up to an hour, with a fifth of jitter, until its attempts are spent (20 by default). It is then kept as failed with its last error, for `Queue.Retry` or a person to look at.**

```go
func sendWelcome(ctx context.Context, job pgjobs.Job[Welcome]) error {
	user, err := users.Get(ctx, job.Args.UserID)
	if errors.Is(err, ErrNoUser) {
		return pgjobs.Fail(err) // it can never succeed: fail it now
	}
	if err != nil {
		return err // tried again after the back-off
	}
	if user.MailboxFull {
		return pgjobs.Snooze(time.Hour) // not a failure: run again in an hour, the attempt not counted
	}
	return mailer.Send(ctx, user.Email, welcomeText, job.ID.String())
}
```

- **A job runs at least once, not exactly once.** An instance that dies after the mail left and before the completion was written leaves the job to run again once its lease runs out. Key what the handler writes on `job.ID` (or `job.ScheduledAt` for a periodic job) so a second run changes nothing. A row in this database keyed on the id is written once; a mail or a call to another service is made once only when that service takes the id as its idempotency key, as the mailer above does, and a claim row written before the effect narrows the window without closing it.
- **A panic is a failed attempt**, logged with its stack. An attempt that runs past its kind's `Timeout` has its `ctx` cancelled and is a failed attempt too.
- **A kind may give its own back-off**: `KindOptions{Backoff: func(attempt int) time.Duration { return time.Minute }}`.

## Later, once, and on a schedule

**`EnqueueOptions` sets when a job runs and whether it may be enqueued twice.**

```go
// in an hour, unless a reminder for this invoice is already waiting or running
_, err = reminder.Enqueue(ctx, tx, Reminder{InvoiceID: id}, pgjobs.EnqueueOptions{
	Delay:     time.Hour,
	UniqueKey: "invoice:" + strconv.FormatInt(id, 10),
})
```

A unique key is held by a job of the same kind while it is available (due, or waiting for its time or a back-off) or running; the second enqueue then stores nothing and returns the first job's id with `Duplicate` set. Once the job has completed, failed or been cancelled, the key is free again. `Priority` (higher first, -100 to 100), `Queue` and `MaxAttempts` override the kind's.

**A periodic job is a kind with a schedule, run once per period by one of the instances, with no leader.**

```go
sweep := jobs.Kind("sweep-sessions", sweepSessions)
sweep.Every(15*time.Minute, Sweep{})
digest := jobs.Kind("daily-digest", sendDigest)
digest.Cron("CRON_TZ=Asia/Jakarta 0 9 * * mon-fri", Digest{})
```

**A schedule is named by its kind**, so there is no name to repeat or to mistype; the name is the kind's in the table, the unique key and the log. The time zone is the first word of a `Cron` spec and is required (`CRON_TZ=Asia/Jakarta`, or `CRON_TZ=UTC`; `Local` and a spec with no zone are refused at start): the zone is read from the machine's zoneinfo, so a binary that runs on a slim image imports `time/tzdata` in its main package, and the refusal for a zone that does not load says so. A second schedule of one kind takes a name, `digest.Every(time.Hour, Digest{}, pgjobs.ScheduleOptions{Name: "digest-hourly"})`, and is refused without it. A schedule runs only in a process that adds the Worker.

The instance that first records a period enqueues its job, in one transaction, so a period is one job however many instances look; the job then runs, retries and fails as any other. A period that every instance missed while they were all stopped runs once when the first starts.

## A change that has several reactions

**When one change must be followed by several things (a mail, an audit row, a search index, a message to the clients who are watching), write one function for the change, enqueue one job of each kind in its transaction, and call that function from every place that makes the change.** There is no event to declare and no listener to register: the Laravel listener, the Rails `after_commit` callback and the Django `on_commit` hook all exist to run work after a commit that a callback deep inside a transaction cannot see, and here the transaction is a value in the signature ([ADR 0112](../adr/0112-a-domain-event-is-a-function-that-enqueues-in-the-changes-transaction-and-the-framework-has-no-event-bus.md)).

```go
// Users is every way the application makes a user. Its Kinds are given when it is built, so a
// reaction that is missing is a field the compiler finds.
type Users struct {
	welcome *pgjobs.Kind[Welcome]
	audit   *pgjobs.Kind[Audit]
	index   *pgjobs.Kind[IndexUser]
	live    *realtime.Topics[UserJoined] // the clients watching the user list, on every instance
}

// SignUp writes the user and enqueues what must follow, all in tx. The caller commits.
func (u *Users) SignUp(ctx context.Context, tx pgx.Tx, email string) (User, error) {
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

**Say which of four things each reaction is, and use the tool of that kind:**

- **Part of the change** (an audit row, a counter, a row in a table of the same database): a statement or a function with the same `tx`. It commits or rolls back with the change, and a failure returns to the caller.
- **Work that must happen once the change has committed, even if the instance dies**: a `Kind`, enqueued in `tx` as above. The job is stored if and only if the change commits and no worker claims it before; it runs at least once, so its handler is idempotent. If one of the enqueues fails the function returns the error, the caller rolls back, and none of the others was stored.
- **A message to clients connected now**: `Publish` on the family of topics after `tx.Commit` returns nil, so no client hears of a change that rolled back. With a Broker it reaches every instance. A message is not kept, and a crash between the commit and the publish loses it, as a client that was not connected misses it, so what a client needs later is read from the database.
- **A reaction in this process that may be lost** (drop a cache entry): the line after `tx.Commit` returns nil. If losing it would matter, it is the second kind.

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
		if err := users.live.Publish(UserJoined{ID: user.ID}); err != nil { // after the commit: nobody hears of a user who was rolled back
			slog.WarnContext(ctx, "the sign-up is stored and the message to the watchers was not sent", "user", user.ID, "err", err)
		}
		return bites.Created[User]{Body: user}, nil
	}
}
```

The admin route, the import job and the test that make a user call `users.SignUp` too, so a reaction added to the function is a reaction of all of them; a second place that inserts a user without calling it is the mistake no registry would catch either, and a code search for `insertUser` shows it. A test reads the jobs with `pgjobstest.Enqueued` for each kind and runs them with `RunDue` ([Testing](#testing)); `TestSeveralKindsEnqueuedInOneTransactionAreAllStoredOrNoneIsAndRunOnlyAfterTheCommit` in the module holds the all-or-none of the enqueues.

## Queues and how many run at once

**`Options.Queues` names the queues and how many of each one instance runs at once**: `{"default": 10}` when it is empty. Give a slow kind its own queue so it cannot take every worker. A queue is given to a kind, or to one enqueue, as the value `jobs.Named("extract")` returns, never as a string: `Named` panics at start for a name `Options.Queues` does not hold, so a misspelt queue cannot reach an `Enqueue` in a request:

```go
jobs := pgjobs.NewWith(pool, pgjobs.Options{Notify: broker, Queues: map[string]int{"default": 10, "extract": 2}})
extract := jobs.Kind("extract-text", extractText, pgjobs.KindOptions{Queue: jobs.Named("extract"), Timeout: 5 * time.Minute})
```

## Writes that must not land twice

**A handler that writes to the jobs' database completes its job in the same transaction with `Job.Complete`, so the write and the completion commit together.** A crash after the commit does not run the job again, which makes its effect exactly once; `Complete` returns an error wrapping `ErrLost` when the job is no longer this run's (its lease ran out and another run took it), and the handler rolls back:

```go
enroll := jobs.Kind("enroll", func(ctx context.Context, job pgjobs.Job[Enroll]) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE enrollments SET state = 'enrolled' WHERE id = $1`, job.Args.ID); err != nil {
		return err
	}
	if err := job.Complete(ctx, tx); err != nil { // last, just before the commit
		return err
	}
	return tx.Commit(ctx)
})
```

**A handler whose job must go on after its write (a snooze, a call made after) fences the write with `Job.Fence` instead:** the transaction's writes commit only while this run holds the job, because the fence keeps the job from being taken back until the transaction ends. Without one, a run whose lease ran out while it was slow can write after the run that replaced it.

## Jobs of one key, one at a time

**`KindOptions.MaxRunningPerKey` and `EnqueueOptions.LimitKey` keep jobs of one key from running side by side, across every instance**: one upload per user, one call per device. A job whose key has no free place waits, available, and is claimed when one ends; it is not snoozed and spends no attempt.

```go
enrollPhoto := jobs.Kind("enroll-photo", sendPhoto, pgjobs.KindOptions{Queue: jobs.Named("enroll"), MaxRunningPerKey: 1})
_, err = enrollPhoto.Enqueue(ctx, tx, Photo{ID: id}, pgjobs.EnqueueOptions{LimitKey: identity})
```

The claims of a queue with such a kind take a lock, one instance at a time, and each reads past the due jobs of keys at their limit (about 76 ms on 200,000 of them), so give the kind a queue of its own when other work is busy. The limit counts running rows, not handlers: a handler that goes on after its job was cancelled, completed with `Job.Complete`, or taken back after its lease ran out frees its place early. A handler that must never overlap another of its key keeps its own lock (an advisory lock on the key, in its transaction) beside the limit.

## Pausing a queue

**`Pause(ctx, queue, reason)` stops every instance from claiming the queue's jobs until `Resume(ctx, queue)`:** a licence that ran out, a quota spent, a service that is down. When `Pause` returns, no claim of the queue takes a job; jobs already running go on, and new jobs are stored and wait. `Pauses` lists the paused queues with their reasons for an operator page, and the Queue's `Check` logs each paused queue when an instance starts.

## Shutting down

**When the app stops, after it has drained, the Worker stops claiming, waits for the running jobs for `Options.StopWait` (20 seconds), then cancels the rest and puts them back**, with their attempt given back, so another instance takes them at once. Keep `StopWait` plus one second under the app's `ComponentTimeout` (30 seconds), or the app abandons the Worker with its jobs held to their lease. A handler that ignores its `ctx` keeps its job until the lease runs out (30 seconds by default) and is logged by id. Give `Manage` the Worker after the pool, so the pool is still open when the jobs end; the app stops its Components in reverse.

## In a generated application

**`bites new` writes the queue into the application**: a `pgjobs.Queue` whose migrations run with the others, `registerJobs` in `jobs.go` where each kind is registered, `Deps.Jobs` to hand them to handlers, and the roles `serve`, `work` and `web` ([ADR 0113](../adr/0113-a-generated-application-is-one-binary-whose-first-argument-names-what-it-runs-and-its-built-in-commands-are-what-tools-read.md)): `serve` and `work` add the Queue's Worker, `web` only enqueues. With `-auth` the password reset and the email verification links are jobs. [A new application](./new-application.md#background-jobs) has the files, and the skill `add-a-job` in the application the steps.

## Looking at the queue

`Counts`, `List` and `Get` read the jobs for an operator page; `Retry` runs a failed job again and `Cancel` stops one. An [`Observer`](../reference/pgjobs.md#pgjobsobserver) sees each attempt, with the trace of the request that enqueued it in its `ctx`, the way the `otel` module sees a request.

## Testing

**Give the Queue a `bitetest.Clock` and a schema of its own (`pgtest.Open`), send the request, read what it enqueued with `pgjobstest.Enqueued`, and run it with `pgjobstest.RunDue`: it runs every due job on the test's goroutine, with no Worker and no sleep, and fails the test if a job's attempt ended in an error.** `Advance` reaches a delay, a back-off and the next period. Give the test's app the pool and the Queue but not `jobs.Worker()`, so that only the test runs the jobs.

```go
func TestSignUpSendsTheWelcomeThenTheReminderADayLater(t *testing.T) {
	clk := bitetest.NewClock()
	pool := pgtest.Open(t) // a schema of its own, dropped when the test ends
	jobs := pgjobs.NewWith(pool, pgjobs.Options{Clock: clk})
	pgtest.Migrate(t, pool, jobs.Migrations())
	welcome := jobs.Kind("welcome-mail", sendWelcome)
	mail := &fakeMailer{}
	app := newAppWith(jobs, mail, bites.Options{Clock: clk})
	srv := bitetest.New(t, app)

	srv.Post("/signup", map[string]string{"email": "ada@example.com"}).Expect(201)
	if got := pgjobstest.Enqueued(t, jobs, welcome); len(got) != 1 || got[0].Args.UserID == 0 {
		t.Fatalf("enqueued %+v, want one welcome mail for the new user", got)
	}
	if n := pgjobstest.RunDue(t, jobs); n != 1 || len(mail.sent) != 1 {
		t.Fatalf("RunDue ran %d; sent %v", n, mail.sent)
	}
	clk.Advance(24 * time.Hour)
	if n := pgjobstest.RunDue(t, jobs); n != 1 {
		t.Fatalf("a day later RunDue ran %d, want the reminder", n)
	}
}
```

`Enqueued` returns the jobs of one kind oldest first, whatever their state, each with the arguments decoded to the kind's type, so a test that expects no job asserts an empty slice. `RunDue` is `Work` that fails the test, naming the job and its error, where `Work` alone leaves a failing job to its back-off. **A test that expects a job to fail calls `Queue.Work` and reads the job with `Get`.**

There is no in-memory queue for tests or for development, so a test runs the real claim, lease, unique key and limits; run the application's Postgres in development as it does for its own tables. The rows are committed, so the test's table is its own (`Options.Table`), created from `jobs.Migrations()` before the test and dropped after it, and a job enqueued in a transaction the test has not committed is not seen by `Enqueued` or `RunDue`. A handler test that must run with no Postgres keeps the enqueue behind an interface of the application and fakes that.

**To put the queue into your own TLA+ model**, drive it the way `specs/pgjobs-lease` does ([ADR 0096](../adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)): call `Work` on a goroutine for each run you want, hold the handler on a channel so each step happens when the test says, `Advance` the `bitetest.Clock` past `Lease` to make a lease run out, and use a second `Queue` on the same table with no kinds registered as the rescue alone, since its `Work` takes back expired leases and claims nothing. After each step read the job's row (`Get`) and record it as the model's state; pgjobs is then an actor of your model, checked, rather than an assumption.

The module's own tests need a database and read it from `BITES_PG_URL`; a test of the application does the same with its own variable, and gives each test its own table (`Options.Table`) to run in parallel.
