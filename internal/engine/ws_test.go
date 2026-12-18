package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/memconn"
	"github.com/nevindra/bites/internal/wire"
	"github.com/nevindra/bites/internal/ws"
)

// The window this covers (an inline write cut short, its rest queued, and the queue overflowing
// before the flusher takes it) is too narrow to hit reliably over a socket, so the drop is driven
// on a WS directly.
func TestAQueueDroppedForACloseKeepsTheRestOfAFrameAlreadyPartlyWritten(t *testing.T) {
	s := &Server{}
	w := &WS{c: &conn{srv: s}}
	rest, next := []byte("the rest of a frame"), []byte("a whole frame")
	w.q = [][]byte{rest, next}
	w.qbytes = int64(len(rest) + len(next))
	s.sendUsed.Add(w.qbytes)
	w.partial, w.flushing = true, true

	w.beginClose(ws.ClosePolicy, "", WSCloseInfo{}, true, false)

	if len(w.q) != 2 || string(w.q[0]) != string(rest) {
		t.Fatalf("queue after the drop = %q, want the rest of the cut frame and then the Close", w.q)
	}
	if w.q[1][0] != 0x88 {
		t.Fatalf("the frame after the rest is %#x, want a Close (0x88)", w.q[1][0])
	}
	want := int64(len(rest) + len(w.q[1]))
	if w.qbytes != want || s.sendUsed.Load() != want {
		t.Fatalf("qbytes = %d, sendUsed = %d, want both %d: the dropped frame is given back", w.qbytes, s.sendUsed.Load(), want)
	}
}

func TestAQueueDroppedForACloseWithNoCutFrameKeepsOnlyTheClose(t *testing.T) {
	s := &Server{}
	w := &WS{c: &conn{srv: s}}
	w.q = [][]byte{[]byte("one"), []byte("two")}
	w.qbytes = 6
	s.sendUsed.Add(6)
	w.flushing = true

	w.beginClose(ws.ClosePolicy, "", WSCloseInfo{}, true, false)

	if len(w.q) != 1 || w.q[0][0] != 0x88 {
		t.Fatalf("queue after the drop = %q, want only the Close", w.q)
	}
	if w.qbytes != int64(len(w.q[0])) || s.sendUsed.Load() != w.qbytes {
		t.Fatalf("qbytes = %d, sendUsed = %d, want both %d", w.qbytes, s.sendUsed.Load(), len(w.q[0]))
	}
}

// ---- Shutdown (ADR 0029) ----

type quietWS struct{ closed chan WSCloseInfo }

func (quietWS) Message(*WS, ws.Opcode, []byte, *wire.Slab) error { return nil }
func (h quietWS) Closed(_ *WS, info WSCloseInfo)                 { h.closed <- info }

// upgrading answers every request with a WebSocket handshake.
func upgrading(h WSHandler, hold <-chan struct{}, entered ...chan struct{}) handlerFunc {
	return func(ex *Exchange) {
		lim := ws.DefaultLimits()
		w := ex.NewWS(WSSpec{Limits: &lim})
		if hold != nil {
			entered[0] <- struct{}{}
			<-hold
		}
		ex.Upgrade(w, []byte("dGhlIHNhbXBsZSBub25jZQ=="), h)
	}
}

const upgradeReq = "GET /s HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n"

// dialWS opens a WebSocket on the rig and reads the 101.
func (r *rig) dialWS() *client {
	r.t.Helper()
	c := r.dial()
	c.send(upgradeReq)
	if rp := c.read(); rp.status != 101 {
		r.t.Fatalf("handshake answered %d", rp.status)
	}
	return c
}

// closeStatus reads the server's frames until a Close and returns its status.
func (c *client) closeStatus() (uint16, error) {
	for {
		var h [2]byte
		if _, err := io.ReadFull(c.br, h[:]); err != nil {
			return 0, err
		}
		p := make([]byte, h[1]&0x7f)
		if _, err := io.ReadFull(c.br, p); err != nil {
			return 0, err
		}
		if h[0]&0x0f == byte(ws.OpClose) {
			return uint16(p[0])<<8 | uint16(p[1]), nil
		}
	}
}

func waitSockets(t *testing.T, r *rig, n int) {
	t.Helper()
	waitFor(t, func() bool {
		k := 0
		for i := range r.srv.shards {
			sh := &r.srv.shards[i]
			sh.mu.Lock()
			for _, head := range [2]*conn{sh.parked, sh.active} {
				for c := head; c != nil; c = c.next {
					if c.state.Load() == stWS {
						k++
					}
				}
			}
			sh.mu.Unlock()
		}
		return k == n
	}, "the sockets to open")
}

func TestShutdownSpreadsTheClose1001OfManyWebSocketsOverItsWindow(t *testing.T) {
	const n = 40
	h := quietWS{closed: make(chan WSCloseInfo, n)}
	r := newRig(t, upgrading(h, nil), func(o *Options) {
		o.WS.GoAwayPer = time.Second // 40 sockets: a window of 3 s, the spread's ceiling
		o.WS.GoAwaySpread = 3 * time.Second
	})
	var step atomic.Int32
	var got [8]atomic.Int32
	var seen sync.WaitGroup
	clients := make([]*client, n)
	for i := range clients {
		clients[i] = r.dialWS()
	}
	waitSockets(t, r, n)
	for _, c := range clients {
		seen.Add(1)
		go func() {
			defer seen.Done()
			if code, err := c.closeStatus(); err == nil && code == 1001 {
				got[step.Load()].Add(1)
				c.c.Write(ws.AppendClientFrame(nil, true, ws.OpClose, []byte{0x03, 0xe9}, [4]byte{1, 2, 3, 4}))
			}
		}()
	}
	done := make(chan error, 1)
	go func() { done <- r.srv.Shutdown(context.Background()) }()
	for i := range 5 {
		time.Sleep(60 * time.Millisecond)
		step.Store(int32(i + 1))
		r.clk.Advance(time.Second)
	}
	if err := <-done; err != nil {
		t.Fatalf("Shutdown returned %v", err)
	}
	seen.Wait()
	total, steps := 0, 0
	for i := range got {
		if v := got[i].Load(); v > 0 {
			total += int(v)
			steps++
		}
	}
	if total != n {
		t.Fatalf("%d of %d sockets were told 1001", total, n)
	}
	if steps < 2 {
		t.Fatalf("every Close 1001 went out in the same second: %d", steps)
	}
	for range n {
		if info := <-h.closed; info.Status != 1001 || info.Remote {
			t.Fatalf("OnClose saw %+v, want status 1001, not remote", info)
		}
	}
}

func TestShutdownSendsAFewWebSocketsTheirClose1001AtOnce(t *testing.T) {
	h := quietWS{closed: make(chan WSCloseInfo, 2)}
	r := newRig(t, upgrading(h, nil), nil)
	a, b := r.dialWS(), r.dialWS()
	waitSockets(t, r, 2)
	done := make(chan error, 1)
	go func() { done <- r.srv.Shutdown(context.Background()) }()
	for _, c := range []*client{a, b} {
		code, err := c.closeStatus()
		if err != nil || code != 1001 {
			t.Fatalf("status %d, %v, want 1001 with no clock moved", code, err)
		}
		c.c.Write(ws.AppendClientFrame(nil, true, ws.OpClose, []byte{0x03, 0xe9}, [4]byte{1, 2, 3, 4}))
	}
	if err := <-done; err != nil {
		t.Fatalf("Shutdown returned %v: the sockets answered, so nothing was left", err)
	}
}

func TestAWebSocketThatNeverAnswersItsClose1001IsDroppedAfterCloseTimeoutAndSeesStatus1001(t *testing.T) {
	h := quietWS{closed: make(chan WSCloseInfo, 1)}
	r := newRig(t, upgrading(h, nil), nil)
	c := r.dialWS()
	waitSockets(t, r, 1)
	done := make(chan error, 1)
	go func() { done <- r.srv.Shutdown(context.Background()) }()
	if code, err := c.closeStatus(); err != nil || code != 1001 {
		t.Fatalf("status %d, %v", code, err)
	}
	waitFor(t, func() bool { return r.clk.Pending() > 0 }, "the close deadline")
	r.clk.Advance(6 * time.Second)
	if err := <-done; err != nil {
		t.Fatalf("Shutdown returned %v", err)
	}
	if info := <-h.closed; info.Status != 1001 {
		t.Fatalf("OnClose saw %+v, want 1001", info)
	}
}

func TestAWebSocketWhoseHandshakeIsInFlightWhenShutdownStartsOpensAndIsToldToGo(t *testing.T) {
	h := quietWS{closed: make(chan WSCloseInfo, 1)}
	hold, entered := make(chan struct{}), make(chan struct{}, 1)
	r := newRig(t, upgrading(h, hold, entered), nil)
	c := r.dial()
	c.send(upgradeReq)
	<-entered
	done := make(chan error, 1)
	go func() { done <- r.srv.Shutdown(context.Background()) }()
	waitFor(t, func() bool { r.srv.mu.Lock(); defer r.srv.mu.Unlock(); return r.srv.leaveSet }, "Shutdown to walk")
	close(hold)
	if rp := c.read(); rp.status != 101 {
		t.Fatalf("handshake answered %d", rp.status)
	}
	// A socket that is never told to go would leave this read waiting for the test binary's timeout.
	stuck := time.AfterFunc(5*time.Second, func() { c.c.Close() })
	defer stuck.Stop()
	if code, err := c.closeStatus(); err != nil || code != 1001 {
		t.Fatalf("status %d, %v, want 1001 straight after the 101", code, err)
	}
	c.c.Write(ws.AppendClientFrame(nil, true, ws.OpClose, []byte{0x03, 0xe9}, [4]byte{1, 2, 3, 4}))
	if err := <-done; err != nil {
		t.Fatalf("Shutdown returned %v", err)
	}
	if info := <-h.closed; info.Status != 1001 {
		t.Fatalf("OnClose saw %+v", info)
	}
}

func TestAWebSocketIsNotToldToGoTwiceWhenShutdownIsCalledTwice(t *testing.T) {
	h := quietWS{closed: make(chan WSCloseInfo, 1)}
	r := newRig(t, upgrading(h, nil), nil)
	c := r.dialWS()
	waitSockets(t, r, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	r.srv.Shutdown(ctx)
	r.srv.Shutdown(ctx)
	if code, err := c.closeStatus(); err != nil || code != 1001 {
		t.Fatalf("status %d, %v", code, err)
	}
	if code, err := c.closeStatus(); err == nil {
		t.Fatalf("a second Close %d followed the first", code)
	}
}

// A field added to a WS is a field of every idle WebSocket (ADR 0003): leaving is a bool that
// lands in the padding after the other flags, so the struct did not grow.
func TestTheLeavingFlagAddsNoBytesToAnIdleWebSocket(t *testing.T) {
	if got, want := unsafe.Sizeof(WS{}), uintptr(480); got > want {
		t.Fatalf("sizeof(WS) = %d, want <= %d: a new field costs every idle socket", got, want)
	}
}

// ---- the spread of Shutdown's Close 1001 (ADR 0029) ----

func windowFor(spread time.Duration) *Server {
	c := WSConfig{GoAwaySpread: spread}
	c.defaults()
	return &Server{o: Options{WS: c}}
}

func TestTheGoAwaySpreadWidensTheWindowOf20000SocketsFrom3sTo10sAndTheDefaultIsUnchanged(t *testing.T) {
	win, asked := windowFor(0).goAwayWindow(context.Background(), 20000)
	if win != 3*time.Second || asked != 3*time.Second {
		t.Fatalf("default window = %v (asked %v), want 3s: the default must not change", win, asked)
	}
	win, asked = windowFor(10*time.Second).goAwayWindow(context.Background(), 20000)
	if win != 10*time.Second || asked != 10*time.Second {
		t.Fatalf("window with a 10s spread = %v (asked %v), want 10s", win, asked)
	}
	win, _ = windowFor(10*time.Second).goAwayWindow(context.Background(), 5000)
	if win != 5*time.Second {
		t.Fatalf("5000 sockets under a 10s spread got %v, want 1 ms a socket, 5s", win)
	}
}

func TestHalfOfShutdownsContextStillBoundsTheGoAwayWindowAndReportsWhatWasAsked(t *testing.T) {
	s := windowFor(10 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	win, asked := s.goAwayWindow(ctx, 20000)
	if asked != 10*time.Second || win > 2*time.Second || win < 1900*time.Millisecond {
		t.Fatalf("window = %v, asked = %v, want about 2s of the 10s asked", win, asked)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if win, asked = s.goAwayWindow(ctx, 20000); win != asked || win != 10*time.Second {
		t.Fatalf("with 30s left the window = %v (asked %v), want the 10s asked", win, asked)
	}
}

type spreadLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *spreadLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *spreadLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func shutdownLog(t *testing.T, ctx context.Context) string {
	t.Helper()
	const n = 3
	lg := &spreadLog{}
	h := quietWS{closed: make(chan WSCloseInfo, n)}
	r := newRig(t, upgrading(h, nil), func(o *Options) {
		o.Logger = slog.New(slog.NewTextHandler(lg, nil))
		o.WS.GoAwayPer = time.Second // 3 sockets: a window of 3s
		o.WS.GoAwaySpread = 10 * time.Second
	})
	for range n {
		r.dialWS()
	}
	waitSockets(t, r, n)
	go r.srv.Shutdown(ctx)
	waitFor(t, func() bool { return strings.Contains(lg.String(), "Close 1001 spread") }, "the spread to be logged")
	return lg.String()
}

func TestShutdownLogsTheWindowItSpreadTheClose1001Over(t *testing.T) {
	out := shutdownLog(t, context.Background())
	for _, want := range []string{"level=INFO", "sockets=3", "window=3s", "asked=3s"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the log lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "cut short") {
		t.Fatalf("nothing was cut, yet the log says so:\n%s", out)
	}
}

func TestShutdownSaysInItsLogWhenHalfOfItsContextCutTheWindowShorterThanAsked(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	out := shutdownLog(t, ctx)
	for _, want := range []string{"level=WARN", "cut short by half of what is left of Shutdown's context", "asked=3s", "Options.WebSocketCloseSpread"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the log lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "window=3s") {
		t.Fatalf("the window was cut but the log shows the asked one:\n%s", out)
	}
}

func TestForgetClearsTheSlotItFreesSoTheSocketKeepsNoTopicItLeft(t *testing.T) {
	w := &WS{}
	a, b := new(int), new(int)
	w.Join(a, func(*WS) {})
	w.Join(b, func(*WS) {})
	w.Forget(a)
	if len(w.leave) != 1 || w.leave[0].key != b {
		t.Fatalf("leave %v", w.leave)
	}
	if rest := w.leave[1:cap(w.leave)]; rest[0].key != nil || rest[0].fn != nil {
		t.Fatal("the freed slot still holds the key it forgot, which keeps it alive")
	}
}

// held101 is a listener whose connections, once armed, hand the 101 to the client and then do not
// return from that Write until released: the moment a client has seen the upgrade and the server
// has not yet run a line past writing it, which a Shutdown must not miss a socket in.
type held101 struct {
	net.Listener
	armed   *atomic.Bool
	release chan struct{}
}

func (l held101) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil || !l.armed.Load() {
		return c, err
	}
	return held101Conn{c, l.release}, nil
}

type held101Conn struct {
	net.Conn
	release chan struct{}
}

func (c held101Conn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if bytes.HasPrefix(p, []byte("HTTP/1.1 101")) {
		<-c.release
	}
	return n, err
}

func TestASocketWhoseClientHasReadThe101IsCountedByAShutdownAndToldToGo(t *testing.T) {
	h := quietWS{closed: make(chan WSCloseInfo, 2)}
	lg := &spreadLog{}
	clk := clock.NewFake(epoch)
	ln := memconn.Listen(clk)
	hl := held101{ln, new(atomic.Bool), make(chan struct{})}
	srv := New(upgrading(h, nil), Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(lg, nil))})
	go srv.Serve(hl)
	t.Cleanup(func() { srv.Close() })
	r := &rig{t: t, clk: clk, ln: ln, srv: srv}
	first := r.dialWS()
	waitSockets(t, r, 1)
	hl.armed.Store(true)
	second := r.dialWS() // the client has read the 101; the server is still inside the Write of it
	go srv.Shutdown(context.Background())
	waitFor(t, func() bool { return strings.Contains(lg.String(), "Close 1001 spread") }, "the spread to be logged")
	if out := lg.String(); !strings.Contains(out, "sockets=2") {
		t.Errorf("Shutdown did not count the socket whose 101 the client had read:\n%s", out)
	}
	close(hl.release)
	for _, c := range []*client{first, second} {
		if code, err := c.closeStatus(); err != nil || code != 1001 {
			t.Fatalf("closed with %d %v, want 1001", code, err)
		}
	}
}

// failing101 is a listener whose connections cannot write the 101.
type failing101 struct{ net.Listener }

func (l failing101) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	return failing101Conn{c}, err
}

type failing101Conn struct{ net.Conn }

func (c failing101Conn) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("HTTP/1.1 101")) {
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

func TestASocketWhose101CannotBeWrittenNeverOpensAndIsNotLeftAsAWebSocket(t *testing.T) {
	h := quietWS{closed: make(chan WSCloseInfo, 1)}
	clk := clock.NewFake(epoch)
	ln := memconn.Listen(clk)
	srv := New(upgrading(h, nil), Options{Clock: clk, Logger: quietLogger()})
	go srv.Serve(failing101{ln})
	t.Cleanup(func() { srv.Close() })
	c := (&rig{t: t, clk: clk, ln: ln, srv: srv}).dial()
	c.send(upgradeReq)
	c.expectClosed()
	waitFor(t, func() bool {
		return srv.nconns.Load() == 0
	}, "the connection to be gone")
	select {
	case info := <-h.closed:
		t.Fatalf("OnClose ran for a socket that never opened: %+v", info)
	default:
	}
}

func TestControlFramesCoalescePendingPongsAndRespectSendBudget(t *testing.T) {
	srv := New(nil, Options{
		Clock:  clock.NewFake(epoch),
		Logger: quietLogger(),
		WS:     WSConfig{SendBudget: 1024, SendQueue: 1024},
	})
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	c := &conn{srv: srv, nc: c1}
	w := &WS{c: c, muFlags: wsFlagActive, flushing: true} // flushing=true keeps queued frames in w.q for inspection
	w.node.Init(w.tick)

	// Send 50 pings of 100 bytes each (5,000 bytes total >> SendBudget 1024): pongs must coalesce
	// to a single frame holding the last ping's payload.
	var lastPayload []byte
	for i := range 50 {
		p := bytes.Repeat([]byte{byte('a' + i%26)}, 100)
		lastPayload = p
		f, err := ws.AppendPong(nil, p)
		if err != nil {
			t.Fatal(err)
		}
		w.control(f)
	}
	w.mu.Lock()
	qlen := len(w.q)
	qbytes := w.qbytes
	gotFrame := w.q[0]
	w.mu.Unlock()
	if qlen != 1 {
		t.Fatalf("queued %d pongs, want 1 (coalesced)", qlen)
	}
	if qbytes != int64(len(gotFrame)) || srv.sendUsed.Load() != qbytes {
		t.Fatalf("qbytes=%d sendUsed=%d, want %d", qbytes, srv.sendUsed.Load(), len(gotFrame))
	}
	if !bytes.Equal(gotFrame[2:], lastPayload) {
		t.Fatalf("coalesced pong payload did not keep the latest ping")
	}

	// Duplicate heartbeat pings also coalesce to 1.
	w.control(emptyPingFrame)
	w.control(emptyPingFrame)
	w.mu.Lock()
	qlen = len(w.q)
	w.mu.Unlock()
	if qlen != 2 {
		t.Fatalf("queued %d frames after two pings, want 2 (1 pong + 1 ping)", qlen)
	}

	// When SendBudget is full, a new control frame must not overdraw srv.sendUsed.
	w2 := &WS{c: c, muFlags: wsFlagActive, flushing: true}
	w2.node.Init(w2.tick)
	srv.sendUsed.Store(1024)
	f, _ := ws.AppendPong(nil, []byte("over-budget"))
	w2.control(f)
	if used := srv.sendUsed.Load(); used != 1024 {
		t.Fatalf("control frame overdrew SendBudget: sendUsed=%d, want 1024", used)
	}
}

func TestEventQueueEvictImmediatelyReleasesInFlightWritingBytes(t *testing.T) {
	srv := New(nil, Options{
		Clock:  clock.NewFake(epoch),
		Logger: quietLogger(),
		WS:     WSConfig{SendBudget: 100, SendQueue: 1024, CloseTimeout: 5 * time.Second},
	})
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	c := &conn{srv: srv, nc: c1}
	sw := &StreamWriter{c: c}
	q := NewEventQueue(sw, 1024)
	defer q.Close()

	q.Push(bytes.Repeat([]byte("x"), 90))
	batch, _ := q.Take() // all 90 bytes are now in-flight (q.writing == 90, q.queued == 0)
	if srv.sendUsed.Load() != 90 {
		t.Fatalf("sendUsed = %d, want 90", srv.sendUsed.Load())
	}
	// Evict to make room for 20 bytes: dropping queued (0) is not enough, so evict must release
	// the 90 in-flight bytes immediately and close the connection.
	q.evict(20)
	if used := srv.sendUsed.Load(); used != 0 {
		t.Fatalf("sendUsed after inflight EventQueue eviction = %d, want 0", used)
	}
	// Done and Close must not double-subtract.
	q.Done(batch)
	q.Close()
	if used := srv.sendUsed.Load(); used != 0 {
		t.Fatalf("sendUsed after Done+Close = %d, want 0", used)
	}
}

type failWriteListener struct {
	net.Listener
	err error
}

func (l failWriteListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return failWriteConn{Conn: c, err: l.err}, nil
}

type failWriteConn struct {
	net.Conn
	err error
}

func (c failWriteConn) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("HTTP/1.1 101")) {
		return c.Conn.Write(p)
	}
	return 0, c.err
}

func TestFlusherWriteErrorIsSurfacedInCloseInfoErrAndStopsConcurrentSends(t *testing.T) {
	wantErr := errors.New("synthetic write failure")
	h := quietWS{closed: make(chan WSCloseInfo, 1)}
	sockCh := make(chan *WS, 1)
	clk := clock.NewFake(epoch)
	ln := memconn.Listen(clk)
	srv := New(handlerFunc(func(ex *Exchange) {
		lim := ws.DefaultLimits()
		w := ex.NewWS(WSSpec{Limits: &lim})
		sockCh <- w
		ex.Upgrade(w, []byte("dGhlIHNhbXBsZSBub25jZQ=="), h)
	}), Options{Clock: clk, Logger: quietLogger()})
	go srv.Serve(failWriteListener{Listener: ln, err: wantErr})
	t.Cleanup(func() { srv.Close() })

	r := &rig{t: t, clk: clk, ln: ln, srv: srv}
	_ = r.dialWS()
	w := <-sockCh
	waitSockets(t, r, 1)

	if err := w.Send(ws.AppendFrame(nil, ws.OpText, []byte("boom"))); err != nil {
		t.Fatalf("initial Send: %v", err)
	}
	select {
	case info := <-h.closed:
		if info.Status != ws.CloseAbnormal || info.Cause != WSCauseLost || !errors.Is(info.Err, wantErr) {
			t.Fatalf("CloseInfo = %+v, want Status=1006 Cause=lost Err=%v", info, wantErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnClose did not run")
	}
	if err := w.Send(ws.AppendFrame(nil, ws.OpText, []byte("after"))); !errors.Is(err, ErrWSClosed) {
		t.Fatalf("Send after write failure returned %v, want ErrWSClosed", err)
	}
}

type holdCloseListener struct {
	net.Listener
	started chan struct{}
	release chan struct{}
}

func (l holdCloseListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &holdCloseConn{Conn: c, started: l.started, release: l.release}, nil
}

type holdCloseConn struct {
	net.Conn
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (c *holdCloseConn) Write(p []byte) (int, error) {
	// Hold the server's Close frame (FIN=1, opcode=0x8 => 0x88) until release is closed.
	if len(p) >= 2 && p[0] == 0x88 {
		c.once.Do(func() { close(c.started) })
		<-c.release
	}
	return c.Conn.Write(p)
}

func TestSimultaneousClientCloseDoesNotTearDownTCPBeforeQueuedServerCloseFlushes(t *testing.T) {
	h := quietWS{closed: make(chan WSCloseInfo, 1)}
	sockCh := make(chan *WS, 1)
	started := make(chan struct{})
	release := make(chan struct{})
	clk := clock.NewFake(epoch)
	ln := memconn.Listen(clk)
	srv := New(handlerFunc(func(ex *Exchange) {
		lim := ws.DefaultLimits()
		w := ex.NewWS(WSSpec{Limits: &lim})
		sockCh <- w
		ex.Upgrade(w, []byte("dGhlIHNhbXBsZSBub25jZQ=="), h)
	}), Options{Clock: clk, Logger: quietLogger()})
	go srv.Serve(holdCloseListener{Listener: ln, started: started, release: release})
	t.Cleanup(func() { srv.Close() })

	r := &rig{t: t, clk: clk, ln: ln, srv: srv}
	cl := r.dialWS()
	w := <-sockCh
	waitSockets(t, r, 1)

	// Server starts closing; its Close frame write is blocked inside flusher.
	if err := w.Close(ws.CloseNormal, "bye"); err != nil {
		t.Fatal(err)
	}
	<-started
	// Client sends its own Close frame while the server's Close frame is still flushing.
	cl.c.Write(ws.AppendClientFrame(nil, true, ws.OpClose, []byte{0x03, 0xe8}, [4]byte{1, 2, 3, 4}))
	// Give the read loop time to process the client's Close frame.
	time.Sleep(30 * time.Millisecond)
	select {
	case info := <-h.closed:
		t.Fatalf("connection tore down before server Close flushed: %+v", info)
	default:
	}
	// Release the server's Close write: client must receive status 1000, then connection ends.
	close(release)
	code, err := cl.closeStatus()
	if err != nil || code != ws.CloseNormal {
		t.Fatalf("client read close status %d, err=%v; want 1000", code, err)
	}
	select {
	case info := <-h.closed:
		if info.Status != ws.CloseNormal || info.Cause != WSCauseServer {
			t.Fatalf("OnClose saw %+v, want 1000 WSCauseServer", info)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnClose did not run after server Close flushed")
	}
}

func BenchmarkLargest10kIdleWS(b *testing.B) {
	s := New(handlerFunc(func(*Exchange) {}), Options{Logger: quietLogger()})
	const total = 10_000
	var self *WS
	for i := range total {
		c := &conn{srv: s}
		c.state.Store(stWS)
		w := &WS{c: c, muFlags: wsFlagActive}
		c.ws.Store(w)
		s.add(c)
		if i == 0 {
			self = w
		}
		if i == 1 || i == 2 {
			w.mu.Lock()
			w.queue(make([]byte, 1024*i))
			w.mu.Unlock()
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		if got := s.largest(self, 0); got == nil {
			b.Fatal("largest returned nil")
		}
	}
}
