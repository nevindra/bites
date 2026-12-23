# Testing

**How an application is tested with no port: the engine takes a listener of in-memory connections, the app takes a clock that moves only when told to, and the same path runs as in production.**

**Guide:** [testing](../guide/testing.md) · **Reference:** [bitetest](../reference/bitetest.md)

## Overview

The engine takes its listener as an interface. The `bitetest` package provides one whose connections live in memory: they honour deadlines, carry a remote address the test sets, and can be closed from the client's side at any moment. The app takes a `Clock`, and `bitetest.Clock` moves only when advanced, so a timeout or a heartbeat is tested without sleeping.

```text
test --> c := bitetest.New(t, app) --> a *Client bound to the test, over in-memory connections
              c.Get / Post / Put / Patch / Delete / Head      one request, a *Response
              c.PostForm(target, Form{...})                   urlencoded, or multipart with a File
              r.Expect(status) / ExpectInvalid / ExpectHeader  fail the test, return r, chain
              r.JSON[T]()                             the body decoded with the app's codec
              c.Do(Request)                                   the primitive: own headers, bytes, Remote, Follow
              c.Conn(remote) -> net.Conn, c.ReadResponse      the test writes its own bytes: pipelined, a slow head
              c.Dial(target) -> *WS, ws.Read[T]()     a WebSocket client: send, read, answer pings, close
              c.Events(target) -> *EventStream                a stream of events
              c.WithHeader / c.Fresh() / c.For(t)             another browser or header set, sharing or not the cookies
         c.ActingAs(sessions, v)                    a Client signed in as v with no sign-in request
         c.Shutdown()                                         the app's drain, as a SIGTERM would run it
         bitetest.Clock  -> Options{Clock}                    advance it to fire a timeout or a missed heartbeat

what runs: the engine's own read, parse, route, chain, write path, and the app's Components. what does not: the kernel.
```

Because nothing is skipped between the bytes and the handler, a disconnect, a timeout, a stream and a WebSocket are testable, which a function from request bytes to response bytes could not express. The framework's own tests use it for almost every behaviour and the allocation budgets are measured through it.

## Rules

1. **The engine takes its listener as an interface, and a test package provides one whose connections live in memory.** They honour deadlines, carry a remote address the test sets and can be closed from the client's side at any moment, so a request, its 400, a client leaving mid-handler and TLS over a pipe are testable with no port. [ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)

2. **The app takes a `Clock`, and the test package has one that moves only when told to.** A timeout, a missed heartbeat and a wheel tick are tested by advancing it, and nothing in the framework sleeps for a test. [ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md) A job of `Every` or `Cron` runs on a goroutine its timer starts, so `Clock.Settle` waits for the runs the clock started; `Advance` itself does not, so a test can block a run and advance past the next tick ([ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)).
3. **An entry point that takes bytes and returns bytes was rejected.** It could not express a WebSocket, a stream, a disconnect or a timeout, so half of the reference workload would have been untestable without a port; the in-memory connection runs the same engine path instead. [ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)

4. **A test waits for an Observer's End on the connections, not by sleeping.** The engine's connection reads its next request only after End, so `Client.WaitEnded` waits for every in-memory server end to be closed or blocked in `Read`; the memory connection is the only code that changed, and a real listener pays nothing. [ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)
5. **A smaller set of tests runs over loopback for what memory cannot simulate.** A reset connection, a partial write, a full socket buffer and real epoll readiness belong to the kernel; an in-memory connection also does not park or use the disconnect watcher's epoll path. [ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)

6. **The WebSocket client reads on its own goroutine, answers pings by default and times out in real time; every real-time wait of bitetest is five seconds unless `BITETEST_WAIT` sets the machine's.** A test dials a route with `c.Dial(target)`, sends text, binary and JSON with `Send`, reads a frame decoded as a type with `ws.Read[T]()` or with `TryRead(0)`, reads pings, closes with a status and reads the server's close, and never hangs; a slow reader or a malformed frame is still written by hand over `c.Conn`. A stream of events is read the same way, with `c.Events(target)`, whose `Next` skips comments and `TryNext(0)` reads the opening one. `ExpectNothing` asserts that nothing arrived, one wait (a ping with a payload of its own, read up to its pong); a frame queued by a goroutine the ping does not wait for passes too early, and `bitetest.Broker.Async` makes the in-memory broker deliver on a goroutine for each subscription, as `modules/pg/notify` does, so a test can show it. [ADR 0074](../adr/0074-the-bitetest-websocket-client-reads-on-its-own-goroutine-and-times-out-in-real-time.md)
7. **JSON is sent and read back as the app's clients send and read it.** The body `Post`, `Put` and `Patch` take (and `Request.JSON` of `Do`) is a Go value, written with the app's codec and naming policy with `Content-Type: application/json`, and `Request.Body` stays for the bytes themselves; giving both fails the test. `r.JSON[T]()` and `ws.Read[T]()` decode with the app's own codec and naming policy, so a handler's own type, an `Opt`, a `Null` and a tagged union fill; the read is lenient (an unknown member is skipped, a missing one leaves its field zero), and a type the codec has no plan for (`map[string]any`, `any`) or a value with no app behind it falls back to `encoding/json` with names matched without case, underscores and dashes. A test of the exact wire names compares the text. [ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)
8. **The API document is held to a committed file, and a difference is a list of changes.** `bitetest.Document` canonicalizes `App.OpenAPIDocument` (never a request), fails with one structural line per change (`DiffDocuments` is the same comparison with no file) and rewrites the file under `BITETEST_UPDATE=1`; a missing file fails and is not written, so a first run in CI cannot record whatever it found. [ADR 0075](../adr/0075-the-api-document-is-held-to-a-committed-file-by-a-structural-diff.md)

9. **A store or a `Broker` is held to its interface by a suite the implementer calls.** `bitetest.TestRateLimitStore`, `TestSessionStore`, `TestIdempotencyStore` and `TestBroker` run one subtest for each promise of the interface's doc comment (atomic per key under concurrent callers, an expired session never loaded, `DeleteOwner` and its `keep`, a payload over the limit an error and never cut, a closed Broker that fails each subscription once and delivers nothing after), against a factory that returns a fresh store for each subtest (`TestOwnerSessionStore` takes an optional `OwnerSessionSuite` for a store whose owners must be real rows or that refuses an empty owner); the core runs them on its in-memory stores and `bitetest.Broker`, and each Postgres module on a real database. Planted stores and brokers check that the rate limit and broker suites fail what they should. [ADR 0086](../adr/0086-a-store-is-held-to-its-interface-by-a-conformance-suite-in-bitetest.md)

10. **The `Client` is a browser bound to its test, and acting as a user makes the credential the app accepts.** `bitetest.New(t, app)` runs `app.Check` (failing the test with every mistake), starts the app's Components and waits, for at most two seconds, until each of them says `Ready` (a deployment sends traffic only then), and returns a `Client` that keeps the cookies an answer sets by a browser's rules (host, path, `Max-Age` and `Expires` on the app's `Clock`, the `__Host-` prefix), sends them back, and sends `Sec-Fetch-Site: same-origin` as a page's own fetch does (`WithHeader("Sec-Fetch-Site", "cross-site")` is a cross-site request); `Fresh()` is another browser with no cookies, `WithHeader` one that sends a header on every request. Redirects are answered as they are, and `Request.Follow` follows up to ten with the cookies each hop sets, the chain in `Response.Redirects`. `c.ActingAs(sessions, v)` saves a session through the application's own `Sessions` by an internal door only `bitetest` reaches, so the Providers and policies run on it, no policy is switched off, and it panics outside a test binary; a cookie a browser would refuse fails the test with the reason. [ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md).

11. **A module's test helpers live in the module, test the real thing, and fail the test where a silent default would pass it.** A suite for a module's own interface is in a `…test` package beside it, since `bitetest` imports only the core and cannot name it: `cachetest.TestStore` and `TestLock` for the cache stores, `storagetest.TestStore` and `TestPresigner` for the disks. The helpers an application's tests call run the production code: `pgtest.Open(t)` makes a pool on a schema of its own (the test is skipped, saying so, without `BITES_PG_URL`) and `pgtest.Migrate` runs the sets, `pgtest.Begin` rolls a test's transaction back, `pgtest.Exists`, `Missing`, `Rows` and `Statements` assert on declared queries, `pgtest.CheckSeed` runs the seeds twice and fails on a table that grew, `pg/jobs/jobstest.Enqueued` and `RunDue` read and run jobs on the real tables, and `httpclienttest.Fake` replaces only the network under the real `Client`, failing on a call no route matches and on a declared reply never used. [ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md), [ADR 0095](../adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md), [ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md), [ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md), [ADR 0106](../adr/0106-file-storage-is-a-module-with-one-interface-three-disks-and-keys-that-cannot-leave-it.md)
12. **A framework mistake the log shows fails the test that provokes it.** A `OneOf` with no variant, a `Bytes` with a bad content type, a `Created` with no `Location` and a `Route.URL` that panics cannot be refused at Registration, so the core logs each with `mistake=true` and `bitetest.New` fails the test at its end for any line `Client.ExpectMistake` does not cover. [ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)

13. **Every answer is held to the API document.** The status, the headers, the media type, the JSON body and the data of each event of a documented route are validated, on by default, and `c.WithoutContractCheck()` is the opt-out at the request that needs it. [ADR 0126](../adr/0126-bitetest-holds-every-answer-to-the-api-document.md)

14. **`bitetest.Listen(t, app)` serves a test a real URL, and `New` is the default.** It returns a loopback URL for a browser, a generated client or a webhook sender, does what `New` does for the app (Check, Components, log, stop), and checks no answer against the API document. It refuses an app with an `Options.Clock`, whose deadlines a socket cannot read. An app served twice by either is one app, stopped by the first call's test, and a stopped app is refused. [ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)

## Decisions

| ADR | What it decides |
|---|---|
| [0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md) | in-memory connections and a manual clock run the engine path, with a loopback set for the kernel |
| [0086](../adr/0086-a-store-is-held-to-its-interface-by-a-conformance-suite-in-bitetest.md) | a store or a `Broker` is held to its interface by a conformance suite in `bitetest` |
| [0074](../adr/0074-the-bitetest-websocket-client-reads-on-its-own-goroutine-and-times-out-in-real-time.md) | the WebSocket client of `bitetest` |
| [0126](../adr/0126-bitetest-holds-every-answer-to-the-api-document.md) | `bitetest` validates every answer of a documented route against the API document |
| [0075](../adr/0075-the-api-document-is-held-to-a-committed-file-by-a-structural-diff.md) | the API document held to a committed file by a structural diff |

## Open questions

- **The WebSocket client cannot show backpressure or send a broken frame**, because it reads eagerly and speaks well-formed frames; those tests write their bytes over `Conn` ([ADR 0074](../adr/0074-the-bitetest-websocket-client-reads-on-its-own-goroutine-and-times-out-in-real-time.md), [ADR 0037](../adr/0037-a-slow-reader-is-closed-not-buffered-forever.md)).
- **A trusted proxy is tested through the remote address**: `bitetest.Request.Remote` set to an address inside the listed networks, as `proxies_test.go` does; a TLS connection, for `Request.Scheme`, needs a loopback listener ([ADR 0025](../adr/0025-no-proxy-is-trusted-by-default.md), [engine](engine.md)).
- **The contract check sees only the answers a test reaches**, and not WebSocket frames or bytes read over `Conn` ([ADR 0126](../adr/0126-bitetest-holds-every-answer-to-the-api-document.md)).
- **Over loopback, not memory:** TLS throughput, allocations a request over TLS and Autobahn conformance are not run ([roadmap](../roadmap.md#nice-to-have-what-few-applications-need), and Autobahn under [Fairly important](../roadmap.md#fairly-important-what-many-applications-need)).
- **The documentation tests** are the other half of how this repository is held true ([docs tooling](docs-tooling.md)).
