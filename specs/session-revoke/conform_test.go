// Package sessionrevoke checks a Set with RevokeOthers, a refresh and a RevokeOwner against
// SessionRevoke.tla (ADR 0096): it drives the real app in the orders of the model, holding the
// handlers and the store's Delete of the old id, and checks that what the store holds and what the
// answers carry after each step is a behaviour of the spec.
package sessionrevoke

import (
	"context"
	"io"
	"log/slog"
	"math/rand/v2"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/session"
	"github.com/nevindra/bites/specs/spectest"
)

type login struct {
	UserID string `json:"userId"`
}

func (l login) SessionOwner() string { return l.UserID }

// store is a session store in memory whose Delete can be held: the Delete of the old id is the
// last call of a Set, so the test sees the store between the save and it.
type store struct {
	mu             sync.Mutex
	data           map[string][]byte
	owners         map[string]string
	hold           bool
	atDelete, goOn chan struct{}
}

func (s *store) Load(_ context.Context, id string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.data[id]
	return d, ok, nil
}

func (s *store) Save(_ context.Context, id, owner string, data []byte, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[id], s.owners[id] = data, owner
	return nil
}

func (s *store) Renew(_ context.Context, old, id, owner string, data []byte, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data[old]; !ok {
		return false, nil
	}
	s.data[id], s.owners[id] = data, owner
	return true, nil
}

func (s *store) Touch(_ context.Context, id string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.data[id]
	return ok, nil
}

func (s *store) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	hold := s.hold
	s.mu.Unlock()
	if hold {
		s.atDelete <- struct{}{}
		<-s.goOn
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, id)
	delete(s.owners, id)
	return nil
}

func (s *store) DeleteOwner(_ context.Context, owner, keep string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for id, o := range s.owners {
		if o == owner && id != keep {
			delete(s.data, id)
			delete(s.owners, id)
			n++
		}
	}
	return n, nil
}

func (s *store) ids() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for id := range s.data {
		out = append(out, id)
	}
	return out
}

// request is one of the two requests: the handler says it was entered and waits for what to do.
type request struct {
	entered  chan bool // whether the request came with its session
	do       chan bool // true: RevokeOthers; false: return
	did      chan struct{}
	answered chan *bitetest.Response
}

func newRequest() *request {
	return &request{entered: make(chan bool, 1), do: make(chan bool), did: make(chan struct{}), answered: make(chan *bitetest.Response, 1)}
}

type run struct {
	t       *testing.T
	st      *store
	srv     *bitetest.Client
	logins  *session.Sessions[login]
	w, r    *request
	s0, s2  string // the store's ids of the browser's session and of the other device's
	cookie  string
	rec     *spectest.Recorder
	wpc     string
	rpc     string
	revoked bool
	stale   bool
}

func start(t *testing.T) *run {
	r := &run{
		t:   t,
		st:  &store{data: map[string][]byte{}, owners: map[string]string{}, atDelete: make(chan struct{}), goOn: make(chan struct{})},
		rec: &spectest.Recorder{}, w: newRequest(), r: newRequest(), wpc: "start", rpc: "start",
	}
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	r.logins = session.NewSessions[login](app, session.SessionOptions{Keys: []bites.Key{{1}}, Store: r.st, MaxAge: 2 * time.Hour, RefreshAfter: time.Hour})
	type in struct{ S session.Session[login] }
	app.Public().Post("/login", func(_ context.Context, in in) (bites.NoContent, error) {
		in.S.Set(login{UserID: "ana"})
		return bites.NoContent{}, nil
	})
	app.Public().Post("/write", func(ctx context.Context, in in) (bites.NoContent, error) {
		_, found := in.S.Get()
		if found {
			in.S.Set(login{UserID: "ana"})
		}
		r.w.entered <- found
		for <-r.w.do {
			// A session that is gone is refused and ends nothing, which the store then shows.
			if _, err := in.S.RevokeOthers(ctx); err != nil && !strings.Contains(err.Error(), "no longer in the store") {
				t.Error(err)
			}
			r.w.did <- struct{}{}
		}
		return bites.NoContent{}, nil
	})
	app.Public().Get("/read", func(_ context.Context, in in) (bites.NoContent, error) {
		_, found := in.S.Get()
		r.r.entered <- found
		<-r.r.do
		return bites.NoContent{}, nil
	})
	r.srv = bitetest.New(t, app)
	signIn := func() (cookie, id string) {
		before := r.st.ids()
		res := r.srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/login"})
		cookie, _, _ = strings.Cut(res.Get("set-cookie"), ";")
		for _, id = range r.st.ids() {
			if !slices.Contains(before, id) {
				return cookie, id
			}
		}
		t.Fatalf("the sign-in saved no session: %d %s", res.Status, res.Text())
		return "", ""
	}
	r.cookie, r.s0 = signIn()
	_, r.s2 = signIn()
	clk.Advance(90 * time.Minute) // the session is due for a refresh
	r.observe("")
	return r
}

// observe records the store's rows, how far each request got and what its answers carried.
func (r *run) observe(action string) {
	rows := map[string]any{"s0": false, "s1": false, "s2": false}
	for _, id := range r.st.ids() {
		switch id {
		case r.s0:
			rows["s0"] = true
		case r.s2:
			rows["s2"] = true
		default:
			rows["s1"] = true
		}
	}
	r.rec.Observe(action, map[string]any{"rows": rows, "revoked": r.revoked, "wpc": r.wpc, "rpc": r.rpc, "stale": r.stale})
}

func (r *run) send(q *request, method, target string) string {
	r.t.Helper()
	go func() {
		q.answered <- r.srv.Fresh().Do(bitetest.Request{Method: method, Target: target, Header: map[string][]string{"Cookie": {r.cookie}}})
	}()
	select {
	case found := <-q.entered:
		if found {
			return "loaded"
		}
		return "gone"
	case <-time.After(10 * time.Second):
		r.t.Fatalf("%s %s did not reach its handler", method, target)
		return ""
	}
}

func (r *run) answer(q *request) *bitetest.Response {
	r.t.Helper()
	select {
	case res := <-q.answered:
		return res
	case <-time.After(10 * time.Second):
		r.t.Fatal("no answer")
		return nil
	}
}

// do takes one step of the model in the real code, and records what it did.
func (r *run) do(action string) {
	r.t.Helper()
	switch action {
	case "WStart":
		r.wpc = r.send(r.w, "POST", "/write")
		if r.wpc == "gone" {
			r.w.do <- false
			r.answer(r.w)
		}
	case "RStart":
		r.rpc = r.send(r.r, "GET", "/read")
		if r.rpc == "gone" {
			r.r.do <- false
			r.answer(r.r)
		}
	case "WRevokeOthers":
		r.w.do <- true
		<-r.w.did
		r.wpc = "others"
	case "WSave":
		r.st.mu.Lock()
		r.st.hold = true
		r.st.mu.Unlock()
		r.w.do <- false
		select {
		case <-r.st.atDelete:
			r.wpc = "settle"
		case res := <-r.w.answered:
			if res.Status != 401 || res.Get("set-cookie") != "" {
				r.t.Fatalf("a Set that was not saved: %d %s", res.Status, res.Text())
			}
			r.wpc = "ended"
		case <-time.After(10 * time.Second):
			r.t.Fatal("the save neither reached the store's Delete nor answered")
		}
	case "WSettle":
		r.st.mu.Lock()
		r.st.hold = false
		r.st.mu.Unlock()
		r.st.goOn <- struct{}{}
		if res := r.answer(r.w); res.Status != 204 || res.Get("set-cookie") == "" {
			r.t.Fatalf("a Set that was saved: %d %q", res.Status, res.Get("set-cookie"))
		}
		r.wpc = "done"
	case "RAfter":
		live := slices.Contains(r.st.ids(), r.s0)
		r.r.do <- false
		res := r.answer(r.r)
		if res.Status != 204 {
			r.t.Fatalf("the read: %d %s", res.Status, res.Text())
		}
		if res.Get("set-cookie") != "" && !live {
			r.stale = true
		}
		r.rpc = "done"
	case "Revoke":
		if _, err := r.logins.RevokeOwner(context.Background(), "ana"); err != nil {
			r.t.Fatal(err)
		}
		r.revoked = true
	default:
		r.t.Fatalf("the model took a step the test cannot: %s", action)
	}
	r.observe(action)
}

// end lets the requests still held finish, and checks what the model promises of the code.
func (r *run) end() {
	r.t.Helper()
	if r.revoked && len(r.st.ids()) != 0 {
		r.t.Errorf("RevokeOwner returned and %d sessions are left:\n%s", len(r.st.ids()), r.rec)
	}
	if r.stale {
		r.t.Errorf("an answer carried the refreshed cookie of an ended session:\n%s", r.rec)
	}
	switch r.wpc {
	case "loaded", "others":
		r.w.do <- false
		r.answer(r.w)
	case "settle":
		r.st.mu.Lock()
		r.st.hold = false
		r.st.mu.Unlock()
		r.st.goOn <- struct{}{}
		r.answer(r.w)
	}
	if r.rpc == "loaded" {
		r.r.do <- false
		r.answer(r.r)
	}
}

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// planted drives the code through the model's shortest run to the bug of plant.
func planted(t *testing.T, plant string) {
	f := folder(t)
	cfg := f.ConfigNamed(t, "SessionRevoke.cfg")
	steps := spectest.PlantedRun(t, f, cfg, plant)
	r := start(t)
	for _, s := range steps[1:] {
		name, _, _ := strings.Cut(strings.Trim(s.Action, "<>"), " ")
		r.do(name)
	}
	r.end()
	spectest.Conform(t, f, cfg, r.rec)
}

func TestASetAfterRevokeOthersBesideARevokeOwnerWritesNothing(t *testing.T) {
	planted(t, "KeepsLoadedId")
}

func TestASetBesideARevokeOwnerWritesNothing(t *testing.T) { planted(t, "RenewChecks") }

func TestARefreshBesideARevokeOwnerSendsNoCookie(t *testing.T) { planted(t, "RefreshAfterHandler") }

func TestEveryRandomOrderOfTheRequestsAndTheRevokeIsABehaviourOfTheSpec(t *testing.T) {
	f := folder(t)
	cfg := f.ConfigNamed(t, "SessionRevoke.cfg")
	spectest.Checker(t)
	for seed := range uint64(40) {
		rng := rand.New(rand.NewPCG(seed, 42))
		r := start(t)
		for {
			var can []string
			switch r.wpc {
			case "start":
				can = append(can, "WStart")
			case "loaded":
				can = append(can, "WRevokeOthers", "WSave")
			case "others":
				can = append(can, "WSave")
			case "settle":
				can = append(can, "WSettle")
			}
			switch r.rpc {
			case "start":
				can = append(can, "RStart")
			case "loaded":
				can = append(can, "RAfter")
			}
			if !r.revoked && len(can) > 0 {
				can = append(can, "Revoke")
			}
			if len(can) == 0 {
				break
			}
			r.do(can[rng.IntN(len(can))])
		}
		r.end()
		spectest.Conform(t, f, cfg, r.rec)
		if t.Failed() {
			t.Fatalf("seed %d", seed)
		}
	}
}
