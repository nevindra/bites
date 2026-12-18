//go:build linux

package engine

import (
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/ws"
)

type eagainRawConn struct{}

func (eagainRawConn) Control(func(uintptr)) error     { return nil }
func (eagainRawConn) Read(func(uintptr) bool) error   { return nil }
func (eagainRawConn) Write(func(uintptr) bool) error  { return nil }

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
