//go:build linux

package engine

import (
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/ws"
)

type eagainRawConn struct{}

func (eagainRawConn) Control(func(uintptr)) error    { return nil }
func (eagainRawConn) Read(func(uintptr) bool) error  { return nil }
func (eagainRawConn) Write(func(uintptr) bool) error { return nil }

func TestInlineEAGAINZeroBytesRespectsSendBudgetAndDoesNotSetPartial(t *testing.T) {
	srv := New(nil, Options{
		Clock:  clock.NewFake(epoch),
		Logger: quietLogger(),
		WS:     WSConfig{SendBudget: 100, SendQueue: 1024},
	})
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	c := &conn{srv: srv, nc: c1}
	w := &WS{
		c:       c,
		muFlags: wsFlagActive | wsFlagInTried,
		in:      &inliner{rc: eagainRawConn{}},
	}
	w.in.fn = w.in.run
	w.node.Init(w.tick)
	// Saturate SendBudget so any unbudgeted bypass would overdraw srv.sendUsed.
	srv.sendUsed.Store(90)
	frame := ws.AppendFrame(nil, ws.OpText, []byte(strings.Repeat("a", 50)))
	if err := w.Send(frame); !errors.Is(err, ErrWSQueueFull) {
		t.Fatalf("Send after inline EAGAIN (n==0) returned %v, want ErrWSQueueFull", err)
	}
	w.mu.Lock()
	partial := w.partial
	w.mu.Unlock()
	if partial {
		t.Fatal("inline EAGAIN (n==0) set w.partial = true")
	}
	if used := srv.sendUsed.Load(); used > 100+128 {
		t.Fatalf("srv.sendUsed = %d, bypassed SendBudget", used)
	}
}

// shortRawConn takes the first n bytes of a write.
type shortRawConn struct {
	eagainRawConn
	in *inliner
	n  int
}

func (c shortRawConn) Write(func(uintptr) bool) error { c.in.n = c.n; return nil }

// ADR 0037: a frame built in a caller's larger buffer is queued at its own size, so the queue holds
// what it is charged, and the caller may write over the buffer at once.
func TestWhatSendFrameQueuesIsACopyAtTheFramesOwnSizeAndTheQueueIsFullAtSendQueueBytesAndNotBefore(t *testing.T) {
	srv := New(nil, Options{Clock: clock.NewFake(epoch), Logger: quietLogger(), WS: WSConfig{SendQueue: 100}})
	w := &WS{c: &conn{srv: srv}, flushing: true} // flushing keeps what is queued in w.q
	buf := make([]byte, 0, 4096)
	for i := range 10 {
		if err := w.SendFrame(ws.AppendFrame(buf, ws.OpText, []byte("message"+string(rune('0'+i))))); err != nil {
			t.Fatalf("frame %d of 10, all of them the 100 bytes of SendQueue: %v", i, err)
		}
		clear(buf[:cap(buf)])
	}
	if w.qbytes != 100 || srv.sendUsed.Load() != 100 {
		t.Fatalf("the queue is charged %d bytes and the app %d, want 100", w.qbytes, srv.sendUsed.Load())
	}
	for i, f := range w.q {
		if want := "message" + string(rune('0'+i)); string(f[2:]) != want {
			t.Fatalf("queued frame %d is %q, want %q: it is the caller's buffer and not a copy", i, f[2:], want)
		}
		if cap(f) > 16 {
			t.Fatalf("queued frame %d of %d bytes holds an array of %d", i, len(f), cap(f))
		}
	}
	if err := w.SendFrame(buf[:1]); !errors.Is(err, ErrWSQueueFull) {
		t.Fatalf("one byte past SendQueue: %v, want ErrWSQueueFull", err)
	}
}

func TestTheRestOfAFrameSendFrameWroteInPartIsACopyTheCallerCannotWriteOver(t *testing.T) {
	srv := New(nil, Options{Clock: clock.Real(), Logger: quietLogger()})
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	w := &WS{c: &conn{srv: srv, nc: c1}, muFlags: wsFlagActive | wsFlagInTried, in: &inliner{}}
	w.in.rc = shortRawConn{in: w.in, n: 5}
	buf := ws.AppendFrame(make([]byte, 0, 4096), ws.OpText, []byte("message"))
	if err := w.SendFrame(buf); err != nil {
		t.Fatal(err)
	}
	clear(buf) // before the flusher's write, which waits for the read below
	rest := make([]byte, 4)
	if _, err := io.ReadFull(c2, rest); err != nil || string(rest) != "sage" {
		t.Fatalf("the rest of the frame is %q %v, want \"sage\"", rest, err)
	}
}
