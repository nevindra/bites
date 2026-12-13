package middleware_test

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/ws"
	"github.com/nevindra/bites/observe"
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

func startWith(t *testing.T, register func(app *bites.App), opts ...func(*bites.Options)) *bitetest.Client {
	t.Helper()
	srv, _ := startLogged(t, register, opts...)
	return srv
}

func req(method, target string) bitetest.Request {
	return bitetest.Request{Method: method, Target: target}
}

func wantProblem(t *testing.T, r *bitetest.Response, status int, body string) {
	t.Helper()
	if r.Status != status || r.Get("content-type") != "application/problem+json" || r.Text() != body {
		t.Fatalf("got %d %s %s\nwant %d %s", r.Status, r.Get("content-type"), r.Text(), status, body)
	}
}

func newRecorder(name string, mu *sync.Mutex, log *[]string) *recorder {
	return &recorder{name: name, mu: mu, log: log, outs: make(chan bites.Outcome, 16), reqs: make(chan bites.Request, 16)}
}

// observed starts an app with the recorder as its only Observer and a log the test can read.
func observed(t *testing.T, rec bites.Observer, register func(*bites.App), opts ...func(*bites.Options)) (*bitetest.Client, *bitetest.Clock, *logBuf) {
	t.Helper()
	lb := &logBuf{}
	clk := bitetest.NewClock()
	o := bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(lb, nil)), Observers: []bites.Observer{rec}}
	for _, f := range opts {
		f(&o)
	}
	app := bites.New(o)

	register(app)
	return bitetest.New(t, app), clk, lb
}

func recoverMessage(f func()) (msg string) {
	defer func() {
		if v := recover(); v != nil {
			if err, ok := v.(error); ok {
				msg = err.Error()
			} else {
				msg = fmt.Sprint(v)
			}
		}
	}()
	f()
	return ""
}

type (
	Empty     struct{}
	BodyOnGet struct{ Body struct{ Name string } }
	WithAuth  struct{ Auth string }
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

type (
	wsIn struct {
		ID int64 `path:"id"`
	}
	wsMsg struct{ Text string }
	wsOut struct {
		Text string `json:"text"`
	}
)

// handshake sends the upgrade request for target over c and reads the answer; extra are header
// lines ("Origin: https://x"). A request line other than a valid handshake is made by naming the
// method and leaving out headers with raw.
func handshake(t *testing.T, c net.Conn, target string, extra ...string) *wsc {
	t.Helper()
	req := "GET " + target + " HTTP/1.1\r\nHost: test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: " + wsKey + "\r\nSec-WebSocket-Version: 13\r\n"
	for _, e := range extra {
		req += e + "\r\n"
	}
	return rawHandshake(t, c, req+"\r\n")
}

// memWS opens a WebSocket on an in-memory server and requires the 101.
func memWS(t *testing.T, srv *bitetest.Client, target string, extra ...string) *wsc {
	t.Helper()
	w := handshake(t, srv.Conn("203.0.113.9:4000"), target, extra...)
	if w.status != 101 {
		t.Fatalf("handshake answered %d %v %s", w.status, w.hdr, w.body)
	}
	return w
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

// recorder is an Observer that writes what it is told into a shared list and hands each Outcome
// to the test.
type recorder struct {
	name string
	mu   *sync.Mutex
	log  *[]string
	outs chan bites.Outcome
	reqs chan bites.Request

	panicStart, panicEnd bool
}

func (r *recorder) note(s string) {
	r.mu.Lock()
	*r.log = append(*r.log, s)
	r.mu.Unlock()
}

func (r *recorder) Start(ctx context.Context, req bites.Request) context.Context {
	r.note("start " + r.name)
	if r.panicStart {
		panic("start " + r.name)
	}
	return context.WithValue(ctx, obsKey(r.name), r.name)
}

func (r *recorder) End(ctx context.Context, req bites.Request, out bites.Outcome) {
	r.note(fmt.Sprintf("end %s ctx=%v", r.name, ctx.Value(obsKey(r.name))))
	r.reqs <- req
	r.outs <- out
	if r.panicEnd {
		panic("end " + r.name)
	}
}

func (r *recorder) outcome(t *testing.T) bites.Outcome {
	t.Helper()
	select {
	case o := <-r.outs:
		return o
	case <-time.After(5 * time.Second):
		t.Fatal("End was not called in 5 s")
		return bites.Outcome{}
	}
}

func (r *recorder) none(t *testing.T) {
	t.Helper()
	select {
	case o := <-r.outs:
		t.Fatalf("End was called: %+v", o)
	case <-time.After(20 * time.Millisecond):
	}
}

// writeCompressed sends payload as the first frame of a compressed message: RSV1 set.
func (w *wsc) writeCompressed(op ws.Opcode, payload []byte) {
	w.t.Helper()
	f := ws.AppendClientFrame(nil, true, op, payload, [4]byte{9, 8, 7, 6})
	f[0] |= 0x40
	if _, err := w.c.Write(f); err != nil {
		w.t.Fatal(err)
	}
}

// nextRaw reads one frame with its first byte, which has RSV1.
func (w *wsc) nextRaw() (b0 byte, op ws.Opcode, p []byte) {
	w.t.Helper()
	var h [2]byte
	if _, err := io.ReadFull(w.br, h[:]); err != nil {
		w.t.Fatalf("the connection ended: %v", err)
	}
	n := int(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		io.ReadFull(w.br, b[:])
		n = int(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		io.ReadFull(w.br, b[:])
		n = int(binary.BigEndian.Uint64(b[:]))
	}
	p = make([]byte, n)
	if _, err := io.ReadFull(w.br, p); err != nil {
		w.t.Fatal(err)
	}
	return h[0], ws.Opcode(h[0] & 0x0f), p
}

type wsc struct {
	t      *testing.T
	c      net.Conn
	br     *bufio.Reader
	status int
	hdr    map[string]string
	body   string
}

const wsKey = "dGhlIHNhbXBsZSBub25jZQ=="

func rawHandshake(t *testing.T, c net.Conn, req string) *wsc {
	t.Helper()
	if _, err := c.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	w := &wsc{t: t, c: c, br: bufio.NewReader(c), hdr: map[string]string{}}
	line := w.line()
	f := strings.Fields(line)
	if len(f) < 2 {
		t.Fatalf("no status line: %q", line)
	}
	w.status, _ = strconv.Atoi(f[1])
	for l := w.line(); l != ""; l = w.line() {
		k, v, _ := strings.Cut(l, ": ")
		w.hdr[strings.ToLower(k)] = v
	}
	if n, ok := w.hdr["content-length"]; ok && w.status != 101 && !strings.HasPrefix(req, "HEAD ") {
		cl, _ := strconv.Atoi(n)
		b := make([]byte, cl)
		if _, err := io.ReadFull(w.br, b); err != nil {
			t.Fatal(err)
		}
		w.body = string(b)
	}
	return w
}

func (w *wsc) line() string {
	w.t.Helper()
	type res struct {
		s   string
		err error
	}
	ch := make(chan res, 1)
	go func() { s, err := w.br.ReadString('\n'); ch <- res{s, err} }()
	select {
	case r := <-ch:
		if r.err != nil {
			w.t.Fatalf("reading the handshake answer: %v", r.err)
		}
		return strings.TrimRight(r.s, "\r\n")
	case <-time.After(5 * time.Second):
		w.t.Fatal("no handshake answer in 5 s")
		return ""
	}
}

// write sends one masked frame.
func (w *wsc) write(fin bool, op ws.Opcode, p []byte) {
	w.t.Helper()
	if _, err := w.c.Write(ws.AppendClientFrame(nil, fin, op, p, [4]byte{9, 8, 7, 6})); err != nil {
		w.t.Fatalf("writing a frame: %v", err)
	}
}

func (w *wsc) text(s string) { w.t.Helper(); w.write(true, ws.OpText, []byte(s)) }

func (w *wsc) closeWith(code uint16, reason string) {
	w.t.Helper()
	p := binary.BigEndian.AppendUint16(nil, code)
	w.write(true, ws.OpClose, append(p, reason...))
}

// try reads one server frame, or the error that ended the connection.
func (w *wsc) try() frameRead {
	w.t.Helper()
	ch := make(chan frameRead, 1)
	go func() { ch <- readFrame(w.br) }()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		w.t.Fatal("no frame in 5 s")
		return frameRead{}
	}
}

// next reads one frame and fails the test if the connection ended instead.
func (w *wsc) next() (ws.Opcode, []byte) {
	w.t.Helper()
	r := w.try()
	if r.err != nil {
		w.t.Fatalf("the connection ended: %v", r.err)
	}
	return r.op, r.p
}

func (w *wsc) expectText(want string) {
	w.t.Helper()
	op, p := w.next()
	if op != ws.OpText || string(p) != want {
		w.t.Fatalf("got opcode %d %q, want text %q", op, p, want)
	}
}

// expectClose reads a Close frame and returns its status and reason.
func (w *wsc) expectClose(code uint16) string {
	w.t.Helper()
	op, p := w.next()
	for op == ws.OpPing { // a heartbeat that fell due while the test moved the clock
		op, p = w.next()
	}
	if op != ws.OpClose || len(p) < 2 {
		w.t.Fatalf("got opcode %d %q, want a Close with %d", op, p, code)
	}
	if got := binary.BigEndian.Uint16(p); got != code {
		w.t.Fatalf("closed with %d %q, want %d", got, p[2:], code)
	}
	return string(p[2:])
}

// expectEOF requires the connection to end, discarding any frames still in flight.
func (w *wsc) expectEOF() {
	w.t.Helper()
	for range 100 {
		r := w.try()
		if r.err != nil {
			return
		}
	}
	w.t.Fatal("the connection did not end")
}

type obsKey string

type frameRead struct {
	op  ws.Opcode
	p   []byte
	err error
}

func readFrame(br *bufio.Reader) frameRead {
	var h [2]byte
	if _, err := io.ReadFull(br, h[:]); err != nil {
		return frameRead{err: err}
	}
	n := int(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(br, b[:]); err != nil {
			return frameRead{err: err}
		}
		n = int(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(br, b[:]); err != nil {
			return frameRead{err: err}
		}
		n = int(binary.BigEndian.Uint64(b[:]))
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(br, p); err != nil {
		return frameRead{err: err}
	}
	return frameRead{op: ws.Opcode(h[0] & 0x0f), p: p}
}

// accessRecords are the "request" records a JSON handler wrote into lb, in order.
func accessRecords(t *testing.T, lb *logBuf) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(lb.String()), "\n") {
		if line == "" {
			continue
		}
		m := map[string]any{}
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("not a JSON record: %q", line)
		}
		if m["msg"] == "request" {
			out = append(out, m)
		}
	}
	return out
}

// waitRecords waits until the Observers' End of every request srv has received has run, and
// returns the n "request" records lb then holds. The record is written at End, after the last
// byte, so a client can read its answer before the record exists (ADR 0051); WaitEnded waits for
// it without sleeping (ADR 0027).
func waitRecords(t *testing.T, srv *bitetest.Client, lb *logBuf, n int) []map[string]any {
	t.Helper()
	srv.WaitEnded()
	recs := accessRecords(t, lb)
	if len(recs) != n {
		t.Fatalf("%d records, want %d:\n%s", len(recs), n, lb)
	}
	return recs
}

// startJSON starts the app with a JSON logger into the returned buffer as the app's logger, and
// AccessLog() as its Observer.
func startJSON(t *testing.T, clk *bitetest.Clock, register func(*bites.App), mods ...func(*bites.Options)) (*bitetest.Client, *logBuf) {
	t.Helper()
	lb := &logBuf{}
	o := bites.Options{Clock: clk, Logger: slog.New(slog.NewJSONHandler(lb, nil))}
	if len(mods) == 0 {
		o.Observers = []bites.Observer{observe.AccessLog()}
	}
	for _, m := range mods {
		m(&o)
	}
	app := bites.New(o)

	register(app)
	return bitetest.New(t, app), lb
}
