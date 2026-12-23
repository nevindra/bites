package idempotency_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/idempotency"
	"github.com/nevindra/bites/observe"
	"github.com/nevindra/bites/session"
)

type payIn struct {
	ID   int `path:"id"`
	Body struct{ Amount int }
}

type payOut struct {
	N      int64
	Amount int
}

// payments serves POST /accounts/{id}/payments behind idem, counting how many times the handler ran.
type payments struct {
	calls atomic.Int64
	fail  atomic.Int64 // the handler returns a plain error this many more times
	hold  chan struct{}
	enter chan struct{}
	big   int // when set, the answer carries this many bytes of padding
}

func (p *payments) handler(_ context.Context, in payIn) (bites.Created[payOut], error) {
	n := p.calls.Add(1)
	if p.enter != nil {
		p.enter <- struct{}{}
	}
	if p.hold != nil {
		<-p.hold
	}
	if p.fail.Add(-1) >= 0 {
		return bites.Created[payOut]{}, errors.New("the bank is down")
	}
	return bites.Created[payOut]{
		Body:     payOut{N: n, Amount: in.Body.Amount},
		Location: fmt.Sprintf("/payments/%d", n),
		Header:   bites.Header{"X-Receipt": {fmt.Sprintf("r%d", n)}},
	}, nil
}

func startPayments(t *testing.T, o idempotency.Options, p *payments, opts ...func(*bites.Options)) (*bitetest.Client, *bitetest.Clock, *logBuf) {
	t.Helper()
	clk := bitetest.NewClock()
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Post("/accounts/{id}/payments", p.handler, bites.Use(idempotency.New(o)))
	}, append([]func(*bites.Options){func(o *bites.Options) { o.Clock = clk }}, opts...)...)
	return srv, clk, logs
}

func pay(key, body string, header ...string) bitetest.Request {
	r := jsonReq("POST", "/accounts/7/payments", body)
	if key != "" {
		r.Header["Idempotency-Key"] = []string{key}
	}
	for i := 0; i+1 < len(header); i += 2 {
		r.Header[header[i]] = append(r.Header[header[i]], header[i+1])
	}
	return r
}

func TestAWriteSentAgainWithTheSameKeyIsAnsweredWithTheFirstAnswerAndTheHandlerRunsOnce(t *testing.T) {
	p := &payments{}
	srv, _, _ := startPayments(t, idempotency.Options{}, p)
	first := srv.Do(pay("order-1", `{"amount":50}`))
	again := srv.Do(pay("order-1", `{"amount":50}`))
	if first.Status != 201 || first.Text() != `{"n":1,"amount":50}` || first.Get("location") != "/payments/1" || first.Get("x-receipt") != "r1" {
		t.Fatalf("first: %d %v %s", first.Status, first.Header, first.Text())
	}
	if again.Status != 201 || again.Text() != first.Text() || again.Get("location") != "/payments/1" || again.Get("x-receipt") != "r1" || again.Get("content-type") != "application/json" {
		t.Fatalf("again: %d %v %s", again.Status, again.Header, again.Text())
	}
	if first.Get("idempotent-replayed") != "" || again.Get("idempotent-replayed") != "true" {
		t.Fatalf("replayed header: first %q, again %q", first.Get("idempotent-replayed"), again.Get("idempotent-replayed"))
	}
	if n := p.calls.Load(); n != 1 {
		t.Fatalf("the handler ran %d times", n)
	}
}

func TestAKeySentInQuotesIsTheSameKeyAsOneSentBare(t *testing.T) {
	p := &payments{}
	srv, _, _ := startPayments(t, idempotency.Options{}, p)
	srv.Do(pay(`"k-1"`, `{"amount":1}`))
	if r := srv.Do(pay("k-1", `{"amount":1}`)); r.Get("idempotent-replayed") != "true" || p.calls.Load() != 1 {
		t.Fatalf("%v, ran %d times", r.Header, p.calls.Load())
	}
}

func TestARequestWithoutAKeyIsNotProtectedUnlessTheKeyIsRequired(t *testing.T) {
	p := &payments{}
	srv, _, _ := startPayments(t, idempotency.Options{}, p)
	srv.Do(pay("", `{"amount":1}`))
	srv.Do(pay("", `{"amount":1}`))
	if n := p.calls.Load(); n != 2 {
		t.Fatalf("the handler ran %d times for two requests with no key", n)
	}
}

func TestARequiredKeyThatIsMissingIsA400NamingTheHeader(t *testing.T) {
	p := &payments{}
	srv, _, _ := startPayments(t, idempotency.Options{Required: true}, p)
	r := srv.Do(pay("", `{"amount":1}`))
	want := `{"title":"Bad Request","status":400,"detail":"header.Idempotency-Key: the Idempotency-Key header is required: send a key that is the same for every retry of this request and new for a different one","errors":[{"location":"header.Idempotency-Key","message":"the Idempotency-Key header is required: send a key that is the same for every retry of this request and new for a different one"}]}`
	wantProblem(t, r, 400, want)
	if p.calls.Load() != 0 {
		t.Fatal("the handler ran")
	}
}

func TestAKeyThatIsEmptyTooLongOrMadeOfForbiddenCharactersIsA400NamingTheHeader(t *testing.T) {
	p := &payments{}
	srv, _, _ := startPayments(t, idempotency.Options{MaxKeyLength: 16}, p)
	for name, key := range map[string]string{
		"empty": " ", "too long": strings.Repeat("k", 17), "a space": "a b", "a comma": "a,b", "a quote": `a"b`, "a non-ASCII character": "café",
	} {
		r := srv.Do(pay(key, `{"amount":1}`))
		if r.Status != 400 || !strings.Contains(r.Text(), `"location":"header.Idempotency-Key"`) || !strings.Contains(r.Text(), "1 to 16 characters") {
			t.Errorf("%s: %d %s", name, r.Status, r.Text())
		}
	}
	if p.calls.Load() != 0 {
		t.Fatal("the handler ran")
	}
}

func TestAKeySentTwiceIsA400BecauseNoOneCanSayWhichIsMeant(t *testing.T) {
	srv, _, _ := startPayments(t, idempotency.Options{}, &payments{})
	r := srv.Do(pay("a", `{"amount":1}`, "Idempotency-Key", "b"))
	if r.Status != 400 || !strings.Contains(r.Text(), "is sent 2 times: send it once") {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestTheSameKeyWithAnotherBodyPathOrMethodIsA422AndTheHandlerDoesNotRun(t *testing.T) {
	p := &payments{}
	srv, _, _ := startPayments(t, idempotency.Options{}, p)
	srv.Do(pay("k", `{"amount":50}`))
	for name, r := range map[string]bitetest.Request{
		"another body": pay("k", `{"amount":51}`),
		"another path": func() bitetest.Request { r := pay("k", `{"amount":50}`); r.Target = "/accounts/8/payments"; return r }(),
		"another query": func() bitetest.Request {
			r := pay("k", `{"amount":50}`)
			r.Target += "?dry=1"
			return r
		}(),
	} {
		got := srv.Do(r)
		if got.Status != 422 || !strings.Contains(got.Text(), "was already used with a different request") {
			t.Errorf("%s: %d %s", name, got.Status, got.Text())
		}
	}
	if n := p.calls.Load(); n != 1 {
		t.Fatalf("the handler ran %d times", n)
	}
}

func TestADuplicateWhileTheFirstRunsIsA409WithRetryAfterAndOnceItFinishedItIsReplayed(t *testing.T) {
	p := &payments{hold: make(chan struct{}), enter: make(chan struct{}, 4)}
	srv, _, _ := startPayments(t, idempotency.Options{}, p)
	first := doAsync(srv, pay("k", `{"amount":50}`))
	<-p.enter
	r := srv.Do(pay("k", `{"amount":50}`))
	if r.Status != 409 || r.Get("retry-after") != "1" || !strings.Contains(r.Text(), "is still running") {
		t.Fatalf("%d %v %s", r.Status, r.Header, r.Text())
	}
	close(p.hold)
	if f := wait(t, first); f.Status != 201 {
		t.Fatalf("first: %d", f.Status)
	}
	if r := srv.Do(pay("k", `{"amount":50}`)); r.Status != 201 || r.Get("idempotent-replayed") != "true" {
		t.Fatalf("after it finished: %d %v", r.Status, r.Header)
	}
	if n := p.calls.Load(); n != 1 {
		t.Fatalf("the handler ran %d times", n)
	}
}

func TestAnotherCredentialCannotReplayAKeyAndTheSameOneCan(t *testing.T) {
	p := &payments{}
	srv, _, _ := startPayments(t, idempotency.Options{}, p)
	a := srv.Do(pay("k", `{"amount":50}`, "Authorization", "Bearer alice"))
	b := srv.Do(pay("k", `{"amount":50}`, "Authorization", "Bearer bob"))
	a2 := srv.Do(pay("k", `{"amount":50}`, "Authorization", "Bearer alice"))
	if b.Get("idempotent-replayed") != "" || b.Get("x-receipt") != "r2" {
		t.Fatalf("bob was answered with alice's answer: %v %s", b.Header, b.Text())
	}
	if a2.Get("idempotent-replayed") != "true" || a2.Get("x-receipt") != a.Get("x-receipt") {
		t.Fatalf("alice's retry: %v", a2.Header)
	}
	if n := p.calls.Load(); n != 2 {
		t.Fatalf("the handler ran %d times", n)
	}
}

func TestAScopeFunctionDecidesWhoOwnsAKey(t *testing.T) {
	p := &payments{}
	scope := func(r bites.Request) string { return r.Header("X-Tenant") }
	srv, _, _ := startPayments(t, idempotency.Options{Scope: scope}, p)
	srv.Do(pay("k", `{"amount":1}`, "X-Tenant", "t1", "Authorization", "Bearer one"))
	same := srv.Do(pay("k", `{"amount":1}`, "X-Tenant", "t1", "Authorization", "Bearer two"))
	other := srv.Do(pay("k", `{"amount":1}`, "X-Tenant", "t2"))
	if same.Get("idempotent-replayed") != "true" || other.Get("idempotent-replayed") != "" || p.calls.Load() != 2 {
		t.Fatalf("same tenant %v, other tenant %v, ran %d times", same.Header, other.Header, p.calls.Load())
	}
}

func TestTheSameKeyOnTwoRoutesIsTwoKeys(t *testing.T) {
	var a, b atomic.Int64
	idem := idempotency.New(idempotency.Options{})
	srv := start(t, func(app *bites.App) {
		g := app.Public().Group("/v")
		g.Use(idem)
		g.Post("/a", func(context.Context, struct{}) (string, error) { return fmt.Sprint("a", a.Add(1)), nil })
		g.Post("/b", func(context.Context, struct{}) (string, error) { return fmt.Sprint("b", b.Add(1)), nil })
	})
	send := func(path string) *bitetest.Response {
		r := req("POST", path)
		r.Header = map[string][]string{"Idempotency-Key": {"k"}}
		return srv.Do(r)
	}
	send("/v/a")
	send("/v/b")
	if r := send("/v/a"); r.Get("idempotent-replayed") != "true" || a.Load() != 1 || b.Load() != 1 {
		t.Fatalf("%v, a ran %d, b ran %d", r.Header, a.Load(), b.Load())
	}
}

func TestAnAnswerThatIsNot2xxOr3xxIsNotKeptSoTheRetryRunsAgain(t *testing.T) {
	p := &payments{}
	p.fail.Store(1)
	srv, _, _ := startPayments(t, idempotency.Options{}, p)
	if r := srv.Do(pay("k", `{"amount":1}`)); r.Status != 500 {
		t.Fatalf("first: %d", r.Status)
	}
	r := srv.Do(pay("k", `{"amount":1}`))
	if r.Status != 201 || r.Get("idempotent-replayed") != "" || p.calls.Load() != 2 {
		t.Fatalf("retry: %d %v, ran %d times", r.Status, r.Header, p.calls.Load())
	}
	// a 400 for the body is the framework's: the key is free for the corrected request
	if r := srv.Do(pay("k2", `{"amount":"x"}`)); r.Status != 400 {
		t.Fatalf("%d", r.Status)
	}
	if r := srv.Do(pay("k2", `{"amount":2}`)); r.Status != 201 {
		t.Fatalf("after the fix: %d %s", r.Status, r.Text())
	}
}

func TestAPanickingHandlerReleasesTheClaimSoTheRetryIsNotAConflict(t *testing.T) {
	var calls atomic.Int64
	idem := idempotency.New(idempotency.Options{})
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/p", func(context.Context, struct{}) (string, error) {
			if calls.Add(1) == 1 {
				panic("boom")
			}
			return "ok", nil
		}, bites.Use(idem))
	})
	r := req("POST", "/p")
	r.Header = map[string][]string{"Idempotency-Key": {"k"}}
	if got := srv.Do(r); got.Status != 500 {
		t.Fatalf("first: %d", got.Status)
	}
	if got := srv.Do(r); got.Status != 200 {
		t.Fatalf("retry after the panic: %d %s", got.Status, got.Text())
	}
}

func TestAnAnswerIsKeptForTheTTLAndThenTheKeyIsNew(t *testing.T) {
	p := &payments{}
	srv, clk, _ := startPayments(t, idempotency.Options{TTL: time.Hour}, p)
	srv.Do(pay("k", `{"amount":1}`))
	clk.Advance(59 * time.Minute)
	if r := srv.Do(pay("k", `{"amount":1}`)); r.Get("idempotent-replayed") != "true" {
		t.Fatalf("before the TTL: %v", r.Header)
	}
	clk.Advance(2 * time.Minute)
	if r := srv.Do(pay("k", `{"amount":1}`)); r.Get("idempotent-replayed") != "" || p.calls.Load() != 2 {
		t.Fatalf("after the TTL: %v, ran %d times", r.Header, p.calls.Load())
	}
}

func TestAnAnswerOverMaxAnswerIsNotKeptAndADuplicateIsAConflictNotASecondRun(t *testing.T) {
	var calls atomic.Int64
	idem := idempotency.New(idempotency.Options{MaxAnswer: 100})
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Post("/big", func(context.Context, struct{}) (string, error) {
			calls.Add(1)
			return strings.Repeat("x", 500), nil
		}, bites.Use(idem))
	})
	r := req("POST", "/big")
	r.Header = map[string][]string{"Idempotency-Key": {"k"}}
	if got := srv.Do(r); got.Status != 200 || len(got.Body) != 502 {
		t.Fatalf("first: %d, %d bytes", got.Status, len(got.Body))
	}
	got := srv.Do(r)
	if got.Status != 409 || !strings.Contains(got.Text(), "too large to keep") || calls.Load() != 1 {
		t.Fatalf("duplicate: %d %s, ran %d times", got.Status, got.Text(), calls.Load())
	}
	if l := logs.String(); !strings.Contains(l, "level=WARN") || !strings.Contains(l, "the answer is 518 bytes of Content-Type, headers and body, over MaxAnswer") || !strings.Contains(l, "limit=100") {
		t.Fatalf("log: %s", l)
	}
}

func TestOnlyPostAndPatchAreClaimed(t *testing.T) {
	var puts atomic.Int64
	idem := idempotency.New(idempotency.Options{Required: true})
	srv := start(t, func(app *bites.App) {
		g := app.Public().Group("/a") // Required on the route itself is refused for a PUT
		g.Use(idem)
		g.Put("/x", func(context.Context, struct{}) (string, error) { return fmt.Sprint(puts.Add(1)), nil })
		app.Public().Patch("/x", func(context.Context, struct{}) (string, error) { return "patched", nil }, bites.Use(idem))
	})
	put := req("PUT", "/a/x")
	put.Header = map[string][]string{"Idempotency-Key": {"k"}}
	srv.Do(put)
	srv.Do(put)
	if puts.Load() != 2 {
		t.Fatalf("a PUT, idempotent by definition, ran %d times for two requests", puts.Load())
	}
	if r := srv.Do(req("PUT", "/a/x")); r.Status != 200 {
		t.Fatalf("a PUT needs no key: %d", r.Status)
	}
	if r := srv.Do(req("PATCH", "/x")); r.Status != 400 {
		t.Fatalf("a PATCH with Required and no key: %d", r.Status)
	}
}

func TestAnAnswerIsKeptWhenTheClientHasGoneAwayBeforeItWasReady(t *testing.T) {
	p := &payments{hold: make(chan struct{}), enter: make(chan struct{}, 4)}
	srv, _, _ := startPayments(t, idempotency.Options{}, p)
	c := srv.Conn("")
	r := pay("k", `{"amount":50}`)
	fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: test\r\nContent-Type: application/json\r\nIdempotency-Key: k\r\nContent-Length: %d\r\n\r\n%s", r.Target, len(r.Body), r.Body)
	<-p.enter
	c.Close() // the client times out and goes away while the handler is still working
	time.Sleep(50 * time.Millisecond)
	close(p.hold)
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := srv.Do(pay("k", `{"amount":50}`))
		if got.Status == 201 {
			if got.Get("idempotent-replayed") != "true" || p.calls.Load() != 1 {
				t.Fatalf("%v, ran %d times", got.Header, p.calls.Load())
			}
			return
		}
		if got.Status != 409 || time.Now().After(deadline) {
			t.Fatalf("the retry got %d %s", got.Status, got.Text())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAFloodOfUniqueKeysNeverHoldsMoreThanMaxKeysAndSaysItDroppedAnswers(t *testing.T) {
	p := &payments{}
	srv, _, logs := startPayments(t, idempotency.Options{MaxKeys: 20}, p)
	for i := range 200 {
		if r := srv.Do(pay(fmt.Sprintf("flood-%d", i), `{"amount":1}`)); r.Status != 201 {
			t.Fatalf("%d: %d", i, r.Status)
		}
	}
	if r := srv.Do(pay("flood-199", `{"amount":1}`)); r.Get("idempotent-replayed") != "true" {
		t.Fatalf("the newest key was dropped: %v", r.Header)
	}
	if r := srv.Do(pay("flood-0", `{"amount":1}`)); r.Get("idempotent-replayed") != "" {
		t.Fatalf("the oldest key was kept past MaxKeys: %v", r.Header)
	}
	if l := logs.String(); !strings.Contains(l, "level=WARN") || !strings.Contains(l, "dropped answers before their TTL") {
		t.Fatalf("the drop was not logged: %s", l)
	}
}

func TestAStoreHoldingOnlyRunningRequestsAnswers503WithRetryAfterAndRunsNothing(t *testing.T) {
	p := &payments{hold: make(chan struct{}), enter: make(chan struct{}, 4)}
	srv, _, _ := startPayments(t, idempotency.Options{MaxKeys: 2}, p)
	a := doAsync(srv, pay("a", `{"amount":1}`))
	b := doAsync(srv, pay("b", `{"amount":1}`))
	<-p.enter
	<-p.enter
	r := srv.Do(pay("c", `{"amount":1}`))
	if r.Status != 503 || r.Get("retry-after") != "1" {
		t.Fatalf("%d %v %s", r.Status, r.Header, r.Text())
	}
	close(p.hold)
	wait(t, a)
	wait(t, b)
	if p.calls.Load() != 2 {
		t.Fatalf("the handler ran %d times", p.calls.Load())
	}
}

type failingIdempotencyStore struct{ idempotency.Store }

func (failingIdempotencyStore) Claim(context.Context, idempotency.Claim) (idempotency.Entry, error) {
	return idempotency.Entry{}, errors.New("redis is down")
}

func TestAStoreThatFailsIsA500AndTheHandlerDoesNotRun(t *testing.T) {
	p := &payments{}
	srv, _, _ := startPayments(t, idempotency.Options{Store: failingIdempotencyStore{}}, p)
	if r := srv.Do(pay("k", `{"amount":1}`)); r.Status != 500 || p.calls.Load() != 0 {
		t.Fatalf("%d, ran %d times", r.Status, p.calls.Load())
	}
}

func TestARetryIsLoggedAsReplayedInTheAccessLog(t *testing.T) {
	p := &payments{}
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Post("/accounts/{id}/payments", p.handler, bites.Use(idempotency.New(idempotency.Options{})))
	}, func(o *bites.Options) { o.Observers = append(o.Observers, observe.AccessLog()) })
	srv.Do(pay("k", `{"amount":1}`))
	srv.Do(pay("k", `{"amount":1}`))
	srv.WaitEnded()
	if l := logs.String(); strings.Count(l, "idempotency=replayed") != 1 {
		t.Fatalf("%s", l)
	}
}

func TestIdempotencyOnARouteThatReturnsAStreamOrReadsAnUploadIsRefusedAtRegistration(t *testing.T) {
	idem := idempotency.New(idempotency.Options{})
	for name, f := range map[string]func(app *bites.App){
		"a stream": func(app *bites.App) {
			app.Public().Post("/s", func(context.Context, struct{}) (bites.Stream, error) { return bites.Stream{}, nil }, bites.Use(idem))
		},
		"an upload": func(app *bites.App) {
			app.Public().Post("/u", func(context.Context, struct{ Body bites.Upload }) (string, error) { return "", nil }, bites.MaxBody(1<<20), bites.Use(idem))
		},
		"the app": func(app *bites.App) { app.Use(idem) },
	} {
		func() {
			defer func() {
				e, _ := recover().(error) // a RegistrationError at the call, or the RegistrationErrors of Check
				if e == nil || !strings.Contains(e.Error(), "idempotency") {
					t.Errorf("%s: %v", name, e)
				}
			}()
			app := bites.New()
			f(app)
			if err := app.Check(); err != nil {
				panic(err)
			}
		}()
	}
}

func TestTheMemoryStoreKeepsTheContractOfEveryStore(t *testing.T) {
	bitetest.TestIdempotencyStore(t, func(*testing.T) idempotency.Store { return idempotency.NewMemoryForTest() })
}

func TestRequestsSentTogetherWithTheSameKeyRunTheHandlerOnce(t *testing.T) {
	const rounds, callers = 10, 8
	for round := range rounds {
		func() {
			p := &payments{hold: make(chan struct{}), enter: make(chan struct{}, callers)}
			release := sync.OnceFunc(func() { close(p.hold) })
			defer release() // a handler the test failed on does not stay held
			srv, _, _ := startPayments(t, idempotency.Options{}, p)
			answers := make(chan *bitetest.Response, callers)
			for range callers {
				go func() { answers <- srv.Do(pay("together", `{"amount":50}`)) }()
			}
			<-p.enter // the one request that was claimed is in the handler, held
			for got := 1; got < callers; got++ {
				select {
				case r := <-answers:
					if r.Status != 409 || !strings.Contains(r.Text(), "is still running") {
						t.Fatalf("round %d: a duplicate was answered %d %s", round, r.Status, r.Text())
					}
				case <-time.After(2 * time.Second):
					t.Fatalf("round %d: %d of %d requests sent with one key were answered 409 while the first ran, and the handler was entered %d times", round, got-1, callers-1, p.calls.Load())
				}
			}
			if n := p.calls.Load(); n != 1 {
				t.Fatalf("round %d: the handler was entered %d times for %d requests sent together with one key", round, n, callers)
			}
			release()
			if r := <-answers; r.Status != 201 {
				t.Fatalf("round %d: the request that ran was answered %d %s", round, r.Status, r.Text())
			}
		}()
	}
}

// held is a route whose handler, for the request whose X-Run is n, says it has entered on
// entered and then ends as told on ops[n]: "ok" is a 201 naming n, anything else an error.
type held struct {
	entered chan int
	ops     [4]chan string
}

func newHeld() *held {
	h := &held{entered: make(chan int, 8)}
	for i := range h.ops {
		h.ops[i] = make(chan string, 1)
	}
	return h
}

func (h *held) handler(_ context.Context, in struct {
	XRun int `header:"X-Run"`
	Body struct{ Amount int }
}) (bites.Created[payOut], error) {
	h.entered <- in.XRun
	if <-h.ops[in.XRun] == "ok" {
		return bites.Created[payOut]{Body: payOut{N: int64(in.XRun)}, Location: "/payments/1"}, nil
	}
	return bites.Created[payOut]{}, errors.New("the bank is down")
}

func TestARequestThatLostItsClaimAndFailsDoesNotReleaseTheClaimOfTheRequestAfterIt(t *testing.T) {
	h := newHeld()
	srv, clk, _ := func() (*bitetest.Client, *bitetest.Clock, *logBuf) {
		clk := bitetest.NewClock()
		srv, logs := startLogged(t, func(app *bites.App) {
			app.Public().Post("/pay", h.handler, bites.Use(idempotency.New(idempotency.Options{InFlight: time.Minute})))
		}, func(o *bites.Options) { o.Clock = clk }) // the handler ignores its context, so it runs past its deadline and InFlight
		return srv, clk, logs
	}()
	send := func(n int) <-chan *bitetest.Response {
		r := pay("k", `{"amount":1}`, "X-Run", fmt.Sprint(n))
		r.Target = "/pay"
		return doAsync(srv, r)
	}
	first := send(1)
	if n := <-h.entered; n != 1 {
		t.Fatalf("request %d entered first", n)
	}
	clk.Advance(time.Minute + time.Second) // request 1 outlives InFlight and loses its claim
	second := send(2)
	if n := <-h.entered; n != 2 {
		t.Fatalf("request %d entered second", n)
	}
	h.ops[1] <- "fail"                        // request 1 fails: its Release names its own token, not request 2's
	if r := wait(t, first); r.Status != 503 { // past its deadline, an error is the 503
		t.Fatalf("request 1: %d %s", r.Status, r.Text())
	}
	h.ops[3] <- "ok" // were request 3 to run, it answers at once and the test says so
	third := wait(t, send(3))
	if third.Status != 409 || !strings.Contains(third.Text(), "is still running") {
		t.Fatalf("request 3, sent while request 2 holds the key, was answered %d %s: the failed request 1 released request 2's claim", third.Status, third.Text())
	}
	h.ops[2] <- "ok"
	if r := wait(t, second); r.Status != 201 {
		t.Fatalf("request 2: %d %s", r.Status, r.Text())
	}
	if r := wait(t, send(3)); r.Status != 201 || r.Get("idempotent-replayed") != "true" || r.Text() != `{"n":2,"amount":0}` {
		t.Fatalf("request 3 after request 2 finished: %d %v %s", r.Status, r.Header, r.Text())
	}
}

func TestTheAPIDocumentListsWhatIdempotencyMayAnswerOnEveryPostAndPatchRouteItIsOn(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "pay", Version: "1"})
		g := app.Public().Group("/v")
		g.Use(idempotency.New(idempotency.Options{}))
		g.Post("/pay", func(context.Context, struct{ Body struct{ Amount int } }) (string, error) { return "", nil })
		g.Patch("/pay/{id}", func(context.Context, struct {
			ID int `path:"id"`
		}) (string, error) {
			return "", nil
		})
		g.Put("/pay/{id}", func(context.Context, struct {
			ID int `path:"id"`
		}) (string, error) {
			return "", nil
		})
		g.Get("/pay/{id}", func(context.Context, struct {
			ID int `path:"id"`
		}) (string, error) {
			return "", nil
		})
		app.Public().Post("/plain", func(context.Context, struct{ Body struct{ Amount int } }) (string, error) { return "", nil })
	})
	r := srv.Do(req("GET", "/openapi.json"))
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name        string         `json:"name"`
				In          string         `json:"in"`
				Required    bool           `json:"required"`
				Description string         `json:"description"`
				Schema      map[string]any `json:"schema"`
			} `json:"parameters"`
			Responses map[string]json.RawMessage `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(r.Body, &doc); err != nil {
		t.Fatal(err)
	}
	hasHeader := func(path, method, name string) (found, required bool, maxLen float64) {
		op, ok := doc.Paths[path][method]
		if !ok {
			t.Fatalf("the document has no %s %s: %s", method, path, r.Text())
		}
		for _, p := range op.Parameters {
			if p.In == "header" && p.Name == name {
				ml, _ := p.Schema["maxLength"].(float64)
				return true, p.Required, ml
			}
		}
		return false, false, 0
	}
	statuses := func(path, method string) map[string]bool {
		op, ok := doc.Paths[path][method]
		if !ok {
			t.Fatalf("the document has no %s %s: %s", method, path, r.Text())
		}
		out := map[string]bool{}
		for s := range op.Responses {
			out[s] = true
		}
		return out
	}
	for _, op := range [][2]string{{"/v/pay", "post"}, {"/v/pay/{id}", "patch"}} {
		got := statuses(op[0], op[1])
		for _, s := range []string{"400", "409", "422", "503"} {
			if !got[s] {
				t.Errorf("%s %s does not list %s, which idempotency may answer: %v", op[1], op[0], s, got)
			}
		}
		found, reqd, maxLen := hasHeader(op[0], op[1], "Idempotency-Key")
		if !found || reqd || maxLen != 255 {
			t.Errorf("%s %s Idempotency-Key header: found=%v required=%v maxLen=%v; want true, false, 255", op[1], op[0], found, reqd, maxLen)
		}
	}
	for _, op := range [][2]string{{"/v/pay/{id}", "put"}, {"/v/pay/{id}", "get"}, {"/plain", "post"}} {
		got := statuses(op[0], op[1])
		for _, s := range []string{"409", "422", "503"} {
			if got[s] {
				t.Errorf("%s %s lists %s, which idempotency never answers there: %v", op[1], op[0], s, got)
			}
		}
		if found, _, _ := hasHeader(op[0], op[1], "Idempotency-Key"); found {
			t.Errorf("%s %s lists Idempotency-Key, which idempotency does not read there", op[1], op[0])
		}
	}
}

func TestTheAPIDocumentMarksIdempotencyHeaderRequiredAndHonorsCustomHeaderName(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "pay", Version: "1"})
		g := app.Public().Group("/req")
		g.Use(idempotency.New(idempotency.Options{Header: "X-Idem-Key", Required: true, MaxKeyLength: 64}))
		g.Post("/pay", func(context.Context, struct{ Body struct{ Amount int } }) (string, error) { return "", nil })
	})
	r := srv.Do(req("GET", "/openapi.json"))
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name     string         `json:"name"`
				In       string         `json:"in"`
				Required bool           `json:"required"`
				Schema   map[string]any `json:"schema"`
			} `json:"parameters"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(r.Body, &doc); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, p := range doc.Paths["/req/pay"]["post"].Parameters {
		if p.In == "header" && p.Name == "X-Idem-Key" {
			found = true
			if !p.Required {
				t.Error("X-Idem-Key should be required=true")
			}
			if ml, _ := p.Schema["maxLength"].(float64); ml != 64 {
				t.Errorf("maxLength = %v, want 64", ml)
			}
		}
	}
	if !found {
		t.Fatalf("missing X-Idem-Key header parameter in OpenAPI: %s", r.Text())
	}
}

func TestEveryAuthorizationLineIsPartOfTheScopeOfAKey(t *testing.T) {
	var calls atomic.Int64
	idem := idempotency.New(idempotency.Options{})
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/x", func(context.Context, struct{}) (string, error) { return fmt.Sprint(calls.Add(1)), nil }, bites.Use(idem))
	})
	send := func(second string) string {
		r := req("POST", "/x")
		r.Header = map[string][]string{"Idempotency-Key": {"k"}, "Authorization": {"Bearer gateway", "Bearer " + second}}
		return srv.Do(r).Text()
	}
	if a, b := send("ada"), send("bob"); a != `"1"` || b != `"2"` {
		t.Fatalf("two callers who differ in their second Authorization line shared a key: %s %s", a, b)
	}
	if again := send("ada"); again != `"1"` {
		t.Fatalf("the same two lines sent again were not replayed: %s", again)
	}
}

type client struct{ name string }

type chargeIn struct{ Client client }

func TestARouteKeyedByAnAPIKeyNeedsAScopeOnPostAndPatchOnly(t *testing.T) {
	var calls atomic.Int64
	run := func(context.Context, chargeIn) (string, error) { return fmt.Sprint(calls.Add(1)), nil }
	provide := func(app *bites.App) {
		app.Provide(func(_ context.Context, d struct {
			Key bites.APIKeyCredential `header:"X-API-Key"`
		}) (client, error) {
			return client{string(d.Key)}, nil
		})
	}

	app := bites.New(bites.Options{})
	provide(app)
	app.Public().Post("/charges", run, bites.Use(idempotency.New(idempotency.Options{})))
	err := app.Check()
	if err == nil || !strings.Contains(err.Error(), "from the header X-API-Key") || !strings.Contains(err.Error(), "Options.Scope") {
		t.Fatalf("a Provider's API key with no Scope: %v", err)
	}

	// A GET under the same Router's Use is passed through, so it is not refused; and with a Scope
	// each key has its own entries.
	scoped := idempotency.New(idempotency.Options{Scope: func(r bites.Request) string { return r.Header("X-API-Key") }})
	srv := start(t, func(app *bites.App) {
		provide(app)
		unscoped := app.Public().Group("/read")
		unscoped.Use(idempotency.New(idempotency.Options{}))
		unscoped.Get("/charges", run)
		app.Public().Post("/charges", run, bites.Use(scoped))
	})
	send := func(key string) string {
		r := req("POST", "/charges")
		r.Header = map[string][]string{"Idempotency-Key": {"k"}, "X-API-Key": {key}}
		return srv.Do(r).Text()
	}
	a, b, again := send("ada"), send("bob"), send("ada")
	if a == b || a != again {
		t.Fatalf("ada %s, bob %s, ada again %s", a, b, again)
	}
}

func TestAKeyInACookieOrATokenInAuthorizationNeedsNoScope(t *testing.T) {
	app := bites.New(bites.Options{})
	app.Provide(func(_ context.Context, d struct {
		Key bites.APIKeyCredential `cookie:"sid"`
	}) (client, error) {
		return client{string(d.Key)}, nil
	})
	run := func(context.Context, chargeIn) (string, error) { return "", nil }
	app.Require(bites.BearerToken(bites.NewSecret("t"))).Post("/charges", run, bites.Use(idempotency.New(idempotency.Options{})))
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
}

func TestTheHeadersOfAnAnswerCountAgainstMaxAnswer(t *testing.T) {
	var calls atomic.Int64
	idem := idempotency.New(idempotency.Options{MaxAnswer: 100})
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/big", func(context.Context, struct{}) (bites.Created[string], error) {
			calls.Add(1)
			return bites.Created[string]{Body: "ok", Header: bites.Header{"X-Trace": {strings.Repeat("t", 200)}}}, nil
		}, bites.Use(idem))
	})
	r := req("POST", "/big")
	r.Header = map[string][]string{"Idempotency-Key": {"k"}}
	if got := srv.Do(r); got.Status != 201 || len(got.Get("x-trace")) != 200 {
		t.Fatalf("first: %d %q", got.Status, got.Get("x-trace"))
	}
	if got := srv.Do(r); got.Status != 409 || !strings.Contains(got.Text(), "too large to keep") || calls.Load() != 1 {
		t.Fatalf("duplicate: %d %s, ran %d times", got.Status, got.Text(), calls.Load())
	}
}

// bigAnswers serves POST /big, which answers a string of size bytes: a kept answer is size+18
// bytes of Content-Type and body.
func bigAnswers(t *testing.T, o idempotency.Options, size int, calls *atomic.Int64) (*bitetest.Client, *logBuf) {
	t.Helper()
	body := strings.Repeat("x", size)
	return startLogged(t, func(app *bites.App) {
		app.Public().Post("/big", func(context.Context, struct{}) (string, error) {
			calls.Add(1)
			return body, nil
		}, bites.Use(idempotency.New(o)))
	})
}

func keyed(target, key string) bitetest.Request {
	r := req("POST", target)
	r.Header = map[string][]string{"Idempotency-Key": {key}}
	return r
}

func TestAnAnswerOfMaxAnswerIsReplayedAndOneByteMoreIsNot(t *testing.T) {
	for _, c := range []struct {
		name      string
		o         idempotency.Options
		maxAnswer int
	}{
		{"the defaults", idempotency.Options{}, 64 << 10},
		{"a MaxAnswer of 1 MiB and the default MaxBytes", idempotency.Options{MaxAnswer: 1 << 20}, 1 << 20},
		{"a MaxAnswer of 8 MiB", idempotency.Options{MaxAnswer: 8 << 20, MaxBytes: 64 << 20}, 8 << 20},
		{"a small MaxAnswer and MaxBytes of twice it", idempotency.Options{MaxAnswer: 1000, MaxBytes: 2000}, 1000},
	} {
		t.Run(c.name, func(t *testing.T) {
			var calls atomic.Int64
			srv, _ := bigAnswers(t, c.o, c.maxAnswer-18, &calls)
			srv.Do(keyed("/big", "k"))
			if got := srv.Do(keyed("/big", "k")); got.Status != 200 || got.Get("idempotent-replayed") != "true" || calls.Load() != 1 {
				t.Fatalf("an answer of MaxAnswer: %d %.200s, ran %d times", got.Status, got.Text(), calls.Load())
			}
			calls.Store(0)
			over, _ := bigAnswers(t, c.o, c.maxAnswer-17, &calls)
			over.Do(keyed("/big", "k"))
			if got := over.Do(keyed("/big", "k")); got.Status != 409 || calls.Load() != 1 {
				t.Fatalf("an answer one byte over MaxAnswer: %d, ran %d times", got.Status, calls.Load())
			}
		})
	}
}

func TestAStoreOfTheDefaultBoundsKeepsMaxKeysAnswersAndDropsTheOldestForOneMore(t *testing.T) {
	var calls atomic.Int64
	srv, logs := bigAnswers(t, idempotency.Options{}, 200, &calls)
	send := func(i int) *bitetest.Response { return srv.Do(keyed("/big", "k"+strconv.Itoa(i))) }
	for i := range 10_000 {
		send(i)
	}
	for i := range 10_000 {
		if got := send(i); got.Get("idempotent-replayed") != "true" {
			t.Fatalf("key %d of 10,000 was not replayed: %d, ran %d times", i, got.Status, calls.Load())
		}
	}
	if l := logs.String(); strings.Contains(l, "dropped") {
		t.Fatalf("a store at its bound dropped: %s", l)
	}
	send(10_000)
	if got := send(1); got.Get("idempotent-replayed") != "true" {
		t.Fatal("the second oldest answer was dropped for one more key")
	}
	if send(0); calls.Load() != 10_002 {
		t.Fatalf("the oldest answer was kept past MaxKeys: ran %d times", calls.Load())
	}
	l := logs.String()
	for _, want := range []string{"level=WARN", "dropped=1", "bound=MaxKeys", "keys=10000", "max_keys=10000", "max_bytes=16777216"} {
		if !strings.Contains(l, want) {
			t.Fatalf("the eviction line lacks %q: %s", want, l)
		}
	}
}

// flakyStore is the memory store with a Claim that commits and then fails, and a Complete that
// fails, as a shared store does when its connection ends at the wrong moment.
type flakyStore struct {
	idempotency.Store
	claimFails    atomic.Int64 // Claim takes the claim and then returns an error this many more times
	completeFails atomic.Int64 // Complete keeps nothing and returns an error this many more times
}

func newFlakyStore() *flakyStore { return &flakyStore{Store: idempotency.NewMemoryForTest()} }

func (s *flakyStore) Claim(ctx context.Context, c idempotency.Claim) (idempotency.Entry, error) {
	e, err := s.Store.Claim(ctx, c)
	if s.claimFails.Add(-1) >= 0 {
		return idempotency.Entry{}, context.DeadlineExceeded
	}
	return e, err
}

func (s *flakyStore) Complete(ctx context.Context, c idempotency.Completion) error {
	if s.completeFails.Add(-1) >= 0 {
		return errors.New("the store is gone")
	}
	return s.Store.Complete(ctx, c)
}

func TestAClaimThatFailsAfterTheStoreTookItLeavesNoClaim(t *testing.T) {
	p, s := &payments{}, newFlakyStore()
	s.claimFails.Store(1)
	srv, _, _ := startPayments(t, idempotency.Options{Store: s}, p)
	if r := srv.Do(pay("k", `{"amount":1}`)); r.Status != 500 || p.calls.Load() != 0 {
		t.Fatalf("first: %d, ran %d times", r.Status, p.calls.Load())
	}
	if r := srv.Do(pay("k", `{"amount":1}`)); r.Status != 201 || p.calls.Load() != 1 {
		t.Fatalf("retry: %d %s, ran %d times", r.Status, r.Text(), p.calls.Load())
	}
}

func TestACompleteThatFailsOnceIsTriedAgainAndTheRetryIsReplayed(t *testing.T) {
	p, s := &payments{}, newFlakyStore()
	s.completeFails.Store(1)
	srv, _, _ := startPayments(t, idempotency.Options{Store: s}, p)
	srv.Do(pay("k", `{"amount":1}`))
	if r := srv.Do(pay("k", `{"amount":1}`)); r.Status != 201 || r.Get("idempotent-replayed") != "true" || p.calls.Load() != 1 {
		t.Fatalf("retry: %d %s, ran %d times", r.Status, r.Text(), p.calls.Load())
	}
}

func TestAStoreThatCannotKeepTheAnswerButCanKeepThatItRanAnswersTheRetry409(t *testing.T) {
	p, s := &payments{}, newFlakyStore()
	s.completeFails.Store(2)
	srv, clk, logs := startPayments(t, idempotency.Options{Store: s}, p)
	srv.Do(pay("k", `{"amount":1}`))
	clk.Advance(time.Hour) // past InFlight: the key holds an answer, not a claim
	if r := srv.Do(pay("k", `{"amount":1}`)); r.Status != 409 || !strings.Contains(r.Text(), "was handled") || p.calls.Load() != 1 {
		t.Fatalf("retry: %d %s, ran %d times", r.Status, r.Text(), p.calls.Load())
	}
	if l := logs.String(); !strings.Contains(l, "level=ERROR") || !strings.Contains(l, "could not keep an answer") {
		t.Fatalf("log: %s", l)
	}
}

func TestACompleteThatAlwaysFailsKeepsTheClaimSoTheRetryIs409AndRunsNothing(t *testing.T) {
	p, s := &payments{}, newFlakyStore()
	s.completeFails.Store(1 << 30)
	srv, clk, logs := startPayments(t, idempotency.Options{Store: s}, p)
	if r := srv.Do(pay("k", `{"amount":1}`)); r.Status != 201 {
		t.Fatalf("first: %d", r.Status)
	}
	clk.Advance(59 * time.Second)
	if r := srv.Do(pay("k", `{"amount":1}`)); r.Status != 409 || !strings.Contains(r.Text(), "still running") || p.calls.Load() != 1 {
		t.Fatalf("retry within InFlight: %d %s, ran %d times", r.Status, r.Text(), p.calls.Load())
	}
	if l := logs.String(); !strings.Contains(l, "answered 409 until InFlight") {
		t.Fatalf("log: %s", l)
	}
	clk.Advance(2 * time.Second)
	if r := srv.Do(pay("k", `{"amount":1}`)); r.Status != 201 || p.calls.Load() != 2 {
		t.Fatalf("retry after InFlight: %d, ran %d times", r.Status, p.calls.Load())
	}
}

func TestARouteThatCanRunLongerThanInFlightIsRefusedOnPostAndPatch(t *testing.T) {
	run := func(context.Context, struct{}) (string, error) { return "", nil }
	body := func(context.Context, struct{ Body struct{ N int } }) (string, error) { return "", nil }
	idem := func() bites.RouteOption { return bites.Use(idempotency.New(idempotency.Options{})) }
	check := func(t *testing.T, o bites.Options, register func(*bites.App)) error {
		t.Helper()
		app := bites.New(o)
		register(app)
		return app.Check()
	}
	for name, c := range map[string]struct {
		o        bites.Options
		register func(*bites.App)
		refused  string
	}{
		"a Timeout of a minute":     {register: func(a *bites.App) { a.Public().Post("/x", run, idem(), bites.Timeout(time.Minute)) }},
		"a Timeout over it":         {register: func(a *bites.App) { a.Public().Post("/x", run, idem(), bites.Timeout(time.Minute+time.Millisecond)) }, refused: "1m0.001s"},
		"the default with a body":   {register: func(a *bites.App) { a.Public().Post("/x", body, idem()) }},
		"a HandlerTimeout and body": {o: bites.Options{Limits: bites.Limits{HandlerTimeout: 45 * time.Second}}, register: func(a *bites.App) { a.Public().Post("/x", body, idem()) }, refused: "1m15s"},
		"a HandlerTimeout, no body": {o: bites.Options{Limits: bites.Limits{HandlerTimeout: 2 * time.Minute}}, register: func(a *bites.App) { a.Public().Patch("/x", run, idem()) }, refused: "2m0s"},
		"InFlight raised to cover": {register: func(a *bites.App) {
			a.Public().Post("/x", run, bites.Use(idempotency.New(idempotency.Options{InFlight: time.Hour})), bites.Timeout(10*time.Minute))
		}},
		"a short TTL bounds it": {register: func(a *bites.App) {
			a.Public().Post("/x", run, bites.Use(idempotency.New(idempotency.Options{TTL: 10 * time.Second})))
		}, refused: "InFlight of 10s"},
		"a GET passes through": {register: func(a *bites.App) {
			g := a.Public().Group("/g")
			g.Use(idempotency.New(idempotency.Options{}))
			g.Get("/x", run, bites.Timeout(10*time.Minute))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			err := check(t, c.o, c.register)
			switch {
			case c.refused == "" && err != nil:
				t.Fatal(err)
			case c.refused != "" && (err == nil || !strings.Contains(err.Error(), c.refused) || !strings.Contains(err.Error(), "InFlight")):
				t.Fatalf("got %v, want a refusal naming %q", err, c.refused)
			}
		})
	}
}

func TestRequiredGivenToARouteThatNeedsNoKeyIsRefused(t *testing.T) {
	run := func(context.Context, struct{}) (string, error) { return "", nil }
	required := bites.Use(idempotency.New(idempotency.Options{Required: true}))
	for name, c := range map[string]struct {
		register func(*bites.App)
		refused  bool
	}{
		"a GET route":    {func(a *bites.App) { a.Public().Get("/x", run, required) }, true},
		"a DELETE route": {func(a *bites.App) { a.Public().Delete("/x", run, required) }, true},
		"a POST route":   {func(a *bites.App) { a.Public().Post("/x", run, required) }, false},
		"a PATCH route":  {func(a *bites.App) { a.Public().Patch("/x", run, required) }, false},
		"a group with a GET": {func(a *bites.App) {
			g := a.Public().Group("/g")
			g.Use(idempotency.New(idempotency.Options{Required: true}))
			g.Get("/x", run)
			g.Post("/x", run)
		}, false},
		"UseEach on every route": {func(a *bites.App) {
			g := a.Public().Group("/g")
			g.Defaults(bites.UseEach(func(bites.RouteInfo) (bites.Middleware, error) {
				return idempotency.New(idempotency.Options{Required: true}), nil
			}))
			g.Get("/x", run)
		}, false},
		"a route with no Required": {func(a *bites.App) { a.Public().Get("/x", run, bites.Use(idempotency.New(idempotency.Options{}))) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			app := bites.New()
			c.register(app)
			err := app.Check()
			if c.refused != (err != nil) || (err != nil && !strings.Contains(err.Error(), "Required")) {
				t.Fatalf("refused %v: %v", c.refused, err)
			}
		})
	}
}

func TestTheSameKeyOnAnotherHostIsAnotherKey(t *testing.T) {
	p := &payments{}
	srv, _, _ := startPayments(t, idempotency.Options{}, p)
	send := func(host string) *bitetest.Response { return srv.Do(pay("k", `{"amount":1}`, "Host", host)) }
	a := send("acme.example.com")
	b := send("globex.example.com")
	if a.Status != 201 || b.Status != 201 || b.Get("idempotent-replayed") != "" || p.calls.Load() != 2 {
		t.Fatalf("a second host got the first one's answer: %d %s %v", b.Status, b.Text(), b.Header)
	}
	if again := send("ACME.example.com"); again.Get("idempotent-replayed") != "true" || again.Text() != a.Text() {
		t.Fatalf("the first host's retry: %d %s", again.Status, again.Text())
	}
}

// A replay is answered only to a caller the route still lets in (ADR 0090): the middleware runs
// the rest of the chain, the Providers and the policies included, before a duplicate is answered,
// and only the Input and the handler are left out.

type member struct{ token string }

// guest is what the tests below revoke and count.
type guest struct {
	revoked  atomic.Bool
	provided atomic.Int64
}

func (g *guest) provide(_ context.Context, b bites.BearerCredential) (member, error) {
	g.provided.Add(1)
	if g.revoked.Load() {
		return member{}, bites.Unauthorized("the token was revoked")
	}
	return member{string(b)}, nil
}

func (g *guest) allow(_ context.Context, _ member) error {
	if g.revoked.Load() {
		return bites.Unauthorized("the token was revoked")
	}
	return nil
}

func bearer(token string) []string { return []string{"Authorization", "Bearer " + token} }

func wantStatus(t *testing.T, r *bitetest.Response, status int, what string) {
	t.Helper()
	if r.Status != status {
		t.Fatalf("%s: got %d %s, want %d", what, r.Status, r.Text(), status)
	}
}

func wantReplay(t *testing.T, r, first *bitetest.Response) {
	t.Helper()
	if r.Status != first.Status || r.Get("idempotent-replayed") != "true" || r.Text() != first.Text() {
		t.Fatalf("got %d replayed=%q %s, want the replay of %d %s", r.Status, r.Get("idempotent-replayed"), r.Text(), first.Status, first.Text())
	}
}

func TestAReplayIsRefusedToACallerTheRouteNoLongerLetsIn(t *testing.T) {
	p, g := &payments{}, &guest{}
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Provide(func(_ context.Context, b bites.BearerCredential) (member, error) { return member{string(b)}, nil })
		app.Require(bites.Allow(g.allow)).Post("/accounts/{id}/payments", p.handler, bites.Use(idempotency.New(idempotency.Options{})))
	}, func(o *bites.Options) { o.Observers = []bites.Observer{observe.AccessLog()} })
	send := func() *bitetest.Response { return srv.Do(pay("k", `{"amount":1}`, bearer("t1")...)) }
	first := send()
	wantStatus(t, first, 201, "the first request")

	g.revoked.Store(true)
	before := strings.Count(logs.String(), "idempotency=replayed")
	refused := send()
	wantStatus(t, refused, 401, "the same key and body after the token was revoked")
	if refused.Get("idempotent-replayed") != "" || strings.Contains(refused.Text(), "amount") {
		t.Fatalf("the refusal carries the kept answer: %v %s", refused.Header, refused.Text())
	}
	out := logs.String()
	if strings.Count(out, "idempotency=replayed") != before || !strings.Contains(out, "policy=") {
		t.Fatalf("the log of a refused replay says it was replayed, or names no policy:\n%s", out)
	}

	g.revoked.Store(false)
	wantReplay(t, send(), first)
	if p.calls.Load() != 1 {
		t.Fatalf("the handler ran %d times, want once", p.calls.Load())
	}
}

func TestADuplicateFromACallerTheRouteNoLongerLetsInIsNotToldAboutTheKey(t *testing.T) {
	g := &guest{}
	p := &payments{enter: make(chan struct{}), hold: make(chan struct{})}
	srv := start(t, func(app *bites.App) {
		app.Provide(g.provide)
		app.Require(bites.Authenticated[member]()).Post("/accounts/{id}/payments", p.handler, bites.Use(idempotency.New(idempotency.Options{})))
	})
	release := sync.OnceFunc(func() { close(p.hold) })
	defer release()
	running := doAsync(srv, pay("k", `{"amount":1}`, bearer("t1")...))
	<-p.enter
	g.revoked.Store(true)
	wantStatus(t, srv.Do(pay("k", `{"amount":1}`, bearer("t1")...)), 401, "while the first runs, the same request: not a 409")
	wantStatus(t, srv.Do(pay("k", `{"amount":2}`, bearer("t1")...)), 401, "while the first runs, another body: not a 422")
	g.revoked.Store(false)
	wantStatus(t, srv.Do(pay("k", `{"amount":1}`, bearer("t1")...)), 409, "let in again while the first runs")
	wantStatus(t, srv.Do(pay("k", `{"amount":2}`, bearer("t1")...)), 422, "let in again with another body")
	release()
	wantStatus(t, wait(t, running), 201, "the first request")
	g.revoked.Store(true)
	wantStatus(t, srv.Do(pay("k", `{"amount":2}`, bearer("t1")...)), 401, "after the first finished, another body: not a 422")
}

type traceKey struct{}

// TestAReplayRunsTheInnerMiddlewareAndProvidersAndNotTheHandlerOrItsInput: what the chain added to
// the answer on a replay is dropped, the kept answer is sent, and neither Validate nor the handler
// runs.
func TestAReplayRunsTheInnerMiddlewareAndProvidersAndNotTheHandlerOrItsInput(t *testing.T) {
	validated.Store(0)
	var handled, inner, seenStatus atomic.Int64
	var seenTrace atomic.Value
	mark := bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		n := inner.Add(1)
		res := next.Call(context.WithValue(ctx, traceKey{}, n))
		seenStatus.Store(int64(res.Status()))
		res.AddHeader("X-Inner", strconv.FormatInt(n, 10))
		res.AddHeader("Set-Cookie", "inner="+strconv.FormatInt(n, 10))
		return res, nil
	})
	srv := start(t, func(app *bites.App) {
		app.Provide(func(ctx context.Context, _ struct{}) (member, error) {
			seenTrace.Store(ctx.Value(traceKey{}).(int64))
			return member{}, nil
		})
		app.Public().Post("/payments", func(_ context.Context, in checkedIn) (bites.Created[payOut], error) {
			handled.Add(1)
			return bites.Created[payOut]{Body: payOut{N: 1}, Location: "/payments/1"}, nil
		}, bites.Use(idempotency.New(idempotency.Options{}), mark))
	})
	send := func() *bitetest.Response {
		r := jsonReq("POST", "/payments", `{"amount":1}`)
		r.Header["Idempotency-Key"] = []string{"k"}
		return srv.Fresh().Do(r) // a jar would send the inner middleware's cookie back, another scope
	}
	first, again := send(), send()
	wantReplay(t, again, first)
	if inner.Load() != 2 || seenTrace.Load() != int64(2) || handled.Load() != 1 || validated.Load() != 1 {
		t.Fatalf("inner ran %d times, the Provider saw %v, the handler ran %d times, Validate %d times", inner.Load(), seenTrace.Load(), handled.Load(), validated.Load())
	}
	if seenStatus.Load() != 204 {
		t.Fatalf("the inner middleware saw %d for a replay, want 204, the place of the handler that does not run", seenStatus.Load())
	}
	// The kept answer is the first one's; what the second run of the chain added is not on it.
	if x := values(again, "X-Inner"); len(x) != 1 || x[0] != "1" {
		t.Fatalf("X-Inner of the replay is %v, want only the kept 1", x)
	}
	if c := values(again, "Set-Cookie"); len(c) != 1 || c[0] != "inner=1" {
		t.Fatalf("Set-Cookie of the replay is %v, want only the kept inner=1", c)
	}
}

// values is every value of the header name in r, whatever case it was written in.
func values(r *bitetest.Response, name string) []string {
	var out []string
	for k, v := range r.Header {
		if strings.EqualFold(k, name) {
			out = append(out, v...)
		}
	}
	return out
}

var validated atomic.Int64

type checkedIn struct {
	User member
	Body struct{ Amount int }
}

func (*checkedIn) Validate() error { validated.Add(1); return nil }

func TestAnInnerMiddlewareThatAnswersOnAReplayIsTheAnswer(t *testing.T) {
	var closed atomic.Bool
	p := &payments{}
	gate := bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
		if closed.Load() {
			return bites.Response{}, bites.TooManyRequests("slow down")
		}
		return next.Call(ctx), nil
	})
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/accounts/{id}/payments", p.handler, bites.Use(idempotency.New(idempotency.Options{}), gate))
	})
	first := srv.Do(pay("k", `{"amount":1}`))
	closed.Store(true)
	wantStatus(t, srv.Do(pay("k", `{"amount":1}`)), 429, "an inner middleware that answers itself on a replay")
	closed.Store(false)
	wantReplay(t, srv.Do(pay("k", `{"amount":1}`)), first)
}

type adminUser struct{}

type partnerUser struct{}

func TestAPolicyThatAsksALazyAnyOfDecidesAReplay(t *testing.T) {
	var adminOK, partnerOK atomic.Bool
	var admins, partners atomic.Int64
	adminOK.Store(true)
	p := &payments{}
	srv := start(t, func(app *bites.App) {
		app.Provide(func(_ context.Context, b struct {
			K bites.Opt[string] `header:"X-Admin"`
		}) (adminUser, error) {
			admins.Add(1)
			if _, ok := b.K.Get(); !ok {
				return adminUser{}, fmt.Errorf("%w: %w", bites.ErrNoCredential, bites.Unauthorized("no admin"))
			}
			if !adminOK.Load() {
				return adminUser{}, bites.Forbidden("not an admin")
			}
			return adminUser{}, nil
		})
		app.Provide(func(_ context.Context, b struct {
			K bites.Opt[string] `header:"X-Partner"`
		}) (partnerUser, error) {
			partners.Add(1)
			if !partnerOK.Load() {
				return partnerUser{}, bites.Forbidden("not a partner")
			}
			return partnerUser{}, nil
		})
		app.Require(bites.AnyOf(bites.Authenticated[adminUser](), bites.Authenticated[partnerUser]())).
			Post("/accounts/{id}/payments", p.handler, bites.Use(idempotency.New(idempotency.Options{})))
	})
	send := func() *bitetest.Response { return srv.Do(pay("k", `{"amount":1}`, "X-Admin", "a")) }
	first := send()
	wantStatus(t, first, 201, "the first request")
	wantReplay(t, send(), first)
	if partners.Load() != 0 {
		t.Fatalf("the second policy ran %d times when the first allowed", partners.Load())
	}
	adminOK.Store(false)
	wantStatus(t, send(), 403, "an admin who is one no longer")
	if p.calls.Load() != 1 {
		t.Fatalf("the handler ran %d times", p.calls.Load())
	}
}

type account struct{}

func TestAProviderThatReadsThePathAndAHeaderDecidesAReplay(t *testing.T) {
	var frozen atomic.Bool
	p := &payments{}
	srv := start(t, func(app *bites.App) {
		accounts := app.Public().Group("/accounts/{id}")
		accounts.Provide(func(_ context.Context, in struct {
			Account int    `path:"id"`
			Tenant  string `header:"X-Tenant"`
		}) (account, error) {
			if frozen.Load() && in.Account == 7 && in.Tenant == "acme" {
				return account{}, bites.Forbidden("account %d is frozen", in.Account)
			}
			return account{}, nil
		})
		accounts.Require(bites.Authenticated[account]()).Post("/payments", p.handler, bites.Use(idempotency.New(idempotency.Options{})))
	})
	send := func() *bitetest.Response { return srv.Do(pay("k", `{"amount":1}`, "X-Tenant", "acme")) }
	first := send()
	wantStatus(t, first, 201, "the first request")
	wantReplay(t, send(), first)
	frozen.Store(true)
	refused := send()
	wantStatus(t, refused, 403, "the account was frozen")
	if !strings.Contains(refused.Text(), "account 7 is frozen") {
		t.Fatalf("not the Provider's own answer: %s", refused.Text())
	}
}

func TestAPanicInAProviderOnAReplayIsA500AndLeavesNothingBehind(t *testing.T) {
	var panics atomic.Bool
	p := &payments{}
	var retried atomic.Int64
	// An outer middleware that recovers and calls the chain again: what it runs the second time
	// must not be left in the replay's mode, where the handler does not run.
	again := bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (res bites.Response, err error) {
		defer func() {
			if recover() != nil {
				panics.Store(false)
				retried.Add(1)
				res, err = next.Call(ctx), nil
			}
		}()
		return next.Call(ctx), nil
	})
	srv := start(t, func(app *bites.App) {
		app.Provide(func(context.Context, struct{}) (member, error) {
			if panics.Load() {
				panic("the Provider broke")
			}
			return member{}, nil
		})
		app.Require(bites.Authenticated[member]()).Post("/accounts/{id}/payments", p.handler, bites.Use(idempotency.New(idempotency.Options{})))
		app.Require(bites.Authenticated[member]()).Post("/again/{id}", p.handler, bites.Use(again, idempotency.New(idempotency.Options{})))
	})
	first := srv.Do(pay("k", `{"amount":1}`))
	panics.Store(true)
	wantStatus(t, srv.Do(pay("k", `{"amount":1}`)), 500, "a Provider that panics on a replay")
	panics.Store(false)
	wantReplay(t, srv.Do(pay("k", `{"amount":1}`)), first)

	send := func(key string) *bitetest.Response {
		r := jsonReq("POST", "/again/1", `{"amount":1}`)
		r.Header["Idempotency-Key"] = []string{key}
		return srv.Do(r)
	}
	wantStatus(t, send("x"), 201, "the first request of the retrying route")
	panics.Store(true)
	before := p.calls.Load()
	res := send("x")
	if retried.Load() != 1 || res.Get("idempotent-replayed") != "true" || p.calls.Load() != before {
		t.Fatalf("retried %d times: %d %v %s, handler calls %d want %d", retried.Load(), res.Status, res.Header, res.Text(), p.calls.Load(), before)
	}
}

func TestATimeoutThatEndsAProviderOnAReplayIsThe503NotTheKeptAnswer(t *testing.T) {
	var slow atomic.Bool
	entered := make(chan struct{}, 1)
	clk := bitetest.NewClock()
	p := &payments{}
	srv := func() *bitetest.Client {
		c, _ := startLogged(t, func(app *bites.App) {
			app.Provide(func(ctx context.Context, _ struct{}) (member, error) {
				if slow.Load() {
					entered <- struct{}{}
					<-ctx.Done()
					return member{}, ctx.Err()
				}
				return member{}, nil
			})
			app.Require(bites.Authenticated[member]()).Post("/accounts/{id}/payments", p.handler,
				bites.Use(idempotency.New(idempotency.Options{})), bites.Timeout(time.Second))
		}, func(o *bites.Options) { o.Clock = clk })
		return c
	}()
	first := srv.Do(pay("k", `{"amount":1}`))
	wantStatus(t, first, 201, "the first request")
	slow.Store(true)
	done := doAsync(srv, pay("k", `{"amount":1}`))
	<-entered
	clk.Advance(2 * time.Second)
	res := wait(t, done)
	wantStatus(t, res, 503, "a Provider still running at the deadline")
	if res.Get("idempotent-replayed") != "" {
		t.Fatalf("the refusal says it is a replay: %v", res.Header)
	}
}

type cart struct{ User string }

func (c cart) SessionOwner() string { return c.User }

// sessionMap is a SessionStore that counts the times a session slid.
type sessionMap struct {
	mu      sync.Mutex
	data    map[string][]byte
	touched atomic.Int64
}

func (s *sessionMap) Load(_ context.Context, id string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.data[id]
	return d, ok, nil
}

func (s *sessionMap) Save(_ context.Context, id, _ string, d []byte, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[id] = d
	return nil
}

func (s *sessionMap) Renew(ctx context.Context, old, id, owner string, d []byte, exp time.Time) (bool, error) {
	if _, ok, _ := s.Load(ctx, old); !ok {
		return false, nil
	}
	return true, s.Save(ctx, id, owner, d, exp)
}

func (s *sessionMap) Touch(ctx context.Context, id string, _ time.Time) (bool, error) {
	s.touched.Add(1)
	_, ok, _ := s.Load(ctx, id)
	return ok, nil
}

func (s *sessionMap) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, id)
	return nil
}

func (s *sessionMap) DeleteOwner(context.Context, string, string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.data)
	clear(s.data)
	return n, nil
}

func TestASessionRouteReplaysOnlyWhileTheSessionLivesAndAReplayDoesNotSlideIt(t *testing.T) {
	st := &sessionMap{data: map[string][]byte{}}
	clk := bitetest.NewClock()
	p := &payments{}
	var logins *session.Sessions[cart]
	srv, _ := startLogged(t, func(app *bites.App) {
		logins = session.NewSessions[cart](app, session.SessionOptions{Keys: []bites.Key{{1}}, Store: st, MaxAge: 2 * time.Hour, RefreshAfter: time.Hour})
		app.Public().Post("/login", func(_ context.Context, in struct{ S session.Session[cart] }) (bites.NoContent, error) {
			in.S.Set(cart{User: "u1"})
			return bites.NoContent{}, nil
		})
		app.Require(bites.Authenticated[cart]()).Post("/accounts/{id}/payments", p.handler, bites.Use(idempotency.New(idempotency.Options{})))
	}, func(o *bites.Options) { o.Clock = clk })
	wantStatus(t, srv.Do(req("POST", "/login")), 204, "the sign in")
	first := srv.Do(pay("k", `{"amount":1}`))
	wantStatus(t, first, 201, "the first request")

	clk.Advance(90 * time.Minute) // due for a refresh, which a request that runs would make
	again := srv.Do(pay("k", `{"amount":1}`))
	wantReplay(t, again, first)
	if st.touched.Load() != 0 || again.Get("set-cookie") != "" {
		t.Fatalf("a replay slid the session: Touch %d, Set-Cookie %q", st.touched.Load(), again.Get("set-cookie"))
	}

	if _, err := logins.RevokeOwner(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	refused := srv.Do(pay("k", `{"amount":1}`))
	wantStatus(t, refused, 401, "the same key after every session of the User was revoked")
	if p.calls.Load() != 1 {
		t.Fatalf("the handler ran %d times", p.calls.Load())
	}
}

func TestAnIdempotencyInsideIdempotencyDoesNotKeepThePlaceholderOfAReplay(t *testing.T) {
	p := &payments{}
	// The inner store claims every key and keeps what it is given, so it would keep whatever the
	// outer's replay ran past it.
	inner := &keeping{}
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/accounts/{id}/payments", p.handler,
			bites.Use(idempotency.New(idempotency.Options{}), idempotency.New(idempotency.Options{Store: inner})))
	})
	first := srv.Do(pay("k", `{"amount":1}`))
	wantStatus(t, first, 201, "the first request")
	claims := inner.claims.Load()
	wantReplay(t, srv.Do(pay("k", `{"amount":1}`)), first)
	if inner.claims.Load() != claims {
		t.Fatalf("the inner middleware claimed %d more keys during a replay", inner.claims.Load()-claims)
	}
}

type keeping struct{ claims atomic.Int64 }

func (k *keeping) Claim(context.Context, idempotency.Claim) (idempotency.Entry, error) {
	k.claims.Add(1)
	return idempotency.Entry{State: idempotency.Claimed}, nil
}
func (*keeping) Complete(context.Context, idempotency.Completion) error { return nil }
func (*keeping) Release(context.Context, string, idempotency.Token) error {
	return nil
}

func TestABytesWithAStatusIsKeptOrLetGoByThatStatusAsAnyOtherAnswerIs(t *testing.T) {
	var calls atomic.Int64
	idem := idempotency.New(idempotency.Options{})
	srv, _ := startLogged(t, func(app *bites.App) {
		app.Public().Post("/b/{status}", func(_ context.Context, in struct {
			Status int `path:"status"`
		}) (bites.Bytes, error) {
			calls.Add(1)
			return bites.Bytes{Status: in.Status, ContentType: "text/plain", Body: []byte("x")}, nil
		}, bites.Use(idem))
	})
	srv = srv.WithoutContractCheck()
	for _, c := range []struct {
		status int
		kept   bool
	}{{201, true}, {303, true}, {400, false}, {500, false}} {
		calls.Store(0)
		r := bitetest.Request{Method: "POST", Target: "/b/" + strconv.Itoa(c.status), Header: map[string][]string{"Idempotency-Key": {"k" + strconv.Itoa(c.status)}}}
		first, again := srv.Do(r), srv.Do(r)
		wantCalls := int64(2)
		if c.kept {
			wantCalls = 1
		}
		if first.Status != c.status || again.Status != c.status || again.Text() != "x" || calls.Load() != wantCalls || (again.Get("idempotent-replayed") != "") != c.kept {
			t.Errorf("%d: %d then %d %v, ran %d times", c.status, first.Status, again.Status, again.Header, calls.Load())
		}
	}
}
