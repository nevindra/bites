# Deploying

**To run an app you give [`app.ListenAndServe`](../reference/app.md#applistenandserve) the context your signal ends, serve TLS with certificates you can reload, read the client's address from your balancer's headers or PROXY protocol, and decide whether a load balancer or the app compresses.**

**Reference:** [`App.Check`, `App.ListenAndServe`, `App.Serve`, `Options`](../reference/app.md), [health and readiness](../reference/observability.md#health-readiness-and-the-shutdown-delay) · **Design:** [The engine](../design/engine.md), [observability](../design/observability.md)

bites has its own HTTP/1.1 engine and one app holds no global state ([ADR 0005](../adr/0005-our-own-http1-engine-with-a-goroutine-per-connection.md), [ADR 0026](../adr/0026-no-global-state-and-one-behaviour.md)), so deploying is a few lines of your own `main`. This page writes them. Settings that differ between environments (an address, a pool size, a key) are read by the [configuration module](./configuration.md).

## Listening on a port

**A `main` builds the app, checks it, and serves with [`app.ListenAndServe(ctx, addr)`](../reference/app.md#applistenandserve): it serves until `ctx` ends, drains the app within `Options.ShutdownGrace` (25 seconds), and returns once everything has stopped.** `ListenAndServe` runs [`app.Check`](../reference/app.md#appcheck) first, so a mistake in any route is returned, every one at once with its line, before a port is bound; it returns nil after a clean stop, and the error of an address already in use at once. A `main` that wants to print the mistakes itself, or to check in CI without serving, calls `app.Check()` and reads the [`RegistrationErrors`](../reference/app.md#registrationerrors).

<!-- compiles: decls -->
```go
func main() {
	app := bites.New(bites.Options{ShutdownGrace: 25 * time.Second})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.ListenAndServe(ctx, ":8080"); err != nil {
		log.Fatal(err)
	}
}
```

What happens when the context ends, and why the grace is 25 seconds, is [below](#shutting-down-without-dropping-requests). Everything an app is built with is one [`Options`](../reference/app.md#options) struct given to `bites.New`: a field left zero keeps its default, and the sections below name the fields they use.

[`app.Serve(ctx, ln)`](../reference/app.md#appserve) does the same on any `net.Listener`, which is how you serve on a listener you made yourself (a systemd socket, say) and how [a test serves over memory](./testing.md). The first `Check` freezes the routes: adding a route, middleware or Provider afterwards panics ([ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md)).

## Several listeners and a Unix socket

**One app serves on as many listeners as you start with one context, and the end of that context drains every one of them.** Call `ListenAndServe` or `Serve` once per listener, each on its goroutine. Plain and TLS, TCP and Unix may be mixed: they share the routes and `MaxConns`, the Components start before the first listener serves and stop after the last has drained, and each logs one line as it starts, `bites: listening network=unix addr=/run/app/app.sock tls=false proxy_protocol=false` ([ADR 0068](../adr/0068-one-app-serves-several-listeners-and-a-unix-socket-is-a-socket-like-tcp.md)).

<!-- compiles: decls -->
```go
func serveAll(ctx context.Context, app *bites.App, cfg *tls.Config) error {
	sock, err := bites.ListenUnix("/run/app/app.sock", 0o660)
	if err != nil {
		return err
	}
	errs := make(chan error, 3)
	go func() { errs <- app.ListenAndServe(ctx, ":8080") }()                // the orchestrator's probes
	go func() { errs <- app.ListenAndServe(ctx, ":8443", bites.TLS(cfg)) }() // clients
	go func() { errs <- app.Serve(ctx, sock) }()                             // nginx on the same host
	var first error
	for range 3 {
		if err := <-errs; err != nil && first == nil {
			first = err
		}
	}
	return first
}
```

When one listener fails while the app serves, the app stops: its error is returned and the others drain within `ShutdownGrace`.

**[`bites.ListenUnix(path, perm)`](../reference/app.md#listenunix) makes the socket file with the permission bits you give, and removes it when it closes.** Connecting needs write permission, so `0o660` lets the process's group connect: put the proxy's user in that group. A socket left behind by a process that crashed is removed first; a socket another process answers on, or a file that is not a socket, is an error and is left alone. A Unix connection parks when idle and is watched for a client that leaves exactly as a TCP one is, and it has no peer address: `Request.RemoteAddr()` is the zero `netip.AddrPort`, so a log of client addresses behind a Unix socket needs the proxy's headers, believed when `TrustedProxies.UnixSockets` is set, or [the PROXY protocol](#the-proxy-protocol).

## Serving HTTPS

**The listen option [`bites.TLS(cfg)`](../reference/app.md#tls) serves a listener over a `*tls.Config`, and loading the certificate is your job.** The engine wraps each accepted connection with `crypto/tls` and runs the handshake on the connection's own goroutine, within `Limits.HandshakeTimeout` (10 seconds) before the first request ([ADR 0017](../adr/0017-tls-now-http2-later.md)).

<!-- compiles: decls -->
```go
func serveTLS(ctx context.Context, app *bites.App) error {
	cert, err := tls.LoadX509KeyPair("cert.pem", "key.pem")
	if err != nil {
		return err
	}
	cfg := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	return app.ListenAndServe(ctx, ":8443", bites.TLS(cfg))
}
```

Only HTTP/1.1 is negotiated until the HTTP/2 engine exists. A config is refused with a panic, before anything is served, when it is nil, has no certificate source (`Certificates`, `GetCertificate` or `GetConfigForClient`), or offers an application protocol other than `http/1.1` (and `acme-tls/1`, below) in `NextProtos`. `h2` above all: a client that agreed to it would be sent HTTP/1.1 it cannot read. Leave `NextProtos` empty unless you use an ACME client.

```text
TLS: the TLS config has no certificate: set Certificates, GetCertificate or GetConfigForClient
	registered at main.go:30
```

## Renewing the certificate without a restart

**Give the config a [`Certs`](../reference/app.md#certs)'s `GetCertificate` and call `Reload` when the files change.** Handshakes during a reload finish with the old certificate and the next ones get the new one; open connections, WebSockets included, are not touched. A reload that fails (a file half written, a key that is not the certificate's, a certificate already expired) returns its error and the old certificate goes on serving ([ADR 0067](../adr/0067-a-certificate-is-reloaded-through-get-certificate-and-a-failed-reload-changes-nothing.md)).

<!-- compiles: decls -->
```go
func serveReloadable(ctx context.Context, app *bites.App) error {
	certs, err := bites.LoadCerts("/etc/tls/tls.crt", "/etc/tls/tls.key")
	if err != nil {
		return err
	}
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for range hup {
			if err := certs.Reload(); err != nil {
				slog.Error("certificate not reloaded; the old one is still served", "err", err)
			}
		}
	}()
	return app.ListenAndServe(ctx, ":8443", bites.TLS(&tls.Config{GetCertificate: certs.GetCertificate}))
}
```

Nothing watches the files for you: SIGHUP, a ticker, or the hook of the tool that renews them triggers the reload. Leave `Certificates` empty in that config.

## Certificates from an ACME CA

**An ACME client's `GetCertificate`, autocert's for one, works with `acme-tls/1` in `NextProtos`.** The CA's tls-alpn-01 validation is answered by the handshake itself and its connection is closed at once; every other client still gets HTTP/1.1 ([ADR 0017](../adr/0017-tls-now-http2-later.md)). Listing `acme-tls/1` with only static `Certificates` panics, since nothing could answer the challenge.

```go
m := &autocert.Manager{Prompt: autocert.AcceptTOS, HostPolicy: autocert.HostWhitelist("api.example.com"), Cache: autocert.DirCache("certs")}
app.ListenAndServe(ctx, ":443", bites.TLS(&tls.Config{GetCertificate: m.GetCertificate, NextProtos: []string{"http/1.1", acme.ALPNProto}}))
```

## HTTP/2 today, from a net/http server

**The engine speaks HTTP/1.1, and its own HTTP/2 waits on the [roadmap](../roadmap.md) (item 15); to serve HTTP/2 now, put the app behind a `net/http` server with [`stdhttp.Handler`](../reference/stdhttp.md#stdhttphandler).** `net/http` terminates TLS and speaks h2 to the client, and hands each request to the app as HTTP/1.1 over a connection in memory, so the app's limits, middleware, refusals and problem+json are the ones it has on its own listener ([mounting an http.Handler](./mounting-net-http.md#serving-the-app-from-a-nethttp-server)). It is a slow path: about 64 allocations a request instead of 2, and about 5 µs a typed GET on a Ryzen 7 9700X ([the reference](../reference/stdhttp.md#stdhttphandler)). Most deployments do not need it, since a load balancer that speaks HTTP/2 to browsers and HTTP/1.1 to the app gives the same result at no cost.

<!-- compiles -->
```go
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/stdhttp"
)

func main() {
	app := bites.New()
	app.Use(bites.SecurityHeaders())
	app.Public().Get("/ping", func(ctx context.Context, _ struct{}) (bites.Text, error) {
		return bites.Text{Body: "pong"}, nil
	})

	h := stdhttp.Handler(app) // after the last route: it starts serving the app
	srv := &http.Server{
		Addr:              ":443",
		ReadHeaderTimeout: 10 * time.Second, // net/http's own limits are yours to set
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The app sees "http" as its scheme here, so SecurityHeaders sends no HSTS: send it.
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
			h.ServeHTTP(w, r)
		}),
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	appCtx, stopApp := context.WithCancel(context.Background())
	go func() {
		<-ctx.Done()
		grace, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		srv.Shutdown(grace) // net/http stops accepting and waits for its requests, which the app answers
		stopApp()           // then the app drains and stops its Components
	}()
	go func() {
		if err := srv.ListenAndServeTLS("cert.pem", "key.pem"); !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	// The app's own listener, on an internal port: the health probes, the metrics, and the drain.
	if err := app.ListenAndServe(appCtx, "127.0.0.1:8081"); err != nil {
		log.Fatal(err)
	}
}
```

The app has no `Shutdown` of its own: an app served only through `Handler` is never drained, so give it a listener with `ListenAndServe` (here an internal port, where the orchestrator's probes and a metrics scraper also go) and end that context after `net/http` has finished; from then on `Handler` answers 503 problem+json (`TestAnAppServedThroughHandlerStopsWhenTheContextOfItsOwnListenerEnds`). What changes behind `net/http`, each found by a test in `stdhttp/recipes_test.go` unless it says otherwise:

- **A client gets HTTP/2 and the app's answer** (`TestAnAppServedByANetHTTPServerWithTLSAndHTTP2AnswersOverHTTP2ButSeesSchemeHTTP`).
- **The app sees no TLS, so [`Request.Scheme`](../reference/middleware.md#requestscheme) is `"http"`.** `SecurityHeaders` therefore sends no `Strict-Transport-Security` (its other headers are sent), and [`Request.PublicURL`](../reference/middleware.md#requestpublicurl) builds `http://` links; the wrapper above sends HSTS itself, and the app's headers reach the client beside it (`TestHSTSSetByTheNetHTTPWrapperReachesTheClientBesideTheAppsHeaders`). The `Secure` attribute and the `__Host-` prefix of the CSRF cookie come from its options, not from the scheme, so they are unchanged (the test reads the CSRF cookie; the session cookie is set the same way, read from the code). The `otel` module's span records the scheme too, so it says `http` (read from the code).
- **[`Request.VerifiedChains`](../reference/middleware.md#requestverifiedchains) is always empty**, read from the code rather than a test: a client certificate `net/http` verified does not reach the app, so serve [mTLS](#client-certificates-mtls) from the app's own `bites.TLS` listener.
- **A WebSocket route still works.** A request over HTTP/2 cannot carry `Upgrade`, and Go's server leaves the extended CONNECT of RFC 8441 off, so a WebSocket client opens an HTTP/1.1 connection to the same TLS port, where `Handler` takes the connection over and the upgrade is a 101 (Go's client does it by itself). A `ResponseWriter` that cannot hijack gets a 501 problem+json.
- **Trailers are dropped**, so this is no way to serve gRPC (roadmap item 16).

**A certificate from ACME is `net/http`'s to get here.** The TLS is `net/http`'s, so the server's `TLSConfig` can be [autocert](https://pkg.go.dev/golang.org/x/crypto/acme/autocert)'s, `srv.TLSConfig = m.TLSConfig()` with `srv.ListenAndServeTLS("", "")`, which offers h2 and answers the tls-alpn-01 challenge. That is proved here only by the static certificate of the test, not run against a certificate authority, and it adds `golang.org/x` to your application, never to bites. Without HTTP/2, the app's own listener takes autocert's `GetCertificate` directly, [above](#certificates-from-an-acme-ca).

## Client certificates (mTLS)

**Ask for client certificates with the config's `ClientAuth` and `ClientCAs`, and read the verified client in a Provider with [`Request.VerifiedChains`](../reference/middleware.md#requestverifiedchains).** `crypto/tls` does the verifying; the request offers only chains it verified, never a certificate that was asked for and not checked ([ADR 0066](../adr/0066-client-certificates-are-verified-by-the-tls-config-and-read-as-verified-chains.md)).

<!-- compiles: decls -->
```go
type Caller struct{ Name string }

func caller(_ context.Context, req bites.Request) (Caller, error) {
	chains := req.VerifiedChains()
	if len(chains) == 0 {
		return Caller{}, bites.Unauthorized("a client certificate is required")
	}
	return Caller{Name: chains[0][0].Subject.CommonName}, nil
}

func serveMTLS(ctx context.Context, app *bites.App, server tls.Certificate, clientCAs *x509.CertPool) error {
	app.Provide(caller)
	return app.ListenAndServe(ctx, ":8443", bites.TLS(&tls.Config{
		Certificates: []tls.Certificate{server},
		ClientCAs:    clientCAs,
		ClientAuth:   tls.VerifyClientCertIfGiven, // or RequireAndVerifyClientCert for every route
	}))
}
```

A config that verifies client certificates with no `ClientCAs` panics: `crypto/tls` would then accept a certificate from any public CA. Revocation is not checked; a `VerifyPeerCertificate` of your own can.

## Shutting down without dropping requests

**`app.ListenAndServe` serves until the context you give it ends, then drains, and returns only once the drain and the [Components](#services-that-live-as-long-as-the-app)' stops are over.** The framework installs no signal handler: the context comes from `signal.NotifyContext`, in your `main`, because a library that takes over signals surprises the program that embeds it ([ADR 0029](../adr/0029-shutdown-drains-and-then-closes.md)). The drain takes at most [`Options.ShutdownGrace`](../reference/app.md#options), 25 seconds when zero.

<!-- compiles: decls -->
```go
// serve is what main calls; its error is a mistake in a route, an address in use, or a grace that ran out.
func serve(app *bites.App) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return app.ListenAndServe(ctx, ":8080")
}
```

When the context ends the app fails readiness, waits `Options.ShutdownDelay`, stops accepting, closes idle connections at once and lets requests in flight finish, marking their connections `Connection: close`. Then:

- A [live stream](./streaming.md#ending-streams-when-the-client-leaves-or-the-server-stops) (an `Events`, or a `Stream` with `Live` set) has its context cancelled with the cause `ErrServerClosed`, so a deploy does not wait the full grace for it. A plain `Stream`, a large download, drains.
- Every [WebSocket](./websockets.md#closing-and-the-1001-at-shutdown) is sent a close with status 1001, each after a short random delay so clients do not reconnect in the same millisecond. [How wide that delay is](#spreading-the-websocket-closes-of-a-rolling-deploy) is yours to set.
- When the grace runs out first, whatever is still open is closed, its context cancelled, and `ListenAndServe` returns an error that says so and wraps `context.DeadlineExceeded` (found with `errors.Is`).

**Pick a grace shorter than your orchestrator's kill timeout** (Kubernetes' default is 30 seconds, and the default grace is 25). The grace is all of the drain's time: the [shutdown delay](#health-readiness-and-the-shutdown-delay), the drain and the Components' stops spend it, and `bites.New` panics for a grace under twice `Options.ShutdownDelay`, because the delay is bounded by half of it. `ListenAndServe` also panics for a nil context.

**A context that is already done stops the app at once**, and a test drains with [`bitetest.Client.Shutdown`](../reference/bitetest.md#bitetestclientshutdown). A `ListenAndServe` after the app has stopped returns [`ErrServerClosed`](../reference/app.md#errserverclosed).

## Spreading the WebSocket closes of a rolling deploy

**During a rolling deploy every WebSocket of the old instance reconnects to the instances that remain; [`Options.GoAwaySpread`](../reference/websocket.md#optionsgoawayspread) sets the longest window over which the drain spreads those closes.** The window is 1 ms a socket, at most the spread (3 seconds when you give nothing), and at most half of what is left of the grace. With 20,000 sockets the default tells about 6,700 clients a second to leave; if the instances that stay cannot take that, give a wider window:

<!-- compiles: decls -->
```go
func newChatApp() *bites.App {
	return bites.New(bites.Options{GoAwaySpread: 10 * time.Second})
}
```

- **It is a ceiling, not a delay.** 2,000 sockets under 10 seconds are still spread over 2 seconds, so a small deploy is not slowed.
- **Give `ShutdownGrace` more than twice the spread**, counted from when the drain starts: [`Options.ShutdownDelay`](../reference/observability.md#optionsshutdowndelay) and the Components' stops spend the grace too. Set the orchestrator's grace period to match (`terminationGracePeriodSeconds` in Kubernetes).
- **Read the log.** The drain logs `bites: shutdown: WebSocket Close 1001 spread` with the `sockets`, the `window` it used and the `asked` window. When half of the grace cut the window it is a warning that says so; the cure is a longer grace period, not a larger spread.
- **Clients still decide when they arrive.** Write them to reconnect with a back-off and jitter of their own; a client that retries at once undoes the spread.
- `GoAwaySpread` is not `Options.ShutdownDelay`: the delay keeps the listener open for a balancer that learns late, the spread paces the clients leaving. `New` panics for a negative window.

## Services that live as long as the app

**A database pool, a queue consumer, a scheduler or a registry entry lives exactly as long as the app does: give it to [`app.Manage`](../reference/app.md#appmanage), and the app migrates, checks and runs it before the first accept and stops it after the drain.** A Component is any value with one or more of the methods `Run(ctx) error`, `Check(ctx) error`, `Ready() bool`, `Migrate`, `Migrations` and `Close() error`: it is found by assertion, so there is nothing to wrap and nothing to name. You write no ordering around `ListenAndServe` ([ADR 0079](../adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md)).

<!-- compiles: decls -->
```go
// Pool is a Component: it checks its database at start and closes it at stop.
type Pool struct{ db *sql.DB }

func (p *Pool) Check(ctx context.Context) error { return p.db.PingContext(ctx) }
func (p *Pool) Close() error                    { return p.db.Close() }

// Consumer runs until the app stops, and says when it is not ready to take traffic.
type Consumer struct{ connected atomic.Bool }

func (c *Consumer) Run(ctx context.Context) error {
	c.connected.Store(true)
	<-ctx.Done() // the app is stopping: finish what is in hand and return
	c.connected.Store(false)
	return nil
}

func (c *Consumer) Ready() bool { return c.connected.Load() }

func newOrdersApp(pool *Pool, queue *Consumer) *bites.App {
	app := bites.New()
	app.Manage(pool, queue) // the pool first: it stops last
	return app
}
```

- **`Migrate`, then `Check`, then `Run` happen once the address is bound and before the first connection is accepted, in the order you gave the Components to `Manage`.** An address in use is returned before any Component starts. A connection that arrives meanwhile waits in the kernel's backlog and is answered after the last `Run` has started, so give a slow starter a start-up probe in your platform.
- **`Run` blocks until its `ctx` ends**; it is called on a goroutine of its own. The `ctx` is the Component's life, cancelled when the drain is over. A `Run` that returns before that, with an error or nil, stops the app, and `ListenAndServe` returns the error naming the Component.
- **A `Check` that fails stops what started, in reverse, and `ListenAndServe` returns the error naming the Component.** `errors.Is` and `errors.As` see the cause. The app never serves without a Component it was written to have.
- **`Ready` is the AND of the Components'**: `/readyz` is 503 while one returns false, and from the moment the drain starts. It is called on every probe, so it reads a flag and does no I/O.
- **`Close` runs after the drain, in the reverse of the order you gave the Components**, so give the pool before the worker that uses it. Requests in flight can still use every Component. The `Run`s are cancelled and waited for first.
- **`ListenAndServe` returns only after the stops have finished**, so `main` returning does not cut them. A function that ignores its context is abandoned and logged when the grace ends; [`Options.ComponentTimeout`](../reference/app.md#options) (30 seconds by default) bounds `Migrate`, `Check` and a start, and a stop called with a context already done.

A Component's `Run` or `Close` must not wait for the drain it is part of. A `bites.Service` struct (`Start`, `Stop`, `BeforeShutdown`) is still accepted by `Manage` while code moves to Components; new code has no use for it.

### Periodic work and a background worker

**[`bites.Every`](../reference/app.md#every) calls a function once per interval for the life of the app, and [`bites.Worker`](../reference/app.md#worker) runs a function on its own goroutine until the app stops; both return a [`Task`](../reference/app.md#task) for `app.Manage`** ([ADR 0079](../adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md)). Use `Every` for a sweep of expired rows, a purge of rows deleted more than 30 days ago, or a check each minute for meetings that start. Use `Worker` for a loop of your own, such as a consumer of a channel. The first call of `Every` is one interval after the start; a job that must also run right after the start (warm a cache, reconcile what a crash left behind) gives `bites.EveryOptions{AtStart: true}` as its last argument, and that call runs on the Task's goroutine, so the start does not wait for it and the stop cancels it like any other call.

<!-- compiles: decls -->
```go
func registerBackground(app *bites.App, db *Rows, outbox chan string) {
	app.Manage(bites.Every("purge-deleted", time.Hour, func(ctx context.Context) error {
		return db.PurgeDeletedBefore(ctx, bites.Now(ctx).AddDate(0, 0, -30))
	}))
	app.Manage(bites.Every("meeting-check", time.Minute, func(ctx context.Context) error {
		return db.NotifyStarting(ctx, bites.Now(ctx))
	}))
	app.Manage(bites.Worker("mailer", func(ctx context.Context) error {
		for {
			select {
			case <-ctx.Done():
				return nil // the app is stopping
			case to := <-outbox:
				bites.Logger(ctx).Info("sending", "to", to)
			}
		}
	}))
}

type Rows struct{}

func (*Rows) PurgeDeletedBefore(context.Context, time.Time) error { return nil }
func (*Rows) NotifyStarting(context.Context, time.Time) error     { return nil }
```

- **The first call of `Every` is one interval after the app started serving, not at start**, so a start never waits for the work and a deploy of many instances does not run every sweep at once. Give `bites.EveryOptions{AtStart: true}` when you want a run right after the start.
- **Calls are serial.** A run longer than the interval delays the next and never overlaps it; the ticks it missed are dropped, not run in a burst, and the log says at Warn how many (`bites: job took longer than its interval`). With several instances each runs the job: make it safe to run twice (a `DELETE` of old rows is; a mail is not, so guard it with a row lock or a claim in the database).
- **An error from the function is logged at Warn and the loop goes on; a panic is recovered, logged at Error and the loop goes on.** A `Worker` that returns before the app stops, with an error or nil, or panics, is logged at Error with its name and is not restarted: loop inside it when it must survive.
- **`ctx` is the Task's life, and `bites.Now(ctx)` and `bites.Logger(ctx)` read the app's clock and logger.** The stop cancels it and waits for a call in progress, so pass `ctx` to the database call; one that ignores it is abandoned and logged when the grace ends.
- **There is no jitter option.** For a schedule at a time of day, use [`bites.Cron`](#a-schedule-at-a-time-of-day).

### Roles of a generated application

**An application written by `bites new` runs as `serve` (HTTP and the background work, the default), `web` (HTTP only) or `work` (the job queue and the schedules, with `/livez` and `/readyz` and no route), chosen by the first argument** ([ADR 0113](../adr/0113-a-generated-application-is-one-binary-whose-first-argument-names-what-it-runs-and-its-built-in-commands-are-what-tools-read.md)). Put the role in the container's command, not in the image, so one image is both: `command: ["/app", "web"]` and `command: ["/app", "work"]` in Kubernetes, `args` after the entrypoint. Both probe `/readyz` on `APP_LISTEN`, take the same settings and apply the migrations at start under a lock, so starting them together applies each version once. Scale `web` with traffic and `work` with the queue; a `work` at zero stops the jobs and nothing else. Run `app check` with the production settings before a deploy: it reports, one line each, what the development defaults leave undone, and exits 1 if any.

### A schedule at a time of day

**[`bites.Cron`](../reference/app.md#cron) calls a function at the times of a cron expression, read in the time zone the spec starts with, on every instance that registers it** ([ADR 0092](../adr/0092-a-cron-schedule-is-a-service-read-in-a-given-zone-and-one-that-must-run-once-across-instances-is-a-pgjobs-kind-cron.md)). Use it for a report at 02:30, a digest on weekdays at nine, a purge every night; use `Every` for an interval.

<!-- compiles: decls -->
```go
func registerSchedules(app *bites.App) {
	app.Manage(bites.Cron("daily-report", "CRON_TZ=Asia/Jakarta 30 2 * * *", func(ctx context.Context) error {
		return buildReport(ctx, bites.ScheduledAt(ctx))
	}))
	app.Manage(bites.Cron("digest", "CRON_TZ=Asia/Jakarta 0 9 * * mon-fri", func(ctx context.Context) error {
		return sendDigest(ctx)
	}))
}

func buildReport(context.Context, time.Time) error { return nil }
func sendDigest(context.Context) error             { return nil }
```

- **The spec is the five fields of cron** (minute, hour, day of month, month, day of week) or `@daily`, `@hourly`, `@weekly`, `@monthly`, `@yearly`. Each field takes `*`, numbers, ranges, lists and steps (`*/15`, `10-40/10`); months and days may be `jan` and `mon`. When both the day of month and the day of week are given, a day matches either. There are no seconds, no `?`, `L`, `W` or `#`, and no `@every`. A wrong spec panics at the call and names the field and what to write: `spec "CRON_TZ=UTC 0 25 * * *" is not a schedule: hour "25": 25 is outside 0-23`.
- **The time zone is the first word of the spec and is required**: `"CRON_TZ=Asia/Jakarta 30 2 * * *"`, or `CRON_TZ=UTC`. A spec with no zone, `CRON_TZ=Local` and a name that does not load are refused, since the same spec is a different schedule on another machine's zone. The zone is read from the machine's zoneinfo, which a slim image does not have: put `import _ "time/tzdata"` in the main package or build with `-tags timetzdata`, and the refusal for a zone that does not load names it. A [`Kind.Cron`](../reference/pgjobs.md#pgjobskindcron) takes the same spec, named by its kind.
- **A time of day runs once on the nights the clocks change.** On the night 02:00 becomes 03:00, `30 2 * * *` runs at 03:00, not never; on the night 02:00 becomes 01:00, `30 1 * * *` runs at its first 01:30, not twice. A spec that runs every hour (`@hourly`, `*/15 * * * *`) follows the clock: the skipped hour has no run and the repeated hour has two.
- **There is no run at start.** The first run is the first time after the app started serving, and the start-up line says when (`bites: job scheduled`, with `next` in the job's zone). A job that must also run at start is an `Every` with `AtStart`.
- **A run that is still going when the next is due is skipped and logged, never queued** (`bites: job skipped: its last run is still going`), and a time that passed while the machine was suspended or the clock stepped forward is skipped and logged too, never made up in a burst or run late. A clock set back never repeats a run. An error is logged at Warn and a panic at Error, and the schedule goes on.
- **It runs on every instance that registers it**, and there is no lock: three instances run the job three times each time, and an instance that is down misses it. That is right for what each instance does for itself (a sweep of what is expired, a cache refreshed in memory). A schedule that must run once across instances is a [`Kind.Cron`](../reference/pgjobs.md#pgjobskindcron) of `pgjobs`: it enqueues one job for each time, a worker claims it under a lease, and a failed run is retried.
- **A job that runs on several instances is made safe to run twice.** Key the write on `bites.ScheduledAt(ctx)`, the time the run was due (an `INSERT ... ON CONFLICT DO NOTHING` of it, or a row lock): the same value on every instance and on a retry, whatever the clock says.
- **Test it with `bitetest.Clock`.** Start the app with `bitetest.New`, advance the clock to the time and wait for the job; `bitetest.NewClock` reads 2026-01-01 00:00 UTC, and a job set for a later time is reached by `Advance`.

## Health, readiness and the shutdown delay

**Health is on by default: the app answers `/livez` and `/readyz` with no setting, [`Options.Health`](../reference/observability.md#health) renames the paths or turns them off, and [`Options.ShutdownDelay`](../reference/observability.md#optionsshutdowndelay) keeps serving for a moment after the drain starts, so a balancer stops sending before the listener closes** ([ADR 0052](../adr/0052-health-and-readiness-follow-shutdown.md)).

<!-- compiles: decls -->
```go
func newProbed() *bites.App {
	return bites.New(bites.Options{
		Health:        bites.Health{Live: "/healthz", Ready: "/ready"}, // optional: /livez and /readyz when zero
		ShutdownDelay: 5 * time.Second,
	})
}
```

- `/livez` is 200 `ok` for as long as the app serves, the drain included, so the orchestrator does not kill a process that is draining.
- `/readyz` is 200 `ok` while the app wants traffic, and a 503 problem+json from the moment the drain starts, or while a Component's [`Ready`](../reference/app.md#readier) returns false (a cache still warming, a broker disconnected).
- Both are answered before app middleware, so an auth middleware does not refuse a probe and a rate limiter does not count one; they are not in the API document, not in the access log and not in the metrics.
- Readiness checks no dependency. A readiness that pinged Postgres would take every replica out of the balancer at once when Postgres blips, turning a database outage into an outage of the whole API. A Component whose `Ready` pings the database does that if you want it anyway.

```http
GET /readyz HTTP/1.1
Host: api.example.com

HTTP/1.1 503 Service Unavailable
Content-Type: application/problem+json

{"title":"Service Unavailable","status":503,"detail":"the app is shutting down"}
```

**Set the delay behind any balancer.** Kubernetes removes a terminating pod's endpoint, and kube-proxy and the ingress apply that some seconds later; an AWS target group notices a failed readiness only after its interval times its threshold. During the delay the listener is open and requests are served as usual, with readiness failing; then the app drains as above. The delay is bounded by half of `ShutdownGrace`, so with a 25-second grace and a 5-second delay the drain still has 20 seconds. It runs on the app's clock, so a test moves a `bitetest.Clock` instead of waiting. A route registered at a health path is refused by `Check`, naming both.

## Compressing responses

**Compression is off by default; leave it off when a load balancer or CDN in front of the app compresses.** [`Options.Compression`](../reference/app.md#options) turns it on with the encoders you list, in your order of preference, and the engine compresses a body of at least `MinSize` bytes with the one the request's `Accept-Encoding` weighs highest ([ADR 0031](../adr/0031-gzip-only-and-off-by-default.md), [ADR 0061](../adr/0061-compression-chooses-among-the-apps-encoders-by-the-clients-weights-then-the-apps-order.md)). gzip is in the core; zstd and brotli are modules, so the core keeps no dependency and you add only what you use:

```sh
go get github.com/nevindra/bites/modules/brotli github.com/nevindra/bites/modules/zstd
```

```go
import (
	bites "github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/brotli"
	"github.com/nevindra/bites/modules/zstd"
)

func newCompressed() *bites.App {
	return bites.New(bites.Options{Compression: &bites.Compression{
		Encoders: []bites.Encoder{brotli.Encoder(), zstd.Encoder(), bites.GzipEncoder()},
	}})
}
```

**The order matters for every browser.** A browser sends `Accept-Encoding: gzip, deflate, br, zstd`, every coding with the same weight, so the first of your list it accepts wins; a client that weighs them (`gzip;q=1, br;q=0.5`) gets its heaviest. Brotli first, then zstd, then gzip is the order the measurements give: on JSON, brotli at the module's level made answers 14 to 42% smaller than gzip and zstd 8 to 29% smaller, each at about gzip's CPU. curl and most client libraries ask for gzip only, or nothing, and get that.

**With gzip alone**, `&bites.Compression{}` with no `Encoders` is the short form:

<!-- compiles: decls -->
```go
func newGzipped() *bites.App {
	return bites.New(bites.Options{Compression: &bites.Compression{MinSize: 2 * bites.MinCompressSize}})
}
```

`MinSize` is 1 KiB when zero ([`MinCompressSize`](../reference/app.md#mincompresssize)) and cannot be lower: under about 1.2 KiB an answer fits one TCP segment, so compressing saves bytes and no packets. A lower value panics, and so does an encoder listed twice. The levels are fixed: gzip at `BestSpeed`, zstd at its fastest with a 1 MiB window, brotli at level 1. It is done by the engine on the finished body, so a middleware sees the uncompressed answer, a [stream](./streaming.md#what-a-stream-cannot-do) and a file are never compressed, every answer carries `Vary: Accept-Encoding`, and a strong `ETag` is weakened on a compressed one.

Turn it on when the app answers browsers directly with JSON lists above a kilobyte or two. Leave it off behind a compressing balancer, where it would compress twice, and when the CPU is the scarce resource: it costs about 3 to 45 microseconds on every answer of 1 to 64 KiB (measured in [ADR 0061](../adr/0061-compression-chooses-among-the-apps-encoders-by-the-clients-weights-then-the-apps-order.md)), paid per compressed response, not hidden in the budget of [ADR 0003](../adr/0003-the-trade-budget.md). An answer that reflects a secret (a CSRF token, a session id) next to text an attacker chose can leak the secret through the compressed length (BREACH), whatever the coding: do not compress such pages, or set `Cache-Control: no-transform` on them, which the engine respects.

## Idle connections and memory

**A connection idle for 100 ms is parked on the engine's epoll and its goroutine ends, which takes about 2 KB off every idle connection.** Bytes arriving give it a goroutine again. Parking is used only where it can be (Linux, TCP and Unix sockets), and the cost is a goroutine start and an epoll registration when a parked connection is woken ([ADR 0005](../adr/0005-our-own-http1-engine-with-a-goroutine-per-connection.md), which has the measurements).

[`Options.NoParking`](../reference/app.md#options) keeps every idle connection on a goroutine of its own, as before parking. Use it to compare against parking, or to go back should it misbehave; the start-up log says `idle connections park` is `off` then.

## Logging

**[`Options.Logger`](../reference/app.md#options) sets the `slog.Logger` for the start-up settings, handler errors and recovered panics; the default is `slog.Default()`.**

<!-- compiles: decls -->
```go
func newLogged() *bites.App {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	return bites.New(bites.Options{Logger: logger})
}
```

An error that a handler returns without a status is a 500 with no detail to the client, and the real reason is logged with the method and path. A panic is recovered, logged with its stack and answered 500 ([ADR 0028](../adr/0028-panics-are-recovered-by-the-engine.md)). One log line per request is the [`AccessLog`](./first-party-middleware.md#logging-each-request) Observer's; metrics and traces are on [the observability page](./observability.md).

## Behind a load balancer

**No proxy is trusted by default: the client address is the socket's, and `X-Forwarded-For` is just a header.** A default that trusts nothing cannot need the security fix other frameworks shipped after release, when a client could forge its address or scheme ([ADR 0025](../adr/0025-no-proxy-is-trusted-by-default.md)). Behind a balancer, [`Request.RemoteAddr`](../reference/middleware.md#requestremoteaddr) is the balancer's address.

Name your balancers with [`Options.TrustedProxies`](../reference/app.md#trustedproxies). From then on [`Request.ClientAddr`](../reference/middleware.md#requestclientaddr) is the client's address read from `X-Forwarded-For`, but only for a connection that comes from one of those networks, and [`Request.Scheme`](../reference/middleware.md#requestscheme) believes their `X-Forwarded-Proto`:

<!-- compiles: decls -->
```go
func newApp() *bites.App {
	return bites.New(bites.Options{TrustedProxies: bites.TrustedProxies{
		Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, // the balancers' subnet
	}})
}

// clientIP logs the client's address on every request, as the app can trust it.
var clientIP = bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
	req.AddLogAttrs(slog.String("client_ip", req.ClientAddr().String()))
	return next.Call(ctx), nil
})
```

The header is read **from the right**: each proxy appends the address it saw, so the rightmost element was written by your nearest balancer and the leftmost by whoever sent the request first, which may be a client lying. The walk skips your own balancers and stops at the first address that is not one of them. A client that sends `X-Forwarded-For: 1.2.3.4` through your balancer arrives as `1.2.3.4, 198.51.100.9`, and `ClientAddr` is `198.51.100.9`, its real address; a client that talks to the app directly is its own address, whatever it sends.

- **Behind a CDN and a balancer**, list both ranges. If the CDN publishes a new range and your list is stale, `ClientAddr` is a CDN edge's address: clients behind that edge share a rate-limit bucket, and none of them can choose its own.
- **Behind a CDN that writes one address** (`CF-Connecting-IP`, `Fly-Client-IP`), give that as `Header`; it is read only from a trusted peer.
- **On Kubernetes**, trusting the ingress pods' range trusts every pod in it: a pod that calls the service directly can name any address. Trust the narrowest range you can.
- A prefix of length 0 (`0.0.0.0/0`) is refused: it would let every client name any address.

Rate limiting by address keys on `ClientAddr`, and HSTS is sent only when `Scheme` is `https` ([security](./security.md)).

**A link the client follows must name the host and path the client used, not the ones the proxy forwarded to.** A proxy that serves the app at `https://api.example.com/api` and forwards to `http://chat.internal:8080` without the `/api` makes a `Location: /rooms/7` point at `https://api.example.com/rooms/7`, which is not the app. Tell the app that your proxies write `X-Forwarded-Host` and `X-Forwarded-Prefix`, and build links with [`Request.PublicURL`](../reference/middleware.md#requestpublicurl) or [`Request.PublicPrefix`](../reference/middleware.md#requestpublicprefix), usually in a Provider ([ADR 0025](../adr/0025-no-proxy-is-trusted-by-default.md)):

<!-- compiles: decls -->
```go
// Links is the start of every link a handler writes for its client.
type Links struct{ Base string }

func newProxiedApp() *bites.App {
	app := bites.New(bites.Options{TrustedProxies: bites.TrustedProxies{
		Prefixes:        []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
		ForwardedHost:   true, // the ingress replaces X-Forwarded-Host with the host the client asked for
		ForwardedPrefix: true, // and writes X-Forwarded-Prefix: /api
	}})
	// Links{Base: "https://api.example.com/api"}; a handler returns Location: links.Base + "/rooms/7".
	app.Provide(func(ctx context.Context, req bites.Request) (Links, error) {
		return Links{Base: req.PublicURL("")}, nil
	})
	return app
}
```

- **Turn on only what your proxy replaces.** Both are off by default, even for a trusted proxy, because a balancer that writes `X-Forwarded-For` may pass a client's `X-Forwarded-Host` through untouched, and a host the client chooses in a password-reset link sends the reset to the attacker. Behind a balancer that forwards the `Host` header unchanged, leave `ForwardedHost` off: `Host` is already the public one.
- **The nearest proxy's value is read**: the rightmost element of the last line. Behind two proxies, configure the nearest to pass the public host and the whole prefix on (`/api/v1`, not `/v1`).
- **A value that is not a host, or not a clean absolute path, is ignored**: `PublicHost` is then `Host` and `PublicPrefix` is empty. An IPv6 host must be in brackets (`[2001:db8::1]:8443`), and a prefix such as `//evil.example`, which a browser would read as another host, is refused.
- **`Forwarded` (RFC 7239) is not read**, and naming it as `Header` is refused: a proxy that writes one family of headers often passes the other through, so reading both would let the client write the one your proxy does not touch.
- **If the public URL is fixed**, you may keep it in your configuration instead and build links from it, as [`examples/chat`](../../examples/chat/README.md) does with `CHAT_PUBLIC_URL`; the [API document's `servers`](./openapi.md#serving-the-document) are always set that way. **A link that leaves the request, in an email or a push notification, is built from that configuration**: it is often sent from a job that has no request at all, and of the request's headers only `Host`, or the `X-Forwarded-Host` your proxy writes, names your app. `Origin` names the page that sent the request; it is read for a decision about that request (CSRF, a WebSocket's site) and is not the place to take a host from.

Two more things follow from this. A [WebSocket](./websockets.md#choosing-which-sites-may-open-a-socket) compares the `Origin` to the request's `Host`, and to the forwarded host when `ForwardedHost` is set, and never infers the scheme of the connection, so a TLS-terminating balancer that forwards or rewrites the host works without listing your own origin. And a balancer's idle timeout should be shorter than the app's `IdleTimeout` (60 seconds), so the balancer closes first ([limits](./limits.md#timeouts)).

## Serving only your own hosts

**List the hosts your app serves in [`Options.Hosts`](../reference/app.md#options), and a request for any other is a 421 Misdirected Request, before any middleware runs.** Without the list the app answers whatever `Host` a request carries, which is what DNS rebinding needs (a page on another site whose name was made to resolve to your server's address) and what poisons a link built from the `Host` ([ADR 0119](../adr/0119-an-app-that-lists-its-hosts-answers-421-to-any-other-before-its-middleware.md)). Set it when the app is reachable from a browser at an address an attacker's page could aim at: a service on a developer's machine, an admin port on an office network, an app behind an ingress that answers any name.

<!-- compiles: body -->
```go
app = bites.New(bites.Options{Hosts: []string{
	"api.example.com", // the public name, at any port
	"*.example.com",   // tenant.example.com and a.b.example.com, never example.com itself
	"10.0.0.0/8",      // the pod network: a metrics scraper calling the pod's IP
	"localhost",       // kubectl port-forward sends Host: localhost:8080
}})
```

- **What a 421 means**: the request reached the app with a host the list does not hold. Its problem+json names the host (`the host "10.4.0.17:9090" is not one this app serves: Options.Hosts does not list it`), and the Observers see it, so the access log and the metrics show the 421s of a name you forgot. The start-up log has a `hosts` line with the list as it was read.
- **Callers that use the address, not the name**: a Prometheus scrape of `/metrics` sends `Host: <pod IP>:<port>`; list the cluster's pod network as a prefix (`10.0.0.0/8`, or the CIDR your cluster gives pods). A prefix matches an address only, never a name, so `kubectl port-forward`, which sends `Host: localhost:<port>`, needs `localhost`. The kubelet's probes of `/livez` and `/readyz` are answered whatever the host.
- **Behind an ingress or a balancer**, the host that arrives is the one the proxy sends: usually the client's, so list the public names; a proxy set to rewrite `Host` to the upstream's name sends that name instead. `X-Forwarded-Host` is not checked here.
- **Ports**: an entry without a port matches any port, and `api.example.com:8443` matches only a request that sends `:8443`. `:80` and `:443` are refused, since a browser leaves the default port out of `Host`.
- **Entries `New` refuses**, each with what to write instead: an empty entry (an unset variable split on commas), a URL or a path, `*` alone, a `*` that is not the whole first label, an IPv6 address without brackets (`[::1]`), a name that is not ASCII (write its `xn--` form), a prefix of length 0 and an entry listed twice.

## The PROXY protocol

**A TCP balancer (an AWS NLB, HAProxy, nginx's `proxy_protocol`, an ingress in TCP mode) cannot add `X-Forwarded-For`, because it never reads HTTP; it says who the client is with a PROXY protocol header at the start of the connection instead.** Give the listener it connects to [`ProxyProtocol()`](../reference/app.md#proxyprotocol), and name the balancer's networks with `Options.TrustedProxies` as above ([ADR 0058](../adr/0058-the-proxy-protocol-is-turned-on-per-listener-and-accepted-only-from-a-trusted-proxy.md)):

<!-- compiles: decls -->
```go
func serveBehindNLB(ctx context.Context, app *bites.App) error {
	errs := make(chan error, 2)
	go func() { errs <- app.ListenAndServe(ctx, ":8443", bites.ProxyProtocol()) }() // the NLB's target port
	go func() { errs <- app.ListenAndServe(ctx, ":8080") }()                        // the kubelet's probes, no header
	return errors.Join(<-errs, <-errs)
}
```

The client the header names becomes the connection's peer: `Request.RemoteAddr` and `Request.ClientAddr` are the client's address, and a rate limit by address counts the client, not the balancer. Versions 1 and 2 are both read; a health check the balancer makes with a version 2 `LOCAL` header keeps the balancer as the peer.

- **It is per listener.** A balancer speaks it on the port it is configured for, and your orchestrator's probes reach another port without it: give that one its own listener, as above. One port cannot serve both.
- **Only a trusted peer may send it.** A connection from outside `Prefixes` is closed as soon as it is accepted, before anything it sent is read, so a client that reaches the port directly cannot name an address. A trusted peer that sends no header, or a broken one, is closed with nothing written; if every connection is closed, look for the Warn line `a trusted peer did not start its connection with a PROXY header` (the balancer is not set to send one) or `came from a peer that is not a trusted proxy` (your `Prefixes` is stale).
- **Timeouts.** The wait for the header is the connection's idle wait, so a balancer that sends it with the client's first request is fine; once begun, the header must arrive within `HeadTimeout`, or before the TLS handshake within `HandshakeTimeout`.
- **With TLS** the header comes first and the app terminates TLS after it: `app.ListenAndServe(ctx, ":8443", bites.TLS(cfg), bites.ProxyProtocol())`.
- **On a Unix socket**, nginx with `proxy_protocol on` toward `app.Serve(ctx, sock, bites.ProxyProtocol())` (`sock` from `bites.ListenUnix(path, 0o660)`) works when you set `UnixSockets: true` in `TrustedProxies`: a Unix peer has no address to list, so the socket's permission bits are the list. The same field makes `X-Forwarded-For` from a proxy on the Unix socket believed, without the PROXY protocol.

Without `Options.TrustedProxies`, with only Unix peers trusted on a TCP listener, or on a Unix socket without `UnixSockets`, the serving call panics: no peer could send the header.

## Reading the clock

**[`Options.Clock`](../reference/app.md#clock) gives the app the clock its timeouts, access-log durations and [`Timeout`](./first-party-middleware.md#cutting-off-a-slow-handler) route option measure on; it is for tests.** The default is real time, and [`bitetest.NewClock`](../reference/bitetest.md#bitetestnewclock) is a clock that moves only when told to ([ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)).

## The start-up log

**When the app starts serving, it logs each setting on its own line, marked `default` or `custom`.** Read it once after a deploy to see what the process is really running with ([ADR 0026](../adr/0026-no-global-state-and-one-behaviour.md)).

```text
level=INFO msg="bites: settings" setting=naming source=default
level=INFO msg="bites: settings" setting="max body bytes" value=1048576 source=default
level=INFO msg="bites: settings" setting="write timeout" value=30s source=default
level=INFO msg="bites: settings" setting="max connections" value=471852 source=default
level=INFO msg="bites: settings" setting="idle connections park" value=on source=default
```

Each listener adds its own `bites: listening` line with its network, address, whether it is TLS and whether it reads the PROXY protocol. The settings lines cover the head, fields, body, timeouts, the TLS handshake, the effective connection limit (computed from the process's file descriptor limit, not the word "default"), JSON depth, the hosts of `Options.Hosts` (`any` without them), parking, the trusted proxies, the codings and their minimum size when compression is on, the WebSocket limits when the app has a WebSocket route, and each upload route's limits. The [limits page](./limits.md) says what each one does.
