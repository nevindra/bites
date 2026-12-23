# Deploying

**Run an app with `app.ListenAndServe`, serve TLS with certificates you can reload, read the client's address behind a balancer, and decide who compresses.**

**Reference:** [`App.Check`, `App.ListenAndServe`, `App.Serve`, `Options`](../reference/app.md), [health and readiness](../reference/observability.md#health-readiness-and-the-shutdown-delay) · **Design:** [The engine](../design/engine.md), [observability](../design/observability.md)

bites has its own HTTP/1.1 engine and an app holds no global state. Deploying is a few lines of your own `main`. Settings that differ between environments (an address, a pool size, a key) are read by the [configuration module](./configuration.md).

## Listening on a port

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
`app.ListenAndServe(ctx, addr)` serves until `ctx` ends, drains within `Options.ShutdownGrace` (**25 seconds**), and returns once everything has stopped.

- It runs [`app.Check`](../reference/app.md#appcheck) first. Every route mistake is returned at once, with its line, before a port is bound.
- It returns nil after a clean stop, and an address already in use at once.
- To print the mistakes yourself, or to check in CI without serving, call `app.Check()` and read the [`RegistrationErrors`](../reference/app.md#registrationerrors).

[What happens when the context ends](#shutting-down-without-dropping-requests) is below. Everything an app is built with is one [`Options`](../reference/app.md#options) struct given to `bites.New`. A zero field keeps its default.

[`app.Serve(ctx, ln)`](../reference/app.md#appserve) does the same on any `net.Listener`. Use it for a listener you made yourself (a systemd socket, say). [A test serves over memory](./testing.md) the same way.

The first `Check` freezes the routes. Adding a route, middleware or Provider afterwards panics.

## Several listeners and a Unix socket

One app serves on as many listeners as you start with one context. Ending that context drains every one of them. Call `ListenAndServe` or `Serve` once per listener, each on its goroutine.

<!-- compiles: decls -->
```go
func serveAll(ctx context.Context, app *bites.App, cfg *tls.Config) error {
	sock, err := bites.ListenUnix("/run/app/app.sock", 0o660)
	if err != nil {
		return err
	}
	errs := make(chan error, 3)
	go func() { errs <- app.ListenAndServe(ctx, ":8080") }()                 // the orchestrator's probes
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
- Plain and TLS, TCP and Unix may be mixed. They share the routes and `MaxConns`.
- Components start before the first listener serves and stop after the last has drained.
- Each listener logs one line as it starts: `bites: listening network=unix addr=/run/app/app.sock tls=false proxy_protocol=false`.
- When one listener fails while the app serves, the app stops. Its error is returned and the others drain within `ShutdownGrace`.

### Unix sockets

[`bites.ListenUnix(path, perm)`](../reference/app.md#listenunix) makes the socket file with the permission bits you give, and removes it when it closes.

- Connecting needs write permission. `0o660` lets the process's group connect: put the proxy's user in that group.
- A socket left behind by a crashed process is removed first. A socket another process answers on, or a file that is not a socket, is an error and is left alone.
- A Unix connection parks when idle and is watched for a client that leaves, as a TCP one is.
- It has no peer address: `Request.RemoteAddr()` is the zero `netip.AddrPort`. To log client addresses, use the proxy's headers, believed when `TrustedProxies.UnixSockets` is set, or [the PROXY protocol](#the-proxy-protocol).

## Serving HTTPS

[`bites.TLS(cfg)`](../reference/app.md#tls) serves a listener over a `*tls.Config`. Loading the certificate is your job.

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
The engine wraps each accepted connection with `crypto/tls`. The handshake runs on the connection's own goroutine, within `Limits.HandshakeTimeout` (**10 seconds**) before the first request.

Only HTTP/1.1 is negotiated until the HTTP/2 engine exists. A config is refused with a panic, before anything is served, when it:

- is nil;
- has no certificate source (`Certificates`, `GetCertificate` or `GetConfigForClient`);
- offers an application protocol other than `http/1.1` (and `acme-tls/1`, below) in `NextProtos`.

`h2` is the one that matters: a client that agreed to it would be sent HTTP/1.1 it cannot read. Leave `NextProtos` empty unless you use an ACME client.

```text
TLS: the TLS config has no certificate: set Certificates, GetCertificate or GetConfigForClient
	registered at main.go:30
```

## Renewing the certificate without a restart

Give the config a [`Certs`](../reference/app.md#certs)'s `GetCertificate`, and call `Reload` when the files change.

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
- Handshakes during a reload finish with the old certificate. The next ones get the new one.
- Open connections, WebSockets included, are not touched.
- A reload that fails (a file half written, a key that is not the certificate's, a certificate already expired) returns its error, and the old certificate goes on serving.
- Nothing watches the files for you. SIGHUP, a ticker or the hook of the tool that renews them triggers the reload.
- Leave `Certificates` empty in that config.

## Certificates from an ACME CA

An ACME client's `GetCertificate`, autocert's for one, works with `acme-tls/1` in `NextProtos`.

<!-- compiles: body -->
```go
m := &autocert.Manager{Prompt: autocert.AcceptTOS, HostPolicy: autocert.HostWhitelist("api.example.com"), Cache: autocert.DirCache("certs")}
app.ListenAndServe(ctx, ":443", bites.TLS(&tls.Config{GetCertificate: m.GetCertificate, NextProtos: []string{"http/1.1", acme.ALPNProto}}))
```

The CA's tls-alpn-01 validation is answered by the handshake itself, and its connection is closed at once. Every other client still gets HTTP/1.1. Listing `acme-tls/1` with only static `Certificates` panics, since nothing could answer the challenge.

## HTTP/2 today, from a net/http server

The engine speaks HTTP/1.1. Its own HTTP/2 waits on the [roadmap](../roadmap.md) (item 15). To serve HTTP/2 now, put the app behind a `net/http` server with [`stdhttp.Handler`](../reference/stdhttp.md#stdhttphandler).

`net/http` terminates TLS and speaks h2 to the client. It hands each request to the app as HTTP/1.1 over a connection in memory. The app's limits, middleware, refusals and problem+json are the ones it has on its own listener. See [mounting an http.Handler](./mounting-net-http.md#serving-the-app-from-a-nethttp-server).

It is a slow path: about **64 allocations** a request instead of 2, and about **5 µs** a typed GET on a Ryzen 7 9700X ([the reference](../reference/stdhttp.md#stdhttphandler)). Most deployments do not need it. A load balancer that speaks HTTP/2 to browsers and HTTP/1.1 to the app gives the same result at no cost.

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
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/stdhttp"
)

func main() {
	app := bites.New()
	app.Use(middleware.SecurityHeaders())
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
The app has no `Shutdown` of its own, so an app served only through `Handler` is never drained. Give it a listener with `ListenAndServe` and end that context after `net/http` has finished. Here that listener is on an internal port, where the orchestrator's probes and a metrics scraper also go. From then on `Handler` answers 503 problem+json (`TestAnAppServedThroughHandlerStopsWhenTheContextOfItsOwnListenerEnds`).

What changes behind `net/http`, each found by a test in `stdhttp/recipes_test.go` unless it says otherwise:

- **A client gets HTTP/2 and the app's answer** (`TestAnAppServedByANetHTTPServerWithTLSAndHTTP2AnswersOverHTTP2ButSeesSchemeHTTP`).
- **The app sees no TLS, so [`Request.Scheme`](../reference/middleware.md#requestscheme) is `"http"`.** `SecurityHeaders` sends no `Strict-Transport-Security` (its other headers are sent). [`Request.PublicURL`](../reference/middleware.md#requestpublicurl) builds `http://` links. The wrapper above sends HSTS itself, and the app's headers reach the client beside it (`TestHSTSSetByTheNetHTTPWrapperReachesTheClientBesideTheAppsHeaders`).
- **The CSRF cookie is unchanged.** Its `Secure` attribute and `__Host-` prefix come from its options, not from the scheme (the test reads the CSRF cookie; the session cookie is set the same way, read from the code).
- **The `otel` module's span records the scheme `http`** (read from the code).
- **[`Request.VerifiedChains`](../reference/middleware.md#requestverifiedchains) is always empty**, read from the code rather than a test. A client certificate `net/http` verified does not reach the app, so serve [mTLS](#client-certificates-mtls) from the app's own `bites.TLS` listener.
- **A WebSocket route still works.** A request over HTTP/2 cannot carry `Upgrade`, and Go's server leaves the extended CONNECT of RFC 8441 off. A WebSocket client opens an HTTP/1.1 connection to the same TLS port, where `Handler` takes the connection over and the upgrade is a 101 (Go's client does it by itself). A `ResponseWriter` that cannot hijack gets a 501 problem+json.
- **Trailers are dropped**, so this is no way to serve gRPC (roadmap item 16).

A certificate from ACME is `net/http`'s to get here. The TLS is `net/http`'s, so the server's `TLSConfig` can be [autocert](https://pkg.go.dev/golang.org/x/crypto/acme/autocert)'s: `srv.TLSConfig = m.TLSConfig()` with `srv.ListenAndServeTLS("", "")`. It offers h2 and answers the tls-alpn-01 challenge.

- That is proved only by the static certificate of the test, not run against a certificate authority.
- It adds `golang.org/x` to your application, never to bites.
- Without HTTP/2, the app's own listener takes autocert's `GetCertificate` directly, [above](#certificates-from-an-acme-ca).

## Client certificates (mTLS)

Ask for client certificates with the config's `ClientAuth` and `ClientCAs`. Read the verified client in a Provider with [`Request.VerifiedChains`](../reference/middleware.md#requestverifiedchains).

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
`crypto/tls` does the verifying. The request offers only chains it verified, never a certificate that was asked for and not checked.

A config that verifies client certificates with no `ClientCAs` panics: `crypto/tls` would then accept a certificate from any public CA. Revocation is not checked. A `VerifyPeerCertificate` of your own can check it.

## Shutting down without dropping requests

`app.ListenAndServe` serves until the context you give it ends, then drains. It returns only once the drain and the [Components](#services-that-live-as-long-as-the-app)' stops are over.

<!-- compiles: decls -->
```go
// serve is what main calls; its error is a mistake in a route, an address in use, or a grace that ran out.
func serve(app *bites.App) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return app.ListenAndServe(ctx, ":8080")
}
```
The framework installs no signal handler. The context comes from `signal.NotifyContext` in your `main`, because a library that takes over signals surprises the program that embeds it.

The drain takes at most [`Options.ShutdownGrace`](../reference/app.md#options), **25 seconds** when zero.

When the context ends the app:

1. Fails readiness and waits `Options.ShutdownDelay`.
2. Stops accepting.
3. Closes idle connections at once.
4. Lets requests in flight finish, marking their connections `Connection: close`.

Each [`Service`](../reference/app.md#service)'s `Drain` runs beside steps 2 to 4, in the same grace. [gRPC](./grpc.md#deploying) drains this way.

Then:

- A [live stream](./streaming.md#ending-streams-when-the-client-leaves-or-the-server-stops) (an `Events`, or a `Stream` with `Live` set) has its context cancelled with the cause `ErrServerClosed`, so a deploy does not wait the full grace for it. A plain `Stream`, a large download, drains.
- Every [WebSocket](./websockets.md#closing-and-the-1001-at-shutdown) is sent a close with status 1001, each after a short random delay so clients do not reconnect in the same millisecond. [How wide that delay is](#spreading-the-websocket-closes-of-a-rolling-deploy) is yours to set.
- When the grace runs out first, whatever is still open is closed and its context cancelled. `ListenAndServe` returns an error that says so and wraps `context.DeadlineExceeded` (found with `errors.Is`).

Pick a grace shorter than your orchestrator's kill timeout. Kubernetes' default is 30 seconds, and the default grace is 25.

- The grace is all of the drain's time: the [shutdown delay](#health-readiness-and-the-shutdown-delay), the drain and the Components' stops spend it.
- `bites.New` panics for a grace under twice `Options.ShutdownDelay`, because the delay is bounded by half of it.
- `ListenAndServe` panics for a nil context.

A context that is already done stops the app at once. A test drains with [`bitetest.Client.Shutdown`](../reference/bitetest.md#bitetestclientshutdown). A `ListenAndServe` after the app has stopped returns [`ErrServerClosed`](../reference/app.md#errserverclosed).

## Spreading the WebSocket closes of a rolling deploy

During a rolling deploy every WebSocket of the old instance reconnects to the instances that remain. [`Options.WebSocketCloseSpread`](../reference/websocket.md#optionswebsocketclosespread) sets the longest window over which the drain spreads those closes.

The window is 1 ms a socket, at most the spread (**3 seconds** when you give nothing), and at most half of what is left of the grace. With 20,000 sockets the default tells about 6,700 clients a second to leave. If the instances that stay cannot take that, give a wider window:

<!-- compiles: decls -->
```go
func newChatApp() *bites.App {
	return bites.New(bites.Options{WebSocketCloseSpread: 10 * time.Second})
}
```
- **It is a ceiling, not a delay.** 2,000 sockets under 10 seconds are still spread over 2 seconds, so a small deploy is not slowed.
- **Give `ShutdownGrace` more than twice the spread**, counted from when the drain starts: [`Options.ShutdownDelay`](../reference/observability.md#optionsshutdowndelay) and the Components' stops spend the grace too. Set the orchestrator's grace period to match (`terminationGracePeriodSeconds` in Kubernetes).
- **Read the log.** The drain logs `bites: shutdown: WebSocket Close 1001 spread` with the `sockets`, the `window` it used and the `asked` window. When half of the grace cut the window, it is a warning that says so. The cure is a longer grace period, not a larger spread.
- **Clients still decide when they arrive.** Write them to reconnect with a back-off and jitter of their own. A client that retries at once undoes the spread.
- `WebSocketCloseSpread` is not `Options.ShutdownDelay`. The delay keeps the listener open for a balancer that learns late. The spread paces the clients leaving.
- `New` panics for a negative window.

## Services that live as long as the app

A database pool, a queue consumer, a scheduler or a registry entry lives exactly as long as the app. Give it to [`app.Manage`](../reference/app.md#appmanage). The app migrates, checks and runs it before any route is served, and stops it after the drain.

A [`Component`](../reference/app.md#component) is a value with a `ComponentName` and one or more of these methods: `Run(ctx) error`, `Check(ctx) error`, `Ready() bool`, `Migrate`, `Migrations` and `Close() error`. The log and the errors call it by its name. The app finds the other methods by assertion, so there is nothing to wrap. A value with no `ComponentName` does not compile. You write no ordering around `ListenAndServe`.

<!-- compiles: decls -->
```go
// Pool is a Component: it checks its database at start and closes it at stop.
type Pool struct{ db *sql.DB }

func (p *Pool) ComponentName() string           { return "pool" }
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

func (c *Consumer) Ready() bool           { return c.connected.Load() }
func (c *Consumer) ComponentName() string { return "orders-consumer" }

func newOrdersApp(pool *Pool, queue *Consumer) *bites.App {
	app := bites.New()
	app.Manage(pool, queue) // the pool first: it stops last
	return app
}
```
- **`Migrate`, then `Check`, then `Run`** happen once the address is bound, in the order you gave the Components to `Manage`. An address in use is returned before any Component starts. Meanwhile the app answers only the health paths, and every route is a 503 until the last `Run` has started (see [health](#health-readiness-and-the-shutdown-delay)).
- **`Run` blocks until its `ctx` ends**, on a goroutine of its own. The `ctx` is the Component's life, cancelled when the drain is over. A `Run` that returns before that, with an error or nil, stops the app, and `ListenAndServe` returns the error naming the Component.
- **A `Check` that fails stops what started, in reverse.** `ListenAndServe` returns the error naming the Component, and `errors.Is` and `errors.As` see the cause. The app never serves without a Component it was written to have.
- **`Ready` is the AND of the Components'.** `/readyz` is 503 while one returns false, and from the moment the drain starts. It is called on every probe, so it reads a flag and does no I/O.
- **`Close` runs after the drain, in the reverse of the order you gave the Components**, so give the pool before the worker that uses it. Requests in flight can still use every Component. The `Run`s are cancelled and waited for first.
- **`ListenAndServe` returns only after the stops have finished**, so `main` returning does not cut them. A function that ignores its context is abandoned and logged when the grace ends.
- **[`Options.ComponentTimeout`](../reference/app.md#options)** (**30 seconds** by default) bounds `Migrate`, `Check` and a start, and a stop called with a context already done.
- **A store or broker left out of `Manage` is refused** by `app.Check`, with what it loses and the line to add. A cache or a Topic broker has no route to check, so it logs one Warn at first use. `bitetest.New` does neither.

A Component's `Run` or `Close` must not wait for the drain it is part of. For what has no type of its own, give a [`bites.Service`](../reference/app.md#service): a name with `Start`, `BeforeShutdown`, `Drain` and `Stop` functions.

### A listener of your own

Give a server the app does not run a `Drain`, so it stops accepting when the app does.

<!-- compiles: decls -->
```go
// adminServer is a second server, on a listener of its own.
func adminServer(srv *http.Server, ln net.Listener) bites.Service {
	return bites.Service{
		Name: "admin",
		Start: func(context.Context) error {
			go srv.Serve(ln)
			return nil
		},
		Drain: srv.Shutdown,
		Stop:  func(context.Context) error { return srv.Close() },
	}
}
```

- It serves through `Options.ShutdownDelay`, as the app does.
- Every `Drain` and the app's own drain run at once, and the first `Stop` waits for them all.
- `Stop` also runs without a `Drain` before it: a failed start, the end of a test.

### Periodic work and a background worker

[`job.Every`](../reference/app.md#jobevery) calls a function once per interval for the life of the app. [`job.Worker`](../reference/app.md#jobworker) runs a function on its own goroutine until the app stops. Both return a [`Task`](../reference/app.md#jobtask) for `app.Manage`. A `Task` that is not given to it never runs, and [`bites vet`](../reference/tools.md#bites-vet) reports one made and dropped.

<!-- compiles: decls -->
```go
func registerBackground(app *bites.App, db *Rows, outbox chan string) {
	app.Manage(job.Every("purge-deleted", time.Hour, func(ctx context.Context) error {
		return db.PurgeDeletedBefore(ctx, bites.Now(ctx).AddDate(0, 0, -30))
	}))
	app.Manage(job.Every("meeting-check", time.Minute, func(ctx context.Context) error {
		return db.NotifyStarting(ctx, bites.Now(ctx))
	}))
	app.Manage(job.Worker("mailer", func(ctx context.Context) error {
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
Use `Every` for a sweep of expired rows, a purge of rows deleted more than 30 days ago, or a check each minute for meetings that start. Use `Worker` for a loop of your own, such as a consumer of a channel.

- **The first call of `Every` is one interval after the app started serving, not at start.** A start never waits for the work, and a deploy of many instances does not run every sweep at once.
- **To run right after the start** (warm a cache, reconcile what a crash left behind), give `job.EveryOptions{AtStart: true}` as the last argument. That call runs on the Task's goroutine, so the start does not wait for it, and the stop cancels it like any other call.
- **Calls are serial.** A run longer than the interval delays the next and never overlaps it. The ticks it missed are dropped, not run in a burst, and the log says at Warn how many (`bites: job took longer than its interval`).
- **With several instances each runs the job.** Make it safe to run twice: a `DELETE` of old rows is, a mail is not. Guard a mail with a row lock or a claim in the database.
- **An error from the function is logged at Warn and the loop goes on.** A panic is recovered, logged at Error, and the loop goes on.
- **A `Worker` that returns before the app stops**, with an error or nil, or panics, is logged at Error with its name and is not restarted. Loop inside it when it must survive.
- **`ctx` is the Task's life.** `bites.Now(ctx)` and `bites.Logger(ctx)` read the app's clock and logger. The stop cancels `ctx` and waits for a call in progress, so pass it to the database call. A call that ignores it is abandoned and logged when the grace ends.
- **There is no jitter option.** For a schedule at a time of day, use [`job.Cron`](#a-schedule-at-a-time-of-day).

### Roles of a generated application

An application written by `bites new` runs as one of three roles, chosen by the first argument:

| Role | Runs |
|---|---|
| `serve` (the default) | HTTP and the background work |
| `web` | HTTP only |
| `work` | the job queue and the schedules, with `/livez` and `/readyz` and no route |

Put the role in the container's command, not in the image, so one image is both: `command: ["/app", "web"]` and `command: ["/app", "work"]` in Kubernetes, `args` after the entrypoint.

- Both probe `/readyz` on `APP_LISTEN` and take the same settings.
- Both apply the migrations at start under a lock, so starting them together applies each version once.
- Scale `web` with traffic and `work` with the queue. A `work` at zero stops the jobs and nothing else.
- Run `app check` with the production settings before a deploy. It reports, one line each, what the development defaults leave undone, and exits 1 if any.

### A schedule at a time of day

[`job.Cron`](../reference/app.md#jobcron) calls a function at the times of a cron expression, read in the time zone the spec starts with, on every instance that registers it. Use it for a report at 02:30, a digest on weekdays at nine, a purge every night. Use `Every` for an interval.

<!-- compiles: decls -->
```go
func registerSchedules(app *bites.App) {
	app.Manage(job.Cron("daily-report", "CRON_TZ=Asia/Jakarta 30 2 * * *", func(ctx context.Context) error {
		return buildReport(ctx, job.ScheduledAt(ctx))
	}))
	app.Manage(job.Cron("digest", "CRON_TZ=Asia/Jakarta 0 9 * * mon-fri", func(ctx context.Context) error {
		return sendDigest(ctx)
	}))
}

func buildReport(context.Context, time.Time) error { return nil }
func sendDigest(context.Context) error             { return nil }
```
- **The spec is the five fields of cron** (minute, hour, day of month, month, day of week) or `@daily`, `@hourly`, `@weekly`, `@monthly`, `@yearly`.
- **Each field takes** `*`, numbers, ranges, lists and steps (`*/15`, `10-40/10`). Months and days may be `jan` and `mon`.
- **A step is at most the size of its field.** `*/90` in the minute field is refused. For every 90 minutes, use `job.Every`.
- **When both the day of month and the day of week are given**, a day matches either.
- **A day field that starts with `*`** (`*/2` too) makes a day match both: `0 0 */2 * mon` is the Mondays with an odd date.
- **Not supported:** seconds, `?`, `L`, `W`, `#` and `@every`.
- **A wrong spec panics at the call** and names the field and what to write: `spec "CRON_TZ=UTC 0 25 * * *" is not a schedule: hour "25": 25 is outside 0-23`.
- **The time zone is the first word of the spec and is required**: `"CRON_TZ=Asia/Jakarta 30 2 * * *"`, or `CRON_TZ=UTC`. A spec with no zone, `CRON_TZ=Local` and a name that does not load are refused, since the same spec is a different schedule on another machine's zone.
- **The zone is read from the machine's zoneinfo**, which a slim image does not have. Put `import _ "time/tzdata"` in the main package or build with `-tags timetzdata`. The refusal for a zone that does not load names it.
- A [`Kind.Cron`](../reference/pgjobs.md#pgjobskindcron) takes the same spec, named by its kind.
- **A time of day runs once on the nights the clocks change.** On the night 02:00 becomes 03:00, `30 2 * * *` runs at 03:00, not never. On the night 02:00 becomes 01:00, `30 1 * * *` runs at its first 01:30, not twice.
- **A spec that runs every hour** (`@hourly`, `*/15 * * * *`) follows the clock: the skipped hour has no run and the repeated hour has two.
- **There is no run at start.** The first run is the first time after the app started serving, and the start-up line says when (`bites: job scheduled`, with `next` in the job's zone). A job that must also run at start is an `Every` with `AtStart`.
- **A run still going when the next is due is skipped and logged, never queued** (`bites: job skipped: its last run is still going`).
- **A time that passed while the machine was suspended or the clock stepped forward** is skipped and logged too, never made up in a burst or run late. A clock set back never repeats a run.
- **An error is logged at Warn and a panic at Error**, and the schedule goes on.
- **It runs on every instance that registers it, and there is no lock.** Three instances run the job three times each time, and an instance that is down misses it. That is right for what each instance does for itself (a sweep of what is expired, a cache refreshed in memory).
- **A schedule that must run once across instances** is a [`Kind.Cron`](../reference/pgjobs.md#pgjobskindcron) of `pg/jobs`. It enqueues one job for each time, a worker claims it under a lease, and a failed run is retried.
- **A job that runs on several instances is made safe to run twice.** Key the write on `job.ScheduledAt(ctx)`, the time the run was due (an `INSERT ... ON CONFLICT DO NOTHING` of it, or a row lock). It is the same value on every instance and on a retry, whatever the clock says.
- **Test it with `bitetest.Clock`.** Start the app with `bitetest.New`, advance the clock to the time and wait for the job. `bitetest.NewClock` reads 2026-01-01 00:00 UTC, and a job set for a later time is reached by `Advance`.

## Health, readiness and the shutdown delay

Health is on by default: the app answers `/livez` and `/readyz` with no setting.

- [`Options.Health`](../reference/observability.md#health) renames the paths or turns them off.
- [`Options.ShutdownDelay`](../reference/observability.md#optionsshutdowndelay) keeps serving for a moment after the drain starts, so a balancer stops sending before the listener closes.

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
- `/readyz` is 200 `ok` while the app wants traffic. It is a 503 problem+json from the moment the drain starts, or while a Component's [`Ready`](../reference/app.md#readier) returns false (a cache still warming, a broker disconnected).
- Both are answered before app middleware, so an auth middleware does not refuse a probe and a rate limiter does not count one.
- Both are not in the API document, not in the access log and not in the metrics.
- A route registered at a health path is refused by `Check`, naming both.
- While a Component starts (a migration, a cache warm-up), the app already accepts connections: `/livez` is 200, `/readyz` is a 503 problem+json naming the Component still starting, and every other request is a 503 problem+json with `Retry-After: 1`. No route runs before the last Component has started. A `startupProbe` is not needed for a slow migration; a failed start stops the app as before.

```http
GET /readyz HTTP/1.1
Host: api.example.com

HTTP/1.1 503 Service Unavailable
Content-Type: application/problem+json

{"title":"Service Unavailable","status":503,"detail":"the app is shutting down"}
```

Readiness checks no dependency. A readiness that pinged Postgres would take every replica out of the balancer at once when Postgres blips, turning a database outage into an outage of the whole API. A Component whose `Ready` pings the database does that if you want it anyway.

Set the delay behind any balancer. Kubernetes removes a terminating pod's endpoint, and kube-proxy and the ingress apply that some seconds later. An AWS target group notices a failed readiness only after its interval times its threshold.

- During the delay the listener is open and requests are served as usual, with readiness failing. Every answer carries `Connection: close`, so the balancer's pooled connections retire one answer at a time instead of being reset when the idle ones close. Then the app drains as above.
- The default is **0**, because only you know the balancer's lag; a rolling deploy with 0 drops requests. A [generated app](./new-application.md#the-settings) reads `APP_SHUTDOWN_DELAY`, **5 seconds** by default.
- The delay is bounded by half of `ShutdownGrace`. With a 25-second grace and a 5-second delay the drain still has 20 seconds.
- It runs on the app's clock, so a test moves a `bitetest.Clock` instead of waiting.

## Compressing responses

Compression is off by default. Leave it off when a load balancer or CDN in front of the app compresses.

[`Options.Compression`](../reference/app.md#options) turns it on with the encoders you list, in your order of preference. The engine compresses a body of at least `MinSize` bytes with the one the request's `Accept-Encoding` weighs highest.

gzip is in the core. zstd and brotli are modules, so the core keeps no dependency and you add only what you use:

```sh
go get github.com/nevindra/bites/modules/brotli github.com/nevindra/bites/modules/zstd
```

<!-- compiles: decls -->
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

The order matters for every browser. A browser sends `Accept-Encoding: gzip, deflate, br, zstd`, every coding with the same weight, so the first of your list it accepts wins. A client that weighs them (`gzip;q=1, br;q=0.5`) gets its heaviest.

Brotli first, then zstd, then gzip is the order the measurements give. On JSON, brotli at the module's level made answers **14 to 42%** smaller than gzip and zstd **8 to 29%** smaller, each at about gzip's CPU. curl and most client libraries ask for gzip only, or nothing, and get that.

With gzip alone, `&bites.Compression{}` with no `Encoders` is the short form:

<!-- compiles: decls -->
```go
func newGzipped() *bites.App {
	return bites.New(bites.Options{Compression: &bites.Compression{MinSize: 2 * bites.MinCompressSize}})
}
```
- **`MinSize` is 1 KiB when zero** ([`MinCompressSize`](../reference/app.md#mincompresssize)) and cannot be lower. Under about 1.2 KiB an answer fits one TCP segment, so compressing saves bytes and no packets.
- **A lower value panics, and so does an encoder listed twice.**
- **The levels are fixed:** gzip at `BestSpeed`, zstd at its fastest with a 1 MiB window, brotli at level 1.
- **The engine compresses the finished body**, so a middleware sees the uncompressed answer.
- **A [stream](./streaming.md#what-a-stream-cannot-do) and a file are never compressed.**
- **Every answer carries `Vary: Accept-Encoding`**, and a strong `ETag` is weakened on a compressed one.

Turn it on when the app answers browsers directly with JSON lists above a kilobyte or two. Leave it off in two cases:

- Behind a compressing balancer, where it would compress twice.
- When the CPU is the scarce resource. It costs about **3 to 45 microseconds** on every answer of 1 to 64 KiB, paid per compressed response, not hidden in the allocation budget.

**BREACH:** An answer that reflects a secret (a CSRF token, a session id) next to text an attacker chose can leak the secret through the compressed length, whatever the coding. Do not compress such pages, or set `Cache-Control: no-transform` on them, which the engine respects.

## Idle connections and memory

A connection idle for **100 ms** is parked on the engine's epoll and its goroutine ends. That takes about **2 KB** off every idle connection. Bytes arriving give it a goroutine again.

Parking is used only where it can be: Linux, TCP and Unix sockets. The cost is a goroutine start and an epoll registration when a parked connection is woken.

[`Options.NoParking`](../reference/app.md#options) keeps every idle connection on a goroutine of its own, as before parking. Use it to compare against parking, or to go back should it misbehave. The start-up log then says `idle connections park` is `off`.

## Logging

[`Options.Logger`](../reference/app.md#options) sets the `slog.Logger` for the start-up settings, handler errors and recovered panics. The default is `slog.Default()`.

<!-- compiles: decls -->
```go
func newLogged() *bites.App {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	return bites.New(bites.Options{Logger: logger})
}
```
- An error that a handler returns without a status is a 500 with no detail to the client. The real reason is logged with the method and path.
- A panic is recovered, logged with its stack and answered 500.
- One log line per request is the [`AccessLog`](./first-party-middleware.md#logging-each-request) Observer's. Metrics and traces are on [the observability page](./observability.md).

## Behind a load balancer

No proxy is trusted by default. The client address is the socket's, and `X-Forwarded-For` is just a header. A client cannot forge its address or scheme. Behind a balancer, [`Request.RemoteAddr`](../reference/middleware.md#requestremoteaddr) is the balancer's address.

The first time a request from a peer that is not listed carries `X-Forwarded-For`, `X-Real-IP` or `Forwarded`, the app logs one Warn naming the peer and the header. The header is still ignored. If the peer is your balancer, name it:

Name your balancers with [`Options.TrustedProxies`](../reference/app.md#trustedproxies). From then on:

- [`Request.ClientAddr`](../reference/middleware.md#requestclientaddr) is the client's address read from `X-Forwarded-For`, but only for a connection that comes from one of those networks.
- [`Request.Scheme`](../reference/middleware.md#requestscheme) believes their `X-Forwarded-Proto`.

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
The header is read **from the right**. Each proxy appends the address it saw, so the rightmost element was written by your nearest balancer and the leftmost by whoever sent the request first, which may be a client lying. The walk skips your own balancers and stops at the first address that is not one of them.

A client that sends `X-Forwarded-For: 1.2.3.4` through your balancer arrives as `1.2.3.4, 198.51.100.9`, and `ClientAddr` is `198.51.100.9`, its real address. A client that talks to the app directly is its own address, whatever it sends.

- **Behind a CDN and a balancer**, list both ranges. If the CDN publishes a new range and your list is stale, `ClientAddr` is a CDN edge's address. Clients behind that edge share a rate-limit bucket, and none of them can choose its own.
- **Behind a CDN that writes one address** (`CF-Connecting-IP`, `Fly-Client-IP`), give that as `Header`. It is read only from a trusted peer.
- **On Kubernetes**, trusting the ingress pods' range trusts every pod in it: a pod that calls the service directly can name any address. Trust the narrowest range you can.
- **A prefix of length 0** (`0.0.0.0/0`) is refused: it would let every client name any address.

Rate limiting by address keys on `ClientAddr`, and HSTS is sent only when `Scheme` is `https` ([security](./security.md)).

### Links the client follows

A link must name the host and path the client used, not the ones the proxy forwarded to. A proxy that serves the app at `https://api.example.com/api` and forwards to `http://chat.internal:8080` without the `/api` makes a `Location: /rooms/7` point at `https://api.example.com/rooms/7`, which is not the app.

Tell the app that your proxies write `X-Forwarded-Host` and `X-Forwarded-Prefix`. Build links with [`Request.PublicURL`](../reference/middleware.md#requestpublicurl) or [`Request.PublicPrefix`](../reference/middleware.md#requestpublicprefix), usually in a Provider:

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
- **Turn on only what your proxy replaces.** Both are off by default, even for a trusted proxy. A client-chosen host in a password-reset link sends the reset to the attacker. Behind a balancer that forwards `Host` unchanged, leave `ForwardedHost` off.

  When `Options.Hosts` is set, an `X-Forwarded-Host` it does not list is ignored. Without `Hosts`, `PublicURL` repeats the `Host` the client sent and the app logs a warning at start, so set `Hosts` first. `Check` refuses a route behind `SignedURL` while `Hosts` is nil.
- **The nearest proxy's value is read**: the rightmost element of the last line. Behind two proxies, configure the nearest to pass the public host and the whole prefix on (`/api/v1`, not `/v1`).
- **A value that is not a host, or not a clean absolute path, is ignored.** `PublicHost` is then `Host` and `PublicPrefix` is empty. An IPv6 host must be in brackets (`[2001:db8::1]:8443`). A prefix such as `//evil.example`, which a browser would read as another host, is refused.
- **`Forwarded` (RFC 7239) is not read**, and naming it as `Header` is refused. A proxy that writes one family of headers often passes the other through, so reading both would let the client write the one your proxy does not touch.
- **If the public URL is fixed**, keep it in your configuration and build links from it, as [`examples/chat`](../../examples/chat/README.md) does with `CHAT_PUBLIC_URL`. The [API document's `servers`](./openapi.md#serving-the-document) are always set that way.
- **A link that leaves the request**, in an email or a push notification, is built from that configuration. It is often sent from a job that has no request at all. Of the request's headers only `Host`, or the `X-Forwarded-Host` your proxy writes, names your app.
- **`Origin` is not the place to take a host from.** It names the page that sent the request. Read it for a decision about that request (CSRF, a WebSocket's site).

Two more things follow:

- A [WebSocket](./websockets.md#choosing-which-sites-may-open-a-socket) compares the `Origin` to the request's `Host`, and to the forwarded host when `ForwardedHost` is set. It never infers the scheme of the connection, so a TLS-terminating balancer that forwards or rewrites the host works without listing your own origin.
- The cap on [WebSockets per client address](./websockets.md#limits-slow-readers-and-heartbeats) counts `Request.ClientAddr`. Without `TrustedProxies` every client behind the balancer is the balancer's address and shares one cap of **64**, so list the balancer.
- A balancer's idle timeout should be shorter than the app's `IdleTimeout` (**60 seconds**), so the balancer closes first ([limits](./limits.md#timeouts)).

## Serving only your own hosts

List the hosts your app serves in [`Options.Hosts`](../reference/app.md#options). A request for any other is a **421 Misdirected Request**, before any middleware runs.

Without the list the app answers whatever `Host` a request carries. That is what DNS rebinding needs (a page on another site whose name was made to resolve to your server's address), and it poisons a link built from the `Host`.

Set it when the app is reachable from a browser at an address an attacker's page could aim at: a service on a developer's machine, an admin port on an office network, an app behind an ingress that answers any name.

<!-- compiles: body -->
```go
app = bites.New(bites.Options{Hosts: []string{
	"api.example.com", // the public name, at any port
	"*.example.com",   // tenant.example.com and a.b.example.com, never example.com itself
	"10.0.0.0/8",      // the pod network: a metrics scraper calling the pod's IP
	"localhost",       // kubectl port-forward sends Host: localhost:8080
}})
```
- **What a 421 means**: the request reached the app with a host the list does not hold. Its problem+json names the host (`the host "10.4.0.17:9090" is not one this app serves: Options.Hosts does not list it`).
- **The Observers see it**, so the access log and the metrics show the 421s of a name you forgot. The start-up log has a `hosts` line with the list as it was read.
- **Callers that use the address, not the name**: a Prometheus scrape of `/metrics` sends `Host: <pod IP>:<port>`. List the cluster's pod network as a prefix (`10.0.0.0/8`, or the CIDR your cluster gives pods).
- **A prefix matches an address only, never a name.** `kubectl port-forward` sends `Host: localhost:<port>`, so it needs `localhost`.
- **The kubelet's probes** of `/livez` and `/readyz` are answered whatever the host.
- **Behind an ingress or a balancer**, the host that arrives is the one the proxy sends: usually the client's, so list the public names. A proxy set to rewrite `Host` to the upstream's name sends that name instead. `X-Forwarded-Host` is not checked here.
- **Ports**: an entry without a port matches any port, and `api.example.com:8443` matches only a request that sends `:8443`. `:80` and `:443` are refused, since a browser leaves the default port out of `Host`.

`New` refuses these entries, each with what to write instead:

- an empty entry (an unset variable split on commas);
- a URL or a path;
- `*` alone, or a `*` that is not the whole first label;
- an IPv6 address without brackets (`[::1]`);
- a name that is not ASCII (write its `xn--` form);
- a prefix of length 0;
- an entry listed twice.

## The PROXY protocol

A TCP balancer (an AWS NLB, HAProxy, nginx's `proxy_protocol`, an ingress in TCP mode) cannot add `X-Forwarded-For`, because it never reads HTTP. It says who the client is with a PROXY protocol header at the start of the connection instead.

Give the listener it connects to [`ProxyProtocol()`](../reference/app.md#proxyprotocol), and name the balancer's networks with `Options.TrustedProxies` as above:

<!-- compiles: decls -->
```go
func serveBehindNLB(ctx context.Context, app *bites.App) error {
	errs := make(chan error, 2)
	go func() { errs <- app.ListenAndServe(ctx, ":8443", bites.ProxyProtocol()) }() // the NLB's target port
	go func() { errs <- app.ListenAndServe(ctx, ":8080") }()                        // the kubelet's probes, no header
	return errors.Join(<-errs, <-errs)
}
```
The client the header names becomes the connection's peer. `Request.RemoteAddr` and `Request.ClientAddr` are the client's address, and a rate limit by address counts the client, not the balancer.

Versions 1 and 2 are both read. A health check the balancer makes with a version 2 `LOCAL` header keeps the balancer as the peer.

- **It is per listener.** A balancer speaks it on the port it is configured for, and your orchestrator's probes reach another port without it. Give that one its own listener, as above. One port cannot serve both.
- **Only a trusted peer may send it.** A connection from outside `Prefixes` is closed as soon as it is accepted, before anything it sent is read, so a client that reaches the port directly cannot name an address.
- **A trusted peer that sends no header, or a broken one, is closed with nothing written.** If every connection is closed, look for a Warn line:
  - `a trusted peer did not start its connection with a PROXY header`: the balancer is not set to send one.
  - `came from a peer that is not a trusted proxy`: your `Prefixes` is stale.
- **Timeouts.** The wait for the header is the connection's idle wait, so a balancer that sends it with the client's first request is fine. Once begun, the header must arrive within `HeadTimeout`, or before the TLS handshake within `HandshakeTimeout`.
- **With TLS** the header comes first and the app terminates TLS after it: `app.ListenAndServe(ctx, ":8443", bites.TLS(cfg), bites.ProxyProtocol())`.
- **On a Unix socket**, nginx with `proxy_protocol on` toward `app.Serve(ctx, sock, bites.ProxyProtocol())` works when you set `UnixSockets: true` in `TrustedProxies`. `sock` comes from `bites.ListenUnix(path, 0o660)`. A Unix peer has no address to list, so the socket's permission bits are the list. The same field makes `X-Forwarded-For` from a proxy on the Unix socket believed, without the PROXY protocol.

The serving call panics, since no peer could send the header, in three cases:

- without `Options.TrustedProxies`;
- with only Unix peers trusted on a TCP listener;
- on a Unix socket without `UnixSockets`.

## Reading the clock

[`Options.Clock`](../reference/app.md#clock) gives the app the clock its timeouts, access-log durations and [`Timeout`](./first-party-middleware.md#cutting-off-a-slow-handler) route option measure on. It is for tests. The default is real time. [`bitetest.NewClock`](../reference/bitetest.md#bitetestnewclock) is a clock that moves only when told to.

## The start-up log

When the app starts serving, it logs each setting on its own line, marked `default` or `custom`. Read it once after a deploy to see what the process is really running with.

```text
level=INFO msg="bites: settings" setting=naming source=default
level=INFO msg="bites: settings" setting="max body bytes" value=1048576 source=default
level=INFO msg="bites: settings" setting="write timeout" value=30s source=default
level=INFO msg="bites: settings" setting="max connections" value=471852 source=default
level=INFO msg="bites: settings" setting="idle connections park" value=on source=default
```

Each listener adds its own `bites: listening` line with its network, address, whether it is TLS and whether it reads the PROXY protocol.

The settings lines cover:

- the head, fields, body, timeouts and the TLS handshake;
- the effective connection limit, computed from the process's file descriptor limit, not the word "default";
- JSON depth;
- the hosts of `Options.Hosts` (`any` without them);
- parking and the trusted proxies;
- the codings and their minimum size, when compression is on;
- the WebSocket limits, when the app has a WebSocket route;
- each upload route's limits.

A setting that exists only when given has a line only then, marked `custom`:

| `Options` field | Line (`setting=`) |
|---|---|
| `ShutdownDelay` | `shutdown delay` |
| `AnyOrigin`, `Origins` | `origins`: `any`, or the list |
| `Decompression` | `decompression`: the codings |
| `WebSocketCompression` | `websocket compression min size bytes` |
| `TraceContext` | `trace context` |
| `Observers` | `observers`: their types |
| `ErrorMapper` | `error mapper` |
| `AuthRealm` | `auth realm` |
| `Clock` | `clock`: its type |
| `Types` | `types`: each registration |

The [limits page](./limits.md) says what each one does.
