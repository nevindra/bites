package observe_test

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// The helpers the external tests of this package share, as the root package's tests have them.

type GetUser struct {
	ID     int64           `path:"id"`
	Expand bites.Opt[bool] `query:"expand"`
}

type User struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Expand bool   `json:"expand"`
}

func getUser(_ context.Context, in GetUser) (User, error) {
	return User{ID: in.ID, Name: "Ada", Expand: in.Expand.Or(false)}, nil
}

func start(t *testing.T, register func(app *bites.App)) *bitetest.Client {
	t.Helper()
	return startWith(t, register)
}

type logBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func req(method, target string) bitetest.Request {
	return bitetest.Request{Method: method, Target: target}
}

func jsonReq(method, target, body string) bitetest.Request {
	return bitetest.Request{Method: method, Target: target, Body: []byte(body), Header: map[string][]string{"Content-Type": {"application/json"}}}
}

// endFunc is an Observer whose Start adds nothing.
type endFunc func(context.Context, bites.Request, bites.Outcome)

func (endFunc) Start(ctx context.Context, _ bites.Request) context.Context { return ctx }

func (f endFunc) End(ctx context.Context, req bites.Request, out bites.Outcome) {
	f(ctx, req, out)
}

func sessionFromHeader(n *atomic.Int32) func(context.Context, bites.Request) (Session, error) {
	return func(_ context.Context, req bites.Request) (Session, error) {
		if n != nil {
			n.Add(1)
		}
		tok := req.Header("authorization")
		if tok == "" {
			return Session{}, bites.Unauthorized("no session")
		}
		return Session{Token: tok}, nil
	}
}

func callerFromSession(_ context.Context, deps struct {
	Req     bites.Request
	Session Session
}) (Caller, error) {
	deps.Req.AddLogAttrs(slog.String("caller", "user-"+deps.Session.Token))
	return Caller{Name: "user-" + deps.Session.Token}, nil
}

func me(_ context.Context, in Me) (meOut, error) {
	return meOut{Name: in.Caller.Name, Verbose: in.Verbose.Or(false)}, nil
}

func withAuth(tok string) bitetest.Request {
	return bitetest.Request{Method: "GET", Target: "/me", Header: map[string][]string{"Authorization": {tok}}}
}

func ok[In any](context.Context, In) (struct{}, error) { return struct{}{}, nil }

type (
	Empty     struct{}
	BodyOnGet struct{ Body struct{ Name string } }
	WithAuth  struct{ Auth string }
)

// waitFor polls cond for up to five real seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}
func startWith(t *testing.T, register func(app *bites.App), opts ...func(*bites.Options)) *bitetest.Client {
	t.Helper()
	srv, _ := startLogged(t, register, opts...)
	return srv
}

// The types a Provider fills in these tests. Session comes from a header; Caller and Org are built
// from the Session, so a route that asks for both runs the Session Provider once.
type (
	Session struct{ Token string }
	Caller  struct{ Name string }
	Org     struct{ Slug string }
)

type Me struct {
	Caller  Caller
	Verbose bites.Opt[bool] `query:"verbose"`
}

type meOut struct {
	Name    string `json:"name"`
	Verbose bool   `json:"verbose"`
}

func startLogged(t *testing.T, register func(app *bites.App), opts ...func(*bites.Options)) (*bitetest.Client, *logBuf) {
	t.Helper()
	lb := &logBuf{}
	o := bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(lb, nil))}
	for _, f := range opts {
		f(&o)
	}
	app := bites.New(o)

	register(app)
	return bitetest.New(t, app), lb
}

// bitetestWith is a GET to target with the headers given as name, value pairs.
func bitetestWith(target string, h ...string) bitetest.Request {
	r := bitetest.Request{Method: "GET", Target: target, Header: map[string][]string{}}
	for i := 0; i+1 < len(h); i += 2 {
		r.Header[h[i]] = append(r.Header[h[i]], h[i+1])
	}
	return r
}
