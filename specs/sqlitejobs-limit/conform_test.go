// Package sqlitejobslimit checks modules/sqlite/jobs against SqliteKeyLimit.tla (ADR 0096): it drives
// the real claims of Workers on a SQLite file through every run the model gives for a planted bug,
// and through seeded random orders, and checks that what the database went through is a behaviour
// of the spec.
//
// Each of the model's claims is the first claim of a Worker started on a pool of its own on the
// file, as a process of its own: Worker.Run claims at once, as many jobs as its queue has workers
// (the model's Batch), and claims again only on a tick of Options.Clock, which the test never
// advances, or when a job of its own ends, which none does while the test runs, since each handler
// holds its job until the test ends. It also claims again at once after a claim that came short and
// took a job with a limit key; the test never lets that second claim past its read. The claim's two statements cannot be stopped between from
// outside, so the pool is opened with an Options.Observers function, which modules/sqlite exports:
// it holds the claim once its qDue read has run (the model's Read) until the test lets its
// transaction run (the model's Claim), and says when qClaim has run, after which the test waits for
// the write lock, so it reads the rows once the claim has committed. A job's row ends (the model's
// End) by Queue.Cancel from an operator's Queue on another pool, which frees its place while its
// handler still runs: the limit counts rows, not handlers.
package sqlitejobslimit

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/jobs"
	"github.com/nevindra/bites/modules/sqlite/sqlitetest"
	"github.com/nevindra/bites/specs/spectest"
)

var (
	jobNames   = []string{"j1", "j2", "j3"} // Jobs of the configurations
	claimNames = []string{"k1", "k2", "k3"} // Claims of the configurations
)

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// constant reads an integer constant of a configuration.
func constant(t *testing.T, c spectest.Config, name string) int {
	b, err := os.ReadFile(c.Path)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\s*` + name + `\s*=\s*(\d+)\s*$`).FindSubmatch(b)
	if m == nil {
		t.Fatalf("%s sets no %s", c.Base(), name)
	}
	n, _ := strconv.Atoi(string(m[1]))
	return n
}

// declaredAt is the Where an Event gives for the package-level statement of jobs.go whose
// declaration contains decl, as "jobs.go:<line> ".
func declaredAt(t *testing.T, decl string) string {
	f, err := os.Open(filepath.Join(spectest.Root(), "modules", "sqlite", "jobs", "jobs.go"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for line := 1; sc.Scan(); line++ {
		if strings.Contains(sc.Text(), decl) {
			return fmt.Sprintf("jobs.go:%d ", line)
		}
	}
	t.Fatalf("modules/sqlite/jobs/jobs.go declares no %q: the test holds the claim at that statement; move it with the code", decl)
	return ""
}

// claim is one Worker, started for the model's Read of its claim.
type claim struct {
	read    chan struct{} // its qDue has run and waits on release
	release chan struct{}
	took    chan struct{} // its qClaim has run, in its transaction
	stopped chan struct{}
	stop    context.CancelFunc
	state   string // "waiting", "read", "done"
}

type rig struct {
	t      *testing.T
	ctx    context.Context
	path   string
	clk    *bitetest.Clock
	pool   *sqlite.Pool // the operator's pool, which the test reads the rows on
	admin  *jobs.Queue  // the operator's Cancel
	ids    map[string]uuid.UUID
	claims map[string]*claim
	batch  int
	limit  int
	due    string
	took   string
	rec    spectest.Recorder
	wg     sync.WaitGroup
}

func newRig(t *testing.T, batch, limit int) *rig {
	ctx, cancel := context.WithCancel(context.Background())
	r := &rig{t: t, ctx: ctx, path: filepath.Join(t.TempDir(), "jobs.db"), clk: bitetest.NewClock(), ids: map[string]uuid.UUID{}, claims: map[string]*claim{}, batch: batch, limit: limit}
	r.due = declaredAt(t, "qDue = sqlite.NewQuery")
	r.took = declaredAt(t, "qClaim = sqlite.NewQuery")
	r.pool = open(t, r.path, nil)
	r.admin = jobs.NewWith(r.pool, jobs.Options{Clock: r.clk, Log: discard()})
	k := r.kind(r.admin)
	sqlitetest.Migrate(t, r.pool, r.admin.Migrations())
	for _, j := range jobNames {
		e, err := k.Enqueue(ctx, r.pool, struct{}{}, jobs.EnqueueOptions{LimitKey: "alice"})
		if err != nil {
			t.Fatal(err)
		}
		r.ids[j] = e.ID
		r.clk.Advance(time.Millisecond) // the jobs are due in the order they were enqueued
	}
	for _, k := range claimNames {
		r.claims[k] = &claim{state: "waiting"}
	}
	// Stops every Worker, whose held handlers then return, before the pools are closed.
	t.Cleanup(func() {
		cancel()
		for _, c := range r.claims {
			if c.stop != nil {
				c.stop()
			}
		}
		done := make(chan struct{})
		go func() { r.wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("a Worker did not stop after the test")
		}
	})
	r.observe("")
	return r
}

// kind registers the limited kind on q: its handler holds its job until the job's ctx ends.
func (r *rig) kind(q *jobs.Queue) *jobs.Kind[struct{}] {
	return q.Kind("upload", func(ctx context.Context, job jobs.Job[struct{}]) error {
		<-ctx.Done()
		return ctx.Err()
	}, jobs.KindOptions{MaxRunningPerKey: r.limit})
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
	status := map[string]any{}
	for j, id := range r.ids {
		rec, err := r.admin.Get(context.Background(), id)
		if err != nil {
			r.t.Fatal(err)
		}
		switch rec.State {
		case jobs.StateAvailable, jobs.StateRunning:
			status[j] = string(rec.State)
		default:
			status[j] = "done"
		}
	}
	return map[string]any{"status": status}
}

func (r *rig) observe(action string) { r.rec.Observe(action, r.state()) }

// start starts claim k's Worker, which claims at once, and waits until its qDue has run.
func (r *rig) start(k string) {
	c := r.claims[k]
	c.read, c.release, c.took, c.stopped = make(chan struct{}), make(chan struct{}), make(chan struct{}, 1), make(chan struct{})
	ctx, stop := context.WithCancel(context.Background())
	c.stop = stop
	hold := func(_ context.Context, e sqlite.Event) {
		switch {
		case strings.HasPrefix(e.Where, r.due):
			select {
			case c.read <- struct{}{}:
			case <-ctx.Done():
				return
			}
			select {
			case <-c.release:
			case <-ctx.Done():
			}
		case strings.HasPrefix(e.Where, r.took):
			select {
			case c.took <- struct{}{}:
			default:
			}
		}
	}
	q := jobs.NewWith(open(r.t, r.path, hold), jobs.Options{
		Queues: map[string]int{jobs.DefaultQueue: r.batch}, Clock: r.clk, StopWait: 10 * time.Millisecond, Log: discard(),
	})
	r.kind(q)
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer close(c.stopped)
		q.Worker().Run(ctx)
	}()
	select {
	case <-c.read:
	case <-time.After(15 * time.Second):
		r.t.Fatalf("claim %s's Worker did not reach its read", k)
	}
}

// step drives the real code through the model's action, of claim or job who.
func (r *rig) step(action, who string) {
	switch action {
	case "Read":
		r.start(who)
		st := r.state()
		r.rec.Observe("Read", st)
		c := r.claims[who]
		if !slices.Contains(values(st), "available") {
			// Nothing is due: the Worker's claim ends without a transaction, as the model's.
			c.release <- struct{}{}
			c.state = "done"
			return
		}
		c.state = "read"
	case "Claim":
		c := r.claims[who]
		if c.state != "read" {
			r.t.Fatalf("the model's claim %s takes jobs with no read held; the run so far:\n%s", who, r.rec.String())
		}
		c.release <- struct{}{}
		select {
		case <-c.took:
		case <-time.After(15 * time.Second):
			r.t.Fatalf("claim %s's transaction did not run qClaim", who)
		}
		// The claim's transaction holds the write lock until it commits: wait for it.
		tx, err := r.pool.BeginTx(context.Background(), nil)
		if err != nil {
			r.t.Fatal(err)
		}
		tx.Rollback()
		c.state = "done"
		r.observe("Claim")
	case "End":
		if err := r.admin.Cancel(context.Background(), r.pool, r.ids[who]); err != nil {
			r.t.Fatal(err)
		}
		r.observe("End")
	default:
		r.t.Fatalf("the model took %q, which this test does not drive (a handler is held until the test ends)", action)
	}
}

func values(st map[string]any) []string {
	var out []string
	for _, v := range st["status"].(map[string]any) {
		out = append(out, v.(string))
	}
	return out
}

// actorOf is the claim or job an action of the model's step from a to b was taken by: the one whose
// entry of phase or status changed.
func actorOf(a, b spectest.Step) string {
	for _, v := range []string{"phase", "status"} {
		pa, pb := parseFn(a.State[v]), parseFn(b.State[v])
		for k, x := range pb {
			if pa[k] != x {
				return k
			}
		}
	}
	return ""
}

// parseFn reads a TLA+ function of model values, such as (k1 :> "read" @@ k2 :> "waiting").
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
				r := newRig(t, constant(t, c, "Batch"), constant(t, c, "Limit"))
				for i := 1; i < len(trace); i++ {
					r.step(trace[i].Action, actorOf(trace[i-1], trace[i]))
				}
				spectest.Conform(t, f, c, &r.rec)
			})
		}
	}
}

func TestTheCodeFollowsTheModelInSeededRandomOrders(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	for _, name := range []string{"SqliteKeyLimit.cfg", "LimitTwo.cfg"} {
		c := f.ConfigNamed(t, name)
		for seed := uint64(1); seed <= 8; seed++ {
			t.Run(fmt.Sprintf("%s/seed=%d", name, seed), func(t *testing.T) {
				rnd := rand.New(rand.NewPCG(seed, 122))
				r := newRig(t, constant(t, c, "Batch"), constant(t, c, "Limit"))
				for range 10 {
					type choice struct{ action, who string }
					var cs []choice
					for _, k := range claimNames {
						switch r.claims[k].state {
						case "waiting":
							cs = append(cs, choice{"Read", k})
						case "read":
							cs = append(cs, choice{"Claim", k})
						}
					}
					st := r.state()["status"].(map[string]any)
					for _, j := range jobNames {
						if st[j] == "running" {
							cs = append(cs, choice{"End", j})
						}
					}
					if len(cs) == 0 {
						break
					}
					ch := cs[rnd.IntN(len(cs))]
					r.step(ch.action, ch.who)
				}
				spectest.Conform(t, f, c, &r.rec)
			})
		}
	}
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }
