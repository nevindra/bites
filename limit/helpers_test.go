package limit_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// The helpers the external tests of this package share, as the core's tests have them.

type Empty struct{}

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

func req(method, target string) bitetest.Request {
	return bitetest.Request{Method: method, Target: target}
}

func wantProblem(t *testing.T, r bitetest.Response, status int, body string) {
	t.Helper()
	if r.Status != status || r.Get("content-type") != "application/problem+json" || r.Text() != body {
		t.Fatalf("got %d %s %s\nwant %d %s", r.Status, r.Get("content-type"), r.Text(), status, body)
	}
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

// startWith serves an app whose log lines go to a buffer the test can read, with extra options.
func startWith(t *testing.T, register func(app *bites.App), opts ...func(*bites.Options)) *bitetest.Server {
	t.Helper()
	srv, _ := startLogged(t, register, opts...)
	return srv
}

func startLogged(t *testing.T, register func(app *bites.App), opts ...func(*bites.Options)) (*bitetest.Server, *logBuf) {
	t.Helper()
	lb := &logBuf{}
	all := append([]func(*bites.Options){func(o *bites.Options) { o.Clock = bitetest.NewClock() }, func(o *bites.Options) { o.Logger = slog.New(slog.NewTextHandler(lb, nil)) }}, opts...)
	app := bites.New(optionsOf(all...))

	register(app)
	return bitetest.Start(t, app), lb
}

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

type docUser struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// docOf is the API document an app serves at /openapi.json, decoded.
func docOf(t *testing.T, register func(*bites.App)) map[string]any {
	t.Helper()
	srv := startWith(t, register)
	r := srv.Do(req("GET", "/openapi.json"))
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	var doc map[string]any
	if err := json.Unmarshal(r.Body, &doc); err != nil {
		t.Fatalf("the document is not JSON: %v\n%s", err, r.Body)
	}
	return doc
}

func dig(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

// optionsOf is the Options the functions fs set, in order.
func optionsOf(fs ...func(*bites.Options)) bites.Options {
	var o bites.Options
	for _, f := range fs {
		f(&o)
	}
	return o
}
