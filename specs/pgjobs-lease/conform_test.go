// Package pgjobslease checks modules/pg/jobs against JobLease.tla (ADR 0096): it drives the real
// queue on a real Postgres through every run the model gives for a planted bug, and through seeded
// random orders, and checks that what the database went through is a behaviour of the spec.
//
// It drives the queue only through what pg/jobs exports, the way an application's own conformance
// test can put pg/jobs into its model as an actor: Queue.Work on goroutines claims and runs, a
// handler held on a channel takes each step when told, Options.Clock makes a lease run out, and a
// second Queue with no kinds is a rescue alone (its Work takes back expired leases and claims
// nothing).
package pgjobslease

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/jobs"
	"github.com/nevindra/bites/modules/pg/pgtest"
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

func pgURL(t *testing.T) string {
	u := os.Getenv("BITES_PG_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + "BITES_PG_URL names no Postgres, so the conformance of pg/jobs to JobLease.tla is not checked; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
		}
		t.Skip("BITES_PG_URL names no Postgres, so the conformance of pg/jobs to JobLease.tla is not checked; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
	}
	return u
}

var seq atomic.Int32

// op is one thing a held handler is told to do; done gets its result.
type op struct {
	name string // begin, fence, complete, commit, return-nil, return-error, return-snooze, crash
	done chan error
}

// rig is one job on its own table, its Clients, and the runs of its handler.
type rig struct {
	t      *testing.T
	pool   *pg.Pool
	table  string
	fx     string
	clk    *bitetest.Clock
	c      *jobs.Queue // runs the kind
	rescue *jobs.Queue // no kinds: its Work only takes back expired leases
	id     uuid.UUID
	ctx    context.Context

	started chan int
	ops     [maxRuns + 1]chan op
	worked  [maxRuns + 1]chan struct{}
	workErr [maxRuns + 1]error // what the Work of run n returned, read once worked[n] is closed
	runs    atomic.Int32
	tokens  map[string]int // claim token to run
	phase   [maxRuns + 1]string
	rec     spectest.Recorder
	last    map[string]any
	pending chan error // a Cancel that waits for a transaction holding the row, or nil
}

func newRig(t *testing.T) *rig {
	pgURL(t)               // skips the test, saying why, without a Postgres
	pool := pgtest.Open(t) // a schema of its own, dropped with its tables when the test ends
	r := &rig{t: t, pool: pool, table: fmt.Sprintf("t_lease_%d_%d", os.Getpid(), seq.Add(1)), clk: bitetest.NewClock(), started: make(chan int, maxRuns), tokens: map[string]int{}}
	r.fx = r.table + "_effects"
	ctx, cancel := context.WithCancel(context.Background())
	r.ctx = ctx
	for i := range r.ops {
		r.ops[i] = make(chan op)
		r.worked[i] = make(chan struct{})
	}
	r.c = jobs.NewWith(pool, jobs.Options{Table: r.table, Clock: r.clk, Lease: lease, Log: discard()})
	r.rescue = jobs.NewWith(pool, jobs.Options{Table: r.table, Clock: r.clk, Lease: lease, Log: discard()})
	pgtest.Migrate(t, pool, r.c.Migrations())
	if _, err := pool.Exec(ctx, `CREATE TABLE "`+r.fx+`" (job uuid NOT NULL, run int NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	k := r.c.Kind("held", r.handle, jobs.KindOptions{MaxAttempts: maxAttempts, Backoff: func(int) time.Duration { return 0 }})
	e, err := k.Enqueue(ctx, pool, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	r.id = e.ID
	// Ends every held handler before the table is dropped: a crashed run waits for this.
	t.Cleanup(func() {
		cancel()
		for i := 1; i <= int(r.runs.Load()); i++ {
			select {
			case <-r.worked[i]:
			case <-time.After(10 * time.Second):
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
	var tx pgx.Tx
	committed := false
	rollback := func() {
		if tx != nil && !committed {
			tx.Rollback(context.Background())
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
			if tx, err = r.pool.Begin(context.Background()); err == nil {
				_, err = tx.Exec(context.Background(), `INSERT INTO "`+r.fx+`" VALUES ($1, $2)`, job.ID.String(), n)
			}
		case "fence":
			err = job.Fence(context.Background(), tx)
		case "complete":
			err = job.Complete(context.Background(), tx)
		case "fail":
			err = job.Fail(context.Background(), tx, errors.New("failed in tx, as the model's step said"))
		case "commit":
			err = tx.Commit(context.Background())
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
			// The instance dies: its transaction is rolled back and nothing is recorded. The run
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
	return <-done
}

// observe records the step with the row's state, read from the database.
func (r *rig) observe(action string) {
	st := r.read()
	r.rec.Observe(action, st)
	r.last = st
}

func (r *rig) read() map[string]any {
	var state string
	var attempt int
	var claim *[16]byte
	var leaseUntil *time.Time
	err := r.pool.QueryRow(context.Background(), `SELECT state, attempt, claim, lease_until FROM "`+r.table+`" WHERE id = $1`, [16]byte(r.id)).Scan(&state, &attempt, &claim, &leaseUntil)
	if err != nil {
		r.t.Fatal(err)
	}
	var effects int
	r.pool.QueryRow(context.Background(), `SELECT count(*) FROM "`+r.fx+`"`).Scan(&effects)
	st := map[string]any{"state": state, "attempt": attempt, "effects": effects, "claim": 0}
	if claim != nil {
		key := fmt.Sprintf("%x", *claim)
		n, ok := r.tokens[key]
		if !ok {
			n = int(r.runs.Load()) // the run that has just claimed
			r.tokens[key] = n
		}
		st["claim"] = n
	}
	if state == "running" && leaseUntil != nil {
		st["expired"] = leaseUntil.Before(r.clk.Now())
	}
	return st
}

func same(a, b map[string]any) bool { return fmt.Sprint(a) == fmt.Sprint(b) }

// claim runs Work on a goroutine of its own and waits for the handler of the run it claims.
func (r *rig) claim() bool {
	before := r.runs.Load()
	n := int(before) + 1
	if n > maxRuns {
		return false
	}
	go func() {
		defer close(r.worked[n])
		_, r.workErr[n] = r.c.Work(r.ctx)
	}()
	select {
	case got := <-r.started:
		r.phase[got] = "handling"
		r.observe("Claim")
		return true
	case <-r.worked[n]:
		// Work found nothing to claim: the job was not available, or Work failed, which is a
		// failure of the test and not of the model. Reopen the slot.
		if err := r.workErr[n]; err != nil {
			r.t.Fatalf("Work failed before claiming: %v; the run so far:\n%s", err, r.rec.String())
		}
		r.worked[n] = make(chan struct{})
		return false
	case <-time.After(10 * time.Second):
		r.t.Fatal("Work claimed nothing and did not return")
		return false
	}
}

// step drives the real code through the model's action for run n (0 for an action of no run).
func (r *rig) step(action string, n int) {
	switch action {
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
		// A rescue that passed over the job (its row is held) is no step of the model.
		if st := r.read(); !same(st, r.last) {
			r.rec.Observe("Rescue", st)
			r.last = st
		}
	case "Cancel":
		r.cancel()
	case "BeatSend", "BeatFail":
		r.t.Skip("the run needs a heartbeat that fails, which Queue.Work does not send; TestAFailedHeartbeatCancelsAJobWhoseLeaseRanOutWhileTheStatementWaited in modules/pg/jobs holds it")
	case "Heartbeat":
		r.t.Skip("the run needs a heartbeat, which Queue.Work does not send; it is checked by the model only")
	case "BeginTx", "Fence", "Complete", "FailInTx", "Commit", "RecordDone", "RecordError", "RecordSnooze", "Crash":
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
		// handler returns the ErrLost, as an application's handler does.
		action = "RecordError"
	}
	switch action {
	case "BeginTx":
		if err := r.tell(n, "begin"); err != nil {
			r.t.Fatal(err)
		}
		r.phase[n] = "intx"
	case "Fence", "Complete", "FailInTx":
		opName := strings.ToLower(action)
		if action == "FailInTx" {
			opName = "fail"
		}
		err := r.tell(n, opName)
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
		<-r.worked[n] // Work records what the handler returned, then returns
		r.phase[n] = "ended"
	case "Crash":
		r.tell(n, "crash")
		r.phase[n] = "ended"
	}
	if r.pending != nil && (action == "Commit" || action == "Crash") {
		// The Cancel waiting for this transaction runs as soon as it ends, before the row can be
		// read, so the step is recorded with what the Cancel does not change, and the Cancel after.
		st := r.read()
		r.rec.Observe(action, map[string]any{"attempt": st["attempt"], "effects": st["effects"]})
		r.settle()
		return
	}
	r.observe(action)
}

// cancel calls Queue.Cancel. One that returns at once is the model's Cancel; one that waits for a
// transaction holding the row is left pending and recorded once that transaction ends (settle), as
// the model, whose Cancel is not enabled while the row is held, takes it after the Commit or Crash.
func (r *rig) cancel() {
	done := make(chan error, 1)
	go func() { done <- r.c.Cancel(context.Background(), r.pool, r.id) }()
	select {
	case err := <-done:
		r.cancelled(err)
	case <-time.After(300 * time.Millisecond):
		r.pending = done
	}
}

// settle records a pending Cancel once the transaction it waited for has ended.
func (r *rig) settle() {
	if r.pending == nil {
		return
	}
	select {
	case err := <-r.pending:
		r.pending = nil
		r.cancelled(err)
	case <-time.After(10 * time.Second):
		r.t.Fatalf("Cancel still waits after the transaction holding the row ended; the run so far:\n%s", r.rec.String())
	}
}

func (r *rig) cancelled(err error) {
	switch {
	case errors.Is(err, jobs.ErrFinished):
		// The transaction it waited for completed the job: no step of the model.
	case err != nil:
		r.t.Fatal(err)
	default:
		r.observe("Cancel")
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
	pgURL(t)
	for _, c := range f.Configs {
		for _, plant := range c.Plants {
			t.Run(c.Base()+"/"+plant, func(t *testing.T) {
				trace := spectest.PlantedRun(t, f, c, plant)
				r := newRig(t)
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
	pgURL(t)
	for _, name := range []string{"JobLease.cfg", "Fenced.cfg"} {
		c := f.ConfigNamed(t, name)
		completes := name == "JobLease.cfg"
		for seed := uint64(1); seed <= 12; seed++ {
			t.Run(fmt.Sprintf("%s/seed=%d", name, seed), func(t *testing.T) {
				rnd := rand.New(rand.NewPCG(seed, 96))
				r := newRig(t)
				for range 14 {
					r.randomStep(rnd, completes)
				}
				spectest.Conform(t, f, c, &r.rec)
			})
		}
	}
}

// randomStep takes one step that the code can take now, chosen by rnd.
func (r *rig) randomStep(rnd *rand.Rand, completes bool) {
	type choice struct {
		action string
		run    int
	}
	var cs []choice
	st := r.read()
	if st["state"] == "available" && st["attempt"].(int) < maxAttempts && int(r.runs.Load()) < maxRuns {
		cs = append(cs, choice{"Claim", 0})
	}
	if (st["state"] == "available" || st["state"] == "running") && r.pending == nil {
		cs = append(cs, choice{"Cancel", 0})
	}
	if st["state"] == "running" {
		if st["expired"] == true {
			cs = append(cs, choice{"Rescue", 0})
		} else {
			cs = append(cs, choice{"Expire", 0})
		}
	}
	for n := 1; n <= int(r.runs.Load()); n++ {
		switch r.phase[n] {
		case "handling":
			cs = append(cs, choice{"BeginTx", n}, choice{"RecordError", n}, choice{"RecordSnooze", n}, choice{"Crash", n})
		case "intx":
			if completes {
				cs = append(cs, choice{"Complete", n}, choice{"FailInTx", n})
			} else {
				cs = append(cs, choice{"Fence", n})
			}
			cs = append(cs, choice{"Crash", n})
		case "held":
			cs = append(cs, choice{"Commit", n}, choice{"Crash", n})
		case "committed":
			cs = append(cs, choice{"RecordDone", n}, choice{"RecordError", n}, choice{"RecordSnooze", n}, choice{"Crash", n})
		case "lost":
			cs = append(cs, choice{"RecordError", n})
		}
	}
	if len(cs) == 0 {
		return
	}
	ch := cs[rnd.IntN(len(cs))]
	r.step(ch.action, ch.run)
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }
