package bites_test

import (
	"bufio"
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"runtime"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/ws"
	"github.com/nevindra/bites/observe"
	"github.com/nevindra/bites/realtime"
)

// The test client of the WebSocket tests: it speaks the handshake and the frames by hand, so a
// test sees exactly the bytes the server writes.

type wsc struct {
	t      *testing.T
	c      net.Conn
	br     *bufio.Reader
	status int
	hdr    map[string]string
	body   string
}

const wsKey = "dGhlIHNhbXBsZSBub25jZQ=="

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

// memWS opens a WebSocket on an in-memory server and requires the 101.
func memWS(t *testing.T, srv *bitetest.Client, target string, extra ...string) *wsc {
	t.Helper()
	w := handshake(t, srv.Conn("203.0.113.9:4000"), target, extra...)
	if w.status != 101 {
		t.Fatalf("handshake answered %d %v %s", w.status, w.hdr, w.body)
	}
	return w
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

type frameRead struct {
	op  ws.Opcode
	p   []byte
	err error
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

// startWS serves an app over memory with a fake clock and a log the test can read.
func startWS(t *testing.T, register func(app *bites.App), opts ...func(*bites.Options)) (*bitetest.Client, *bitetest.Clock, *logBuf) {
	t.Helper()
	lb := &logBuf{}
	clk := bitetest.NewClock()
	o := bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(lb, nil))}
	for _, f := range opts {
		f(&o)
	}
	app := bites.New(o)

	register(app)
	return bitetest.New(t, app), clk, lb
}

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

var _ = fmt.Sprint

// passMoveAfter moves the clock past the engine's 100 ms wait on the goroutine that served the
// last frame, and waits for the connection to arm its deadline again on the fresh goroutine it
// moves to. A test that advances a long way in one step must do this first: a deadline armed
// while Advance is running is measured from a moment in the middle of it and can land after its
// end.
func passMoveAfter(t *testing.T, clk *bitetest.Clock) {
	t.Helper()
	before := clk.Pending()
	clk.Advance(150 * time.Millisecond)
	waitFor(t, "the connection to wait again on a fresh goroutine", func() bool { return clk.Pending() >= before })
}

// The idle-memory gate of a WebSocket (ADR 0039, ADR 0033): connections that have done the
// handshake, been given their Socket and Inbox, and sit with nothing to read. What is measured is
// the marginal heap plus stack of one such connection through the whole app.

type idleWSIn struct {
	ID int64 `path:"id"`
}
type idleWSOut struct {
	Text string `json:"text"`
}
type idleWSMsg struct{ Text string }

const idleWSRequest = "GET /ws/7 HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"

// wsIdleCeiling is the gate of ADR 0039 for a WebSocket kept on a goroutine (WithoutParking): set
// from the first measurement (docs/research/ws-gate) with the headroom the other gates carry.
const wsIdleCeiling uint64 = 4700

// wsParkedIdleCeiling is the gate of a parked WebSocket (ADR 0039, ADR 0005): 20% over the
// 1,466 B this test measured when parking was built (docs/research/parking).
const wsParkedIdleCeiling uint64 = 1800

var wsLastStacks uint64

func wsHeapAndStack() uint64 {
	runtime.GC()
	runtime.GC()
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}, {Name: "/memory/classes/heap/stacks:bytes"}}
	metrics.Read(s)
	wsLastStacks = s[1].Value.Uint64()
	return s[0].Value.Uint64() + s[1].Value.Uint64()
}

// TestWSIdleClientHelper is the client half, run as a child process so the client's own sockets
// are not counted against the server.
func TestWSIdleClientHelper(t *testing.T) {
	addr := os.Getenv("BITES_WSIDLE_ADDR")
	if addr == "" {
		t.Skip("helper for TestTheMarginalHeapAndStackOfAnIdleWebSocketStaysUnderItsCeiling")
	}
	var conns []net.Conn
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		n, _ := strconv.Atoi(strings.TrimPrefix(in.Text(), "open "))
		for range n {
			c, err := net.Dial("tcp", addr)
			if err != nil {
				fmt.Println("error", err)
				return
			}
			c.Write([]byte(idleWSRequest))
			br := bufio.NewReader(c)
			for {
				line, err := br.ReadString('\n')
				if err != nil {
					fmt.Println("error", err)
					return
				}
				if line == "\r\n" {
					break
				}
			}
			conns = append(conns, c)
		}
		fmt.Println("ready")
	}
}

func TestTheMarginalHeapAndStackOfAnIdleWebSocketStaysUnderItsCeiling(t *testing.T) {
	t.Run("parked", func(t *testing.T) { wsIdleMarginal(t, false, wsParkedIdleCeiling) })
	t.Run("without parking", func(t *testing.T) { wsIdleMarginal(t, true, wsIdleCeiling) })
}

func wsIdleMarginal(t *testing.T, noPark bool, ceiling uint64) {
	if runtime.GOOS != "linux" || testing.Short() || bites.RaceEnabled {
		t.Skip("Linux, not -short, not -race")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), NoParking: noPark})

	app.Public().WebSocket("/ws/{id}", func(_ context.Context, _ idleWSIn, s *bites.Socket[idleWSOut]) (bites.Inbox[idleWSMsg], error) {
		return bites.Inbox[idleWSMsg]{OnMessage: func(context.Context, idleWSMsg) error { return nil }}, nil
	})
	go app.Serve(context.Background(), ln)
	defer bites.CloseForTest(app)

	cmd := exec.Command(os.Args[0], "-test.run=^TestWSIdleClientHelper$")
	cmd.Env = append(os.Environ(), "BITES_WSIDLE_ADDR="+ln.Addr().String())
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { stdin.Close(); cmd.Wait() }()
	out := bufio.NewScanner(stdout)
	open := func(n int) {
		fmt.Fprintf(stdin, "open %d\n", n)
		for out.Scan() {
			if out.Text() == "ready" {
				return
			}
			if strings.HasPrefix(out.Text(), "error") {
				t.Fatal(out.Text())
			}
		}
		t.Fatal("client died")
	}
	const settle = 300 * time.Millisecond
	open(1200) // warm the pool, the poller and the maps
	time.Sleep(settle)
	before := wsHeapAndStack()
	// The numbers are of the whole process, so memory an earlier test gives back during a step is in
	// them, and a step can read zero or less. That passes, and what a connection costs does not: a
	// step out of range is measured again, and a rise is over the ceiling in every step.
	const steps = 4
	for step := 1; ; step++ {
		stacks := wsLastStacks
		open(1000)
		time.Sleep(settle)
		after := wsHeapAndStack()
		per := (int64(after) - int64(before)) / 1000
		t.Logf("step %d: %d bytes per idle WebSocket, %d of them stacks", step, per, (int64(wsLastStacks)-int64(stacks))/1000)
		if per > 0 && per <= int64(ceiling) {
			return
		}
		if step == steps {
			t.Fatalf("an idle WebSocket costs %d B heap+stack in the last of %d steps, want more than 0 and at most the %d B ceiling", per, steps, int64(ceiling))
		}
		before = after
	}
}

// permessage-deflate (RFC 7692) in the mode with no context takeover (ADR 0040).

const offerDeflate = "Sec-WebSocket-Extensions: permessage-deflate; client_max_window_bits"

// compressMessage is data as a client compresses a message: deflate with a sync flush, the four
// bytes of the flush taken off.
func compressMessage(t *testing.T, data string) []byte {
	t.Helper()
	var b bytes.Buffer
	fw, _ := flate.NewWriter(&b, flate.BestSpeed)
	fw.Write([]byte(data))
	fw.Flush()
	return bytes.TrimSuffix(b.Bytes(), []byte{0, 0, 0xff, 0xff})
}

// inflateMessage is what a client does to a compressed message it received.
func inflateMessage(t *testing.T, p []byte) string {
	t.Helper()
	r := flate.NewReader(io.MultiReader(bytes.NewReader(p), bytes.NewReader([]byte{0, 0, 0xff, 0xff})))
	out, err := io.ReadAll(r)
	if err != nil && err.Error() != "unexpected EOF" {
		t.Fatalf("the server's compressed message does not inflate: %v", err)
	}
	return string(out)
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

// echoRoute echoes each message and keeps no channel a test must drain, so a test may open many.
func echoRoute(_ context.Context, _ wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
	return bites.Inbox[wsMsg]{OnMessage: func(_ context.Context, m wsMsg) error { return s.Send(wsOut{Text: m.Text}) }}, nil
}

func deflateApp(t *testing.T, opts ...func(*bites.Options)) *bitetest.Client {
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", echoRoute) },
		append([]func(*bites.Options){func(o *bites.Options) { o.WebSocketCompression = &bites.WebSocketCompression{MinSize: 64} }}, opts...)...)
	return srv
}

func TestTheHandshakeAcceptsAnOfferOfPermessageDeflateWithNoContextTakeoverAndOnlyWhenTheAppOptedIn(t *testing.T) {
	srv := deflateApp(t)
	w := memWS(t, srv, "/rooms/1", offerDeflate)
	if got := w.hdr["sec-websocket-extensions"]; got != "permessage-deflate; server_no_context_takeover; client_no_context_takeover" {
		t.Fatalf("the answer to an offer: %q", got)
	}
	if w = memWS(t, srv, "/rooms/1"); w.hdr["sec-websocket-extensions"] != "" {
		t.Fatalf("an answer with no offer: %q", w.hdr["sec-websocket-extensions"])
	}
	for _, bad := range []string{
		"Sec-WebSocket-Extensions: permessage-deflate; server_max_window_bits=10",
		"Sec-WebSocket-Extensions: permessage-deflate; unknown_param",
		"Sec-WebSocket-Extensions: permessage-deflate; server_no_context_takeover; server_no_context_takeover",
		"Sec-WebSocket-Extensions: x-webkit-deflate-frame",
	} {
		if w = memWS(t, srv, "/rooms/1", bad); w.hdr["sec-websocket-extensions"] != "" {
			t.Errorf("%q was accepted: %q", bad, w.hdr["sec-websocket-extensions"])
		}
	}
	// A second offer the server can meet is taken when the first it cannot.
	w = memWS(t, srv, "/rooms/1", "Sec-WebSocket-Extensions: permessage-deflate; server_max_window_bits=10, permessage-deflate")
	if got := w.hdr["sec-websocket-extensions"]; got != "permessage-deflate; server_no_context_takeover; client_no_context_takeover" {
		t.Errorf("the second offer answered %q", got)
	}
	// RFC 7692 section 7.1.2.1: when the accepted offer carries server_max_window_bits=15, the
	// response must echo it.
	w = memWS(t, srv, "/rooms/1", "Sec-WebSocket-Extensions: permessage-deflate; server_max_window_bits=15")
	if got := w.hdr["sec-websocket-extensions"]; got != "permessage-deflate; server_no_context_takeover; client_no_context_takeover; server_max_window_bits=15" {
		t.Errorf("server_max_window_bits=15 answered %q", got)
	}
	w = memWS(t, srv, "/rooms/1", "Sec-WebSocket-Extensions: permessage-deflate; server_max_window_bits=10, permessage-deflate; server_max_window_bits=15")
	if got := w.hdr["sec-websocket-extensions"]; got != "permessage-deflate; server_no_context_takeover; client_no_context_takeover; server_max_window_bits=15" {
		t.Errorf("fallback server_max_window_bits=15 answered %q", got)
	}
	off, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", echoRoute) })
	if w = memWS(t, off, "/rooms/1", offerDeflate); w.hdr["sec-websocket-extensions"] != "" {
		t.Fatalf("an app that did not opt in answered %q", w.hdr["sec-websocket-extensions"])
	}
}

func TestAMessageOverMinSizeIsSentCompressedWithRSV1AndASmallOneAsItIs(t *testing.T) {
	srv := deflateApp(t)
	w := memWS(t, srv, "/rooms/1", offerDeflate)
	big := strings.Repeat("hello ", 100)
	w.text(`{"text":"` + big + `"}`)
	b0, op, p := w.nextRaw()
	if op != ws.OpText || b0&0x40 == 0 || b0&0x80 == 0 {
		t.Fatalf("the first byte is %08b, opcode %d: want FIN and RSV1 on a text frame", b0, op)
	}
	if want := `{"text":"` + big + `"}`; inflateMessage(t, p) != want || len(p) >= len(want)/2 {
		t.Fatalf("the message inflated to %q from %d bytes", inflateMessage(t, p), len(p))
	}
	w.text(`{"text":"hi"}`)
	b0, _, p = w.nextRaw()
	if b0&0x40 != 0 || string(p) != `{"text":"hi"}` {
		t.Fatalf("a small message: first byte %08b, %q", b0, p)
	}
	plain := memWS(t, srv, "/rooms/1")
	plain.text(`{"text":"` + big + `"}`)
	if b0, _, p = plain.nextRaw(); b0&0x40 != 0 || len(p) < len(big) {
		t.Fatalf("a client that did not negotiate got a compressed frame: %08b", b0)
	}
}

func TestACompressedMessageFromTheClientIsInflatedBeforeTheHandlerReadsIt(t *testing.T) {
	srv := deflateApp(t)
	w := memWS(t, srv, "/rooms/1", offerDeflate)
	msg := `{"text":"` + strings.Repeat("ab", 500) + `"}`
	w.writeCompressed(ws.OpText, compressMessage(t, msg))
	_, _, p := w.nextRaw()
	if got := inflateMessage(t, p); got != msg && string(p) != msg {
		t.Fatalf("the echo of a compressed message is %q", got)
	}
	// Two messages in a row each stand alone: no context is kept between them.
	w.writeCompressed(ws.OpText, compressMessage(t, msg))
	if _, _, p = w.nextRaw(); inflateMessage(t, p) != msg && string(p) != msg {
		t.Fatal("the second compressed message was not read on its own")
	}
	// A compressed message sent in fragments is assembled and inflated whole.
	c := compressMessage(t, msg)
	half := len(c) / 2
	f := ws.AppendClientFrame(nil, false, ws.OpText, c[:half], [4]byte{1, 2, 3, 4})
	f[0] |= 0x40
	w.c.Write(f)
	w.write(true, ws.OpContinuation, c[half:])
	if _, _, p = w.nextRaw(); inflateMessage(t, p) != msg && string(p) != msg {
		t.Fatal("a fragmented compressed message was not read")
	}
}

func TestAMessageThatInflatesPastMaxMessageIsClosedWith1009AndInvalidDataWith1007(t *testing.T) {
	srv := deflateApp(t, func(o *bites.Options) { o.Limits = bites.Limits{MaxMessage: 4096} })
	w := memWS(t, srv, "/rooms/1", offerDeflate)
	bomb := compressMessage(t, `{"text":"`+strings.Repeat("a", 200000)+`"}`)
	if len(bomb) >= 4096 {
		t.Fatalf("the test message is %d bytes compressed", len(bomb))
	}
	w.writeCompressed(ws.OpText, bomb)
	w.expectClose(1009)

	w = memWS(t, srv, "/rooms/1", offerDeflate)
	w.writeCompressed(ws.OpText, []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	w.expectClose(1007)

	w = memWS(t, srv, "/rooms/1", offerDeflate)
	w.writeCompressed(ws.OpText, compressMessage(t, "\xff\xfe not utf-8"))
	w.expectClose(1007)
}

func TestRSV1IsRefusedWithoutTheExtensionOnAContinuationAndOnAControlFrame(t *testing.T) {
	srv := deflateApp(t)
	w := memWS(t, srv, "/rooms/1") // no offer: RSV1 is not allowed
	w.writeCompressed(ws.OpText, []byte("x"))
	w.expectClose(1002)

	w = memWS(t, srv, "/rooms/1", offerDeflate)
	f := ws.AppendClientFrame(nil, false, ws.OpText, []byte("{"), [4]byte{1, 2, 3, 4})
	w.c.Write(f)
	f = ws.AppendClientFrame(nil, true, ws.OpContinuation, []byte("}"), [4]byte{1, 2, 3, 4})
	f[0] |= 0x40 // RSV1 on a continuation
	w.c.Write(f)
	w.expectClose(1002)

	w = memWS(t, srv, "/rooms/1", offerDeflate)
	f = ws.AppendClientFrame(nil, true, ws.OpPing, nil, [4]byte{1, 2, 3, 4})
	f[0] |= 0x40 // RSV1 on a control frame
	w.c.Write(f)
	w.expectClose(1002)

	w = memWS(t, srv, "/rooms/1", offerDeflate)
	f = ws.AppendClientFrame(nil, true, ws.OpText, []byte("x"), [4]byte{1, 2, 3, 4})
	f[0] |= 0x20 // RSV2 is never allowed
	w.c.Write(f)
	w.expectClose(1002)
}

func TestATopicMessageIsCompressedOnceForTheSocketsThatNegotiatedAndSentPlainToTheOthers(t *testing.T) {
	topic := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{})
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/t", func(_ context.Context, _ struct{}, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			topic.Subscribe("1", s)
			return bites.Inbox[wsMsg]{}, nil
		})
	}, func(o *bites.Options) { o.WebSocketCompression = &bites.WebSocketCompression{MinSize: 64} })
	a, b := memWS(t, srv, "/t", offerDeflate), memWS(t, srv, "/t")
	waitFor(t, "both sockets to subscribe", func() bool { return topic.Len("1") == 2 })
	text := strings.Repeat("broadcast ", 50)
	topic.Publish("1", wsOut{Text: text})
	b0, _, p := a.nextRaw()
	if b0&0x40 == 0 || !strings.Contains(inflateMessage(t, p), text) {
		t.Fatalf("the socket that negotiated got %08b %q", b0, p)
	}
	if b0, _, p = b.nextRaw(); b0&0x40 != 0 || !strings.Contains(string(p), text) {
		t.Fatalf("the socket that did not got %08b", b0)
	}
}

func TestOptionsWebSocketCompressionRefusesANegativeMinSize(t *testing.T) {
	for name, f := range map[string]func(){
		"a negative MinSize": func() { bites.New(bites.Options{WebSocketCompression: &bites.WebSocketCompression{MinSize: -1}}) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s was not refused", name)
				}
			}()
			f()
		}()
	}
}

func TestTruncatedDeflatePayloadClosesWith1007AndBadClientWindowBitsIsDeclined(t *testing.T) {
	srv, _, _ := startWS(t, func(app *bites.App) {
		app.Public().WebSocket("/r", func(_ context.Context, _ struct{}, _ *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
			return bites.Inbox[wsMsg]{}, nil
		})
	}, func(o *bites.Options) { o.WebSocketCompression = &bites.WebSocketCompression{MinSize: 64} })
	// A truncated stored block (BFINAL=0, BTYPE=00, LEN=100, NLEN=~100, only 3 bytes of payload)
	// must close with 1007 rather than being delivered as valid JSON.
	w := memWS(t, srv, "/r", offerDeflate)
	trunc := []byte{0x00, 100, 0, ^byte(100), 0xff, 'a', 'b', 'c'}
	f := ws.AppendClientFrame(nil, true, ws.OpText, trunc, [4]byte{1, 2, 3, 4})
	f[0] |= 0x40
	w.c.Write(f)
	w.expectClose(1007)

	// client_max_window_bits=999 is outside 8..15 and must be declined.
	w2 := memWS(t, srv, "/r", "Sec-WebSocket-Extensions: permessage-deflate; client_max_window_bits=999")
	if w2.hdr["sec-websocket-extensions"] != "" {
		t.Fatalf("bad client_max_window_bits accepted: %q", w2.hdr["sec-websocket-extensions"])
	}
}

// sockRec is an Observer and a SocketObserver that records what it is told (ADR 0063).
type sockRec struct {
	mu     sync.Mutex
	events []string
	closes []bites.CloseInfo
	panics bool
}

func (r *sockRec) Start(ctx context.Context, _ bites.Request) context.Context { return ctx }
func (r *sockRec) End(context.Context, bites.Request, bites.Outcome)          {}

func (r *sockRec) note(s string) {
	r.mu.Lock()
	r.events = append(r.events, s)
	r.mu.Unlock()
}

func (r *sockRec) SocketOpened(route string) {
	r.note("opened " + route)
	if r.panics {
		panic("observer bug")
	}
}

func (r *sockRec) SocketClosed(route string, info bites.CloseInfo) {
	r.mu.Lock()
	r.closes = append(r.closes, info)
	r.mu.Unlock()
	r.note("closed " + route + " " + info.Cause.String())
}

func (r *sockRec) SocketPongMissed(route string) { r.note("pong missed " + route) }

func (r *sockRec) got() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.events, "|")
}

func (r *sockRec) waitFor(t *testing.T, want string) {
	t.Helper()
	waitFor(t, "the events "+want+", have "+r.got(), func() bool { return r.got() == want })
}

func TestAnObserverIsToldWhenASocketOpensAndWhyItClosedAfterOnCloseHasRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		do    func(t *testing.T, w *wsc, e *room)
		cause bites.CloseCause
		last  string
	}{
		{"the client closes", func(t *testing.T, w *wsc, e *room) { w.closeWith(1000, "bye") }, bites.CauseClient, "closed /rooms/{id} client"},
		{"the connection is cut", func(t *testing.T, w *wsc, e *room) { w.c.Close() }, bites.CauseLost, "closed /rooms/{id} lost"},
		{"the application closes with Socket.Close", func(t *testing.T, w *wsc, e *room) {
			if err := e.sock(t).Close(4001, "kicked"); err != nil {
				t.Fatal(err)
			}
			w.expectClose(4001)
			w.closeWith(4001, "")
		}, bites.CauseServer, "closed /rooms/{id} server"},
		{"the client sends a binary frame to a text route", func(t *testing.T, w *wsc, e *room) {
			w.write(true, 2, []byte{1})
			w.expectClose(1003)
			w.closeWith(1003, "")
		}, bites.CauseClientFault, "closed /rooms/{id} client_fault"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &sockRec{}
			e := newRoom()
			srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) }, func(o *bites.Options) { o.Observers = append(o.Observers, rec) })
			w := memWS(t, srv, "/rooms/1")
			rec.waitFor(t, "opened /rooms/{id}")
			tc.do(t, w, e)
			info := e.waitClosed(t)
			if info.Cause != tc.cause {
				t.Errorf("OnClose saw the cause %v, want %v", info.Cause, tc.cause)
			}
			rec.waitFor(t, "opened /rooms/{id}|"+tc.last)
		})
	}
}

func TestAnObserverIsToldWhyASocketOnAHandlerErrorOrASlowReaderOrAShutdownClosed(t *testing.T) {
	t.Run("OnMessage returns an error", func(t *testing.T) {
		rec := &sockRec{}
		srv, _, _ := startWS(t, func(app *bites.App) {
			app.Public().WebSocket("/rooms/{id}", func(_ context.Context, _ wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
				return bites.Inbox[wsMsg]{OnMessage: func(context.Context, wsMsg) error { return errors.New("boom") }}, nil
			})
		}, func(o *bites.Options) { o.Observers = append(o.Observers, rec) })
		w := memWS(t, srv, "/rooms/1")
		w.text(`{"text":"x"}`)
		w.expectClose(1011)
		w.closeWith(1011, "")
		rec.waitFor(t, "opened /rooms/{id}|closed /rooms/{id} handler_error")
	})
	t.Run("a reader a megabyte behind", func(t *testing.T) {
		rec := &sockRec{}
		e := newRoom()
		srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) }, func(o *bites.Options) { o.Observers = append(o.Observers, rec) })
		w := memWS(t, srv, "/rooms/1")
		s := e.sock(t)
		big := wsOut{Text: strings.Repeat("x", 100<<10)}
		var err error
		for i := 0; err == nil && i < 100; i++ {
			err = s.Send(big)
		}
		if !errors.Is(err, bites.ErrSendQueueFull) {
			t.Fatal(err)
		}
		for {
			if op, _ := w.next(); op == 8 {
				break
			}
		}
		w.closeWith(1008, "")
		rec.waitFor(t, "opened /rooms/{id}|closed /rooms/{id} queue_full")
	})
	t.Run("Shutdown", func(t *testing.T) {
		rec := &sockRec{}
		e := newRoom()
		addr, app := serveTCP(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) }, func(o *bites.Options) { o.Observers = append(o.Observers, rec) })
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		w := handshake(t, c, "/rooms/1")
		e.sock(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- bites.ShutdownForTest(app, ctx) }()
		w.expectClose(1001)
		w.closeWith(1001, "")
		w.expectEOF()
		<-done
		rec.waitFor(t, "opened /rooms/{id}|closed /rooms/{id} shutdown")
	})
}

func TestAnObserverIsToldOfEachMissedPongAndThenOfThePongTimeout(t *testing.T) {
	rec := &sockRec{}
	e := newRoom()
	srv, clk, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) }, func(o *bites.Options) { o.Observers = append(o.Observers, rec) })
	w := srv.Dial("/rooms/1")
	w.NoAutoPong()
	for range 2 {
		clk.Advance(30 * time.Second)
		w.ReadPing()
	}
	clk.Advance(30 * time.Second)
	w.ExpectClose(1008)
	w.Close(1008, "")
	rec.waitFor(t, "opened /rooms/{id}|pong missed /rooms/{id}|pong missed /rooms/{id}|closed /rooms/{id} pong_timeout")
}

func TestAPanicInASocketObserverIsLoggedAndTheSocketAndTheOthersAreUnaffected(t *testing.T) {
	bad, good := &sockRec{panics: true}, &sockRec{}
	e := newRoom()
	srv, _, lb := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) }, func(o *bites.Options) { o.Observers = append(o.Observers, bad, good) })
	w := memWS(t, srv, "/rooms/1")
	w.text(`{"text":"hi"}`)
	w.expectText(`{"text":"hi"}`)
	w.closeWith(1000, "")
	good.waitFor(t, "opened /rooms/{id}|closed /rooms/{id} client")
	if !strings.Contains(lb.String(), "panic in a SocketObserver") || !strings.Contains(lb.String(), "SocketOpened") {
		t.Errorf("the panic was not logged: %s", lb.String())
	}
}

func TestAnAppWhoseObserversWatchNoSocketsStillServesSocketsAndHasNothingToCall(t *testing.T) {
	e := newRoom()
	srv, _, _ := startWS(t, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) },
		func(o *bites.Options) { o.Observers = append(o.Observers, onlyObserver{}) })
	w := memWS(t, srv, "/rooms/1")
	w.closeWith(1000, "")
	if info := e.waitClosed(t); info.Cause != bites.CauseClient {
		t.Fatalf("%+v", info)
	}
}

type onlyObserver struct{}

func (onlyObserver) Start(ctx context.Context, _ bites.Request) context.Context { return ctx }
func (onlyObserver) End(context.Context, bites.Request, bites.Outcome)          {}

func TestMetricsCountOpenSocketsAndClosesByReasonAndMissedPongsPerRoute(t *testing.T) {
	m := observe.NewMetrics()
	clk := bitetest.NewClock()
	e := newRoom()
	app := bites.New(bites.Options{Clock: clk, Observers: []bites.Observer{m}, Logger: slog.New(slog.NewTextHandler(&logBuf{}, nil))})

	observe.ServeMetrics(app.Public(), "/metrics", m)
	app.Public().WebSocket("/rooms/{id}", e.join)
	srv := bitetest.New(t, app)

	a := memWS(t, srv, "/rooms/1")
	b := srv.Dial("/rooms/2")
	b.NoAutoPong()
	text := scrape(t, srv, `bites_websocket_connections_open{route="/rooms/{id}"} 2`)
	for _, want := range []string{
		"# TYPE bites_websocket_connections_open gauge\n",
		`bites_websocket_connections_opened_total{route="/rooms/{id}"} 2` + "\n",
		`bites_websocket_connections_closed_total{route="/rooms/{id}",reason="client"} 0` + "\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}

	a.closeWith(1000, "")
	e.waitClosed(t)
	clk.Advance(30 * time.Second)
	b.ReadPing()
	clk.Advance(30 * time.Second)
	b.ReadPing()
	clk.Advance(30 * time.Second)
	b.ExpectClose(1008)
	b.Close(1008, "")
	text = scrape(t, srv, `bites_websocket_connections_open{route="/rooms/{id}"} 0`)
	for _, want := range []string{
		`bites_websocket_connections_closed_total{route="/rooms/{id}",reason="client"} 1` + "\n",
		`bites_websocket_connections_closed_total{route="/rooms/{id}",reason="pong_timeout"} 1` + "\n",
		`bites_websocket_connections_closed_total{route="/rooms/{id}",reason="queue_full"} 0` + "\n",
		`bites_websocket_pongs_missed_total{route="/rooms/{id}"} 2` + "\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
}

func TestMetricsOfAnAppWithNoWebSocketRouteHaveNoSocketSamples(t *testing.T) {
	m := observe.NewMetrics()
	srv, _ := metricsApp(t, m, func(app *bites.App, _ *bitetest.Clock) { app.Public().Get("/users/{id}", getUser) })
	text := scrape(t, srv, "bites_websocket_connections_open")
	if strings.Contains(text, "bites_websocket_connections_open{") {
		t.Errorf("a sample without a socket:\n%s", text)
	}
}

func TestMetricsPastMaxSeriesCountTheSocketsOfANewRouteAsDropped(t *testing.T) {
	m := observe.NewMetrics(observe.MetricsOptions{MaxSeries: 1})
	m.SocketOpened("/a")
	m.SocketOpened("/b")
	var sb strings.Builder
	m.WriteTo(&sb)
	if !strings.Contains(sb.String(), "bites_metrics_dropped_total 1\n") || strings.Contains(sb.String(), `route="/b"`) {
		t.Errorf("%s", sb.String())
	}
}

// scrape reads the metrics once the requests before it have ended.
func scrape(t *testing.T, srv *bitetest.Client, want string) string {
	t.Helper()
	var text string
	waitFor(t, "the metrics to show "+want, func() bool {
		r := srv.Do(req("GET", "/metrics"))
		if r.Status != 200 || r.Get("Content-Type") != observe.MetricsContentType {
			t.Fatalf("%d %v", r.Status, r.Header)
		}
		text = r.Text()
		return strings.Contains(text, want)
	})
	return text
}

// metricsApp serves an app observed by m, with the metrics at /metrics.
func metricsApp(t *testing.T, m *observe.Metrics, register func(*bites.App, *bitetest.Clock)) (*bitetest.Client, *bitetest.Clock) {
	t.Helper()
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Observers: []bites.Observer{m}})

	observe.ServeMetrics(app.Public(), "/metrics", m)
	register(app, clk)
	return bitetest.New(t, app), clk
}
