package jobs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
// and what an Observer sees.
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
	// LimitKey is the key the job's running is limited by (EnqueueOptions.LimitKey);
	// empty when none.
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
	// own, Parent the caller's), which is what the otel module reads.
	Trace observe.Trace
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
	// Released is true when the Service was stopping and put the job back without counting the
	// attempt.
	Released bool
	// Lost is true when the job was no longer this worker's when the attempt ended (cancelled, or
	// its lease had run out and another worker took it), so nothing was recorded.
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
	// Due is how many of Jobs are due now, on the database's time: for StateAvailable, the jobs a
	// claim may take, as against those waiting for their RunAt, a back-off or a snooze (Jobs - Due).
	// It is zero for every other state.
	Due int
	// OldestDue is the run time of the due job that has waited longest (for StateAvailable, the
	// earliest RunAt at or before the database's now), so that now minus it is how far the queue is
	// behind. It is the zero time when no job is due, and for every other state.
	OldestDue time.Time
}

// Counts returns how many jobs each queue has in each state, and of the available ones how many are
// due and since when the oldest has waited, in one statement, the pairs with none left out, sorted by queue and state. It reads the whole table, so on a
// table of millions of completed jobs it takes as long as a scan of them; KeepCompleted is what
// keeps it short.
func (c *Queue) Counts(ctx context.Context) ([]Count, error) {
	rows, err := c.db.Query(ctx, c.q.counts, c.at())
	if err != nil {
		return nil, fmt.Errorf("pg/jobs: counts: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Count, error) {
		var n Count
		var st string
		var oldest *time.Time
		err := r.Scan(&n.Queue, &st, &n.Jobs, &n.Due, &oldest)
		n.State = State(st)
		if oldest != nil {
			n.OldestDue = *oldest
		}
		return n, err
	})
	if err != nil {
		return nil, fmt.Errorf("pg/jobs: counts: %w", err)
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
		return nil, fmt.Errorf("pg/jobs: list: Limit is %d: give 1 to 1000, or zero for 100", o.Limit)
	}
	if o.Limit == 0 {
		o.Limit = 100
	}
	var where []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if o.State != "" {
		add("state = $%d", string(o.State))
	}
	if o.Queue != "" {
		add("queue = $%d", o.Queue)
	}
	if o.Kind != "" {
		add("kind = $%d", o.Kind)
	}
	if o.Before != (uuid.UUID{}) {
		add("id < $%d", [16]byte(o.Before))
	}
	sql := strings.TrimSuffix(c.q.get, " WHERE id = $1")
	if len(where) > 0 {
		sql += " WHERE " + strings.Join(where, " AND ")
	}
	args = append(args, o.Limit)
	sql += fmt.Sprintf(" ORDER BY id DESC LIMIT $%d", len(args))
	rows, err := c.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("pg/jobs: list: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Record, error) { return scanRecord(r) })
	if err != nil {
		return nil, fmt.Errorf("pg/jobs: list: %w", err)
	}
	return out, nil
}

// Get returns the job id names, or ErrNotFound.
func (c *Queue) Get(ctx context.Context, id uuid.UUID) (Record, error) {
	r, err := scanRecord(c.db.QueryRow(ctx, c.q.get, [16]byte(id)))
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("pg/jobs: get: %w", err)
	}
	return r, nil
}

// Retry makes the job id names due now with a fresh set of attempts through q (the pool, or the
// caller's transaction so the retry commits with the caller's own domain writes, as Enqueue, Pause
// and Resume do): a failed or cancelled job runs again, a completed one runs once more, and an
// available one stops waiting for its time. Its last error is kept until an attempt replaces it.
// With Options.Notify the wake-up runs through q, so Postgres delivers it when q's transaction
// commits and never for a rollback; one a closed Broker refused is logged, and a poll finds the job.
// It returns ErrNotFound, ErrRunning for a running job, a nil q error, and an error when the job has
// a unique key that another available or running job of its kind now holds. After any of these a
// transaction can go on: the retry runs in a savepoint of it, as Pause does.
func (c *Queue) Retry(ctx context.Context, q Querier, id uuid.UUID) error {
	if q == nil || nilPointer(q) {
		return fmt.Errorf("pg/jobs: retry %s: q is nil: give the transaction the retry belongs to, or the pool", id)
	}
	var queue string
	retry := func(q Querier) error {
		return q.QueryRow(ctx, c.q.retryJob, [16]byte(id), c.at()).Scan(&queue)
	}
	var err error
	if inTransaction(c.db, q) {
		// A savepoint, so that the refusal of a held unique key does not abort the transaction.
		err = atomically(ctx, q, retry)
	} else {
		err = retry(q)
	}
	var pe *pgconn.PgError
	switch {
	case err == nil:
		return c.wake(ctx, q, queue)
	case errors.As(err, &pe) && pe.Code == "23505":
		return fmt.Errorf("pg/jobs: retry %s: another available or running job of its kind holds its unique key; cancel that one first, or let it finish", id)
	case !errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("pg/jobs: retry %s: %w", id, err)
	}
	st, err := c.stateOf(ctx, q, id)
	if err != nil {
		return err
	}
	if st == StateRunning {
		return ErrRunning
	}
	return fmt.Errorf("pg/jobs: retry %s: the job is %s and was not changed; try again", id, st)
}

// Cancel makes the job id names cancelled through q (the pool, or the caller's transaction so the
// cancellation commits with the caller's own domain writes, as Enqueue, Pause and Resume do), so it
// never runs again: an available job at once; a running one is told through its ctx (cause ErrLost)
// at once when Cancel runs on the pool for a job on this instance, and at its next Fence, Complete,
// Fail or heartbeat otherwise (through a transaction Cancel does not cancel the in-memory worker
// before commit, so a rollback leaves a running job untouched). A handler's transaction that holds
// Job.Fence, Job.Complete or Job.Fail is waited for, so a fenced write never commits after Cancel
// has returned: Cancel returns once that transaction ends, and ErrFinished if it completed or
// failed the job. It returns ErrNotFound, a nil q error, and ErrFinished for a job that has already
// completed, failed or been cancelled.
func (c *Queue) Cancel(ctx context.Context, q Querier, id uuid.UUID) error {
	if q == nil || nilPointer(q) {
		return fmt.Errorf("pg/jobs: cancel %s: q is nil: give the transaction the cancel belongs to, or the pool", id)
	}
	var ok bool
	err := q.QueryRow(ctx, c.q.cancel, [16]byte(id), c.at()).Scan(&ok)
	if err == nil {
		if !inTransaction(c.db, q) {
			c.mu.Lock()
			r := c.run
			c.mu.Unlock()
			if r != nil {
				r.lose(id)
			}
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("pg/jobs: cancel %s: %w", id, err)
	}
	if _, err := c.stateOf(ctx, q, id); err != nil {
		return err
	}
	return ErrFinished
}

// stateOf is the state of the job id names, read through q, or ErrNotFound.
func (c *Queue) stateOf(ctx context.Context, q Querier, id uuid.UUID) (State, error) {
	var st string
	err := q.QueryRow(ctx, c.q.state, [16]byte(id)).Scan(&st)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("pg/jobs: %s: %w", id, err)
	}
	return State(st), nil
}

// scanRecord reads the columns of the queries' cols list, and into more those a query returns after
// them.
func scanRecord(row pgx.Row, more ...any) (Record, error) {
	var r Record
	var id [16]byte
	var state string
	var key, lastErr, trace, ckey *string
	var attempted, finished, lease *time.Time
	err := row.Scan(append([]any{&id, &r.Kind, &r.Queue, &state, &r.Args, &r.Priority, &r.Attempt, &r.MaxAttempts, &key,
		&r.ScheduledAt, &r.RunAt, &r.CreatedAt, &attempted, &finished, &lease, &lastErr, &trace, &ckey}, more...)...)
	if err != nil {
		return Record{}, err
	}
	r.ID, r.State = uuid.UUID(id), State(state)
	if key != nil {
		r.UniqueKey = *key
	}
	if ckey != nil {
		r.LimitKey = *ckey
	}
	if lastErr != nil {
		r.LastError = *lastErr
	}
	if trace != nil {
		r.Trace, _ = observe.ParseTraceparent(*trace)
	}
	for _, p := range []struct {
		src *time.Time
		dst *time.Time
	}{{attempted, &r.AttemptedAt}, {finished, &r.FinishedAt}, {lease, &r.LeaseUntil}} {
		if p.src != nil {
			*p.dst = *p.src
		}
	}
	return r, nil
}

// Paused is a queue that is paused, from Pauses and PauseOf.
type Paused struct {
	// Queue is the queue's name.
	Queue string
	// Reason is what the last Pause was given: why the queue waits, for whoever reads the operator
	// page.
	Reason string
	// Since is when the queue was paused, on the database's time (Options.Clock's when it is
	// given); a Pause of a queue paused already replaces Reason and keeps Since.
	Since time.Time
}

// Pause stops every instance from claiming jobs of queue until Resume, and records why, through q:
// the pool, or the caller's transaction, so that the pause commits with what the caller writes
// beside it (a pg.Tx, a wrapper), as Enqueue's does. It reports whether the queue was paused
// already, in which case reason replaces the reason recorded and the pause keeps its time (Since):
// the last Pause says why the queue waits, so an operator's Pause replaces an automatic one. A
// caller that must not replace a reason reads it first with PauseOf in the same transaction.
//
// Once the pause has committed (when Pause returns, through the pool) no instance claims a job of the
// queue: a claim that began before it waits for it and then claims nothing, and Pause waits for the
// claims already under way. Through a transaction, the claims of the queue wait from Pause until the
// transaction ends, and claim nothing once it has committed; one that rolls back leaves the queue
// as it was. Keep that transaction short. Jobs already running go on to their end, Enqueue still
// stores jobs on the queue, and they wait. Pause is two statements, PauseOf's lock and the write,
// in a transaction begun on q (a savepoint when q is a transaction), so wasPaused is the state it
// replaced.
//
// It returns an error for a queue that is not one of Options.Queues, an empty reason, a nil q, and an
// error of the database. Through the Queue's own DB, a *pg.Pool or a *pgx.Conn, whose statements
// commit as they run, a pause it makes is logged at Warn with the reason, and a reason it replaces
// at Warn with both. Through anything else, which it takes as the caller's transaction, it logs
// nothing, since the commit is not known when Pause returns: the caller logs or audits the pause
// once it commits.
func (c *Queue) Pause(ctx context.Context, q Querier, queue, reason string) (wasPaused bool, err error) {
	if _, ok := c.opt.Queues[queue]; !ok {
		return false, fmt.Errorf("pg/jobs: Pause(%q): not one of Options.Queues (%s)", queue, strings.Join(c.queues, ", "))
	}
	if strings.TrimSpace(reason) == "" {
		return false, fmt.Errorf("pg/jobs: Pause(%q): the reason is empty: say why the queue waits (\"the mail provider's quota is spent\"), for whoever reads the operator page", queue)
	}
	if q == nil || nilPointer(q) {
		return false, fmt.Errorf("pg/jobs: Pause(%q): q is nil: give the transaction the pause belongs to, or the pool", queue)
	}
	var old Paused
	err = atomically(ctx, q, func(tx Querier) error {
		var err error
		if old, wasPaused, err = c.pauseOf(ctx, tx, queue); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, c.q.pause, queue, c.at(), clean(reason))
		return err
	})
	if err != nil {
		return false, fmt.Errorf("pg/jobs: Pause(%q): %w", queue, err)
	}
	switch {
	case inTransaction(c.db, q):
	case !wasPaused:
		c.log().Warn("pg/jobs: the queue is paused; no instance claims its jobs until Resume", "table", c.table, "queue", queue, "reason", reason)
	case old.Reason != clean(reason):
		c.log().Warn("pg/jobs: the queue was paused already; its reason is replaced and its pause keeps its time", "table", c.table, "queue", queue, "reason", reason, "replaced", old.Reason, "since", old.Since)
	}
	return wasPaused, nil
}

// PauseOf reports whether queue is paused, and if so why and since when, through q, and locks the
// queue's row so that what it read holds until q's transaction ends. Read it in the caller's
// transaction before a Pause or a Resume that depends on it (a probe that resumes only its own
// automatic pause, never an operator's): the row's lock (FOR UPDATE) waits for a Pause, a Resume or
// a PauseOf that holds it, and holds off every other one, and the claims of the queue, until the
// transaction commits or rolls back. A queue that has no row yet (no instance has claimed it and
// none paused it) gets one, not paused, which holds off another Pause in the same way, so a
// read of "not paused" holds too. Keep that transaction short, since the queue's claims wait for it.
//
// Through the pool the lock ends with the statement, so the answer is only a read: use Pauses for
// an operator page. When the queue is not paused, Paused is the zero Paused and paused is false.
// It returns an error for a queue that is not one of Options.Queues, a nil q, and an error of the
// database, which, under REPEATABLE READ, may be a serialization failure to retry the
// transaction on.
func (c *Queue) PauseOf(ctx context.Context, q Querier, queue string) (p Paused, paused bool, err error) {
	if _, ok := c.opt.Queues[queue]; !ok {
		return Paused{}, false, fmt.Errorf("pg/jobs: PauseOf(%q): not one of Options.Queues (%s)", queue, strings.Join(c.queues, ", "))
	}
	if q == nil || nilPointer(q) {
		return Paused{}, false, fmt.Errorf("pg/jobs: PauseOf(%q): q is nil: give the transaction the read belongs to, or the pool", queue)
	}
	p, paused, err = c.pauseOf(ctx, q, queue)
	if err != nil {
		return Paused{}, false, fmt.Errorf("pg/jobs: PauseOf(%q): %w", queue, err)
	}
	return p, paused, nil
}

// pauseOf reads the queue's row FOR UPDATE, and inserts it when there is none. An insert that meets
// a row another transaction made after this statement's snapshot reads it again: the row is never
// deleted, so the second read finds it.
func (c *Queue) pauseOf(ctx context.Context, q Querier, queue string) (Paused, bool, error) {
	for range 2 {
		var since *time.Time
		var reason *string
		err := q.QueryRow(ctx, c.q.pauseOf, queue).Scan(&since, &reason)
		if err == nil {
			if since == nil {
				return Paused{}, false, nil
			}
			return Paused{Queue: queue, Reason: *reason, Since: *since}, true, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Paused{}, false, err
		}
		tag, err := q.Exec(ctx, c.q.makeQueue, queue)
		if err != nil {
			return Paused{}, false, err
		}
		if tag.RowsAffected() == 1 {
			return Paused{}, false, nil
		}
	}
	return Paused{}, false, errors.New("the queue's row was made by another transaction and is not visible to this one's snapshot; retry the transaction")
}

// atomically runs fn in one transaction begun on q: a transaction of its own on a pool or a
// connection, a savepoint in the caller's transaction. A q that cannot begin one runs fn as it is.
func atomically(ctx context.Context, q Querier, fn func(Querier) error) error {
	b, ok := q.(interface {
		Begin(context.Context) (pgx.Tx, error)
	})
	if !ok {
		return fn(q)
	}
	return pgx.BeginFunc(ctx, b, func(tx pgx.Tx) error { return fn(tx) })
}

// Resume lets the instances claim the jobs of queue again, through q: the pool, or the caller's
// transaction, so that the resume commits with what the caller writes beside it. Resuming a queue
// that is not paused changes nothing. With Options.Notify it wakes the workers through q, so the
// wake-up is delivered when q's transaction commits and never for one that rolls back; without it
// they claim at their next poll. Either way no claim sees the queue resumed before the resume has
// committed: a claim reads the queue's row FOR SHARE, which waits for the transaction that holds it.
// A Resume that depends on why the queue is paused reads it first with PauseOf in the same
// transaction.
//
// It returns an error for a queue that is not one of Options.Queues, a nil q, an error of the
// database, and in a transaction a failed wake-up: roll it back then. A wake-up a closed Broker
// refused is logged, and the workers claim at their next poll. Through the Queue's own DB, a
// *pg.Pool or a *pgx.Conn, a resume is logged at Info; through the caller's transaction it is not,
// as Pause's is not, and the caller logs it once it commits.
func (c *Queue) Resume(ctx context.Context, q Querier, queue string) error {
	if _, ok := c.opt.Queues[queue]; !ok {
		return fmt.Errorf("pg/jobs: Resume(%q): not one of Options.Queues (%s)", queue, strings.Join(c.queues, ", "))
	}
	if q == nil || nilPointer(q) {
		return fmt.Errorf("pg/jobs: Resume(%q): q is nil: give the transaction the resume belongs to, or the pool", queue)
	}
	var resumed bool
	err := q.QueryRow(ctx, c.q.resume, queue).Scan(&resumed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("pg/jobs: Resume(%q): %w", queue, err)
	}
	if !inTransaction(c.db, q) {
		c.log().Info("pg/jobs: the queue is resumed", "table", c.table, "queue", queue)
	}
	return c.wake(ctx, q, queue)
}

// Pauses lists the paused queues, by name, through q (the pool for an operator page beside Counts,
// or the caller's transaction, which sees its own uncommitted Pause and Resume). It takes no lock:
// a decision on one queue's pause reads it with PauseOf. It returns an error for a nil q and an
// error of the database.
func (c *Queue) Pauses(ctx context.Context, q Querier) ([]Paused, error) {
	if q == nil || nilPointer(q) {
		return nil, errors.New("pg/jobs: Pauses: q is nil: give the pool, or the transaction to read in")
	}
	var queues, reasons []string
	var since []time.Time
	if err := q.QueryRow(ctx, c.q.pauses).Scan(&queues, &since, &reasons); err != nil {
		return nil, fmt.Errorf("pg/jobs: pauses: %w", err)
	}
	out := make([]Paused, len(queues))
	for i := range queues {
		out[i] = Paused{Queue: queues[i], Reason: reasons[i], Since: since[i]}
	}
	return out, nil
}
