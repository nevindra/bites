// Package sqlitejobslease checks modules/sqlite/jobs against SqliteLease.tla (ADR 0096): it drives
// the real queue on a real SQLite file through every run the model gives for a planted bug, and
// through seeded random orders, and checks that what the database went through is a behaviour of
// the spec.
//
// It drives the queue only through what sqlite/jobs exports, the way an application's own
// conformance test can put sqlite/jobs into its model as an actor: Queue.Work on goroutines claims
// and runs, a handler held on a channel takes each step when told, Options.Clock makes a lease run
// out, and a second Queue with no kinds, on a second pool opened on the same file as another
// process would, is a rescue alone (its Work takes back expired leases and claims nothing).
package sqlitejobslease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/jobs"
	"github.com/nevindra/bites/modules/sqlite/sqlitetest"
	"github.com/nevindra/bites/specs/spectest"
)

const (
	maxRuns     = 3 // MaxRuns of the configurations
	maxAttempts = 2 // MaxAttempts of the configurations
	lease       = time.Second
)

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// op is one thing a held handler is told to do; done gets its result.
type op struct {
	name string // begin, fence, complete, commit, return-nil, return-error, return-snooze, crash
	done chan error
}

// rig is one job in its own database file, its Queues, and the runs of its handler.
type rig struct {
	t      *testing.T
	pool   *sqlite.Pool // the process that runs the kind
	other  *sqlite.Pool // another process on the file
	slow   bool         // each claim waits for the write lock longer than its lease
	clk    *bitetest.Clock
	c      *jobs.Queue // runs the kind
	rescue *jobs.Queue // another process on the file, no kinds: its Work only takes back expired leases
	id     uuid.UUID
	ctx    context.Context

	started chan int
	ops     [maxRuns + 1]chan op
	worked  [maxRuns + 1]chan struct{}
	runs    atomic.Int32
	tokens  map[string]int // claim token to run
	phase   [maxRuns + 1]string
	rec     spectest.Recorder
	last    map[string]any
}

// open is a pool on path as a process of its own opens it, with a busy timeout long enough that a
// step the model lets wait for the write lock is never refused by the test's own pace.
func open(t *testing.T, path string) *sqlite.Pool {
	p := sqlite.Open(path, sqlite.Options{BusyTimeout: 10 * time.Second, Log: discard()})
	t.Cleanup(func() { p.Close() })
	return p
}

func newRig(t *testing.T) *rig {
	path := filepath.Join(t.TempDir(), "jobs.db")
	pool := open(t, path)
	other := open(t, path)
	r := &rig{t: t, pool: pool, other: other, clk: bitetest.NewClock(), started: make(chan int, maxRuns), tokens: map[string]int{}}
	ctx, cancel := context.WithCancel(context.Background())
	r.ctx = ctx
	for i := range r.ops {
		r.ops[i] = make(chan op)
		r.worked[i] = make(chan struct{})
	}
	r.c = jobs.NewWith(pool, jobs.Options{Clock: r.clk, Lease: lease, Log: discard()})
	r.rescue = jobs.NewWith(other, jobs.Options{Clock: r.clk, Lease: lease, Log: discard()})
	sqlitetest.Migrate(t, pool, r.c.Migrations())
	if _, err := pool.ExecContext(ctx, `CREATE TABLE effects (job TEXT NOT NULL, run INTEGER NOT NULL) STRICT`); err != nil {
		t.Fatal(err)
	}
	k := r.c.Kind("held", r.handle, jobs.KindOptions{MaxAttempts: maxAttempts, Backoff: func(int) time.Duration { return 0 }})
	e, err := k.Enqueue(ctx, pool, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	r.id = e.ID
	// Ends every held handler before the pools are closed: a crashed run waits for this.
	t.Cleanup(func() {
		cancel()
		for i := 1; i <= int(r.runs.Load()); i++ {
			select {
			case <-r.worked[i]:
			case <-time.After(20 * time.Second):
				t.Errorf("run %d did not end after the test", i)
			}
		}
	})
	r.observe("")
	return r
}

// handle is the kind's handler: each run takes the next number and does what it is told.
func (r *rig) handle(ctx context.Context, job jobs.Job[struct{}]) error {
	n := int(r.runs.Add(1))
	r.started <- n
	var tx *sql.Tx
	committed := false
	rollback := func() {
		if tx != nil && !committed {
			tx.Rollback()
		}
	}
	for {
		var o op
		select {
		case o = <-r.ops[n]:
		case <-r.ctx.Done():
			rollback()
			return r.ctx.Err()
		}
		var err error
		switch o.name {
		case "begin":
			// IMMEDIATE, as the pool begins every read-write transaction: it holds the write lock.
			if tx, err = r.pool.BeginTx(context.Background(), nil); err == nil {
				_, err = tx.ExecContext(context.Background(), `INSERT INTO effects VALUES ($1, $2)`, job.ID.String(), n)
			}
		case "fence":
			err = job.Fence(context.Background(), tx)
		case "complete":
			err = job.Complete(context.Background(), tx)
		case "commit":
			err = tx.Commit()
			committed = err == nil
		case "return-nil", "return-error", "return-snooze":
			rollback()
			o.done <- nil
			switch o.name {
			case "return-nil":
				return nil
			case "return-snooze":
				return jobs.Snooze(0)
			}
			return errors.New("the run failed, as the model's step said")
		case "crash":
			// The process dies: its transaction is rolled back and nothing is recorded. The run
			// stays held until the test ends, as a dead process never returns.
			rollback()
			o.done <- nil
			<-r.ctx.Done()
			return r.ctx.Err()
		}
		o.done <- err
	}
}

func (r *rig) tell(run int, name string) error {
	done := make(chan error, 1)
	select {
	case r.ops[run] <- op{name: name, done: done}:
	case <-time.After(10 * time.Second):
		r.t.Fatalf("run %d did not take %q", run, name)
	}
	select {
	case err := <-done:
		return err
	case <-time.After(15 * time.Second):
		r.t.Fatalf("run %d did not finish %q; the run so far:\n%s", run, name, r.rec.String())
		return nil
	}
}

// observe records the step with the row's state, read from the database.
func (r *rig) observe(action string) {
	st := r.read()
	r.rec.Observe(action, st)
	r.last = st
}

func (r *rig) read() map[string]any {
	rec, err := r.c.Get(context.Background(), r.id)
	if err != nil {
		r.t.Fatal(err)
	}
	var claim sql.NullString
	if err := r.pool.QueryRowContext(context.Background(), `SELECT claim FROM bites_jobs`).Scan(&claim); err != nil {
		r.t.Fatal(err)
	}
	var effects int
	if err := r.pool.QueryRowContext(context.Background(), `SELECT count(*) FROM effects`).Scan(&effects); err != nil {
		r.t.Fatal(err)
	}
	st := map[string]any{"state": string(rec.State), "attempt": rec.Attempt, "effects": effects, "claim": 0}
	if claim.Valid {
		n, ok := r.tokens[claim.String]
		if !ok {
			n = int(r.runs.Load()) // the run that has just claimed
			r.tokens[claim.String] = n
		}
		st["claim"] = n
	}
	if rec.State == jobs.StateRunning && !rec.LeaseUntil.IsZero() {
		st["expired"] = rec.LeaseUntil.Before(r.clk.Now())
	}
	return st
}

func same(a, b map[string]any) bool { return fmt.Sprint(a) == fmt.Sprint(b) }

// claim runs Work on a goroutine of its own and waits for the handler of the run it claims.
func (r *rig) claim() bool {
	n := int(r.runs.Load()) + 1
	if n > maxRuns {
		return false
	}
	unlock := func() {}
	if r.slow {
		// Another process holds the write lock while the claim waits for it and the clock passes
		// the lease the claim is to write.
		tx, err := r.other.BeginTx(context.Background(), nil)
		if err != nil {
			r.t.Fatal(err)
		}
		unlock = func() {
			time.Sleep(200 * time.Millisecond)
			r.clk.Advance(2 * lease)
			tx.Rollback()
		}
	}
	go func() {
		defer close(r.worked[n])
		r.c.Work(r.ctx)
	}()
	unlock()
	select {
	case got := <-r.started:
		r.phase[got] = "handling"
		r.observe("Claim")
		return true
	case <-r.worked[n]:
		// Work found nothing to claim: the job was not available. Reopen the slot.
		r.worked[n] = make(chan struct{})
		return false
	case <-time.After(15 * time.Second):
		r.t.Fatal("Work claimed nothing and did not return")
		return false
	}
}

// step drives the real code through the model's action for run n (0 for an action of no run).
func (r *rig) step(action string, n int) {
	switch action {
	case "BeatSend", "BeatFail":
		r.t.Skip("the run needs a heartbeat that fails, which Queue.Work does not send; TestAFailedHeartbeatCancelsAJobWhoseLeaseRanOutWhileTheStatementWaited in modules/sqlite/jobs holds it")
	case "Claim":
		if !r.claim() {
			r.t.Fatalf("the model claims the job here and Work found nothing to claim; the run so far:\n%s", r.rec.String())
		}
	case "Expire":
		r.clk.Advance(2 * lease)
		r.observe("Expire")
	case "Rescue":
		if _, err := r.rescue.Work(r.ctx); err != nil {
			r.t.Fatal(err)
		}
		if st := r.read(); !same(st, r.last) {
			r.rec.Observe("Rescue", st)
			r.last = st
		}
	case "Cancel":
		r.cancel()
	case "Heartbeat":
		r.t.Skip("the run needs a heartbeat, which Queue.Work does not send; it is checked by the model only")
	case "BeginTx", "Fence", "Complete", "Commit", "RecordDone", "RecordError", "RecordSnooze", "Crash":
		r.runStep(action, n)
	default:
		r.t.Fatalf("the model took %q, which this test does not drive", action)
	}
}

func (r *rig) runStep(action string, n int) {
	switch ph := r.phase[n]; {
	case ph == "ended" || ph == "":
		return // the run ended earlier in the code than in the model's run
	case ph == "lost" && action != "RecordError" && action != "Crash":
		// The code refused this run's Fence or Complete, where the planted model went on: the
		// handler rolls back and returns the ErrLost, as an application's handler does.
		action = "RecordError"
	}
	switch action {
	case "BeginTx":
		if err := r.tell(n, "begin"); err != nil {
			r.t.Fatal(err)
		}
		r.phase[n] = "intx"
	case "Fence", "Complete":
		err := r.tell(n, strings.ToLower(action))
		switch {
		case errors.Is(err, jobs.ErrLost):
			r.phase[n] = "lost"
		case err != nil:
			r.t.Fatal(err)
		default:
			r.phase[n] = "held"
		}
	case "Commit":
		if err := r.tell(n, "commit"); err != nil {
			r.t.Fatal(err)
		}
		r.phase[n] = "committed"
	case "RecordDone", "RecordError", "RecordSnooze":
		name := map[string]string{"RecordDone": "return-nil", "RecordError": "return-error", "RecordSnooze": "return-snooze"}[action]
		r.tell(n, name)
		select {
		case <-r.worked[n]: // Work records what the handler returned, then returns
		case <-time.After(20 * time.Second):
			r.t.Fatalf("run %d's Work did not record its attempt; the run so far:\n%s", n, r.rec.String())
		}
		r.phase[n] = "ended"
	case "Crash":
		r.tell(n, "crash")
		r.phase[n] = "ended"
	}
	r.observe(action)
}

// cancel calls Queue.Cancel. The model takes it only while no transaction holds the write lock, so
// it returns at once.
func (r *rig) cancel() {
	done := make(chan error, 1)
	go func() { done <- r.c.Cancel(context.Background(), r.pool, r.id) }()
	select {
	case err := <-done:
		switch {
		case errors.Is(err, jobs.ErrFinished):
			// The job had already finished: Cancel changed nothing, so no step of the model.
		case err != nil:
			r.t.Fatal(err)
		default:
			r.observe("Cancel")
		}
	case <-time.After(15 * time.Second):
		r.t.Fatalf("Cancel waited where the model has the write lock free; the run so far:\n%s", r.rec.String())
	}
}

// runOf is the run an action of the model's step from a to b was taken by: the one whose entry of
// run changed, or the new claim.
func runOf(a, b spectest.Step) int {
	ra, rb := parseRuns(a.State["run"]), parseRuns(b.State["run"])
	for i := range rb {
		if i < len(ra) && ra[i] != rb[i] {
			return i + 1
		}
	}
	return 0
}

// parseRuns reads the TLA+ value of run, such as <<"handling", "idle", "idle">>.
func parseRuns(v string) []string {
	v = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(v), "<<"), ">>")
	var out []string
	for _, p := range strings.Split(v, ",") {
		out = append(out, strings.Trim(strings.TrimSpace(p), `"`))
	}
	return out
}

func TestTheCodeFollowsEveryRunTheModelGivesForAPlantedBug(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	for _, c := range f.Configs {
		for _, plant := range c.Plants {
			t.Run(c.Base()+"/"+plant, func(t *testing.T) {
				trace := spectest.PlantedRun(t, f, c, plant)
				r := newRig(t)
				r.slow = plant == "ClaimReadsClockUnderLock"
				for i := 1; i < len(trace); i++ {
					r.step(trace[i].Action, runOf(trace[i-1], trace[i]))
				}
				spectest.Conform(t, f, c, &r.rec)
			})
		}
	}
}

func TestTheCodeFollowsTheModelInSeededRandomOrders(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	for _, name := range []string{"SqliteLease.cfg", "Fenced.cfg"} {
		c := f.ConfigNamed(t, name)
		completes := name == "SqliteLease.cfg"
		for seed := uint64(1); seed <= 12; seed++ {
			t.Run(fmt.Sprintf("%s/seed=%d", name, seed), func(t *testing.T) {
				rnd := rand.New(rand.NewPCG(seed, 122))
				r := newRig(t)
				for range 14 {
					r.randomStep(rnd, completes)
				}
				spectest.Conform(t, f, c, &r.rec)
			})
		}
	}
}

// randomStep takes one step that the model allows now, chosen by rnd. A write of another
// connection is chosen only while no handler's transaction holds the write lock, as the model's
// writes are enabled only then (the code's would wait for it).
func (r *rig) randomStep(rnd *rand.Rand, completes bool) {
	type choice struct {
		action string
		run    int
	}
	var cs []choice
	st := r.read()
	locked := false
	for n := 1; n <= int(r.runs.Load()); n++ {
		switch r.phase[n] {
		case "intx", "held", "lost":
			locked = true
		}
	}
	if !locked {
		if st["state"] == "available" && st["attempt"].(int) < maxAttempts && int(r.runs.Load()) < maxRuns {
			cs = append(cs, choice{"Claim", 0})
		}
		if st["state"] == "available" || st["state"] == "running" {
			cs = append(cs, choice{"Cancel", 0})
		}
		if st["state"] == "running" && st["expired"] == true {
			cs = append(cs, choice{"Rescue", 0})
		}
	}
	if st["state"] == "running" && st["expired"] == false {
		cs = append(cs, choice{"Expire", 0})
	}
	for n := 1; n <= int(r.runs.Load()); n++ {
		switch r.phase[n] {
		case "handling":
			if !locked {
				cs = append(cs, choice{"BeginTx", n}, choice{"RecordError", n}, choice{"RecordSnooze", n})
			}
			cs = append(cs, choice{"Crash", n})
		case "intx":
			if completes {
				cs = append(cs, choice{"Complete", n})
			} else {
				cs = append(cs, choice{"Fence", n})
			}
			cs = append(cs, choice{"Crash", n})
		case "held":
			cs = append(cs, choice{"Commit", n}, choice{"Crash", n})
		case "committed":
			if !locked {
				cs = append(cs, choice{"RecordDone", n}, choice{"RecordError", n}, choice{"RecordSnooze", n})
			}
			cs = append(cs, choice{"Crash", n})
		case "lost":
			cs = append(cs, choice{"RecordError", n}, choice{"Crash", n})
		}
	}
	if len(cs) == 0 {
		return
	}
	ch := cs[rnd.IntN(len(cs))]
	r.step(ch.action, ch.run)
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }
