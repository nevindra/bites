package engine

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/reqctx"
)

// The default handler deadline (Limits.HandlerTimeout, design review 2026-12-06 item 35) is held
// here and not by a runtime timer of each request: a timer armed and stopped on every request cost
// 7% of the requests a second of the reference workload over TCP (bench/result/handler-timeout.md).
//
// A request with a deadline stores, in its context, the millisecond it is due at, counted from
// the Server's start on its clock (SetDue): one read of the monotonic clock, no timer, no lock and
// no shared write. One watchdog a Server, a timer on the same clock, is armed for the earliest due
// time of the requests in flight. When it fires it walks the connections, cancels the context of
// each request past its due time with context.DeadlineExceeded, and arms itself again for the
// earliest of the rest, or stops when there is none. A request writes to the watchdog only when it
// is due before the watchdog's next wake or finds it stopped, which in a steady load of one
// deadline is at most once a wake: every request is due after the ones before it.
//
// A deadline never fires early: the due millisecond is rounded up. It fires on time when it is
// alone, and late by at most Options.DueTick when it passes within DueTick of the watchdog's last
// wake, since the watchdog wakes at most once a DueTick: a walk of every connection for each of a
// burst of deadlines would be a cost the clients set.

const (
	// DueMaxMillis is the longest deadline SetDue takes, in milliseconds: a difference of due
	// times is read in 31 bits, so a time further away than half of that range would read as past.
	DueMaxMillis = 1 << 29
	// dueChunk is how many connections the watchdog looks at under s.mu before it lets go of it,
	// so an accept or a close never waits behind a walk of every connection.
	dueChunk = 256
)

// watchdog is a Server's timer of deadlines. Its fields other than next and armed are under mu,
// which is held only for a few loads and stores, never for a walk, so a request that arms the
// watchdog never waits behind one.
type watchdog struct {
	mu    sync.Mutex
	walk  sync.Mutex    // one walk at a time (expireDue's cursor, Server.dueAt, is one)
	next  atomic.Uint32 // the millisecond of the next wake, while armed
	armed atomic.Bool   // a wake is pending, and no wake has begun since it was set
	// last is when the last wake was, since the Server's start, in whole milliseconds. It is not
	// cut to 31 bits as a due time is: a Server quiet for more than half of that range (12 days)
	// would read the old wake as one still to come, and every deadline after it would wait for it.
	last  time.Duration
	woke  bool        // last is set
	timer clock.Timer // the one timer, re-armed in place
	fire  func()
}

// dueBefore reports whether due time a comes before b, read in 31 bits.
func dueBefore(a, b uint32) bool { return (a-b)&reqctx.DueMask >= 1<<30 }

// dueNow is the millisecond the Server's clock is at, counted from its start: rounded down, or up
// when up is true.
func (s *Server) dueNow(up bool) uint32 {
	d := clock.Since(s.o.Clock, s.epoch)
	if up {
		d += time.Millisecond - 1
	}
	return uint32(d/time.Millisecond) & reqctx.DueMask
}

// SetDue gives this request a deadline ms milliseconds from now, ms at most DueMaxMillis: once it
// has passed, the watchdog cancels the request's context with context.DeadlineExceeded. EndDue,
// called when what the deadline bounds has returned, ends it.
func (ex *Exchange) SetDue(ms uint32) {
	s := ex.c.srv
	due := (s.dueNow(true) + ms) & reqctx.DueMask
	if due == 0 {
		due = 1 // 0 is no deadline: a millisecond later, never earlier
	}
	ex.ctx.SetDue(due)
	// The store above comes before these loads, and a wake stores armed false before it walks,
	// so either this request sees the watchdog stopped or due after it, and arms it for this due
	// time, or that walk sees this request and arms it for the earliest due time it saw.
	if !s.wd.armed.Load() || dueBefore(due, s.wd.next.Load()) {
		s.dueArm(due)
	}
}

// EndDue ends the deadline SetDue gave, and reports whether it had passed first, then how long
// ago it passed, to the millisecond.
func (ex *Exchange) EndDue() (late bool, ago time.Duration) {
	w := ex.ctx.EndDue()
	if w&reqctx.DueFired == 0 {
		return false, 0
	}
	s := ex.c.srv
	ms := (s.dueNow(false) - w) & reqctx.DueMask
	return true, time.Duration(ms) * time.Millisecond
}

// SetExternalDeadline records a deadline held by an external timer (bites.Timeout) on this
// request's context so ctx.Deadline() reports it without allocating.
func (ex *Exchange) SetExternalDeadline(d time.Duration) {
	s := ex.c.srv
	if ms := (d + time.Millisecond - 1) / time.Millisecond; ms > 0 && ms <= DueMaxMillis {
		due := (s.dueNow(true) + uint32(ms)) & reqctx.DueMask
		if due == 0 {
			due = 1
		}
		ex.ctx.SetExternalDue(due)
		return
	}
	ex.ctx.SetDeadline(time.Now().Add(d))
}

// ClearExternalDeadline removes the deadline recorded by SetExternalDeadline.
func (ex *Exchange) ClearExternalDeadline() { ex.ctx.ClearExternalDue() }

// dueArm arms the watchdog for due, when it is stopped or due to wake later.
func (s *Server) dueArm(due uint32) {
	s.wd.mu.Lock()
	defer s.wd.mu.Unlock()
	if s.wd.armed.Load() && !dueBefore(due, s.wd.next.Load()) {
		return
	}
	s.dueSchedule(due)
}

// dueSchedule sets the next wake at due, or DueTick after the last wake when that is later.
// s.wd.mu is held.
func (s *Server) dueSchedule(due uint32) {
	e := clock.Since(s.o.Clock, s.epoch)
	if s.wd.woke {
		if at := s.wd.last + time.Duration(s.dueGap)*time.Millisecond; e < at {
			if spaced := uint32(at/time.Millisecond) & reqctx.DueMask; dueBefore(due, spaced) {
				due = spaced
			}
		}
	}
	s.wd.next.Store(due)
	s.wd.armed.Store(true)
	var d time.Duration // zero for a due time already past
	if now := uint32(e/time.Millisecond) & reqctx.DueMask; dueBefore(now, due) {
		d = time.Duration((due-now)&reqctx.DueMask)*time.Millisecond - e%time.Millisecond
	}
	// A timer that could not be stopped is running its wake, which walks: one walk too many, never
	// one too few.
	if r, ok := s.wd.timer.(clock.Resetter); ok {
		r.Stop()
		r.Reset(d)
		return
	}
	s.wd.timer = s.o.Clock.AfterFunc(d, s.wd.fire)
}

// dueWake is the watchdog's timer callback: it walks, then arms the watchdog for the earliest due
// time it saw, unless a request armed it for an earlier one meanwhile.
func (s *Server) dueWake() {
	s.wd.walk.Lock()
	defer s.wd.walk.Unlock()
	s.wd.mu.Lock()
	s.wd.armed.Store(false)
	at := clock.Since(s.o.Clock, s.epoch).Truncate(time.Millisecond)
	now := uint32(at/time.Millisecond) & reqctx.DueMask
	s.wd.last, s.wd.woke = at, true
	s.wd.mu.Unlock()
	next, ok := s.expireDue(now)
	if !ok {
		return
	}
	s.dueArm(next)
}

// dueStop stops the watchdog's timer, once the Server has no connection left.
func (s *Server) dueStop() {
	s.wd.mu.Lock()
	defer s.wd.mu.Unlock()
	if s.wd.timer != nil {
		s.wd.timer.Stop()
	}
	s.wd.armed.Store(false)
}

// expireDue walks only the active HTTP connections of each shard, dueChunk at a time (skipping
// parked idle connections and WebSockets), cancels each request whose deadline is at or before
// now, and returns the earliest due time of the rest, ok false when there is none.
func (s *Server) expireDue(now uint32) (next uint32, ok bool) {
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		c := sh.active
		for c != nil {
			for k := 0; c != nil && k < dueChunk; k++ {
				if st := c.state.Load(); st != stIdle && st != stClosing && st != stWS {
					if x := c.cur.Load(); x != nil {
						if due := x.Expire(now); due != 0 && (!ok || dueBefore(due, next)) {
							next, ok = due, true
						}
					}
				}
				c = c.next
			}
			if c == nil {
				break
			}
			sh.dueAt = c
			sh.mu.Unlock()
			sh.mu.Lock()
			c = sh.dueAt // remove or setParked moves it on when it takes that connection out
		}
		sh.dueAt = nil
		sh.mu.Unlock()
	}
	return next, ok
}
