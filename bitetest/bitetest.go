// Package bitetest runs a bites App over in-memory connections and a clock that moves only when
// told to (ADR 0027). Nothing is skipped between the bytes and the handler: the request goes
// through the engine's reader and parser, the router, the decoding and the writer exactly as a
// socket's would, minus the kernel. So a request and its 400, a body that is too large, a client
// that leaves mid-handler, or a timeout reached by advancing the clock are all tests with no port.
//
//	clk := bitetest.NewClock()
//	app := bites.New(bites.Options{Clock: clk})
//	app.Public().Get("/users/{id}", getUser)
//	c := bitetest.New(t, app) // runs app.Check, serves the app and stops it when the test ends
//
//	c.Get("/users/7").Expect(200)                                       // fails the test on another status
//	c.Get("/users/abc").Expect(400).ExpectInvalid("path.id")            // the 400 names the field
//	user := c.Get("/users/7").Expect(200).JSON[User]()                 // decoded as a client would
//	c.WithHeader("X-Token", "t").Post("/users", map[string]any{"name": "Ada"}).Expect(201)
//	clk.Advance(time.Minute)                                            // time moves only when told to
//
//	resp := c.Do(bitetest.Request{Method: "GET", Target: "/users/abc"}) // a request with every part named
//
// What it cannot simulate is the kernel: a reset connection, a partial write and a full socket
// buffer are covered by the engine's own loopback tests.
package bitetest

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/coreapi"
	"github.com/nevindra/bites/internal/memconn"
	"github.com/nevindra/bites/internal/schemacheck"
	"github.com/nevindra/bites/internal/servehook"
	"github.com/nevindra/bites/internal/testcodec"
	"github.com/nevindra/bites/internal/testlog"
	"github.com/nevindra/bites/internal/wire"
)

// Clock is a bites.Clock that moves only when Advance is called, so a timeout, an idle limit or a
// job's interval is tested by moving time forward instead of waiting for it (ADR 0027). Give it to
// the App with bites.Options.Clock before starting it. It is safe for concurrent use. Make one with
// NewClock; the zero Clock has no time and panics when used.
type Clock struct{ f *clock.Fake }

// NewClock returns a Clock reading 2026-01-01 00:00:00 UTC.
func NewClock() *Clock { return &Clock{clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))} }

// Now is the clock's time: where NewClock started it, plus every Advance since.
func (c *Clock) Now() time.Time { return c.f.Now() }

// AfterFunc schedules f to run once d has passed on this clock, that is during the Advance that
// reaches it, on the goroutine that called Advance. A d of zero or less is due at the next Advance,
// even Advance(0). Stop on the Timer it returns cancels a call that has not run.
func (c *Clock) AfterFunc(d time.Duration, f func()) bites.Timer { return c.f.AfterFunc(d, f) }

// Advance moves the clock forward by d and runs every function that falls due, earliest first,
// each with Now reading its own time, before it returns. A function may set new timers, which also
// run if they fall due within d. A job of job.Every or job.Cron runs on a goroutine of its own,
// started by its timer, so it may still be running when Advance returns: call Settle to wait for it.
func (c *Clock) Advance(d time.Duration) { c.f.Advance(d) }

// Settle waits until every run of a job.Every or job.Cron job that a timer of this clock
// started has returned, so a test reads what the job did without sleeping:
//
//	clk.Advance(time.Hour) // the hourly sweep is due
//	clk.Settle()           // and has finished
//
// A run that has not returned after five real seconds (or the wait WaitEnv sets) is a
// panic naming how many are still going: a job that waits on the test, as one that blocks to test an
// overlap, is not settled, so do not call Settle while one does.
func (c *Clock) Settle() {
	d, err := waitFromEnv()
	if err != nil {
		panic("bitetest: Clock.Settle: " + err.Error())
	}
	if n := c.f.Settle(d); n > 0 {
		panic(fmt.Sprintf("bitetest: Clock.Settle: %d job run(s) started by this clock's timers are still going after %s: a job that waits on the test does not settle", n, d))
	}
}

func init() {
	coreapi.HoldClock = func(clk any) func() {
		if c, ok := clk.(*Clock); ok && c.f != nil {
			return c.f.Hold()
		}
		return nil
	}
}

// Pending is the number of functions waiting to run: a test reads it to know that the code under
// test has set the timer it is about to expire, without sleeping.
func (c *Clock) Pending() int { return c.f.Pending() }

// Next is the time of the earliest pending function, and false when none is pending.
func (c *Clock) Next() (time.Time, bool) { return c.f.Next() }

// Key is a fixed key for a test's sessions, signer and sealer: the same 32 bytes on every call and
// in every process, so a cookie or a signed link one test made is read by another App given
// the same Key, and never the zero key bites refuses. It is a test's: bites keeps no secret in it, so
// an application that gave it to a production App would sign with a key anyone can read.
//
//	sessions := session.NewSessions[Login](app, session.SessionOptions{Keys: []bites.Key{bitetest.Key()}})
func Key() bites.Key {
	var k bites.Key
	for i := range k {
		k[i] = byte(i*7 + 1)
	}
	return k
}

// server is an App being served over memory: what every Client of one New shares.
type server struct {
	mu   sync.RWMutex
	app  *bites.App
	clk  bites.Clock
	ln   *memconn.Listener
	logs *testLog
	stop *stopper

	// watched is whether bitetest installed the log it reads, which is when the app has no
	// logger of its own: only then can it see a framework mistake (Client.ExpectMistake).
	watched bool

	docOnce sync.Once
	doc     *schemacheck.Document // the API document answers are held to (contract.go)
}

func (s *server) getApp() *bites.App {
	s.mu.RLock()
	app := s.app
	s.mu.RUnlock()
	return app
}

func (s *server) getLn() *memconn.Listener {
	s.mu.RLock()
	ln := s.ln
	s.mu.RUnlock()
	return ln
}

func (s *server) getLogs() *testLog {
	s.mu.RLock()
	logs := s.logs
	s.mu.RUnlock()
	return logs
}

// stopper is what the cleanup New registers holds of a server: what Close stops, given up once it
// is stopped. testing keeps a finished parallel test, with the cleanup functions it registered, until
// its parent test ends (for a top-level test, until the binary's last parallel test has finished), so a
// cleanup holding the server kept the whole App reachable, its routes, codecs and OpenAPI document,
// long after the test that started it, so a package of many parallel tests that each start an App
// held every one of them until its last test ended.
type stopper struct {
	mu   sync.Mutex
	srv  *server // nil for Listen, which has no Client
	app  *bites.App
	ln   net.Listener
	logs *testLog
	// second is that the app already had its server when this New or Listen served it: the end
	// of its test closes its listener and leaves the app to the first one's.
	second bool
}

// close stops serving, once: the whole app when stopApp says so, else this listener only.
func (st *stopper) close(stopApp bool) {
	st.mu.Lock()
	app, ln, logs := st.app, st.ln, st.logs
	st.app, st.ln, st.logs = nil, nil, nil
	st.mu.Unlock()
	if app == nil {
		return
	}
	if stopApp {
		servehook.Close(app)
	}
	ln.Close()
	logs.s.report()
	logs.stop()
}

// cleanup runs when the test ends: it stops the server and drops the server's references to the
// App and parsed API document, so even a user cleanup that accidentally retains a Client does not
// pin the App in memory until the package's last parallel test finishes.
func (st *stopper) cleanup() {
	st.close(!st.second)
	st.mu.Lock()
	srv := st.srv
	st.srv = nil
	st.mu.Unlock()
	if srv != nil {
		srv.mu.Lock()
		srv.app = nil
		srv.doc = nil
		srv.ln = nil
		srv.logs = nil
		srv.mu.Unlock()
	}
}

// New runs the app's Check, starts its Components, serves app on an in-memory listener and stops
// it when the test ends, returning the Client a test sends requests with. Every method of the
// Client fails t, with what it expected and what came, so a test reads as a list of sentences:
//
//	c := bitetest.New(t, app)
//	created := c.Post("/notes", NoteBody{Title: "milk"}).Expect(201).JSON[Note]()
//	c.Post("/notes", NoteBody{}).ExpectInvalid("body.title")
//
// The app's clock is the one its connections measure their deadlines on, so give the App a Clock
// to control them. Check's mistakes fail the test here, every one with its line, so a test that
// only calls New proves the app registers. A Shutdown called right after New stops a server that is
// serving.
//
// The Client keeps the cookies the app sets and sends them back, and sends Sec-Fetch-Site:
// same-origin as a page's own fetch does, so a CSRF check is met as a browser meets it; remove the
// field with WithHeader("Sec-Fetch-Site", "") to send the request of another site's page.
//
// An App that was not given a logger with bites.Options.Logger logs into t.Log instead of to the
// process's default logger, so its handler errors and recovered panics show only when the test
// fails or runs with -v, and its start-up records (bites: settings, bites: listening, the warning
// that Options.Hosts is nil) only with -v. A failed Expect of a 500 ends with the panic logged.
// One that was given a logger keeps it. Nothing is logged into t after the server is closed.
//
// Every answer to a route the app's API document describes is held to that document (ADR 0126):
// its status, its media type, its required headers and, for JSON, its body's members, types,
// enums, formats and bounds. An answer the document does not describe fails the test with the
// location and what was expected. An error answer the route does not list is held to the
// document's default, problem+json. A test that means to send one says so with
// Client.WithoutContractCheck. A connection read with Client.Conn and ReadResponse is not checked.
//
// An App that is already served, by New or Listen, is served beside the first: one app, one state
// and one log, the first one's, and the end of the first one's test stops it. An App that has
// stopped is not served again: build one for each test.
//
// When bitetest installed that log, the test also fails at its end for each framework mistake the
// app logged, a line with mistake=true: a OneOf with no variant chosen, a Bytes with a content type
// that is not type/subtype, or a handler that panicked on a
// *bites.LinkError from Route.URL, an InvalidAt location the route's Input does not have, or an
// Invalid whose pointer is not into the Input (a handler holds a copy). The first four were a 500
// or a panic after the handler had written, and a client that retries repeats the write. A test that provokes one on purpose says so with
// Client.ExpectMistake.
func New(t testing.TB, app *bites.App) *Client {
	t.Helper()
	clk := clockOf(app)
	s := &server{app: app, clk: clk, ln: memconn.Listen(clk)}
	s.stop, s.watched = serveTest(t, "bitetest.New", app, s.ln)
	s.stop.srv, s.logs = s, s.stop.logs
	waitReady(t, "bitetest.New", app)
	return &Client{tb: t, srv: s, jar: &jar{}, hdr: defaultHeader()}
}

// serveTest is what New and Listen share: it gives the app the test's log, registers the cleanup
// that stops it, runs its Check and its Components' start and serves ln on a goroutine of its own.
// by names the caller in a failure. It reports the stopper and whether the log is the one
// bitetest reads.
func serveTest(t testing.TB, by string, app *bites.App, ln net.Listener) (*stopper, bool) {
	t.Helper()
	logs := newTestLog(t)
	st := &stopper{app: app, ln: ln, logs: logs, second: servehook.Started(app)}
	watched := testlog.Set(app, slog.New(logs))
	// Not Client.Close: the cleanup releases the App and document once the test ends (see stopper).
	t.Cleanup(st.cleanup)
	servehook.ByHand(app)
	serve, err := servehook.Start(app, ln) // the server is built now, so a Shutdown right after New stops it
	if errors.Is(err, bites.ErrServerClosed) {
		t.Fatalf("%s: the app has already stopped (a Shutdown, a Close, or the end of the test that served it first), and an App is served once: build a new App for each test", by)
	}
	if err != nil {
		t.Fatalf("%s: the app did not start: %v", by, err)
	}
	go serve() // it returns once the listener or the app is closed, which the cleanup does
	return st, watched
}

// readyWait is the most New waits for the Components to be ready, however long BITETEST_WAIT is: a
// Component that is ready in a test is ready within a connect and a handshake.
const readyWait = 2 * time.Second

// waitReady returns once every Component that has a Ready answers true, which is when /readyz
// answers 200 and a deployment starts to send traffic (ADR 0079): a request of the test then meets
// the app as a client does, with a broker listening and a cache warm. It polls on real time, for
// the Components work on their own goroutines. A Component still not ready when the wait ends
// (BITETEST_WAIT, or two seconds when that is longer) is named in the test's log and the test goes
// on, as the app does: it serves while /readyz answers 503, which a test of that answer relies on.
func waitReady(t testing.TB, by string, app *bites.App) {
	t.Helper()
	d := min(wait(t), readyWait)
	deadline := time.Now().Add(d)
	for {
		names := servehook.NotReady(app)
		if len(names) == 0 {
			return
		}
		if !time.Now().Before(deadline) {
			t.Logf("%s: %s not ready after %s: the test goes on, as the app serves while its Ready returns false and /readyz answers 503; a Component that should be ready here has failed to start, so read the app's log above", by, strings.Join(names, ", "), d)
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// Close stops the server and closes every connection at once, without the drain Shutdown runs.
// A second call, such as the cleanup's after the test called it, does nothing.
func (c *Client) Close() { c.srv.stop.close(true) }

// Shutdown drains the app as a SIGTERM does: it fails readiness, waits Options.ShutdownDelay on
// the app's clock, stops accepting, waits for the requests in flight and stops the Components in
// reverse (ADR 0029). It returns once the drain is over, and fails the test when the drain returns
// an error or lasts longer than the real-time wait. A test of the requests served during
// Options.ShutdownDelay calls it on its own goroutine and moves the Clock.
func (c *Client) Shutdown() {
	c.tb.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait(c.tb))
	defer cancel()
	if err := servehook.Shutdown(c.srv.getApp(), ctx); err != nil {
		c.tb.Errorf("bitetest: the shutdown ended with an error: %v", err)
	}
}

// clockOf is the clock app measures its deadlines on.
func clockOf(app *bites.App) bites.Clock { return servehook.Clock(app).(bites.Clock) }

// WaitEnded returns once every request the server has received whole has ended, which is when
// the End of its Observers has run (ADR 0051, ADR 0027). Do returns when the answer is
// read, and the Observers' End runs after the last byte, so a test that looks at what an Observer
// recorded (an access record, a counter) calls WaitEnded first. It does not sleep or poll: it
// waits on the connections, and a connection reads its next request only after End. A request
// being handled, a stream still sending, and a connection the client closed but the server has
// not finished with are waited for; a WebSocket is settled once its upgrade has been answered
// (End runs at the 101), not when the socket closes, and a request the client has only partly
// sent is not waited for. If they do not settle in five real seconds (or the wait WaitEnv sets),
// for a handler held on the fake Clock for example, the test fails.
func (c *Client) WaitEnded() {
	c.tb.Helper()
	if d := wait(c.tb); !c.srv.getLn().Settled(d) {
		c.tb.Fatal("bitetest: a request has not ended in " + waitText(d))
	}
}

// Conn opens a raw connection to the server as the client at remote ("203.0.113.9:4000"), for a
// test that writes its own bytes: a pipelined request, a client that leaves, a slow head. Read an
// answer from it with ReadResponse. It is the one door below Do; a request that a Request can
// say is sent with Do.
func (c *Client) Conn(remote string) net.Conn {
	c.tb.Helper()
	ln := c.srv.getLn()
	if ln == nil {
		c.tb.Fatalf("bitetest: the app is not accepting connections, because the test has ended")
	}
	conn, err := ln.Dial(memconn.Addr{Name: remote})
	if err != nil {
		c.tb.Fatalf("bitetest: %v", c.explain(err))
	}
	return conn
}

// explain adds to an error of a connection why a test most often meets it once the server has
// stopped accepting: the app was shut down (Client.Shutdown, Client.Close or the test's end), and a
// shutdown with no Options.ShutdownDelay closes the listener at once, so a request after it is
// refused or its connection closed unanswered.
func (c *Client) explain(err error) error {
	ln := c.srv.getLn()
	if ln != nil && !ln.Closed() {
		return err
	}
	return fmt.Errorf("%w: the app is not accepting connections, because a shutdown has stopped it; "+
		"to test requests served while the app shuts down, give bites.New an Options.ShutdownDelay, which keeps "+
		"the listener open for the delay after the shutdown begins, and send them during it", err)
}

// Request is one request to send with Client.Do, the primitive every other method of the Client is
// built on. Host is "test" and Content-Length is set from the body unless Header gives them. A
// JSON body is given as a Go value in JSON, a form as a Form or as the value of the route's Form
// field in Form; Body is for the bytes themselves, such as JSON that is deliberately broken or a
// body that is neither JSON nor a form. Give one of Body, JSON and Form: a Request with two fails
// the test.
type Request struct {
	// Method is the HTTP method, such as GET.
	Method string
	// Target is the request path and query, such as /users/42?expand=true.
	Target string
	// Header holds the header fields to send, as Response.Header holds them: a name sent with
	// several values is sent as that many lines. Host is "test" unless set here. A field the
	// Client sends on every request (WithHeader) is not sent twice: this one wins. Every Client
	// sends Sec-Fetch-Site: same-origin, as a page's own fetch does, so a request given only an
	// Origin here still passes a CSRF check as same-origin: set Sec-Fetch-Site here too
	// ("cross-site"), or send it from c.WithHeader("Sec-Fetch-Site", "") to send none.
	Header map[string][]string
	// Body is the request body as bytes; Content-Length is set from it unless Header sets it.
	Body []byte
	// JSON is the request body as a Go value, usually the value of the route's Body field, written
	// as a client of the app writes it: with the app's own codec and naming policy (ADR 0074), so a
	// struct with no json tags arrives under the wire names the route reads ({"customer_name":...}
	// under SnakeCase), and a bites.Opt that is absent is left out. A map is written with its keys
	// sorted, nested maps included, and a tagged union by its variant. A struct held in an any (a value of a
	// map[string]any, an element of a []any) is written under Go's own field names (Description,
	// not description), so a route refuses it as an unknown field: send the route's Body struct.
	// Content-Type is application/json unless Header gives one. nil sends no body; send a
	// literal null, or any JSON a Go value cannot express, in Body. A value the app's codec cannot
	// write (a type with a channel or func field) fails the test with the reason, and so does a
	// Body type of bites that is not a JSON value (a Raw, whose Value is what to give, an Upload).
	JSON any
	// Form is the request body as a Form (its keys are the wire names, its files FileField values
	// made with File) or as the value of the route's Form field, written as a client of the app
	// writes the form: each text field under its wire name (the app's naming policy, or the
	// member's form tag), a list as repeated fields, an Opt that is absent left out. The body is
	// multipart/form-data when the Form holds a file, or the route's value has a file field, and
	// application/x-www-form-urlencoded otherwise. A file field of a route's value is never sent,
	// since it holds no content a test can give: send a Form with File values instead.
	// Content-Type is set unless Header gives one.
	Form any
	// Remote is the client address the server sees; "203.0.113.9:4000" if empty.
	Remote string
	// Follow makes Client.Do follow redirects (301, 302, 303, 307, 308) as a browser does, up to
	// ten, and answer the last response, with the ones it followed in its Redirects. A 301 or 302
	// to a POST, and a 303, become a GET with no body; a 307 and a 308 keep the method and body.
	// False answers the redirect itself, which is what a test of the redirect wants. A redirect is
	// followed with the cookies it set on the way.
	Follow bool
}

// Response is one response read back. Header names are lower-cased.
type Response struct {
	// Status is the status code of the response.
	Status int
	// Header holds the header fields, with names lower-cased.
	Header bites.Header
	// Body is the body bytes, with a chunked body decoded.
	Body []byte
	// Redirects are the redirect responses a Client followed to reach this one (Request.Follow),
	// first to last, each with its Location; nil when none was followed.
	Redirects []*Response

	// panicked is the panic the app logged while it answered this 500, which Expect and
	// ExpectInvalid add to their failure.
	panicked string

	tb  testing.TB // the test that sent the request, which the Expect methods and JSON fail
	app *bites.App // the app that answered, whose codec JSON reads with; nil for a Response built by hand
	req string     // "GET /users/7", for a failure's words
}

// Expect fails the test unless the status is status, naming the request, the status it got and
// the body. It returns r, so a check chains onto the next:
//
//	got := c.Get("/users/7").Expect(200).JSON[User]()
func (r *Response) Expect(status int) *Response {
	r.fail().Helper()
	if r.Status != status {
		r.fail().Fatalf("bitetest: %s answered %d, want %d\nheader: %v\nbody: %s%s", r.req, r.Status, status, r.Header, r.Body, r.why())
	}
	return r
}

// ExpectInvalid fails the test unless the answer is a 400 problem+json whose errors name every one
// of locations, each as the wire location the field reads from ("body.title", "query.limit",
// "path.id", "header.x-token"): the answer a client sees for an Input that does not hold. It
// reads the errors' locations and does not match the text, so a reworded message does not break
// it. Other locations in the answer are allowed; with none given it requires only the 400. It
// returns r.
//
//	c.Post("/notes", NoteBody{}).ExpectInvalid("body.title")
func (r *Response) ExpectInvalid(locations ...string) *Response {
	r.fail().Helper()
	if r.Status != 400 {
		r.fail().Fatalf("bitetest: %s answered %d, want a 400 naming %s\nbody: %s%s", r.req, r.Status, quoteList(locations), r.Body, r.why())
	}
	if ct := r.Get("Content-Type"); !strings.HasPrefix(ct, "application/problem+json") {
		r.fail().Fatalf("bitetest: %s answered 400 with Content-Type %q, want application/problem+json\nbody: %s", r.req, ct, r.Body)
	}
	var p struct {
		Errors []struct {
			Location string `json:"location"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(r.Body, &p); err != nil {
		r.fail().Fatalf("bitetest: the 400 of %s is not problem+json: %v\nbody: %s", r.req, err, r.Body)
	}
	have := make([]string, len(p.Errors))
	for i, e := range p.Errors {
		have[i] = e.Location
	}
	for _, want := range locations {
		if !slices.Contains(have, want) {
			r.fail().Fatalf("bitetest: the 400 of %s names %s, want it to name %q\nbody: %s", r.req, quoteList(have), want, r.Body)
		}
	}
	return r
}

// why is the line a failure adds for a 500 whose handler panicked, or "".
func (r *Response) why() string {
	if r.panicked == "" {
		return ""
	}
	return "\n" + r.panicked
}

// quoteList is names as `"a", "b"`, or "no location" for none.
func quoteList(names []string) string {
	if len(names) == 0 {
		return "no location"
	}
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = strconv.Quote(n)
	}
	return strings.Join(q, ", ")
}

// ExpectHeader fails the test unless the header field name, by any case, has value as its first
// value; an empty value requires that the field is absent or empty. It returns r.
func (r *Response) ExpectHeader(name, value string) *Response {
	r.fail().Helper()
	if got := r.Get(name); got != value {
		r.fail().Fatalf("bitetest: %s answered with %s %q, want %q\nheader: %v", r.req, name, got, value, r.Header)
	}
	return r
}

// fail is the test a Response fails: the one that sent the request. A Response a test built by
// hand has none, and fails nothing it can name, so it panics instead.
func (r *Response) fail() testing.TB {
	if r.tb == nil {
		panic("bitetest: a Response a test built by hand has no test to fail: take it from a Client")
	}
	return r.tb
}

// JSON decodes the body of r as a T and returns it, failing the test with the status and the body
// when it is not JSON of that shape. It reads as a client of the app reads: with the app's own
// codec and naming policy (ADR 0074), so an answer fills the handler's own output type, a
// bites.Opt, a bites.Null and a tagged union included ("created_at" fills CreatedAt under
// SnakeCase, and a union's variant is chosen by its discriminator).
//
// An answer is not a request, so the read is lenient where a request is strict: a member T has no
// field for is skipped, and a member the answer left out leaves its field zero, even one a
// request would require. A member of the wrong type, or JSON that is not JSON, fails the test.
// For a type the app's codec has no plan for (a map[string]any, an any, a type with a channel
// field) the body is read with encoding/json instead, matching a field name without case,
// underscores and dashes.
//
//	got := c.Get("/users/7").Expect(200).JSON[User]()
func (r *Response) JSON[T any]() T {
	r.fail().Helper()
	var v T
	if err := decodeJSON(r.app, r.Body, &v); err != nil {
		r.fail().Fatalf("bitetest: decoding the %d answer of %s as %T: %v\nbody: %s", r.Status, r.req, v, err, r.Body)
	}
	return v
}

// decodeJSON is how bitetest reads what the app wrote: with the app's codec when it has a plan for
// v's type, so what a client of the app reads is what the test reads. Without an app, or for a
// type with no plan, it falls back to encoding/json, where the app's wire names are its naming
// policy's (ADR 0011) and matching without case, underscores and dashes finds every field under
// any of them. An Opt, a Null and a Date are read as the app writes them there too.
func decodeJSON(app *bites.App, b []byte, v any) error {
	if app != nil {
		if ok, err := testcodec.Decode(app, b, v); ok {
			return err
		}
	}
	return json.Unmarshal(b, v, json.MatchCaseInsensitiveNames(true), wire.Unmarshalers)
}

// Text is the body as a string.
func (r *Response) Text() string { return string(r.Body) }

// Get returns the first value of a header, by any case of its name.
func (r *Response) Get(name string) string {
	if v := r.Header[strings.ToLower(name)]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// send writes one request on a new connection, reads one response and closes the connection. A
// response that does not arrive in five real seconds (or the wait WaitEnv sets) fails the test. The
// response is read while the request is written, so an answer the app gives before it has read the
// whole body (a 413 for a body over MaxBody, a 401 from a middleware) is returned as any other,
// though the app closed the connection on the rest of the body.
func (c *Client) send(r Request) *Response {
	c.tb.Helper()
	req := c.requestBytes(r)
	logs, panics := c.srv.getLogs(), 0
	if logs != nil {
		panics = logs.s.panicCount()
	}
	conn := c.Conn(remoteOf(r))
	defer conn.Close()
	written := make(chan error, 1)
	go func() {
		_, err := conn.Write(req)
		written <- err
	}()
	resp, err := c.read(conn, r.Method == "HEAD")
	if err != nil {
		select {
		case werr := <-written:
			if werr != nil {
				c.tb.Fatalf("bitetest: writing the request: %v", werr)
			}
		default:
		}
		c.tb.Fatalf("bitetest: %s %s: %v", r.Method, r.Target, c.explain(err))
	}
	resp.req = r.Method + " " + r.Target
	if resp.Status == 500 && logs != nil {
		resp.panicked = logs.s.panicSince(panics)
	}
	c.checkContract(r, resp)
	return resp
}

// ReadResponse reads one response from conn, a connection from Conn. head says the request was
// HEAD, so the body is not read.
func (c *Client) ReadResponse(conn net.Conn, head bool) *Response {
	c.tb.Helper()
	r, err := c.read(conn, head)
	if err != nil {
		c.tb.Fatalf("bitetest: %v", c.explain(err))
	}
	r.req = "the request"
	return r
}

// read reads one response from conn within the real-time wait (five seconds unless WaitEnv sets one).
func (c *Client) read(conn net.Conn, head bool) (*Response, error) {
	c.tb.Helper()
	d := wait(c.tb)
	type result struct {
		r   *Response
		err error
	}
	ch := make(chan result, 1)
	go func() {
		r, err := readResponse(bufio.NewReader(conn), head)
		ch <- result{r, err}
	}()
	select {
	case res := <-ch:
		if res.err != nil {
			return nil, fmt.Errorf("reading the response: %w", res.err)
		}
		res.r.app, res.r.tb = c.srv.getApp(), c.tb
		return res.r, nil
	case <-time.After(d):
		return nil, errors.New("no response in " + waitText(d))
	}
}

func readResponse(br *bufio.Reader, head bool) (*Response, error) {
	r, err := readHead(br)
	if err != nil {
		return nil, err
	}
	return readBody(br, r, head)
}

// readHead reads a response's status line and header fields.
func readHead(br *bufio.Reader) (*Response, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return nil, err
	}
	f := strings.Fields(line)
	if len(f) < 2 {
		return nil, io.ErrUnexpectedEOF
	}
	r := &Response{Header: bites.Header{}}
	r.Status, _ = strconv.Atoi(f[1])
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		l = strings.TrimRight(l, "\r\n")
		if l == "" {
			return r, nil
		}
		k, v, _ := strings.Cut(l, ": ")
		k = strings.ToLower(k)
		r.Header[k] = append(r.Header[k], v)
	}
}

// readBody reads the body of the response whose head is r. head says the request was HEAD.
func readBody(br *bufio.Reader, r *Response, head bool) (*Response, error) {
	hasBody := !head && r.Status >= 200 && r.Status != 204 && r.Status != 304
	if te := r.Header["transfer-encoding"]; hasBody && len(te) > 0 && strings.EqualFold(te[0], "chunked") {
		// A stream (ADR 0030): the chunks are joined; a connection cut before the terminating chunk
		// is an error, which is how a test sees a stream that was cut.
		for {
			l, err := br.ReadString('\n')
			if err != nil {
				return nil, err
			}
			n, err := strconv.ParseInt(strings.TrimSpace(l), 16, 64)
			if err != nil {
				return nil, err
			}
			if n == 0 {
				if _, err := br.ReadString('\n'); err != nil {
					return nil, err
				}
				return r, nil
			}
			off := len(r.Body)
			r.Body = append(r.Body, make([]byte, n)...)
			if _, err := io.ReadFull(br, r.Body[off:]); err != nil {
				return nil, err
			}
			if _, err := br.Discard(2); err != nil {
				return nil, err
			}
		}
	}
	if _, ok := r.Header["content-length"]; !ok && hasBody && len(r.Header["connection"]) > 0 && r.Header["connection"][0] == "close" {
		// An HTTP/1.0 stream: the body ends when the connection does.
		b, err := io.ReadAll(br)
		if err != nil {
			return nil, err
		}
		r.Body = b
		return r, nil
	}
	if n, ok := r.Header["content-length"]; ok && !head && r.Status >= 200 && r.Status != 204 && r.Status != 304 {
		cl, _ := strconv.Atoi(n[0])
		r.Body = make([]byte, cl)
		if _, err := io.ReadFull(br, r.Body); err != nil {
			return nil, err
		}
	}
	return r, nil
}
