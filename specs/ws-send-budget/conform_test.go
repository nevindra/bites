// Package wssendbudget checks the WebSocket send budget and the cap on sockets per client address
// of the core against WsSendBudget.tla (ADR 0096): it drives the real app, over bitetest's
// in-memory connections, through the run of the model that closes the socket holding the most and
// the run that refuses an upgrade at the cap and lets the next one in once a socket ended, and
// checks that what the sockets went through (open, refused with a 429, closed by the server,
// ended) is a behaviour of the spec.
//
// It uses only what bites exports and the wire: a client that never reads makes a socket's queue
// the bytes sent to it (an in-memory connection holds 64 KiB, so the flusher blocks inside the
// frame that does not fit), and a socket's state is what its client and its OnClose see.
package wssendbudget

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/ws"
	"github.com/nevindra/bites/realtime"
	"github.com/nevindra/bites/specs/spectest"
)

const (
	hidden = 8 // steps of the model that may happen between two observations
	wsKey  = "dGhlIHNhbXBsZSBub25jZQ=="
)

type (
	in  struct{}
	out struct {
		Text string `json:"text"`
	}
	msg struct{ Text string }
)

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// rig is an app with one route, whose sockets are the model's s1, s2 and s3 in the order they open.
type rig struct {
	t      *testing.T
	srv    *bitetest.Client
	rec    *spectest.Recorder
	st     map[string]string
	socks  chan *bites.Socket[out]
	closed chan bites.CloseInfo
}

// newRig is an app with the socket route and, when room is given, an event stream of that topic.
func newRig(t *testing.T, limits bites.Limits, rooms ...*realtime.Topics[out]) *rig {
	r := &rig{t: t, rec: &spectest.Recorder{}, socks: make(chan *bites.Socket[out], 3), closed: make(chan bites.CloseInfo, 3),
		st: map[string]string{"s1": "idle", "s2": "idle", "s3": "idle"}}
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.DiscardHandler), Limits: limits})
	app.Public().WebSocket("/ws", func(_ context.Context, _ in, s *bites.Socket[out]) (bites.Inbox[msg], error) {
		r.socks <- s
		return bites.Inbox[msg]{OnClose: func(info bites.CloseInfo) { r.closed <- info }}, nil
	})
	for _, room := range rooms {
		app.Public().Get("/events", func(context.Context, in) (bites.Events[out], error) { return room.Events("1") })
	}
	r.srv = bitetest.New(t, app)
	r.observe()
	return r
}

func (r *rig) observe() {
	st := map[string]any{}
	for k, v := range r.st {
		st[k] = v
	}
	r.rec.Observe("", map[string]any{"st": st})
}

// client is one socket's end of the connection.
type client struct {
	t      *testing.T
	c      net.Conn
	br     *bufio.Reader
	status int
}

// open sends a handshake from the client address addr and sets the state of model socket id from
// the answer: a 101 is open and a 429 is refused.
func (r *rig) open(id, addr string) *client {
	r.t.Helper()
	c := r.srv.Conn(addr + ":4000")
	fmt.Fprintf(c, "GET /ws HTTP/1.1\r\nHost: test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", wsKey)
	cl := &client{t: r.t, c: c, br: bufio.NewReader(c)}
	line := cl.line()
	cl.status, _ = strconv.Atoi(strings.Fields(line)[1])
	n := 0
	for l := cl.line(); l != ""; l = cl.line() {
		if k, v, _ := strings.Cut(l, ": "); strings.EqualFold(k, "content-length") {
			n, _ = strconv.Atoi(v)
		}
	}
	switch cl.status {
	case 101:
		r.st[id] = "open"
	case 429:
		io.CopyN(io.Discard, cl.br, int64(n))
		r.st[id] = "refused"
	default:
		r.t.Fatalf("socket %s: the handshake from %s was answered %d", id, addr, cl.status)
	}
	r.observe()
	return cl
}

func (c *client) line() string {
	c.t.Helper()
	c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	s, err := c.br.ReadString('\n')
	if err != nil {
		c.t.Fatalf("reading: %v", err)
	}
	return strings.TrimRight(s, "\r\n")
}

// next reads one frame: its opcode and payload.
func (c *client) next() (ws.Opcode, []byte) {
	c.t.Helper()
	c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var h [2]byte
	if _, err := io.ReadFull(c.br, h[:]); err != nil {
		c.t.Fatalf("reading a frame: %v", err)
	}
	n := int(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		io.ReadFull(c.br, b[:])
		n = int(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		io.ReadFull(c.br, b[:])
		n = int(binary.BigEndian.Uint64(b[:]))
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(c.br, p); err != nil {
		c.t.Fatalf("reading a frame: %v", err)
	}
	return ws.Opcode(h[0] & 0x0f), p
}

// untilClose reads frames until the server's Close and returns its status.
func (c *client) untilClose() uint16 {
	c.t.Helper()
	for {
		op, p := c.next()
		if op == ws.OpClose && len(p) >= 2 {
			return binary.BigEndian.Uint16(p)
		}
	}
}

// echoClose answers the server's Close with its own status, as a client does.
func (c *client) echoClose(code uint16) {
	c.t.Helper()
	c.c.Write(ws.AppendClientFrame(nil, true, ws.OpClose, binary.BigEndian.AppendUint16(nil, code), [4]byte{9, 8, 7, 6}))
}

// ended waits for the OnClose of the socket the client held and sets its model state.
func (r *rig) ended(id string) {
	r.t.Helper()
	select {
	case <-r.closed:
		r.st[id] = "ended"
		r.observe()
	case <-time.After(5 * time.Second):
		r.t.Fatalf("OnClose of %s was not called in 5 s", id)
	}
}

func (r *rig) sock() *bites.Socket[out] {
	select {
	case s := <-r.socks:
		return s
	case <-time.After(5 * time.Second):
		r.t.Fatal("the handler was not called in 5 s")
		return nil
	}
}

func frame(kib int) out { return out{Text: strings.Repeat("x", kib<<10)} }

// The run of the model in which a socket that never reads holds the largest queue, a frame of the
// honest socket is refused by the budget, the hog is closed and the frame goes through.
func TestTheSocketHoldingTheMostIsClosedAndTheHonestSendersFrameGoesThrough(t *testing.T) {
	f := folder(t)
	r := newRig(t, bites.Limits{SendBudget: 300 << 10, MaxSocketsPerAddr: 1})
	hog := r.open("s1", "203.0.113.1")
	honest := r.open("s2", "203.0.113.2")
	h, b := r.sock(), r.sock()
	for range 2 {
		if err := h.Send(frame(50)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond) // the flusher writes the frame, or blocks inside it, before the next is sent
	}
	for range 4 {
		if err := h.Send(frame(50)); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Send(frame(60)); err != nil {
		t.Fatalf("the honest socket's frame was refused: %v", err)
	}
	if code := hog.untilClose(); code != 1013 {
		t.Fatalf("the hog was closed with %d, want 1013", code)
	}
	r.st["s1"] = "closing"
	r.observe()
	hog.echoClose(1013)
	r.ended("s1")
	if op, _ := honest.next(); op != ws.OpText {
		t.Fatalf("the honest socket's frame: opcode %d", op)
	}
	conform(t, f, f.ConfigNamed(t, "WsSendBudget.cfg"), r.rec)
}

// The run in which an event reader that never reads holds the most, a frame of a socket is refused
// by the budget, the reader is ended and the frame goes through.
func TestTheReaderHoldingTheMostIsEndedAndTheSocketsFrameGoesThrough(t *testing.T) {
	f := folder(t)
	rooms := realtime.NewTopics[out]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[out]{Log: slog.New(slog.DiscardHandler)})
	r := newRig(t, bites.Limits{SendBudget: 300 << 10}, rooms)
	reader := r.srv.Conn("203.0.113.1:4000")
	fmt.Fprint(reader, "GET /events HTTP/1.1\r\nHost: test\r\n\r\n")
	for deadline := time.Now().Add(5 * time.Second); rooms.Keys() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the reader did not join in 5 s")
		}
	}
	r.st["s1"] = "open"
	r.observe()
	socket := r.open("s2", "203.0.113.2")
	s := r.sock()
	for i := range 3 {
		if err := rooms.Publish("1", frame(90)); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			time.Sleep(100 * time.Millisecond) // the stream takes the first and blocks writing it
		}
	}
	if err := s.Send(frame(90)); err != nil {
		t.Fatalf("the socket's frame was refused: %v", err)
	}
	if op, _ := socket.next(); op != ws.OpText {
		t.Fatalf("the socket's frame: opcode %d", op)
	}
	r.st["s1"] = "closing"
	r.observe()
	reader.SetReadDeadline(time.Now().Add(5 * time.Second))
	var got strings.Builder
	b := make([]byte, 32<<10)
	for !strings.HasSuffix(got.String(), "\r\n0\r\n\r\n") {
		n, err := reader.Read(b)
		got.Write(b[:n])
		if err != nil {
			t.Fatalf("reading the stream: %v", err)
		}
	}
	if !strings.Contains(got.String(), "send budget") {
		t.Fatalf("the stream did not say why it ended: %q", got.String()[max(got.Len()-200, 0):])
	}
	r.st["s1"] = "ended"
	r.observe()
	conform(t, f, f.ConfigNamed(t, "Readers.cfg"), r.rec)
}

// The run in which a second socket of one address is refused, and a third gets in once the first
// has ended.
func TestAnUpgradeAtTheCapIsRefusedAndTheNextOneGetsInOnceASocketEnded(t *testing.T) {
	f := folder(t)
	r := newRig(t, bites.Limits{MaxSocketsPerAddr: 1})
	first := r.open("s1", "203.0.113.1")
	r.sock()
	r.open("s2", "203.0.113.1")
	first.echoClose(1000)
	first.untilClose()
	r.ended("s1")
	r.open("s3", "203.0.113.1")
	conform(t, f, f.ConfigNamed(t, "WsSendBudget.cfg"), r.rec)
}

// conform checks the recorded run against cfg with its plants TRUE. Between two observations the
// model may take several steps that no state shows (a send, a flush), so the checker is told how many.
func conform(t *testing.T, f spectest.Folder, cfg spectest.Config, rec *spectest.Recorder) {
	t.Helper()
	bin := spectest.Checker(t)
	trace := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(rec.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-hidden", strconv.Itoa(hidden), "-stutter", "-limit", "2000000", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
	cmd.Dir = f.Dir
	if outp, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the recorded run of the sockets is not a behaviour of %s under %s (%v):\n%s\nthe run:\n%s", f.Name, cfg.Base(), err, outp, rec)
	}
	t.Logf("the recorded run, %d observations, is a behaviour of %s under %s:\n%s", rec.Len(), f.Name, cfg.Base(), rec)
}
