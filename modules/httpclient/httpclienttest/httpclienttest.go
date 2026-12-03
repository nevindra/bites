// Package httpclienttest is the test double of modules/httpclient: a http.RoundTripper that
// answers the calls of the code under test from routes the test declared, fails the test on a
// call no route covers, and records every call for the test to read.
//
// It stands where the network stands, as Options.Transport, so the real Client runs over it: its
// retries, its Sent classification, its limits and its log are the ones production has. A call
// that reaches no route does not reach the network either: nothing here dials.
//
//	fake := httpclienttest.New(t)
//	fake.Handle("POST api.example.com/charges", httpclienttest.Status(503), httpclienttest.JSON(201, charge))
//	client := httpclient.New(httpclient.Options{Transport: fake, Retry: httpclient.Retry{MaxAttempts: 2}})
//	// ... run the handler that uses client ...
//	calls := fake.CallsTo("POST api.example.com/charges") // two calls, the first answered 503
//
// A test is failed, with t.Errorf, in three cases: a call no route matches (a stray call), a
// route called more often than it has replies, and, when the test ends, a reply that was never
// used. The fake is safe for concurrent use.
package httpclienttest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// maxRecordedBody is the most bytes of a request body a Call keeps. The body is read to its end
// either way; what is over the cap is not kept, and Call.BodyTruncated says so.
const maxRecordedBody = 1 << 20

// reporter is what the fake needs of a test: testing.TB has it, and a test of the fake supplies
// its own to see the failures.
type reporter interface {
	Helper()
	Errorf(format string, args ...any)
	Cleanup(func())
}

// Fake is a http.RoundTripper that answers from declared routes. Make one with New and give it to
// httpclient.Options.Transport. The zero value is not usable.
type Fake struct {
	t reporter

	mu     sync.Mutex
	mux    *http.ServeMux
	routes []*route
	calls  []Call
}

type route struct {
	pattern string
	where   string // file:line of the Handle call
	replies []Reply
	used    int
}

// New returns a Fake for the test t. When t ends it fails the test for every declared reply that
// was never used, so a test that declares a call its code did not make is told.
func New(t testing.TB) *Fake {
	t.Helper()
	return newFake(t)
}

func newFake(t reporter) *Fake {
	f := &Fake{t: t, mux: http.NewServeMux()}
	t.Cleanup(f.verify)
	return f
}

// Handle declares a route: the calls whose method and URL match pattern, answered by replies in
// order, each reply once. A call that comes after the last reply fails the test as a stray call,
// and when the test ends a reply that was never used fails it too, so the replies are exactly the
// calls the code under test makes: use Times to say a reply answers more than one.
//
// pattern is a net/http ServeMux pattern with a method and a host, "POST api.example.com/charges",
// and its wildcards work as there: "GET api.example.com/users/{id}", "GET api.example.com/files/{path...}".
// The scheme and the query are not part of a pattern: https and http calls match the same route
// and the query is recorded in the Call and not matched. The method is required, since a route
// that answers any method hides a call with the wrong one; the host should be given, since a
// route with none (a pattern whose path starts right after the method) answers that path on every
// host.
//
// Handle panics, naming the line, for a pattern with a scheme or without a method, a pattern the
// ServeMux refuses or that conflicts with a route declared before, no replies, or a reply that is
// the zero Reply. Each pattern is declared once, with all its replies: a second Handle of the same
// pattern is a conflict, since a second way to build one sequence would leave the order to the
// order of the calls.
func (f *Fake) Handle(pattern string, replies ...Reply) {
	f.t.Helper()
	where := caller()
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("httpclienttest.Handle: %s\n\tregistered at %s", fmt.Sprintf(format, args...), where))
	}
	if strings.Contains(pattern, "://") {
		fail("the pattern %q has a scheme; write it without one, as \"POST api.example.com/charges\": http and https calls match the same route", pattern)
	}
	method, rest, hasSpace := strings.Cut(pattern, " ")
	if !hasSpace || method == "" || strings.Contains(method, "/") {
		fail("the pattern %q has no method; start it with one, as \"GET api.example.com/users/{id}\": a route that answers any method hides a call with the wrong one", pattern)
	}
	if strings.TrimSpace(rest) == "" {
		fail("the pattern %q has no path; give a host and a path, as \"GET api.example.com/users/{id}\"", pattern)
	}
	if len(replies) == 0 {
		fail("the route %q has no reply; give at least one, as httpclienttest.Status(200)", pattern)
	}
	var expanded []Reply
	for i, r := range replies {
		if r.kind == kindNone {
			fail("reply %d of the route %q is the zero Reply; build one with Status, JSON, Text, Refused, Lost, Hang or Func", i+1, pattern)
		}
		expanded = append(expanded, slices.Repeat([]Reply{r}, r.times)...)
	}
	rt := &route{pattern: pattern, where: where, replies: expanded}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.register(rt); err != nil {
		fail("the route %q is refused: %v; give each pattern one Handle with all its replies, and patterns that do not overlap", pattern, err)
	}
	f.routes = append(f.routes, rt)
}

// register adds rt to the mux, turning the mux's panic into an error.
func (f *Fake) register(rt *route) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	f.mux.HandleFunc(rt.pattern, func(_ http.ResponseWriter, r *http.Request) {
		if m, _ := r.Context().Value(matchKey{}).(*match); m != nil {
			m.route, m.req = rt, r
		}
	})
	return nil
}

type matchKey struct{}

type match struct {
	route *route
	req   *http.Request
}

// discard is the ResponseWriter the mux needs for the redirects and refusals it writes itself.
type discard struct{ h http.Header }

func (d *discard) Header() http.Header         { return d.h }
func (d *discard) Write(b []byte) (int, error) { return len(b), nil }
func (d *discard) WriteHeader(int)             {}

// RoundTrip answers req from the routes, so a Fake is an http.RoundTripper. It fires the
// httptrace hooks the way a transport does, so httpclient.Error.Sent is as real as it is for the
// network: false for Refused and for a stray call, which reach no server, true for every other
// reply, which a server answered or lost after the request's head was written.
func (f *Fake) RoundTrip(req *http.Request) (*http.Response, error) {
	f.t.Helper()
	body, truncated := readBody(req)
	m := &match{}
	r2 := req.Clone(context.WithValue(req.Context(), matchKey{}, m))
	if r2.Host == "" {
		r2.Host = req.URL.Host
	}
	if r2.Method == "" {
		r2.Method = http.MethodGet
	}
	f.mux.ServeHTTP(&discard{h: http.Header{}}, r2)

	call := Call{Method: r2.Method, URL: cloneURL(req.URL), Header: req.Header.Clone(), Body: body, BodyTruncated: truncated}
	hook(req.Context(), func(tr *httptrace.ClientTrace) {
		if tr.GetConn != nil {
			tr.GetConn(req.URL.Host)
		}
	})

	f.mu.Lock()
	var reply Reply
	var problem string
	switch {
	case m.route == nil:
		problem = f.strayLocked(call)
	case m.route.used >= len(m.route.replies):
		call.Pattern = m.route.pattern
		call.req = m.req
		problem = fmt.Sprintf("a call after the last reply of the route %q, which has %d: %s", m.route.pattern, len(m.route.replies), describe(call))
		problem += fmt.Sprintf("\n\tadd a reply to the route (declared at %s), or give a reply Times(n) if the code under test is meant to call it more often", m.route.where)
	default:
		call.Pattern = m.route.pattern
		call.req = m.req
		reply = m.route.replies[m.route.used]
		m.route.used++
	}
	f.calls = append(f.calls, call)
	f.mu.Unlock()

	if problem != "" {
		f.t.Errorf("httpclienttest: %s", problem)
		// A host the fake does not know: not sent, and permanent, so a client with retries does
		// not repeat a call that is a mistake of the test.
		return nil, &net.DNSError{Err: "no route in httpclienttest.Fake matches this call", Name: req.URL.Hostname(), IsNotFound: true}
	}
	return f.answer(req, call, reply)
}

// answer turns a reply into what the transport returns.
func (f *Fake) answer(req *http.Request, call Call, reply Reply) (*http.Response, error) {
	for reply.kind == kindFunc {
		reply = reply.fn(call)
		if reply.kind == kindNone {
			f.t.Errorf("httpclienttest: the Func of the route %q returned the zero Reply; return one built with Status, JSON, Text, Refused, Lost or Hang", call.Pattern)
			return nil, errors.New("httpclienttest: the Func returned the zero Reply")
		}
	}
	if reply.kind == kindRefused {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	}
	hook(req.Context(), func(tr *httptrace.ClientTrace) {
		if tr.WroteHeaders != nil {
			tr.WroteHeaders()
		}
		if tr.WroteRequest != nil {
			tr.WroteRequest(httptrace.WroteRequestInfo{})
		}
	})
	switch reply.kind {
	case kindLost:
		return nil, io.ErrUnexpectedEOF
	case kindHang:
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	h := reply.header.Clone()
	if h == nil {
		h = http.Header{}
	}
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", reply.status, http.StatusText(reply.status)),
		StatusCode:    reply.status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        h,
		Body:          io.NopCloser(bytes.NewReader(reply.body)),
		ContentLength: int64(len(reply.body)),
		Request:       req,
	}, nil
}

// strayLocked describes a call no route matches. f.mu is held.
func (f *Fake) strayLocked(call Call) string {
	var b strings.Builder
	fmt.Fprintf(&b, "a stray call, no route matches %s", describe(call))
	if len(f.routes) == 0 {
		b.WriteString("\n\tno route is declared")
	} else {
		b.WriteString("\n\tdeclared routes:")
		for _, rt := range f.routes {
			fmt.Fprintf(&b, "\n\t\t%s (%d of %d replies used)", rt.pattern, rt.used, len(rt.replies))
		}
	}
	fmt.Fprintf(&b, "\n\tdeclare it with f.Handle(%q, httpclienttest.Status(200)), or change the code under test so it does not make this call", call.Method+" "+call.URL.Host+call.URL.Path)
	return b.String()
}

// verify is the check at the end of the test: every declared reply was used.
func (f *Fake) verify() {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, rt := range f.routes {
		if rt.used < len(rt.replies) {
			f.t.Errorf("httpclienttest: the route %q (declared at %s) has %d replies and was called %d times, so the code under test did not make a call the test declared; remove the reply, or find why the call was not made", rt.pattern, rt.where, len(rt.replies), rt.used)
		}
	}
}

// Calls returns every call made so far, in the order they came, the stray ones included (their
// Pattern is empty). The slice is a copy.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// CallsTo returns the calls the route declared with pattern got, in order: the pattern as it was
// given to Handle. It is empty for a pattern that was never declared.
func (f *Fake) CallsTo(pattern string) []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Call
	for _, c := range f.calls {
		if c.Pattern == pattern {
			out = append(out, c)
		}
	}
	return out
}

// Call is one request the fake saw. Reading it does not touch the request the code under test
// made: every field is a copy.
type Call struct {
	// Method is the request's method, GET when the request had none.
	Method string
	// URL is the request's whole URL, the query included. A test reads its own data here; the
	// fake's failure messages leave the query's values and the credentials out.
	URL *url.URL
	// Header is a copy of the request's headers, as the client sent them: the traceparent of a
	// call made inside a handler is there.
	Header http.Header
	// Body is the request's body, read to its end, up to 1 MiB; nil when there was none.
	Body []byte
	// BodyTruncated is true when the body was over 1 MiB and Body holds its first MiB.
	BodyTruncated bool
	// Pattern is the pattern, as given to Handle, of the route that got the call, and empty for a
	// stray call.
	Pattern string

	req *http.Request
}

// PathValue returns the value the route's wildcard name matched in the call's path, as
// http.Request.PathValue does, and "" for a stray call or a name the pattern does not have.
func (c Call) PathValue(name string) string {
	if c.req == nil {
		return ""
	}
	return c.req.PathValue(name)
}

// describe is a call without the query's values or the credentials, for a failure message.
func describe(c Call) string {
	s := c.Method + " " + c.URL.Scheme + "://" + c.URL.Host + c.URL.EscapedPath()
	if q := c.URL.Query(); len(q) > 0 {
		keys := make([]string, 0, len(q))
		for k := range q {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		s += " (query: " + strings.Join(keys, ", ") + ")"
	}
	return s
}

type kind int

const (
	kindNone kind = iota
	kindResponse
	kindRefused
	kindLost
	kindHang
	kindFunc
)

// Reply is what a route does with one call. Build one with Status, JSON, Text, Refused, Lost,
// Hang or Func. The zero Reply is refused by Handle. A Reply is a value: With and Times return a
// changed copy.
type Reply struct {
	kind   kind
	status int
	body   []byte
	header http.Header
	fn     func(Call) Reply
	times  int
}

func response(status int, body []byte, contentType string) Reply {
	if status < 100 || status > 599 {
		panic(fmt.Sprintf("httpclienttest: the status %d is not an HTTP status; give 100 to 599\n\tregistered at %s", status, caller()))
	}
	r := Reply{kind: kindResponse, status: status, body: body, times: 1}
	if contentType != "" {
		r.header = http.Header{"Content-Type": {contentType}}
	}
	return r
}

// Status is a response with this status and no body. It panics, naming the line, for a status
// outside 100 to 599.
func Status(code int) Reply { return response(code, nil, "") }

// Text is a response with this status and body, as text/plain.
func Text(code int, body string) Reply {
	return response(code, []byte(body), "text/plain; charset=utf-8")
}

// JSON is a response with this status and v as its body, as application/json. It panics, naming
// the line, when v cannot be marshalled.
func JSON(code int, v any) Reply {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("httpclienttest.JSON: %v; give a value encoding/json can marshal\n\tregistered at %s", err, caller()))
	}
	return response(code, b, "application/json")
}

// Refused is a call that fails before anything is written, as a connection refused does: the
// client's Error has Sent false, and with retries on the call is repeated, for any method.
func Refused() Reply { return Reply{kind: kindRefused, times: 1} }

// Lost is a call whose connection is lost after the request was written, as a server that dies
// midway does: the client's Error has Sent true, and the call is repeated only when the request
// is idempotent.
func Lost() Reply { return Reply{kind: kindLost, times: 1} }

// Hang is a call the server never answers, after the request was written: it returns when the
// request's context ends, which is the client's Options.Timeout (move the Clock the client was
// given to reach it) or the caller's context. The client's Error has Sent true.
func Hang() Reply { return Reply{kind: kindHang, times: 1} }

// Func is a reply the test works out from the call, for an answer that depends on its body, its
// headers or its path values. f returns the reply to use, built with the other constructors, a
// Refused, Lost or Hang included, or another Func; it runs without the fake's lock held, so it may
// call Calls and CallsTo, and it may run on the goroutine of the code under test.
func Func(f func(Call) Reply) Reply {
	if f == nil {
		panic(fmt.Sprintf("httpclienttest.Func: f is nil; give a function that returns a Reply\n\tregistered at %s", caller()))
	}
	return Reply{kind: kindFunc, fn: f, times: 1}
}

// With returns the reply with the response header key set to value, as http.Header.Set does, for
// a Retry-After or a Location. It panics, naming the line, for a reply that is not a response
// (Status, Text, JSON): a Refused, Lost or Hang has no header to set, and a Func chooses its own.
func (r Reply) With(key, value string) Reply {
	if r.kind != kindResponse {
		panic(fmt.Sprintf("httpclienttest.Reply.With: only a Status, Text or JSON reply has headers; set them on the reply the Func returns\n\tregistered at %s", caller()))
	}
	h := r.header.Clone()
	if h == nil {
		h = http.Header{}
	}
	h.Set(key, value)
	r.header = h
	return r
}

// Times returns the reply made to answer n calls in a row, for a route the code under test calls
// n times with the same answer: Status(503).Times(2) is two replies. It panics, naming the line,
// for n below 1: a reply that answers no call is a reply to remove.
func (r Reply) Times(n int) Reply {
	if n < 1 {
		panic(fmt.Sprintf("httpclienttest.Reply.Times: n is %d; give 1 or more, or remove the reply\n\tregistered at %s", n, caller()))
	}
	r.times = n
	return r
}

func hook(ctx context.Context, f func(*httptrace.ClientTrace)) {
	if tr := httptrace.ContextClientTrace(ctx); tr != nil {
		f(tr)
	}
}

func readBody(req *http.Request) (body []byte, truncated bool) {
	if req.Body == nil || req.Body == http.NoBody {
		return nil, false
	}
	defer req.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(req.Body, maxRecordedBody+1))
	if len(b) > maxRecordedBody {
		io.Copy(io.Discard, req.Body)
		return b[:maxRecordedBody], true
	}
	return b, false
}

func cloneURL(u *url.URL) *url.URL {
	c := *u
	if u.User != nil {
		uu := *u.User
		c.User = &uu
	}
	return &c
}

// caller is file:line of the first frame outside this package's own code.
func caller() string {
	for skip := 2; skip < 8; skip++ {
		_, file, line, ok := runtime.Caller(skip)
		if !ok {
			break
		}
		if filepath.Base(file) != "httpclienttest.go" {
			return fmt.Sprintf("%s:%d", filepath.Base(file), line)
		}
	}
	return "unknown"
}
