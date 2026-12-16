package engine

import (
	"context"
	"sync"
	"testing"
	"time"
)

func activeCount(s *Server) (active, parked int) {
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		for c := sh.active; c != nil; c = c.next {
			active++
		}
		for c := sh.parked; c != nil; c = c.next {
			parked++
		}
		sh.mu.Unlock()
	}
	return active, parked
}

func TestParkedConnectionsLeaveTheActiveListAndReturnWhenWokenForSetDue(t *testing.T) {
	needPoller(t, parkPaths[0])
	entered := make(chan struct{}, 1)
	timedOut := make(chan error, 1)
	s, addr := parkServer(t, handlerFunc(func(ex *Exchange) {
		if string(ex.Head().Path) == "/slow" {
			ex.SetDue(60)
			entered <- struct{}{}
			<-ex.Context().Done()
			timedOut <- context.Cause(ex.Context())
			ex.EndDue()
			ex.Respond(503)
			return
		}
		r := ex.Respond(200)
		*r.Body() = append(*r.Body(), "ok"...)
	}), func(o *Options) { o.DueTick = 20 * time.Millisecond })

	cl := dialTCP(t, addr)
	cl.send("GET /fast HTTP/1.1\r\nHost: x\r\n\r\n")
	if rp := cl.read(); rp.status != 200 || rp.body != "ok" {
		t.Fatalf("first request: %d %q", rp.status, rp.body)
	}
	c := theConn(t, s)
	waitParked(t, c)

	if a, p := activeCount(s); a != 0 || p != 1 {
		t.Fatalf("while parked: active=%d parked=%d, want 0 and 1", a, p)
	}

	// Sending a slow request wakes the parked connection, moves it back to sh.active, and SetDue cancels it.
	cl.send("GET /slow HTTP/1.1\r\nHost: x\r\n\r\n")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("woken connection did not enter /slow")
	}
	if a, p := activeCount(s); a != 1 || p != 0 {
		t.Fatalf("while serving after wake: active=%d parked=%d, want 1 and 0", a, p)
	}
	select {
	case err := <-timedOut:
		if err != context.DeadlineExceeded {
			t.Fatalf("deadline cause = %v, want DeadlineExceeded", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SetDue did not expire woken connection")
	}
	if rp := cl.read(); rp.status != 503 {
		t.Fatalf("slow response status = %d, want 503", rp.status)
	}
}

func TestShardedActiveAndParkedTransitionsAreRaceFreeUnderExpireDue(t *testing.T) {
	s := New(handlerFunc(func(*Exchange) {}), Options{})
	const n = 256
	conns := make([]*conn, n)
	for i := range conns {
		c := &conn{srv: s}
		if !s.add(c) {
			t.Fatal("add failed")
		}
		conns[i] = c
	}
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for round := 0; round < 200; round++ {
			for i, c := range conns {
				s.setParked(c, (i+round)%2 == 0)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for round := 0; round < 200; round++ {
			s.expireDue(uint32(round + 1))
		}
	}()
	go func() {
		defer wg.Done()
		for round := 0; round < 50; round++ {
			c := &conn{srv: s}
			if s.add(c) {
				s.setParked(c, true)
				s.setParked(c, false)
				s.remove(c)
			}
		}
	}()
	wg.Wait()
	for _, c := range conns {
		s.remove(c)
	}
	if a, p := activeCount(s); a != 0 || p != 0 || s.nconns.Load() != 0 {
		t.Fatalf("leftover connections: active=%d parked=%d nconns=%d", a, p, s.nconns.Load())
	}
}
