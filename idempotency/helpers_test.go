package idempotency_test

import (
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// The helpers the tests of this package share: an app served in memory whose log lines go to a
// buffer, and requests built in one line.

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

func startLogged(t *testing.T, register func(app *bites.App), opts ...func(*bites.Options)) (*bitetest.Server, *logBuf) {
	t.Helper()
	lb := &logBuf{}
	all := append([]func(*bites.Options){func(o *bites.Options) { o.Clock = bitetest.NewClock() }, func(o *bites.Options) { o.Logger = slog.New(slog.NewTextHandler(lb, nil)) }}, opts...)
	app := bites.New(optionsOf(all...))

	register(app)
	return bitetest.Start(t, app), lb
}

func start(t *testing.T, register func(app *bites.App)) *bitetest.Server {
	t.Helper()
	srv, _ := startLogged(t, register)
	return srv
}

func req(method, target string) bitetest.Request {
	return bitetest.Request{Method: method, Target: target}
}

func jsonReq(method, target, body string) bitetest.Request {
	return bitetest.Request{Method: method, Target: target, Body: []byte(body), Header: map[string][]string{"Content-Type": {"application/json"}}}
}

func wantProblem(t *testing.T, r bitetest.Response, status int, body string) {
	t.Helper()
	if r.Status != status || r.Get("content-type") != "application/problem+json" || r.Text() != body {
		t.Fatalf("got %d %s %s\nwant %d %s", r.Status, r.Get("content-type"), r.Text(), status, body)
	}
}

// doAsync sends r and returns the channel its response arrives on.
func doAsync(srv *bitetest.Server, r bitetest.Request) <-chan bitetest.Response {
	ch := make(chan bitetest.Response, 1)
	go func() { ch <- srv.Do(r) }()
	return ch
}

func wait(t *testing.T, ch <-chan bitetest.Response) bitetest.Response {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("no response")
		return bitetest.Response{}
	}
}

// optionsOf is the Options the functions fs set, in order.
func optionsOf(fs ...func(*bites.Options)) bites.Options {
	var o bites.Options
	for _, f := range fs {
		f(&o)
	}
	return o
}
