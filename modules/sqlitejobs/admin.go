package sqlitejobs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/sqlite"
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
	// Trace is the trace context the job carries from the request that enqueued it (bites.TraceFrom
	// of Enqueue's ctx), as bites.ParseTraceparent reads it: the trace ID, the enqueuing request's
	// span as Parent, and the flags; the zero Trace when there was none. The tracestate is not
	// carried. Each attempt's ctx carries the same trace with a new span of its own, so
	// bites.TraceFrom in the handler and in an Observer has the shape of a request's trace (Span its
	// own, Parent the caller's).
	Trace bites.Trace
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
		out.Trace, _ = bites.ParseTraceparent(t)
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
	// release), failed, or cancelled when it was cancelled while it ran. It is empty when the job
	// was no longer this worker's (Lost) and could not be read.
	State State
	// Err is what the handler returned, a panic as an error, or nil when it completed.
	Err error
	// Panicked is true when the handler panicked.
	Panicked bool
	// Snoozed is true when the handler returned Snooze.
	Snoozed bool
	// Released is true when the Worker was stopping and put the job back without counting the
	// attempt.
	Released bool
	// Lost is true when the job was no longer this worker's when the attempt ended (cancelled, or
	// its lease had run out and it was taken back), so nothing was recorded.
	Lost bool
	// Next is when the job is due again, for an attempt that left it available.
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
}

// Counts returns how many jobs each queue has in each state, and of the available ones how many are
// due, the pairs with none left out, sorted by queue and state. It reads the whole table, so on a
// table of millions of completed jobs it takes as long as a scan of them; KeepCompleted is what
// keeps it short.
func (c *Queue) Counts(ctx context.Context) ([]Count, error) {
	out, err := st.qCounts.All(ctx, c.db, c.now())
	if err != nil {
		return nil, fmt.Errorf("sqlitejobs: counts: %w", err)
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
		return nil, fmt.Errorf("sqlitejobs: list: Limit is %d: give 1 to 1000, or zero for 100", o.Limit)
	}
	if o.Limit == 0 {
		o.Limit = 100
	}
	before := ""
	if o.Before != (uuid.UUID{}) {
		before = o.Before.String()
	}
	rows, err := st.qList.All(ctx, c.db, string(o.State), o.Queue, o.Kind, before, o.Limit)
	if err != nil {
		return nil, fmt.Errorf("sqlitejobs: list: %w", err)
	}
	out := make([]Record, len(rows))
	for i, r := range rows {
		out[i] = r.record()
	}
	return out, nil
}

// Get returns the job id names, or ErrNotFound.
func (c *Queue) Get(ctx context.Context, id uuid.UUID) (Record, error) {
	r, err := st.qGet.One(ctx, c.db, id)
	if errors.Is(err, sqlite.ErrNotFound) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("sqlitejobs: get: %w", err)
	}
	return r.record(), nil
}

// Retry makes the job id names due now with a fresh set of attempts: a failed or cancelled job runs
// again, a completed one runs once more, and an available one stops waiting for its time. Its last
// error is kept until an attempt replaces it. It wakes this process's Worker. It returns
// ErrNotFound, ErrRunning for a running job, and an error naming the key when the job has a unique
// key that another available or running job of its kind now holds.
func (c *Queue) Retry(ctx context.Context, id uuid.UUID) error {
	_, err := st.qRetryJob.One(ctx, c.db, id, c.now())
	var ce *sqlite.ConstraintError
	switch {
	case err == nil:
		c.poke()
		return nil
	case errors.As(err, &ce) && ce.Kind == sqlite.KindUnique:
		return fmt.Errorf("sqlitejobs: retry %s: another available or running job of its kind holds its unique key; cancel that one first, or let it finish", id)
	case !errors.Is(err, sqlite.ErrNotFound):
		return fmt.Errorf("sqlitejobs: retry %s: %w", id, err)
	}
	st, err := c.stateOf(ctx, id)
	if err != nil {
		return err
	}
	if st == StateRunning {
		return ErrRunning
	}
	return fmt.Errorf("sqlitejobs: retry %s: the job is %s and was not changed; try again", id, st)
}

// Cancel makes the job id names cancelled, so it never runs again: an available job at once; a
// running one is told through its ctx (cause ErrLost) at once when this process runs it, and at
// its next heartbeat when another process on the file does, and what its handler returns
// afterwards is not recorded. Cancel is a write, so it waits for a handler's transaction that holds
// Job.Fence or Job.Complete (it holds SQLite's write lock): a fenced write never commits after
// Cancel has returned, and Cancel returns ErrFinished when that transaction completed the job. A
// transaction open past the pool's busy timeout makes Cancel return sqlite.ErrContention, a 503. It
// returns ErrNotFound, and ErrFinished for a job that has already completed, failed or been
// cancelled.
func (c *Queue) Cancel(ctx context.Context, id uuid.UUID) error {
	_, err := st.qCancel.One(ctx, c.db, id, c.now())
	if err == nil {
		c.mu.Lock()
		r := c.run
		c.mu.Unlock()
		if r != nil {
			r.lose(id)
		}
		return nil
	}
	if !errors.Is(err, sqlite.ErrNotFound) {
		return fmt.Errorf("sqlitejobs: cancel %s: %w", id, err)
	}
	if _, err := c.stateOf(ctx, id); err != nil {
		return err
	}
	return ErrFinished
}

// stateOf is the state of the job id names, or ErrNotFound.
func (c *Queue) stateOf(ctx context.Context, id uuid.UUID) (State, error) {
	st, err := st.qState.One(ctx, c.db, id)
	if errors.Is(err, sqlite.ErrNotFound) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("sqlitejobs: %s: %w", id, err)
	}
	return State(st), nil
}

// Paused is a queue an operator paused, from Pauses.
type Paused struct {
	// Queue is the queue's name.
	Queue string
	// Reason is what Pause was given: why the queue waits, for whoever reads the operator page.
	Reason string
	// Since is when the queue was first paused, on the Queue's clock, to the millisecond; pausing it
	// again keeps it.
	Since time.Time
}

// Pause stops the Worker from claiming jobs of queue until Resume, and records why, through db: the
// pool, or the caller's transaction (begun with pool.BeginTx), so that the pause commits with what
// the caller writes beside it, as Enqueue's does. It reports whether the queue was paused already,
// in which case nothing changes: its reason and its time stay those of the Pause that paused it, and
// reason is not recorded.
//
// Once the pause has committed (when Pause returns, through the pool) no claim of the queue takes a
// job: Pause is a write, so it waits for the claim that holds the write lock, and a claim waits for
// it. Through a transaction, which holds the write lock from Pause until it ends, the claims wait
// for it and take nothing once it has committed; one that rolls back leaves the queue as it was.
// Jobs already running go on to their end, Enqueue still stores jobs on the queue, and they wait.
// The pause is in the database, so it holds across a restart.
//
// It returns an error for a queue that is not one of Options.Queues, an empty reason, a nil db, and
// an error of the database. A pause it makes is logged at Warn with the reason; the log line is
// written when the statement has run, before a transaction commits.
func (c *Queue) Pause(ctx context.Context, db sqlite.DB, queue, reason string) (wasPaused bool, err error) {
	if _, ok := c.opt.Queues[queue]; !ok {
		return false, fmt.Errorf("sqlitejobs: Pause(%q): not one of Options.Queues (%s)", queue, strings.Join(c.queues, ", "))
	}
	if strings.TrimSpace(reason) == "" {
		return false, fmt.Errorf("sqlitejobs: Pause(%q): the reason is empty: say why the queue waits (\"the mail provider's quota is spent\"), for whoever reads the operator page", queue)
	}
	if db == nil || nilPointer(db) {
		return false, fmt.Errorf("sqlitejobs: Pause(%q): db is nil: give the transaction the pause belongs to, or the pool", queue)
	}
	_, err = st.qPause.One(ctx, db, queue, c.now(), clean(reason))
	if errors.Is(err, sqlite.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("sqlitejobs: Pause(%q): %w", queue, err)
	}
	c.log().Warn("sqlitejobs: the queue is paused; its jobs are not claimed until Resume", "queue", queue, "reason", reason, "in_transaction", !c.committed(db))
	return false, nil
}

// Resume lets the Worker claim the jobs of queue again, through db: the pool, or the caller's
// transaction, so that the resume commits with what the caller writes beside it. Resuming a queue
// that is not paused changes nothing. Through the pool it wakes this process's Worker at once;
// through a transaction it does not, since the Worker cannot tell when it commits, and the Worker
// claims at its next poll. No claim sees the queue resumed before the resume has committed: a
// claim's transaction waits for the write lock the resume's holds.
//
// It returns an error for a queue that is not one of Options.Queues, a nil db, and an error of the
// database. It is logged at Info.
func (c *Queue) Resume(ctx context.Context, db sqlite.DB, queue string) error {
	if _, ok := c.opt.Queues[queue]; !ok {
		return fmt.Errorf("sqlitejobs: Resume(%q): not one of Options.Queues (%s)", queue, strings.Join(c.queues, ", "))
	}
	if db == nil || nilPointer(db) {
		return fmt.Errorf("sqlitejobs: Resume(%q): db is nil: give the transaction the resume belongs to, or the pool", queue)
	}
	n, err := st.qResume.Exec(ctx, db, queue)
	if err != nil {
		return fmt.Errorf("sqlitejobs: Resume(%q): %w", queue, err)
	}
	if n == 0 {
		return nil
	}
	c.log().Info("sqlitejobs: the queue is resumed", "queue", queue, "in_transaction", !c.committed(db))
	if c.committed(db) {
		c.poke()
	}
	return nil
}

// Pauses lists the paused queues, by name, for an operator page beside Counts.
func (c *Queue) Pauses(ctx context.Context) ([]Paused, error) {
	out, err := st.qPauses.All(ctx, c.db)
	if err != nil {
		return nil, fmt.Errorf("sqlitejobs: pauses: %w", schemaBehind(err))
	}
	return out, nil
}
