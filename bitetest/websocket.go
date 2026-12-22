package bitetest

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/testcodec"
	"github.com/nevindra/bites/internal/ws"
)

// FrameKind is what a WebSocket Frame is.
type FrameKind uint8

// The kinds of frame a WebSocket client reads.
const (
	Text FrameKind = iota + 1
	Binary
	Ping
	Pong
	Close
)

// String is "text", "binary", "ping", "pong", "close" or "kind(n)".
func (k FrameKind) String() string {
	switch k {
	case Text:
		return "text"
	case Binary:
		return "binary"
	case Ping:
		return "ping"
	case Pong:
		return "pong"
	case Close:
		return "close"
	}
	return "kind(" + strconv.Itoa(int(k)) + ")"
}

// Frame is one thing the server sent: a whole text or binary message (fragments are joined), a
// ping or pong with its payload, or a Close with its status and reason. WS.TryRead returns it;
// the tests that read a message use Read, ReadText or ExpectClose instead.
type Frame struct {
	// Kind is the kind of frame: Text, Binary, Ping, Pong or Close.
	Kind FrameKind
	// Data is the payload of a text, binary, ping or pong frame. For a Close it is the raw payload.
	Data []byte
	// Code and Reason are the status and reason of a Close; Code is 1005 when the server sent none.
	Code uint16
	// Reason is the reason the server sent with a Close.
	Reason string

	tb  testing.TB // the test that read the frame, which JSON fails; nil for a Frame built by hand
	app *bites.App // the app that sent the frame, whose codec JSON reads with; nil for a Frame built by hand
}

// Text is Data as a string.
func (m Frame) Text() string { return string(m.Data) }

// JSON decodes the payload of m as a T and returns it, failing the test with the payload when it is
// not JSON of that shape. It reads as the app's clients do, with its codec and naming policy (an
// Opt, a Null and a tagged union included), with the leniency and the fallback of Response.JSON. A
// Frame built by hand has no test to fail and panics, as Response.JSON does.
//
//	f, err := ws.TryRead(time.Second)
//	msg := f.JSON[ServerFrame]()
func (m Frame) JSON[T any]() T {
	if m.tb == nil {
		panic("bitetest: a Frame a test built by hand has no test to fail: take it from WS.TryRead")
	}
	m.tb.Helper()
	var v T
	if err := decodeJSON(m.app, m.Data, &v); err != nil {
		m.tb.Fatalf("bitetest: decoding %q as %T: %v", m.Data, v, err)
	}
	return v
}

// WS is a WebSocket client over an in-memory connection, after a successful handshake. It reads
// on its own goroutine from the moment it is dialled, so a server that writes never waits on the
// test; a slow reader (ADR 0037) is tested with Client.Conn and frames written by hand instead.
// Its methods may be called from the test's goroutine only, except Send*, Ping, Pong and
// Close, which are safe to call concurrently.
type WS struct {
	tb       testing.TB
	app      *bites.App
	c        net.Conn
	in       *queue[frame]
	timeout  time.Duration
	autoPong atomic.Bool

	wmu sync.Mutex
	// ended is the error that ended the connection, set once the reader has stopped.
	ended error
	// Response is the 101 the server answered.
	Response *Response
}

type frame struct {
	m   Frame
	err error
}

// Dial opens a WebSocket to target, a path and query, with the Client's cookies and header fields
// (WithHeader gives an Origin or a credential), and requires the 101; it fails the test with the
// answer otherwise. Use TryDial to test a refused handshake.
//
//	ws := c.Dial("/rooms/lobby/ws")
func (c *Client) Dial(target string) *WS {
	c.tb.Helper()
	w, resp := c.TryDial(target)
	if w == nil {
		c.tb.Fatalf("bitetest: the handshake for %s answered %d %v %s", target, resp.Status, resp.Header, resp.Body)
	}
	return w
}

// TryDial sends the handshake and returns the WebSocket when the server answered 101, or a nil
// WebSocket and the answer (a 400, 401, 403, 404, 405 or 426) when it did not.
func (c *Client) TryDial(target string) (*WS, *Response) {
	c.tb.Helper()
	r := Request{Method: "GET", Target: target}
	r.Header = c.headers(r)
	conn := c.Conn(remoteOf(r))
	var keyRaw [16]byte
	rand.Read(keyRaw[:])
	key := base64.StdEncoding.EncodeToString(keyRaw[:])
	var b bytes.Buffer
	fmt.Fprintf(&b, "GET %s HTTP/1.1\r\n", target)
	has := map[string]bool{}
	for k, vs := range r.Header {
		has[strings.ToLower(k)] = true
		for _, v := range vs {
			fmt.Fprintf(&b, "%s: %s\r\n", k, v)
		}
	}
	if !has["host"] {
		b.WriteString("Host: test\r\n")
	}
	fmt.Fprintf(&b, "Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", key)
	if _, err := conn.Write(b.Bytes()); err != nil {
		c.tb.Fatalf("bitetest: writing the handshake: %v", err)
	}
	timeout := wait(c.tb)
	type result struct {
		resp *Response
		br   *bufio.Reader
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		br := bufio.NewReader(conn)
		resp, err := readResponse(br, false)
		ch <- result{resp, br, err}
	}()
	var res result
	select {
	case res = <-ch:
	case <-time.After(timeout):
		conn.Close()
		c.tb.Fatalf("bitetest: no handshake answer in %v", timeout)
	}
	if res.err != nil {
		conn.Close()
		c.tb.Fatalf("bitetest: reading the handshake answer: %v", c.explain(res.err))
	}
	app := c.srv.getApp()
	res.resp.app, res.resp.tb, res.resp.req = app, c.tb, "GET "+target
	c.keep(r, res.resp)
	if res.resp.Status != 101 {
		conn.Close()
		return nil, res.resp
	}
	want := string(ws.AppendAccept(nil, []byte(key)))
	if got := res.resp.Get("Sec-WebSocket-Accept"); got != want {
		conn.Close()
		c.tb.Fatalf("bitetest: Sec-WebSocket-Accept is %q, want %q", got, want)
	}
	w := &WS{tb: c.tb, app: app, c: conn, in: newQueue[frame](), timeout: timeout, Response: res.resp}
	w.autoPong.Store(true)
	c.tb.Cleanup(func() { conn.Close() })
	go w.read(res.br)
	return w, res.resp
}

// NoAutoPong stops the client answering the server's pings. By default it answers each with a
// pong of the same payload, as a browser does; a test of the missed-heartbeat close turns it off
// right after Dial, before it moves the Clock.
func (w *WS) NoAutoPong() { w.autoPong.Store(false) }

// ReadTimeout sets how long a read waits in real time for the server, for this socket, instead of
// the five seconds (or the wait WaitEnv sets) a read waits by default. The server's own timeouts
// run on the App's clock and are moved with Clock.Advance, not by this.
func (w *WS) ReadTimeout(d time.Duration) { w.timeout = d }

var errTimeout = errors.New("bitetest: no message in time")

// read parses the server's frames, joins fragments and sends whole messages to the test. A ping
// is answered here before it is delivered.
func (w *WS) read(br *bufio.Reader) {
	var msg []byte
	var kind FrameKind
	for {
		fin, op, p, err := readFrame(br)
		if err != nil {
			w.in.put(frame{err: err})
			return
		}
		switch op {
		case ws.OpText, ws.OpBinary:
			kind = Text
			if op == ws.OpBinary {
				kind = Binary
			}
			msg = append(msg[:0], p...)
		case ws.OpContinuation:
			msg = append(msg, p...)
		case ws.OpPing:
			if w.autoPong.Load() {
				w.write(true, ws.OpPong, p)
			}
			w.in.put(frame{m: Frame{Kind: Ping, Data: p}})
			continue
		case ws.OpPong:
			w.in.put(frame{m: Frame{Kind: Pong, Data: p}})
			continue
		case ws.OpClose:
			m := Frame{Kind: Close, Data: p, Code: 1005}
			if len(p) >= 2 {
				m.Code = binary.BigEndian.Uint16(p)
				m.Reason = string(p[2:])
			}
			w.in.put(frame{m: m})
			continue
		}
		if fin {
			if kind == Text && !utf8.Valid(msg) {
				w.in.put(frame{err: errors.New("bitetest: the server sent a text message that is not UTF-8")})
				return
			}
			w.in.put(frame{m: Frame{Kind: kind, Data: append([]byte(nil), msg...)}})
		}
	}
}

func readFrame(br *bufio.Reader) (fin bool, op ws.Opcode, p []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(br, h[:]); err != nil {
		return
	}
	n := uint64(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(br, b[:]); err != nil {
			return
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(br, b[:]); err != nil {
			return
		}
		n = binary.BigEndian.Uint64(b[:])
	}
	if n > 1<<30 {
		return false, 0, nil, errors.New("bitetest: a frame over 1 GiB")
	}
	p = make([]byte, n)
	if _, err = io.ReadFull(br, p); err != nil {
		return
	}
	return h[0]&0x80 != 0, ws.Opcode(h[0] & 0x0f), p, nil
}

func (w *WS) write(fin bool, op ws.Opcode, p []byte) error {
	w.wmu.Lock()
	defer w.wmu.Unlock()
	_, err := w.c.Write(ws.AppendClientFrame(nil, fin, op, p, [4]byte{9, 8, 7, 6}))
	return err
}

func (w *WS) send(op ws.Opcode, p []byte) {
	w.tb.Helper()
	if err := w.write(true, op, p); err != nil {
		w.tb.Fatalf("bitetest: writing a frame: %v", err)
	}
}

// SendText sends s as one text message.
func (w *WS) SendText(s string) { w.tb.Helper(); w.send(ws.OpText, []byte(s)) }

// SendBinary sends p as one binary message.
func (w *WS) SendBinary(p []byte) { w.tb.Helper(); w.send(ws.OpBinary, p) }

// Send sends v as one text message, written as the app writes JSON: with its naming policy
// and its codec, so the route's own message type, with no json tags, arrives under the wire
// names the route reads ({"text":...} under SnakeCase, not {"Text":...}). A value the app's codec
// cannot write fails the test with the reason; send hand-written JSON with SendText instead.
func (w *WS) Send(v any) {
	w.tb.Helper()
	b, err := testcodec.Encode(w.app, v)
	if err != nil {
		w.tb.Fatalf("bitetest: writing %T as the app writes JSON: %v", v, err)
	}
	w.send(ws.OpText, b)
}

// SendFragments sends one text message split over several frames, a fragment each.
func (w *WS) SendFragments(parts ...string) {
	w.tb.Helper()
	for i, p := range parts {
		op := ws.OpContinuation
		if i == 0 {
			op = ws.OpText
		}
		if err := w.write(i == len(parts)-1, op, []byte(p)); err != nil {
			w.tb.Fatalf("bitetest: writing a frame: %v", err)
		}
	}
}

// Ping sends a ping with payload (at most 125 bytes).
func (w *WS) Ping(payload string) { w.tb.Helper(); w.send(ws.OpPing, []byte(payload)) }

// Pong sends an unsolicited pong, which the server counts as a sign of life (ADR 0039).
func (w *WS) Pong(payload string) { w.tb.Helper(); w.send(ws.OpPong, []byte(payload)) }

// Close sends a Close frame with a status and a reason. It does not wait for the server's answer:
// read it with ReadClose.
func (w *WS) Close(code uint16, reason string) {
	w.tb.Helper()
	p := binary.BigEndian.AppendUint16(nil, code)
	w.send(ws.OpClose, append(p, reason...))
}

// Leave drops the connection with no Close frame, as a client whose network died does.
func (w *WS) Leave() { w.c.Close() }

// TryRead returns the next message the server sent, or the error that ended the connection
// (io.EOF when the server closed it) or a timeout error when nothing came in the real time given
// (the socket's ReadTimeout when d is zero). After the connection ended every call returns the
// same error.
func (w *WS) TryRead(d time.Duration) (Frame, error) {
	if w.ended != nil {
		return Frame{}, w.ended
	}
	if d == 0 {
		d = w.timeout
	}
	f, ok := w.in.take(d)
	if !ok {
		return Frame{}, errTimeout
	}
	if f.err != nil {
		w.ended = f.err
		return Frame{}, f.err
	}
	f.m.tb, f.m.app = w.tb, w.app
	return f.m, nil
}

// ExpectNothing fails the test if the server has sent this socket a data frame or a Close that the
// test has not read: every frame the server queued for it before ExpectNothing was called is
// waited for, and nothing else. It is how a test says that something did not arrive (a Topic's
// message for the members of a private room, read by a socket of one who is not) without waiting
// a real interval. It sends a ping with a payload of its own and reads up to the pong that answers
// it, which the engine queues behind every frame already queued, so no real interval is spent; a
// frame that arrives before it fails the test and is named, and the frames it consumed are not
// left to read. A frame that a handler or a goroutine of the application has not queued yet when
// the ping is read is not waited for: publish first, then call ExpectNothing. It fails the test
// when the connection ended, or the pong did not come within the socket's read timeout.
func (w *WS) ExpectNothing() {
	w.tb.Helper()
	got := w.pending("ExpectNothing")
	if len(got) == 0 {
		return
	}
	m := got[0]
	if m.Kind == Close {
		w.tb.Fatalf("bitetest: ExpectNothing: the server sent a Close (%d %q), want nothing", m.Code, m.Reason)
	}
	w.tb.Fatalf("bitetest: ExpectNothing: the server sent a %s frame, want nothing: %q", m.Kind, m.Data)
}

// pending returns the text and binary frames the server queued for this socket before the call,
// removing them from what the test has still to read. Pings, and pongs that answer other pings,
// are skipped. If the server's Close is among them it is the last Frame returned, with Kind Close,
// and pending does not wait for a pong, since a closed connection answers nothing.
func (w *WS) pending(caller string) []Frame {
	w.tb.Helper()
	var tag [8]byte
	rand.Read(tag[:])
	mark := "bitetest-quiet-" + base64.RawURLEncoding.EncodeToString(tag[:])
	w.send(ws.OpPing, []byte(mark))
	var got []Frame
	for {
		m, err := w.TryRead(0)
		if err != nil {
			w.tb.Fatalf("bitetest: %s: the connection ended before the server answered its ping: %v", caller, err)
		}
		switch {
		case m.Kind == Pong && string(m.Data) == mark:
			return got
		case m.Kind == Ping || m.Kind == Pong:
		case m.Kind == Close:
			return append(got, m)
		default:
			got = append(got, m)
		}
	}
}

// next returns the next frame, pings and pongs included, and fails the test if the connection
// ended or nothing came in time.
func (w *WS) next() Frame {
	w.tb.Helper()
	m, err := w.TryRead(0)
	if err != nil {
		w.tb.Fatalf("bitetest: reading a frame: %v", err)
	}
	return m
}

// data returns the next text or binary frame, skipping pings and pongs (a heartbeat that fell
// due while the test moved the clock), and fails the test on anything else.
func (w *WS) data() Frame {
	w.tb.Helper()
	for {
		m := w.next()
		switch m.Kind {
		case Text, Binary:
			return m
		case Ping, Pong:
		default:
			w.tb.Fatalf("bitetest: got a %s (%d %q), want a data frame", m.Kind, m.Code, m.Reason)
		}
	}
}

// ReadText returns the next text message as a string, skipping pings and pongs, and fails the
// test on a binary frame, a Close or the end of the connection.
func (w *WS) ReadText() string {
	w.tb.Helper()
	m := w.data()
	if m.Kind != Text {
		w.tb.Fatalf("bitetest: got a %s frame, want text", m.Kind)
	}
	return m.Text()
}

// Read decodes the next text message of ws as a T and returns it, skipping pings and pongs. It
// reads as the app's clients do, with its codec and naming policy (an Opt, a Null and a tagged
// union included), and with the leniency and the fallback of JSON. It fails the test when
// the next frame is a Close, the connection ended, nothing came in time, or the message is not a T.
//
//	line := ws.Read[Line]()
func (ws *WS) Read[T any]() T {
	ws.tb.Helper()
	m := ws.data()
	var v T
	if err := decodeJSON(ws.app, m.Data, &v); err != nil {
		ws.tb.Fatalf("bitetest: decoding %q as %T: %v", m.Data, v, err)
	}
	return v
}

// ReadPing returns the payload of the next ping, skipping pongs, and fails the test on any
// other message. The client has already answered it unless NoAutoPong is set.
func (w *WS) ReadPing() string {
	w.tb.Helper()
	for {
		m := w.next()
		switch m.Kind {
		case Ping:
			return m.Text()
		case Pong:
		default:
			w.tb.Fatalf("bitetest: got a %s, want a ping", m.Kind)
		}
	}
}

// ReadClose returns the status and reason of the server's Close, skipping pings and pongs, and
// fails the test if a data message or the end of the connection comes first.
func (w *WS) ReadClose() (code uint16, reason string) {
	w.tb.Helper()
	for {
		m := w.next()
		switch m.Kind {
		case Close:
			return m.Code, m.Reason
		case Ping, Pong:
		default:
			w.tb.Fatalf("bitetest: got a %s message (%q), want a Close", m.Kind, m.Data)
		}
	}
}

// ExpectClose requires the server's Close to carry code and returns its reason.
func (w *WS) ExpectClose(code uint16) string {
	w.tb.Helper()
	got, reason := w.ReadClose()
	if got != code {
		w.tb.Fatalf("bitetest: closed with %d %q, want %d", got, reason, code)
	}
	return reason
}

// ExpectEOF requires the connection to end, discarding any messages still in flight.
func (w *WS) ExpectEOF() {
	w.tb.Helper()
	for range 100 {
		if _, err := w.TryRead(0); err != nil {
			if errors.Is(err, errTimeout) {
				w.tb.Fatal("bitetest: the connection did not end")
			}
			return
		}
	}
	w.tb.Fatal("bitetest: the connection did not end")
}
