package bites

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/nevindra/bites/internal/engine"
)

// ErrServerClosed is what Serve and ListenAndServe return for an app that has already stopped.
var ErrServerClosed = engine.ErrServerClosed

// ListenAndServe runs the app on the TCP address addr until ctx is done (ADR 0029, ADR 0079):
// Check, then it binds addr, then the Components given to Manage are migrated, checked and run,
// in the order given, while the listener answers only the health paths and a 503 with Retry-After until the last has started (ADR 0079). Once ctx is done it fails readiness, waits Options.ShutdownDelay,
// stops accepting, drains the requests in flight within Options.ShutdownGrace, and stops the
// Components in reverse. It installs no signal handler: main passes the context of
// signal.NotifyContext.
//
//	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
//	defer stop()
//	if err := app.ListenAndServe(ctx, ":8080"); err != nil {
//		log.Fatal(err)
//	}
//
// It returns nil after a clean drain; the RegistrationErrors of Check, before anything is
// started; the error of listening (an address in use), before any Component starts; the error of
// a Component that failed to start or whose Run failed, naming it; and an error wrapping
// context.DeadlineExceeded when the drain ran out of grace. opts are TLS and ProxyProtocol. A nil
// ctx panics.
func (a *App) ListenAndServe(ctx context.Context, addr string, opts ...ListenOption) error {
	where := callerWhere()
	lc := listenOptions("ListenAndServe", where, opts)
	if ctx == nil {
		panic(&RegistrationError{msg: "ListenAndServe: the context is nil: give the context whose end stops the app, the one signal.NotifyContext returns for os.Interrupt and syscall.SIGTERM\n\tregistered at " + where})
	}
	if err := a.Check(); err != nil {
		return err
	}
	px := a.proxyFor("ListenAndServe", false, lc.proxy, where)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err // nothing has started: an address in use stops the app before any Component runs
	}
	return a.serveCtx(ctx, ln, lc.tls, px)
}

// Serve is ListenAndServe on a listener the caller made: a Unix socket from ListenUnix, a
// socket systemd passed, an in-memory listener (ADR 0027). It may be called for several listeners
// with one ctx, each on its own goroutine, plain and TLS, TCP and Unix together (ADR 0068): the
// Components start before the first serves, the end of ctx drains them all, and the Components
// stop after the last has drained. Each logs the address it serves on as it starts. It returns
// what ListenAndServe returns, and ErrServerClosed for an app that has already stopped; ln is
// closed when it returns.
func (a *App) Serve(ctx context.Context, ln net.Listener, opts ...ListenOption) error {
	where := callerWhere()
	lc := listenOptions("Serve", where, opts)
	if ctx == nil {
		panic(&RegistrationError{msg: "Serve: the context is nil: give the context whose end stops the app, the one signal.NotifyContext returns for os.Interrupt and syscall.SIGTERM\n\tregistered at " + where})
	}
	if err := a.Check(); err != nil {
		ln.Close()
		return err
	}
	px := a.proxyFor("Serve", isUnix(ln), lc.proxy, where)
	return a.serveCtx(ctx, ln, lc.tls, px)
}

// serveCtx serves ln until ctx is done, then drains the app.
func (a *App) serveCtx(ctx context.Context, ln net.Listener, cfg *tls.Config, px *engine.ProxyProtocol) error {
	select {
	case <-a.stopped:
		ln.Close()
		return ErrServerClosed
	default:
	}
	srv := a.start()
	a.logListener(ln, cfg != nil, px != nil)
	stop := context.AfterFunc(ctx, func() {
		a.log.Info("bites: the context of Serve ended: shutting down", "grace", a.grace, "cause", context.Cause(ctx))
		a.drain(ctx)
	})
	defer stop()
	// The Components start while the listener already serves: only the health paths are answered
	// until the last has started (ADR 0079). A start that fails closes the server, and its error is
	// what Serve returns.
	var failed atomic.Pointer[error]
	started := make(chan struct{})
	if a.starting.Load() {
		a.logStartingServe()
	}
	go func() {
		defer close(started)
		if err := a.beginComponents(); err != nil && err != ErrServerClosed {
			failed.Store(&err)
			a.stopMu.Lock()
			if a.stopErr == nil {
				a.stopErr = err
			}
			a.stopMu.Unlock()
			srv.Close()
			a.markStopped()
		}
	}()
	err := srv.ServeWith(ln, cfg, px)
	if errors.Is(err, engine.ErrServerClosed) {
		<-started
		if e := failed.Load(); e != nil {
			return *e
		}
		a.waitStopped()
		<-a.stopped
		return a.stopResult()
	}
	// The listener failed while the app served: the app is stopped, its other listeners drained.
	a.stopNow(err)
	<-started
	<-a.stopped
	return err
}

// logStartingServe says at start that the health paths are answered while the Components start.
func (a *App) logStartingServe() {
	if a.health.on {
		a.log.Info("bites: serving the health paths while the Components start: every other request is a 503 with Retry-After until the last has started", "live", a.health.live, "ready", a.health.ready)
		return
	}
	a.log.Info("bites: answering 503 with Retry-After to every request while the Components start (Options.Health is Off, so no probe is answered)")
}

// stopResult is what every Serve returns once the app has stopped: nil after a clean drain, else
// the error that stopped it or that the drain ended with.
func (a *App) stopResult() error {
	a.stopMu.Lock()
	defer a.stopMu.Unlock()
	return a.stopErr
}

// drain is the end of the context of Serve: Shutdown within ShutdownGrace, once. Its error, if
// any, is what every Serve returns.
func (a *App) drain(ctx context.Context) {
	a.stopMu.Lock()
	if a.stopping {
		a.stopMu.Unlock()
		return
	}
	a.stopping = true
	a.stopMu.Unlock()
	gctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.grace)
	defer cancel()
	if err := a.shutdown(gctx); err != nil {
		a.stopMu.Lock()
		if a.stopErr == nil {
			a.stopErr = fmt.Errorf("bites: shutting down within the grace period of %v: %w", a.grace, err)
		}
		a.stopMu.Unlock()
	}
}

// stopNow stops the app for a failure that is not the end of a context: a Component whose Run
// failed, a listener that failed. err is what every Serve returns; the drain runs as for a
// context, within ShutdownGrace.
func (a *App) stopNow(err error) {
	a.stopMu.Lock()
	if a.stopErr == nil {
		a.stopErr = err
	}
	a.stopMu.Unlock()
	go a.drain(context.Background())
}

// bind freezes the app, logs the listener, and runs the Components' start (ADR 0079) if no other
// Serve has: no connection is accepted until every one has started. When a start failed the
// listener is closed and the error returned; when the app stopped first the listener is closed and
// ErrServerClosed returned once the Components have stopped.
func (a *App) bind(ln net.Listener, tls, proxy bool) (*engine.Server, error) {
	srv := a.start()
	a.logListener(ln, tls, proxy)
	if err := a.beginComponents(); err != nil {
		ln.Close()
		if err == ErrServerClosed {
			a.waitStopped()
			<-a.stopped
		}
		return nil, err
	}
	return srv, nil
}

// serveOn accepts on ln until the server closes, then waits for the drain to end: the requests
// and the Components' stops are over before Serve returns (ADR 0029, ADR 0079).
func (a *App) serveOn(srv *engine.Server, ln net.Listener, cfg *tls.Config, px *engine.ProxyProtocol) error {
	err := srv.ServeWith(ln, cfg, px)
	if errors.Is(err, engine.ErrServerClosed) {
		a.waitStopped()
		<-a.stopped
		return ErrServerClosed
	}
	return err
}

// shutdown stops accepting, closes idle connections and waits for requests in flight; when ctx
// ends first the rest are closed and their contexts cancelled (ADR 0029). Readiness fails from
// the moment it is called; with ShutdownDelay it first keeps serving for the delay, the listener
// open (ADR 0052). The Components' BeforeShutdown run first, in reverse order, and after the drain
// their stops in reverse order, with ctx. It returns the errors of all of them joined with the
// server's. Serve and bitetest call it; nothing else does.
func (a *App) shutdown(ctx context.Context) error {
	a.health.draining.Store(true)
	a.mu.Lock()
	srv := a.srv
	a.mu.Unlock()
	errs := []error{a.beforeShutdown(ctx)}
	if srv != nil {
		if a.health.delay > 0 {
			srv.RetireConnections()
			a.waitDelay(ctx)
		}
		a.drains.drain() // the requests still waiting for a slot are sent away to retry elsewhere, after the delay that serves them
		errs = append(errs, srv.Shutdown(ctx))
	}
	errs = append(errs, a.stopServices(ctx))
	a.markStopped()
	return joinErrors(errs...)
}

// close stops accepting and closes every connection at once. A shutdown delay in progress ends.
// The Components are stopped with a context that is already done and no BeforeShutdown is called
// (ADR 0079); close returns after their stops have returned or been abandoned.
func (a *App) close() error {
	a.health.closeDelay()
	a.mu.Lock()
	srv := a.srv
	a.mu.Unlock()
	if srv == nil {
		a.markStopped()
		return nil
	}
	if len(a.life.services) == 0 {
		err := srv.Close()
		a.markStopped()
		return err
	}
	a.life.markClosed()
	wctx, cancel := context.WithTimeout(context.Background(), a.life.wait())
	a.life.waitStart(wctx)
	cancel()
	err := srv.Close()
	a.life.beforeOnce.Do(func() {})
	ctx, done := context.WithCancelCause(context.Background())
	done(ErrServerClosed)
	err = joinErrors(err, a.stopServices(ctx))
	a.markStopped()
	return err
}

// markStopped closes a.stopped once, when the drain or close has returned.
func (a *App) markStopped() { a.stopOnce.Do(func() { close(a.stopped) }) }

// ListenOption is a setting of one listener of ListenAndServe or Serve: TLS, ProxyProtocol.
type ListenOption func(*listenConfig)

type listenConfig struct {
	proxy bool
	tls   *tls.Config
	nTLS  int
}

// listenOptions applies opts, refusing a nil one and TLS given twice.
func listenOptions(fn, where string, opts []ListenOption) listenConfig {
	var lc listenConfig
	for i, o := range opts {
		if o == nil {
			panic(&RegistrationError{msg: fmt.Sprintf("%s: listen option %d is nil\n\tregistered at %s", fn, i+1, where)})
		}
		o(&lc)
	}
	if lc.nTLS > 1 {
		panic(&RegistrationError{msg: fn + ": TLS is given twice: give one *tls.Config\n\tregistered at " + where})
	}
	return lc
}

// TLS serves the listener over TLS with cfg (ADR 0017): each connection handshakes on its own
// goroutine within Limits.HandshakeTimeout before its first request, and only HTTP/1.1 is
// negotiated for traffic. cfg is refused with a panic here, before anything is served, when it is
// nil, has no certificate source (Certificates, GetCertificate or GetConfigForClient), offers an
// application protocol other than "http/1.1" and "acme-tls/1" in NextProtos (h2 above all: the
// engine would speak HTTP/1 to a client that agreed to h2), offers "acme-tls/1" with only static
// Certificates, or verifies client certificates (ClientAuth) with no ClientCAs (ADR 0066). A
// tls-alpn-01 challenge on "acme-tls/1" is answered by the handshake and its connection closed.
// Loading certificate files is the caller's: LoadCerts makes a Certs that reloads them while
// serving (ADR 0067).
func TLS(cfg *tls.Config) ListenOption {
	checkTLS("TLS", cfg, callerWhere())
	return func(lc *listenConfig) { lc.tls = cfg; lc.nTLS++ }
}

// ListenUnix returns a Unix socket listening at path, its file made with the permission bits
// perm, for Serve (ADR 0068): a proxy on the same machine (nginx, a sidecar) reaches the app
// without a TCP port. 0o660 lets the group of the process connect; connecting needs write
// permission. The file is removed when the listener closes. A file left at path by a process that
// is gone (a socket nothing answers on) is removed first; anything else at path, a socket another
// process listens on or a file that is not a socket, is an error and is left alone. A perm of zero
// or with bits beyond 0o777 panics.
//
// A Unix connection has no peer address: Request.RemoteAddr is the zero netip.AddrPort, and its
// peer is a trusted proxy only with TrustedProxies.UnixSockets.
func ListenUnix(path string, perm fs.FileMode) (net.Listener, error) {
	if perm == 0 || perm&^0o777 != 0 {
		panic(&RegistrationError{msg: fmt.Sprintf("ListenUnix: the permission %v is not a set of permission bits: give the bits of the socket file, such as 0o660 for the owner and its group, which is who may connect\n\tregistered at %s", perm, callerWhere())})
	}
	if err := removeStaleSocket(path); err != nil {
		return nil, err
	}
	// Bind inside a private 0700 temp directory, set perm, then atomically hard-link into place so
	// no local user can connect before Chmod takes effect and an existing non-socket file at path
	// is never overwritten (important with TrustedProxies.UnixSockets).
	dir := filepath.Dir(path)
	if len(dir)+16 < 104 {
		if tmpDir, err := os.MkdirTemp(dir, ".bs*"); err == nil {
			tmpPath := filepath.Join(tmpDir, "s")
			if ul, err := net.Listen("unix", tmpPath); err == nil {
				if err := os.Chmod(tmpPath, perm); err != nil {
					ul.Close()
					os.RemoveAll(tmpDir)
					return nil, err
				}
				if u, ok := ul.(*net.UnixListener); ok {
					u.SetUnlinkOnClose(false)
				}
				linkErr := os.Link(tmpPath, path)
				os.Remove(tmpPath)
				os.Remove(tmpDir)
				if linkErr == nil {
					return &unixListener{Listener: ul, addr: &net.UnixAddr{Name: path, Net: "unix"}}, nil
				}
				ul.Close()
				if errors.Is(linkErr, os.ErrExist) {
					return nil, linkErr
				}
			} else {
				os.RemoveAll(tmpDir)
			}
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, perm); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// unixListener wraps a UnixListener renamed from a private directory, reporting its final path
// and unlinking that path once on Close.
type unixListener struct {
	net.Listener
	addr *net.UnixAddr
	once sync.Once
}

func (u *unixListener) Addr() net.Addr { return u.addr }

func (u *unixListener) Close() error {
	err := u.Listener.Close()
	u.once.Do(func() { os.Remove(u.addr.Name) })
	return err
}
