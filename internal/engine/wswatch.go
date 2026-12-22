package engine

import "github.com/nevindra/bites/internal/reqctx"

// Watching for the client while OnMessage runs (ADR 0016, ADR 0035). The handler runs on the
// goroutine that reads the connection, so nothing reads while it does and a client that leaves
// would be noticed only when it returns. The watch is the one a request's context has: the engine's
// epoll watcher, told of a hangup without reading a byte, or an in-memory connection's PeerClosed.
// It is armed by the first look at the socket's context while the handler runs, and from then on
// when a message begins, because a context derived from the socket's earlier waits on its Done
// channel and asks for nothing. It ends when the handler returns, and a socket that parks keeps
// neither the registration nor the state, so an idle one holds what it held before. Where there is
// no watcher (a platform without epoll) the context ends with the socket, as it always does.

// Done is the Done of the socket's context, watching for the client if OnMessage is running.
func (w *WS) Done() <-chan struct{} {
	d := w.ctx.Done() // made first, so a message that begins now sees that somebody waits
	w.watchPeer()
	return d
}

// Err is the Err of the socket's context, watching for the client if OnMessage is running.
func (w *WS) Err() error {
	w.watchPeer()
	return w.ctx.Err()
}

// watchPeer arms the watch while a handler runs. inHandler is read again under the state's lock,
// which disarm takes after the handler has returned: so a watch asked for from another goroutine
// is either seen by that disarm or not armed.
func (w *WS) watchPeer() {
	if w.inHandler.Load() == 0 || w.ctx.gone.Load() {
		return
	}
	c := w.c
	st := c.w.Load()
	if st == nil {
		st = new(watchState)
		if !c.w.CompareAndSwap(nil, st) {
			if st = c.w.Load(); st == nil {
				return // the socket parked meanwhile: no handler runs
			}
		}
	}
	st.mu.Lock()
	hung := !st.armed && w.inHandler.Load() != 0 && !w.ctx.gone.Load() && c.w.Load() == st && c.armSocket(st, w)
	st.mu.Unlock()
	if hung {
		w.ctx.Cancel(reqctx.ErrClientGone)
	}
}

// armSocket arms st for w and reports whether the client has already gone. The caller holds st.mu.
func (c *conn) armSocket(st *watchState, w *WS) (hung bool) {
	raw := c.raw()
	if pc, ok := raw.(peerCloser); ok {
		stop, peer := make(chan struct{}), pc.PeerClosed()
		st.mode, st.stop, st.armed = modeMem, stop, true
		go func() {
			select {
			case <-peer:
				w.ctx.Cancel(reqctx.ErrClientGone)
			case <-stop:
			}
		}()
		return false
	}
	if !st.registered {
		sk, ok := socketOf(raw)
		if !ok || c.srv.forceFallback {
			return false
		}
		ew := c.srv.getWatcher()
		if ew == nil {
			return false
		}
		rc, err := sk.SyscallConn()
		if err != nil {
			return false
		}
		h, err := ew.Register(rc)
		if err != nil {
			return false
		}
		st.handle, st.registered = h, true
	}
	if st.hangup == nil {
		st.hangup = c.onHangup
	}
	st.mode, st.armed = modeEpoll, true
	return st.handle.Arm(st.hangup)
}

// endWatch takes the socket's connection off the watcher before a goroutine that does not own it
// closes it, while a handler may be running. The context is ended first, which watchPeer reads
// under the state's lock, so nothing registers the connection again.
func (w *WS) endWatch() {
	w.ctx.Cancel(ErrWSClosed)
	w.c.closeWatch()
}

// dropWatch gives back what the watch of a request or of a message holds. Only the goroutine that
// owns the connection calls it, with no handler running.
func (c *conn) dropWatch() {
	c.closeWatch()
	c.w.Store(nil)
}

// waited reports whether somebody has asked for the context's Done channel.
func (c *WSContext) waited() bool {
	c.mu.Lock()
	v := c.done != nil
	c.mu.Unlock()
	return v
}
