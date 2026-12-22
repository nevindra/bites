// Package idempotency checks the bites/idempotency middleware and its in-memory store against
// Idempotency.tla (ADR 0096): it drives the real app through every run the model gives for a
// planted bug, through the runs of the two races the design accepts, and through seeded random
// orders, and checks that what the requests were answered is a behaviour of the spec.
//
// It drives the code only through what bites and bitetest export: one HTTP request for each
// request of the model, sent with Client.Do on a goroutine of its own, a handler held on a channel
// that takes each step when told, and time moved with Options.Clock and bitetest.Clock. What is
// recorded after each step is what the code did to the requests: the answer each got (its status,
// Idempotent-Replayed and the body, which names the request whose handler made it) and whether its
// handler has been entered and has returned. The store's own state is not exported (the in-memory
// store is made inside idempotency.New), so the entry of the key is left to the checker to infer:
// the recording leaves out entry, owner, big, expired, life, gen, lapsed and rerun, and a run in which the code
// answers a request the model could not answer from any entry fails to match.
package idempotency

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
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
	idem "github.com/nevindra/bites/idempotency"
	"github.com/nevindra/bites/specs/spectest"
)

const (
	requests  = 3 // Requests of the configurations
	ttl       = time.Hour
	inFlight  = time.Minute
	maxAnswer = 100
)

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

type payIn struct {
	XRun int `header:"X-Run"`
	Body struct{ Amount int }
}

type payOut struct {
	Run int    `json:"run"`
	Pad string `json:"pad,omitempty"`
}

// shadow is the entry of the key as the model says it is, kept only to choose the steps the model
// can take (an Expire needs an entry that has not run out, an Evict an answer). It is never what
// is recorded: the recording is what the responses show.
type shadow struct {
	entry   string // none, claim, done
	owner   int    // the request whose claim it is
	expired bool
}

func (s *shadow) claimed(n int) { *s = shadow{entry: "claim", owner: n} }
func (s *shadow) expire()       { s.expired = true }
func (s *shadow) evicted()      { *s = shadow{entry: "none"} }
func (s shadow) done() bool     { return s.entry == "done" }

// finished is Complete (an answer that did its work replaces whatever the key holds) or the
// deferred Release of request n (which removes the claim that holds n's token, and nothing else).
func (s *shadow) finished(n int, out string) {
	switch {
	case out == "ok" || out == "large":
		*s = shadow{entry: "done"}
	case s.entry == "claim" && s.owner == n:
		*s = shadow{entry: "none"}
	}
}

func (s shadow) canExpire(lapse bool) bool {
	return s.entry != "none" && !s.expired && (s.entry == "done" || lapse)
}

// rig is the app of one run, the requests sent to it, and what was recorded.
type rig struct {
	t       *testing.T
	srv     [2]*bitetest.Client // the instances: one with the in-memory store, two sharing a store
	clk     *bitetest.Clock
	store   *failing   // nil for the in-memory store made inside idempotency.New
	resend  *resending // nil but with ClaimsResend
	resume  [requests + 1]chan struct{}
	lapse   bool // the configuration's ClaimsLapse
	evicts  bool // the configuration's Evicts
	other   map[int]bool
	entered chan int
	ops     [requests + 1]chan string
	stop    chan struct{}
	resp    [requests + 1]chan *bitetest.Response
	phase   [requests + 1]string
	res     [requests + 1]string
	out     [requests + 1]string
	from    [requests + 1]int
	sh      shadow
	rec     spectest.Recorder
	sent    sync.WaitGroup // the requests in flight, which end before the test does
}

var otherRe = regexp.MustCompile(`(?m)^\s*Other\s*=\s*\{([0-9, ]*)\}`)

var evictsRe = regexp.MustCompile(`(?m)^\s*Evicts\s*=\s*TRUE`)

var resendsRe = regexp.MustCompile(`(?m)^\s*ClaimsResend\s*=\s*TRUE`)

var failsRe = regexp.MustCompile(`(?m)^\s*(ClaimFails|CompleteFails)\s*=\s*TRUE`)

// failing is a store that fails as the model's ClaimError and FinishUnkept steps say, when told:
// its Claim takes the claim and returns an error, its Complete keeps nothing. The steps of a run
// are taken one at a time, so a flag set for a step is met by that step's request alone.
type failing struct {
	idem.Store
	claim, complete atomic.Bool
}

func (f *failing) Claim(ctx context.Context, c idem.Claim) (idem.Entry, error) {
	e, err := f.Store.Claim(ctx, c)
	if f.claim.Load() {
		return idem.Entry{}, errors.New("the store's answer was lost, as the model's ClaimError says")
	}
	return e, err
}

func (f *failing) Complete(ctx context.Context, c idem.Completion) error {
	if f.complete.Load() {
		return errors.New("the store is gone, as the model's FinishUnkept says")
	}
	return f.Store.Complete(ctx, c)
}

// mapStore is what a failing store wraps in a run that is not of a shared store: the middleware's
// in-memory store is made inside idempotency.New, so it cannot be wrapped. The test below holds it
// to the contract of every Store.
type mapStore struct {
	mu sync.Mutex
	m  map[string]mapEntry
}

type mapEntry struct {
	idem.Entry
	token   idem.Token
	expires time.Time
}

func (s *mapStore) Claim(ctx context.Context, c idem.Claim) (idem.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := bites.Now(ctx)
	if e, ok := s.m[c.Key]; ok && now.Before(e.expires) {
		return e.Entry, nil
	}
	s.m[c.Key] = mapEntry{idem.Entry{State: idem.Running, Fingerprint: c.Fingerprint}, c.Token, now.Add(c.InFlight)}
	return idem.Entry{State: idem.Claimed}, nil
}

func (s *mapStore) Complete(ctx context.Context, c idem.Completion) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[c.Key] = mapEntry{Entry: idem.Entry{State: idem.Done, Fingerprint: c.Fingerprint, Answer: c.Answer}, expires: bites.Now(ctx).Add(c.TTL)}
	return nil
}

func (s *mapStore) Release(_ context.Context, key string, token idem.Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.m[key]; ok && e.State == idem.Running && e.token == token {
		delete(s.m, key)
	}
	return nil
}

func newMapStore(*testing.T) idem.Store { return &mapStore{m: map[string]mapEntry{}} }

func TestTheStoreTheFailingRunsWrapKeepsTheContractOfEveryStore(t *testing.T) {
	bitetest.TestIdempotencyStore(t, newMapStore)
}

// resending is a store whose client lost the reply of a claim and sends it again, as go-redis does:
// with lose set, Claim runs on the store, hands the run a channel on lost, waits until that is
// closed, and runs once more with the same claim, whose answer the request hears.
type resending struct {
	idem.Store
	lose atomic.Bool
	lost chan chan struct{}
	stop chan struct{}
}

func (s *resending) Claim(ctx context.Context, c idem.Claim) (idem.Entry, error) {
	if !s.lose.CompareAndSwap(true, false) {
		return s.Store.Claim(ctx, c)
	}
	if _, err := s.Store.Claim(ctx, c); err != nil {
		return idem.Entry{}, err
	}
	resume := make(chan struct{})
	s.lost <- resume
	select {
	case <-resume:
	case <-s.stop:
	}
	// The second send is the client's, which the request's deadline on the test's clock does not end.
	return s.Store.Claim(context.WithoutCancel(ctx), c)
}

// newRig is the app of one run of cfg. With newStore nil it is one instance with the in-memory
// store of idempotency.New; with newStore it is two instances behind a balancer that share the store
// it returns, request n going to instance n%2, on one clock.
func newRig(t *testing.T, cfg spectest.Config, newStore func(*testing.T) idem.Store) *rig {
	text, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, clk: bitetest.NewClock(), other: map[int]bool{}, entered: make(chan int, 2*requests), stop: make(chan struct{}), sh: shadow{entry: "none"}}
	r.lapse = regexp.MustCompile(`(?m)^\s*ClaimsLapse\s*=\s*TRUE`).Match(text)
	r.evicts = evictsRe.Match(text)
	if m := otherRe.FindSubmatch(text); m != nil {
		for _, f := range strings.Split(string(m[1]), ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(f)); err == nil {
				r.other[n] = true
			}
		}
	}
	opts := idem.Options{TTL: ttl, InFlight: inFlight, MaxAnswer: maxAnswer}
	instances := 1
	switch fails := failsRe.Match(text); {
	case resendsRe.Match(text):
		if newStore == nil {
			t.Fatalf("%s sends claims again, which the in-memory store's caller never does: run it with a shared store", cfg.Base())
		}
		r.resend = &resending{Store: newStore(t), lost: make(chan chan struct{}, 1), stop: r.stop}
		opts.Store = r.resend
		instances = 2
	case fails && r.evicts:
		t.Fatalf("%s drops answers and fails: the model drives each with a store of its own", cfg.Base())
	case fails:
		if newStore == nil {
			newStore = newMapStore
		} else {
			instances = 2
		}
		r.store = &failing{Store: newStore(t)}
		opts.Store = r.store
	case newStore != nil && r.evicts:
		t.Fatalf("%s drops answers to make room, which a shared store never does: run it with the in-memory store only", cfg.Base())
	case newStore != nil:
		opts.Store = newStore(t)
		instances = 2
	case r.evicts:
		opts.MaxKeys = 1 // a second key makes room by dropping the first one's answer
	}
	for i := range instances {
		// The default deadline is the InFlight of the run, so Registration takes the route. A handler
		// here is held on a channel and ignores its context, so it runs past both when time is moved.
		app := bites.New(bites.Options{Clock: r.clk, Logger: slog.New(slog.DiscardHandler)})
		app.Public().Post("/pay", r.handle, bites.Use(idem.New(opts)))
		r.srv[i] = bitetest.New(t, app)
	}
	if instances == 1 {
		r.srv[1] = r.srv[0]
	}
	t.Cleanup(func() { // runs before the server is closed: the held handlers return, and their requests end
		close(r.stop)
		r.sent.Wait()
	})
	for i := range r.ops {
		r.ops[i] = make(chan string, 1)
		r.phase[i], r.res[i], r.out[i] = "new", "none", "none"
	}
	r.rec.Observe("", r.state())
	return r
}

// handle is the route's handler: run 0 is the request of another key (the Evict step), which
// answers at once; any other run says it has entered and does what it is told.
func (r *rig) handle(_ context.Context, in payIn) (bites.Created[payOut], error) {
	run := in.XRun
	if run == 0 {
		return bites.Created[payOut]{Body: payOut{Run: 0}, Location: "/pay/0"}, nil
	}
	r.entered <- run
	var o string
	select {
	case o = <-r.ops[run]:
	case <-r.stop:
		return bites.Created[payOut]{}, errors.New("the test ended")
	}
	switch o {
	case "ok":
		return bites.Created[payOut]{Body: payOut{Run: run}, Location: "/pay/1"}, nil
	case "large":
		return bites.Created[payOut]{Body: payOut{Run: run, Pad: strings.Repeat("x", 3*maxAnswer)}, Location: "/pay/1"}, nil
	case "panic":
		panic("the handler panics, as the model's fail step says")
	}
	return bites.Created[payOut]{}, errors.New("the bank is down, as the model's fail step says")
}

func (r *rig) request(n int, key string) bitetest.Request {
	amount := 1
	if r.other[n] {
		amount = 2
	}
	return bitetest.Request{
		Method: "POST", Target: "/pay", Body: []byte(fmt.Sprintf(`{"amount":%d}`, amount)),
		Header: map[string][]string{"Content-Type": {"application/json"}, "Idempotency-Key": {key}, "X-Run": {strconv.Itoa(n)}},
	}
}

// state is the recording of the moment: what each request has been, and what it was answered.
func (r *rig) state() map[string]any {
	pc, res, out, from := map[string]any{}, map[string]any{}, map[string]any{}, map[string]any{"...": 0}
	for n := 1; n <= requests; n++ {
		k := strconv.Itoa(n)
		pc[k], res[k], out[k] = r.phase[n], r.res[n], r.out[n]
		if r.from[n] != 0 {
			from[k] = r.from[n]
		}
	}
	return map[string]any{"pc": pc, "res": res, "out": out, "from": from}
}

func (r *rig) observe(action string) { r.rec.Observe(action, r.state()) }

// classify reads an answer the way a client would.
func (r *rig) classify(n int, resp *bitetest.Response) {
	defer func() { r.phase[n] = "ended" }()
	var body payOut
	json.Unmarshal(resp.Body, &body)
	replayed := resp.Get("idempotent-replayed") == "true"
	switch {
	case resp.Status == 201 && replayed:
		r.res[n], r.from[n] = "replay", body.Run
	case resp.Status == 201:
		r.res[n], r.out[n] = "ran", "ok"
		if body.Pad != "" {
			r.out[n] = "large"
		}
	case resp.Status == 409 && strings.Contains(resp.Text(), "still running"):
		r.res[n] = "running"
	case resp.Status == 409 && strings.Contains(resp.Text(), "too large to keep"):
		r.res[n] = "large"
	case resp.Status == 422:
		r.res[n] = "mismatch"
	case resp.Status == 500 && r.phase[n] == "new": // answered without its handler: the Claim failed
		r.res[n] = "error"
	case resp.Status == 500, resp.Status == 503 && r.phase[n] == "running": // past its deadline, an error is the 503
		r.res[n], r.out[n] = "ran", "fail"
	default:
		r.t.Fatalf("request %d was answered %d %s, which the model has no answer for; the run so far:\n%s", n, resp.Status, resp.Text(), r.rec.String())
	}
}

// claim sends request n and waits for what the code does with it: its handler is entered (the key
// was claimed) or an answer comes back (a duplicate).
func (r *rig) claim(n int) {
	if r.phase[n] != "new" {
		return
	}
	ch := make(chan *bitetest.Response, 1)
	r.resp[n] = ch
	req := r.request(n, "k")
	r.sent.Add(1)
	go func() {
		defer r.sent.Done()
		ch <- r.srv[n%2].Do(req)
	}()
	select {
	case got := <-r.entered:
		if got != n {
			r.t.Fatalf("the handler of request %d was entered for request %d", got, n)
		}
		r.phase[n] = "running"
		r.sh.claimed(n)
	case resp := <-ch:
		r.classify(n, resp)
	case <-time.After(10 * time.Second):
		r.t.Fatalf("request %d was neither answered nor handled; the run so far:\n%s", n, r.rec.String())
	}
	r.observe("Claim")
}

// claimLost is request n whose claim is taken and whose reply is lost: the request is left waiting
// for its client to send the claim again.
func (r *rig) claimLost(n int) {
	if r.phase[n] != "new" || r.resend == nil {
		return
	}
	r.resend.lose.Store(true)
	defer r.resend.lose.Store(false)
	ch := make(chan *bitetest.Response, 1)
	r.resp[n] = ch
	req := r.request(n, "k")
	r.sent.Add(1)
	go func() {
		defer r.sent.Done()
		ch <- r.srv[n%2].Do(req)
	}()
	select {
	case r.resume[n] = <-r.resend.lost:
		r.phase[n] = "resent"
		r.sh.claimed(n)
	case resp := <-ch:
		r.classify(n, resp)
	case <-time.After(10 * time.Second):
		r.t.Fatalf("the claim of request %d was not made; the run so far:\n%s", n, r.rec.String())
	}
	r.observe("ClaimLost")
}

// claimAgain sends request n's claim the second time and waits for what the code does with its
// answer, as claim does.
func (r *rig) claimAgain(n int) {
	if r.phase[n] != "resent" {
		return
	}
	close(r.resume[n])
	select {
	case got := <-r.entered:
		if got != n {
			r.t.Fatalf("the handler of request %d was entered for request %d", got, n)
		}
		r.phase[n] = "running"
		r.sh.claimed(n)
	case resp := <-r.resp[n]:
		r.classify(n, resp)
	case <-time.After(10 * time.Second):
		r.t.Fatalf("request %d was neither answered nor handled; the run so far:\n%s", n, r.rec.String())
	}
	r.observe("ClaimAgain")
}

// claimError is request n against a store whose Claim takes the claim and fails.
func (r *rig) claimError(n int) {
	if r.phase[n] != "new" || r.store == nil {
		return
	}
	r.store.claim.Store(true)
	defer r.store.claim.Store(false)
	r.classify(n, r.srv[n%2].Do(r.request(n, "k")))
	if r.sh.expired {
		r.sh = shadow{entry: "none"}
	}
	r.observe("ClaimError")
}

// finishUnkept is request n ending, its work done, against a store that keeps nothing of it.
func (r *rig) finishUnkept(n int, o string) {
	if r.phase[n] != "running" || r.store == nil {
		return
	}
	r.store.complete.Store(true)
	defer r.store.complete.Store(false)
	r.ops[n] <- o
	select {
	case resp := <-r.resp[n]:
		r.classify(n, resp)
	case <-time.After(10 * time.Second):
		r.t.Fatalf("request %d did not end; the run so far:\n%s", n, r.rec.String())
	}
	r.observe("FinishUnkept") // the claim is left, so the shadow is unchanged
}

// finish tells the handler of request n how to end and waits for its answer.
func (r *rig) finish(n int, o string) {
	if r.phase[n] != "running" {
		return // the code answered this request earlier than the planted model did
	}
	if o == "fail" && n%2 == 0 {
		o = "panic" // the claim is released by the deferred call on both paths
	}
	r.ops[n] <- o
	select {
	case resp := <-r.resp[n]:
		r.classify(n, resp)
	case <-time.After(10 * time.Second):
		r.t.Fatalf("request %d did not end; the run so far:\n%s", n, r.rec.String())
	}
	r.sh.finished(n, r.out[n])
	r.observe("Finish")
}

func (r *rig) expire() {
	if !r.sh.canExpire(r.lapse) {
		return // no entry of the key has a time that can pass here
	}
	d := ttl + time.Second
	if r.sh.entry == "claim" {
		d = inFlight + time.Second
	}
	r.clk.Advance(d)
	r.sh.expire()
	r.rec.Observe("Expire", map[string]any{})
}

// evict makes the store drop the key's answer the way pressure does: a request of another key
// needs the one slot of a store of MaxKeys 1. It is tried whatever the key holds, since a planted
// run asks it of a claim too: the code answers 503 and keeps the claim, which is no step of the
// model, and a code that dropped the claim has taken a step the model has no Evict for.
func (r *rig) evict() {
	if !r.evicts {
		return
	}
	resp := r.srv[0].Do(r.request(0, "another-key"))
	switch resp.Status {
	case 503:
		return // the store holds only a claim, and a claim is never dropped to make room
	case 201:
	default:
		r.t.Fatalf("a request of another key was answered %d %s", resp.Status, resp.Text())
	}
	if r.sh.done() || (r.sh.entry == "claim" && !r.sh.expired) {
		r.sh.evicted()
		r.rec.Observe("Evict", map[string]any{})
	}
}

// step drives the code through one action of the model; n is the request that takes it (0 for none)
// and o how its handler ends, for Finish.
func (r *rig) step(action string, n int, o string) {
	switch action {
	case "Claim", "Look":
		// Look and Write are the two steps of a Claim without its lock, which cannot be held from
		// outside: the code does both inside one critical section, so the request is claimed or
		// answered at Look, and Write is no step.
		r.claim(n)
	case "Write":
	case "ClaimLost":
		r.claimLost(n)
	case "ClaimAgain":
		r.claimAgain(n)
	case "Finish":
		r.finish(n, o)
	case "ClaimError":
		r.claimError(n)
	case "FinishUnkept":
		r.finishUnkept(n, o)
	case "Expire":
		r.expire()
	case "Evict":
		r.evict()
	default:
		r.t.Fatalf("the model took %q, which this test does not drive", action)
	}
}

// probe sends one request more, which a key whose entry the code lost answers differently from
// one it kept: the model has the key held (a duplicate answer) or free (a run) from its own
// history, and the recording of what the code did must agree.
func (r *rig) probe() {
	for n := 1; n <= requests; n++ {
		if r.phase[n] == "new" && !r.other[n] {
			r.claim(n)
			return
		}
	}
	for n := 1; n <= requests; n++ {
		if r.phase[n] == "new" {
			r.claim(n)
			return
		}
	}
}

func parseList(v string) []string {
	v = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(v), "<<"), ">>")
	var out []string
	for _, p := range strings.Split(v, ",") {
		out = append(out, strings.Trim(strings.TrimSpace(p), `"`))
	}
	return out
}

// actor is the request whose entry of pc changed from a to b, 1 based, or 0.
func actor(a, b spectest.Step) int {
	pa, pb := parseList(a.State["pc"]), parseList(b.State["pc"])
	for i := range pb {
		if i < len(pa) && pa[i] != pb[i] {
			return i + 1
		}
	}
	return 0
}

// play drives the code through the model's run and checks the recording against cfg.
func play(t *testing.T, f spectest.Folder, cfg spectest.Config, trace []spectest.Step, newStore func(*testing.T) idem.Store) {
	r := newRig(t, cfg, newStore)
	for i := 1; i < len(trace); i++ {
		n := actor(trace[i-1], trace[i])
		o := ""
		if n > 0 {
			o = parseList(trace[i].State["out"])[n-1]
		}
		r.step(trace[i].Action, n, o)
	}
	r.probe()
	spectest.Conform(t, f, cfg, &r.rec)
}

func TestTheCodeFollowsEveryRunTheModelGivesForAPlantedBug(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	for _, c := range f.Configs {
		if resends(t, c) {
			continue // the in-memory store's caller never sends a claim again
		}
		for _, plant := range c.Plants {
			t.Run(c.Base()+"/"+plant, func(t *testing.T) {
				play(t, f, c, spectest.PlantedRun(t, f, c, plant), nil)
			})
		}
	}
}

// The two races the design accepts are runs of the code too: a handler that outlives InFlight is
// run again by a duplicate, and an answer the store dropped to make room is run again. Each run
// is a behaviour of the configuration whose only difference is that it does not list the promise.
func TestTheCodeDoesWhatTheAcceptedRacesSayItDoes(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	for race, ok := range map[string]string{"LapseRunsTwice.cfg": "Lapse.cfg", "Evicted.cfg": "Pressure.cfg", "FailingRunsAgain.cfg": "FailingLapse.cfg"} {
		t.Run(race, func(t *testing.T) {
			c := f.ConfigNamed(t, race)
			text, err := os.ReadFile(c.Path)
			if err != nil {
				t.Fatal(err)
			}
			res := spectest.Check(t, f, c.Path, string(text), func(r spectest.Result) bool { return r.Violated() })
			if !res.Violated() {
				t.Fatalf("%s found no violation", race)
			}
			play(t, f, f.ConfigNamed(t, ok), res.Trace, nil)
		})
	}
}

func TestTheCodeFollowsTheModelInSeededRandomOrders(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	for _, name := range []string{"Idempotency.cfg", "Pressure.cfg", "Lapse.cfg", "Failing.cfg", "FailingLapse.cfg"} {
		c := f.ConfigNamed(t, name)
		for seed := uint64(1); seed <= 40; seed++ {
			t.Run(fmt.Sprintf("%s/seed=%d", name, seed), func(t *testing.T) {
				rnd := rand.New(rand.NewPCG(seed, 97))
				r := newRig(t, c, nil)
				for range 14 {
					if !r.randomStep(rnd) {
						break
					}
				}
				spectest.Conform(t, f, c, &r.rec)
			})
		}
	}
}

// randomStep takes one step the model can take now, chosen by rnd, and says whether there was one.
func (r *rig) randomStep(rnd *rand.Rand) bool {
	type choice struct {
		action string
		n      int
		out    string
	}
	var cs []choice
	for n := 1; n <= requests; n++ {
		switch r.phase[n] {
		case "new":
			cs = append(cs, choice{"Claim", n, ""})
			if r.resend != nil && (r.sh.entry == "none" || r.sh.expired) {
				cs = append(cs, choice{"ClaimLost", n, ""})
			}
			if r.store != nil {
				cs = append(cs, choice{"ClaimError", n, ""})
			}
		case "resent":
			cs = append(cs, choice{"ClaimAgain", n, ""})
		case "running":
			if r.store != nil {
				cs = append(cs, choice{"FinishUnkept", n, "ok"}, choice{"FinishUnkept", n, "large"})
			}
			cs = append(cs, choice{"Finish", n, "ok"}, choice{"Finish", n, "ok"}, choice{"Finish", n, "large"}, choice{"Finish", n, "fail"})
		}
	}
	// Time and pressure end an answer's life, so they are taken less often than the requests are
	// answered, which leaves runs in which a duplicate meets an answer.
	if r.sh.canExpire(r.lapse) && rnd.IntN(4) == 0 {
		cs = append(cs, choice{"Expire", 0, ""})
	}
	if r.evicts && r.sh.done() && rnd.IntN(4) == 0 {
		cs = append(cs, choice{"Evict", 0, ""})
	}
	if len(cs) == 0 {
		return false
	}
	c := cs[rnd.IntN(len(cs))]
	r.step(c.action, c.n, c.out)
	return true
}
