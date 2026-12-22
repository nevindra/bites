package jobs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/observe"
)

// State is where a job stands.
type State string

// The states of a job. A job is available until it is claimed, running while a worker holds its
// lease, and then completed, failed or cancelled; a retry, a snooze, a release at shutdown and a
// lease that ran out make it available again.
const (
	// StateAvailable is a job waiting to run: due, or waiting for its RunAt, a retry's back-off or a
	// snooze.
	StateAvailable State = "available"
	// StateRunning is a job a worker holds under a lease.
	StateRunning State = "running"
	// StateCompleted is a job whose handler returned nil. It is kept for Options.KeepCompleted.
	StateCompleted State = "completed"
	// StateFailed is a job that spent its attempts or was failed with Fail, kept with its last error
	// for Options.KeepFailed.
	StateFailed State = "failed"
	// StateCancelled is a job cancelled with Cancel, kept for Options.KeepFailed.
	StateCancelled State = "cancelled"
)

// Record is a job of any kind as it is stored, its arguments as raw JSON: what List and Get return
// and what an Observer sees. Its times are to the millisecond, as SQLite keeps them, in UTC.
type Record struct {
	ID          uuid.UUID
	Kind        string
	Queue       string
	State       State
	Args        []byte // the arguments as JSON, as stored
	Priority    int
	Attempt     int // the attempts made so far, the one running included
	MaxAttempts int
	UniqueKey   string // empty when none
	// LimitKey is the key the job's running is limited by (EnqueueOptions.LimitKey); empty when
	// none.
	LimitKey    string
	ScheduledAt time.Time // when it was first due; a retry or a snooze does not change it
	RunAt       time.Time // when it is next due, or was last due
	CreatedAt   time.Time
	AttemptedAt time.Time // when the last attempt started; zero before the first
	FinishedAt  time.Time // when it completed, failed or was cancelled; zero before
	LeaseUntil  time.Time // while it runs, when its lease ends; zero otherwise
	LastError   string    // the error of the last failed attempt; empty when none
	// Trace is the trace context the job carries from the request that enqueued it (observe.TraceFrom
	// of Enqueue's ctx), as observe.ParseTraceparent reads it: the trace ID, the enqueuing request's
	// span as Parent, and the flags; the zero Trace when there was none. The tracestate is not
	// carried. Each attempt's ctx carries the same trace with a new span of its own, so
	// observe.TraceFrom in the handler and in an Observer has the shape of a request's trace (Span its
	// own, Parent the caller's).
	Trace observe.Trace
}

// record is the Record a row holds.
func (r jobRow) record() Record {
	out := Record{
		ID: r.ID, Kind: r.Kind, Queue: r.Queue, State: State(r.State), Args: []byte(r.Args), Priority: r.Priority,
		Attempt: r.Attempt, MaxAttempts: r.MaxAttempts, UniqueKey: r.UniqueKey.Or(""), LimitKey: r.LimitKey.Or(""),
		ScheduledAt: r.ScheduledAt, RunAt: r.RunAt, CreatedAt: r.CreatedAt,
		AttemptedAt: r.AttemptedAt.Or(time.Time{}), FinishedAt: r.FinishedAt.Or(time.Time{}), LeaseUntil: r.LeaseUntil.Or(time.Time{}),
		LastError: r.LastError.Or(""),
	}
	if t, ok := r.Trace.Get(); ok {
		out.Trace, _ = observe.ParseTraceparent(t)
	}
	return out
}

// Observer sees each attempt of a job: Start before the handler, End after the attempt has been
// recorded. It is how an application adds logs, metrics and traces, as a bites.Observer does for a
// request. The first Observer of Options.Observers is the outermost: its Start runs first and its
// End last.
type Observer interface {
	// Start is called with the attempt's ctx and the job as claimed (StateRunning, its Attempt
	// counted), and returns the ctx the handler runs with: the place to start a span. It must not
	// block.
	Start(ctx context.Context, job Record) context.Context
	// End is called with the ctx Start returned, the same job, and what the attempt came to.
	End(ctx context.Context, job Record, out Outcome)
}

// Outcome is what one attempt came to.
type Outcome struct {
	// State is the state the attempt left the job in: completed, available (a retry, a snooze or a
	// release), failed, cancelled when it was cancelled while it ran, or running when the outcome
	// could not be written. It is empty when the job was no longer this worker's (Lost) and could
	// not be read.
	State State
	// Err is what the handler returned, a panic as an error, or nil when it completed. Two returns of
	// Snooze are replaced by an error saying what happened: one after a committed Job.Complete,
	// which does not run the job again, and one whose write failed (it wraps the write's error).
	Err error
	// Panicked is true when the handler panicked.
	Panicked bool
	// Snoozed is true when the handler returned Snooze and the snooze was recorded.
	Snoozed bool
	// Released is true when the Worker was stopping and put the job back without counting the
	// attempt.
	Released bool
	// Lost is true when the job was no longer this worker's when the attempt ended (cancelled, or
	// its lease had run out and it was taken back), so nothing was recorded.
	Lost bool
	// Next is when the job is due again, for an attempt that left it available. It is the zero time,
	// and Snoozed and Released are false, when nothing was recorded (Lost, a failed write, or a job
	// the handler had completed itself).
	Next time.Time
	// Took is how long the handler ran, in real time.
	Took time.Duration
}

// Count is how many jobs of one queue are in one state.
type Count struct {
	Queue string
	State State
	Jobs  int
	// Due is how many of Jobs are due now, on the Queue's clock: for StateAvailable, the jobs a
	// claim may take, as against those waiting for their RunAt, a back-off or a snooze (Jobs - Due).
	// It is zero for every other state.
	Due int
	// OldestDue is the run time of the due job that has waited longest (for StateAvailable, the
	// earliest RunAt at or before the Queue's clock), so that now minus it is how far the queue is
	// behind. It is the zero time when no job is due, and for every other state.
	OldestDue time.Time
}

// countRow is a row of qCounts, whose oldest_due is NULL when no job is due.
type countRow struct {
	Queue     string
	State     State
	Jobs      int
	Due       int
	OldestDue bites.Opt[time.Time]
}

// Counts returns how many jobs each queue has in each state, and of the available ones how many are
// due and since when the oldest has waited, in one statement, the pairs with none left out, sorted by queue and state. It reads the whole table, so on a
// table of millions of completed jobs it takes as long as a scan of them; KeepCompleted is what
// keeps it short.
func (c *Queue) Counts(ctx context.Context) ([]Count, error) {
	rows, err := c.st.qCounts.All(ctx, c.db, c.now())
	if err != nil {
		return nil, fmt.Errorf("sqlite/jobs: counts: %w", err)
	}
	out := make([]Count, len(rows))
	for i, r := range rows {
		out[i] = Count{Queue: r.Queue, State: r.State, Jobs: r.Jobs, Due: r.Due, OldestDue: r.OldestDue.Or(time.Time{})}
	}
	return out, nil
}

// ListOptions select the jobs List returns. The zero value is the 100 newest jobs.
type ListOptions struct {
	// State, Queue and Kind, when not empty, keep only the jobs that have it.
	State State
	Queue string
	Kind  string
	// Before, when not the zero ID, keeps only the jobs enqueued before the job it names: give the
	// ID of the last job of a page for the next page.
	Before uuid.UUID
	// Limit is the most jobs returned. Zero means 100; at most 1000.
	Limit int
}

// List returns jobs, newest first, as ListOptions selects them.
func (c *Queue) List(ctx context.Context, o ListOptions) ([]Record, error) {
	if o.Limit < 0 || o.Limit > 1000 {
		return nil, fmt.Errorf("sqlite/jobs: list: Limit is %d: give 1 to 1000, or zero for 100", o.Limit)
	}
	if o.Limit == 0 {
		o.Limit = 100
	}
	mask := 0
	var args [5]any
	nargs := 0
	if o.State != "" {
		mask |= 8
		args[nargs] = string(o.State)
		nargs++
	}
	if o.Queue != "" {
		mask |= 4
		args[nargs] = o.Queue
		nargs++
	}
	if o.Kind != "" {
		mask |= 2
		args[nargs] = o.Kind
		nargs++
	}
	if o.Before != (uuid.UUID{}) {
		mask |= 1
		args[nargs] = o.Before.String()
		nargs++
	}
	args[nargs] = o.Limit
	nargs++
	rows, err := c.st.qList[mask].All(ctx, c.db, args[:nargs]...)
	if err != nil {
		return nil, fmt.Errorf("sqlite/jobs: list: %w", err)
	}
	out := make([]Record, len(rows))
	for i, r := range rows {
		out[i] = r.record()
	}
	return out, nil
}

// Get returns the job id names, or ErrNotFound.
func (c *Queue) Get(ctx context.Context, id uuid.UUID) (Record, error) {
	r, err := c.st.qGet.One(ctx, c.db, id)
	if errors.Is(err, sqlite.ErrNotFound) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("sqlite/jobs: get: %w", err)
	}
	return r.record(), nil
}

// Retry makes the job id names due now with a fresh set of attempts through db (the pool, or the
// caller's transaction so the retry commits with the caller's own domain writes, as Enqueue, Pause
// and Resume do): a failed or cancelled job runs again, a completed one runs once more, and an
// available one stops waiting for its time. Its last error is kept until an attempt replaces it.
// Through the pool it wakes this process's Worker; through a transaction it does not, since the
// commit is not known yet. It returns ErrNotFound, ErrRunning for a running job, a nil db error,
// and an error naming the key when the job has a unique key that another available or running job
// of its kind now holds.
func (c *Queue) Retry(ctx context.Context, db sqlite.DB, id uuid.UUID) error {
	if db == nil || nilPointer(db) {
		return fmt.Errorf("sqlite/jobs: retry %s: db is nil: give the transaction the retry belongs to, or the pool", id)
	}
	committed := c.committed(db)
	var notFound bool
	var queue string
	err := busyWhen(ctx, committed, func() error {
		notFound = false
		return sqlite.WithTx(ctx, db, sqlite.TxOptions{}, func(tx sqlite.Tx) (err error) {
			queue, err = c.st.qRetryJob.One(ctx, tx, id, c.now())
			if errors.Is(err, sqlite.ErrNotFound) {
				notFound = true
				return nil
			}
			return err
		})
	})
	var ce *sqlite.ConstraintError
	switch {
	case err == nil && !notFound:
		if committed {
			c.poke(queue)
		}
		return nil
	case errors.As(err, &ce) && ce.Kind == sqlite.KindUnique:
		return fmt.Errorf("sqlite/jobs: retry %s: another available or running job of its kind holds its unique key; cancel that one first, or let it finish", id)
	case err != nil:
		return fmt.Errorf("sqlite/jobs: retry %s: %w", id, err)
	}
	st, err := c.stateOf(ctx, db, id)
	if err != nil {
		return err
	}
	if st == StateRunning {
		return ErrRunning
	}
	return fmt.Errorf("sqlite/jobs: retry %s: the job is %s and was not changed; try again", id, st)
}

// Cancel makes the job id names cancelled through db (the pool, or the caller's transaction so the
// cancellation commits with the caller's own domain writes, as Enqueue, Pause and Resume do), so it
// never runs again: an available job at once; a running one is told through its ctx (cause ErrLost)
// at once when Cancel runs on the pool for a job in this process, and at its next Fence, Complete,
// Fail or heartbeat otherwise (through a transaction Cancel does not cancel the in-memory worker
// before commit, so a rollback leaves a running job untouched). Cancel is a write, so it waits for
// a handler's transaction that holds Job.Fence, Job.Complete or Job.Fail (it holds SQLite's write
// lock): a fenced write never commits after Cancel has returned, and Cancel returns ErrFinished
// when that transaction completed or failed the job. It returns ErrNotFound, a nil db error, and
// ErrFinished for a job that has already completed, failed or been cancelled.
func (c *Queue) Cancel(ctx context.Context, db sqlite.DB, id uuid.UUID) error {
	if db == nil || nilPointer(db) {
		return fmt.Errorf("sqlite/jobs: cancel %s: db is nil: give the transaction the cancel belongs to, or the pool", id)
	}
	committed := c.committed(db)
	var notFound bool
	err := busyWhen(ctx, committed, func() error {
		notFound = false
		return sqlite.WithTx(ctx, db, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
			_, err := c.st.qCancel.One(ctx, tx, id, c.now())
			if errors.Is(err, sqlite.ErrNotFound) {
				notFound = true
				return nil
			}
			return err
		})
	})
	if err == nil && !notFound {
		if committed {
			c.mu.Lock()
			r := c.run
			c.mu.Unlock()
			if r != nil {
				r.lose(id)
			}
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("sqlite/jobs: cancel %s: %w", id, err)
	}
	if _, err := c.stateOf(ctx, db, id); err != nil {
		return err
	}
	return ErrFinished
}

// stateOf is the state of the job id names, read through db, or ErrNotFound.
func (c *Queue) stateOf(ctx context.Context, db sqlite.DB, id uuid.UUID) (State, error) {
	st, err := c.st.qState.One(ctx, db, id)
	if errors.Is(err, sqlite.ErrNotFound) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("sqlite/jobs: %s: %w", id, err)
	}
	return State(st), nil
}

// Paused is a queue that is paused, from Pauses and PauseOf.
type Paused struct {
	// Queue is the queue's name.
	Queue string
	// Reason is what the last Pause was given: why the queue waits, for whoever reads the operator
	// page.
	Reason string
	// Since is when the queue was first paused, on the Queue's clock, to the millisecond; a Pause of
	// a queue paused already replaces Reason and keeps Since.
	Since time.Time
}

// Pause stops the Worker from claiming jobs of queue until Resume, and records why, through db: the
// pool, or the caller's transaction (begun with pool.BeginTx or sqlite.WithTx), so that the pause commits
// with what the caller writes beside it, as Enqueue's does. It reports whether the queue was paused
// already, in which case reason replaces the reason recorded and the pause keeps its time (Since):
// the last Pause says why the queue waits, so an operator's Pause replaces an automatic one. A
// caller that must not replace a reason reads it first with PauseOf in the same transaction.
//
// Once the pause has committed (when Pause returns, through the pool) no claim of the queue takes a
// job: Pause is a write, so it waits for the claim that holds the write lock, and a claim waits for
// it. Through a transaction, which holds the write lock from its BEGIN IMMEDIATE until it ends, the
// claims wait for it and take nothing once it has committed; one that rolls back leaves the queue as
// it was. Jobs already running go on to their end, Enqueue still stores jobs on the queue, and they
// wait. The pause is in the database, so it holds across a restart. Pause is a read and a write in
// one sqlite.WithTx on db (a savepoint in the caller's transaction), so wasPaused is the state it
// replaced.
//
// It returns an error for a queue that is not one of Options.Queues, an empty reason, a nil db, a db
// sqlite.WithTx cannot begin on, and an error of the database. Through the pool, whose statements
// commit as they run, a pause it makes is logged at Warn with the reason, and a reason it replaces
// at Warn with both. Through anything else, which it takes as the caller's transaction, it logs
// nothing, since the commit is not known when Pause returns: the caller logs or audits the pause
// once it commits.
func (c *Queue) Pause(ctx context.Context, db sqlite.DB, queue, reason string) (wasPaused bool, err error) {
	if _, ok := c.opt.Queues[queue]; !ok {
		return false, fmt.Errorf("sqlite/jobs: Pause(%q): not one of Options.Queues (%s)", queue, strings.Join(c.queues, ", "))
	}
	if strings.TrimSpace(reason) == "" {
		return false, fmt.Errorf("sqlite/jobs: Pause(%q): the reason is empty: say why the queue waits (\"the mail provider's quota is spent\"), for whoever reads the operator page", queue)
	}
	if db == nil || nilPointer(db) {
		return false, fmt.Errorf("sqlite/jobs: Pause(%q): db is nil: give the transaction the pause belongs to, or the pool", queue)
	}
	var old Paused
	committed := c.committed(db)
	err = busyWhen(ctx, committed, func() error {
		return sqlite.WithTx(ctx, db, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
			var err error
			if old, wasPaused, err = c.pauseOf(ctx, tx, queue); err != nil {
				return err
			}
			_, err = c.st.qPause.Exec(ctx, tx, queue, c.now(), clean(reason))
			return err
		})
	})
	if err != nil {
		return false, fmt.Errorf("sqlite/jobs: Pause(%q): %w", queue, schemaBehind(err))
	}
	switch {
	case !c.committed(db):
	case !wasPaused:
		c.log().Warn("sqlite/jobs: the queue is paused; its jobs are not claimed until Resume", "queue", queue, "reason", reason)
	case old.Reason != clean(reason):
		c.log().Warn("sqlite/jobs: the queue was paused already; its reason is replaced and its pause keeps its time", "queue", queue, "reason", reason, "replaced", old.Reason, "since", old.Since)
	}
	return wasPaused, nil
}

// PauseOf reports whether queue is paused, and if so why and since when, through db. Read it in the
// caller's transaction before a Pause or a Resume that depends on it (a probe that resumes only its
// own automatic pause, never an operator's). SQLite has no row lock, and PauseOf takes none: a
// read-write transaction of pool.BeginTx or sqlite.WithTx begins IMMEDIATE and holds the database's one
// write lock from its BEGIN until it ends, so what PauseOf read in it holds against every other
// Pause, Resume and claim, of this process and of every other on the file, a queue that has no row
// yet included. Keep that transaction short, since every writer waits for it.
//
// Through the pool the read is a statement of its own, so the answer is only a read: use Pauses for
// an operator page. When the queue is not paused, Paused is the zero Paused and paused is false.
// It returns an error for a queue that is not one of Options.Queues, a nil db, and an error of the
// database.
func (c *Queue) PauseOf(ctx context.Context, db sqlite.DB, queue string) (p Paused, paused bool, err error) {
	if _, ok := c.opt.Queues[queue]; !ok {
		return Paused{}, false, fmt.Errorf("sqlite/jobs: PauseOf(%q): not one of Options.Queues (%s)", queue, strings.Join(c.queues, ", "))
	}
	if db == nil || nilPointer(db) {
		return Paused{}, false, fmt.Errorf("sqlite/jobs: PauseOf(%q): db is nil: give the transaction the read belongs to, or the pool", queue)
	}
	p, paused, err = c.pauseOf(ctx, db, queue)
	if err != nil {
		return Paused{}, false, fmt.Errorf("sqlite/jobs: PauseOf(%q): %w", queue, schemaBehind(err))
	}
	return p, paused, nil
}

func (c *Queue) pauseOf(ctx context.Context, db sqlite.DB, queue string) (Paused, bool, error) {
	p, err := c.st.qPauseOf.One(ctx, db, queue)
	if errors.Is(err, sqlite.ErrNotFound) {
		return Paused{}, false, nil
	}
	if err != nil {
		return Paused{}, false, err
	}
	return p, true, nil
}

// Resume lets the Worker claim the jobs of queue again, through db: the pool, or the caller's
// transaction, so that the resume commits with what the caller writes beside it. Resuming a queue
// that is not paused changes nothing. Through the pool it wakes this process's Worker at once;
// through a transaction it does not, since the Worker cannot tell when it commits, and the Worker
// claims at its next poll. No claim sees the queue resumed before the resume has committed: a
// claim's transaction waits for the write lock the resume's holds. A Resume that depends on why
// the queue is paused reads it first with PauseOf in the same transaction.
//
// It returns an error for a queue that is not one of Options.Queues, a nil db, and an error of the
// database. Through the pool a resume is logged at Info; through the caller's transaction it is
// not, as Pause's is not, and the caller logs it once it commits.
func (c *Queue) Resume(ctx context.Context, db sqlite.DB, queue string) error {
	if _, ok := c.opt.Queues[queue]; !ok {
		return fmt.Errorf("sqlite/jobs: Resume(%q): not one of Options.Queues (%s)", queue, strings.Join(c.queues, ", "))
	}
	if db == nil || nilPointer(db) {
		return fmt.Errorf("sqlite/jobs: Resume(%q): db is nil: give the transaction the resume belongs to, or the pool", queue)
	}
	committed := c.committed(db)
	var n int64
	err := busyWhen(ctx, committed, func() error {
		var err error
		n, err = c.st.qResume.Exec(ctx, db, queue)
		return err
	})
	if err != nil {
		return fmt.Errorf("sqlite/jobs: Resume(%q): %w", queue, err)
	}
	if n == 0 || !committed {
		return nil
	}
	c.log().Info("sqlite/jobs: the queue is resumed", "queue", queue)
	c.poke(queue)
	return nil
}

// Pauses lists the paused queues, by name, through db (the pool for an operator page beside
// Counts, or the caller's transaction, which sees its own uncommitted Pause and Resume). A decision
// on one queue's pause reads it with PauseOf. It returns an error for a nil db and an error of the
// database.
func (c *Queue) Pauses(ctx context.Context, db sqlite.DB) ([]Paused, error) {
	if db == nil || nilPointer(db) {
		return nil, errors.New("sqlite/jobs: Pauses: db is nil: give the pool, or the transaction to read in")
	}
	out, err := c.st.qPauses.All(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("sqlite/jobs: pauses: %w", schemaBehind(err))
	}
	return out, nil
}
