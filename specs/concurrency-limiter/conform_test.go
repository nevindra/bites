// Package concurrencylimiter checks limit.Concurrency, the concurrency limiter of the core, against
// ConcurrencyLimiter.tla (ADR 0096): it drives the real limiter, behind a real app, through every
// run the model gives for a planted bug that can be played from outside, and through seeded random
// orders, and checks that what the limiter's own counts went through is a behaviour of the spec.
//
// It uses only what bites exports: requests on bitetest connections whose handlers are held on
// channels, bitetest.Clock moved by WithClock, App.Shutdown, a client that closes its connection,
// and Concurrency.Stats, which is where every recorded value is read. One order needs a
// request to finish between a waiting request's look at the running count and its join of the
// backlog; the clock the app is given calls a function there (wait reads the time at that point).
package concurrencylimiter

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/servehook"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/specs/spectest"
)

const (
	maxRequests = 3                      // Requests of the configurations
	maxWait     = time.Second            // ConcurrencyOptions.MaxWait of every run
	arrivalGap  = 200 * time.Millisecond // clock time between two arrivals, so deadlines differ
	expireStep  = 50 * time.Millisecond  // clock time an expiry moves at a time
	settleLimit = 5 * time.Second        // real time a step may take before the test fails
	hidden      = 8                      // steps of the model that may happen between two observations
)

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// hookClock is the app's clock: bitetest.Clock, which calls a function once, the first time the
// limiter's wait reads the time. That is after wait's first look at the running count and before
// the waiter joins the backlog, with the limiter's lock held.
type hookClock struct {
	bites.Clock
	hook atomic.Pointer[func()]
}

func (c *hookClock) Now() time.Time {
	if h := c.hook.Load(); h != nil && inLimiterWait() && c.hook.CompareAndSwap(h, nil) {
		(*h)()
	}
	return c.Clock.Now()
}

func inLimiterWait() bool {
	pcs := make([]uintptr, 24)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		f, more := frames.Next()
		if strings.HasSuffix(f.Function, "(*Concurrency).wait") {
			return true
		}
		if !more {
			return false
		}
	}
}

type in struct {
	ID bites.Opt[string] `query:"id"`
}

type out struct{}

// rig is one limiter behind one app, and the requests sent to it. Request n of the run is r<n> of
// the model. Its own fields (status, queue) decide which step the driver can take next; every
// value recorded for the model is read from Stats.
type rig struct {
	t     *testing.T
	app   *bites.App
	srv   *bitetest.Client
	fake  *bitetest.Clock
	clk   *hookClock
	lim   *limit.Concurrency
	limit int

	gates [maxRequests + 1]chan struct{}
	ran   [maxRequests + 1]atomic.Bool
	stop  chan struct{}

	conns  [maxRequests + 1]net.Conn
	status [maxRequests + 1]string // "", "running", "queued", "refused", "ended"
	queue  []int                   // the requests that wait, head first
	next   int                     // the next request to send
	drain  chan error              // Shutdown's result, once it started
	rec    spectest.Recorder
	ops    []string // the steps taken, for the log
}

func newRig(t *testing.T, slots, backlog int) *rig {
	r := &rig{t: t, limit: slots, stop: make(chan struct{}), next: 1}
	r.fake = bitetest.NewClock()
	r.clk = &hookClock{Clock: r.fake}
	o := limit.ConcurrencyOptions{Name: "spec", Limit: slots, Backlog: backlog, MaxWait: maxWait}
	if backlog == 0 {
		o = limit.ConcurrencyOptions{Name: "spec", Limit: slots, NoBacklog: true}
	}
	r.lim = limit.NewConcurrency(o)
	for i := range r.gates {
		r.gates[i] = make(chan struct{})
	}
	r.app = bites.New(bites.Options{Clock: r.clk, Logger: discard()})

	r.app.Public().Get("/r", r.handle, bites.Use(r.lim))
	r.srv = bitetest.New(t, r.app)
	t.Cleanup(func() {
		close(r.stop)
		if r.drain != nil {
			select {
			case <-r.drain:
			case <-time.After(10 * time.Second):
				t.Error("Shutdown did not return after every request ended")
			}
		}
	})
	r.observe()
	return r
}

func (r *rig) handle(ctx context.Context, i in) (out, error) {
	n, _ := strconv.Atoi(i.ID.Or("0"))
	r.ran[n].Store(true)
	select {
	case <-r.gates[n]:
	case <-r.stop:
	}
	return out{}, nil
}

// observe records the limiter's counts, read from Stats, as the variables of the model.
func (r *rig) observe() {
	s := r.lim.Stats()
	r.rec.Observe("", map[string]any{
		"running": s.Running, "waiting": s.Waiting,
		"queued": int(s.Queued), "waited": int(s.Waited),
		"shedFull": int(s.ShedFull), "shedWait": int(s.ShedWait), "shedDrain": int(s.ShedShutdown),
		"left": int(s.Left),
	})
}

// until polls the counts, in real time, until cond holds, and fails the test if it does not in
// settleLimit.
func (r *rig) until(what string, cond func(limit.ConcurrencyStats) bool) limit.ConcurrencyStats {
	r.t.Helper()
	deadline := time.Now().Add(settleLimit)
	for {
		s := r.lim.Stats()
		if cond(s) {
			return s
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("not reached in %v: %s\nthe counts: %+v\nthe run so far:\n%s", settleLimit, what, s, r.rec.String())
		}
		time.Sleep(200 * time.Microsecond)
	}
}

func (r *rig) running() (ids []int) {
	for i := 1; i <= maxRequests; i++ {
		if r.status[i] == "running" {
			ids = append(ids, i)
		}
	}
	return ids
}

func (r *rig) send(id int) {
	r.t.Helper()
	c := r.srv.Conn(fmt.Sprintf("203.0.113.%d:1", id))
	r.conns[id] = c
	fmt.Fprintf(c, "GET /r?id=%d HTTP/1.1\r\nHost: x\r\n\r\n", id)
	r.next = id + 1
}

// answer reads the response of request id, and fails the test when none comes.
func (r *rig) answer(id int) *bitetest.Response {
	r.t.Helper()
	got := make(chan *bitetest.Response, 1)
	go func() { got <- r.srv.ReadResponse(r.conns[id], false) }()
	select {
	case resp := <-got:
		return resp
	case <-time.After(settleLimit):
		r.t.Fatalf("request %d was not answered in %v: %+v\nthe run so far:\n%s", id, settleLimit, r.lim.Stats(), r.rec.String())
		return bitetest.Response{}
	}
}

// settleArrival says what became of request id from what the counts did: it ran, it waits, or it
// was refused.
func (r *rig) settleArrival(id int, before limit.ConcurrencyStats) {
	r.t.Helper()
	s := r.until(fmt.Sprintf("request %d to run, wait or be refused", id), func(s limit.ConcurrencyStats) bool {
		return r.ran[id].Load() || s.Running != before.Running || s.Waiting != before.Waiting ||
			s.ShedFull != before.ShedFull || s.ShedShutdown != before.ShedShutdown
	})
	switch {
	case s.Waiting > before.Waiting:
		r.status[id] = "queued"
		r.queue = append(r.queue, id)
	case s.ShedFull != before.ShedFull || s.ShedShutdown != before.ShedShutdown:
		r.status[id] = "refused"
		if resp := r.answer(id); resp.Status != 503 {
			r.t.Fatalf("request %d was refused and answered %d", id, resp.Status)
		}
	default:
		r.status[id] = "running"
	}
}

// arrive sends the next request.
func (r *rig) arrive() {
	r.t.Helper()
	r.ops = append(r.ops, "arrive")
	id := r.next
	before := r.lim.Stats()
	r.fake.Advance(arrivalGap)
	r.send(id)
	r.settleArrival(id, before)
	r.observe()
}

// arriveRacing sends the next request, and finishes request done inside the limiter's wait, after
// its look at the running count and before its join of the backlog: the slot it frees is one the
// look did not see, and the limiter must not leave the request waiting for it.
func (r *rig) arriveRacing(done int) {
	r.t.Helper()
	r.ops = append(r.ops, "arrive-racing")
	id := r.next
	before := r.lim.Stats()
	r.fake.Advance(arrivalGap)
	var finished atomic.Bool
	hook := func() {
		close(r.gates[done])
		got := make(chan *bitetest.Response, 1)
		go func() { got <- r.srv.ReadResponse(r.conns[done], false) }()
		select {
		case <-got:
			finished.Store(true)
		case <-time.After(settleLimit):
			r.t.Errorf("request %d did not end inside the other's wait", done)
		}
	}
	r.clk.hook.Store(&hook)
	r.send(id)
	r.until(fmt.Sprintf("request %d to run, wait or be refused after request %d freed its slot", id, done), func(s limit.ConcurrencyStats) bool {
		return r.ran[id].Load() || s.Waiting != before.Waiting || s.ShedFull != before.ShedFull || s.ShedShutdown != before.ShedShutdown
	})
	if !finished.Load() {
		r.until("the hook to finish", func(limit.ConcurrencyStats) bool { return finished.Load() })
	}
	r.status[done] = "ended"
	switch s := r.lim.Stats(); {
	case s.Waiting > before.Waiting:
		r.status[id] = "queued"
		r.queue = append(r.queue, id)
	case s.ShedFull != before.ShedFull || s.ShedShutdown != before.ShedShutdown:
		r.status[id] = "refused"
		if resp := r.answer(id); resp.Status != 503 {
			r.t.Fatalf("request %d was refused and answered %d", id, resp.Status)
		}
	default:
		r.status[id] = "running"
	}
	r.observe()
}

// release lets request id's handler return, and waits for the request at the head of the backlog,
// if there is one, to be given the slot.
func (r *rig) release(id int) {
	r.t.Helper()
	r.ops = append(r.ops, "release")
	close(r.gates[id])
	if resp := r.answer(id); resp.Status != 200 {
		r.t.Fatalf("request %d was answered %d", id, resp.Status)
	}
	r.status[id] = "ended"
	if len(r.queue) > 0 {
		head := r.queue[0]
		r.until(fmt.Sprintf("request %d, at the head of the backlog, to be given the slot request %d freed", head, id), func(limit.ConcurrencyStats) bool { return r.ran[head].Load() })
		r.queue = r.queue[1:]
		r.status[head] = "running"
	}
	r.observe()
}

// cancel closes the connection of a waiting request.
func (r *rig) cancel(id int) {
	r.t.Helper()
	r.ops = append(r.ops, "cancel")
	before := r.lim.Stats()
	r.conns[id].Close()
	r.until(fmt.Sprintf("request %d to leave the backlog", id), func(s limit.ConcurrencyStats) bool {
		return s.Left == before.Left+1 && s.Waiting == before.Waiting-1
	})
	r.status[id] = "ended"
	r.queue = removeID(r.queue, id)
	r.observe()
}

// expire moves the clock until the request at the head of the backlog has waited MaxWait and is
// refused. It moves in steps, since the timer of a waiter that joined a moment ago may be set a
// little later than its arrival was seen.
func (r *rig) expire() {
	r.t.Helper()
	r.ops = append(r.ops, "expire")
	before := r.lim.Stats()
	for i := 0; r.lim.Stats().ShedWait == before.ShedWait; i++ {
		if i > 10*int(maxWait/expireStep) {
			r.t.Fatalf("no waiter timed out in %v of clock time, with %d waiting: %+v\nthe run so far:\n%s", time.Duration(i)*expireStep, len(r.queue), r.lim.Stats(), r.rec.String())
		}
		r.fake.Advance(expireStep)
	}
	n := int(r.lim.Stats().ShedWait - before.ShedWait)
	for range n {
		head := r.queue[0]
		r.queue = r.queue[1:]
		r.status[head] = "refused"
		if resp := r.answer(head); resp.Status != 503 {
			r.t.Fatalf("request %d timed out and was answered %d", head, resp.Status)
		}
	}
	r.observe()
}

// shutdown starts App.Shutdown: every waiting request is refused at once.
func (r *rig) shutdown() {
	r.t.Helper()
	r.ops = append(r.ops, "shutdown")
	before := r.lim.Stats()
	r.drain = make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		r.drain <- servehook.Shutdown(r.app, ctx)
	}()
	r.until("the waiting requests to be refused", func(s limit.ConcurrencyStats) bool {
		return int(s.ShedShutdown-before.ShedShutdown) == len(r.queue) && s.Waiting == 0
	})
	for _, id := range r.queue {
		r.status[id] = "refused"
		if resp := r.answer(id); resp.Status != 503 {
			r.t.Fatalf("request %d was told the server is shutting down and answered %d", id, resp.Status)
		}
	}
	r.queue = nil
	r.observe()
}

func removeID(ids []int, id int) []int {
	var out []int
	for _, x := range ids {
		if x != id {
			out = append(out, x)
		}
	}
	return out
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// conform checks the recorded run against cfg with its plants TRUE. Between two observations the
// model may take several steps that no count shows (a request's lock, its join, its wake), so the
// checker is told how many.
func conform(t *testing.T, f spectest.Folder, cfg spectest.Config, rec *spectest.Recorder) {
	t.Helper()
	bin := spectest.Checker(t)
	trace := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(rec.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-hidden", strconv.Itoa(hidden), "-stutter", "-limit", "2000000", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
	cmd.Dir = f.Dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the recorded run of the limiter is not a behaviour of %s under %s (%v):\n%s\nthe run:\n%s", f.Name, cfg.Base(), err, out, rec)
	}
	t.Logf("the recorded run, %d observations, is a behaviour of %s under %s:\n%s", rec.Len(), f.Name, cfg.Base(), rec)
}

// The plants whose runs cannot be played from outside: each step is inside one locked section, or
// is a timer that fires between the end of a wait and the waiter's return to the pool. A core test
// takes the lock itself and plays the order (concurrency_race_internal_test.go).
var heldByCoreTest = map[string]string{
	"DrainRefuses":        "TestARequestThatWouldHaveToWaitAfterDrainIsRefusedAtOnce: a request after Shutdown cannot reach the app",
	"HandOnWhenCancelled": "TestASlotHandedToARequestAsItsContextEndsIsHandedOnAndTheRequestNeverRuns: the grant and the end of the context happen before the request takes the lock",
	"ExpireChecksState":   "TestATimerThatFiresAfterAWaiterWasGrantedItsSlotChangesNothing: the timer's callback runs between the grant and the waiter's wake",
	"PoolGuard":           "TestAWaiterWhoseTimerMayStillFireIsNotGivenBackToThePool: the timer fires between the end of a wait and finish",
	"DrainToken":          "TestAWaiterGivenBackToThePoolHoldsNoTokenInItsChannel: the token sent as the context ends is inside one locked section",
}

var (
	phaseRe  = regexp.MustCompile(`(\w+) :> "([^"]*)"`)
	cancelRe = regexp.MustCompile(`(\w+) :> (TRUE|FALSE)`)
)

// changed is the request whose entry of the function variable v differs between two steps.
func changed(a, b spectest.Step, v string) int {
	parse := func(s string) map[string]string {
		m := map[string]string{}
		for _, x := range phaseRe.FindAllStringSubmatch(s, -1) {
			m[x[1]] = x[2]
		}
		for _, x := range cancelRe.FindAllStringSubmatch(s, -1) {
			m[x[1]] = x[2]
		}
		return m
	}
	pa, pb := parse(a.State[v]), parse(b.State[v])
	for k, vb := range pb {
		if pa[k] != vb {
			n, _ := strconv.Atoi(strings.TrimPrefix(k, "r"))
			return n
		}
	}
	return 0
}

// play drives the limiter through the steps of the model's run that the limiter's counts can show.
// A step the code did not take (the model's run goes on where the limiter refused or queued) is
// left out, and the run records what the limiter did.
func (r *rig) play(trace []spectest.Step, plant string) {
	consumed := map[int]bool{}
	for i := 1; i < len(trace); i++ {
		if consumed[i] {
			continue
		}
		st := trace[i]
		switch st.Action {
		case "ArriveFast", "ArriveSlow":
			if r.drain != nil || r.next > maxRequests {
				continue
			}
			id := changed(trace[i-1], st, "phase")
			var freed []int
			if st.Action == "ArriveSlow" {
				// A Release of another request before this one's Push is inside its wait.
			scan:
				for j := i + 1; j < len(trace); j++ {
					switch trace[j].Action {
					case "Push":
						if changed(trace[j-1], trace[j], "phase") == id {
							break scan
						}
					case "Read":
						if changed(trace[j-1], trace[j], "phase") == id && !strings.Contains(trace[j].State["phase"], fmt.Sprintf(`r%d :> "topush"`, id)) {
							freed = nil
							break scan
						}
					case "Release":
						freed = append(freed, changed(trace[j-1], trace[j], "phase"))
						consumed[j] = true
					}
				}
			}
			if len(freed) > 0 && r.status[freed[0]] == "running" && len(r.queue) == 0 && len(r.running()) == r.limit {
				r.arriveRacing(freed[0])
			} else {
				r.arrive()
			}
		case "Release":
			if id := changed(trace[i-1], st, "phase"); r.status[id] == "running" {
				r.release(id)
			}
		case "Cancel":
			if id := changed(trace[i-1], st, "cancelled"); r.status[id] == "queued" {
				r.cancel(id)
			}
		case "Expire":
			if len(r.queue) > 0 {
				r.expire()
			}
		case "Drain":
			if r.drain == nil {
				r.shutdown()
			}
		}
	}
	if plant == "ArmsTimer" && len(r.queue) > 0 {
		// The planted run is a request that waits and never times out: the code must time it out.
		r.expire()
	}
}

func TestTheCodeFollowsEveryRunTheModelGivesForAPlantedBug(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	for _, c := range f.Configs {
		for _, plant := range c.Plants {
			t.Run(c.Base()+"/"+plant, func(t *testing.T) {
				if why, ok := heldByCoreTest[plant]; ok {
					t.Skipf("%s is held by a test of the core, which fails when its guard is taken out: %s", plant, why)
				}
				trace := spectest.PlantedRun(t, f, c, plant)
				r := newRig(t, 1, 1)
				r.play(trace, plant)
				conform(t, f, c, &r.rec)
			})
		}
	}
}

func TestTheCodeFollowsTheModelInSeededRandomOrders(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	for _, k := range []struct {
		cfg            string
		limit, backlog int
	}{{"ConcurrencyLimiter.cfg", 1, 1}, {"Backlog2.cfg", 1, 2}, {"TwoSlots.cfg", 2, 1}, {"NoBacklog.cfg", 1, 0}} {
		c := f.ConfigNamed(t, k.cfg)
		for seed := uint64(1); seed <= 12; seed++ {
			t.Run(fmt.Sprintf("%s/seed=%d", k.cfg, seed), func(t *testing.T) {
				t.Parallel()
				rnd := rand.New(rand.NewPCG(seed, 91))
				r := newRig(t, k.limit, k.backlog)
				for range 14 {
					if !r.randomStep(rnd) {
						break
					}
				}
				conform(t, f, c, &r.rec)
				t.Logf("steps: %s", strings.Join(r.ops, " "))
			})
		}
	}
}

// randomStep takes one step that the limiter can take now, chosen by rnd.
func (r *rig) randomStep(rnd *rand.Rand) bool {
	var steps []func()
	if r.drain == nil && r.next <= maxRequests {
		steps = append(steps, r.arrive, r.arrive)
		if run := r.running(); len(run) == r.limit && len(r.queue) == 0 {
			steps = append(steps, func() { r.arriveRacing(run[rnd.IntN(len(run))]) })
		}
	}
	for _, id := range r.running() {
		steps = append(steps, func() { r.release(id) })
	}
	for _, id := range r.queue {
		steps = append(steps, func() { r.cancel(id) }, func() { r.cancel(id) })
	}
	if len(r.queue) > 0 {
		steps = append(steps, r.expire, r.expire)
	}
	if r.drain == nil && r.next > 1 && rnd.IntN(8) == 0 {
		steps = append(steps, r.shutdown)
	}
	if len(steps) == 0 {
		return false
	}
	steps[rnd.IntN(len(steps))]()
	return true
}
