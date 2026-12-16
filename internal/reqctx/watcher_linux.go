//go:build linux

package reqctx

import (
	"errors"
	"sync"
	"sync/atomic"
	"syscall"
)

const (
	epollRDHUP  = 0x2000 // EPOLLRDHUP, absent from package syscall
	hangupMask  = epollRDHUP | syscall.EPOLLHUP | syscall.EPOLLERR
	wakeSlot    = -1 // Fd value of the event for the wake pipe
	initialSlot = 256
)

// Watcher owns one epoll instance and one goroutine blocked in epoll_wait; it reports read-side
// hangups (EPOLLRDHUP, EPOLLHUP, EPOLLERR) on watched descriptors without ever reading them, so
// the bytes of a pipelined next request stay in the socket (ADR 0016).
//
// Descriptors are registered for EPOLLRDHUP only, never EPOLLIN, so arriving data does not wake
// the goroutine. Each registration gets a slot with its own mutex so epoll_ctl syscalls, hangup
// delivery and persistent Arm/Disarm calls never contend on a global lock.
type Watcher struct {
	epfd  int
	wakeR int
	wakeW int

	// closeMu guards epfd against Watcher.Close closing it while a concurrent epoll_ctl runs.
	// Persistent Arm/Disarm never touch epfd and never take closeMu or mu.
	closeMu sync.RWMutex
	closed  atomic.Bool

	mu    sync.Mutex
	slots []*slot
	free  []int

	wg sync.WaitGroup
}

// WatchHandle is a persistent per-connection registration on a Watcher. Register adds the
// connection's descriptor to epoll once; each request then calls Arm and Disarm with zero
// syscalls and zero global locks; Close removes the descriptor once before the socket closes.
type WatchHandle struct {
	s   *slot
	gen uint32
}

// slot is one registration. ctl is built once with the slot so rc.Control costs no allocation.
type slot struct {
	w   *Watcher
	idx int
	ctl func(fd uintptr)
	ev  syscall.EpollEvent
	err error

	mu       sync.Mutex
	gen      uint32
	active   bool
	inEpoll  bool
	hung     bool
	armed    bool
	fd       int
	onHangup func()
}

// NewWatcher creates the epoll instance and starts its goroutine.
func NewWatcher() (*Watcher, error) {
	epfd, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		return nil, err
	}
	var p [2]int
	if err := syscall.Pipe2(p[:], syscall.O_NONBLOCK|syscall.O_CLOEXEC); err != nil {
		syscall.Close(epfd)
		return nil, err
	}
	w := &Watcher{epfd: epfd, wakeR: p[0], wakeW: p[1]}
	ev := syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: wakeSlot}
	if err := syscall.EpollCtl(epfd, syscall.EPOLL_CTL_ADD, w.wakeR, &ev); err != nil {
		syscall.Close(epfd)
		syscall.Close(p[0])
		syscall.Close(p[1])
		return nil, err
	}
	w.slots = make([]*slot, 0, initialSlot)
	w.free = make([]int, 0, initialSlot)
	w.wg.Add(1)
	go w.loop()
	return w, nil
}

func (w *Watcher) allocSlot() (*slot, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed.Load() {
		return nil, errors.New("reqctx: watcher closed")
	}
	if n := len(w.free); n > 0 {
		s := w.slots[w.free[n-1]]
		w.free = w.free[:n-1]
		return s, nil
	}
	s := &slot{w: w, idx: len(w.slots)}
	s.ctl = func(fd uintptr) {
		s.fd = int(fd)
		s.err = syscall.EpollCtl(s.w.epfd, syscall.EPOLL_CTL_ADD, s.fd, &s.ev)
	}
	w.slots = append(w.slots, s)
	return s, nil
}

func (w *Watcher) freeSlot(idx int) {
	w.mu.Lock()
	if !w.closed.Load() {
		w.free = append(w.free, idx)
	}
	w.mu.Unlock()
}

func (w *Watcher) slotAt(idx int) *slot {
	w.mu.Lock()
	var s *slot
	if idx >= 0 && idx < len(w.slots) {
		s = w.slots[idx]
	}
	w.mu.Unlock()
	return s
}

// Register adds the descriptor behind rc to epoll once for the lifetime of the connection and
// returns a WatchHandle whose Arm and Disarm cost zero syscalls and zero global locks. Close must
// be called on the handle before the descriptor is closed.
func (w *Watcher) Register(rc syscall.RawConn) (WatchHandle, error) {
	s, gen, err := w.register(rc, nil, false)
	if err != nil {
		return WatchHandle{}, err
	}
	return WatchHandle{s: s, gen: gen}, nil
}

func (w *Watcher) register(rc syscall.RawConn, onHangup func(), arm bool) (*slot, uint32, error) {
	w.closeMu.RLock()
	if w.closed.Load() {
		w.closeMu.RUnlock()
		return nil, 0, errors.New("reqctx: watcher closed")
	}
	s, err := w.allocSlot()
	if err != nil {
		w.closeMu.RUnlock()
		return nil, 0, err
	}
	s.mu.Lock()
	gen := s.gen
	s.ev = syscall.EpollEvent{Events: epollRDHUP, Fd: int32(s.idx), Pad: int32(gen)}
	s.err = nil
	s.fd = -1
	s.hung = false
	s.active = true
	s.inEpoll = true
	if arm {
		if onHangup == nil {
			onHangup = noop
		}
		s.onHangup = onHangup
		s.armed = true
	} else {
		s.onHangup = nil
		s.armed = false
	}
	ctlErr := rc.Control(s.ctl)
	epErr := s.err
	if ctlErr != nil || epErr != nil {
		s.active = false
		s.inEpoll = false
		s.armed = false
		s.onHangup = nil
		s.gen++
		s.mu.Unlock()
		w.closeMu.RUnlock()
		w.freeSlot(s.idx)
		if ctlErr != nil {
			return nil, 0, ctlErr
		}
		return nil, 0, epErr
	}
	s.mu.Unlock()
	w.closeMu.RUnlock()
	return s, gen, nil
}

// Arm installs onHangup on this persistent registration with zero syscalls and zero global locks.
// If the peer already hung up before Arm ran, Arm returns true and does not invoke onHangup, so
// the caller can cancel the request context directly without re-entering any lock.
func (h WatchHandle) Arm(onHangup func()) (alreadyHung bool) {
	s := h.s
	if s == nil {
		return false
	}
	s.mu.Lock()
	if !s.active || s.gen != h.gen {
		s.mu.Unlock()
		return false
	}
	if s.hung {
		s.mu.Unlock()
		return true
	}
	if onHangup == nil {
		onHangup = noop
	}
	s.onHangup = onHangup
	s.armed = true
	s.mu.Unlock()
	return false
}

// Disarm clears the active request callback without removing the descriptor from epoll. When it
// returns, onHangup is not running and will not run.
func (h WatchHandle) Disarm() {
	s := h.s
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.active && s.gen == h.gen {
		s.armed = false
		s.onHangup = nil
	}
	s.mu.Unlock()
}

// Close removes the persistent registration from epoll and frees its slot. It is idempotent and
// must be called before the socket descriptor is closed.
func (h WatchHandle) Close() {
	s := h.s
	if s == nil {
		return
	}
	s.w.unwatchSlot(s, h.gen)
}

func (w *Watcher) unwatchSlot(s *slot, gen uint32) {
	w.closeMu.RLock()
	s.mu.Lock()
	if !s.active || s.gen != gen {
		s.mu.Unlock()
		w.closeMu.RUnlock()
		return
	}
	s.armed = false
	s.onHangup = nil
	if s.inEpoll && !w.closed.Load() {
		syscall.EpollCtl(w.epfd, syscall.EPOLL_CTL_DEL, s.fd, nil)
	}
	s.inEpoll = false
	s.active = false
	s.hung = false
	s.gen++
	idx := s.idx
	s.mu.Unlock()
	w.closeMu.RUnlock()
	w.freeSlot(idx)
}

// Watch registers the descriptor behind rc and calls onHangup at most once, from the watcher
// goroutine, if the peer hangs up while registered. onHangup runs under the slot's lock so that
// it cannot run after Unwatch returns; it must not call Watch, Unwatch or Close. The returned id
// goes to Unwatch, which must be called before the descriptor is closed.
func (w *Watcher) Watch(rc syscall.RawConn, onHangup func()) (uint64, error) {
	s, gen, err := w.register(rc, onHangup, true)
	if err != nil {
		return 0, err
	}
	return uint64(gen)<<32 | uint64(s.idx), nil
}

// Unwatch removes the registration. A stale or repeated id is ignored. When it returns, onHangup
// is not running and will not run.
func (w *Watcher) Unwatch(id uint64) {
	idx, gen := int(uint32(id)), uint32(id>>32)
	if w.closed.Load() {
		return
	}
	s := w.slotAt(idx)
	if s == nil {
		return
	}
	w.unwatchSlot(s, gen)
}

// Close stops the goroutine and releases the epoll instance. Registrations are dropped silently.
func (w *Watcher) Close() error {
	if !w.closed.CompareAndSwap(false, true) {
		return nil
	}
	syscall.Write(w.wakeW, []byte{1})
	w.wg.Wait()
	// Wait for any in-flight epoll_ctl on other goroutines to finish before closing epfd.
	w.closeMu.Lock()
	syscall.Close(w.epfd)
	syscall.Close(w.wakeR)
	syscall.Close(w.wakeW)
	w.closeMu.Unlock()
	return nil
}

func (w *Watcher) loop() {
	defer w.wg.Done()
	var evs [128]syscall.EpollEvent
	for {
		n, err := syscall.EpollWait(w.epfd, evs[:], -1)
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			return
		}
		if w.closed.Load() {
			return
		}
		for i := 0; i < n; i++ {
			ev := &evs[i]
			if ev.Fd < 0 || ev.Events&hangupMask == 0 {
				continue
			}
			s := w.slotAt(int(ev.Fd))
			if s == nil {
				continue
			}
			s.mu.Lock()
			if !s.active || s.gen != uint32(ev.Pad) || s.hung {
				s.mu.Unlock()
				continue
			}
			// Level-triggered RDHUP would fire again at once: leave epoll, then deliver once if armed.
			if s.inEpoll {
				syscall.EpollCtl(w.epfd, syscall.EPOLL_CTL_DEL, s.fd, nil)
				s.inEpoll = false
			}
			s.hung = true
			if s.armed && s.onHangup != nil {
				f := s.onHangup
				s.armed = false
				s.onHangup = nil
				f()
			}
			s.mu.Unlock()
		}
	}
}

func noop() {}
