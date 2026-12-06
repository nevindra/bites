// Package sqlitejobspause checks modules/sqlitejobs against SqlitePause.tla (ADR 0096): it drives
// the real claims, Pause and Resume on a SQLite file through the run the model gives for the planted
// bug, and through seeded random orders, and checks that what the database went through is a
// behaviour of the spec.
//
// A claim is two statements a test cannot stop between from outside, so each claimer's pool is
// opened with an Options.Observers function (what modules/sqlite exports to see each statement)
// that holds the claim's goroutine once its qDue read has run: the model's Read. Releasing it lets
// the claim's IMMEDIATE transaction run: the model's Claim. Each claimer is a Queue on a pool of its
// own on the file, as a process of its own; Queue.Work on a goroutine claims one job, whose handler
// holds it running until the test ends. Pause and Resume are an operator's Queue on a third pool.
package sqlitejobspause

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/sqlitetest"
	"github.com/nevindra/bites/modules/sqlitejobs"
	"github.com/nevindra/bites/specs/spectest"
)

const (
	jobs     = 2 // Jobs of the configuration
	maxReads = 3 // MaxReads of the configuration
	queue    = sqlitejobs.DefaultQueue
)

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// declaredAt is the Where an Event gives for the package-level statement of sqlitejobs.go whose
// declaration starts with decl ("qDue = sqlite.NewQuery"), as "sqlitejobs.go:<line> ".
func declaredAt(t *testing.T, decl string) string {
	path := filepath.Join(spectest.Root(), "modules", "sqlitejobs", "sqlitejobs.go")
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for line := 1; sc.Scan(); line++ {
		if strings.Contains(sc.Text(), decl) {
			return fmt.Sprintf("sqlitejobs.go:%d ", line)
		}
	}
	t.Fatalf("modules/sqlitejobs/sqlitejobs.go declares no %q: the test holds the claim at that statement; move it with the code", decl)
	return ""
}

// claimer is one process's Queue whose claims the test holds after their read.
type claimer struct {
	name    string
	c       *sqlitejobs.Queue
	read    chan struct{} // the claim's qDue has run and waits on release
	release chan struct{}
	started chan struct{} // the handler of a job this claimer took has started
	worked  chan struct{} // the Work of the claim in progress returned, or nil
}

type rig struct {
	t      *testing.T
	ctx    context.Context
	admin  *sqlitejobs.Queue // the operator's Pause and Resume, on a pool of its own
	pool   *sqlite.Pool      // the operator's pool, which the test reads the rows on
	cl     map[string]*claimer
	reads  map[string]int
	rec    spectest.Recorder
	wg     sync.WaitGroup
	cancel context.CancelFunc
}

func newRig(t *testing.T) *rig {
	path := filepath.Join(t.TempDir(), "jobs.db")
	ctx, cancel := context.WithCancel(context.Background())
	r := &rig{t: t, ctx: ctx, cl: map[string]*claimer{}, reads: map[string]int{}, cancel: cancel}
	clk := bitetest.NewClock()
	r.pool = open(t, path, nil)
	r.admin = sqlitejobs.NewWith(r.pool, sqlitejobs.Options{Clock: clk, Log: discard()})
	held := func(ctx context.Context, job sqlitejobs.Job[struct{}]) error { return nil }
	k := r.admin.Kind("held", held)
	sqlitetest.Migrate(t, r.pool, r.admin.Migrations())
	for range jobs {
		if _, err := k.Enqueue(ctx, r.pool, struct{}{}); err != nil {
			t.Fatal(err)
		}
	}
	due := declaredAt(t, "qDue = sqlite.NewQuery")
	for _, name := range []string{"c1", "c2"} {
		cl := &claimer{name: name, read: make(chan struct{}), release: make(chan struct{}), started: make(chan struct{}, jobs)}
		hold := func(ctx context.Context, e sqlite.Event) {
			if !strings.HasPrefix(e.Where, due) {
				return
			}
			select {
			case cl.read <- struct{}{}:
			case <-r.ctx.Done():
				return
			}
			select {
			case <-cl.release:
			case <-r.ctx.Done():
			}
		}
		pool := open(t, path, hold)
		cl.c = sqlitejobs.NewWith(pool, sqlitejobs.Options{Clock: clk, Log: discard()})
		cl.c.Kind("held", func(ctx context.Context, job sqlitejobs.Job[struct{}]) error {
			cl.started <- struct{}{}
			<-r.ctx.Done() // the job stays running until the test ends
			return r.ctx.Err()
		})
		r.cl[name] = cl
	}
	// Ends every held claim and handler before the pools are closed.
	t.Cleanup(func() {
		cancel()
		done := make(chan struct{})
		go func() { r.wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("a claim's Work did not end after the test")
		}
	})
	r.observe("")
	return r
}

func open(t *testing.T, path string, ob sqlite.Observer) *sqlite.Pool {
	o := sqlite.Options{BusyTimeout: 10 * time.Second, Log: discard()}
	if ob != nil {
		o.Observers = []sqlite.Observer{ob}
	}
	p := sqlite.Open(path, o)
	t.Cleanup(func() { p.Close() })
	return p
}

func (r *rig) state() map[string]any {
	var available, running, paused int
	err := r.pool.QueryRowContext(context.Background(), `SELECT
		(SELECT count(*) FROM bites_jobs WHERE state = 'available'),
		(SELECT count(*) FROM bites_jobs WHERE state = 'running'),
		(SELECT count(*) FROM bites_jobs_queues WHERE queue = $1 AND paused_at IS NOT NULL)`, queue).Scan(&available, &running, &paused)
	if err != nil {
		r.t.Fatal(err)
	}
	return map[string]any{"available": available, "running": running, "paused": paused == 1}
}

func (r *rig) observe(action string) { r.rec.Observe(action, r.state()) }

// inTx runs f in a transaction of the operator's pool and commits it.
func (r *rig) inTx(f func(tx *sql.Tx) error) {
	tx, err := r.pool.BeginTx(context.Background(), nil)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := f(tx); err != nil {
		_ = tx.Rollback()
		r.t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		r.t.Fatal(err)
	}
}

// step drives the real code through the model's action, by claimer c for Read and Claim.
func (r *rig) step(action, c string) {
	switch action {
	case "Pause":
		// In a transaction of the operator's, as an application pauses beside a write of its own: the
		// model's Pause is its commit, which is when the claims see it.
		r.inTx(func(tx *sql.Tx) error {
			_, err := r.admin.Pause(context.Background(), tx, queue, "the spec's Pause")
			return err
		})
		r.observe("Pause")
	case "Resume":
		r.inTx(func(tx *sql.Tx) error { return r.admin.Resume(context.Background(), tx, queue) })
		r.observe("Resume")
	case "Read":
		r.readOf(c)
	case "Claim":
		r.claimOf(c)
	default:
		r.t.Fatalf("the model took %q, which this test does not drive", action)
	}
}

// readOf starts a claim of c (a Work on a goroutine) and waits until its qDue has run. When the read
// found nothing to claim, the claim is let go at once: it ends without a transaction.
func (r *rig) readOf(c string) {
	cl := r.cl[c]
	if cl.worked != nil {
		r.t.Fatalf("%s reads while its last claim is still held; the run so far:\n%s", c, r.rec.String())
	}
	worked := make(chan struct{})
	cl.worked = worked
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer close(worked)
		cl.c.Work(r.ctx)
	}()
	select {
	case <-cl.read:
	case <-time.After(15 * time.Second):
		r.t.Fatalf("%s's claim did not reach its read", c)
	}
	r.reads[c]++
	st := r.state()
	r.rec.Observe("Read", st)
	if st["available"].(int) == 0 || st["paused"].(bool) {
		cl.release <- struct{}{}
		r.waitWork(cl)
	}
}

// claimOf lets c's held claim run its transaction and waits for what it took: a handler that
// starts, or a Work that returns having taken nothing.
func (r *rig) claimOf(c string) {
	cl := r.cl[c]
	if cl.worked == nil {
		r.t.Fatalf("the model's %s claims with no read held; the run so far:\n%s", c, r.rec.String())
	}
	cl.release <- struct{}{}
	select {
	case <-cl.started:
		cl.worked = nil // its Work runs the held job until the test ends
	case <-cl.worked:
		cl.worked = nil
	case <-time.After(15 * time.Second):
		r.t.Fatalf("%s's claim neither took a job nor returned", c)
	}
	r.observe("Claim")
}

func (r *rig) waitWork(cl *claimer) {
	select {
	case <-cl.worked:
		cl.worked = nil
	case <-time.After(15 * time.Second):
		r.t.Fatalf("%s's Work did not return after a read that found nothing", cl.name)
	}
}

// claimerOf is the claimer an action of the model's step from a to b was taken by: the one whose
// entry of reads or phase changed.
func claimerOf(a, b spectest.Step) string {
	for _, v := range []string{"reads", "phase"} {
		pa, pb := parseFn(a.State[v]), parseFn(b.State[v])
		for k, x := range pb {
			if pa[k] != x {
				return k
			}
		}
	}
	return ""
}

// parseFn reads a TLA+ function of the claimers, such as (c1 :> "idle" @@ c2 :> "read").
func parseFn(v string) map[string]string {
	out := map[string]string{}
	v = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(v), "("), ")")
	for _, p := range strings.Split(v, "@@") {
		k, x, ok := strings.Cut(p, ":>")
		if ok {
			out[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(x), `"`)
		}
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
				for i := 1; i < len(trace); i++ {
					who := claimerOf(trace[i-1], trace[i])
					if (trace[i].Action == "Read" || trace[i].Action == "Claim") && who == "" {
						t.Fatalf("the model's step %d (%s) names no claimer: %v", i, trace[i].Action, trace[i].State)
					}
					r.step(trace[i].Action, who)
				}
				spectest.Conform(t, f, c, &r.rec)
			})
		}
	}
}

func TestTheCodeFollowsTheModelInSeededRandomOrders(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	c := f.ConfigNamed(t, "SqlitePause.cfg")
	for seed := uint64(1); seed <= 16; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			rnd := rand.New(rand.NewPCG(seed, 122))
			r := newRig(t)
			pauses := 0
			for range 12 {
				type choice struct{ action, c string }
				var cs []choice
				st := r.state()
				if pauses < 2 {
					cs = append(cs, choice{"Pause", ""})
				}
				if st["paused"].(bool) {
					cs = append(cs, choice{"Resume", ""})
				}
				for _, name := range []string{"c1", "c2"} {
					if r.cl[name].worked != nil {
						cs = append(cs, choice{"Claim", name})
					} else if r.reads[name] < maxReads {
						cs = append(cs, choice{"Read", name})
					}
				}
				if len(cs) == 0 {
					break
				}
				ch := cs[rnd.IntN(len(cs))]
				if ch.action == "Pause" {
					pauses++
				}
				r.step(ch.action, ch.c)
			}
			spectest.Conform(t, f, c, &r.rec)
		})
	}
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }
