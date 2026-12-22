//go:build linux

package engine

import (
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/reqctx"
)

// TestStaleGenerationEpollEventIsDropped checks the CheckGen guard in poller.loop: an epoll
// event carrying an older generation Pad than c.ps.gen must be ignored and never wake c.
func TestStaleGenerationEpollEventIsDropped(t *testing.T) {
	p, err := newPoller()
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()

	var fds [2]int
	if err := syscall.Pipe2(fds[:], syscall.O_NONBLOCK|syscall.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fds[0])
	defer syscall.Close(fds[1])

	var woken atomic.Int32
	c := &conn{srv: &Server{resumeFn: func() { woken.Add(1) }}}
	ps := &parkState{c: c}
	ps.gen = 2 // current park generation is 2
	c.ps = ps
	c.pk.Store(pkParked)

	p.mu.Lock()
	if fds[0] >= len(p.conns) {
		tbl := make([]*conn, fds[0]+1)
		copy(tbl, p.conns)
		p.conns = tbl
	}
	p.conns[fds[0]] = c
	p.mu.Unlock()

	// Arm epoll with a stale generation (Pad = 1 < ps.gen = 2) and make the pipe readable.
	ev := syscall.EpollEvent{Events: parkEvents, Fd: int32(fds[0]), Pad: 1}
	if err := syscall.EpollCtl(p.epfd, syscall.EPOLL_CTL_ADD, fds[0], &ev); err != nil {
		t.Fatal(err)
	}
	if _, err := syscall.Write(fds[1], []byte{1}); err != nil {
		t.Fatal(err)
	}

	time.Sleep(30 * time.Millisecond)
	if n := woken.Load(); n != 0 {
		t.Fatalf("stale generation event woke parked connection %d time(s); want 0", n)
	}
	if pk := c.pk.Load(); pk != pkParked {
		t.Fatalf("pk = %d, want pkParked (%d)", pk, pkParked)
	}
}

// TestPollerCloseWaitsForInFlightControlBeforeClosingEpfd checks the CloseMuGuard in
// poller.close / parkState.control: an in-flight arm() racing poller.close() may get nil or
// errPollerClosed, never EBADF from calling EpollCtl on a closed epfd.
func TestPollerCloseWaitsForInFlightControlBeforeClosingEpfd(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	for range 10 {
		p, err := newPoller()
		if err != nil {
			t.Fatal(err)
		}
		client, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			p.close()
			t.Fatal(err)
		}
		server, err := ln.Accept()
		if err != nil {
			client.Close()
			p.close()
			t.Fatal(err)
		}
		rc, err := server.(*net.TCPConn).SyscallConn()
		if err != nil {
			client.Close()
			server.Close()
			p.close()
			t.Fatal(err)
		}
		srv := &Server{}
		srv.poll.Store(p)
		c := &conn{srv: srv, rc: rc}
		ps := &parkState{c: c}
		ps.init()
		c.ps = ps

		armDone := make(chan error, 1)
		go func() { armDone <- p.arm(ps) }()
		time.Sleep(time.Millisecond)
		p.close()
		armErr := <-armDone

		client.Close()
		server.Close()

		if armErr != nil && !errors.Is(armErr, errPollerClosed) {
			t.Fatalf("p.arm racing p.close returned %v (want nil or errPollerClosed; EBADF means epfd closed during EpollCtl)", armErr)
		}
	}
}

// TestParkUsesCASWhenWokenDuringRegistration checks the ParkUsesCAS guard in conn.park: a request
// arriving while conn.park is between p.arm(ps) and the final pkParking->pkParked CAS must be
// answered promptly and never stranded parked.
func TestParkUsesCASWhenWokenDuringRegistration(t *testing.T) {
	srv, addr := parkServer(t, okHandler("ok"), nil)
	defer srv.Close()

	nc, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()

	buf := make([]byte, 256)
	send := func(wait time.Duration) error {
		nc.SetDeadline(time.Now().Add(wait))
		if _, err := nc.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n")); err != nil {
			return err
		}
		_, err := nc.Read(buf)
		return err
	}
	if err := send(2 * time.Second); err != nil {
		t.Fatalf("warmup: %v", err)
	}

	// Send requests right around moveAfter so one arrives while conn.park is between arm and CAS.
	for i := range 8 {
		time.Sleep(moveAfter - 2*time.Millisecond + time.Duration(i*2)*time.Millisecond)
		if err := send(400 * time.Millisecond); err != nil {
			t.Fatalf("request %d after park failed (connection stranded?): %v", i, err)
		}
	}
}

func TestAPollerOrWatcherThatCouldNotBeMadeIsTriedAgainLaterAndTheFailureIsLoggedOnce(t *testing.T) {
	var buf lockedBuf
	clk := clock.NewFake(epoch)
	s := New(okHandler("x"), Options{Clock: clk, Logger: slogTo(&buf)})
	short := true
	s.makePoller = func() (*poller, error) {
		if short {
			return nil, syscall.EMFILE
		}
		return newPoller()
	}
	s.makeWatcher = func() (*reqctx.Watcher, error) {
		if short {
			return nil, syscall.EMFILE
		}
		return reqctx.NewWatcher()
	}
	for range 2 {
		if s.getPoller() != nil || s.getWatcher() != nil {
			t.Fatal("made with no descriptors left")
		}
		clk.Advance(time.Second)
	}
	if got := buf.String(); strings.Count(got, "the poller for idle connections") != 1 || strings.Count(got, "the disconnect watcher") != 1 {
		t.Fatalf("want one Warn for each, got:\n%s", got)
	}
	short = false
	p, w := s.getPoller(), s.getWatcher()
	if p == nil || w == nil {
		t.Fatalf("not tried again: poller %v, watcher %v", p, w)
	}
	p.close()
	w.Close()
}

func TestAPollerThatFailedIsNotTriedAgainWithinASecond(t *testing.T) {
	clk := clock.NewFake(epoch)
	s := New(okHandler("x"), Options{Clock: clk, Logger: quietLogger()})
	tries := 0
	s.makePoller = func() (*poller, error) { tries++; return nil, syscall.EMFILE }
	s.getPoller()
	clk.Advance(time.Second - time.Nanosecond)
	s.getPoller()
	if tries != 1 {
		t.Fatalf("%d tries within a second of a failure, want 1", tries)
	}
	clk.Advance(time.Nanosecond)
	s.getPoller()
	if tries != 2 {
		t.Fatalf("%d tries a second after a failure, want 2", tries)
	}
}
