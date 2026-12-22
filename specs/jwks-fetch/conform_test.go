// Package jwksfetch checks the lookups of a jwt.JWKS against JwksFetch.tla (ADR 0096): it gives the
// real key source a client whose fetches it holds and answers and a clock it moves, and checks that
// what the source showed, the fetches begun and in flight and each lookup's answer, is a behaviour
// of the spec.
package jwksfetch

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/jwt"
	"github.com/nevindra/bites/specs/spectest"
)

const patience = 5 * time.Second

var jwkOf = func() map[string]any {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	pt, err := k.PublicKey.Bytes()
	if err != nil {
		panic(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	return map[string]any{"kty": "EC", "crv": "P-256", "x": b64(pt[1:33]), "y": b64(pt[33:])}
}()

// call is one fetch the endpoint holds until the test answers it.
type call struct {
	answer chan bool // true: the set; false: a 500
}

// endpoint is the key set's client: it counts the fetches and holds each one.
type endpoint struct {
	begun, inflight atomic.Int32
	rotated, hollow atomic.Bool
	calls           chan call
}

func (e *endpoint) Do(r *http.Request) (*http.Response, error) {
	c := call{make(chan bool, 1)}
	e.begun.Add(1)
	e.inflight.Add(1)
	defer e.inflight.Add(-1)
	e.calls <- c
	var good bool
	select {
	case good = <-c.answer:
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	if !good {
		return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	kids := []string{"k1"}
	if e.rotated.Load() {
		kids = append(kids, "k2")
	}
	if e.hollow.Load() {
		kids = nil // a document with a key of a type this package does not read
	}
	keys := []map[string]any{{"kty": "OKP", "crv": "Ed25519", "kid": "k9", "x": "AAAA"}}
	for _, kid := range kids {
		k := maps.Clone(jwkOf)
		k["kid"] = kid
		keys = append(keys, k)
	}
	body, _ := json.Marshal(map[string]any{"keys": keys})
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
}

// watched says when its lookup asks for Done, which Key does only as it blocks on the lock.
type watched struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (w *watched) Done() <-chan struct{} {
	w.once.Do(func() { close(w.waiting) })
	return w.Context.Done()
}

type lookup struct {
	ctx    *watched
	cancel context.CancelFunc
	result chan string
}

// run is one key source, its endpoint and clock, and the record of what they showed.
type run struct {
	t       *testing.T
	rec     spectest.Recorder
	e       *endpoint
	clock   *bitetest.Clock
	src     jwt.KeySource
	lookups map[string]*lookup
	base    int32 // fetches made before the record starts
	held    []call

	pc, kid, answer, bg map[string]any
	cancelled           map[string]any
}

func all(v any) map[string]any { return map[string]any{"l1": v, "l2": v, "l3": v} }

func start(t *testing.T, cached bool) *run {
	t.Helper()
	r := &run{t: t, e: &endpoint{calls: make(chan call, 16)}, clock: bitetest.NewClock(), lookups: map[string]*lookup{},
		pc: all("idle"), kid: all("k1"), answer: all("none"), bg: all("none"), cancelled: all(false)}
	r.src = jwt.JWKS("https://id.example.com/jwks", jwt.JWKSOptions{Client: r.e, Clock: r.clock, MinRefresh: time.Minute, MaxAge: time.Hour})
	if cached {
		done := make(chan error, 1)
		go func() {
			_, err := r.src.Key(context.Background(), "k1")
			done <- err
		}()
		r.take().answer <- true
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		r.clock.Advance(2 * time.Minute) // MinRefresh has passed
		r.base = r.e.begun.Load()
	}
	r.observe()
	return r
}

func (r *run) observe() {
	r.rec.Observe("", map[string]any{
		"pc": maps.Clone(r.pc), "kid": maps.Clone(r.kid), "answer": maps.Clone(r.answer), "bg": maps.Clone(r.bg),
		"cancelled": maps.Clone(r.cancelled), "rotated": r.e.rotated.Load(), "fetches": r.e.begun.Load() - r.base,
	})
}

// take is the next fetch that reached the endpoint.
func (r *run) take() call {
	r.t.Helper()
	select {
	case c := <-r.e.calls:
		return c
	case <-time.After(patience):
		r.t.Fatal("no fetch reached the endpoint")
		return call{}
	}
}

func (r *run) ask(l, kid string) *lookup {
	ctx, cancel := context.WithCancel(context.Background())
	lk := &lookup{ctx: &watched{Context: ctx, waiting: make(chan struct{})}, cancel: cancel, result: make(chan string, 1)}
	r.t.Cleanup(cancel)
	r.lookups[l] = lk
	r.kid[l] = kid
	go func() {
		_, err := r.src.Key(lk.ctx, kid)
		switch {
		case err == nil:
			lk.result <- "key"
		case errors.Is(err, jwt.ErrUnknownKey):
			lk.result <- "unknown"
		case errors.Is(err, context.Canceled) && strings.Contains(err.Error(), "gave up waiting"):
			lk.result <- "gaveup"
		default:
			lk.result <- "error"
		}
	}()
	return lk
}

// answers waits for l's answer and records it.
func (r *run) answers(l, want string) {
	r.t.Helper()
	select {
	case got := <-r.lookups[l].result:
		r.pc[l], r.answer[l] = "done", got
		r.observe()
		if got != want {
			r.t.Fatalf("%s for %s answered %q, want %q; the run:\n%s", l, r.kid[l], got, want, r.rec.String())
		}
	case <-time.After(patience):
		r.t.Fatalf("%s for %s has not answered, want %q: %d fetches in flight; the run:\n%s", l, r.kid[l], want, r.e.inflight.Load(), r.rec.String())
	}
}

// fetches asks for kid and holds the fetch it starts.
func (r *run) fetches(l, kid string) {
	r.t.Helper()
	r.ask(l, kid)
	r.held = append(r.held, r.take())
	r.pc[l] = "fetching"
	r.observe()
}

// waits asks for kid and holds the run until the lookup is blocked on the lock.
func (r *run) waits(l, kid string) {
	r.t.Helper()
	lk := r.ask(l, kid)
	select {
	case <-lk.ctx.waiting:
	case <-r.e.calls:
		r.t.Fatalf("%s began a fetch beside the one in flight; the run:\n%s", l, r.rec.String())
	case <-time.After(patience):
		r.t.Fatalf("%s did not wait for the fetch in flight", l)
	}
	r.pc[l] = "acquire"
	r.observe()
}

// endpointAnswers answers the oldest fetch held.
func (r *run) endpointAnswers(good bool) {
	r.held[0].answer <- good
	r.held = r.held[1:]
}

// noMoreFetches fails when a fetch is waiting that the run did not expect.
func (r *run) noMoreFetches(want int32) {
	r.t.Helper()
	if got := r.e.begun.Load() - r.base; got != want {
		r.t.Fatalf("%d fetches, want %d; the run:\n%s", got, want, r.rec.String())
	}
}

func (r *run) conform() {
	t := r.t
	t.Helper()
	bin := spectest.Checker(t)
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	cfg := f.ConfigNamed(t, "JwksFetch.cfg")
	trace := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(r.rec.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-hidden", "8", "-stutter", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
	cmd.Dir = f.Dir
	if outp, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the recorded run is not a behaviour of %s under %s (%v):\n%s\nthe run:\n%s", f.Name, cfg.Base(), err, outp, r.rec.String())
	}
	t.Logf("the recorded run, %d observations, is a behaviour of %s under %s", r.rec.Len(), f.Name, cfg.Base())
}

func TestALookupThatWaitedForAFetchTakesWhatItBroughtAndDoesNotFetchAgain(t *testing.T) {
	r := start(t, false)
	r.fetches("l1", "k1")
	r.waits("l2", "k2")
	r.endpointAnswers(true)
	r.answers("l1", "key")
	r.answers("l2", "unknown")
	r.noMoreFetches(1)
	r.conform()
}

func TestALookupThatWaitedForTheFetchOfItsOwnKidIsNotToldItIsUnknown(t *testing.T) {
	r := start(t, false)
	r.fetches("l1", "k1")
	r.waits("l2", "k1")
	r.endpointAnswers(true)
	r.answers("l1", "key")
	r.answers("l2", "key")
	r.noMoreFetches(1)
	r.conform()
}

func TestAnUnknownKidInsideMinRefreshIsAnsweredWithoutAFetch(t *testing.T) {
	r := start(t, false)
	r.fetches("l1", "k1")
	r.endpointAnswers(true)
	r.answers("l1", "key")
	r.e.rotated.Store(true)
	r.ask("l2", "k2")
	r.answers("l2", "unknown")
	r.noMoreFetches(1)
	r.clock.Advance(2 * time.Minute)
	r.fetches("l3", "k2")
	r.endpointAnswers(true)
	r.answers("l3", "key")
	r.noMoreFetches(2)
	r.conform()
}

func TestAFetchThatFailsKeepsTheCachedSet(t *testing.T) {
	r := start(t, true)
	r.fetches("l1", "k2")
	r.endpointAnswers(false)
	r.answers("l1", "error")
	r.ask("l2", "k1")
	r.answers("l2", "key")
	r.noMoreFetches(1)
	r.conform()
}

func TestAFetchThatParsesToNoKeyKeepsTheCachedSet(t *testing.T) {
	r := start(t, true)
	r.e.hollow.Store(true)
	r.fetches("l1", "k2")
	r.endpointAnswers(true)
	r.answers("l1", "error")
	r.ask("l2", "k1")
	r.answers("l2", "key")
	r.noMoreFetches(1)
	r.conform()
}

func TestAFetchGoesOnWhenTheLookupThatStartedItLeaves(t *testing.T) {
	r := start(t, false)
	r.fetches("l1", "k1")
	r.lookups["l1"].cancel()
	r.cancelled["l1"] = true
	r.observe()
	// A fetch that took the cancellation would end here by itself; give it the time to.
	time.Sleep(20 * time.Millisecond)
	r.endpointAnswers(true)
	r.answers("l1", "key")
	r.conform()
}

func TestAWaitingLookupWhoseContextEndsLeavesAndTheLockStaysWithTheFetch(t *testing.T) {
	r := start(t, false)
	r.fetches("l1", "k1")
	r.waits("l2", "k1")
	r.lookups["l2"].cancel()
	r.cancelled["l2"] = true
	r.observe()
	r.answers("l2", "gaveup")
	r.waits("l3", "k1") // the fetch still holds the lock
	r.endpointAnswers(true)
	r.answers("l1", "key")
	r.answers("l3", "key")
	r.noMoreFetches(1)
	r.conform()
}

func TestAStaleSetAnswersAtOnceAndOneRefreshRunsBehindIt(t *testing.T) {
	r := start(t, true)
	r.clock.Advance(2 * time.Hour)
	r.ask("l1", "k1")
	// The refresh runs on its own goroutine: seen only once its fetch reaches the endpoint.
	r.held = append(r.held, r.take())
	r.bg["l1"] = "fetching"
	r.answers("l1", "key")
	r.ask("l2", "k1")
	r.answers("l2", "key")
	r.noMoreFetches(1)
	r.endpointAnswers(false)
	// A kid the set does not hold waits for the refresh to end, and is inside MinRefresh of it.
	r.ask("l3", "k2")
	r.bg["l1"] = "none"
	r.answers("l3", "unknown")
	r.noMoreFetches(1)
	r.conform()
}
