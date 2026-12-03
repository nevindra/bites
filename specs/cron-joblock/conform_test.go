// Package cronjoblock checks bites.Cron with a JobLock against CronJobLock.tla (ADR 0096): it drives
// the real job, on several Apps that share one NewMemoryJobLock, through every run the model gives
// for a planted bug that the exported API can hold, and through seeded random orders, and checks
// that what the code did is a behaviour of the spec.
//
// It uses only what bites exports. Time is a bitetest.Clock of each App under a skew the host
// "steps" (a paused process, a clock set back), which is how an instance's clock reads a different
// time from the one its timers fire on. The lock each App gets is a recording wrapper of the shared
// MemoryJobLock that holds a Claim until the test lets it through, so the step between a run that
// has started and its claim can be taken one at a time; the job's function is held on a channel
// the way the handler of the pgjobs conformance is.
//
// What the spec's variables are read from: the timer the job armed on the clock (Pending and Next
// of the clock the App was given), the Claim the job made and the lock's answer, the calls of the
// job's function with their ScheduledAt, and the goroutines of cronJob.run (the job's own "a run
// is going", read from the stack: a run that has started and not yet called the lock or the
// function is only visible there). The clock's base and the host's skew are the inputs the test
// moves.
package cronjoblock

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/specs/spectest"
)

const (
	occs    = 5 // K of CronJobLock.cfg
	maxBase = 2 // MaxBase of CronJobLock.cfg
	unit    = time.Minute
	noEnd   = -99
)

var errStore = errors.New("the lock store failed, as the model's step said")

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// instClock is the clock of one instance: a bitetest.Clock that its timers fire on, read under the
// skew the host gave it, as the clock of a laptop that was suspended or whose time was set back.
type instClock struct {
	*bitetest.Clock
	skew atomic.Int64 // in units
}

func (c *instClock) Now() time.Time { return c.Clock.Now().Add(time.Duration(c.skew.Load()) * unit) }

// epoch is where every instance's clock reads at the beginning.
var epoch = bitetest.NewClock().Now()

func start() time.Time { return epoch }

func units(d time.Duration) int { return int(d / unit) }

// heldLock is the lock of one instance: the shared MemoryJobLock behind a gate the test opens.
type heldLock struct {
	inner   bites.JobLock
	wait    atomic.Int32 // Claims that are waiting for the test
	entered atomic.Int64 // Claims that have been made
	ctx     atomic.Pointer[context.Context]
	gate    chan bool // true: the store fails; closed at the end of the test
	res     chan claimResult
}

type claimResult struct {
	occ     int
	granted bool
	end     int // when the claim ends, on the caller's clock, in units from the start
}

func (h *heldLock) Claim(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	h.ctx.Store(&ctx)
	h.entered.Add(1)
	h.wait.Add(1)
	fail, open := <-h.gate
	h.wait.Add(-1)
	at := key[strings.LastIndex(key, "@")+1:]
	unix, _ := strconv.ParseInt(at, 10, 64)
	res := claimResult{occ: units(time.Unix(unix, 0).Sub(start()))}
	if !open || fail {
		h.res <- res
		return true, errStore // an error with true must still not run the job
	}
	ok, err := h.inner.Claim(ctx, key, ttl)
	if ok && err == nil {
		res.granted, res.end = true, units(bites.Now(ctx).Sub(start())+ttl)
	}
	h.res <- res
	return ok, err
}

// inst is one instance of the application: an App with the Cron job, its clock and its lock.
type inst struct {
	name    string
	clk     *instClock
	app     *bites.App
	lock    *heldLock
	jumps   int
	stopped bool
	down    chan error // the Shutdown of an End, until it returns

	mu  sync.Mutex
	ran map[int]int // the occurrences fn was called for, from ScheduledAt

	fnIn    atomic.Bool
	fnCtx   atomic.Pointer[context.Context]
	release chan struct{}
}

func (n *inst) fn(ctx context.Context) error {
	occ := units(bites.ScheduledAt(ctx).Sub(start()))
	n.mu.Lock()
	n.ran[occ]++
	n.mu.Unlock()
	n.fnCtx.Store(&ctx)
	n.fnIn.Store(true)
	<-n.release // held until the test says the run ends; a job that ignores its ctx
	n.fnIn.Store(false)
	return nil
}

func (n *inst) phase() string {
	switch {
	case n.fnIn.Load():
		return "running"
	case n.lock.wait.Load() > 0:
		return "claiming"
	}
	return "idle"
}

func (n *inst) base() int    { return units(n.clk.Clock.Now().Sub(start())) }
func (n *inst) reading() int { return n.base() + int(n.clk.skew.Load()) }

// runGoroutines counts the runs the jobs of this process have going: a goroutine in cronJob.run.
func runGoroutines() int {
	buf := make([]byte, 1<<16)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return strings.Count(string(buf[:n]), "bites.(*cronJob).run(")
		}
		buf = make([]byte, 2*len(buf))
	}
}

// quietGoroutines is the number of goroutines once those that have returned have exited.
func quietGoroutines() int {
	prev := runtime.NumGoroutine()
	for stable := 0; stable < 4; {
		runtime.Gosched()
		time.Sleep(100 * time.Microsecond)
		if n := runtime.NumGoroutine(); n == prev {
			stable++
		} else {
			stable, prev = 0, n
		}
	}
	return prev
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Microsecond)
	}
}

// rig is the instances a and b, one shared lock, and the recording of a run.
type rig struct {
	t     *testing.T
	in    map[string]*inst
	names []string
	rec   spectest.Recorder
	ends  map[int]int // the end of the claim of each occurrence, from the lock's answers
}

func newRig(t *testing.T) *rig {
	t.Helper()
	if n := runGoroutines(); n != 0 {
		t.Fatalf("%d runs of a Cron job are still going from an earlier test", n)
	}
	r := &rig{t: t, in: map[string]*inst{}, names: []string{"a", "b"}, ends: map[int]int{}}
	shared := bites.NewMemoryJobLock()
	for _, name := range r.names {
		n := &inst{name: name, clk: &instClock{Clock: bitetest.NewClock()}, ran: map[int]int{}, release: make(chan struct{})}
		n.lock = &heldLock{inner: shared, gate: make(chan bool), res: make(chan claimResult, 1)}
		n.app = bites.New(bites.WithClock(n.clk), bites.WithLogger(slog.New(slog.DiscardHandler)))
		n.app.Service(bites.Cron("report", "* * * * *", time.UTC, n.fn, bites.CronOptions{Lock: n.lock}))
		bitetest.Start(t, n.app)
		r.in[name] = n
	}
	// Registered after Start, so it runs before Start's shutdown: it lets every held call go.
	t.Cleanup(func() {
		for _, n := range r.in {
			close(n.lock.gate)
			close(n.release)
		}
		for _, n := range r.in {
			if n.down != nil {
				select {
				case <-n.down:
				case <-time.After(10 * time.Second):
					t.Errorf("the Shutdown of %s did not return", n.name)
				}
			}
		}
		eventually(t, "the runs to end", func() bool { return runGoroutines() == 0 })
	})
	eventually(t, "the jobs to arm their timers", func() bool {
		for _, n := range r.in {
			if n.clk.Pending() != 1 {
				return false
			}
		}
		return true
	})
	r.observe("")
	return r
}

// state is the spec's variables read from the code, as the recording takes them.
func (r *rig) state() map[string]any {
	per := func(f func(*inst) any) map[string]any {
		m := map[string]any{}
		for _, name := range r.names {
			m[name] = f(r.in[name])
		}
		return m
	}
	ends := make([]int, occs)
	for k := range ends {
		ends[k] = noEnd
		if e, ok := r.ends[k+1]; ok {
			ends[k] = e
		}
	}
	return map[string]any{
		"base":    per(func(n *inst) any { return n.base() }),
		"skew":    per(func(n *inst) any { return int(n.clk.skew.Load()) }),
		"jumps":   per(func(n *inst) any { return n.jumps }),
		"live":    per(func(n *inst) any { return n.clk.Pending() > 0 }),
		"fireAt":  per(func(n *inst) any { return n.fireAt() }),
		"phase":   per(func(n *inst) any { return n.phase() }),
		"stopped": per(func(n *inst) any { return n.stopped }),
		"ran": per(func(n *inst) any {
			n.mu.Lock()
			defer n.mu.Unlock()
			out := make([]int, occs)
			for k := range out {
				out[k] = n.ran[k+1]
			}
			return out
		}),
		"lockEnd": ends,
	}
}

func (n *inst) fireAt() int {
	when, ok := n.clk.Next()
	if !ok {
		return 0
	}
	return units(when.Sub(start()))
}

func (r *rig) observe(action string) { r.rec.Observe(action, r.state()) }

// step takes the model's action for instance name in the code and records it. An action the code
// cannot take now (a planted run that went on where the code refused) is not taken and not recorded.
func (r *rig) step(action, name string, delta int) {
	n := r.in[name]
	switch action {
	case "Advance":
		// Advance runs the timers that fall due on this goroutine, and a run the job decides on is
		// a goroutine it starts before Advance returns; it is not in a stack dump until it has run,
		// so it is counted as a goroutine that is new.
		before, asked := quietGoroutines(), n.lock.entered.Load()
		n.clk.Advance(unit)
		if started := runtime.NumGoroutine() - before; started > 0 {
			// Each run that started asks the lock first.
			eventually(r.t, "the runs to ask the lock", func() bool { return n.lock.entered.Load() >= asked+int64(started) })
		}
	case "Jump":
		n.clk.skew.Add(int64(delta))
		n.jumps++
	case "ClaimStep", "ClaimError":
		if n.phase() != "claiming" {
			return
		}
		before := runGoroutines()
		n.lock.gate <- action == "ClaimError"
		res := <-n.lock.res
		if res.granted {
			r.ends[res.occ] = res.end
			eventually(r.t, "fn to be called", func() bool { return n.fnIn.Load() })
		} else {
			eventually(r.t, "the run to end", func() bool { return runGoroutines() == before-1 })
		}
	case "Finish":
		if n.phase() != "running" {
			return
		}
		before := runGoroutines()
		n.release <- struct{}{}
		eventually(r.t, "the run to end", func() bool { return runGoroutines() == before-1 })
	case "End":
		if n.stopped {
			return
		}
		r.end(n)
	default:
		r.t.Fatalf("the model took %q, which this test does not drive", action)
	}
	r.observe(action)
}

// end stops the Service of n: the App's Shutdown, which cancels the job's ctx, stops its timer and
// waits for the run in progress. A run that is held by the test keeps Shutdown waiting, so the
// Shutdown is left running and the test takes the run's own steps, as the model does.
func (r *rig) end(n *inst) {
	ph := n.phase()
	n.down = make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	r.t.Cleanup(cancel)
	go func() { n.down <- n.app.Shutdown(ctx) }()
	switch ph {
	case "idle":
		if err := <-n.down; err != nil {
			r.t.Fatal(err)
		}
		n.down <- nil
	case "claiming":
		eventually(r.t, "the job's ctx to be cancelled", func() bool { return (*n.lock.ctx.Load()).Err() != nil })
	case "running":
		eventually(r.t, "the job's ctx to be cancelled", func() bool { return (*n.fnCtx.Load()).Err() != nil })
	}
	eventually(r.t, "the timer to be stopped", func() bool { return n.clk.Pending() == 0 })
	n.stopped = true
}

// settle takes the steps that end every run in progress, so a planted run ends on a state where
// the promise the plant breaks can be read from the code.
func (r *rig) settle() {
	for _, name := range r.names {
		r.step("ClaimStep", name, 0)
	}
	for _, name := range r.names {
		r.step("Finish", name, 0)
	}
}

var perInstRe = regexp.MustCompile(`(\w+) :> ("[^"]*"|-?\w+|<<[^>]*>>)`)

// perInst reads a TLA+ function over the instances, such as (a :> 1 @@ b :> 0).
func perInst(v string) map[string]string {
	out := map[string]string{}
	for _, m := range perInstRe.FindAllStringSubmatch(v, -1) {
		out[m[1]] = m[2]
	}
	return out
}

// whoAndDelta says which instance took the step from a to b, and how far a Jump stepped its clock.
func whoAndDelta(a, b spectest.Step) (string, int) {
	for _, key := range []string{"base", "skew", "phase", "stopped", "inflight", "staleLeft"} {
		x, y := perInst(a.State[key]), perInst(b.State[key])
		for name, v := range y {
			if x[name] != v {
				if key == "skew" {
					p, _ := strconv.Atoi(x[name])
					q, _ := strconv.Atoi(v)
					return name, q - p
				}
				return name, 0
			}
		}
	}
	return "", 0
}

func TestTheCodeFollowsEveryRunTheModelGivesForAPlantedBug(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	c := f.ConfigNamed(t, "CronJobLock.cfg")
	{
		for _, plant := range c.Plants {
			t.Run(c.Base()+"/"+plant, func(t *testing.T) {
				trace := spectest.PlantedRun(t, f, c, plant)
				r := newRig(t)
				for i := 1; i < len(trace); i++ {
					name, delta := whoAndDelta(trace[i-1], trace[i])
					act := trace[i].Action
					if act == "StaleFire" || act == "LateFire" {
						// A callback of a timer that was replaced or stopped cannot be made to arrive
						// from outside (the clock's own timers never deliver twice or after Stop):
						// the core's tests hold it, TestACronTimerOfAnEarlierArmingIsIgnored and
						// TestACronTimerCallbackThatWasAlreadyStartedWhenTheServiceStoppedStartsNoRun.
						t.Logf("the model's step %s(%s) is held by a core test, not by this one", act, name)
						break
					}
					r.step(act, name, delta)
				}
				r.settle()
				spectest.Conform(t, f, c, &r.rec)
			})
		}
	}
}

func TestTheCodeFollowsTheModelInSeededRandomOrders(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	c := f.ConfigNamed(t, "CronJobLock.cfg")
	for seed := uint64(1); seed <= 24; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			rnd := rand.New(rand.NewPCG(seed, 92))
			r := newRig(t)
			for range 18 {
				r.randomStep(rnd)
			}
			r.settle()
			spectest.Conform(t, f, c, &r.rec)
		})
	}
}

// randomStep takes one step the code can take now, chosen by rnd.
func (r *rig) randomStep(rnd *rand.Rand) {
	type choice struct {
		action, name string
		delta        int
	}
	var cs []choice
	for _, name := range r.names {
		n := r.in[name]
		if n.base() < maxBase {
			cs = append(cs, choice{"Advance", name, 0})
		}
		if n.jumps < 1 {
			for _, d := range []int{-1, 2} {
				if n.reading()+d >= 0 {
					cs = append(cs, choice{"Jump", name, d})
				}
			}
		}
		switch n.phase() {
		case "claiming":
			cs = append(cs, choice{"ClaimStep", name, 0}, choice{"ClaimStep", name, 0}, choice{"ClaimError", name, 0})
		case "running":
			cs = append(cs, choice{"Finish", name, 0})
		}
		if !n.stopped && rnd.IntN(6) == 0 { // a stop ends the run's story, so it is chosen less often
			cs = append(cs, choice{"End", name, 0})
		}
	}
	if len(cs) == 0 {
		return
	}
	ch := cs[rnd.IntN(len(cs))]
	r.step(ch.action, ch.name, ch.delta)
}
