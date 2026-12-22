// Package middlewarecall checks a middleware that runs next.Call on goroutines of its own against
// MiddlewareCall.tla (ADR 0022, ADR 0096): it serves the real app over the in-memory connection,
// plays the run each planted bug gives, and seeded orders of the same steps, and checks that what
// the calls, the handler and the client saw is a behaviour of the spec.
package middlewarecall

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/specs/spectest"
)

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// conform checks the recorded run against the configuration with its plants TRUE, with the steps
// between two observations that no state shows.
func conform(t *testing.T, rec *spectest.Recorder) {
	t.Helper()
	f := folder(t)
	bin := spectest.Checker(t)
	cfg := f.ConfigNamed(t, "MiddlewareCall.cfg")
	trace := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(rec.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-hidden", "12", "-stutter", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
	cmd.Dir = f.Dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the recorded run is not a behaviour of %s under %s (%v):\n%s\nthe run:\n%s", f.Name, cfg.Base(), err, out, rec)
	}
}

type in struct {
	N string `path:"n"`
}

// rig is one app with one route, whose one middleware hands its Next to play for request 1 and
// calls it as it should for request 2.
type rig struct {
	t        *testing.T
	srv      *bitetest.Client
	c        net.Conn
	inside   atomic.Int32 // calls inside the handler of request 1
	handler  func()       // what request 1's handler does
	second   func()       // what request 2's middleware does before it calls its own Next
	mu       sync.Mutex
	pc       map[string]string
	answered atomic.Bool // request 1's answer was read
}

func start(t *testing.T, play func(ctx context.Context, next bites.Next)) *rig {
	r := &rig{t: t, handler: func() {}, second: func() {}, pc: map[string]string{"g1": "idle", "g2": "idle"}}
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	app.Public().Get("/r/{n}", func(_ context.Context, i in) (bites.Text, error) {
		if i.N == "1" {
			if r.inside.Add(1) > 1 {
				t.Error("two calls ran the rest of the chain at once")
			}
			if r.answered.Load() {
				t.Error("the handler ran after its request was answered")
			}
			r.handler()
			if r.answered.Load() {
				t.Error("the request was answered while its handler ran")
			}
			r.inside.Add(-1)
		}
		return bites.Text{Body: "handler " + i.N}, nil
	}, bites.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		if req.Path() == "/r/2" {
			r.second()
			return next.Call(ctx), nil
		}
		play(ctx, next)
		return bites.Response{}, bites.ServiceUnavailable("too slow")
	})))
	r.srv = bitetest.New(t, app)
	r.c = r.srv.Conn("203.0.113.9:4000")
	t.Cleanup(func() { r.c.Close() })
	return r
}

// call is one goroutine's next.Call, and records how it ended.
func (r *rig) call(ctx context.Context, next bites.Next, g string) {
	res := next.Call(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pc[g] = "left"
	if res.Status() == 500 {
		r.pc[g] = "refused"
	}
}

func (r *rig) pcs() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return map[string]any{"g1": r.pc["g1"], "g2": r.pc["g2"]}
}

func (r *rig) send(n int) { fmt.Fprintf(r.c, "GET /r/%d HTTP/1.1\r\nHost: x\r\n\r\n", n) }

func (r *rig) read(n, status int, body string) {
	r.t.Helper()
	res := r.srv.ReadResponse(r.c, false)
	if n == 1 {
		r.answered.Store(true)
	}
	if res.Status != status || body != "" && res.Text() != body {
		r.t.Fatalf("request %d: %d %s, want %d %s", n, res.Status, res.Text(), status, body)
	}
}

func initial() *spectest.Recorder {
	rec := &spectest.Recorder{}
	rec.Observe("", map[string]any{"mpc": "serving", "req": 1, "word": "open", "pc": map[string]any{"g1": "idle", "g2": "idle"}})
	return rec
}

// The run of WaitsForCall and LeaveWakes: the middleware returns while the Call is inside the
// handler. The answer waits for it, and comes once it has returned.
func TestTheAnswerWaitsForACallItsMiddlewareLeftRunning(t *testing.T) {
	rec := initial()
	entered, release, left := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var r *rig
	r = start(t, func(ctx context.Context, next bites.Next) {
		go func() { r.call(ctx, next, "g1"); close(left) }()
		<-entered
	})
	r.handler = func() { close(entered); <-release }
	r.send(1)
	<-entered
	rec.Observe("", map[string]any{"req": 1, "word": "busy", "pc": map[string]any{"g1": "inside", "g2": "idle"}})
	time.AfterFunc(30*time.Millisecond, func() { close(release) })
	r.read(1, 503, "")
	<-left
	rec.Observe("", map[string]any{"mpc": "released", "req": 1, "pc": r.pcs()})
	r.send(2)
	r.read(2, 200, "handler 2")
	conform(t, rec)
}

// The run of ChecksTurn: the Next of request 1 is called while request 2 runs on the same state.
func TestANextOfTheRequestBeforeRunsNothingInsideTheNextRequest(t *testing.T) {
	rec := initial()
	var r *rig
	var next1 bites.Next
	var ctx1 context.Context
	r = start(t, func(ctx context.Context, next bites.Next) { ctx1, next1 = ctx, next })
	r.second = func() { // the layer is open, for request 2
		r.call(ctx1, next1, "g1")
		rec.Observe("", map[string]any{"mpc": "serving", "req": 2, "word": "open", "pc": r.pcs()})
	}
	r.send(1)
	r.read(1, 503, "")
	rec.Observe("", map[string]any{"mpc": "released", "req": 1, "pc": r.pcs()})
	r.send(2)
	r.read(2, 200, "handler 2")
	if r.pcs()["g1"] != "refused" {
		t.Fatalf("the kept Next ran: %v", r.pcs())
	}
	conform(t, rec)
}

// The run of OneAtATime: a second Call while the first is inside.
func TestASecondCallWhileTheFirstIsInsideRunsNothing(t *testing.T) {
	rec := initial()
	entered, release, left := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var r *rig
	r = start(t, func(ctx context.Context, next bites.Next) {
		go func() { r.call(ctx, next, "g1"); close(left) }()
		<-entered
		r.call(ctx, next, "g2")
		rec.Observe("", map[string]any{"mpc": "serving", "word": "busy", "pc": map[string]any{"g1": "inside", "g2": r.pcs()["g2"]}})
		close(release)
		<-left
	})
	r.handler = func() { close(entered); <-release }
	r.send(1)
	r.read(1, 503, "")
	rec.Observe("", map[string]any{"mpc": "released", "req": 1, "pc": r.pcs()})
	if p := r.pcs(); p["g1"] != "left" || p["g2"] != "refused" {
		t.Fatalf("the calls ended %v", p)
	}
	conform(t, rec)
}

// The run of EntersInOneStep, played in seeded orders: two goroutines call the Next while the
// middleware returns, request 2 follows on the connection, and nobody is told when to go.
func TestTheCodeFollowsTheModelWhereverTheReturnFallsAmongTheCalls(t *testing.T) {
	seen := map[string]bool{}
	for seed := range uint64(400) {
		rng := rand.New(rand.NewPCG(seed, 2))
		s1, s2, sm, sh := rng.IntN(4000), rng.IntN(4000), rng.IntN(4000), rng.IntN(2000)
		var wg sync.WaitGroup
		var r *rig
		r = start(t, func(ctx context.Context, next bites.Next) {
			up := make(chan struct{})
			for g, n := range map[string]int{"g1": s1, "g2": s2} {
				wg.Go(func() { <-up; spin(n); r.call(ctx, next, g) })
			}
			close(up)
			spin(sm)
		})
		r.handler = func() { spin(sh) }
		r.send(1)
		r.read(1, 503, "")
		r.send(2)
		r.read(2, 200, "handler 2")
		wg.Wait()
		rec := initial()
		rec.Observe("", map[string]any{"req": 2, "pc": r.pcs()})
		if k := rec.String(); !seen[k] {
			seen[k] = true
			conform(t, rec)
		}
	}
	t.Logf("%d different ends in 400 runs", len(seen))
}

var sink atomic.Int64

func spin(n int) {
	for range n {
		sink.Add(1)
	}
}
