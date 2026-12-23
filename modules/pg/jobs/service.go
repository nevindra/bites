package jobs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/observe"
	"github.com/nevindra/bites/realtime"
)

// Worker is the Component that runs the jobs of a Queue, and the schedules of its kinds (Kind.Every
// and Kind.Cron), on this instance. Make one with Queue.Worker and give it to app.Manage after the
// Queue, which brings its tables: a process that only enqueues (the web role of an application, a
// migration tool) registers the kinds and does not give Manage the Worker, so it runs no job and no
// schedule. The zero value is not usable.
//
// Its Check refuses tables behind the Queue's Migrations. Its Run claims the due jobs of each queue
// up to its number of workers, as soon as a notification says one was committed and at least every
// PollEvery; extends the lease of each running job every third of Lease; and every PollEvery takes
// back the jobs whose lease ran out, enqueues the periodic jobs whose period has come, and once a
// minute deletes the jobs past KeepCompleted and KeepFailed. Registration is closed once Run has
// started. When the app stops Run's context, which it does after it has drained, Run stops
// claiming, waits up to Options.StopWait for the running jobs to return, then cancels the jobs
// still running (cause ErrStopping), waits up to one second more, and puts back each job whose
// handler returned, without counting the attempt, so another instance takes it at once. A handler
// that ignores its ctx keeps its job until the lease runs out, and Run logs its id. The
// Options.OnFailed calls of the jobs it took back are waited for in the same StopWait. Unlike a
// bites.Service, Run keeps claiming until the app's drain is over, not until it starts: a job
// claimed during the drain runs, or is put back, as any other.
type Worker struct {
	c *Queue
}

// Worker returns the Worker of the Queue: the Component that claims and runs its jobs. Managing the
// Queue alone runs nothing. The Queue serves one running Worker at a time, so give Manage one.
func (c *Queue) Worker() *Worker { return &Worker{c: c} }

// ComponentName is how the log and the errors of the app call the Worker: "pgjobs worker" for the default
// table, "pgjobs/<table> worker" for another.
func (w *Worker) ComponentName() string { return w.c.ComponentName() + " worker" }

// Check refuses tables behind the Queue's Migrations (or missing tables and columns when
// Options.ExternalSchema is true): the Worker cannot claim from tables that were never made. The
// error says to give the Queue to app.Manage beside the pool and before the Worker.
func (w *Worker) Check(ctx context.Context) error {
	w.c.worked.Store(true)
	if err := w.c.checkVersion(ctx); err != nil {
		if w.c.opt.ExternalSchema {
			return err
		}
		return fmt.Errorf("%w; the Worker works on the tables of its Queue: give the Queue to app.Manage, before the Worker", err)
	}
	return nil
}

// Run starts the claiming, the heartbeat, the housekeeping and the schedules, and returns, with
// nil, once ctx has ended and the running jobs have been waited for, put back or abandoned to their
// lease (see Worker). It returns an error at once when the Queue already has a running Worker.
func (w *Worker) Run(ctx context.Context) error {
	r, err := w.c.start(ctx)
	if err != nil {
		return err
	}
	<-ctx.Done()
	err = r.stop(w.c.opt.StopWait)
	w.c.mu.Lock()
	w.c.run = nil
	w.c.mu.Unlock()
	return err
}

const maxFailWorkers = 8

// readyAfter is how long after its start the Worker gives the Notifier to be Ready before it says
// that it is not.
const readyAfter = 5 * time.Second

type failedEvent struct {
	rec Record
	err error
}

// runner is a started Worker.
type runner struct {
	c      *Queue
	life   context.Context         // the Worker's life: Run's ctx, cancelled by the app when it stops
	vals   context.Context         // the life's values (the app's logger and clock), never cancelled
	base   context.Context         // the jobs' parent: cancelled only when stop gives up waiting
	cancel context.CancelCauseFunc // cancels base
	kinds  []string

	crons      []*schedule
	cronCancel context.CancelFunc
	cronsDone  sync.WaitGroup
	wake       chan struct{}
	leaving    chan struct{}
	leaveOnce  sync.Once
	loops      sync.WaitGroup // the claim loop and the housekeeping loop
	hbStop     chan struct{}
	hbDone     chan struct{}
	unsub      func()
	readyCheck timer // says once that the Notifier is not Ready, nil without one that can tell

	failMu      sync.Mutex
	failQueue   []failedEvent
	failWorkers int
	failWG      sync.WaitGroup
	telling     map[uuid.UUID]bool // the jobs whose OnFailed a failWorker is in

	mu       sync.Mutex
	held     map[uuid.UUID]*held
	active   int
	allDone  chan struct{}   // closed when active drops to 0 during stop
	free     map[string]int  // the workers of each queue not running a job
	more     map[string]bool // the last claim of the queue took all it asked for
	dirty    map[string]bool // queues specifically woken since the last claim pass
	dirtyAll bool            // wake every queue on the next claim pass
}

// held is a job this instance runs.
type held struct {
	claim  [16]byte
	until  time.Time // the end of its lease as last written
	cancel context.CancelCauseFunc
	timer  timer // cancels ctx with ErrLost promptly when until is reached
}

func (h *held) armLocked(c *Queue, until time.Time) {
	h.until = until
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
	d := until.Sub(c.now())
	if d <= 0 {
		h.cancel(ErrLost)
		return
	}
	cancel := h.cancel
	h.timer = c.afterFunc(d, func() { cancel(ErrLost) })
}

func (h *held) stopTimerLocked() {
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
}

func (c *Queue) start(life context.Context) (*runner, error) {
	if c.opt.Log == nil {
		c.appLog.Store(bites.Logger(life))
	}
	c.mu.Lock()
	if c.run != nil {
		c.mu.Unlock()
		return nil, errors.New("pg/jobs: the Worker is already running: give Manage one Worker per Queue")
	}
	c.started = true
	r := &runner{
		c: c, life: life, vals: context.WithoutCancel(life), kinds: c.kindNamesLocked(), crons: slices.Clone(c.crons),
		wake: make(chan struct{}, 1), leaving: make(chan struct{}), hbStop: make(chan struct{}), hbDone: make(chan struct{}),
		held: map[uuid.UUID]*held{}, telling: map[uuid.UUID]bool{}, free: map[string]int{}, more: map[string]bool{}, dirty: map[string]bool{}, dirtyAll: true,
	}
	r.base, r.cancel = context.WithCancelCause(r.vals)
	for q, n := range c.opt.Queues {
		r.free[q] = n
	}
	var shortEvery []*schedule
	for _, s := range c.schedules {
		if s.interval > 0 && s.interval < c.opt.PollEvery {
			shortEvery = append(shortEvery, s)
		}
	}
	slices.SortFunc(shortEvery, func(a, b *schedule) int { return strings.Compare(a.name, b.name) })
	c.run = r
	c.mu.Unlock()
	for _, s := range shortEvery {
		c.log().Warn("pg/jobs: periodic Every schedule interval is shorter than Options.PollEvery; the schedule runs at most once per PollEvery unless woken",
			"table", c.table, "schedule", s.name, "kind", s.k.name, "interval", s.interval, "poll", c.opt.PollEvery)
	}
	cronCtx, cronCancel := context.WithCancel(life)
	r.cronCancel = cronCancel
	for _, s := range r.crons {
		r.startCron(cronCtx, s)
	}
	if c.opt.Notify != nil {
		r.unsub = c.opt.Notify.Subscribe(c.topic, realtime.Subscriber{
			Deliver: func(payload []byte) { r.pokeQueue(string(payload)) },
			Gap:     r.poke,
			Fail:    r.notifyFailed,
		})
		if b, ok := c.opt.Notify.(bites.Readier); ok {
			r.readyCheck = c.afterFunc(readyAfter, func() {
				if !b.Ready() && !r.isLeaving() {
					c.log().Warn("pg/jobs: the broker of Options.Notify is not ready, so this instance hears no wake-up and finds new jobs by polling only, within PollEvery; give the broker to app.Manage, before the Worker, or read its own log for why it cannot connect", "broker", b.ComponentName(), "after", readyAfter, "poll", c.opt.PollEvery)
				}
			})
		}
	}
	r.loops.Add(2)
	go r.claimLoop()
	go r.houseLoop()
	go r.heartbeatLoop()
	queues := make([]string, 0, len(c.queues))
	for _, q := range c.queues {
		queues = append(queues, fmt.Sprintf("%s=%d", q, c.opt.Queues[q]))
	}
	c.log().Info("pg/jobs: working", "table", c.table, "queues", strings.Join(queues, ","), "kinds", strings.Join(r.kinds, ","),
		"notify", c.opt.Notify != nil, "poll", c.opt.PollEvery, "lease", c.opt.Lease)
	return r, nil
}

// poke wakes the claim loop for all queues; a wake already pending is enough.
func (r *runner) poke() {
	r.mu.Lock()
	r.dirtyAll = true
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// pokeQueue wakes the claim loop for queue q alone when q is one of this Worker's queues.
// An empty q wakes all queues.
func (r *runner) pokeQueue(q string) {
	if q == "" {
		r.poke()
		return
	}
	r.mu.Lock()
	if _, ok := r.free[q]; !ok {
		r.mu.Unlock()
		return
	}
	r.dirty[q] = true
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// notifyFailed is the Notifier's word that it ended the subscription for good (Fail). The Service
// does not stop: the workers poll every PollEvery, which finds every due job, only later than a
// notification would. It says so at Error, once, where an operator reads it.
func (r *runner) notifyFailed(err error) {
	r.c.log().Error("pg/jobs: the notification subscription ended for good, so the workers of this instance find new jobs by polling only, within PollEvery; restart the instance or fix the broker", "poll", r.c.opt.PollEvery, "err", err)
}

// leave stops the claiming and the wake-ups; the running jobs go on.
func (r *runner) leave() {
	r.leaveOnce.Do(func() {
		close(r.leaving)
		if r.unsub != nil {
			r.unsub()
		}
		if r.readyCheck != nil {
			r.readyCheck.Stop()
		}
	})
}

func (r *runner) isLeaving() bool {
	select {
	case <-r.leaving:
		return true
	default:
		return false
	}
}

// startCron arms the first timer of s synchronously before start returns (on Options.Clock when
// set) and launches its loop.
func (r *runner) startCron(ctx context.Context, s *schedule) {
	now := r.c.now().UTC()
	first, ok := s.cron.next(now, s.loc)
	if !ok {
		r.c.log().Error("pg/jobs: a schedule has no further time to run at and is not scheduled", "schedule", s.name, "spec", s.specText, "zone", s.loc.String())
		return
	}
	fired := make(chan struct{}, 1)
	arm := func(d time.Duration) timer {
		return r.c.afterFunc(max(d, 0), func() {
			select {
			case fired <- struct{}{}:
			default:
			}
		})
	}
	t := arm(first.Sub(now))
	r.cronsDone.Add(1)
	go func() {
		defer r.cronsDone.Done()
		due := first
		for {
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-fired:
			}
			cctx, cancel := context.WithTimeout(ctx, writeWait)
			_, err := r.c.claimPeriod(cctx, s, due)
			cancel()
			if err != nil {
				if ctx.Err() == nil {
					r.c.log().Warn("pg/jobs: enqueueing a cron job failed; trying again at the next poll", "schedule", s.name, "err", err)
				}
			} else {
				r.c.mu.Lock()
				s.cronLoaded = true
				if due.After(s.last) {
					s.last = due
				}
				r.c.mu.Unlock()
			}
			now := r.c.now().UTC()
			from := now
			if from.Before(due) {
				from = due
			}
			next, ok := s.cron.next(from, s.loc)
			if !ok {
				return
			}
			due = next
			t = arm(due.Sub(now))
		}
	}()
}

// dispatchFailed queues a terminal failure callback off houseLoop with bounded worker concurrency.
func (r *runner) dispatchFailed(rec Record, err error) {
	if r.c.opt.OnFailed == nil {
		return
	}
	r.failMu.Lock()
	r.failQueue = append(r.failQueue, failedEvent{rec: rec, err: err})
	if r.failWorkers < maxFailWorkers {
		r.failWorkers++
		r.failWG.Add(1)
		go r.failWorker()
	}
	r.failMu.Unlock()
}

func (r *runner) failWorker() {
	defer r.failWG.Done()
	var ev failedEvent
	telling := false
	told := func() {
		r.failMu.Lock()
		delete(r.telling, ev.rec.ID)
		r.failMu.Unlock()
		telling = false
	}
	defer func() {
		if telling { // OnFailed ended this goroutine with runtime.Goexit: another goes on with the rest
			told()
			r.failWG.Add(1)
			go r.failWorker()
		}
	}()
	for {
		r.failMu.Lock()
		if len(r.failQueue) == 0 {
			r.failWorkers--
			r.failMu.Unlock()
			return
		}
		ev = r.failQueue[0]
		r.failQueue[0] = failedEvent{}
		r.failQueue = r.failQueue[1:]
		if len(r.failQueue) == 0 {
			r.failQueue = nil
		}
		r.telling[ev.rec.ID] = true
		r.failMu.Unlock()
		telling = true
		r.c.notifyFailed(r.vals, ev.rec, ev.err)
		told()
	}
}

// awaitTold waits until OnFailed has returned for every job a rescue failed, or until deadline: then
// no further call begins, and the jobs left are logged, since they are failed in the table and no
// rescue finds them again.
func (r *runner) awaitTold(deadline time.Time) {
	told := make(chan struct{})
	go func() { r.failWG.Wait(); close(told) }()
	t := time.NewTimer(time.Until(deadline))
	defer t.Stop()
	select {
	case <-told:
		return
	case <-t.C:
	}
	var untold, telling []string
	r.failMu.Lock()
	for _, ev := range r.failQueue {
		untold = append(untold, ev.rec.ID.String())
	}
	r.failQueue = nil
	for id := range r.telling {
		telling = append(telling, id.String())
	}
	r.failMu.Unlock()
	if len(untold) > 0 {
		r.c.log().Warn("pg/jobs: stopping: StopWait ended before OnFailed was called for these jobs, which a rescue failed for good, and it will not be: settle what they stand for from Queue.List", "jobs", len(untold), "ids", strings.Join(untold, ","))
	}
	if len(telling) > 0 {
		r.c.log().Warn("pg/jobs: stopping: StopWait ended before OnFailed returned for these jobs, which a rescue failed for good; it is not waited for", "jobs", len(telling), "ids", strings.Join(telling, ","))
	}
}

func (r *runner) stop(wait time.Duration) error {
	r.leave()
	r.cronCancel()
	r.loops.Wait()
	deadline := time.Now().Add(wait)
	r.mu.Lock()
	var done chan struct{}
	if r.active > 0 {
		done = make(chan struct{})
		r.allDone = done
	}
	r.mu.Unlock()
	finished := done == nil
	if !finished {
		t := time.NewTimer(wait)
		select {
		case <-done:
			finished = true
		case <-t.C:
		}
		t.Stop()
	}
	if !finished {
		r.mu.Lock()
		n := len(r.held)
		r.mu.Unlock()
		r.c.log().Info("pg/jobs: stopping: cancelling the jobs still running so they can be put back", "running", n, "stopWait", wait)
		r.cancel(ErrStopping)
		ct := time.NewTimer(cancelWait)
		select {
		case <-done:
		case <-ct.C:
			r.mu.Lock()
			r.allDone = nil
			for id, h := range r.held {
				h.stopTimerLocked()
				r.c.log().Warn("pg/jobs: a job did not return after its ctx was cancelled at shutdown; it is left to its lease and runs again once that has run out", "id", id.String(), "lease", r.c.opt.Lease)
			}
			r.mu.Unlock()
		}
		ct.Stop()
	}
	r.awaitTold(deadline)
	close(r.hbStop)
	<-r.hbDone
	r.cancel(ErrStopping)
	r.cronsDone.Wait()
	return nil
}

// ticker sends on the returned channel every d on the Queue's clock, until stop is called.
func (c *Queue) ticker(d time.Duration) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	var mu sync.Mutex
	stopped := false
	var t timer
	var fire func()
	fire = func() {
		select {
		case ch <- struct{}{}:
		default:
		}
		mu.Lock()
		if !stopped {
			t = c.afterFunc(d, fire)
		}
		mu.Unlock()
	}
	mu.Lock()
	t = c.afterFunc(d, fire)
	mu.Unlock()
	return ch, func() {
		mu.Lock()
		stopped = true
		t.Stop()
		mu.Unlock()
	}
}

func (r *runner) claimLoop() {
	defer r.loops.Done()
	tick, stop := r.c.ticker(r.c.opt.PollEvery)
	defer stop()
	full := true
	for {
		if full {
			r.mu.Lock()
			r.dirtyAll = false
			clear(r.dirty)
			r.mu.Unlock()
			r.claimAll()
		} else {
			r.claimDirty()
		}
		select {
		case <-r.leaving:
			return
		case <-r.life.Done():
			return
		case <-tick:
			full = true
		case <-r.wake:
			full = false
		}
	}
}

// claimDirty claims only the queues woken since the last pass, or all queues when dirtyAll is set.
func (r *runner) claimDirty() {
	r.mu.Lock()
	if r.dirtyAll {
		r.dirtyAll = false
		clear(r.dirty)
		r.mu.Unlock()
		r.claimAll()
		return
	}
	if len(r.dirty) == 0 {
		r.mu.Unlock()
		return
	}
	var qs []string
	for _, q := range r.c.queues {
		if r.dirty[q] {
			qs = append(qs, q)
			delete(r.dirty, q)
		}
	}
	r.mu.Unlock()
	for _, q := range qs {
		for r.claimOnce(q) {
		}
	}
}

// claimAll claims, in each queue with a free worker, as many due jobs as it has free workers, and
// starts them.
func (r *runner) claimAll() {
	for _, q := range r.c.queues {
		for r.claimOnce(q) {
		}
	}
}

// claimOnce claims from q once, at most as many due jobs as it has free workers, and starts them.
// again is true when the claim came short and took a job with a limit key: a limited claim ranks
// only the first due jobs in its order, so the jobs of one key can fill them and hide other keys'
// jobs, which the next claim, with that key at its limit, sees.
func (r *runner) claimOnce(q string) (again bool) {
	if r.isLeaving() || r.life.Err() != nil {
		return false
	}
	r.mu.Lock()
	n := min(r.free[q], maxBatch)
	r.mu.Unlock()
	if n <= 0 {
		return false
	}
	// Not the life's ctx: a claim cut off after Postgres ran it would leave its jobs to the
	// lease. It is bounded instead.
	ctx, cancel := context.WithTimeout(r.vals, writeWait)
	recs, claim, err := r.c.claim(ctx, q, n, r.kinds, nil)
	cancel()
	if err != nil {
		r.c.log().Warn("pg/jobs: claiming jobs failed; trying again at the next poll", "queue", q, "err", err)
		return false
	}
	r.mu.Lock()
	r.more[q] = len(recs) == n
	r.mu.Unlock()
	keyed := false
	for _, rec := range recs {
		keyed = keyed || rec.LimitKey != ""
		r.begin(rec, claim)
	}
	r.mu.Lock()
	free := r.free[q]
	r.mu.Unlock()
	if len(recs) == 0 || len(recs) == n {
		return len(recs) == maxBatch && free > 0
	}
	// Came short: a limited claim, by a prefix one key filled; a plain one, by the jobs of a limited
	// kind that moved from q, which it passed over and the next claim takes under the lock.
	limited, _, here := r.c.limitedKinds(q, r.kinds)
	return keyed || (len(limited) > 0 && !here)
}

// limitedKinds is those of kinds that are limited per key, each with its MaxRunningPerKey, and
// whether one of them is queue's. A kind counts whichever queue is its own: a queue it moved from
// still holds the jobs stored before.
func (c *Queue) limitedKinds(queue string, kinds []string) (limited []string, most []int32, here bool) {
	limited, most = []string{}, []int32{}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, name := range kinds {
		if k := c.kinds[name]; k != nil && k.maxPerKey > 0 {
			limited = append(limited, name)
			most = append(most, int32(k.maxPerKey))
			here = here || k.queue == queue
		}
	}
	return limited, most, here
}

// claimed is a job a claim took.
type claimed struct {
	Record
	until time.Time // when its lease ends on this instance's clock, never later than the one written
}

// begin runs one claimed job on its own goroutine.
func (r *runner) begin(rec claimed, claim [16]byte) {
	k := r.c.kindOf(rec.Kind)
	ctx, cancel := context.WithCancelCause(r.base)
	h := &held{claim: claim, cancel: cancel}
	r.mu.Lock()
	h.armLocked(r.c, rec.until)
	r.held[rec.ID] = h
	r.active++
	r.free[rec.Queue]--
	r.mu.Unlock()
	go func() {
		// Deferred, so that a handler that ends the goroutine (runtime.Goexit) frees its worker too.
		defer r.ended(rec.Record, cancel)
		r.c.attempt(ctx, r.base, k, rec.Record, claim)
	}()
}

// ended frees the worker that ran rec, whose attempt has been recorded.
func (r *runner) ended(rec Record, cancel context.CancelCauseFunc) {
	cancel(nil)
	r.mu.Lock()
	if cur := r.held[rec.ID]; cur != nil {
		cur.stopTimerLocked()
		delete(r.held, rec.ID)
	}
	r.free[rec.Queue]++
	r.active--
	if r.active == 0 && r.allDone != nil {
		close(r.allDone)
		r.allDone = nil
	}
	// A job with a limit key frees its key's place, so a job that waited for it can be claimed.
	more := r.more[rec.Queue] || rec.LimitKey != ""
	r.mu.Unlock()
	if more {
		r.pokeQueue(rec.Queue)
	}
}

// lose cancels the job id names with ErrLost when this instance runs it.
func (r *runner) lose(id uuid.UUID) {
	r.mu.Lock()
	h := r.held[id]
	r.mu.Unlock()
	if h != nil {
		h.cancel(ErrLost)
	}
}

func (r *runner) heartbeatLoop() {
	defer close(r.hbDone)
	tick, stop := r.c.ticker(r.c.opt.Lease / 3)
	defer stop()
	for {
		select {
		case <-r.hbStop:
			return
		case <-tick:
		}
		r.beat()
	}
}

// beat extends the lease of every job this instance runs, in one statement that waits for no row. A
// job whose row no longer carries its claim (cancelled, or taken after its lease ran out) is
// cancelled with ErrLost, and so is one whose lease has run out while the statement failed. A job
// whose row another transaction holds is passed over, neither kept nor lost: its lease is as it
// was, the next beat tries again, and only that job is cancelled if its lease runs out first.
func (r *runner) beat() {
	r.mu.Lock()
	ids := make([][16]byte, 0, len(r.held))
	claims := make([][16]byte, 0, len(r.held))
	for id, h := range r.held {
		ids = append(ids, [16]byte(id))
		claims = append(claims, h.claim)
	}
	r.mu.Unlock()
	if len(ids) == 0 {
		return
	}
	// The lease is written on the database's time; until is its end as this instance counts it, on
	// its own clock from before the statement, so never later than the database's.
	now := r.c.now()
	until := now.Add(r.c.opt.Lease)
	ctx, cancel := context.WithTimeout(r.vals, r.c.opt.Lease/3)
	defer cancel()
	rows, err := r.c.db.Query(ctx, r.c.q.heartbeat, r.c.at(), ids, claims, micros(r.c.opt.Lease))
	ours := map[uuid.UUID]bool{} // the jobs whose row carries their claim, and whether each was extended
	if err == nil {
		var id [16]byte
		var extended bool
		_, err = pgx.ForEachRow(rows, []any{&id, &extended}, func() error {
			ours[id] = extended
			return nil
		})
	}
	var lost []*held
	r.mu.Lock()
	if err != nil {
		// Read again: the statement may have waited up to a third of the lease before it failed.
		failed := r.c.now()
		for id, h := range r.held {
			if !h.until.After(failed) {
				h.stopTimerLocked()
				lost = append(lost, h)
				r.c.log().Warn("pg/jobs: the heartbeat failed and the job's lease has run out, so another worker may take it; its ctx is cancelled", "id", id.String(), "err", err)
			}
		}
	} else {
		for _, id := range ids {
			h := r.held[uuid.UUID(id)]
			if h == nil {
				continue
			}
			extended, mine := ours[id]
			switch {
			case extended:
				h.armLocked(r.c, until)
			case !mine:
				h.stopTimerLocked()
				lost = append(lost, h)
			case h.until.Sub(now) < r.c.opt.Lease/2:
				// Passed over twice in a row: a transaction that ends a job is shorter than that.
				r.c.log().Warn("pg/jobs: another transaction holds the job's row (a Cancel or a Job.Complete not committed, a psql session), so the heartbeat cannot extend its lease; commit it or roll it back before the lease runs out, or the job's ctx is cancelled", "id", uuid.UUID(id).String(), "left", h.until.Sub(now))
			}
		}
	}
	r.mu.Unlock()
	if err != nil {
		r.c.log().Warn("pg/jobs: the heartbeat failed; trying again in a third of the lease", "jobs", len(ids), "err", err)
	}
	for _, h := range lost {
		h.cancel(ErrLost)
	}
}

func (r *runner) houseLoop() {
	defer r.loops.Done()
	tick, stop := r.c.ticker(r.c.opt.PollEvery)
	defer stop()
	nextPrune := r.c.now()
	for {
		if r.isLeaving() || r.life.Err() != nil {
			return
		}
		// Not the life's ctx, as in claimOnce: a rescue cut off after Postgres ran it would leave the
		// jobs it failed without their OnFailed. It ends after the batch under way instead.
		ctx, cancel := context.WithTimeout(r.vals, writeWait)
		_, err := r.c.rescue(ctx, r.life, r.dispatchFailed)
		cancel()
		if err != nil && r.life.Err() == nil {
			r.c.log().Warn("pg/jobs: taking back the jobs whose lease ran out failed; trying again at the next poll", "err", err)
		}
		ctx, cancel = context.WithTimeout(r.life, writeWait)
		if !r.isLeaving() && r.life.Err() == nil {
			if err := r.c.enqueuePeriodic(ctx); err != nil && r.life.Err() == nil {
				r.c.log().Warn("pg/jobs: enqueueing a periodic job failed; trying again at the next poll", "err", err)
			}
		}
		if !r.isLeaving() && r.life.Err() == nil {
			if now := r.c.now(); !now.Before(nextPrune) {
				nextPrune = now.Add(pruneEvery)
				if _, err := r.c.Prune(ctx); err != nil && r.life.Err() == nil {
					r.c.log().Warn("pg/jobs: deleting the old jobs failed; trying again in a minute", "err", err)
				}
			}
		}
		cancel()
		select {
		case <-r.leaving:
			return
		case <-r.life.Done():
			return
		case <-tick:
		}
	}
}

// claim takes up to n due jobs of queue whose kind is one of kinds and none of skip, for a lease,
// under one claim token.
func (c *Queue) claim(ctx context.Context, queue string, n int, kinds []string, skip [][16]byte) ([]claimed, [16]byte, error) {
	token := [16]byte(newID(c.now()))
	lease := micros(c.opt.Lease)
	if len(kinds) == 0 {
		return nil, token, nil
	}
	if skip == nil {
		skip = [][16]byte{}
	}
	if !c.queuesMade.Load() {
		if _, err := c.db.Exec(ctx, c.q.ensureQueues, c.queues); err != nil {
			return nil, token, fmt.Errorf("make the rows of the queues: %w", err)
		}
		c.queuesMade.Store(true)
	}
	limited, most, here := c.limitedKinds(queue, kinds)
	// take runs a claim statement. The lease this instance counts on is what the statement says is
	// left of it from when it began, counted on this instance's clock from before it was sent: it
	// ends no later than the one the database wrote, whatever the clocks' skew, and the time the
	// statement waited for a lock is not taken off it.
	take := func(q interface {
		Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	}, sql string, more ...any) ([]claimed, error) {
		sent, at := c.now(), c.at()
		if at != nil {
			sent = *at
		}
		rows, err := q.Query(ctx, sql, append([]any{at, lease, token, queue, kinds, n, skip}, more...)...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (claimed, error) {
			var left int64
			rec, err := scanRecord(row, &left)
			return claimed{Record: rec, until: sent.Add(time.Duration(left) * time.Microsecond)}, err
		})
	}
	if !here {
		// Only a claim under the lock below counts a key, and a queue that is no limited kind's own
		// holds their jobs only from before the kind moved. So the claim that takes no lock goes
		// first and leaves those jobs, and the lock is taken once it finds no other.
		recs, err := take(c.db, c.q.claim, limited)
		if err != nil || len(limited) == 0 || len(recs) > 0 {
			return recs, token, err
		}
	}
	// The lock first, in its own statement, so the claim's snapshot is taken after the claim before
	// it has committed (specs/pgjobs-limit).
	var recs []claimed
	err := pgx.BeginFunc(ctx, c.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, c.q.claimLock, "bites/pgjobs/claim/"+c.table+"/"+queue); err != nil {
			return err
		}
		// take reads the clocks here, under the lock, so a lease does not count from before the wait
		// for it.
		var err error
		recs, err = take(tx, c.q.claimLimited, limited, most)
		return err
	})
	return recs, token, err
}

// attempt runs one claimed job with the handler of k and records what came of it. ctx is the job's
// own (Cancel and a lost lease cancel it); stopping is done when the caller stops waiting for it,
// which makes a failed attempt a release.
func (c *Queue) attempt(ctx, stopping context.Context, k *kind, rec Record, claim [16]byte) (out Outcome) {
	jctx, cancel := c.withTimeout(ctx, k.timeout)
	defer cancel()
	cur := jctx
	if rec.Trace.ID != (observe.TraceID{}) {
		// The attempt is a span of the trace that enqueued it: TraceFrom(ctx) in the handler and in
		// an Observer is a child of the request's span, as a request's own Trace is of its caller's.
		cur = observe.ContextWithTrace(cur, observe.Trace{ID: rec.Trace.ID, Span: rec.Trace.Parent, Flags: rec.Trace.Flags}.Child())
	}
	ends := make([]context.Context, len(c.opt.Observers))
	for i, ob := range c.opt.Observers {
		cur = c.observeStart(ob, cur, rec)
		ends[i] = cur
	}
	began := time.Now()
	own := &owned{c: c, claim: claim}
	returned := c.watch(k, rec)
	end := func(err error, panicked bool) {
		took := time.Since(began)
		returned()
		if err != nil {
			err = c.readable(rec, err)
		}
		if err != nil && errors.Is(context.Cause(jctx), context.DeadlineExceeded) && ctx.Err() == nil {
			err = fmt.Errorf("the attempt ran past its timeout of %v: %w", k.timeout, err)
		}
		out = c.record(stopping, k, rec, own, err)
		out.Panicked, out.Took = panicked, took
		for i := len(c.opt.Observers) - 1; i >= 0; i-- {
			c.observeEnd(c.opt.Observers[i], ends[i], rec, out)
		}
	}
	exited := true
	defer func() {
		if exited {
			c.log().Error("pg/jobs: a job's handler ended its goroutine with runtime.Goexit (a t.FailNow or t.Skip in a test does): the attempt failed; return an error instead", "id", rec.ID.String(), "kind", rec.Kind, "attempt", rec.Attempt)
			end(errGoexit, false)
		}
	}()
	err, panicked := c.call(cur, k, rec, own)
	exited = false
	end(err, panicked)
	return out
}

// errGoexit is the error of an attempt whose handler did not return.
var errGoexit = errors.New("the handler ended its goroutine with runtime.Goexit and returned nothing")

// overrunAfter is how long past its Timeout an attempt may run, for the handler to see its ctx end
// and return, before it is logged, and overrunEvery how often it is logged again.
const (
	overrunAfter = 5 * time.Second
	overrunEvery = time.Minute
)

// watch logs an attempt of rec that goes on past its timeout, until stop is called: Go cannot stop a
// handler that ignores its ctx, and one holds its worker and its job with nothing else to show it.
func (c *Queue) watch(k *kind, rec Record) (stop func()) {
	began, after := c.now(), k.timeout+overrunAfter
	if after < k.timeout {
		after = k.timeout // a Timeout so long that it has no later time
	}
	var mu sync.Mutex
	var t timer
	stopped := false
	var say func()
	say = func() {
		mu.Lock()
		defer mu.Unlock()
		if stopped {
			return
		}
		c.log().Error("pg/jobs: a job's handler is still running past its Timeout, so it ignores its ctx; it holds its worker and its job until it returns, since Go cannot stop it: return once ctx.Done() is closed", "id", rec.ID.String(), "kind", rec.Kind, "queue", rec.Queue, "attempt", rec.Attempt, "timeout", k.timeout, "running", c.now().Sub(began).Round(time.Second))
		t = c.afterFunc(overrunEvery, say)
	}
	mu.Lock()
	t = c.afterFunc(after, say)
	mu.Unlock()
	return func() {
		mu.Lock()
		stopped = true
		t.Stop()
		mu.Unlock()
	}
}

// withTimeout is ctx cancelled after d on the Queue's clock, with context.DeadlineExceeded as its
// cause.
func (c *Queue) withTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if c.clk == nil {
		return context.WithTimeout(ctx, d)
	}
	cctx, cancel := context.WithCancelCause(ctx)
	t := c.afterFunc(d, func() { cancel(context.DeadlineExceeded) })
	return cctx, func() { t.Stop(); cancel(context.Canceled) }
}

// call runs the handler, a panic recovered into an error and logged with its stack.
func (c *Queue) call(ctx context.Context, k *kind, rec Record, own *owned) (err error, panicked bool) {
	defer func() {
		if v := recover(); v != nil {
			c.log().Error("pg/jobs: panic in a job's handler", "id", rec.ID.String(), "kind", rec.Kind, "attempt", rec.Attempt, "panic", v, "stack", string(debug.Stack()))
			err, panicked = fmt.Errorf("panic: %v", v), true
		}
	}()
	return k.run(ctx, rec, own), false
}

// readable is err when its text and its chain can be read, and an error that can stand for it when
// they cannot: the Error, Unwrap and As methods of what a handler returned are the
// application's code, and the attempt is recorded, logged and observed outside the recover that
// protects the handler. A nil *T returned as an error is the usual one that panics. What stands for
// err keeps its text when that can be read, names its type when it cannot, and still fails the job
// at once, or snoozes it, when err holds a Fail or a Snooze.
func (c *Queue) readable(rec Record, err error) error {
	var fl *failError
	var snz *snoozeError
	var text string
	// One at a time, so that a walk that panics does not hide what the other finds.
	inChain := cmp.Or(recovered(func() { errors.As(err, &snz) }), recovered(func() { errors.As(err, &fl) }))
	inText := recovered(func() { text = err.Error() })
	if inChain == nil && inText == nil {
		return err
	}
	of := err
	if inText != nil {
		if fl != nil && fl.err != nil {
			of = fl.err
		}
		text = fmt.Sprintf("%T (its Error method panicked)", of)
	}
	c.log().Error("pg/jobs: a handler's error panicked when it was read; a nil pointer returned as an error is not a nil error: return nil itself", "id", rec.ID.String(), "kind", rec.Kind, "attempt", rec.Attempt, "type", fmt.Sprintf("%T", of), "panic", cmp.Or(inText, inChain))
	switch {
	case snz != nil:
		return snz
	case fl != nil:
		return Fail(errors.New(text))
	}
	return errors.New(text)
}

// recovered runs f and is what f panicked with, nil when it did not.
func recovered(f func()) (v any) {
	defer func() { v = recover() }()
	f()
	return nil
}

// backoff is how long the kind's Backoff says to wait after rec's attempt, and DefaultBackoff's
// wait, logged, when it panics: Registration tried the kind's own attempts, and an enqueue may give
// a job more.
func (c *Queue) backoff(k *kind, rec Record) (d time.Duration) {
	defer func() {
		if v := recover(); v != nil {
			d = DefaultBackoff(rec.Attempt)
			c.log().Error("pg/jobs: panic in KindOptions.Backoff; the job waits the time of DefaultBackoff", "id", rec.ID.String(), "kind", rec.Kind, "attempt", rec.Attempt, "wait", d, "panic", v, "stack", string(debug.Stack()))
		}
	}()
	return max(k.backoff(rec.Attempt), 0)
}

func (c *Queue) observeStart(ob Observer, ctx context.Context, rec Record) (out context.Context) {
	defer func() {
		if v := recover(); v != nil {
			c.log().Error("pg/jobs: panic in an Observer's Start; the job runs without it", "observer", fmt.Sprintf("%T", ob), "panic", v)
			out = ctx
		}
	}()
	if out = ob.Start(ctx, rec); out == nil {
		out = ctx
	}
	return out
}

func (c *Queue) observeEnd(ob Observer, ctx context.Context, rec Record, o Outcome) {
	defer func() {
		if v := recover(); v != nil {
			c.log().Error("pg/jobs: panic in an Observer's End", "observer", fmt.Sprintf("%T", ob), "panic", v)
		}
	}()
	ob.End(ctx, rec, o)
}

// notifyFailed invokes Options.OnFailed with a fresh bounded context carrying the job's trace,
// recovering any panic so domain reconciliation cannot crash the worker or interrupt rescue.
func (c *Queue) notifyFailed(parent context.Context, rec Record, err error) {
	if c.opt.OnFailed == nil {
		return
	}
	fctx, cancel := context.WithTimeout(context.WithoutCancel(parent), writeWait)
	defer cancel()
	if rec.Trace.ID != (observe.TraceID{}) {
		fctx = observe.ContextWithTrace(fctx, observe.Trace{ID: rec.Trace.ID, Span: rec.Trace.Parent, Flags: rec.Trace.Flags}.Child())
	}
	returned := false
	defer func() {
		if v := recover(); v != nil {
			c.log().Error("pg/jobs: panic in Options.OnFailed", "id", rec.ID.String(), "kind", rec.Kind, "attempt", rec.Attempt, "panic", v, "stack", string(debug.Stack()))
		} else if !returned {
			c.log().Error("pg/jobs: Options.OnFailed ended its goroutine with runtime.Goexit (a t.FailNow or t.Skip in a test does): return instead", "id", rec.ID.String(), "kind", rec.Kind, "attempt", rec.Attempt)
		}
	}()
	c.opt.OnFailed(fctx, rec, err)
	returned = true
}

// record writes what an attempt came to, guarded by its claim, so a worker that lost the job
// writes nothing.
func (c *Queue) record(stopping context.Context, k *kind, rec Record, own *owned, err error) Outcome {
	claim := own.claim
	ctx, cancel := context.WithTimeout(context.WithoutCancel(stopping), writeWait)
	defer cancel()
	at := c.at()
	out := Outcome{Err: err}
	id := [16]byte(rec.ID)
	var snz *snoozeError
	var fl *failError
	failed := errors.As(err, &fl)
	if errors.As(err, &snz) && snz.d < 0 {
		err = fmt.Errorf("pg/jobs.Snooze(%v): a snooze is a time to wait; give zero or more", snz.d)
		out.Err, snz = err, nil
	}
	var werr error
	written := false
	// exec runs a statement that ends the attempt; next runs one that leaves the job available and
	// returns its new run time, which the database computed, as Outcome.Next.
	exec := func(sql string, args ...any) {
		var tag pgconn.CommandTag
		tag, werr = c.db.Exec(ctx, sql, args...)
		written = werr == nil && tag.RowsAffected() > 0
	}
	next := func(sql string, args ...any) {
		werr = c.db.QueryRow(ctx, sql, args...).Scan(&out.Next)
		written = werr == nil
		if errors.Is(werr, pgx.ErrNoRows) {
			werr = nil
		}
	}
	switch {
	case err == nil:
		out.State = StateCompleted
		exec(c.q.complete, id, claim, at)
	case stopping.Err() != nil && !failed:
		out.State, out.Released = StateAvailable, true
		next(c.q.release, id, claim, at)
	case snz != nil:
		out.State, out.Snoozed = StateAvailable, true
		next(c.q.snooze, id, claim, at, micros(snz.d))
	case failed || rec.Attempt >= rec.MaxAttempts:
		out.State = StateFailed
		werr = c.db.QueryRow(ctx, c.q.fail, id, claim, at, clean(err.Error())).Scan(&rec.FinishedAt)
		written = werr == nil
		if errors.Is(werr, pgx.ErrNoRows) {
			werr = nil
		}
	default:
		out.State = StateAvailable
		next(c.q.retry, id, claim, at, clean(err.Error()), micros(c.backoff(k, rec)))
	}
	if !written {
		// Nothing was recorded, so the Outcome does not say the job was snoozed, put back or due.
		out.Snoozed, out.Released, out.Next = false, false, time.Time{}
	}
	log := c.log().With("id", rec.ID.String(), "kind", rec.Kind, "queue", rec.Queue, "attempt", rec.Attempt)
	terminalFailed := false
	var terminalErr error
	switch {
	case werr != nil:
		if snz != nil {
			out.Err = fmt.Errorf("pg/jobs: jobs.Snooze(%v) could not be recorded, so the job runs again once its lease has run out: %w", snz.d, werr)
		}
		log.Error("pg/jobs: what the attempt came to could not be recorded; the job runs again once its lease has run out", "outcome", out.State, "err", werr, "handler_err", err)
		out.State = StateRunning
	case !written:
		var st, lastErr string
		var ours bool
		var finishedAt *time.Time
		out.State = "" // stays empty when the row cannot be read
		if c.db.QueryRow(ctx, c.q.stateOwn, id, claim).Scan(&st, &ours, &lastErr, &finishedAt) == nil {
			out.State = State(st)
			if finishedAt != nil {
				rec.FinishedAt = *finishedAt
			}
		}
		// Job.Complete keeps the claim on the row it completes, so a completed row that still
		// carries this attempt's claim was completed by this handler's transaction, committed.
		// Clear the claim so the finished row carries none.
		if ours && out.State == StateCompleted {
			_, _ = c.db.Exec(ctx, c.q.clearClaim, id, claim)
			// The handler completed the job in its own transaction, which committed, and then
			// returned an error: the job is done, and the error is said here rather than lost.
			if snz != nil {
				// A snooze is not a quiet no-op: the handler asked for another run that will not come.
				out.Err = fmt.Errorf("pg/jobs: the handler completed the job with Job.Complete and then returned jobs.Snooze(%v): a completed job does not run again; return nil after Job.Complete, or call it only in the run that finishes the job", snz.d)
				log.Warn("pg/jobs: the handler completed the job in its transaction and then returned a snooze, which is not recorded: a completed job does not run again", "err", out.Err)
				break
			}
			log.Warn("pg/jobs: the handler completed the job in its transaction and then returned an error, which is not recorded", "handler_err", err)
			break
		}
		// Job.Fail keeps the claim on the row it fails, so a failed row that still carries this
		// attempt's claim was failed by this handler's transaction, committed. Clear the claim so
		// the finished row carries none.
		if ours && out.State == StateFailed {
			_, _ = c.db.Exec(ctx, c.q.clearClaim, id, claim)
			if snz != nil {
				out.Err = fmt.Errorf("pg/jobs: the handler failed the job with Job.Fail and then returned jobs.Snooze(%v): a failed job does not run again; return nil after Job.Fail, or call it only in the run that ends the job", snz.d)
				log.Warn("pg/jobs: the handler failed the job in its transaction and then returned a snooze, which is not recorded: a failed job does not run again", "err", out.Err)
			} else {
				if out.Err == nil && lastErr != "" {
					out.Err = errors.New(lastErr)
				}
				log.Error("pg/jobs: job failed for good", "max_attempts", rec.MaxAttempts, "err", out.Err)
			}
			rec.State = StateFailed
			rec.LastError = lastErr
			rec.LeaseUntil = time.Time{}
			if rec.FinishedAt.IsZero() {
				rec.FinishedAt = c.now()
			}
			terminalErr = out.Err
			if lastErr != "" {
				terminalErr = errors.New(lastErr)
			}
			terminalFailed = true
			break
		}
		out.Lost = true
		log.Warn("pg/jobs: the job was no longer this worker's when its attempt ended, so nothing was recorded", "state", out.State, "handler_err", err)
	case out.Released:
		log.Info("pg/jobs: the job was put back at shutdown; the attempt is not counted")
	case out.State == StateCompleted:
		log.Debug("pg/jobs: job completed")
	case out.Snoozed:
		log.Debug("pg/jobs: job snoozed", "next", out.Next)
	case out.State == StateFailed:
		log.Error("pg/jobs: job failed for good", "max_attempts", rec.MaxAttempts, "err", err)
		rec.State = StateFailed
		rec.LastError = clean(err.Error())
		rec.LeaseUntil = time.Time{}
		if rec.FinishedAt.IsZero() {
			rec.FinishedAt = c.now()
		}
		terminalFailed, terminalErr = true, out.Err
	default:
		log.Warn("pg/jobs: job failed; it is tried again later", "max_attempts", rec.MaxAttempts, "next", out.Next, "err", err)
	}
	if terminalFailed {
		c.notifyFailed(stopping, rec, terminalErr)
	}
	return out
}

// Rescue takes back every job whose lease has run out on the Queue's clock: each becomes available
// again with back-off, or failed when that was its final attempt (invoking Options.OnFailed if set),
// and returns how many jobs were rescued. The Worker and Queue.Work call it automatically; call it
// directly in tests (or via jobstest.Rescue) to rescue expired leases without claiming and running
// due jobs yet.
func (c *Queue) Rescue(ctx context.Context) (int, error) {
	return c.rescue(ctx, ctx, func(rec Record, err error) { c.notifyFailed(ctx, rec, err) })
}

// rescue takes back the jobs whose lease ran out: each is available again, or failed when that was
// its last attempt, and is logged. It takes them in batches, and none more once stopping is done.
func (c *Queue) rescue(ctx, stopping context.Context, onFailed func(Record, error)) (int, error) {
	total := 0
	for {
		rows, err := c.db.Query(ctx, c.q.rescue, c.at())
		if err != nil {
			return total, fmt.Errorf("pg/jobs: rescue: %w", schemaBehind(c, err))
		}
		var rescued []Record
		for rows.Next() {
			rec, err := scanRecord(rows)
			if err != nil {
				rows.Close()
				return total, fmt.Errorf("pg/jobs: rescue: %w", err)
			}
			rescued = append(rescued, rec)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return total, fmt.Errorf("pg/jobs: rescue: %w", err)
		}
		for _, rec := range rescued {
			c.log().Warn("pg/jobs: a job's lease ran out: the instance that ran it stopped without finishing it", "id", rec.ID.String(), "kind", rec.Kind, "queue", rec.Queue, "attempt", rec.Attempt, "now", string(rec.State))
		}
		if onFailed != nil {
			for _, rec := range rescued {
				if rec.State == StateFailed {
					onFailed(rec, errors.New(rec.LastError))
				}
			}
		}
		n := len(rescued)
		total += n
		if n < pruneBatch {
			return total, nil
		}
		if err := stopping.Err(); err != nil {
			return total, err
		}
	}
}

// Prune deletes the completed jobs older than KeepCompleted and the failed and cancelled ones older
// than KeepFailed (by when they finished, on the database's time), in batches of 1000, and returns
// how many. The Service runs it once a minute; call it directly to prune at a moment of the
// application's choosing. Several instances may prune at once: a row being deleted by one is
// skipped by the others.
func (c *Queue) Prune(ctx context.Context) (int, error) {
	at := c.at()
	total := 0
	for _, p := range []struct {
		state State
		keep  time.Duration
	}{{StateCompleted, c.opt.KeepCompleted}, {StateFailed, c.opt.KeepFailed}, {StateCancelled, c.opt.KeepFailed}} {
		for {
			tag, err := c.db.Exec(ctx, c.q.prune, string(p.state), at, micros(p.keep))
			if err != nil {
				return total, fmt.Errorf("pg/jobs: prune %s jobs: %w (%d deleted before it failed)", p.state, err, total)
			}
			n := int(tag.RowsAffected())
			total += n
			if n < pruneBatch {
				break
			}
		}
	}
	if total > 0 {
		c.log().Info("pg/jobs: deleted the jobs past their retention", "table", c.table, "deleted", total)
	}
	return total, nil
}

// Work runs, on the caller's goroutine and one at a time, every job that is due (on the database's
// time, or Options.Clock's) in the queues of Options.Queues, until none is due, and returns how
// many attempts it ran. Before it looks it takes back the jobs whose lease ran out and enqueues the
// periodic jobs whose period has come, as the Service does. The jobs a run enqueues are run too
// when they are due; a job is attempted at most once by one call, so a failure with no back-off, a
// zero snooze or an OnFailed that calls Retry does not loop: the job is due for the next call.
//
// It is for a test, which then needs no sleep and no Service (enqueue, call Work, look at what the
// job did), and for a tool that drains a queue. It runs beside a started Service, which may take
// some of the jobs first. Its attempts have the kind's timeout and no heartbeat. Cancelling ctx
// cancels the running job, which is put back without counting the attempt, and Work returns the
// count so far with ctx's error.
func (c *Queue) Work(ctx context.Context) (int, error) {
	if _, err := c.rescue(ctx, ctx, func(rec Record, err error) { c.notifyFailed(ctx, rec, err) }); err != nil {
		return 0, err
	}
	if err := c.enqueuePeriodic(ctx); err != nil {
		return 0, err
	}
	c.mu.Lock()
	kinds := c.kindNamesLocked()
	c.mu.Unlock()
	// A job this call attempted may be due again at once (a Snooze(0), an OnFailed that calls Retry), or
	// once its back-off has passed. ran is every job attempted, and skip only those a claim has to be
	// told of, so that a claim's cost does not grow with the jobs done: the ones due again already,
	// and the ones a claim handed back, which are put back as they were.
	ran := map[uuid.UUID]bool{}
	var skip [][16]byte
	n := 0
	for {
		found := false
		for _, q := range c.queues {
			recs, claim, err := c.claim(ctx, q, 1, kinds, skip)
			if err != nil {
				return n, fmt.Errorf("pg/jobs: work: %w", schemaBehind(c, err))
			}
			for _, rec := range recs {
				found = true
				if ran[rec.ID] {
					if err := c.putBack(ctx, rec.ID, claim); err != nil {
						return n, fmt.Errorf("pg/jobs: work: put back job %s, which this call attempted before: %w", rec.ID, err)
					}
					skip = append(skip, [16]byte(rec.ID))
					continue
				}
				ran[rec.ID] = true
				out := c.attempt(ctx, ctx, c.kindOf(rec.Kind), rec.Record, claim)
				if out.State != StateCompleted && out.State != StateFailed && !out.Next.After(c.now()) {
					skip = append(skip, [16]byte(rec.ID))
				}
				n++
			}
		}
		if !found || ctx.Err() != nil {
			return n, ctx.Err()
		}
	}
}

// putBack makes the job id names, claimed and not attempted, available again with its attempt not
// counted. It does not end with ctx, since a job left claimed waits for its lease.
func (c *Queue) putBack(ctx context.Context, id uuid.UUID, claim [16]byte) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeWait)
	defer cancel()
	_, err := c.db.Exec(ctx, c.q.release, [16]byte(id), claim, c.at())
	return err
}
func (c *Queue) kindOf(name string) *kind {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.kinds[name]
}

func (c *Queue) kindNamesLocked() []string {
	names := make([]string, 0, len(c.kinds))
	for n := range c.kinds {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// schemaBehind adds to a Postgres error that names a column or table this pg/jobs needs and the
// database lacks (42703, 42P01) what to do about it: the tables are at an older schema version,
// since the service's own check runs only when it starts and Enqueue and Work do not check.
func schemaBehind(c *Queue, err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && (pe.Code == "42703" || pe.Code == "42P01") {
		if c.opt.ExternalSchema {
			return fmt.Errorf("%w; ExternalSchema is true, so update your external migrations for %q to match pg/jobs.Migrations()", err, c.table)
		}
		return fmt.Errorf("%w; the tables of %q may be at an older schema version than this pg/jobs needs (%d): give the Queue to app.Manage beside the pool, which migrates its tables when the app starts", err, c.table, len(c.q.migrations))
	}
	return err
}
