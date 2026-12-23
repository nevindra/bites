package bites

import (
	"context"
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/reqctx"
)

// ErrServerClosed is what Serve and ListenAndServe return for an app that has already stopped.
var ErrServerClosed = engine.ErrServerClosed

// ListenAndServe runs the app on the TCP address addr until ctx is done (ADR 0029, ADR 0079):
// Check, then it binds addr, then the Components given to Manage are migrated, checked and run,
// in the order given, while the listener answers only the health paths and a 503 with Retry-After until the last has started (ADR 0079). Once ctx is done it fails readiness, waits Options.ShutdownDelay,
// stops accepting, drains the requests in flight within Options.ShutdownGrace (each Service's
// Drain beside them), and stops the Components in reverse. It installs no signal handler: main passes the context of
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
		if ln != nil {
			ln.Close()
		}
		return err
	}
	if ln == nil {
		panic(&RegistrationError{msg: "Serve: the listener is nil: give the net.Listener that net.Listen or bites.ListenUnix returned, or use ListenAndServe with an address\n\tregistered at " + where})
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
		logAside(func() {
			a.log.Info("bites: the context of Serve ended: shutting down", "grace", a.grace, "cause", context.Cause(ctx))
		})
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

// logPatience is how long a line written on the way to the listener closing is waited for.
const logPatience = 100 * time.Millisecond

// logAside writes a line between the end of the context and the listener closing without letting a
// log whose reader has stopped (a full pipe, a blocked log driver) hold the drain: the write is
// waited for logPatience, so a log that works keeps its order, and then goes on by itself.
func logAside(write func()) {
	written := make(chan struct{})
	go func() {
		write()
		close(written)
	}()
	select {
	case <-written:
	case <-time.After(logPatience):
	}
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
	// The error is written before the app is marked stopped: every Serve waits for the mark and
	// then reads it.
	defer a.markStopped()
	if err := a.stopAll(gctx); err != nil {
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
// open (ADR 0052). The Components' BeforeShutdown run first, in reverse order, their Drains beside
// the drain, and after both their stops in reverse order, with ctx. It returns the errors of all of them joined with the
// server's. bitetest calls it; Serve goes through drain, which keeps the error for every Serve.
func (a *App) shutdown(ctx context.Context) error {
	defer a.markStopped()
	return a.stopAll(ctx)
}

// stopAll is what shutdown and drain do before the app is marked stopped.
func (a *App) stopAll(ctx context.Context) error {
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
	}
	a.startDrains(ctx) // beside the drain of the requests, so that neither spends the other's grace
	if srv != nil {
		errs = append(errs, srv.Shutdown(ctx))
	}
	errs = append(errs, a.stopServices(ctx))
	return joinErrors(errs...)
}

// close stops accepting and closes every connection at once. A shutdown delay in progress ends.
// The Components are stopped with a context that is already done and no BeforeShutdown or Drain is
// called (ADR 0079); a Drain already running has its context cancelled and is waited for. close
// returns after their stops have returned or been abandoned.
func (a *App) close() error {
	a.life.endDrains() // before the delay ends, so that the drain it releases calls none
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

// VerifiedChains is the client certificate of an mTLS connection, as crypto/tls verified it
// against the ClientCAs of the *tls.Config the app serves with (ADR 0066): one chain or more, each
// starting with the client's own certificate and ending at a CA of ClientCAs. It is nil on a plain
// connection, when the client sent no certificate (ClientAuth VerifyClientCertIfGiven), when the
// config asks for a certificate without verifying it (RequestClientCert, RequireAnyClientCert),
// and after the request was answered. Only verified certificates are ever returned, so a Provider
// that reads the client's identity from chains[0][0] reads one a CA vouched for.
//
// The chains belong to the connection and every request on it sees the same ones: they are not
// pooled and nothing else writes them, but they are shared, so read them and do not change them.
func (r Request) VerifiedChains() [][]*x509.Certificate {
	run := r.lock()
	if run == nil {
		return nil
	}
	var chains [][]*x509.Certificate
	if g := run.guard; g != nil {
		chains = g.chains
	} else {
		chains = run.ex.VerifiedChains()
	}
	run.mu.Unlock()
	return chains
}

// Certs is a server certificate that can be replaced while the app serves, without a restart and
// without dropping a connection (ADR 0067). Give its GetCertificate to the *tls.Config, with
// Certificates left empty:
//
//	certs, err := bites.LoadCerts("tls.crt", "tls.key")
//	app.ListenAndServe(ctx, ":443", bites.TLS(&tls.Config{GetCertificate: certs.GetCertificate}))
//
// and call Reload when the files change (on SIGHUP, or from a timer: bites installs no signal
// handler and watches no file). Every handshake reads the certificate in force with one atomic
// load, so handshakes running during a Reload finish with the old one and the next start with the
// new one; connections already open keep theirs. A Reload that fails (a file missing or half
// written, a key that does not match, a certificate already expired) returns its error and
// changes nothing: the certificate in force goes on serving.
//
// The zero Certs holds no certificate: Set gives it one, and GetCertificate fails every handshake
// until then. A Certs is safe for concurrent use.
type Certs struct {
	cur  atomic.Pointer[tls.Certificate]
	mu   sync.Mutex // serialises Reload and Set, so an older read is never put in force after a newer one
	cert string
	key  string
}

// LoadCerts reads a PEM certificate chain and its key, as tls.LoadX509KeyPair does, and returns a
// Certs holding it, or the error that stopped it. An empty path, as an unset environment variable
// gives, is an error that says which.
func LoadCerts(certFile, keyFile string) (*Certs, error) {
	missing := ""
	switch {
	case certFile == "" && keyFile == "":
		missing = "the certificate path and the key path are both empty"
	case certFile == "":
		missing = "the certificate path is empty"
	case keyFile == "":
		missing = "the key path is empty"
	}
	if missing != "" {
		return nil, fmt.Errorf("bites: LoadCerts(%q, %q): %s: give the two PEM files, and check the setting or environment variable each path is read from", certFile, keyFile, missing)
	}
	c := &Certs{cert: certFile, key: keyFile}
	if err := c.Reload(); err != nil {
		return nil, err
	}
	return c, nil
}

// ErrNoCertFiles is returned by Reload on a Certs that was not made by LoadCerts.
var ErrNoCertFiles = errors.New("bites: Certs has no files to reload; it was not made by LoadCerts")

// Reload reads the files LoadCerts was given again and puts the certificate in force. On any
// error it returns it and the certificate in force is unchanged.
func (c *Certs) Reload() error {
	if c.cert == "" {
		return ErrNoCertFiles
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cert, err := tls.LoadX509KeyPair(c.cert, c.key)
	if err != nil {
		return fmt.Errorf("bites: reloading %s and %s: %w (the certificate in force is unchanged)", c.cert, c.key, err)
	}
	return c.setLocked(cert)
}

// Set puts cert in force, for a certificate that comes from somewhere other than two files (a
// secret store). It is refused, and the certificate in force is unchanged, when cert has no
// certificate or no key, when its key is not the certificate's, or when it has expired.
func (c *Certs) Set(cert tls.Certificate) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.setLocked(cert)
}

func (c *Certs) setLocked(cert tls.Certificate) error {
	if len(cert.Certificate) == 0 || cert.PrivateKey == nil {
		return errors.New("bites: the certificate has no certificate or no private key (the certificate in force is unchanged)")
	}
	leaf := cert.Leaf
	if leaf == nil {
		var err error
		if leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			return fmt.Errorf("bites: the certificate does not parse: %w (the certificate in force is unchanged)", err)
		}
		cert.Leaf = leaf
	}
	if pub, ok := cert.PrivateKey.(interface{ Public() crypto.PublicKey }); ok {
		if eq, ok := pub.Public().(interface{ Equal(crypto.PublicKey) bool }); ok && !eq.Equal(leaf.PublicKey) {
			return errors.New("bites: the private key is not the certificate's (the certificate in force is unchanged)")
		}
	}
	if now := time.Now(); now.After(leaf.NotAfter) {
		return fmt.Errorf("bites: the certificate expired at %s (the certificate in force is unchanged)", leaf.NotAfter.UTC().Format(time.RFC3339))
	}
	c.cur.Store(&cert)
	return nil
}

// GetCertificate is the function a *tls.Config calls for each handshake: it returns the
// certificate in force.
func (c *Certs) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	if cert := c.cur.Load(); cert != nil {
		return cert, nil
	}
	return nil, errors.New("bites: Certs holds no certificate yet")
}

// Health is the liveness and readiness paths of Options.Health (ADR 0052). Both are answered
// before app middleware, so an auth middleware does not refuse a probe and a rate limiter does
// not count one; they are public, listed in the start-up log, left out of the API document and not
// observed (ADR 0051). GET and HEAD are answered; another method is a 405. The zero Health serves
// "/livez" and "/readyz".
//
//   - Live: 200 text/plain "ok" for as long as the app serves, the drain included.
//   - Ready: the same 200 while the app wants traffic; 503 problem+json while the Components start
//     ("the app is starting", naming the Component, with Retry-After 1), from the moment the drain
//     starts ("the app is shutting down") or while a Component's Ready returns false ("the app is
//     not ready").
//
// Readiness checks no dependency by itself: a readiness that pings the database takes every
// replica out of the balancer at once when the database blips. A Component that wants that anyway
// has a Ready method.
//
// New panics for a path that does not begin with a slash or has a wildcard, query or fragment, the
// same path for both, and Off with a path; a route at either path is refused by Check, naming
// both.
type Health struct {
	// Live is the liveness path: answered 200 for as long as the app serves, the drain included,
	// to say the process is not wedged. Empty is "/livez".
	Live string
	// Ready is the readiness path: answered 200 while the app serves and wants traffic. Empty is
	// "/readyz".
	Ready string
	// Off serves neither path, for an app whose orchestrator probes something else. False, the
	// zero value, serves both.
	Off bool
}

// health is the app's state for Options.Health and ShutdownDelay, and the Components' readiness.
type health struct {
	on          bool
	live, ready string
	where       string // where New was called

	delay      time.Duration
	delayWhere string // where ShutdownDelay was given; "" when it was not

	readiers []Readier   // the Components that say whether the app wants traffic, fixed by Check
	draining atomic.Bool // the drain has started

	mu         sync.Mutex
	delayDone  chan struct{} // closed when the delay is over, made by the first shutdown (mu)
	delayTimer clock.Timer   // stopped when Close ends the delay early (mu)
	delayOver  bool          // delayDone is closed (mu)
	closed     bool          // close was called (mu)
}

// withHealth is the option of Options.Health.
func withHealth(h Health, where string) option {
	return func(a *App) {
		fail := func(format string, args ...any) {
			panic(&RegistrationError{msg: "Options.Health: " + fmt.Sprintf(format, args...) + "\n\tregistered at " + where})
		}
		if h.Off {
			if h.Live != "" || h.Ready != "" {
				fail("Off is true and a path is given: Off serves neither path, so a path would mean nothing; give one or the other")
			}
			a.custom["health"] = true
			return
		}
		if h.Live != "" || h.Ready != "" {
			a.custom["health"] = true
		}
		if h.Live == "" {
			h.Live = "/livez"
		}
		if h.Ready == "" {
			h.Ready = "/readyz"
		}
		for _, f := range []struct{ name, path string }{{"Live", h.Live}, {"Ready", h.Ready}} {
			if !strings.HasPrefix(f.path, "/") || strings.ContainsAny(f.path, "{}?#") {
				fail("Health.%s is %q, which is not a path: it must start with a slash and have no wildcard, query or fragment", f.name, f.path)
			}
		}
		if h.Live == h.Ready {
			fail("Health.Live and Health.Ready are both %q: a probe could not tell liveness from readiness; give each its own path", h.Live)
		}
		a.health.on, a.health.live, a.health.ready, a.health.where = true, h.Live, h.Ready, where
	}
}

// withShutdownDelay is the option of Options.ShutdownDelay: the drain fails readiness and keeps
// serving, with the listener open, for d before it stops accepting (ADR 0052, ADR 0029). A
// balancer learns of a deploy late (kube-proxy and an ingress apply an endpoint's removal some
// seconds after it happens, an AWS target group after its interval times its threshold); a
// listener closed at once refuses the connections it still sends. The delay is bounded by half of
// what is left of the grace, so the drain still has time. It is measured on the app's clock. New
// panics for a negative delay.
func withShutdownDelay(d time.Duration, where string) option {
	return func(a *App) {
		if d < 0 {
			panic(&RegistrationError{msg: fmt.Sprintf("Options.ShutdownDelay: the delay is %v, which is not a delay: give zero for none, or a positive duration such as 5*time.Second\n\tregistered at %s", d, where)})
		}
		a.health.delay, a.health.delayWhere = d, where
	}
}

// wantsTraffic is whether every Component that says so wants traffic.
func (h *health) wantsTraffic() bool {
	for _, r := range h.readiers {
		if !r.Ready() {
			return false
		}
	}
	return true
}

// notReady is the names of the Components whose Ready answers false, in Manage order. It is
// read after Check, which fixes the Readiers, and reads each one's flag as /readyz does.
func (a *App) notReady() []string {
	a.mu.Lock()
	rs := a.health.readiers
	a.mu.Unlock()
	var names []string
	for _, r := range rs {
		if !r.Ready() {
			names = append(names, componentName(r))
		}
	}
	return names
}

// answerHealth answers a request for one of the paths of Options.Health, and reports whether it did.
// It runs before app middleware, and writes fixed bytes into the engine's buffer.
func (a *App) answerHealth(ex *engine.Exchange, method, path []byte) bool {
	h := &a.health
	var ready bool
	switch {
	case h.live != "" && len(path) == len(h.live) && string(path) == h.live:
	case h.ready != "" && len(path) == len(h.ready) && string(path) == h.ready:
		ready = true
	default:
		return false
	}
	if m := string(method); m != "GET" && m != "HEAD" {
		problem(ex, 405, "").Header("Allow", "GET, HEAD")
		return true
	}
	if ready {
		switch {
		case a.starting.Load():
			starting(problem(ex, 503, a.startingDetail()))
			return true
		case h.draining.Load():
			problem(ex, 503, "the app is shutting down")
			return true
		case !h.wantsTraffic():
			problem(ex, 503, "the app is not ready")
			return true
		}
	}
	r := ex.Respond(200)
	r.Header("Content-Type", "text/plain; charset=utf-8")
	b := r.Body()
	*b = append(*b, "ok"...)
	return true
}

// healthConflict returns a RegistrationError when a route is registered at a path Options.Health
// answers: the probe is answered before routing, so the route would never run (ADR 0052). Only the
// exact path is refused; a wildcard route that would also match it simply never sees it.
func (a *App) healthConflict(label, path, where string) *RegistrationError {
	h := &a.health
	if !h.on {
		return nil
	}
	for _, f := range []struct{ name, path string }{{"Live", h.live}, {"Ready", h.ready}} {
		if f.path != "" && f.path == path {
			return &RegistrationError{msg: fmt.Sprintf("%s: %s is the %s path of Options.Health (given at %s), which is answered before any route, so this route would never run: give the route or Health.%s another path, or set Health.Off\n\tregistered at %s", label, path, f.name, h.where, f.name, where)}
		}
	}
	return nil
}

// waitDelay is the shutdown delay (ADR 0052): the first Shutdown fixes its length, bounded by
// half of what is left of its context, and arms it on the app's clock; every Shutdown waits for
// it or for its own context. After Close there is nothing to wait for.
func (a *App) waitDelay(ctx context.Context) {
	h := &a.health
	h.mu.Lock()
	if h.delayDone == nil {
		h.delayDone = make(chan struct{})
		d := h.delay
		if dl, ok := ctx.Deadline(); ok {
			d = max(min(d, time.Until(dl)/2), 0)
		}
		if d == 0 || h.closed {
			h.endDelayLocked()
		} else {
			h.delayTimer = a.clk.AfterFunc(d, h.endDelay)
		}
	}
	done := h.delayDone
	h.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// endDelay ends the shutdown delay, once: when it has run its length, or when Close is called
// during it.
func (h *health) endDelay() {
	h.mu.Lock()
	h.endDelayLocked()
	h.mu.Unlock()
}

func (h *health) endDelayLocked() {
	if h.delayTimer != nil {
		h.delayTimer.Stop()
		h.delayTimer = nil
	}
	if h.delayDone != nil && !h.delayOver {
		h.delayOver = true
		close(h.delayDone)
	}
}

// closeDelay is Close's part: a delay in progress ends, and a later Shutdown does not wait.
func (h *health) closeDelay() {
	h.mu.Lock()
	h.closed = true
	h.endDelayLocked()
	h.mu.Unlock()
}

// answerStarting answers every request while the Components start (ADR 0079): the health paths as
// they are answered later, with /readyz naming the Component still starting, and a 503 problem+json
// with Retry-After for anything else. No route, middleware or Observer runs.
func (a *App) answerStarting(ex *engine.Exchange, method, path []byte) {
	if a.health.on && a.answerHealth(ex, method, path) {
		return
	}
	starting(problem(ex, 503, a.startingDetail()))
}

// starting adds the Retry-After of an answer sent while the Components start.
func starting(r *engine.Response) { r.Header("Retry-After", "1") }

// startingDetail is the detail of the 503 sent while the Components start.
func (a *App) startingDetail() string {
	if name := a.startingNow(); name != "" {
		return "the app is starting: " + name + " is still starting"
	}
	return "the app is starting"
}

// Timeout ends the handler's context after d and answers the route 503 unless the handler returned a success (ADR 0032, ADR 0049):
//
//	r.Get("/report", report, bites.Timeout(2*time.Second))
//
// It is a RouteOption, given to a route; to give one to several routes keep it in a
// []bites.RouteOption and pass it to each with opts.... The API document states the 503 on the
// route. It is a middleware inside, run at the place the option has among the route's Use options,
// so the time it bounds is that of what comes after it: the other middleware given after it, the
// route's Providers and the handler. A request no route matched (a 404, a preflight) has no
// timeout: the app's own deadlines are Options.Limits.
//
// When the rest of the chain has not returned after d, measured on the app's clock with
// AfterFunc (so a test moves bitetest.Clock instead of waiting), the request's context is
// cancelled with context.DeadlineExceeded as its cause, and the route keeps waiting. The
// handler is never abandoned: Go cannot stop a goroutine, and answering while it still runs
// would put a second goroutine on the request and write a response while the handler might
// still act (ADR 0009). When the handler returns, a success it returned (a 2xx or 3xx value) is
// kept and the overrun is logged at Warn every time, because the work is done and a 503 would
// make the client retry it. Anything else it returned (an error, a 4xx, a Stream) is replaced by
// a 503 problem+json and dropped; a handler that ignores its context is therefore late, visibly.
// One that ran more than twice the deadline is logged at Warn with how long it ran. A handler that returns before the deadline is not affected, and
// the timer is stopped.
//
// The context is the request's own: cancelling it also reaches a Provider's work and any
// middleware inside the deadline, and the middleware outside it if it keeps using ctx after Call,
// all of which is the intent of a deadline. An earlier cancellation (the client left) wins and
// stays the cause; then the 503 is written to nobody.
//
// A route that returns a Stream or Events is refused a Timeout (ADR 0030): its function runs after
// every middleware has returned, so the deadline could bound only the time to produce the stream,
// and Limits.HandlerTimeout does that. A stream that must end by a time ends itself on its context
// or its own timer.
//
// It allocates nothing for a request that finishes in time after the first: the timer, its
// callback and its state are reused. d must be positive and a route is given one Timeout; both
// are refused at Registration, naming the route.
func Timeout(d time.Duration) RouteOption {
	return func(c *routeConfig) {
		switch {
		case d <= 0:
			c.refuse("Timeout(%v) is not a deadline: give a positive duration such as 2*time.Second", d)
		case c.timeoutSet && c.timeoutDepth == c.depth:
			c.refuse("Timeout is given twice: a route has one deadline, so keep the one you want")
		case c.timeoutSet:
			c.mw[c.timeoutMWIdx] = newTimeout(d)
			c.timeout, c.timeoutDepth = d, c.depth
		default:
			c.timeoutSet, c.timeout = true, d
			c.timeoutDepth = c.depth
			c.timeoutMWIdx = len(c.mw)
			c.mw = append(c.mw, newTimeout(d))
		}
	}
}

// newTimeout is the middleware a Timeout option adds to its route.
func newTimeout(d time.Duration) Middleware {
	var pool sync.Pool
	return timeoutMiddleware{MiddlewareFunc(func(ctx context.Context, req Request, next Next) (Response, error) {
		a := req.run.a
		dl, _ := pool.Get().(*deadline)
		if dl == nil || dl.clk != a.clk {
			dl = newDeadline(a.clk)
		}
		ex := req.run.ex
		dl.st.Store(0)
		dl.ctx = ex.Context()
		ex.SetExternalDeadline(d)
		dl.arm(d)
		returned := false
		defer func() {
			if !returned { // a panic: nothing is waiting for the timer any more
				ex.ClearExternalDeadline()
				dl.timer.Stop()
			}
		}()
		res := next.Call(ctx)
		returned = true
		ex.ClearExternalDeadline()
		if dl.st.CompareAndSwap(deadlineArmed, deadlineDone) {
			if dl.timer.Stop() && dl.reusable {
				dl.ctx = nil
				pool.Put(dl)
			}
			return res, nil
		}
		// The deadline passed first. The handler has returned now.
		ran := d + time.Duration(a.clk.Now().UnixNano()-dl.at.Load())
		if a.lateKept(req.Method(), req.Path(), req.RequestID(), d, ran, res.Status(), res.stream) {
			return res, nil
		}
		return problemResponse(503, timeoutDetail), nil
	})}
}

// timeoutDetail is the detail of the 503 a deadline answers.
const timeoutDetail = "the request did not finish in time"

// lateKept applies the rules of a deadline that passed before the handler returned, to what the
// route answered (status, and whether it is a stream), and logs what it decided. It reports true
// when the answer is kept: a success, since the work is done and a 503 would make the client retry
// it (ADR 0032, design review 2026-12-06 item 22). Anything else is to become the 503, and one that
// ran more than twice its deadline is logged.
func (a *App) lateKept(method, path, reqID string, d, ran time.Duration, status int, stream bool) bool {
	if status >= 200 && status < 400 && !stream {
		a.log.Warn("bites: a handler returned a success after its Timeout; the answer was kept because the work is done",
			"method", method, "path", path, "timeout", d, "ran", ran, "status", status, "request_id", reqID)
		return true
	}
	if ran > 2*d {
		a.log.Warn("bites: a handler returned long after its Timeout",
			"method", method, "path", path, "timeout", d, "ran", ran, "request_id", reqID)
	}
	return false
}

// defaultHandlerTimeout gives a typed route that states no Timeout the app's Limits.HandlerTimeout
// (design review 2026-12-06 item 35). A route with a body gets the time of its body on top, which
// is its own BodyTimeout: the body is read inside the route, and a slow upload is the body
// timeout's to cut, not the handler's. It bounds the route's middleware, its Providers and the
// handler, as the outermost of the route's middleware would, and has no Describe: the 503 is not
// listed on every route of the API document, as the drain's and a Concurrency limit's are not.
//
// It is held by the engine and not by a timer of each request (internal/engine/due.go, ADR 0003):
// the request stores the millisecond it is due at in its context, and one watchdog of the engine,
// armed for the earliest due time in flight, cancels the context of a request past it. A route
// with no middleware keeps the path of one. The deadline never fires early; it fires on time, or
// late by at most dueTick when several pass within dueTick of each other. A deadline longer than
// the engine counts (engine.DueMaxMillis, about six days) is the exact middleware of Timeout
// instead.
func (a *App) defaultHandlerTimeout(rt *route, cfg *routeConfig, in *inputPlan) {
	if cfg.timeoutSet || cfg.noDefaultTimeout {
		return
	}
	d := a.deadlineOf(cfg, in)
	// Divided before it is rounded up: adding first overflows for a duration near the largest.
	if ms := (d-1)/time.Millisecond + 1; ms <= engine.DueMaxMillis {
		rt.due, rt.dueD = uint32(ms), d
		return
	}
	m := newTimeout(d).(timeoutMiddleware).f
	cfg.mw = append([]Middleware{m}, cfg.mw...)
	cfg.ownFrom, cfg.ownTo = cfg.ownFrom+1, cfg.ownTo+1
}

// deadlineOf is the longest the handler of a typed route with this cfg may run: its Timeout, or
// else Limits.HandlerTimeout and the body's BodyTimeout on top; 0 for a route with no deadline
// (stdhttp.Handle with no Timeout).
func (a *App) deadlineOf(cfg *routeConfig, in *inputPlan) time.Duration {
	switch {
	case cfg.timeoutSet:
		return cfg.timeout
	case cfg.noDefaultTimeout:
		return 0
	case in.body != nil:
		// Held at the largest duration: two limits of math.MaxInt64 ("no limit") would sum to
		// a deadline already passed.
		return a.limits.HandlerTimeout + min(cfg.bodyTimeout, math.MaxInt64-a.limits.HandlerTimeout)
	}
	return a.limits.HandlerTimeout
}

// dueTick is the least time between two wakes of the engine's watchdog: an eighth of
// Limits.HandlerTimeout, at most one second and at least a millisecond. A burst of deadlines then
// costs at most one walk of the connections a dueTick, and one of them fires at most an eighth of
// HandlerTimeout late, a second for the default 30 s.
func (a *App) dueTick() time.Duration {
	return min(time.Second, max(a.limits.HandlerTimeout/8, time.Millisecond))
}

// endDueDirect ends the default deadline of a route served with no middleware, which has written
// its answer into the engine's buffer: past the deadline, a success is kept and anything else is
// replaced by the 503 (lateKept).
func (a *App) endDueDirect(ex *engine.Exchange, rt *route) {
	late, ago := ex.EndDue()
	if !late {
		return
	}
	p := ex.Pending()
	h := ex.Head()
	if !a.lateKept(internMethod(h.Method, nil), string(h.Path), ex.RequestID(), rt.dueD, rt.dueD+ago, p.Status(), p.Streaming()) {
		problem(ex, 503, timeoutDetail)
	}
}

// timeoutMiddleware is the Middleware of a Timeout option. It declares the 503 it answers when the deadline
// passes, so every route behind it states that answer in the API document (ADR 0069).
type timeoutMiddleware struct{ f MiddlewareFunc }

func (m timeoutMiddleware) Serve(ctx context.Context, req Request, next Next) (Response, error) {
	return m.f(ctx, req, next)
}

func (timeoutMiddleware) Describe() MiddlewareInfo {
	return MiddlewareInfo{Name: "Timeout", Answers: []int{503}}
}

const (
	deadlineArmed = iota
	deadlineDone  // the chain returned first
	deadlineFired // the timer won
)

// deadline is one request's timer and its state. It is reused while a request ends in time and
// Stop reports the callback will never run; one whose callback might still be running is left to
// the garbage collector, so a late callback can never touch a later request's.
type deadline struct {
	clk      clock.Clock
	timer    clock.Timer
	reusable bool // the timer can be re-armed in place
	st       atomic.Uint32
	at       atomic.Int64 // clk.Now() in nanoseconds when the callback ran
	ctx      *reqctx.Ctx
	fire     func()
}

func newDeadline(clk clock.Clock) *deadline {
	dl := &deadline{clk: clk}
	dl.fire = dl.expire
	return dl
}

func (dl *deadline) arm(d time.Duration) {
	if dl.timer != nil {
		if r, ok := dl.timer.(clock.Resetter); ok {
			r.Reset(d)
			return
		}
	}
	dl.timer = dl.clk.AfterFunc(d, dl.fire)
	_, dl.reusable = dl.timer.(clock.Resetter)
}

// expire is the timer's callback. The time is stored before the race is decided, so a reader
// that lost the race sees it.
func (dl *deadline) expire() {
	dl.at.Store(dl.clk.Now().UnixNano())
	if dl.st.CompareAndSwap(deadlineArmed, deadlineFired) {
		dl.ctx.Cancel(context.DeadlineExceeded)
	}
}
